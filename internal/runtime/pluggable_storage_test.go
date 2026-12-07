package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterlune/luneCore/internal/session"
	publicmodel "github.com/afterlune/luneCore/model"
	"github.com/afterlune/luneCore/storage"
	publictool "github.com/afterlune/luneCore/tool"
	graph "github.com/afterlune/luneGraph"
	"github.com/afterlune/luneGraph/checkpoint/memory"
)

type fencedSessionStore struct {
	*session.Store
	mu             sync.Mutex
	minEpoch       map[string]int64
	observedEpochs []int64
}

func newFencedSessionStore(t *testing.T) *fencedSessionStore {
	t.Helper()
	store, err := session.Open(t.TempDir() + "/shared-sessions.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return &fencedSessionStore{
		Store:    store,
		minEpoch: make(map[string]int64),
	}
}

func (s *fencedSessionStore) SetMinEpoch(sessionID string, epoch int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if epoch > s.minEpoch[sessionID] {
		s.minEpoch[sessionID] = epoch
	}
}

func (s *fencedSessionStore) checkWrite(ctx context.Context, sessionID string) error {
	epoch, ok := storage.LeaseEpochFromContext(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if ok {
		s.observedEpochs = append(s.observedEpochs, epoch)
	}
	if min := s.minEpoch[sessionID]; min > 0 && (!ok || epoch < min) {
		return storage.ErrLeaseLost
	}
	return nil
}

func (s *fencedSessionStore) Close() error { return nil }

func (s *fencedSessionStore) AppendRuntimeEvent(ctx context.Context, sessionID string, payload json.RawMessage) (int64, error) {
	if err := s.checkWrite(ctx, sessionID); err != nil {
		return 0, err
	}
	return s.Store.AppendRuntimeEvent(ctx, sessionID, payload)
}

func (s *fencedSessionStore) CompleteQueuedTurn(ctx context.Context, sessionID, queueID, executionID, status string, response, history, modelContext json.RawMessage, contextKey string, event json.RawMessage, agentContext json.RawMessage) (int64, error) {
	if err := s.checkWrite(ctx, sessionID); err != nil {
		return 0, err
	}
	return s.Store.CompleteQueuedTurn(ctx, sessionID, queueID, executionID, status, response, history, modelContext, contextKey, event, agentContext)
}

func (s *fencedSessionStore) PauseQueuedTurnWithReason(ctx context.Context, sessionID, queueID, executionID, status, budgetReason string, event, modelFailure json.RawMessage) (int64, error) {
	if err := s.checkWrite(ctx, sessionID); err != nil {
		return 0, err
	}
	return s.Store.PauseQueuedTurnWithReason(ctx, sessionID, queueID, executionID, status, budgetReason, event, modelFailure)
}

func (s *fencedSessionStore) SetQueuedTurnStatusWithEvent(ctx context.Context, sessionID, queueID, status string, event json.RawMessage) (int64, error) {
	if err := s.checkWrite(ctx, sessionID); err != nil {
		return 0, err
	}
	return s.Store.SetQueuedTurnStatusWithEvent(ctx, sessionID, queueID, status, event)
}

type sharedGraphStore struct {
	inner          *memory.Store[json.RawMessage]
	mu             sync.Mutex
	minEpoch       map[string]int64
	observedEpochs []int64
}

func newSharedGraphStore(t *testing.T) *sharedGraphStore {
	t.Helper()
	store, err := memory.New(func(s json.RawMessage) (json.RawMessage, error) {
		return append(json.RawMessage(nil), s...), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return &sharedGraphStore{
		inner:    store,
		minEpoch: make(map[string]int64),
	}
}

func (s *sharedGraphStore) SetMinEpoch(runID string, epoch int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if epoch > s.minEpoch[runID] {
		s.minEpoch[runID] = epoch
	}
}

func (s *sharedGraphStore) checkWrite(ctx context.Context, runID string) error {
	epoch, ok := storage.LeaseEpochFromContext(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if ok {
		s.observedEpochs = append(s.observedEpochs, epoch)
	}
	if min := s.minEpoch[runID]; min > 0 && (!ok || epoch < min) {
		return storage.ErrLeaseLost
	}
	return nil
}

func (s *sharedGraphStore) Create(ctx context.Context, cp graph.Checkpoint[json.RawMessage]) error {
	if err := s.checkWrite(ctx, cp.RunID); err != nil {
		return err
	}
	return s.inner.Create(ctx, cp)
}

func (s *sharedGraphStore) Load(ctx context.Context, runID string) (graph.Checkpoint[json.RawMessage], error) {
	return s.inner.Load(ctx, runID)
}

func (s *sharedGraphStore) LoadHeader(ctx context.Context, runID string) (graph.Header, error) {
	return s.inner.LoadHeader(ctx, runID)
}

func (s *sharedGraphStore) Commit(ctx context.Context, expected uint64, change graph.Change[json.RawMessage]) error {
	if err := s.checkWrite(ctx, change.Header.RunID); err != nil {
		return err
	}
	return s.inner.Commit(ctx, expected, change)
}

func (s *sharedGraphStore) Delete(ctx context.Context, runID string) error {
	if err := s.checkWrite(ctx, runID); err != nil {
		return err
	}
	return s.inner.Delete(ctx, runID)
}

func (s *sharedGraphStore) Close() error { return nil }

type inMemoryBrokerSub struct {
	broker    *inMemoryEventBroker
	sessionID string
	live      chan json.RawMessage
	changed   chan struct{}
	once      sync.Once
}

func (s *inMemoryBrokerSub) Live() <-chan json.RawMessage { return s.live }
func (s *inMemoryBrokerSub) Changed() <-chan struct{}     { return s.changed }
func (s *inMemoryBrokerSub) Close() error {
	s.once.Do(func() {
		s.broker.remove(s.sessionID, s)
		close(s.live)
		close(s.changed)
	})
	return nil
}

type inMemoryEventBroker struct {
	mu   sync.Mutex
	subs map[string]map[*inMemoryBrokerSub]struct{}
}

func newInMemoryEventBroker() *inMemoryEventBroker {
	return &inMemoryEventBroker{subs: make(map[string]map[*inMemoryBrokerSub]struct{})}
}

func (b *inMemoryEventBroker) Subscribe(_ context.Context, sessionID string) (storage.EventSubscription, error) {
	sub := &inMemoryBrokerSub{
		broker:    b,
		sessionID: sessionID,
		live:      make(chan json.RawMessage, 64),
		changed:   make(chan struct{}, 1),
	}
	b.mu.Lock()
	if b.subs[sessionID] == nil {
		b.subs[sessionID] = make(map[*inMemoryBrokerSub]struct{})
	}
	b.subs[sessionID][sub] = struct{}{}
	b.mu.Unlock()
	return sub, nil
}

func (b *inMemoryEventBroker) remove(sessionID string, sub *inMemoryBrokerSub) {
	b.mu.Lock()
	if m := b.subs[sessionID]; m != nil {
		delete(m, sub)
		if len(m) == 0 {
			delete(b.subs, sessionID)
		}
	}
	b.mu.Unlock()
}

func (b *inMemoryEventBroker) PublishLive(_ context.Context, sessionID string, payload json.RawMessage) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for sub := range b.subs[sessionID] {
		select {
		case sub.live <- append(json.RawMessage(nil), payload...):
		default:
		}
	}
	return nil
}

func (b *inMemoryEventBroker) NotifyDurable(_ context.Context, sessionID string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for sub := range b.subs[sessionID] {
		select {
		case sub.changed <- struct{}{}:
		default:
		}
	}
	return nil
}

func (b *inMemoryEventBroker) Close() error { return nil }

type inMemoryLease struct {
	guard     *inMemoryLeaseGuard
	sessionID string
	epoch     int64
	lost      chan struct{}
	lostOnce  sync.Once
	released  atomic.Bool
}

func (l *inMemoryLease) SessionID() string     { return l.sessionID }
func (l *inMemoryLease) Epoch() int64          { return l.epoch }
func (l *inMemoryLease) Lost() <-chan struct{} { return l.lost }
func (l *inMemoryLease) Release(context.Context) error {
	if l.released.Swap(true) {
		return nil
	}
	l.guard.release(l)
	return nil
}
func (l *inMemoryLease) markLost() {
	l.lostOnce.Do(func() { close(l.lost) })
}

type inMemoryLeaseGuard struct {
	mu     sync.Mutex
	active map[string]*inMemoryLease
	epoch  map[string]int64
}

func newInMemoryLeaseGuard() *inMemoryLeaseGuard {
	return &inMemoryLeaseGuard{
		active: make(map[string]*inMemoryLease),
		epoch:  make(map[string]int64),
	}
}

func (g *inMemoryLeaseGuard) AcquireSession(_ context.Context, sessionID string) (storage.Lease, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if cur := g.active[sessionID]; cur != nil {
		return nil, fmt.Errorf("%w: %s", storage.ErrSessionInUse, sessionID)
	}
	g.epoch[sessionID]++
	lease := &inMemoryLease{
		guard:     g,
		sessionID: sessionID,
		epoch:     g.epoch[sessionID],
		lost:      make(chan struct{}),
	}
	g.active[sessionID] = lease
	return lease, nil
}

func (g *inMemoryLeaseGuard) release(l *inMemoryLease) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.active[l.sessionID] == l {
		delete(g.active, l.sessionID)
	}
}

func (g *inMemoryLeaseGuard) Revoke(sessionID string) {
	g.mu.Lock()
	lease := g.active[sessionID]
	if lease != nil {
		delete(g.active, sessionID)
		g.epoch[sessionID]++
	}
	g.mu.Unlock()
	if lease != nil {
		lease.markLost()
	}
}

func (g *inMemoryLeaseGuard) WaitReleased(t *testing.T, sessionID string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		g.mu.Lock()
		active := g.active[sessionID]
		g.mu.Unlock()
		if active == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for lease release on session %s", sessionID)
}

func (g *inMemoryLeaseGuard) ActiveEpoch(sessionID string) int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	if cur := g.active[sessionID]; cur != nil {
		return cur.epoch
	}
	return 0
}

type inMemoryControlChannel struct {
	mu   sync.Mutex
	subs map[uint64]chan storage.ControlSignal
	next uint64
}

func newInMemoryControlChannel() *inMemoryControlChannel {
	return &inMemoryControlChannel{subs: make(map[uint64]chan storage.ControlSignal)}
}

func (c *inMemoryControlChannel) PublishControl(_ context.Context, sig storage.ControlSignal) error {
	c.mu.Lock()
	targets := maps.Clone(c.subs)
	c.mu.Unlock()
	for _, ch := range targets {
		select {
		case ch <- sig:
		default:
		}
	}
	return nil
}

func (c *inMemoryControlChannel) SubscribeControl(context.Context) (<-chan storage.ControlSignal, func(), error) {
	c.mu.Lock()
	c.next++
	id := c.next
	ch := make(chan storage.ControlSignal, 16)
	c.subs[id] = ch
	c.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			c.mu.Lock()
			delete(c.subs, id)
			c.mu.Unlock()
			close(ch)
		})
	}, nil
}

type crossInstanceStreamingProvider struct {
	mu    sync.Mutex
	calls int
}

func (*crossInstanceStreamingProvider) Name() string { return "host" }

func (p *crossInstanceStreamingProvider) CreateResponse(ctx context.Context, req publicmodel.ModelRequest, profile publicmodel.ModelProfile) (*publicmodel.ModelResponse, error) {
	return p.StreamResponse(ctx, req, profile, nil)
}

func (p *crossInstanceStreamingProvider) StreamResponse(_ context.Context, _ publicmodel.ModelRequest, _ publicmodel.ModelProfile, emit func(publicmodel.ModelStreamEvent) error) (*publicmodel.ModelResponse, error) {
	p.mu.Lock()
	p.calls++
	call := p.calls
	p.mu.Unlock()

	if call == 1 {
		resp := hostToolCallResponse("cross-call-1", "host_echo", `{}`)
		if emit != nil {
			_ = emit(publicmodel.ModelStreamEvent{Type: publicmodel.ModelStreamCompleted, Response: resp})
		}
		return resp, nil
	}
	if emit != nil {
		_ = emit(publicmodel.ModelStreamEvent{Type: publicmodel.ModelStreamTextDelta, Delta: "cross-instance-delta"})
	}
	resp := hostTextResponse("done after cross-instance takeover")
	if emit != nil {
		_ = emit(publicmodel.ModelStreamEvent{Type: publicmodel.ModelStreamCompleted, Response: resp})
	}
	return resp, nil
}

type blockingCancelProvider struct {
	started  chan struct{}
	canceled chan struct{}
	once     sync.Once
}

func (*blockingCancelProvider) Name() string { return "host" }

func (p *blockingCancelProvider) CreateResponse(ctx context.Context, _ publicmodel.ModelRequest, _ publicmodel.ModelProfile) (*publicmodel.ModelResponse, error) {
	p.once.Do(func() { close(p.started) })
	<-ctx.Done()
	select {
	case <-p.canceled:
	default:
		close(p.canceled)
	}
	return nil, ctx.Err()
}

func (p *blockingCancelProvider) StreamResponse(ctx context.Context, req publicmodel.ModelRequest, profile publicmodel.ModelProfile, _ func(publicmodel.ModelStreamEvent) error) (*publicmodel.ModelResponse, error) {
	return p.CreateResponse(ctx, req, profile)
}

type blockingOnceThenTextProvider struct {
	started  chan struct{}
	canceled chan struct{}
	once     sync.Once
	mu       sync.Mutex
	calls    int
	gate     chan struct{}
}

func (*blockingOnceThenTextProvider) Name() string { return "host" }

func (p *blockingOnceThenTextProvider) CreateResponse(ctx context.Context, req publicmodel.ModelRequest, profile publicmodel.ModelProfile) (*publicmodel.ModelResponse, error) {
	return p.StreamResponse(ctx, req, profile, nil)
}

func (p *blockingOnceThenTextProvider) StreamResponse(ctx context.Context, _ publicmodel.ModelRequest, _ publicmodel.ModelProfile, emit func(publicmodel.ModelStreamEvent) error) (*publicmodel.ModelResponse, error) {
	p.mu.Lock()
	p.calls++
	call := p.calls
	p.mu.Unlock()

	if call == 1 && p.started != nil {
		p.once.Do(func() { close(p.started) })
		<-ctx.Done()
		if p.canceled != nil {
			select {
			case <-p.canceled:
			default:
				close(p.canceled)
			}
		}
		return nil, ctx.Err()
	}
	if p.gate != nil {
		select {
		case <-p.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	resp := hostTextResponse("recovered-ok")
	if emit != nil {
		_ = emit(publicmodel.ModelStreamEvent{Type: publicmodel.ModelStreamCompleted, Response: resp})
	}
	return resp, nil
}

func newPluggableCore(t *testing.T, sharedWorkspace string, provider publicmodel.Provider, ss storage.SessionStore, gs storage.GraphStore, eb storage.EventBroker, lg storage.LeaseGuard, cc storage.ControlChannel, tools ...publictool.Registration) *Core {
	t.Helper()
	cfg := testProtocolConfig(Config{
		Workspace:      sharedWorkspace,
		StateDir:       t.TempDir(),
		Memory:         MemoryConfig{Disabled: true},
		SessionStore:   ss,
		GraphStore:     gs,
		EventBroker:    eb,
		LeaseGuard:     lg,
		ControlChannel: cc,
		ModelConfig: &publicmodel.Config{
			Providers:      map[string]publicmodel.ProviderConfig{"host": {Protocol: "responses"}},
			Profiles:       map[string]publicmodel.ModelProfile{"host": {Provider: "host", Model: "test-model"}},
			DefaultProfile: "host",
		},
		ModelProviders: map[string]publicmodel.Provider{"host": provider},
		Tools:          tools,
	})
	core, err := New(cfg)
	if err != nil {
		t.Fatalf("New pluggable Core: %v", err)
	}
	t.Cleanup(func() { _ = core.Shutdown(context.Background()) })
	return core
}

func TestPluggableStorageCrossInstanceApprovalTakeover(t *testing.T) {
	workspace := t.TempDir()
	ss := newFencedSessionStore(t)
	gs := newSharedGraphStore(t)
	broker := newInMemoryEventBroker()
	leases := newInMemoryLeaseGuard()
	control := newInMemoryControlChannel()

	echoTool := &countedHostTool{name: "host_echo", permissionClass: publictool.PermissionNetwork}
	provider := &crossInstanceStreamingProvider{}

	coreA := newPluggableCore(t, workspace, provider, ss, gs, broker, leases, control, echoTool.registration())
	coreB := newPluggableCore(t, workspace, provider, ss, gs, broker, leases, control, echoTool.registration())

	saved, err := coreA.CreateSession(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}

	// Persistent subscriber (representing gateway subscribed alongside Core A) watches broker across takeover.
	brokerSub, err := broker.Subscribe(context.Background(), saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer brokerSub.Close()

	rtA, err := coreA.OpenSessionRuntime(context.Background(), saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	eventsA, err := rtA.SubscribeEvents(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	sub, err := rtA.SubmitTurn(context.Background(), TurnRequest{
		Input:          mustSettingsTaskInput(t, "cross instance approval"),
		PermissionMode: PermissionWorkspace,
	}, StartIfIdle)
	if err != nil {
		t.Fatal(err)
	}
	approval := waitForApprovalRequest(t, rtA, eventsA)
	// Core A releases its session handle/lease while paused awaiting approval.
	if err := rtA.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	leases.WaitReleased(t, saved.ID, 3*time.Second)

	// Core B takes over with the higher epoch and resolves the approval.
	rtB, err := coreB.OpenSessionRuntime(context.Background(), saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rtB.Close(context.Background())

	pendingB, err := rtB.PendingRequests(context.Background())
	if err != nil || len(pendingB) != 1 || pendingB[0].Approval == nil || pendingB[0].Approval.ID != approval.ID {
		t.Fatalf("Core B pending requests = %#v, err=%v", pendingB, err)
	}
	if err := rtB.ResolveApprovalDecision(context.Background(), approval.ID, publictool.ApprovalAllowOnce); err != nil {
		t.Fatal(err)
	}
	res, err := rtB.WaitTurn(context.Background(), sub.ExecutionID)
	if err != nil || res.Status != TaskCompleted || echoTool.calls.Load() != 1 {
		t.Fatalf("Core B WaitTurn = %#v calls=%d err=%v", res, echoTool.calls.Load(), err)
	}

	// Confirm Core B emitted live delta and durable notification over EventBroker.
	gotLiveDelta := false
	gotDurableCompleted := false
	deadline := time.After(3 * time.Second)
	var cursor int64
	for !gotLiveDelta || !gotDurableCompleted {
		select {
		case raw := <-brokerSub.Live():
			var ev Event
			if json.Unmarshal(raw, &ev) == nil && ev.Stream != nil && ev.Stream.Delta == "cross-instance-delta" {
				gotLiveDelta = true
			}
		case <-brokerSub.Changed():
			events, err := ss.RuntimeEventsAfter(context.Background(), saved.ID, cursor, 100)
			if err == nil {
				for _, item := range events {
					cursor = item.Cursor
					var ev Event
					if json.Unmarshal(item.Payload, &ev) == nil && ev.Kind == EventTaskFinished && ev.Status == TaskCompleted {
						gotDurableCompleted = true
					}
				}
			}
		case <-deadline:
			t.Fatalf("timed out awaiting broker fanout: gotLiveDelta=%t gotDurableCompleted=%t", gotLiveDelta, gotDurableCompleted)
		}
	}
}

func TestLeaseGuardFencingAndLossCancellation(t *testing.T) {
	t.Run("lease_loss_cancels_inflight_and_propagates_epoch", func(t *testing.T) {
		workspace := t.TempDir()
		ss := newFencedSessionStore(t)
		gs := newSharedGraphStore(t)
		broker := newInMemoryEventBroker()
		leases := newInMemoryLeaseGuard()
		provider := &blockingCancelProvider{
			started:  make(chan struct{}),
			canceled: make(chan struct{}),
		}
		core := newPluggableCore(t, workspace, provider, ss, gs, broker, leases, nil)
		saved, err := core.CreateSession(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		rt, err := core.OpenSessionRuntime(context.Background(), saved.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer rt.Close(context.Background())

		sub, err := rt.SubmitTurn(context.Background(), TurnRequest{
			Input: mustSettingsTaskInput(t, "run until lease revoked"),
		}, StartIfIdle)
		if err != nil {
			t.Fatal(err)
		}

		select {
		case <-provider.started:
		case <-time.After(3 * time.Second):
			t.Fatal("provider did not start")
		}
		leases.Revoke(saved.ID)

		select {
		case <-provider.canceled:
		case <-time.After(3 * time.Second):
			t.Fatal("revoking lease did not cancel active execution")
		}
		if res, err := rt.WaitTurn(context.Background(), sub.ExecutionID); err != nil || res.Status != TaskPaused {
			t.Fatalf("WaitTurn after lease loss = (%#v, %v), want paused", res, err)
		}

		gs.mu.Lock()
		graphEpochs := append([]int64(nil), gs.observedEpochs...)
		gs.mu.Unlock()
		ss.mu.Lock()
		sessionEpochs := append([]int64(nil), ss.observedEpochs...)
		ss.mu.Unlock()
		if len(graphEpochs) == 0 || graphEpochs[0] != 1 {
			t.Fatalf("expected GraphStore lease epoch 1, got %v", graphEpochs)
		}
		if len(sessionEpochs) == 0 || sessionEpochs[0] != 1 {
			t.Fatalf("expected SessionStore lease epoch 1, got %v", sessionEpochs)
		}
	})

	t.Run("fencing_rejects_stale_epoch_writes", func(t *testing.T) {
		ss := newFencedSessionStore(t)
		gs := newSharedGraphStore(t)

		ss.SetMinEpoch("s1", 2)
		gs.SetMinEpoch("run-1", 2)
		staleCtx := storage.WithLeaseEpoch(context.Background(), 1)

		if _, err := ss.AppendRuntimeEvent(staleCtx, "s1", json.RawMessage(`{"kind":"test"}`)); !errors.Is(err, storage.ErrLeaseLost) {
			t.Fatalf("SessionStore stale epoch err = %v, want ErrLeaseLost", err)
		}
		if err := gs.Create(staleCtx, graph.Checkpoint[json.RawMessage]{
			FormatVersion: graph.CheckpointFormatVersion,
			RunID:         "run-1",
			DefinitionID:  "d1",
			Revision:      1,
		}); !errors.Is(err, storage.ErrLeaseLost) {
			t.Fatalf("GraphStore stale epoch err = %v, want ErrLeaseLost", err)
		}
	})

	t.Run("original_worker_recovers_after_lease_loss_and_takeover", func(t *testing.T) {
		workspace := t.TempDir()
		ss := newFencedSessionStore(t)
		gs := newSharedGraphStore(t)
		broker := newInMemoryEventBroker()
		leases := newInMemoryLeaseGuard()

		providerA := &blockingOnceThenTextProvider{
			started:  make(chan struct{}),
			canceled: make(chan struct{}),
		}
		gateB := make(chan struct{})
		startedB := make(chan struct{})
		providerB := &blockingOnceThenTextProvider{
			gate: gateB,
		}
		// Reuse startedB only as signal via second gated provider? Wrap providerB? No, keep providerB simple and use gate.
		_ = startedB

		coreA := newPluggableCore(t, workspace, providerA, ss, gs, broker, leases, nil)
		coreB := newPluggableCore(t, workspace, providerB, ss, gs, broker, leases, nil)

		saved, err := coreA.CreateSession(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		rtA, err := coreA.OpenSessionRuntime(context.Background(), saved.ID)
		if err != nil {
			t.Fatal(err)
		}

		sub1, err := rtA.SubmitTurn(context.Background(), TurnRequest{
			Input: mustSettingsTaskInput(t, "block then lose lease"),
		}, StartIfIdle)
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-providerA.started:
		case <-time.After(3 * time.Second):
			t.Fatal("providerA did not start")
		}

		leases.Revoke(saved.ID)
		select {
		case <-providerA.canceled:
		case <-time.After(3 * time.Second):
			t.Fatal("revoking lease did not cancel Core A")
		}
		if res1, err := rtA.WaitTurn(context.Background(), sub1.ExecutionID); err != nil || res1.Status != TaskPaused {
			t.Fatalf("coreA WaitTurn(sub1) = (%#v, %v), want paused", res1, err)
		}

		// Core B takes over and resumes sub1, keeping it active while Core A closes rtA.
		rtB, err := coreB.OpenSessionRuntime(context.Background(), saved.ID)
		if err != nil {
			t.Fatalf("coreB.OpenSessionRuntime = %v", err)
		}
		epochB := leases.ActiveEpoch(saved.ID)
		if epochB <= 1 {
			t.Fatalf("coreB lease epoch = %d, want > 1", epochB)
		}
		subB, err := rtB.Recover(context.Background())
		if err != nil {
			t.Fatalf("coreB.Recover = %v", err)
		}

		// Closing rtA while Core B has an active/queued turn in store must still evict Core A's lost lease.
		if err := rtA.Close(context.Background()); err != nil {
			t.Fatalf("rtA.Close after lease loss: %v", err)
		}

		close(gateB)
		resB, err := rtB.WaitTurn(context.Background(), subB.ExecutionID)
		if err != nil || resB.Status != TaskCompleted {
			t.Fatalf("coreB WaitTurn = (%#v, %v), want completed", resB, err)
		}
		if err := rtB.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		leases.WaitReleased(t, saved.ID, 3*time.Second)

		// Now Core A opens the same session again without restarting Core A.
		rtA2, err := coreA.OpenSessionRuntime(context.Background(), saved.ID)
		if err != nil {
			t.Fatalf("coreA reopen after takeover: %v", err)
		}
		epochA2 := leases.ActiveEpoch(saved.ID)
		if epochA2 <= epochB {
			t.Fatalf("coreA reopened lease epoch = %d, want > %d", epochA2, epochB)
		}

		// Also verify refreshing a lost lease in place while an existing SessionRuntime handle remains open.
		leases.Revoke(saved.ID)
		rtA3, err := coreA.OpenSessionRuntime(context.Background(), saved.ID)
		if err != nil {
			t.Fatalf("coreA in-place refresh after lease loss: %v", err)
		}
		defer rtA3.Close(context.Background())
		_ = rtA2.Close(context.Background())
		if refreshedEpoch := leases.ActiveEpoch(saved.ID); refreshedEpoch <= epochA2 {
			t.Fatalf("coreA refreshed lease epoch = %d, want > %d", refreshedEpoch, epochA2)
		}

		subA2, err := rtA3.SubmitTurn(context.Background(), TurnRequest{
			Input: mustSettingsTaskInput(t, "new turn on original Core A"),
		}, StartIfIdle)
		if err != nil {
			t.Fatalf("submit after recovery: %v", err)
		}
		resA2, err := rtA3.WaitTurn(context.Background(), subA2.ExecutionID)
		if err != nil || resA2.Status != TaskCompleted {
			t.Fatalf("WaitTurn after Core A recovery = (%#v, %v), want completed (sub1=%s)", resA2, err, sub1.ExecutionID)
		}
	})
}

func TestControlChannelRemoteInterrupt(t *testing.T) {
	workspace := t.TempDir()
	ss := newFencedSessionStore(t)
	gs := newSharedGraphStore(t)
	broker := newInMemoryEventBroker()
	leases := newInMemoryLeaseGuard()
	control := newInMemoryControlChannel()

	provider := &blockingCancelProvider{
		started:  make(chan struct{}),
		canceled: make(chan struct{}),
	}
	coreA := newPluggableCore(t, workspace, provider, ss, gs, broker, leases, control)
	coreB := newPluggableCore(t, workspace, provider, ss, gs, broker, leases, control)

	saved, err := coreA.CreateSession(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	rtA, err := coreA.OpenSessionRuntime(context.Background(), saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rtA.Close(context.Background())

	sub, err := rtA.SubmitTurn(context.Background(), TurnRequest{
		Input: mustSettingsTaskInput(t, "block until remote interrupt"),
	}, StartIfIdle)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-provider.started:
	case <-time.After(3 * time.Second):
		t.Fatal("provider did not start on Core A")
	}

	// Core B sees the active turn in the shared SessionStore and signals Core A via ControlChannel.
	accepted, err := coreB.interruptExecution(context.Background(), saved.ID, sub.ExecutionID)
	if err != nil || !accepted {
		t.Fatalf("Core B remote interrupt = (%t, %v), want (true, nil)", accepted, err)
	}

	select {
	case <-provider.canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("ControlChannel interrupt did not cancel Core A")
	}

	res, err := rtA.WaitTurn(context.Background(), sub.ExecutionID)
	if err != nil || res.Status != TaskCancelled {
		t.Fatalf("WaitTurn after remote interrupt = %#v, err=%v", res, err)
	}
}
