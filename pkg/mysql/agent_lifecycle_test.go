package mysql

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func admittedOnline(a *Agent, ctx context.Context) error {
	if err := a.accept(ctx); err != nil {
		return err
	}
	defer a.active.Done()
	return a.ensureOnline(ctx)
}

func TestLazyInitializationCoalescesAndWaiterCancels(t *testing.T) {
	a, err := NewAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	online, _ := newMockConnectedAgent(t, "demo")
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	a.openResources = func(ctx context.Context, _ string) (*onlineResources, error) {
		calls.Add(1)
		close(started)
		<-release
		return &onlineResources{db: online.db, canonicalizer: relation.MustCanonicalizer(2)}, nil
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
	if calls.Load() != 1 || a.canonicalizerSnapshot().Mode() != relation.CaseInsensitive {
		t.Fatalf("calls=%d", calls.Load())
	}
	a.Close()
	a.Close()
	if err := admittedOnline(a, context.Background()); !errors.Is(err, ErrAgentClosed) {
		t.Fatal(err)
	}
}

func TestLazyInitializationFailureBackoffAndRecovery(t *testing.T) {
	a, _ := NewAgent(context.Background(), "")
	defer a.Close()
	online, _ := newMockConnectedAgent(t, "demo")
	var calls atomic.Int32
	cause := errors.New("private credentials")
	a.openResources = func(context.Context, string) (*onlineResources, error) {
		if calls.Add(1) == 1 {
			return nil, cause
		}
		return &onlineResources{db: online.db}, nil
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
	a, _ := NewAgent(context.Background(), "")
	defer a.Close()
	online, _ := newMockConnectedAgent(t, "demo")
	started := make(chan struct{})
	var calls atomic.Int32
	a.openResources = func(ctx context.Context, _ string) (*onlineResources, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return &onlineResources{db: online.db}, nil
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
	a, _ := NewAgent(context.Background(), "")
	online, mock := newMockConnectedAgent(t, "demo")
	mock.ExpectClose()
	started, release := make(chan struct{}), make(chan struct{})
	a.openResources = func(context.Context, string) (*onlineResources, error) {
		close(started)
		<-release
		return &onlineResources{db: online.db}, nil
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
	if a.db != nil {
		t.Fatal("late pool was published")
	}
	if !a.retryAfter.IsZero() || a.initErr != nil {
		t.Fatal("shutdown was cached as a retryable connection failure")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentCloseWaitsAndRejectsNewRequests(t *testing.T) {
	a, mock := newMockConnectedAgent(t, "demo")
	mock.ExpectClose()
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
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
