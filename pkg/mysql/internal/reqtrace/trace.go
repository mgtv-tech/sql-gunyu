package reqtrace

import (
	"context"
	"errors"
	"sync"
	"time"
)

type contextKey struct{}

// Trace records sanitized per-request stage timings and singleflight role
// diagnostics for latency and timeout investigation. All methods are nil-safe
// and safe for concurrent access within a single request.
type Trace struct {
	mu               sync.Mutex
	requestID        string
	entry            string
	parentCtxState   string
	poolWait         time.Duration
	connHold         time.Duration
	metadataLoad     time.Duration
	singleflightWait time.Duration
	singleflightRole string
	costCompute      time.Duration
}

// Snapshot is an immutable point-in-time view of a Trace.
type Snapshot struct {
	RequestID        string
	Entry            string
	ParentCtxState   string
	PoolWait         time.Duration
	ConnHold         time.Duration
	MetadataLoad     time.Duration
	SingleflightWait time.Duration
	SingleflightRole string
	CostCompute      time.Duration
}

// New creates a new request trace with a sanitized request identifier and entry name.
func New(requestID, entry string) *Trace {
	return &Trace{
		requestID: requestID,
		entry:     entry,
	}
}

// WithTrace attaches trace to ctx.
func WithTrace(ctx context.Context, trace *Trace) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if trace == nil {
		return ctx
	}
	return context.WithValue(ctx, contextKey{}, trace)
}

// FromContext extracts an attached Trace, or returns nil when tracing is inactive.
func FromContext(ctx context.Context) *Trace {
	if ctx == nil {
		return nil
	}
	t, _ := ctx.Value(contextKey{}).(*Trace)
	return t
}

// SetEntry sets the entry point name if not already populated.
func (t *Trace) SetEntry(entry string) {
	if t == nil || entry == "" {
		return
	}
	t.mu.Lock()
	if t.entry == "" {
		t.entry = entry
	}
	t.mu.Unlock()
}

// RecordPoolWait adds connection-pool acquisition wait duration.
func (t *Trace) RecordPoolWait(d time.Duration) {
	if t == nil || d <= 0 {
		return
	}
	t.mu.Lock()
	t.poolWait += d
	t.mu.Unlock()
}

// RecordConnHold adds pinned-connection hold duration.
func (t *Trace) RecordConnHold(d time.Duration) {
	if t == nil || d <= 0 {
		return
	}
	t.mu.Lock()
	t.connHold += d
	t.mu.Unlock()
}

// AddMetadataLoad adds table metadata/statistics load duration.
func (t *Trace) AddMetadataLoad(d time.Duration) {
	if t == nil || d <= 0 {
		return
	}
	t.mu.Lock()
	t.metadataLoad += d
	t.mu.Unlock()
}

// AddSingleflightWait adds duration spent waiting on another request's in-flight load.
func (t *Trace) AddSingleflightWait(role string, d time.Duration) {
	if t == nil {
		return
	}
	t.mu.Lock()
	if d > 0 {
		t.singleflightWait += d
	}
	if role != "" {
		t.singleflightRole = role
	}
	t.mu.Unlock()
}

// RecordSingleflightRole records whether this request acted as a singleflight leader or follower.
func (t *Trace) RecordSingleflightRole(role string) {
	if t == nil || role == "" {
		return
	}
	t.mu.Lock()
	if t.singleflightRole == "" || role == "leader" {
		t.singleflightRole = role
	}
	t.mu.Unlock()
}

// RecordCostCompute adds offline rule/what-if cost computation duration.
func (t *Trace) RecordCostCompute(d time.Duration) {
	if t == nil || d <= 0 {
		return
	}
	t.mu.Lock()
	t.costCompute += d
	t.mu.Unlock()
}

// RecordParentCtx captures the state of the caller's context.
func (t *Trace) RecordParentCtx(ctx context.Context) {
	if t == nil {
		return
	}
	state := ContextState(ctx)
	t.mu.Lock()
	t.parentCtxState = state
	t.mu.Unlock()
}

// ContextState returns a stable, sanitized description of ctx.Err().
func ContextState(ctx context.Context) string {
	if ctx == nil {
		return "nil"
	}
	err := ctx.Err()
	switch {
	case err == nil:
		return "active"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "done"
	}
}

// Snapshot returns a concurrency-safe copy of all recorded fields.
func (t *Trace) Snapshot() Snapshot {
	if t == nil {
		return Snapshot{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return Snapshot{
		RequestID:        t.requestID,
		Entry:            t.entry,
		ParentCtxState:   t.parentCtxState,
		PoolWait:         t.poolWait,
		ConnHold:         t.connHold,
		MetadataLoad:     t.metadataLoad,
		SingleflightWait: t.singleflightWait,
		SingleflightRole: t.singleflightRole,
		CostCompute:      t.costCompute,
	}
}
