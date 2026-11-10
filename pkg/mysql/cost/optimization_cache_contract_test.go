package cost

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
)

func cacheContractPlan() *QueryPlanEstimate {
	return &QueryPlanEstimate{
		Valid: true, TotalCost: 12, Warnings: []string{"estimated"}, Unsupported: []string{"none"},
		UsedIndexes: []IndexRef{{Table: "orders", Name: "idx_customer"}},
		Root: &PlanNode{
			Operator: PlanSort, TotalCost: 12, OutputRows: 8,
			Properties:  PhysicalProperties{Ordering: []OrderKey{{Table: "orders", Column: "id", Direction: "ASC"}}, ParameterizedBy: []string{"customer_id"}},
			UsedIndexes: []IndexRef{{Table: "orders", Name: "idx_customer"}},
			Details:     map[string]any{"reason": "ordering"},
			Children:    []*PlanNode{{Operator: PlanIndexScan, TotalCost: 8, OutputRows: 8, Children: []*PlanNode{}, Details: map[string]any{}}},
		},
	}
}

func newContractPlanCache(t testing.TB, cfg *OptimizationCacheConfig) *SharedOptimizationCache {
	t.Helper()
	cache, err := NewSharedOptimizationCache(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cache.Close(); err != nil {
			t.Error(err)
		}
	})
	return cache
}

func readContractPlanCache(t testing.TB, path string) persistedOptimizationCache {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var persisted persistedOptimizationCache
	if err := json.Unmarshal(data, &persisted); err != nil {
		t.Fatal(err)
	}
	return persisted
}

func writeContractPlanCache(t testing.TB, path string, entries []persistedOptimizationCacheEntry) {
	t.Helper()
	data, err := json.Marshal(persistedOptimizationCache{Version: 2, Entries: entries})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSharedOptimizationCacheDefaultConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  *OptimizationCacheConfig
	}{
		{name: "nil"},
		{name: "zero", cfg: &OptimizationCacheConfig{}},
		{name: "negative", cfg: &OptimizationCacheConfig{MaxEntries: -1, TTL: -time.Second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := newContractPlanCache(t, tc.cfg)
			plan := cacheContractPlan()
			limit := DefaultOptimizationCacheConfig().MaxEntries
			for i := 0; i <= limit; i++ {
				cache.put(fmt.Sprint(i), plan)
			}
			if stats := cache.stats(); stats.Entries != limit {
				t.Fatalf("entries = %d, want default capacity %d", stats.Entries, limit)
			}
			if _, ok := cache.get("0"); ok {
				t.Fatal("oldest plan survived default capacity eviction")
			}
			if plan, ok := cache.get(fmt.Sprint(limit)); !ok || plan.TotalCost != 12 {
				t.Fatalf("newest plan = %#v, %v; non-positive TTL must use its default", plan, ok)
			}
		})
	}
}

func TestSharedOptimizationCacheLRUAndStatistics(t *testing.T) {
	cache := newContractPlanCache(t, &OptimizationCacheConfig{MaxEntries: 2, TTL: time.Hour})
	cache.put("", cacheContractPlan())
	cache.put("nil", nil)
	cache.get("")
	if stats := cache.stats(); stats != (OptimizationCacheStats{}) {
		t.Fatalf("ignored keys changed statistics: %#v", stats)
	}
	cache.put("a", cacheContractPlan())
	cache.put("b", cacheContractPlan())
	if _, ok := cache.get("a"); !ok {
		t.Fatal("expected a hit")
	}
	cache.put("c", cacheContractPlan())
	if _, ok := cache.get("b"); ok {
		t.Fatal("read promotion must make b the eviction victim")
	}
	updated := cacheContractPlan()
	updated.TotalCost = 25
	cache.put("a", updated)
	cache.put("d", cacheContractPlan())
	if _, ok := cache.get("c"); ok {
		t.Fatal("write promotion must make c the eviction victim")
	}
	if got, ok := cache.get("a"); !ok || got.TotalCost != 25 {
		t.Fatalf("updated plan = %#v, %v", got, ok)
	}
	if stats := cache.stats(); stats.Hits != 2 || stats.Misses != 2 || stats.Entries != 2 {
		t.Fatalf("unexpected hit/miss/entry counts: %#v", stats)
	}
	if err := cache.Close(); err != nil {
		t.Fatal(err)
	}
	if stats := cache.stats(); stats.Hits != 2 || stats.Misses != 2 || stats.Entries != 0 {
		t.Fatalf("Close must drop entries and preserve counters: %#v", stats)
	}
}

func TestSharedOptimizationCacheIsolatesPlanCopies(t *testing.T) {
	cache := newContractPlanCache(t, &OptimizationCacheConfig{MaxEntries: 2, TTL: time.Hour})
	want := cacheContractPlan()
	input := cacheContractPlan()
	mutate := func(plan *QueryPlanEstimate) {
		plan.TotalCost = -1
		plan.Warnings[0] = "changed"
		plan.Unsupported[0] = "changed"
		plan.UsedIndexes[0].Name = "changed"
		plan.Root.Children[0].TotalCost = -1
		plan.Root.UsedIndexes[0].Name = "changed"
		plan.Root.Properties.Ordering[0].Column = "changed"
		plan.Root.Properties.ParameterizedBy[0] = "changed"
		plan.Root.Details["reason"] = "changed"
	}
	cache.put("plan", input)
	mutate(input)
	got, ok := cache.get("plan")
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("caller mutation changed cached plan: %#v", got)
	}
	mutate(got)
	again, ok := cache.get("plan")
	if !ok || !reflect.DeepEqual(again, want) {
		t.Fatalf("returned plan mutation changed cached plan: %#v", again)
	}
}

func TestSharedOptimizationCacheRestorePreservesExpiryAndRecency(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plans.json")
	expires := time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	writeContractPlanCache(t, path, []persistedOptimizationCacheEntry{
		{Key: "expired", Plan: cacheContractPlan(), ExpiresAt: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)},
		{Key: "recent", Plan: cacheContractPlan(), ExpiresAt: expires},
		{Key: "", Plan: cacheContractPlan(), ExpiresAt: expires},
		{Key: "nil", ExpiresAt: expires},
		{Key: "middle", Plan: cacheContractPlan(), ExpiresAt: expires.Add(time.Hour)},
		{Key: "oldest", Plan: cacheContractPlan(), ExpiresAt: expires},
	})
	cache := newContractPlanCache(t, &OptimizationCacheConfig{MaxEntries: 2, TTL: time.Hour, PersistencePath: path})
	if stats := cache.stats(); stats.Entries != 2 || stats.Hits != 0 || stats.Misses != 0 {
		t.Fatalf("restoration affected counters or capacity: %#v", stats)
	}
	for _, key := range []string{"expired", "nil", "oldest"} {
		if _, ok := cache.get(key); ok {
			t.Fatalf("unexpected restored key %q", key)
		}
	}
	if _, ok := cache.get("recent"); !ok {
		t.Fatal("recent plan was not restored")
	}
	cache.put("new", cacheContractPlan())
	if err := cache.Flush(); err != nil {
		t.Fatal(err)
	}
	persisted := readContractPlanCache(t, path)
	if persisted.Version != 2 || len(persisted.Entries) != 2 || persisted.Entries[0].Key != "new" || persisted.Entries[1].Key != "recent" {
		t.Fatalf("restore did not preserve MRU ordering: %#v", persisted)
	}
	if !persisted.Entries[1].ExpiresAt.Equal(expires) {
		t.Fatalf("restore or Flush changed absolute expiry: %v, want %v", persisted.Entries[1].ExpiresAt, expires)
	}
	before := time.Now()
	cache.put("recent", cacheContractPlan())
	after := time.Now()
	if err := cache.Flush(); err != nil {
		t.Fatal(err)
	}
	persisted = readContractPlanCache(t, path)
	if len(persisted.Entries) != 2 || persisted.Entries[0].Key != "recent" {
		t.Fatalf("updated plan was not promoted: %#v", persisted)
	}
	updatedExpiry := persisted.Entries[0].ExpiresAt
	if updatedExpiry.Before(before.Add(time.Hour)) || updatedExpiry.After(after.Add(time.Hour)) {
		t.Fatalf("update did not reset TTL from write time: %v", updatedExpiry)
	}
}

func TestSharedOptimizationCacheFlushRetriesAfterWriteFailure(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "plans.json")
	cache := newContractPlanCache(t, &OptimizationCacheConfig{MaxEntries: 2, TTL: time.Hour, PersistencePath: path})
	if err := os.Remove(directory); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(directory, []byte("blocks the cache directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	cache.put("plan", cacheContractPlan())
	if err := cache.Flush(); err == nil {
		t.Fatal("expected Flush to report its blocked directory")
	}
	if err := os.Remove(directory); err != nil {
		t.Fatal(err)
	}
	if err := cache.Flush(); err != nil {
		t.Fatalf("failed Flush lost the pending update: %v", err)
	}
	persisted := readContractPlanCache(t, path)
	if len(persisted.Entries) != 1 || persisted.Entries[0].Key != "plan" || persisted.Entries[0].Plan.TotalCost != 12 {
		t.Fatalf("retry did not persist the pending plan: %#v", persisted)
	}
}

func TestSharedOptimizationCacheReadOnlyFlushKeepsPersistedSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plans.json")
	cache := newContractPlanCache(t, &OptimizationCacheConfig{MaxEntries: 2, TTL: time.Hour, PersistencePath: path})
	cache.put("a", cacheContractPlan())
	cache.put("b", cacheContractPlan())
	if err := cache.Flush(); err != nil {
		t.Fatal(err)
	}
	want := readContractPlanCache(t, path)
	if _, ok := cache.get("a"); !ok {
		t.Fatal("expected cached plan")
	}
	cache.get("missing")
	if err := cache.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := readContractPlanCache(t, path); !reflect.DeepEqual(got, want) {
		t.Fatal("hits, misses and LRU promotion alone must not dirty the persisted snapshot")
	}
}

func TestSharedOptimizationCacheFlushAfterCloseDoesNotRecreateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plans.json")
	cache := newContractPlanCache(t, &OptimizationCacheConfig{MaxEntries: 2, TTL: time.Hour, PersistencePath: path})
	cache.put("plan", cacheContractPlan())
	if err := cache.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := cache.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cache.Flush(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("Flush recreated persistence after Close: %v", err)
	}
}

// cacheFlushBarrier holds serialization after the cache snapshot has been taken.
// It lets the test order a concurrent write without a production-only hook.
type cacheFlushBarrier struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (barrier *cacheFlushBarrier) MarshalJSON() ([]byte, error) {
	barrier.once.Do(func() { close(barrier.started) })
	<-barrier.release
	return []byte(`"snapshot"`), nil
}

func TestSharedOptimizationCacheFlushDoesNotLoseConcurrentUpdate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plans.json")
	cache := newContractPlanCache(t, &OptimizationCacheConfig{MaxEntries: 2, TTL: time.Hour, PersistencePath: path})
	barrier := &cacheFlushBarrier{started: make(chan struct{}), release: make(chan struct{})}
	plan := cacheContractPlan()
	plan.Root.Details["barrier"] = barrier
	cache.put("old", plan)
	flushed := make(chan error, 1)
	go func() { flushed <- cache.Flush() }()
	select {
	case <-barrier.started:
	case <-time.After(5 * time.Second):
		close(barrier.release)
		t.Fatal("Flush did not reach serialization")
	}
	written := make(chan struct{})
	go func() {
		cache.put("new", cacheContractPlan())
		close(written)
	}()
	select {
	case <-written:
		close(barrier.release)
	case <-time.After(5 * time.Second):
		close(barrier.release)
		<-written
		<-flushed
		t.Fatal("persistence serialization blocked cache writers")
	}
	if err := <-flushed; err != nil {
		t.Fatal(err)
	}
	first := readContractPlanCache(t, path)
	if len(first.Entries) != 1 || first.Entries[0].Key != "old" {
		t.Fatalf("first Flush did not use its original snapshot: %#v", first)
	}
	if err := cache.Flush(); err != nil {
		t.Fatal(err)
	}
	reloaded := newContractPlanCache(t, &OptimizationCacheConfig{MaxEntries: 2, TTL: time.Hour, PersistencePath: path})
	if got, ok := reloaded.get("new"); !ok || got.TotalCost != 12 {
		t.Fatalf("concurrent update was incorrectly marked as persisted: %#v, %v", got, ok)
	}
}

func TestSharedOptimizationCacheConcurrentCopiesAndFlush(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plans.json")
	cache := newContractPlanCache(t, &OptimizationCacheConfig{MaxEntries: 8, TTL: time.Hour, PersistencePath: path})
	var wg sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			key := fmt.Sprint(worker)
			for i := 0; i < 40; i++ {
				input := cacheContractPlan()
				input.TotalCost = float64(worker*100 + i + 1)
				cache.put(key, input)
				input.Root.Children[0].TotalCost = -1
				got, ok := cache.get(key)
				if !ok || got.Root.Children[0].TotalCost != 8 {
					t.Errorf("worker %d received invalid cached plan: %#v, %v", worker, got, ok)
					return
				}
				got.Root.Children[0].TotalCost = -2
			}
		}(worker)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			if err := cache.Flush(); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	wg.Wait()
	if err := cache.Flush(); err != nil {
		t.Fatal(err)
	}
	reloaded := newContractPlanCache(t, &OptimizationCacheConfig{MaxEntries: 8, TTL: time.Hour, PersistencePath: path})
	for worker := 0; worker < 4; worker++ {
		if got, ok := reloaded.get(fmt.Sprint(worker)); !ok || got.TotalCost != float64(worker*100+40) || got.Root.Children[0].TotalCost != 8 {
			t.Fatalf("persisted worker %d plan lost its final update or copy isolation: %#v, %v", worker, got, ok)
		}
	}
}

func BenchmarkSharedOptimizationCache(b *testing.B) {
	for _, name := range []string{"Get", "Put", "ParallelGet"} {
		b.Run(name, func(b *testing.B) {
			cache := newContractPlanCache(b, &OptimizationCacheConfig{MaxEntries: 256, TTL: time.Hour})
			plan := cacheContractPlan()
			cache.put("plan", plan)
			b.ReportAllocs()
			b.ResetTimer()
			switch name {
			case "Get":
				for i := 0; i < b.N; i++ {
					if _, ok := cache.get("plan"); !ok {
						b.Fatal("cache miss")
					}
				}
			case "Put":
				for i := 0; i < b.N; i++ {
					cache.put("plan", plan)
				}
			case "ParallelGet":
				b.RunParallel(func(pb *testing.PB) {
					for pb.Next() {
						if _, ok := cache.get("plan"); !ok {
							b.Error("cache miss")
						}
					}
				})
			}
		})
	}
}
