package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/afterlune/luneCore/internal/mcpapi"
	"github.com/afterlune/luneCore/internal/session"
	"github.com/afterlune/luneCore/internal/tool"
	publicmodel "github.com/afterlune/luneCore/model"
	publictool "github.com/afterlune/luneCore/tool"
)

type MCPOverrideChange = mcpapi.OverrideChange
type MCPToolInfo = tool.MCPToolInfo

type MCPToolCallResult struct {
	Output string   `json:"output"`
	Images []string `json:"images,omitempty"`
	Failed bool     `json:"failed,omitempty"`
}

const maxDirectMCPOutputBytes = 32 * 1024

func truncateMCPOutput(raw string, maxBytes int) string {
	if len(raw) <= maxBytes {
		return raw
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(raw[cut]) {
		cut--
	}
	return raw[:cut] + "\n...[truncated]"
}

func (c *Core) publishMCPOverride(change MCPOverrideChange) {
	c.publishLiveAll(Event{Kind: EventMCPOverrideChanged, MCPOverride: &change})
}

func (c *Core) MCPServers() []MCPServerStatus {
	if c == nil || c.mcpManager == nil {
		return nil
	}
	servers := c.mcpManager.List()
	result := make([]MCPServerStatus, 0, len(servers))
	for _, server := range servers {
		result = append(result, MCPServerStatus{
			Name: server.Name, Transport: string(server.Transport), Endpoint: server.Endpoint, Command: server.Command, Enabled: server.Enabled,
			Connected: server.Connected, ToolCount: server.ToolCount, LastError: server.LastError,
			OverrideImplementation: server.OverrideImplementation, Retrying: server.Retrying,
		})
	}
	return result
}

func (c *Core) ListMCPTools(serverName string) []MCPToolInfo {
	if c == nil || c.registry == nil {
		return nil
	}
	return c.registry.MCPToolDefinitions(serverName)
}

func (c *Core) CallMCPTool(ctx context.Context, name string, arguments json.RawMessage) (MCPToolCallResult, error) {
	if c == nil || c.registry == nil {
		return MCPToolCallResult{}, errors.New("tool registry is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c.mu.RLock()
	closed := c.closed || c.closing
	c.mu.RUnlock()
	if closed {
		return MCPToolCallResult{}, errors.New("core is closed")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return MCPToolCallResult{}, errors.New("tool name is required")
	}
	callCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		callCtx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	if len(arguments) == 0 {
		arguments = json.RawMessage(`{}`)
	}
	res, err := c.registry.RunMCPTool(callCtx, name, arguments)
	if err != nil {
		return MCPToolCallResult{}, err
	}
	text, images := extractMCPResult(res)
	return MCPToolCallResult{
		Output: truncateMCPOutput(text, maxDirectMCPOutputBytes),
		Images: images,
		Failed: res.Err != nil,
	}, nil
}

func extractMCPResult(res publictool.Result) (string, []string) {
	var textParts []string
	var images []string
	if res.ModelOutput != nil {
		if res.ModelOutput.Text != nil && *res.ModelOutput.Text != "" {
			textParts = append(textParts, *res.ModelOutput.Text)
		}
		for _, part := range res.ModelOutput.Parts {
			switch p := part.(type) {
			case publicmodel.InputText:
				if p.Text != "" {
					textParts = append(textParts, p.Text)
				}
			case *publicmodel.InputText:
				if p != nil && p.Text != "" {
					textParts = append(textParts, p.Text)
				}
			case publicmodel.InputImage:
				if p.ImageURL != "" && len(images) < 4 {
					images = append(images, p.ImageURL)
				}
			case *publicmodel.InputImage:
				if p != nil && p.ImageURL != "" && len(images) < 4 {
					images = append(images, p.ImageURL)
				}
			}
		}
	} else if res.Output != "" {
		textParts = append(textParts, res.Output)
	}
	if res.Err != nil {
		textParts = append(textParts, "Error: "+res.Err.Error())
	}
	return strings.Join(textParts, "\n"), images
}

func (c *Core) EnableMCPServer(name string) error {
	if c == nil || c.mcpManager == nil {
		return errors.New("MCP manager is unavailable")
	}
	if !c.runtimeConfigMu.TryLock() {
		return errors.New("cannot change MCP servers while a task is running")
	}
	defer c.runtimeConfigMu.Unlock()
	c.mu.RLock()
	closed := c.closed || c.closing
	running := c.hasRunningTasksLocked()
	c.mu.RUnlock()
	if closed {
		return errors.New("core is closed")
	}
	if running {
		return errors.New("cannot change MCP servers while a task is running")
	}
	return c.mcpManager.Enable(name)
}

func (c *Core) DisableMCPServer(name string) error {
	if c == nil || c.mcpManager == nil {
		return errors.New("MCP manager is unavailable")
	}
	if !c.runtimeConfigMu.TryLock() {
		return errors.New("cannot change MCP servers while a task is running")
	}
	defer c.runtimeConfigMu.Unlock()
	c.mu.RLock()
	closed := c.closed || c.closing
	running := c.hasRunningTasksLocked()
	c.mu.RUnlock()
	if closed {
		return errors.New("core is closed")
	}
	if running {
		return errors.New("cannot change MCP servers while a task is running")
	}
	return c.mcpManager.Disable(name)
}

func (c *Core) AuthenticateMCPServer(ctx context.Context, name string) error {
	if c == nil || c.mcpManager == nil {
		return errors.New("MCP manager is unavailable")
	}
	if !c.runtimeConfigMu.TryLock() {
		return errors.New("cannot authorize an MCP server while a task is running")
	}
	defer c.runtimeConfigMu.Unlock()
	c.mu.RLock()
	closed := c.closed || c.closing
	running := c.hasRunningTasksLocked()
	c.mu.RUnlock()
	if closed {
		return errors.New("core is closed")
	}
	if running {
		return errors.New("cannot authorize an MCP server while a task is running")
	}
	return c.mcpManager.Authorize(ctx, name)
}

func (c *Core) OpenMCPURL(serverName, target string) error {
	if c == nil || c.mcpManager == nil {
		return errors.New("MCP manager is unavailable")
	}
	return c.mcpManager.OpenElicitationURL(serverName, target)
}

// ErrUserInteractionUnsupported indicates the host client does not support interactive MCP callbacks.
var ErrUserInteractionUnsupported = errors.New("session client cannot display MCP user interaction")

func (c *Core) requestUserInteraction(ctx context.Context, agentID, serverName string, request json.RawMessage) (json.RawMessage, error) {
	identity := publictool.CallIdentityFromContext(ctx)
	c.mu.RLock()
	available := c.interactiveSessions[identity.SessionID]
	c.mu.RUnlock()
	if !available {
		return nil, ErrUserInteractionUnsupported
	}
	id, err := newID()
	if err != nil {
		return nil, fmt.Errorf("create user interaction ID: %w", err)
	}
	channel := make(chan userInteractionResult, 1)
	c.mu.Lock()
	if c.closed || c.closing {
		c.mu.Unlock()
		return nil, errors.New("core is closed")
	}
	interaction := UserInteractionRequest{ID: id, AgentID: agentID, ServerName: serverName, Request: append(json.RawMessage(nil), request...)}
	c.interactions[id] = pendingInteraction{response: channel, request: interaction, sessionID: identity.SessionID, taskID: identity.TaskID, executionID: identity.ExecutionID}
	c.mu.Unlock()
	c.emitWithContext(ctx, Event{Kind: EventUserInteractionRequired, SessionID: identity.SessionID, TaskID: identity.TaskID, ExecutionID: identity.ExecutionID,
		AgentID: agentID, Interaction: &interaction})
	select {
	case result := <-channel:
		return result.Response, result.Err
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.interactions, id)
		c.mu.Unlock()
		c.emitWithContext(ctx, Event{Kind: EventUserInteractionCancelled, SessionID: identity.SessionID, TaskID: identity.TaskID, ExecutionID: identity.ExecutionID,
			AgentID: agentID, InteractionID: id})
		return nil, ctx.Err()
	}
}

func (c *Core) resolveUserInteraction(sessionID, id string, response json.RawMessage) error {
	c.mu.Lock()
	pending, ok := c.interactions[id]
	if ok && pending.sessionID == sessionID {
		delete(c.interactions, id)
	} else {
		ok = false
	}
	c.mu.Unlock()
	if !ok {
		return fmt.Errorf("user interaction %q is no longer pending in this session", id)
	}
	pending.response <- userInteractionResult{Response: append(json.RawMessage(nil), response...)}
	return nil
}

func (c *Core) resolveUserQuestion(ctx context.Context, sessionID string, answer UserQuestionAnswer, permissionLimit PermissionMode) error {
	if c == nil || ctx == nil || sessionID == "" || answer.ExecutionID == "" || answer.RunID == "" || answer.InvocationID == "" || answer.CallID == "" {
		return errors.New("session runtime and exact user question wait identity are required")
	}
	if permissionLimit != "" {
		if err := validatePermissionOverride(string(permissionLimit)); err != nil {
			return err
		}
	}
	question, pending, err := c.runtime.PendingUserQuestion(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("inspect pending user question: %w", err)
	}
	input := session.GraphResumeInput{RunID: answer.RunID, InvocationID: answer.InvocationID, CallID: answer.CallID}
	if pending && question.ExecutionID == answer.ExecutionID && question.RunID == answer.RunID && question.InvocationID == answer.InvocationID && question.CallID == answer.CallID {
		if err := validateQuestionAnswers(question.Questions, answer.Answers); err != nil {
			return err
		}
	}
	payload, err := json.Marshal(answer.Answers)
	if err != nil {
		return err
	}
	input.Payload = payload
	// Serialize receipt admission with task startup. A graph run ID is reused
	// by later turns, so the execution ID is part of the host wait identity.
	ctx = c.withSessionLeaseContext(ctx, sessionID)
	c.mu.Lock()
	state, known := c.activeTasks[sessionID]
	if pending && question.ExecutionID != answer.ExecutionID || known && state.ExecutionID != answer.ExecutionID {
		c.mu.Unlock()
		return errors.New("user question belongs to a stale execution")
	}
	inserted, err := c.sessions.PutGraphResumeInput(ctx, sessionID, input)
	admittedRunDone := c.executionRuns[question.ExecutionID]
	c.mu.Unlock()
	if err != nil {
		return err
	}
	matches := pending && question.ExecutionID == answer.ExecutionID && question.RunID == answer.RunID && question.InvocationID == answer.InvocationID && question.CallID == answer.CallID
	if matches {
		if err := c.sessions.DeleteUserQuestionDraft(ctx, sessionID, answer.RunID, answer.InvocationID, answer.CallID); err != nil {
			return err
		}
	}
	if !matches {
		if inserted {
			_ = c.sessions.DeleteGraphResumeInput(ctx, sessionID, input)
			return fmt.Errorf("user question %q is stale or no longer pending in this session", answer.CallID)
		}
		return nil
	}
	if admittedRunDone != nil {
		// Wait for this attempt's pause commit, not a later resumed attempt.
		select {
		case <-admittedRunDone:
		case <-ctx.Done():
			return ctx.Err()
		}
		next, waiting, inspectErr := c.runtime.PendingUserQuestion(ctx, sessionID)
		if inspectErr != nil {
			return inspectErr
		}
		if !waiting || next.RunID != question.RunID || next.InvocationID != question.InvocationID || next.CallID != question.CallID || next.ExecutionID != question.ExecutionID {
			return nil
		}
	}

	if _, _, err := c.recoverSessionWithPermissionLimit(ctx, sessionID, false, permissionLimit); err != nil {
		if errors.Is(err, ErrSessionBusy) {
			return nil
		}
		return fmt.Errorf("resume answered user question: %w", err)
	}
	return nil
}
