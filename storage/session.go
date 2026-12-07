// Package storage defines public pluggable persistence, event-distribution,
// and lease contracts implemented by standalone defaults or cluster backends.
package storage

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	publictool "github.com/afterlune/luneCore/tool"
)

var (
	// ErrNotFound reports a missing persisted session record.
	ErrNotFound = errors.New("session not found")
	// ErrSubmissionConflict reports a reused submission ID with differing content.
	ErrSubmissionConflict = errors.New("submission id was reused with different content")
	// ErrSessionInUse indicates that another Core instance currently owns a session.
	ErrSessionInUse = errors.New("session is already in use by another Core instance")
	// ErrLeaseLost indicates that a distributed session lease or fencing epoch is stale.
	ErrLeaseLost = errors.New("session lease lost or superseded")
)

const (
	QueuedTurnQueued = "queued"
	QueuedTurnActive = "active"
	QueuedTurnPaused = "paused"
)

const (
	ToolInvocationRunning   = "running"
	ToolInvocationUnknown   = "unknown"
	ToolInvocationRetry     = "retry"
	ToolInvocationCompleted = "completed"
	ToolInvocationSkipped   = "skipped"
)

type GoalStatus string

const (
	GoalActive        GoalStatus = "active"
	GoalPaused        GoalStatus = "paused"
	GoalBlocked       GoalStatus = "blocked"
	GoalBudgetLimited GoalStatus = "budget_limited"
	GoalComplete      GoalStatus = "complete"
)

// Snapshot is the persisted state for one workspace session.
type Snapshot struct {
	ID        string
	Workspace string
	UpdatedAt time.Time
	Data      json.RawMessage
}

// IndexEntry contains metadata needed to enumerate sessions without loading payloads.
type IndexEntry struct {
	ID        string
	UpdatedAt time.Time
	Title     string
	Archived  bool
}

type QueuedTurn struct {
	SessionID   string
	QueueID     string
	Position    int64
	ExecutionID string
	Request     json.RawMessage
	Status      string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// Goal is the durable objective and accounting for one session.
type Goal struct {
	ID              string     `json:"id"`
	Revision        int64      `json:"revision"`
	Objective       string     `json:"objective"`
	Status          GoalStatus `json:"status"`
	TokenBudget     *int64     `json:"token_budget,omitempty"`
	TokensUsed      int64      `json:"tokens_used"`
	CachedTokens    int64      `json:"cached_tokens"`
	Estimated       bool       `json:"estimated,omitempty"`
	RunMilliseconds int64      `json:"run_milliseconds"`
	StopReason      string     `json:"stop_reason,omitempty"`
	EmptyTurns      int        `json:"empty_turns,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// GraphResumeInput is one durable payload addressed to an exact graph wait.
type GraphResumeInput struct {
	RunID        string
	InvocationID string
	CallID       string
	Payload      []byte
}

type RuntimeEvent struct {
	Cursor    int64
	SessionID string
	Payload   json.RawMessage
	CreatedAt time.Time
}

// TokenReservation is one model request's durable share of an execution budget.
type TokenReservation struct {
	ID               int64
	OutputLimit      int64
	OutputWasLimited bool
}

type ToolInvocation struct {
	RunID        string
	InvocationID string
	SessionID    string
	ExecutionID  string
	AgentID      string
	CallID       string
	Name         string
	Arguments    json.RawMessage
	Status       string
	Output       json.RawMessage
	UpdatedAt    time.Time
}

type TurnResult struct {
	SessionID    string
	ExecutionID  string
	Status       string
	Response     json.RawMessage
	ModelFailure json.RawMessage
	BudgetReason string
	UpdatedAt    time.Time
}

// CommandRecord mirrors command persistence records for SessionStore callers.
type CommandRecord struct {
	Info    publictool.CommandInfo    `json:"info"`
	Request publictool.CommandRequest `json:"request"`
	Output  []byte                    `json:"output,omitempty"`
	End     int64                     `json:"end"`
	Error   string                    `json:"error,omitempty"`
}

// SessionStore persists sessions, queues, goals, resume inputs, tool idempotency
// records, durable events, token budgets, and background command state.
type SessionStore interface {
	Close() error
	Create(ctx context.Context, snapshot Snapshot) error
	ReplaceDataIfUnchanged(ctx context.Context, id, workspace string, expected, replacement json.RawMessage) (bool, error)
	UpdateTitle(ctx context.Context, id, workspace, title string) error
	SetArchived(ctx context.Context, id, workspace string, archived bool) error
	Delete(ctx context.Context, id, workspace string) (bool, error)
	UpdateHistory(ctx context.Context, id, workspace string, history json.RawMessage) error
	UpdateConversation(ctx context.Context, id, workspace string, history, modelContext json.RawMessage, contextKey string, agentContext json.RawMessage) error
	Latest(ctx context.Context, workspace string) (*Snapshot, error)
	Get(ctx context.Context, id, workspace string) (*Snapshot, error)
	List(ctx context.Context, workspace string, limit int, includeArchived bool) ([]Snapshot, error)
	ListPage(ctx context.Context, workspace string, offset, limit int, includeArchived bool) ([]Snapshot, error)
	ListIndex(ctx context.Context, workspace string, includeArchived bool) ([]IndexEntry, error)
	ListIDsPage(ctx context.Context, workspace string, offset, limit int, includeArchived bool) ([]string, error)

	UpdateSettings(ctx context.Context, id, workspace string, settings json.RawMessage) error
	ModifyUsage(ctx context.Context, id, workspace string, mutate func(json.RawMessage) (json.RawMessage, error)) error
	ResetTaskUsage(ctx context.Context, id, workspace string) error
	ModifyApprovals(ctx context.Context, id, workspace string, mutate func(json.RawMessage) (json.RawMessage, error)) error
	ModifyPathGrants(ctx context.Context, id, workspace string, mutate func(json.RawMessage) (json.RawMessage, error)) error

	ForkPausedTask(ctx context.Context, sourceSessionID, sourceRunID, sourceExecutionID, forkSessionID, forkRunID, forkExecutionID, forkQueueID string, request, event json.RawMessage) error
	Goal(ctx context.Context, sessionID string) (*Goal, error)
	ModifyGoal(ctx context.Context, sessionID, requestKey string, mutate func(*Goal) (*Goal, error), event func(*Goal) json.RawMessage) (*Goal, bool, error)

	PutGraphResumeInput(ctx context.Context, sessionID string, input GraphResumeInput) (bool, error)
	// AdmitToolApproval records a decision for an execution that can still resume.
	// On first insertion, mutate may update the session's approvals and path grants
	// in the same transaction. The callback must be pure and may be nil.
	AdmitToolApproval(ctx context.Context, sessionID, workspace, executionID string, input GraphResumeInput, mutate func(json.RawMessage) (json.RawMessage, error)) (bool, error)
	GraphResumeInputs(ctx context.Context, sessionID, runID string) ([]GraphResumeInput, error)
	MarkGraphResumeInputConsumed(ctx context.Context, sessionID string, input GraphResumeInput) error
	DeleteGraphResumeInput(ctx context.Context, sessionID string, input GraphResumeInput) error
	DeleteGraphResumeInputs(ctx context.Context, sessionID, runID string) error
	HasGraphResumeInput(ctx context.Context, sessionID, runID, invocationID, callID string) (bool, error)
	SaveUserQuestionDraft(ctx context.Context, sessionID, runID, invocationID, callID string, payload []byte) error
	UserQuestionDraft(ctx context.Context, sessionID, runID, invocationID, callID string) ([]byte, error)
	DeleteUserQuestionDraft(ctx context.Context, sessionID, runID, invocationID, callID string) error

	EnqueueTurn(ctx context.Context, queued QueuedTurn, event json.RawMessage) (QueuedTurn, int64, error)
	// LookupTurnSubmission returns an existing receipt without comparing a request digest.
	LookupTurnSubmission(ctx context.Context, sessionID, submissionID string) ([]byte, bool, error)
	TurnSubmission(ctx context.Context, sessionID, submissionID string, digest []byte) ([]byte, bool, error)
	EnqueueTurnIdempotent(ctx context.Context, queued QueuedTurn, event json.RawMessage, submissionID string, digest []byte, encodeResult func(QueuedTurn) ([]byte, error)) (QueuedTurn, int64, []byte, bool, error)
	EnqueueTurnIdempotentWithAnalysis(ctx context.Context, queued QueuedTurn, event json.RawMessage, submissionID string, digest []byte, encodeResult func(QueuedTurn) ([]byte, error), analysis json.RawMessage) (QueuedTurn, int64, []byte, bool, error)
	ReplaceHistoryAndEnqueueTurn(ctx context.Context, queued QueuedTurn, workspace string, event json.RawMessage, submissionID string, submissionDigest []byte, expectedHistoryDigest string, history json.RawMessage, encodeResult func(QueuedTurn) ([]byte, error)) (QueuedTurn, int64, []byte, bool, error)
	ClaimNextQueuedTurn(ctx context.Context, sessionID string) (QueuedTurn, bool, error)
	QueuedTurns(ctx context.Context, sessionID string) ([]QueuedTurn, error)
	QueuedTurnByExecutionID(ctx context.Context, sessionID, executionID string) (QueuedTurn, bool, error)
	SetQueuedTurnStatus(ctx context.Context, sessionID, queueID, status string) error
	SetQueuedTurnWithEvent(ctx context.Context, sessionID, queueID, status string, request, event json.RawMessage) (int64, error)
	PauseQueuedTurn(ctx context.Context, sessionID, queueID, executionID, status string, event json.RawMessage) (int64, error)
	PauseQueuedTurnWithReason(ctx context.Context, sessionID, queueID, executionID, status, budgetReason string, event, modelFailure json.RawMessage) (int64, error)
	CompleteQueuedTurn(ctx context.Context, sessionID, queueID, executionID, status string, response, history, modelContext json.RawMessage, contextKey string, event json.RawMessage, agentContext json.RawMessage) (int64, error)
	DiscardQueuedTurn(ctx context.Context, sessionID, queueID, executionID, status string, event json.RawMessage) (bool, int64, error)
	SetQueuedTurnStatusWithEvent(ctx context.Context, sessionID, queueID, status string, event json.RawMessage) (int64, error)
	CancelQueuedTurns(ctx context.Context, sessionID, status string, event func(QueuedTurn) json.RawMessage) ([]QueuedTurn, error)
	CancelQueuedTurn(ctx context.Context, sessionID, executionID, status string, event func(QueuedTurn) json.RawMessage) (QueuedTurn, bool, error)
	ReplaceQueuedTurnAndCancelAfter(ctx context.Context, sessionID, queueID, executionID string, request, updatedEvent json.RawMessage, cancelledStatus string, cancelledEvent func(QueuedTurn) json.RawMessage) (QueuedTurn, []QueuedTurn, bool, error)

	AppendRuntimeEvent(ctx context.Context, sessionID string, payload json.RawMessage) (int64, error)
	RuntimeEventsAfter(ctx context.Context, sessionID string, cursor int64, limit int) ([]RuntimeEvent, error)
	LatestRuntimeEventCursor(ctx context.Context, sessionID string) (int64, error)

	SetExecutionTokenBudget(ctx context.Context, sessionID, executionID string, limit int64) error
	ReserveExecutionTokens(ctx context.Context, executionID string, inputEstimate, requestedOutput int64) (TokenReservation, bool, error)
	SettleExecutionTokens(ctx context.Context, executionID string, reservationID, actualTokens int64) error
	DeleteExecutionTokenBudget(ctx context.Context, executionID string) error

	StartToolInvocation(ctx context.Context, invocation ToolInvocation) (ToolInvocation, bool, error)
	GetToolInvocation(ctx context.Context, runID, invocationID string) (ToolInvocation, error)
	GetToolInvocationForSession(ctx context.Context, sessionID, invocationID string) (ToolInvocation, error)
	PendingToolInvocations(ctx context.Context, sessionID, executionID string) ([]ToolInvocation, error)
	MarkToolInvocationUnknown(ctx context.Context, runID, invocationID string) error
	ClaimToolInvocationRetry(ctx context.Context, runID, invocationID string) error
	SaveToolInvocationOutput(ctx context.Context, runID, invocationID, status string, output json.RawMessage) error
	ResolveToolInvocation(ctx context.Context, sessionID, runID, invocationID, resolution string, output json.RawMessage) error
	DeleteToolInvocationsForSession(ctx context.Context, sessionID string) error

	TurnResult(ctx context.Context, sessionID, executionID string) (TurnResult, bool, error)

	SaveCommand(ctx context.Context, record CommandRecord) error
	GetCommand(ctx context.Context, sessionID, id string) (CommandRecord, error)
	ListCommands(ctx context.Context, sessionID, executionID string) ([]CommandRecord, error)
	InterruptCommands(context.Context) error
	DeleteCommands(ctx context.Context, sessionID string) error
}
