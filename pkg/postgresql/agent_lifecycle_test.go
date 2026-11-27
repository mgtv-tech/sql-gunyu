package postgresql

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
)

func admittedOnline(a *AnalysisAgent, ctx context.Context) error {
	if err := a.accept(ctx); err != nil {
		return err
	}
	defer a.active.Done()
	return a.ensureOnline(ctx)
}

func TestLazyInitializationCoalescesAndWaiterCancels(t *testing.T) {
	a, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	online, _ := migrationOnlineResources(t)
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	a.openResources = func(ctx context.Context, _ string) (*onlineResources, error) {
		calls.Add(1)
		close(started)
		<-release
		return online, nil
	}
	first := make(chan error, 1)
	go func() { first <- admittedOnline(a, context.Background()) }()
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	waiter := make(chan error, 1)
	go func() { waiter <- admittedOnline(a, ctx) }()
	select {
	case err := <-waiter:
		t.Fatalf("waiter escaped pending initialization: %v", err)
	case <-time.After(10 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-waiter:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("waiter ignored cancellation")
	}

	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := admittedOnline(a, context.Background()); err != nil {
				t.Error(err)
			}
			_ = a.Capabilities()
			_ = a.ServerVersion()
		}()
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if calls.Load() != 1 || a.ServerVersion().Major != 16 || a.VersionProfile().ID != "postgresql/16/v1" {
		t.Fatalf("calls=%d", calls.Load())
	}
	a.Close()
	a.Close()
	if err := admittedOnline(a, context.Background()); !errors.Is(err, ErrAgentClosed) {
		t.Fatal(err)
	}
}

func TestLazyInitializationFailureBackoffAndRecovery(t *testing.T) {
	a, _ := NewAnalysisAgent(context.Background(), "")
	defer a.Close()
	online, _ := migrationOnlineResources(t)
	var calls atomic.Int32
	cause := errors.New("private credentials")
	a.openResources = func(context.Context, string) (*onlineResources, error) {
		if calls.Add(1) == 1 {
			return nil, cause
		}
		return online, nil
	}
	for i := 0; i < 10; i++ {
		err := admittedOnline(a, context.Background())
		if !errors.Is(err, cause) || err.Error() == cause.Error() {
			t.Fatalf("safe error=%v", err)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("backoff did not bound retries")
	}
	a.lifecycleMu.Lock()
	a.retryAfter = time.Time{}
	a.lifecycleMu.Unlock()
	if err := admittedOnline(a, context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatal("failure permanently cached")
	}
}

func TestLazyInitializerCancellationDoesNotPoisonWaiters(t *testing.T) {
	a, _ := NewAnalysisAgent(context.Background(), "")
	defer a.Close()
	online, _ := migrationOnlineResources(t)
	started := make(chan struct{})
	var calls atomic.Int32
	a.openResources = func(ctx context.Context, _ string) (*onlineResources, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return online, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- admittedOnline(a, ctx) }()
	<-started
	waiter := make(chan error, 1)
	go func() { waiter <- admittedOnline(a, context.Background()) }()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := <-waiter; err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls=%d", calls.Load())
	}
}

func TestCloseRejectsLateInitializationAndWaitsForRequests(t *testing.T) {
	a, _ := NewAnalysisAgent(context.Background(), "")
	online, closedPool := migrationOnlineResources(t)
	started, release := make(chan struct{}), make(chan struct{})
	a.openResources = func(context.Context, string) (*onlineResources, error) {
		close(started)
		<-release
		return online, nil
	}
	done := make(chan error, 1)
	go func() { done <- admittedOnline(a, context.Background()) }()
	<-started
	closed := make(chan struct{})
	go func() { a.Close(); close(closed) }()
	for {
		a.lifecycleMu.Lock()
		closing := a.closeDone != nil
		a.lifecycleMu.Unlock()
		if closing {
			break
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-closed:
		t.Fatal("Close returned with active initializer")
	default:
	}
	close(release)
	if err := <-done; !errors.Is(err, ErrAgentClosed) {
		t.Fatal(err)
	}
	<-closed
	if a.store != nil {
		t.Fatal("late pool was published")
	}
	if !a.retryAfter.IsZero() || a.initErr != nil {
		t.Fatal("shutdown was cached as a retryable connection failure")
	}
	if closedPool.Load() != 1 {
		t.Fatalf("pool close count=%d", closedPool.Load())
	}
}

func TestConcurrentCloseWaitsAndRejectsNewRequests(t *testing.T) {
	a, _ := NewAnalysisAgent(context.Background(), "")
	online, closedPool := migrationOnlineResources(t)
	a.openResources = func(context.Context, string) (*onlineResources, error) { return online, nil }
	if err := admittedOnline(a, context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := a.accept(ctx); err != nil {
		t.Fatal(err)
	}
	releaseRequest := sync.OnceFunc(a.active.Done)
	defer releaseRequest()

	const closers = 2
	returned := make(chan struct{}, closers)
	for i := 0; i < closers; i++ {
		go func() {
			a.Close()
			returned <- struct{}{}
		}()
	}
	var done chan struct{}
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	for done == nil {
		a.lifecycleMu.Lock()
		done = a.closeDone
		a.lifecycleMu.Unlock()
		if done == nil {
			select {
			case <-deadline.C:
				t.Fatal("Close did not publish its closing state")
			case <-time.After(time.Millisecond):
			}
		}
	}

	if err := a.accept(ctx); !errors.Is(err, ErrAgentClosed) {
		if err == nil {
			a.active.Done()
		}
		t.Fatalf("request admitted during shutdown: %v", err)
	}
	if err := a.ensureOnline(ctx); !errors.Is(err, ErrAgentClosed) {
		t.Fatalf("online setup allowed during shutdown: %v", err)
	}
	select {
	case <-returned:
		t.Fatal("concurrent Close returned with an admitted request")
	case <-done:
		t.Fatal("closeDone signaled before the admitted request finished")
	case <-time.After(10 * time.Millisecond):
	}

	releaseRequest()
	for i := 0; i < closers; i++ {
		select {
		case <-returned:
		case <-time.After(time.Second):
			t.Fatal("concurrent Close did not finish after the request drained")
		}
	}
	select {
	case <-done:
	default:
		t.Fatal("Close returned without signaling completion")
	}
	a.Close()
	if a.closeDone != done {
		t.Fatal("repeated Close replaced its completion channel")
	}
	if err := a.accept(ctx); !errors.Is(err, ErrAgentClosed) {
		if err == nil {
			a.active.Done()
		}
		t.Fatalf("request admitted after shutdown: %v", err)
	}
	if closedPool.Load() != 1 {
		t.Fatalf("pool close count=%d", closedPool.Load())
	}
}

func migrationOnlineResources(t *testing.T) (*onlineResources, *atomic.Int32) {
	t.Helper()
	ready, err := newAnalysisAgentForVersion(defaultAgentOptions(), "16.3", 160003)
	if err != nil {
		t.Fatal(err)
	}
	ready.store = &pgdb.Store{}
	closed := new(atomic.Int32)
	return &onlineResources{agent: ready, closePool: func() { closed.Add(1) }}, closed
}

func TestUnifiedConstructorIsLocal(t *testing.T) {
	a, err := NewAnalysisAgent(context.Background(), "host=127.0.0.1 port=1 user=offline password=not-used dbname=offline sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	if a.store != nil || a.ServerVersion().Major != 0 {
		t.Fatal("constructor connected")
	}
	r, err := a.AnalyzeStatic(context.Background(), "SELECT id FROM orders WHERE id = NULL")
	if err != nil || r == nil || len(r.Issues) != 1 || r.Issues[0].Type != "NULL_COMPARISON" {
		t.Fatalf("static result=%+v error=%v", r, err)
	}
	for _, call := range []func() error{
		func() error { _, err := a.AnalyzeStatic(context.Background(), "SELECT 1"); return err },
		func() error {
			_, err := a.AnalyzeRuntimePlan(context.Background(), []byte(`[{"Plan":{"Node Type":"Result","Total Cost":1,"Plan Rows":1,"Plan Width":4}}]`), "16.3")
			return err
		},
	} {
		if err := call(); err != nil {
			t.Fatal(err)
		}
	}
	a.Close()
	if _, err := a.AnalyzeStatic(context.Background(), "SELECT 1"); !errors.Is(err, ErrAgentClosed) {
		t.Fatalf("closed static request=%v", err)
	}
}

func TestInitializationFailureDoesNotExposeCredentials(t *testing.T) {
	a, _ := NewAnalysisAgent(context.Background(), "")
	t.Cleanup(a.Close)
	cause := errors.New("private-password-and-host")
	a.openResources = func(context.Context, string) (*onlineResources, error) { return nil, cause }
	err := admittedOnline(a, context.Background())
	var public *analysis.AnalysisError
	if !errors.Is(err, cause) || !errors.As(err, &public) || public.Engine != analysis.EnginePostgreSQL || public.Code != analysis.ErrProviderUnavailable || err.Error() == cause.Error() {
		t.Fatalf("error=%v", err)
	}
}

func TestLazyInitializationPanicReleasesWaiters(t *testing.T) {
	a, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	online, closedPool := migrationOnlineResources(t)
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	panicValue := &struct{}{}
	a.openResources = func(context.Context, string) (*onlineResources, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
			panic(panicValue)
		}
		return online, nil
	}
	recovered := make(chan any, 1)
	go func() {
		defer func() { recovered <- recover() }()
		_ = admittedOnline(a, context.Background())
	}()
	<-started
	a.lifecycleMu.Lock()
	pending := a.initializing
	a.lifecycleMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	waiter := make(chan error, 1)
	go func() { waiter <- admittedOnline(a, ctx) }()
	close(release)
	if got := <-recovered; got != panicValue {
		t.Errorf("panic was swallowed or replaced: %v", got)
	}
	if err := <-waiter; err != nil {
		t.Fatalf("healthy waiter could not retry after panic: %v", err)
	}
	select {
	case <-pending:
	default:
		t.Fatal("panicked attempt did not notify waiters")
	}
	if calls.Load() != 2 {
		t.Fatalf("initialization attempts = %d, want 2", calls.Load())
	}
	a.Close()
	if closedPool.Load() != 1 {
		t.Fatalf("pool close count=%d", closedPool.Load())
	}
}
