package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterlune/luneCore/internal/agentgraph"
	"github.com/afterlune/luneCore/internal/agentruntime"
	publicmodel "github.com/afterlune/luneCore/model"
	"github.com/afterlune/luneCore/storage"
	publictool "github.com/afterlune/luneCore/tool"
)

type countedHostTool struct {
	name            string
	permissionClass publictool.PermissionClass
	calls           atomic.Int32
}

func (t *countedHostTool) Definition() publictool.Definition {
	return publicmodel.FunctionTool{
		Name:        t.name,
		Description: "Counted host tool for crash-takeover tests.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
	}
}

func (t *countedHostTool) Run(context.Context, json.RawMessage) publictool.Result {
	t.calls.Add(1)
	return publictool.Result{Output: t.name + ":ok"}
}

func (t *countedHostTool) registration() publictool.Registration {
	return publictool.Registration{
		Tool: t,
		Metadata: publictool.Metadata{
			Category:        publictool.Category{Name: "host", Description: "Host test tools"},
			PermissionClass: t.permissionClass,
			AlwaysVisible:   true,
		},
	}
}

type streamingRecoveryProvider struct {
	mu       sync.Mutex
	attempts int
}

func (p *streamingRecoveryProvider) Name() string { return "host" }

func (p *streamingRecoveryProvider) CreateResponse(context.Context, publicmodel.ModelRequest, publicmodel.ModelProfile) (*publicmodel.ModelResponse, error) {
	return hostTextResponse("fallback"), nil
}

func (p *streamingRecoveryProvider) StreamResponse(_ context.Context, _ publicmodel.ModelRequest, _ publicmodel.ModelProfile, emit func(publicmodel.ModelStreamEvent) error) (*publicmodel.ModelResponse, error) {
	p.mu.Lock()
	p.attempts++
	attempt := p.attempts
	p.mu.Unlock()

	if attempt == 1 {
		if emit != nil {
			_ = emit(publicmodel.ModelStreamEvent{Type: publicmodel.ModelStreamTextDelta, Delta: "partial-before-crash"})
		}
		return nil, &publicmodel.RequestError{
			Category:   publicmodel.ErrorUnavailable,
			StatusCode: 503,
			Code:       "unavailable",
			RetryAfter: 10 * time.Millisecond,
			Cause:      errors.New("transient outage"),
		}
	}
	if emit != nil {
		_ = emit(publicmodel.ModelStreamEvent{Type: publicmodel.ModelStreamTextDelta, Delta: "recovered-answer"})
	}
	resp := hostTextResponse("recovered-answer")
	if emit != nil {
		_ = emit(publicmodel.ModelStreamEvent{Type: publicmodel.ModelStreamCompleted, Response: resp})
	}
	return resp, nil
}

func waitForApprovalRequest(t *testing.T, rt *SessionRuntime, events <-chan Event) ApprovalRequest {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		pending, err := rt.PendingRequests(context.Background())
		if err == nil {
			for _, req := range pending {
				if req.Kind == PendingApproval && req.Approval != nil {
					if st, stErr := rt.State(context.Background()); stErr == nil && st.Task.Status == TaskPaused {
						return *req.Approval
					}
				}
			}
		}
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatal("event stream closed before approval request")
			}
			if ev.Kind == EventApprovalRequired && ev.Approval != nil {
				for {
					st, stErr := rt.State(context.Background())
					if stErr == nil && st.Task.Status == TaskPaused {
						return *ev.Approval
					}
					select {
					case <-deadline:
						t.Fatal("timed out waiting for paused approval state")
					case <-time.After(15 * time.Millisecond):
					}
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for EventApprovalRequired")
		case <-time.After(15 * time.Millisecond):
		}
	}
}

func TestDurableToolApprovalResumesAfterCoreRestart(t *testing.T) {
	workspace, stateDir := t.TempDir(), t.TempDir()
	echoTool := &countedHostTool{name: "host_echo", permissionClass: publictool.PermissionNetwork}
	provider := &scriptedHostProvider{responses: []*publicmodel.ModelResponse{
		hostToolCallResponse("call-1", "host_echo", `{}`),
		hostTextResponse("completed after restart"),
	}}
	cfg := testProtocolConfig(runtimeTestConfig(workspace, stateDir, provider))
	cfg.Tools = []publictool.Registration{echoTool.registration()}

	client, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := client.CreateSession(context.Background(), json.RawMessage("null"))
	if err != nil {
		t.Fatal(err)
	}
	rt, err := client.OpenSessionRuntime(context.Background(), saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	events := subscribeTestEvents(t, client, saved.ID)

	sub, err := rt.SubmitTurn(context.Background(), TurnRequest{
		Input:          mustSettingsTaskInput(t, "run host_echo"),
		PermissionMode: PermissionWorkspace,
	}, StartIfIdle)
	if err != nil {
		t.Fatal(err)
	}

	approval := waitForApprovalRequest(t, rt, events)
	if approval.Tool != "host_echo" {
		t.Fatalf("approval tool = %q, want host_echo", approval.Tool)
	}
	if echoTool.calls.Load() != 0 {
		t.Fatalf("tool ran before approval: calls=%d", echoTool.calls.Load())
	}
	client.mu.RLock()
	inMemApprovals := len(client.approvals)
	client.mu.RUnlock()
	if inMemApprovals != 0 {
		t.Fatalf("durable approval unexpectedly kept %d in-memory approval(s)", inMemApprovals)
	}
	if err := rt.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := client.Close(context.Background()); err != nil {
		t.Fatal(err)
	}

	reopened, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close(context.Background()) })

	reopenedRT, err := reopened.OpenSessionRuntime(context.Background(), saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := reopenedRT.PendingRequests(context.Background())
	if err != nil || len(pending) != 1 || pending[0].Kind != PendingApproval || pending[0].Approval == nil {
		t.Fatalf("pending after restart = %#v, err=%v", pending, err)
	}
	if pending[0].Approval.ID != approval.ID || pending[0].Approval.Tool != "host_echo" {
		t.Fatalf("approval changed across restart: got %#v, want ID=%q", pending[0].Approval, approval.ID)
	}

	if err := reopenedRT.ResolveApprovalDecision(context.Background(), approval.ID, publictool.ApprovalAllowOnce); err != nil {
		t.Fatal(err)
	}
	res, err := reopenedRT.WaitTurn(context.Background(), sub.ExecutionID)
	if err != nil || res.Status != TaskCompleted {
		t.Fatalf("WaitTurn after restart = %#v, err=%v", res, err)
	}
	if echoTool.calls.Load() != 1 {
		t.Fatalf("echoTool calls = %d, want 1", echoTool.calls.Load())
	}
}

func TestDurableToolApprovalDenyAndAllowSessionAcrossRestart(t *testing.T) {
	t.Run("deny", func(t *testing.T) {
		workspace, stateDir := t.TempDir(), t.TempDir()
		echoTool := &countedHostTool{name: "host_echo", permissionClass: publictool.PermissionNetwork}
		provider := &scriptedHostProvider{responses: []*publicmodel.ModelResponse{
			hostToolCallResponse("call-deny", "host_echo", `{}`),
			hostTextResponse("acknowledged denial"),
		}}
		cfg := testProtocolConfig(runtimeTestConfig(workspace, stateDir, provider))
		cfg.Tools = []publictool.Registration{echoTool.registration()}

		client, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		saved, err := client.CreateSession(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		rt, err := client.OpenSessionRuntime(context.Background(), saved.ID)
		if err != nil {
			t.Fatal(err)
		}
		events := subscribeTestEvents(t, client, saved.ID)
		sub, err := rt.SubmitTurn(context.Background(), TurnRequest{
			Input:          mustSettingsTaskInput(t, "try host_echo"),
			PermissionMode: PermissionWorkspace,
		}, StartIfIdle)
		if err != nil {
			t.Fatal(err)
		}
		approval := waitForApprovalRequest(t, rt, events)
		if err := rt.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := client.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}

		reopened, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = reopened.Shutdown(context.Background()) })
		reopenedRT, err := reopened.OpenSessionRuntime(context.Background(), saved.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := reopenedRT.ResolveApprovalDecision(context.Background(), approval.ID, publictool.ApprovalDeny); err != nil {
			t.Fatal(err)
		}
		res, err := reopenedRT.WaitTurn(context.Background(), sub.ExecutionID)
		if err != nil || res.Status != TaskCompleted {
			t.Fatalf("WaitTurn after deny = %#v, err=%v", res, err)
		}
		if echoTool.calls.Load() != 0 {
			t.Fatalf("denied tool executed %d time(s)", echoTool.calls.Load())
		}
		provider.mu.Lock()
		encodedSecondReq, _ := json.Marshal(provider.seenRequests[1].Input)
		provider.mu.Unlock()
		if !strings.Contains(string(encodedSecondReq), "permission denied") {
			t.Fatalf("model did not see denial output: %s", encodedSecondReq)
		}
	})

	t.Run("allow_session", func(t *testing.T) {
		workspace, stateDir := t.TempDir(), t.TempDir()
		echoTool := &countedHostTool{name: "host_echo", permissionClass: publictool.PermissionNetwork}
		provider := &scriptedHostProvider{responses: []*publicmodel.ModelResponse{
			hostToolCallResponse("call-1", "host_echo", `{}`),
			hostTextResponse("first completed"),
			hostToolCallResponse("call-2", "host_echo", `{}`),
			hostTextResponse("second completed without prompt"),
		}}
		cfg := testProtocolConfig(runtimeTestConfig(workspace, stateDir, provider))
		cfg.Tools = []publictool.Registration{echoTool.registration()}

		client, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		saved, err := client.CreateSession(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		rt, err := client.OpenSessionRuntime(context.Background(), saved.ID)
		if err != nil {
			t.Fatal(err)
		}
		events := subscribeTestEvents(t, client, saved.ID)
		sub1, err := rt.SubmitTurn(context.Background(), TurnRequest{
			Input:          mustSettingsTaskInput(t, "first echo"),
			PermissionMode: PermissionWorkspace,
		}, StartIfIdle)
		if err != nil {
			t.Fatal(err)
		}
		approval := waitForApprovalRequest(t, rt, events)
		if err := rt.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := client.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}

		reopened, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = reopened.Shutdown(context.Background()) })
		reopenedRT, err := reopened.OpenSessionRuntime(context.Background(), saved.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := reopenedRT.ResolveApprovalDecision(context.Background(), approval.ID, publictool.ApprovalAllowSession); err != nil {
			t.Fatal(err)
		}
		res1, err := reopenedRT.WaitTurn(context.Background(), sub1.ExecutionID)
		if err != nil || res1.Status != TaskCompleted || echoTool.calls.Load() != 1 {
			t.Fatalf("first turn = %#v calls=%d err=%v", res1, echoTool.calls.Load(), err)
		}
		storedSession, err := reopened.GetSession(context.Background(), saved.ID)
		if err != nil || len(storedSession.Approvals) != 1 || storedSession.Approvals[0].Tool != "host_echo" {
			t.Fatalf("persisted session approvals = %#v, err=%v", storedSession.Approvals, err)
		}

		sub2, err := reopenedRT.SubmitTurn(context.Background(), TurnRequest{
			Input:          mustSettingsTaskInput(t, "second echo"),
			PermissionMode: PermissionWorkspace,
		}, StartIfIdle)
		if err != nil {
			t.Fatal(err)
		}
		res2, err := reopenedRT.WaitTurn(context.Background(), sub2.ExecutionID)
		if err != nil || res2.Status != TaskCompleted || echoTool.calls.Load() != 2 {
			t.Fatalf("second turn = %#v calls=%d err=%v", res2, echoTool.calls.Load(), err)
		}
	})
}

func TestCrashBeforeSecondToolApprovalReusesFirstCompletedTool(t *testing.T) {
	workspace, stateDir := t.TempDir(), t.TempDir()
	readTool := &countedHostTool{name: "host_read_once", permissionClass: publictool.PermissionWorkspaceRead}
	netTool := &countedHostTool{name: "host_net_approval", permissionClass: publictool.PermissionNetwork}
	provider := &scriptedHostProvider{responses: []*publicmodel.ModelResponse{
		{Status: "completed", Output: []publicmodel.ResponseOutputItem{
			publicmodel.OutputFunctionCall{CallID: "c-read", Name: "host_read_once", Arguments: `{}`},
			publicmodel.OutputFunctionCall{CallID: "c-net", Name: "host_net_approval", Arguments: `{}`},
		}},
		hostTextResponse("both tools finished cleanly"),
	}}
	cfg := testProtocolConfig(runtimeTestConfig(workspace, stateDir, provider))
	cfg.Tools = []publictool.Registration{readTool.registration(), netTool.registration()}

	client, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := client.CreateSession(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := client.OpenSessionRuntime(context.Background(), saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	events := subscribeTestEvents(t, client, saved.ID)
	sub, err := rt.SubmitTurn(context.Background(), TurnRequest{
		Input:          mustSettingsTaskInput(t, "read then network"),
		PermissionMode: PermissionWorkspace,
	}, StartIfIdle)
	if err != nil {
		t.Fatal(err)
	}

	approval := waitForApprovalRequest(t, rt, events)
	if approval.Tool != "host_net_approval" {
		t.Fatalf("approval tool = %q, want host_net_approval", approval.Tool)
	}
	if readTool.calls.Load() != 1 || netTool.calls.Load() != 0 {
		t.Fatalf("unexpected counts before restart: read=%d net=%d", readTool.calls.Load(), netTool.calls.Load())
	}
	if err := rt.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := client.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	reopened, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close(context.Background()) })
	reopenedRT, err := reopened.OpenSessionRuntime(context.Background(), saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopenedRT.ResolveApprovalDecision(context.Background(), approval.ID, publictool.ApprovalAllowOnce); err != nil {
		t.Fatal(err)
	}
	res, err := reopenedRT.WaitTurn(context.Background(), sub.ExecutionID)
	if err != nil || res.Status != TaskCompleted {
		t.Fatalf("WaitTurn after restart = %#v, err=%v", res, err)
	}
	if readTool.calls.Load() != 1 {
		t.Fatalf("first completed tool was re-executed: calls=%d, want 1", readTool.calls.Load())
	}
	if netTool.calls.Load() != 1 {
		t.Fatalf("approved tool calls = %d, want 1", netTool.calls.Load())
	}
}

func TestResumedModelAttemptUsesDistinctRequestID(t *testing.T) {
	workspace, stateDir := t.TempDir(), t.TempDir()
	provider := &streamingRecoveryProvider{}
	cfg := testProtocolConfig(runtimeTestConfig(workspace, stateDir, provider))

	client, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := client.CreateSession(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := client.OpenSessionRuntime(context.Background(), saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctx1, cancel1 := context.WithCancel(context.Background())
	events1, err := rt.SubscribeEvents(ctx1, 0)
	if err != nil {
		t.Fatal(err)
	}
	var firstDeltaReqID string
	var wg1 sync.WaitGroup
	wg1.Add(1)
	go func() {
		defer wg1.Done()
		for ev := range events1 {
			if ev.Kind == EventModelStream && ev.Stream != nil && ev.Stream.Delta == "partial-before-crash" {
				firstDeltaReqID = ev.Stream.RequestID
			}
		}
	}()

	sub, err := rt.SubmitTurn(context.Background(), TurnRequest{
		Input:     mustSettingsTaskInput(t, "stream with recovery"),
		Execution: ExecutionOptions{ModelMaxAttempts: 1},
	}, StartIfIdle)
	if err != nil {
		t.Fatal(err)
	}
	paused, err := rt.WaitTurn(context.Background(), sub.ExecutionID)
	if err != nil || paused.Status != TaskPaused {
		t.Fatalf("first WaitTurn = %#v, err=%v", paused, err)
	}
	cancel1()
	wg1.Wait()
	_ = rt.Close(context.Background())
	_ = client.Close(context.Background())

	if paused.ModelFailure != nil {
		if delay := time.Until(paused.ModelFailure.RetryNotBefore); delay > 0 {
			time.Sleep(delay + 10*time.Millisecond)
		}
	}

	reopened, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close(context.Background()) })
	reopenedRT, err := reopened.OpenSessionRuntime(context.Background(), saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	events2, err := reopenedRT.SubscribeEvents(ctx2, 0)
	if err != nil {
		t.Fatal(err)
	}
	var secondDeltaReqID string
	var wg2 sync.WaitGroup
	wg2.Add(1)
	go func() {
		defer wg2.Done()
		for ev := range events2 {
			if ev.Kind == EventModelStream && ev.Stream != nil && ev.Stream.Delta == "recovered-answer" {
				secondDeltaReqID = ev.Stream.RequestID
			}
		}
	}()

	if _, err := reopenedRT.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	completed, err := reopenedRT.WaitTurn(context.Background(), sub.ExecutionID)
	if err != nil || completed.Status != TaskCompleted {
		t.Fatalf("recovered WaitTurn = %#v, err=%v", completed, err)
	}
	cancel2()
	wg2.Wait()

	if firstDeltaReqID == "" || secondDeltaReqID == "" {
		t.Fatalf("missing stream request IDs: first=%q second=%q", firstDeltaReqID, secondDeltaReqID)
	}
	if firstDeltaReqID == secondDeltaReqID {
		t.Fatalf("resumed attempt reused first attempt RequestID %q", firstDeltaReqID)
	}
}

func TestApprovalCommittedBeforeWakeResumesOnOpen(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	echo := &countedHostTool{name: "host_echo", permissionClass: publictool.PermissionNetwork}
	provider := &scriptedHostProvider{responses: []*publicmodel.ModelResponse{
		hostToolCallResponse("first", "host_echo", "{}"),
		hostToolCallResponse("second", "host_echo", "{}"),
		hostTextResponse("completed"),
	}}
	cfg := runtimeTestConfig(t.TempDir(), t.TempDir(), provider)
	cfg.Tools = []publictool.Registration{echo.registration()}
	first, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close(context.Background()) })
	saved, err := first.CreateSession(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := first.OpenSessionRuntime(ctx, saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	events := subscribeTestEvents(t, first, saved.ID)
	sub, err := rt.SubmitTurn(ctx, TurnRequest{Input: mustSettingsTaskInput(t, "run both"), PermissionMode: PermissionWorkspace}, StartIfIdle)
	if err != nil {
		t.Fatal(err)
	}
	approval := waitForApprovalRequest(t, rt, events)
	if err := rt.ResolveApprovalDecision(ctx, approval.ID, publictool.ApprovalAllowOnce); err != nil {
		t.Fatal(err)
	}
	var second agentruntime.PendingApproval
	for {
		select {
		case <-ctx.Done():
			t.Fatal("second approval did not become pending")
		case <-time.After(10 * time.Millisecond):
		}
		approvals, err := first.runtime.PendingToolApprovals(ctx, saved.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, candidate := range approvals {
			if candidate.ID != approval.ID {
				second = candidate
			}
		}
		first.mu.RLock()
		draining := first.queueDraining[saved.ID]
		first.mu.RUnlock()
		if second.ID != "" && !draining {
			break
		}
	}
	payload, err := json.Marshal(agentgraph.ToolApprovalResponse{Decision: publictool.ApprovalAllowOnce})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate stopping after the decision transaction, before the wakeup.
	inserted, err := first.sessions.AdmitToolApproval(ctx, saved.ID, cfg.Workspace, sub.ExecutionID, storage.GraphResumeInput{
		RunID: second.RunID, InvocationID: second.InvocationID, CallID: second.CallID, Payload: payload,
	}, nil)
	if err != nil || !inserted {
		t.Fatalf("record decision: inserted=%v error=%v", inserted, err)
	}
	if err := rt.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := first.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close(context.Background()) })
	recovery, err := reopened.OpenSessionRuntime(ctx, saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer recovery.Close(context.Background())
	result, err := recovery.WaitTurn(ctx, sub.ExecutionID)
	if err != nil || result.Status != TaskCompleted || echo.calls.Load() != 2 {
		t.Fatalf("result=%#v error=%v calls=%d", result, err, echo.calls.Load())
	}
}
