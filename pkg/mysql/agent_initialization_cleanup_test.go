package mysql

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost"
)

func TestLazyInitializationPanicReleasesWaiters(t *testing.T) {
	a, err := NewAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	online, mock := newMockConnectedAgent(t, "demo")
	mock.ExpectClose()
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	panicValue := &struct{}{}
	a.openResources = func(context.Context, string) (*onlineResources, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
			panic(panicValue)
		}
		return &onlineResources{db: online.db}, nil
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
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestLazyInitializationCacheFailureClosesUnpublishedPool(t *testing.T) {
	// A directory cannot be decoded as a persisted cache.
	a, err := NewAgent(context.Background(), "", WithOptimizationCacheConfig(&cost.OptimizationCacheConfig{PersistencePath: t.TempDir()}))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	online, mock := newMockConnectedAgent(t, "demo")
	mock.ExpectClose()
	a.openResources = func(context.Context, string) (*onlineResources, error) {
		return &onlineResources{db: online.db}, nil
	}
	if err := admittedOnline(a, context.Background()); err == nil {
		t.Fatal("invalid persisted cache was accepted")
	}
	if a.db != nil || a.tableCache != nil || a.optimizationCache != nil || a.canonicalizerSet || a.initializing != nil {
		t.Fatal("failed initialization published resources or retained its flight")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
