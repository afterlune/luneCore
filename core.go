// Package core exposes the agent runtime without terminal presentation details.
package core

import (
	"context"

	projectconfig "github.com/afterlune/luneCore/internal/config"
	"github.com/afterlune/luneCore/internal/mcp"
	"github.com/afterlune/luneCore/internal/mcpapi"
	"github.com/afterlune/luneCore/internal/modeldefaults"
	coreruntime "github.com/afterlune/luneCore/internal/runtime"
	runtimetool "github.com/afterlune/luneCore/internal/tool"
	"github.com/afterlune/luneCore/storage"
	publictool "github.com/afterlune/luneCore/tool"
)

const (
	CommandRunning     = coreruntime.CommandRunning
	CommandStopping    = coreruntime.CommandStopping
	CommandSucceeded   = coreruntime.CommandSucceeded
	CommandFailed      = coreruntime.CommandFailed
	CommandCancelled   = coreruntime.CommandCancelled
	CommandTimedOut    = coreruntime.CommandTimedOut
	CommandInterrupted = coreruntime.CommandInterrupted
)

const (
	BudgetMaxSteps       = coreruntime.BudgetMaxSteps
	BudgetMaxInvocations = coreruntime.BudgetMaxInvocations
	BudgetMaxTokens      = coreruntime.BudgetMaxTokens
)

const (
	UsagePurposeMain       = coreruntime.UsagePurposeMain
	UsagePurposeCompaction = coreruntime.UsagePurposeCompaction
	UsagePurposeTeam       = coreruntime.UsagePurposeTeam
)

const (
	DefaultAutoCompactThreshold    = coreruntime.DefaultAutoCompactThreshold
	DefaultAttachmentMaxFiles      = coreruntime.DefaultAttachmentMaxFiles
	DefaultAttachmentMaxFileBytes  = coreruntime.DefaultAttachmentMaxFileBytes
	DefaultAttachmentMaxTotalBytes = coreruntime.DefaultAttachmentMaxTotalBytes
	CurrentSessionDataVersion      = coreruntime.CurrentSessionDataVersion
)

const (
	EventTaskStarted              = coreruntime.EventTaskStarted
	EventTaskFinished             = coreruntime.EventTaskFinished
	EventTaskDiscarded            = coreruntime.EventTaskDiscarded
	EventTaskQueued               = coreruntime.EventTaskQueued
	EventRuntimeStreamFailed      = coreruntime.EventRuntimeStreamFailed
	EventRuntimeReplayComplete    = coreruntime.EventRuntimeReplayComplete
	EventCommandStarted           = coreruntime.EventCommandStarted
	EventCommandFinished          = coreruntime.EventCommandFinished
	EventToolStarted              = coreruntime.EventToolStarted
	EventToolFinished             = coreruntime.EventToolFinished
	EventToolDetails              = coreruntime.EventToolDetails
	EventUsage                    = coreruntime.EventUsage
	EventApprovalRequired         = coreruntime.EventApprovalRequired
	EventApprovalCancelled        = coreruntime.EventApprovalCancelled
	EventUserQuestionRequired     = coreruntime.EventUserQuestionRequired
	EventUserInteractionRequired  = coreruntime.EventUserInteractionRequired
	EventUserInteractionCancelled = coreruntime.EventUserInteractionCancelled
	EventAgentStarted             = coreruntime.EventAgentStarted
	EventAgentFinished            = coreruntime.EventAgentFinished
	EventModelRetry               = coreruntime.EventModelRetry
	EventModelRecoveryRequired    = coreruntime.EventModelRecoveryRequired
	EventModelRecoveryResumed     = coreruntime.EventModelRecoveryResumed
	EventModelStream              = coreruntime.EventModelStream
	EventContextCompaction        = coreruntime.EventContextCompaction
	EventToolRecoveryRequired     = coreruntime.EventToolRecoveryRequired
	EventExecutionBlocked         = coreruntime.EventExecutionBlocked
	EventConfigReloaded           = coreruntime.EventConfigReloaded
	EventMCPOverrideChanged       = coreruntime.EventMCPOverrideChanged
	EventSubagentDispatchRequired = coreruntime.EventSubagentDispatchRequired
)

const (
	PendingModelRecoveryRequest    = coreruntime.PendingModelRecoveryRequest
	PendingApproval                = coreruntime.PendingApproval
	PendingUserQuestion            = coreruntime.PendingUserQuestion
	PendingUserInteraction         = coreruntime.PendingUserInteraction
	PendingToolRecovery            = coreruntime.PendingToolRecovery
	PendingExecutionBlocker        = coreruntime.PendingExecutionBlocker
	PendingSubagentDispatchRequest = coreruntime.PendingSubagentDispatchRequest
)

const (
	PermissionReadOnly   = coreruntime.PermissionReadOnly
	PermissionWorkspace  = coreruntime.PermissionWorkspace
	PermissionAuto       = coreruntime.PermissionAuto
	PermissionFullAccess = coreruntime.PermissionFullAccess
)

const (
	PlanImplementSameContext = coreruntime.PlanImplementSameContext
	PlanImplementNewContext  = coreruntime.PlanImplementNewContext
)

const (
	StartIfIdle = coreruntime.StartIfIdle
	QueueInput  = coreruntime.QueueInput
	SteerInput  = coreruntime.SteerInput
)

const (
	SubmissionAccepted = coreruntime.SubmissionAccepted
	SubmissionQueued   = coreruntime.SubmissionQueued
)

const (
	TaskIdle      = coreruntime.TaskIdle
	TaskQueued    = coreruntime.TaskQueued
	TaskRunning   = coreruntime.TaskRunning
	TaskPaused    = coreruntime.TaskPaused
	TaskCompleted = coreruntime.TaskCompleted
	TaskFailed    = coreruntime.TaskFailed
	TaskCancelled = coreruntime.TaskCancelled
	TaskDiscarded = coreruntime.TaskDiscarded
)

const (
	ToolRecoveryRetry = coreruntime.ToolRecoveryRetry
	ToolRecoverySkip  = coreruntime.ToolRecoverySkip
)

var (
	ErrPlanUnavailable            = coreruntime.ErrPlanUnavailable
	ErrPlanOutdated               = coreruntime.ErrPlanOutdated
	ErrSessionBusy                = coreruntime.ErrSessionBusy
	ErrSessionNotFound            = coreruntime.ErrSessionNotFound
	ErrTaskPaused                 = coreruntime.ErrTaskPaused
	ErrTurnNotFound               = coreruntime.ErrTurnNotFound
	ErrQueuedTurnStarted          = coreruntime.ErrQueuedTurnStarted
	ErrMCPServerLifecycleChanged  = coreruntime.ErrMCPServerLifecycleChanged
	ErrModelRetryNotReady         = coreruntime.ErrModelRetryNotReady
	ErrSessionInUse               = coreruntime.ErrSessionInUse
	ErrToolInvocationPersistence  = coreruntime.ErrToolInvocationPersistence
	ErrUserInteractionUnsupported = coreruntime.ErrUserInteractionUnsupported
	ErrAuthorizationRequired      = mcp.ErrAuthorizationRequired
	ErrCredentialNotFound         = mcp.ErrCredentialNotFound
)

type BrowserOpener = mcp.BrowserOpener
type CredentialStorage = mcp.CredentialStorage
type KeyringStorage = mcp.KeyringStorage
type MemoryCredentialStorage = mcp.MemoryCredentialStorage
type HeadlessBrowserOpener = mcp.HeadlessBrowserOpener
type SystemBrowserOpener = mcp.SystemBrowserOpener

// NewMemoryCredentialStorage creates an in-memory credential storage for testing and headless usage.
func NewMemoryCredentialStorage() *MemoryCredentialStorage {
	return mcp.NewMemoryCredentialStorage()
}

type ApprovalRequest = coreruntime.ApprovalRequest
type AttachmentLimits = coreruntime.AttachmentLimits
type BudgetReason = coreruntime.BudgetReason
type CommandInfo = coreruntime.CommandInfo
type CommandOptions = coreruntime.CommandOptions
type CommandOutput = coreruntime.CommandOutput
type CommandReadOptions = coreruntime.CommandReadOptions
type CommandStatus = coreruntime.CommandStatus
type Config = coreruntime.Config
type ConfigReloadResult = coreruntime.ConfigReloadResult
type ContextCompactionDetails = coreruntime.ContextCompactionDetails
type CompactionResult = coreruntime.CompactionResult
type ContextDefaults = coreruntime.ContextDefaults
type Core = coreruntime.Core
type Event = coreruntime.Event
type EventKind = coreruntime.EventKind
type ExecutionBlocker = coreruntime.ExecutionBlocker
type ExecutionOptions = coreruntime.ExecutionOptions
type MCPPrompt = coreruntime.MCPPrompt
type MCPPromptArgument = coreruntime.MCPPromptArgument
type MCPPromptResult = coreruntime.MCPPromptResult
type MCPResource = coreruntime.MCPResource
type MCPResourceTemplate = coreruntime.MCPResourceTemplate
type MCPServerStatus = coreruntime.MCPServerStatus
type MCPToolInfo = coreruntime.MCPToolInfo
type MCPToolCallResult = coreruntime.MCPToolCallResult
type MCPOverrideChange = coreruntime.MCPOverrideChange
type MCPServerConfig = projectconfig.MCPServerConfig
type MCPTransport = projectconfig.MCPTransport

// MCPFactory constructs the MCP manager and receives a callback to publish its tools.
type MCPFactory = mcpapi.Factory

// MCPManager implements MCP operations and lifecycle. Implementations can use
// the contract types exported by the adapters/mcp package.
type MCPManager = mcpapi.Manager

// MCPManagerOptions contains the startup configuration for the manager.
type MCPManagerOptions = mcpapi.Options

const (
	MCPTransportStdio          MCPTransport = "stdio"
	MCPTransportStreamableHTTP MCPTransport = "streamable-http"
)

type MemoryConfig = coreruntime.MemoryConfig
type ModelFailure = coreruntime.ModelFailure
type ModelOption = coreruntime.ModelOption
type ModelStreamEvent = coreruntime.ModelStreamEvent
type PendingModelRecovery = coreruntime.PendingModelRecovery
type PendingRequest = coreruntime.PendingRequest
type PendingRequestKind = coreruntime.PendingRequestKind
type PermissionMode = coreruntime.PermissionMode
type ProjectConfig = projectconfig.ProjectConfig
type ProjectRuntimeConfig = projectconfig.RuntimeConfig
type ProjectAttachmentLimits = projectconfig.AttachmentLimits
type PlanAuthorization = coreruntime.PlanAuthorization
type PlanImplementation = coreruntime.PlanImplementation
type PlanImplementationMode = coreruntime.PlanImplementationMode
type PlanImplementationOptions = coreruntime.PlanImplementationOptions
type ProposedPlan = coreruntime.ProposedPlan
type QueuedTurnState = coreruntime.QueuedTurnState
type RuntimeState = coreruntime.RuntimeState
type Session = coreruntime.Session
type SessionIndexEntry = coreruntime.SessionIndexEntry
type AnalysisMetadata = coreruntime.AnalysisMetadata
type SessionTaskSnapshot = coreruntime.SessionTaskSnapshot
type SessionRuntime = coreruntime.SessionRuntime
type SessionSettings = coreruntime.SessionSettings
type SessionApproval = coreruntime.SessionApproval
type Goal = coreruntime.Goal
type GoalStatus = coreruntime.GoalStatus
type GoalCreateOptions = coreruntime.GoalCreateOptions
type GoalResumeOptions = coreruntime.GoalResumeOptions

const (
	GoalActive             = coreruntime.GoalActive
	GoalPaused             = coreruntime.GoalPaused
	GoalBlocked            = coreruntime.GoalBlocked
	GoalBudgetLimited      = coreruntime.GoalBudgetLimited
	GoalComplete           = coreruntime.GoalComplete
	EventGoalUpdated       = coreruntime.EventGoalUpdated
	EventGoalCleared       = coreruntime.EventGoalCleared
	EventTaskInputInjected = coreruntime.EventTaskInputInjected
)

type SubmissionMode = coreruntime.SubmissionMode
type SubmissionStatus = coreruntime.SubmissionStatus
type TaskInput = coreruntime.TaskInput
type TaskPausedError = coreruntime.TaskPausedError
type TaskRequest = coreruntime.TaskRequest
type TaskResult = coreruntime.TaskResult
type TaskState = coreruntime.TaskState
type TaskStatus = coreruntime.TaskStatus
type TokenInputDetails = coreruntime.TokenInputDetails
type TokenOutputDetails = coreruntime.TokenOutputDetails
type ToolCall = coreruntime.ToolCall
type ToolRecoveryDecision = coreruntime.ToolRecoveryDecision
type ToolRecoveryRequest = coreruntime.ToolRecoveryRequest
type ToolRecoveryRequiredError = coreruntime.ToolRecoveryRequiredError
type TurnRequest = coreruntime.TurnRequest
type TurnResult = coreruntime.TurnResult
type TurnSubmission = coreruntime.TurnSubmission
type Usage = coreruntime.Usage
type UsageRecord = coreruntime.UsageRecord
type UsageTotals = coreruntime.UsageTotals
type UsagePurpose = coreruntime.UsagePurpose
type SessionStore = storage.SessionStore
type GraphStore = storage.GraphStore
type EventBroker = storage.EventBroker
type EventSubscription = storage.EventSubscription
type LeaseGuard = storage.LeaseGuard
type Lease = storage.Lease
type ControlChannel = storage.ControlChannel
type ControlSignal = storage.ControlSignal
type ControlSignalKind = storage.ControlSignalKind

const (
	ControlInterrupt = storage.ControlInterrupt
	ControlWakeQueue = storage.ControlWakeQueue
)

var ErrLeaseLost = storage.ErrLeaseLost

type PermissionDecisionKind = publictool.PermissionDecisionKind

const (
	PermissionAllow           = publictool.PermissionAllow
	PermissionDeny            = publictool.PermissionDeny
	PermissionRequireApproval = publictool.PermissionRequireApproval
)

type PermissionEvaluation = publictool.PermissionEvaluation
type PermissionVerdict = publictool.PermissionVerdict
type PermissionPolicy = publictool.PermissionPolicy
type ToolVisibilityPolicy = publictool.ToolVisibilityPolicy
type ToolInvocation = publictool.ToolInvocation
type ToolInvoker = publictool.ToolInvoker
type ToolInterceptor = publictool.Interceptor

type SubagentAssignment = coreruntime.SubagentAssignment
type SubagentBranchPlan = coreruntime.SubagentBranchPlan
type SubagentBranchInfo = coreruntime.SubagentBranchInfo
type SubagentScheduler = coreruntime.SubagentScheduler
type SubagentProviderResolver = coreruntime.SubagentProviderResolver
type SubagentResult = coreruntime.SubagentResult
type SubagentDispatchTask = coreruntime.SubagentDispatchTask
type SubagentDispatchRequest = coreruntime.SubagentDispatchRequest
type SubagentDispatchInfo = coreruntime.SubagentDispatchInfo
type AsyncSubagentDispatcher = coreruntime.AsyncSubagentDispatcher

type ContextCompactionRequest = coreruntime.ContextCompactionRequest
type ContextCompactor = coreruntime.ContextCompactor
type ContextCompactionTrigger = coreruntime.ContextCompactionTrigger
type ProjectInstruction = coreruntime.ProjectInstruction
type InstructionLoadRequest = coreruntime.InstructionLoadRequest
type InstructionProvider = coreruntime.InstructionProvider
type RuntimeContextInput = coreruntime.RuntimeContextInput
type RuntimeContextOutput = coreruntime.RuntimeContextOutput
type RuntimeContextBuilder = coreruntime.RuntimeContextBuilder
type ModelRetryAction = coreruntime.ModelRetryAction

const (
	ModelRetryFail  = coreruntime.ModelRetryFail
	ModelRetryWait  = coreruntime.ModelRetryWait
	ModelRetryPause = coreruntime.ModelRetryPause
)

type ModelRetryInput = coreruntime.ModelRetryInput
type ModelRetryDecision = coreruntime.ModelRetryDecision
type ModelRetryPolicy = coreruntime.ModelRetryPolicy

type UserInteractionRequest = coreruntime.UserInteractionRequest
type UserQuestionOption = coreruntime.UserQuestionOption
type UserQuestionItem = coreruntime.UserQuestionItem
type UserQuestionResponse = coreruntime.UserQuestionResponse
type UserQuestionDraft = coreruntime.UserQuestionDraft
type UserQuestionDraftResponse = coreruntime.UserQuestionDraftResponse
type UserQuestionAnswer = coreruntime.UserQuestionAnswer
type UserQuestionRequest = coreruntime.UserQuestionRequest

// New constructs a Core runtime with default model adapters, tools and MCP.
// Explicit adapters and tools replace defaults with the same name.
func New(config Config) (*Core, error) {
	adapters, err := modeldefaults.WithOverrides(config.ProtocolAdapters)
	if err != nil {
		return nil, err
	}
	config.ProtocolAdapters = adapters
	if config.MCPFactory == nil {
		config.MCPFactory = mcp.NewForRuntime
	}
	if config.CommandExecutor == nil {
		config.CommandExecutor = runtimetool.DefaultCommandExecutor(config.SandboxHelperPath, config.AllowLocalCommand)
	}
	return coreruntime.NewWithRegistry(config, runtimetool.NewDefaultRegistry)
}

// DefaultProjectConfig returns default project settings for a host-owned
// configuration source.
func DefaultProjectConfig() ProjectConfig { return projectconfig.DefaultProjectConfig() }

// NewTaskInput creates a task input from any JSON-serializable value.
func NewTaskInput[T any](value T) (TaskInput, error) { return coreruntime.NewTaskInput(value) }

// ParseTaskInput parses command-line text as JSON input or plain text.
func ParseTaskInput(line string) (TaskInput, error) { return coreruntime.ParseTaskInput(line) }

// UpgradeReport describes an offline, backed-up execution format upgrade.
type UpgradeReport = coreruntime.UpgradeReport

var ErrUpgradeRequired = coreruntime.ErrUpgradeRequired

func UpgradeState(ctx context.Context, stateDir string) (UpgradeReport, error) {
	return coreruntime.UpgradeState(ctx, stateDir)
}
