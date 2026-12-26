package core

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/evidence"
	iyruntime "inferyard/internal/runtime"
	"inferyard/studio/internal/inferyard"
)

const CaseSkipErrorCategory = "user_skipped"

type caseSkipContext struct {
	parent  context.Context
	done    chan struct{}
	mu      sync.Mutex
	err     error
	skipped bool
	stop    func() bool
}

func newCaseSkipContext(parent context.Context) *caseSkipContext {
	if parent == nil {
		parent = context.Background()
	}
	c := &caseSkipContext{parent: parent, done: make(chan struct{})}
	c.stop = context.AfterFunc(parent, func() {
		c.finish(parent.Err(), false)
	})
	return c
}

func (c *caseSkipContext) finish(err error, skipped bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return
	}
	if err == nil {
		err = context.Canceled
	}
	c.err = err
	c.skipped = skipped
	close(c.done)
}

func (c *caseSkipContext) triggerSkip() { c.finish(context.DeadlineExceeded, true) }

func (c *caseSkipContext) wasSkipped() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.skipped
}

func (c *caseSkipContext) cleanup() {
	if c.stop != nil {
		c.stop()
	}
}

func (c *caseSkipContext) Deadline() (time.Time, bool) { return c.parent.Deadline() }
func (c *caseSkipContext) Done() <-chan struct{}       { return c.done }
func (c *caseSkipContext) Value(key any) any           { return c.parent.Value(key) }
func (c *caseSkipContext) Err() error {
	c.mu.Lock()
	err := c.err
	c.mu.Unlock()
	if err != nil {
		return err
	}
	return c.parent.Err()
}

type caseSkipController struct {
	mu            sync.Mutex
	canSkip       bool
	activePhase   string
	activeCaseID  string
	pendingSkipID string
	genToken      uint64
	activeCancel  func()
}

func newCaseSkipController() *caseSkipController { return &caseSkipController{} }

func (c *caseSkipController) setAdapterSkipSupport(supported bool) {
	c.mu.Lock()
	c.canSkip = supported
	c.mu.Unlock()
}

func (c *caseSkipController) onLiveEvent(eventType string, payload map[string]any) {
	if c == nil || eventType != "trial_event" {
		return
	}
	row, ok := payload["row"].(map[string]any)
	if !ok || row == nil {
		return
	}
	evType := str(text(row["event_type"]))
	phase := str(text(row["phase"]))
	switch evType {
	case "request_started":
		caseID := str(text(obj(row["data"])["case_id"]))
		c.mu.Lock()
		c.activePhase = phase
		c.activeCaseID = caseID
		if c.pendingSkipID != "" && c.pendingSkipID != caseID {
			c.pendingSkipID = ""
		}
		c.mu.Unlock()
	case "request_finished":
		c.mu.Lock()
		c.activePhase = ""
		c.activeCaseID = ""
		c.pendingSkipID = ""
		c.mu.Unlock()
	}
}

func (c *caseSkipController) beginGenerate(cancel func()) uint64 {
	c.mu.Lock()
	c.genToken++
	tok := c.genToken
	c.activeCancel = cancel
	shouldSkip := c.canSkip && c.activePhase == "formal" && c.activeCaseID != "" && c.pendingSkipID == c.activeCaseID
	if shouldSkip {
		c.pendingSkipID = ""
	}
	c.mu.Unlock()
	if shouldSkip && cancel != nil {
		cancel()
	}
	return tok
}

func (c *caseSkipController) endGenerate(tok uint64) {
	c.mu.Lock()
	if c.genToken == tok {
		c.activeCancel = nil
	}
	c.mu.Unlock()
}

func (c *caseSkipController) canSkipNow() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.canSkip && c.activePhase == "formal" && c.activeCaseID != ""
}

func (c *caseSkipController) skip(caseID string) *ApiError {
	target := strings.TrimSpace(caseID)
	c.mu.Lock()
	if !c.canSkip {
		c.mu.Unlock()
		return Conflict("case_skip_unsupported")
	}
	if c.activePhase != "formal" || c.activeCaseID == "" || (target != "" && target != c.activeCaseID) {
		c.mu.Unlock()
		return Conflict("case_not_active")
	}
	cancel := c.activeCancel
	if cancel == nil {
		c.pendingSkipID = c.activeCaseID
	}
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (c *caseSkipController) adapterFactory() iyruntime.AdapterFactoryFunc {
	return func(cfg map[string]any, opts adapters.Options) (adapters.Adapter, error) {
		inner, err := adapters.BuildAdapter(cfg, opts)
		if err != nil {
			return nil, err
		}
		supported := !adapters.IsNative(inner) && !inner.HaltOnFailed()
		c.setAdapterSkipSupport(supported)
		return &skippableAdapter{Adapter: inner, ctrl: c, supported: supported}, nil
	}
}

type skippableAdapter struct {
	adapters.Adapter
	ctrl      *caseSkipController
	supported bool
}

func (a *skippableAdapter) Generate(
	ctx context.Context,
	body map[string]any,
	timeout time.Duration,
	emit adapters.EmitFunc,
	beforeSend adapters.BeforeSendFunc,
) (map[string]any, error) {
	if !a.supported || a.ctrl == nil {
		return a.Adapter.Generate(ctx, body, timeout, emit, beforeSend)
	}
	skipCtx := newCaseSkipContext(ctx)
	defer skipCtx.cleanup()
	tok := a.ctrl.beginGenerate(skipCtx.triggerSkip)
	defer a.ctrl.endGenerate(tok)
	term, err := a.Adapter.Generate(skipCtx, body, timeout, emit, beforeSend)
	if err == nil && skipCtx.wasSkipped() && (ctx == nil || ctx.Err() == nil) && term != nil {
		if term["execution_state"] == "failed" && term["error_category"] == "total_timeout" {
			term["error_category"] = CaseSkipErrorCategory
		}
	}
	return term, err
}

func mapString(m map[string]any, key string) string { s, _ := m[key].(string); return s }

type liveInboxEvent struct {
	inferyard.LiveEvent
	rowMap map[string]any
}
type liveEventInbox struct {
	mu     sync.Mutex
	events []liveInboxEvent
	wake   chan struct{}
}

func newLiveEventInbox() *liveEventInbox { return &liveEventInbox{wake: make(chan struct{}, 1)} }
func (q *liveEventInbox) drain() []liveInboxEvent {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := q.events
	q.events = nil
	return out
}
func enqueueLiveInboxEvent(inbox *liveEventInbox, kind string, payload map[string]any) {
	ev := liveInboxEvent{LiveEvent: inferyard.LiveEvent{Kind: kind, RunID: mapString(payload, "run_id"), RunPath: mapString(payload, "run_path"), TrialID: mapString(payload, "trial_id"), Completed: int(int64Val(integer(payload["completed"])))}}
	switch r := payload["row"].(type) {
	case nil:
	case map[string]any:
		ev.rowMap = r
	case json.RawMessage:
		ev.Row = slices.Clone(r)
	case []byte:
		ev.Row = slices.Clone(r)
	default:
		ev.Row, _ = json.Marshal(r)
	}
	inbox.mu.Lock()
	inbox.events = append(inbox.events, ev)
	inbox.mu.Unlock()
	select {
	case inbox.wake <- struct{}{}:
	default:
	}
}
func newInboxLiveEmitter(inbox *liveEventInbox) *evidence.LiveEventEmitter {
	return newInboxLiveEmitterWithSkipper(inbox, nil)
}

func newInboxLiveEmitterWithSkipper(inbox *liveEventInbox, skipper *caseSkipController) *evidence.LiveEventEmitter {
	return evidence.NewLiveEventEmitter(func(eventType string, payload map[string]any) {
		kind := cmp.Or(eventType, mapString(payload, "kind"))
		if kind == "" {
			return
		}
		if skipper != nil {
			skipper.onLiveEvent(kind, payload)
		}
		enqueueLiveInboxEvent(inbox, kind, payload)
	})
}

func (s *Service) SkipCase(taskID, caseID string) (RunTask, *ApiError) {
	s.mu.Lock()
	i := slices.IndexFunc(s.runs, func(t *runEntry) bool { return t.Task.TaskId == taskID })
	if i < 0 {
		s.mu.Unlock()
		return RunTask{}, Err("not_found")
	}
	t := s.runs[i]
	if terminal(t.Task.State) || t.Task.Queued || t.Task.State == "cancelling" {
		s.mu.Unlock()
		return RunTask{}, Conflict("invalid_state")
	}
	if t.Task.AgentBench != nil || t.skipper == nil {
		s.mu.Unlock()
		return RunTask{}, Conflict("case_skip_unsupported")
	}
	skipper := t.skipper
	snap := clone(t.Task)
	s.mu.Unlock()

	if err := skipper.skip(caseID); err != nil {
		return RunTask{}, err
	}
	return snap, nil
}
