package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/afterlune/luneCore/internal/model"
	publictool "github.com/afterlune/luneCore/tool"
)

// Registry stores tools by their function name.
type Registry struct {
	mu              sync.RWMutex
	logger          *slog.Logger
	tools           map[string]Tool
	toolMetadata    map[string]model.ToolMetadata
	definitions     map[string]model.FunctionTool
	definitionOrder []string
	categoryTools   map[string][]string
	categories      map[string]model.ToolCategory
	categoryOrder   []string
	uncategorized   int
	groups          map[string][]string
	mcpDefaults     map[string]mcpDefaultTool
	mcpServerByTool map[string]string
	eventObserver   ToolEventObserver
	callController  ToolCallController
	interceptors    []publictool.Interceptor
	permissions     *permissionSettings
	workspaceRoot   *workspaceIdentity
	// allowLocalCommands mirrors the host's sandbox bypass, so approvals granted
	// with the OS sandbox active are not reused once it is disabled.
	allowLocalCommands bool
	imageMaxBytes      atomic.Int64
}

type mcpDefaultTool struct {
	tool       Tool
	definition model.FunctionTool
}

// ToolEvent describes a tool call. Arguments are transient so clients can build
// a presentation appropriate to their interface; do not log or persist them.
type ToolEvent struct {
	Context      context.Context
	Details      *publictool.ExecutionDetails `json:"-"`
	CallID       string
	InvocationID string
	SessionID    string
	TaskID       string
	RunID        string
	ExecutionID  string
	AgentID      string
	Name         string
	Arguments    json.RawMessage `json:"-"`
	Started      bool
	Duration     time.Duration
	Failed       bool
	Canceled     bool
	Recovered    bool
}

// ToolEventObserver receives tool lifecycle events. Implementations should
// return promptly because tool execution calls the observer synchronously.
type ToolEventObserver func(ToolEvent)

type ToolCallExecution func() model.InputFunctionCallOutput

type ToolCallController func(context.Context, model.OutputFunctionCall, ToolCallExecution) (model.InputFunctionCallOutput, error)

var _ model.ToolExecutor = (*Registry)(nil)
var _ model.CategorizedToolExecutor = (*Registry)(nil)

// ToolRegistration associates a tool with its discovery and safety metadata.
type ToolRegistration struct {
	Tool     Tool
	Metadata model.ToolMetadata
}

// PathAccessTool declares the directory scope a filesystem operation will
// access. The registry authorizes it before Run and passes the granted root in
// the call context.
type PathAccessTool interface {
	PathAccessRequest(context.Context, json.RawMessage) (*publictool.PathGrant, error)
}

// RegistryOptions supplies host extensions and command execution policy to the
// default workspace registry.
type RegistryOptions struct {
	Tools                 []ToolRegistration
	CommandExecutor       publictool.CommandExecutor
	SandboxHelperPath     string
	CommandToolchainPaths []string
	AllowLocalCommands    bool
	ImageMaxBytes         int64
	Logger                *slog.Logger
}

func NewRegistry(registrations ...ToolRegistration) (*Registry, error) {
	return newRegistry(nil, registrations...)
}

func newRegistry(logger *slog.Logger, registrations ...ToolRegistration) (*Registry, error) {
	if logger == nil {
		logger = slog.Default()
	}
	registry := &Registry{
		logger:        logger,
		tools:         make(map[string]Tool, len(registrations)),
		toolMetadata:  make(map[string]model.ToolMetadata, len(registrations)),
		definitions:     make(map[string]model.FunctionTool, len(registrations)),
		categoryTools:   make(map[string][]string),
		mcpServerByTool: make(map[string]string),
		permissions:     newPermissionSettings(PermissionModeReadOnly),
	}
	for _, registration := range registrations {
		if err := registry.Register(registration); err != nil {
			return nil, err
		}
	}
	return registry, nil
}

// SetToolEventObserver installs an observer for tool start and finish events.
func (r *Registry) SetToolEventObserver(observer ToolEventObserver) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.eventObserver = observer
	r.mu.Unlock()
}

// SetPermissionPolicy installs a custom PermissionPolicy (and optional
// ToolVisibilityPolicy).
func (r *Registry) SetPermissionPolicy(policy publictool.PermissionPolicy) {
	if r == nil || r.permissions == nil {
		return
	}
	r.permissions.setCustomPolicy(policy)
}

// SetToolInterceptors replaces the middleware chain invoked around authorized
// tool executions.
func (r *Registry) SetToolInterceptors(interceptors []publictool.Interceptor) {
	if r == nil {
		return
	}
	filtered := make([]publictool.Interceptor, 0, len(interceptors))
	for _, item := range interceptors {
		if item != nil {
			filtered = append(filtered, item)
		}
	}
	r.mu.Lock()
	r.interceptors = filtered
	r.mu.Unlock()
}

func (r *Registry) SetToolCallController(controller ToolCallController) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.callController = controller
	r.mu.Unlock()
}

// Close releases resources retained by the registry. Registries returned by
// NewDefaultRegistry keep the workspace directory pinned until Close.
func (r *Registry) Close() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	workspaceRoot := r.workspaceRoot
	r.workspaceRoot = nil
	r.mu.Unlock()
	return workspaceRoot.closeRoot()
}

func (r *Registry) PermissionMode() PermissionMode {
	if r == nil {
		return PermissionModeFullAccess
	}
	r.mu.RLock()
	permissions := r.permissions
	r.mu.RUnlock()
	return permissions.modeValue()
}

func (r *Registry) SetPermissionMode(mode PermissionMode) error {
	if r == nil {
		return errors.New("tool registry is nil")
	}
	r.mu.RLock()
	permissions := r.permissions
	r.mu.RUnlock()
	if permissions == nil {
		return errors.New("permission settings are unavailable")
	}
	return permissions.setMode(mode)
}

func (r *Registry) SetPermissionApprovalHandler(handler PermissionApprovalHandler) {
	if r == nil {
		return
	}
	r.mu.RLock()
	permissions := r.permissions
	r.mu.RUnlock()
	permissions.setApprovalHandler(handler)
}

func (r *Registry) SetPermissionApprovalDecisionHandler(handler PermissionApprovalDecisionHandler) {
	if r == nil {
		return
	}
	r.mu.RLock()
	permissions := r.permissions
	r.mu.RUnlock()
	permissions.setApprovalDecisionHandler(handler)
}

// SetPermissionAutoReviewHandler configures the evaluator for auto mode review.
func (r *Registry) SetPermissionAutoReviewHandler(handler PermissionAutoReviewHandler) {
	if r == nil {
		return
	}
	r.mu.RLock()
	permissions := r.permissions
	r.mu.RUnlock()
	permissions.setAutoReviewHandler(handler)
}

// Register adds a tool and its discovery and safety metadata.
func (r *Registry) Register(registration ToolRegistration) error {
	definition, err := prepareRegistration(registration)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.registerPrepared(registration, definition)
}

func prepareRegistration(registration ToolRegistration) (model.FunctionTool, error) {
	category := registration.Metadata.Category
	registeredTool := registration.Tool
	if category.Name == "" && category.Description != "" {
		return model.FunctionTool{}, errors.New("tool category description requires a category name")
	}
	if category.Name != "" && category.Name != strings.TrimSpace(category.Name) {
		return model.FunctionTool{}, errors.New("tool category name must not be padded with whitespace")
	}
	if category.Name != "" && strings.TrimSpace(category.Description) == "" {
		return model.FunctionTool{}, errors.New("tool category description must not be empty")
	}
	if registeredTool == nil {
		return model.FunctionTool{}, errors.New("cannot register a nil tool")
	}
	definition := cloneFunctionTool(registeredTool.Definition())
	if definition.Name == "" {
		return model.FunctionTool{}, errors.New("tool name is empty")
	}
	if definition.Name == model.UserQuestionToolName || (category.Name != "" && definition.Name == model.CategorySelectorName) {
		return model.FunctionTool{}, errors.New("tool name is reserved: " + definition.Name)
	}
	if len(definition.Parameters) == 0 {
		return model.FunctionTool{}, errors.New("tool parameters schema is empty")
	}

	return definition, nil
}

func (r *Registry) registerPrepared(registration ToolRegistration, definition model.FunctionTool) error {
	category := registration.Metadata.Category

	if category.Name == "" && len(r.categories) > 0 {
		return errors.New("cannot add an uncategorized tool to a categorized registry")
	}
	if category.Name != "" && r.uncategorized > 0 {
		return errors.New("cannot categorize tools in a registry with uncategorized tools")
	}
	if category.Name != "" {
		if existing, exists := r.categories[category.Name]; exists && existing.Description != category.Description {
			return errors.New("tool category description does not match existing category: " + category.Name)
		}
	}
	if r.tools == nil {
		r.tools = make(map[string]Tool)
	}
	if r.toolMetadata == nil {
		r.toolMetadata = make(map[string]model.ToolMetadata)
	}
	if r.definitions == nil {
		r.definitions = make(map[string]model.FunctionTool)
	}
	if r.categoryTools == nil {
		r.categoryTools = make(map[string][]string)
	}
	if _, exists := r.tools[definition.Name]; exists {
		return errors.New("tool is already registered: " + definition.Name)
	}
	r.tools[definition.Name] = registration.Tool
	r.toolMetadata[definition.Name] = registration.Metadata
	r.definitions[definition.Name] = definition
	index := sort.SearchStrings(r.definitionOrder, definition.Name)
	r.definitionOrder = append(r.definitionOrder, "")
	copy(r.definitionOrder[index+1:], r.definitionOrder[index:])
	r.definitionOrder[index] = definition.Name
	if category.Name != "" {
		if r.categories == nil {
			r.categories = make(map[string]model.ToolCategory)
		}
		if _, exists := r.categories[category.Name]; !exists {
			r.categories[category.Name] = category
			r.categoryOrder = append(r.categoryOrder, category.Name)
		}
		r.categoryTools[category.Name] = append(r.categoryTools[category.Name], definition.Name)
	} else {
		r.uncategorized++
	}
	return nil
}

type groupOverrideMode int

const (
	groupOverrideNone groupOverrideMode = iota
	groupOverrideMCP
	groupOverrideHost
)

// ReplaceGroup validates and publishes a complete set in one registry update.
// Tools that belong to any other group or were registered individually are reserved.
func (r *Registry) ReplaceGroup(source string, registrations []ToolRegistration) error {
	return r.replaceGroup(source, "", registrations, groupOverrideNone, false)
}

// ReplaceMCPTools publishes non-override MCP tools owned by serverName.
func (r *Registry) ReplaceMCPTools(serverName, source string, registrations []ToolRegistration) error {
	if serverName == "" || serverName != strings.TrimSpace(serverName) {
		return errors.New("MCP server name must be nonempty and unpadded")
	}
	return r.replaceGroup(source, serverName, registrations, groupOverrideNone, true)
}

// ReplaceGroupWithOverrides validates and publishes a host tool group that may
// both add new custom tools and dynamically override built-in tools. Removing
// or emptying the group restores overridden built-in defaults atomically.
func (r *Registry) ReplaceGroupWithOverrides(source string, registrations []ToolRegistration) error {
	return r.replaceGroup(source, "", registrations, groupOverrideHost, false)
}

// ReplaceMCPGroup lets an MCP server replace the built-in tools it has
// explicitly mapped. Removing the group restores those defaults atomically.
func (r *Registry) ReplaceMCPGroup(serverName, source string, registrations []ToolRegistration) error {
	if serverName == "" || serverName != strings.TrimSpace(serverName) {
		return errors.New("MCP server name must be nonempty and unpadded")
	}
	return r.replaceGroup(source, serverName, registrations, groupOverrideMCP, true)
}

func (r *Registry) replaceGroup(source, serverName string, registrations []ToolRegistration, mode groupOverrideMode, trackMCP bool) error {
	if source == "" || source != strings.TrimSpace(source) {
		return errors.New("tool source must be nonempty and unpadded")
	}
	definitions := make([]model.FunctionTool, len(registrations))
	names := make([]string, len(registrations))
	seen := make(map[string]bool, len(registrations))
	for i, registration := range registrations {
		definition, err := prepareRegistration(registration)
		if err != nil {
			return err
		}
		if seen[definition.Name] {
			return fmt.Errorf("tool is already registered: %s", definition.Name)
		}
		seen[definition.Name] = true
		definitions[i], names[i] = definition, definition.Name
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	previous := r.groups[source]
	if len(previous) == 0 && len(registrations) == 0 {
		return nil
	}
	staged := Registry{
		tools: maps.Clone(r.tools), toolMetadata: maps.Clone(r.toolMetadata),
		definitions: maps.Clone(r.definitions), definitionOrder: slices.Clone(r.definitionOrder),
		categories: maps.Clone(r.categories), categoryOrder: slices.Clone(r.categoryOrder),
		categoryTools: make(map[string][]string, len(r.categoryTools)), uncategorized: r.uncategorized,
	}
	for name, entries := range r.categoryTools {
		staged.categoryTools[name] = slices.Clone(entries)
	}
	for _, name := range previous {
		if original, ok := r.mcpDefaults[name]; ok {
			staged.tools[name] = original.tool
			staged.definitions[name] = original.definition
		} else {
			staged.unregister(name)
		}
	}
	for i, registration := range registrations {
		name := names[i]
		if (mode == groupOverrideMCP && !strings.HasPrefix(name, "mcp__")) || mode == groupOverrideHost {
			original, allowed := r.mcpDefaults[name]
			if !allowed {
				if mode == groupOverrideMCP {
					return fmt.Errorf("built-in tool %q is unavailable for MCP override", name)
				}
			} else {
				for otherSource, groupNames := range r.groups {
					if otherSource != source && slices.Contains(groupNames, name) {
						return fmt.Errorf("built-in tool %q is already provided by another tool group", name)
					}
				}
				staged.tools[name] = registration.Tool
				switch name {
				case "web_search", "web_fetch":
				default:
					definitions[i].Parameters = original.definition.Parameters
					definitions[i].Strict = original.definition.Strict
				}
				staged.definitions[name] = definitions[i]
				continue
			}
		}
		if err := staged.registerPrepared(registration, definitions[i]); err != nil {
			return err
		}
	}
	r.tools, r.toolMetadata = staged.tools, staged.toolMetadata
	r.definitions, r.definitionOrder = staged.definitions, staged.definitionOrder
	r.categories, r.categoryOrder = staged.categories, staged.categoryOrder
	r.categoryTools, r.uncategorized = staged.categoryTools, staged.uncategorized
	if r.mcpServerByTool == nil {
		r.mcpServerByTool = make(map[string]string)
	}
	for _, prevName := range previous {
		delete(r.mcpServerByTool, prevName)
	}
	if mode == groupOverrideMCP || trackMCP {
		for _, name := range names {
			r.mcpServerByTool[name] = serverName
		}
	}
	if len(registrations) == 0 {
		delete(r.groups, source)
	} else {
		if r.groups == nil {
			r.groups = make(map[string][]string)
		}
		r.groups[source] = names
	}
	return nil
}

// Unregister removes a dynamically managed tool and drops its category when
// the category no longer contains any registered tools.
func (r *Registry) Unregister(name string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, names := range r.groups {
		if slices.Contains(names, name) {
			return false
		}
	}
	if !r.unregister(name) {
		return false
	}
	delete(r.mcpDefaults, name)
	return true
}

func (r *Registry) unregister(name string) bool {
	if _, exists := r.tools[name]; !exists {
		return false
	}
	categoryName := r.toolMetadata[name].Category.Name
	if categoryName == "" && r.uncategorized > 0 {
		r.uncategorized--
	}
	delete(r.tools, name)
	delete(r.toolMetadata, name)
	delete(r.definitions, name)
	delete(r.mcpServerByTool, name)
	for index, existing := range r.definitionOrder {
		if existing == name {
			r.definitionOrder = append(r.definitionOrder[:index], r.definitionOrder[index+1:]...)
			break
		}
	}
	if categoryName != "" {
		for index, existing := range r.categoryTools[categoryName] {
			if existing == name {
				r.categoryTools[categoryName] = append(r.categoryTools[categoryName][:index], r.categoryTools[categoryName][index+1:]...)
				break
			}
		}
		for _, metadata := range r.toolMetadata {
			if metadata.Category.Name == categoryName {
				return true
			}
		}
		delete(r.categories, categoryName)
		delete(r.categoryTools, categoryName)
		for index, existing := range r.categoryOrder {
			if existing == categoryName {
				r.categoryOrder = append(r.categoryOrder[:index], r.categoryOrder[index+1:]...)
				break
			}
		}
	}
	return true
}

// ToolMetadata returns the registration metadata for a tool.
func (r *Registry) ToolMetadata(name string) (model.ToolMetadata, bool) {
	if r == nil {
		return model.ToolMetadata{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	metadata, ok := r.toolMetadata[name]
	return metadata, ok
}

// ToolVisible reports whether the active permission mode allows the tool
// directly or permits it after approval.
func (r *Registry) ToolVisible(name string) bool {
	return r.ToolVisibleForMode(name, "")
}

// ToolVisibleForMode reports whether a tool is available under the supplied
// task-scoped mode. An empty mode uses the registry's active mode.
func (r *Registry) ToolVisibleForMode(name, mode string) bool {
	metadata, ok := r.ToolMetadata(name)
	if !ok {
		return false
	}
	r.mu.RLock()
	permissions := r.permissions
	r.mu.RUnlock()
	var disposition permissionDisposition
	effectiveMode := mode
	if mode == "" {
		activeMode, _, _, _, _, disp := permissions.policy(metadata)
		effectiveMode = string(activeMode)
		disposition = disp
	} else {
		disposition = permissionPolicy(PermissionMode(mode), metadata.PermissionClass)
	}
	defaultVisible := disposition != permissionDenied
	if vp, ok := permissions.customPolicyValue().(publictool.ToolVisibilityPolicy); ok {
		return vp.ToolVisible(name, publicMetadata(metadata), effectiveMode, defaultVisible)
	}
	return defaultVisible
}

// Definitions returns function-tool definitions suitable for ResponseRequest.Tools.
func (r *Registry) Definitions() []model.ResponseTool {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	definitions := make([]model.ResponseTool, len(r.definitionOrder))
	for i, name := range r.definitionOrder {
		definitions[i] = cloneFunctionTool(r.definitions[name])
	}
	r.mu.RUnlock()
	return definitions
}

// MCPToolInfo describes an enabled MCP-provided tool registered in Registry.
type MCPToolInfo struct {
	ServerName  string          `json:"serverName"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// MCPToolDefinitions returns all enabled MCP tools sorted deterministically.
func (r *Registry) MCPToolDefinitions(serverName string) []MCPToolInfo {
	if r == nil {
		return nil
	}
	filter := strings.TrimSpace(serverName)
	r.mu.RLock()
	items := make([]MCPToolInfo, 0, len(r.mcpServerByTool))
	for name, srv := range r.mcpServerByTool {
		if filter != "" && srv != filter {
			continue
		}
		def, ok := r.definitions[name]
		if !ok {
			continue
		}
		items = append(items, MCPToolInfo{
			ServerName:  srv,
			Name:        def.Name,
			Description: def.Description,
			Parameters:  slices.Clone(def.Parameters),
		})
	}
	r.mu.RUnlock()
	sort.Slice(items, func(i, j int) bool {
		if items[i].ServerName != items[j].ServerName {
			return items[i].ServerName < items[j].ServerName
		}
		return items[i].Name < items[j].Name
	})
	return items
}

// IsMCPTool reports whether name belongs to an enabled MCP server group.
func (r *Registry) IsMCPTool(name string) (string, bool) {
	if r == nil || name == "" {
		return "", false
	}
	r.mu.RLock()
	srv, ok := r.mcpServerByTool[name]
	r.mu.RUnlock()
	return srv, ok
}

// RunMCPTool invokes an enabled MCP tool directly and refuses non-MCP tools.
func (r *Registry) RunMCPTool(ctx context.Context, name string, arguments json.RawMessage) (Result, error) {
	if r == nil {
		return Result{}, errors.New("tool registry is unavailable")
	}
	if ctx == nil {
		return Result{}, errors.New("context is required")
	}
	if strings.TrimSpace(name) == "" {
		return Result{}, errors.New("tool name is required")
	}
	r.mu.RLock()
	_, isMCP := r.mcpServerByTool[name]
	registeredTool := r.tools[name]
	r.mu.RUnlock()
	if !isMCP || registeredTool == nil {
		return Result{}, fmt.Errorf("tool %q is not an enabled MCP tool", name)
	}
	if len(arguments) == 0 {
		arguments = json.RawMessage(`{}`)
	}
	return registeredTool.Run(ctx, arguments), nil
}

// Categories returns categories in registration order.
func (r *Registry) Categories() []model.ToolCategory {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	categories := make([]model.ToolCategory, len(r.categoryOrder))
	for i, name := range r.categoryOrder {
		categories[i] = r.categories[name]
	}
	return categories
}

// DefinitionsForCategory returns function definitions in registration order.
func (r *Registry) DefinitionsForCategory(category string) []model.ResponseTool {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	names := r.categoryTools[category]
	definitions := make([]model.ResponseTool, len(names))
	for i, name := range names {
		definitions[i] = cloneFunctionTool(r.definitions[name])
	}
	r.mu.RUnlock()
	return definitions
}

func cloneFunctionTool(definition model.FunctionTool) model.FunctionTool {
	if len(definition.Parameters) > 0 {
		params := make(json.RawMessage, len(definition.Parameters))
		copy(params, definition.Parameters)
		definition.Parameters = params
	}
	if definition.Strict != nil {
		strict := *definition.Strict
		definition.Strict = &strict
	}
	return definition
}

func (r *Registry) SetCommandToolchainPaths(paths []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cmdTool, ok := r.tools["command"].(CommandTool); ok {
		cmdTool.CommandToolchainPaths = append([]string(nil), paths...)
		r.tools["command"] = cmdTool
	}
	if original, ok := r.mcpDefaults["command"]; ok {
		cmdTool := original.tool.(CommandTool)
		cmdTool.CommandToolchainPaths = append([]string(nil), paths...)
		original.tool = cmdTool
		r.mcpDefaults["command"] = original
	}
}

func (r *Registry) CommandToolchainPaths() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if cmdTool, ok := r.tools["command"].(CommandTool); ok {
		return append([]string(nil), cmdTool.CommandToolchainPaths...)
	}
	return nil
}

// SetImageMaxBytes updates the maximum file size allowed by read_image.
func (r *Registry) SetImageMaxBytes(limit int64) {
	if r == nil {
		return
	}
	r.imageMaxBytes.Store(limit)
}
