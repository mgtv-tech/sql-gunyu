package mysql

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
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

func TestAgentCloseDropsCachesAndPersistenceFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "global-cost-cache.json")
	payload := []byte(`{"version":2,"entries":[{"key":"plan-a","expires_at":"2099-01-01T00:00:00Z","plan":{"Valid":true}}]}`)
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := NewAgent(context.Background(), "",
		WithOptimizationCacheConfig(&cost.OptimizationCacheConfig{MaxEntries: 2, TTL: time.Hour, PersistencePath: path}),
		WithTableInfoCacheConfig(&db.TableInfoCacheConfig{
			BaseTTL: time.Minute, MaxBaseEntries: 4,
			EnableSampleLayer: true, SampleTTL: time.Minute, MaxSampleEntries: 4,
			SweepInterval: time.Hour,
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	online, mock := newMockConnectedAgent(t, "demo")
	mock.ExpectClose()
	a.openResources = func(context.Context, string) (*onlineResources, error) {
		return &onlineResources{db: online.db, canonicalizer: relation.MustCanonicalizer(2)}, nil
	}
	if err := admittedOnline(a, context.Background()); err != nil {
		t.Fatal(err)
	}
	a.tableCache.SetTableInfo("demo", "users", &db.TableInfo{
		Meta:  &db.TableMeta{Schema: "demo", Name: "users"},
		Stats: &db.TableStats{PageSamples: []*db.PageSample{{PageNumber: 1, Rows: []map[string]any{{"id": 1}}}}},
	})
	got, ok := a.tableCache.GetTableInfo("demo", "users")
	if !ok || got == nil || got.Stats == nil || len(got.Stats.PageSamples) != 1 {
		t.Fatalf("table cache was not seeded: %#v %v", got, ok)
	}

	a.Close()
	if _, ok := a.tableCache.GetTableInfo("demo", "users"); ok {
		t.Fatal("table cache survived Agent.Close")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("persistence file after Agent.Close = %v, want removed", err)
	}
	a.Close()
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestFailedInitializationKeepsOptimizationCacheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "global-cost-cache.json")
	payload := []byte(`{"version":2,"entries":[{"key":"plan-a","expires_at":"2099-01-01T00:00:00Z","plan":{"Valid":true}}]}`)
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := NewAgent(context.Background(), "",
		WithOptimizationCacheConfig(&cost.OptimizationCacheConfig{MaxEntries: 2, TTL: time.Hour, PersistencePath: path}),
		WithTableInfoCacheConfig(nil),
	)
	if err != nil {
		t.Fatal(err)
	}
	online, mock := newMockConnectedAgent(t, "demo")
	mock.ExpectClose()
	ctx, cancel := context.WithCancel(context.Background())
	a.openResources = func(context.Context, string) (*onlineResources, error) {
		cancel()
		return &onlineResources{db: online.db}, nil
	}
	err = admittedOnline(a, ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("initialization error = %v, want context canceled after the cache loaded", err)
	}
	if a.optimizationCache != nil || a.tableCache != nil || a.db != nil {
		t.Fatal("canceled initialization published resources")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("unpublished initialization removed or lost the cache file: %v", err)
	}
	a.Close()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("Agent.Close removed a cache file that was never published: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
