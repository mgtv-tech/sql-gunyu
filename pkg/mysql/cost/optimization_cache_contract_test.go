package cost

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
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
	data, err := json.Marshal(persistedOptimizationCache{Version: persistedOptimizationCacheVersion, Entries: entries})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWholeQueryCacheReplansPreexistingLookupEvidenceVersions(t *testing.T) {
	query := &LogicalQuery{Statement: testParseSQLToNode(t, "SELECT 1"), ConstantRows: 1, Root: &explain.VirtualTable{}}
	design := NewPhysicalDesign(nil)
	options := RecommendationOptimizeOptions()
	backend := NewInternalWhatIfBackend(nil, nil)
	path := filepath.Join(t.TempDir(), "plans.json")
	stale := &QueryPlanEstimate{Valid: true, Root: &PlanNode{Operator: PlanFirstMatch}, PlanDigest: "preexisting"}
	var entries []persistedOptimizationCacheEntry
	// v11 predates FirstMatch publication evidence. v13 could return an
	// order-driven nested EXISTS plan before comparing complete alternatives.
	// v14 predates the bound on the semi-join sort input.
	// v18 predates full-width ordering and separate census reuse scopes.
	// v19 predates bound-prefix fanout, filtered groups and weedout temp costs.
	for _, version := range []string{"access-semantics-v11", "access-semantics-v13", "access-semantics-v14", "access-semantics-v17", "access-semantics-v18", "access-semantics-v19"} {
		oldKey := sha256.Sum256([]byte(strings.Join([]string{
			version, RecommendationModelVersion, logicalQueryFingerprint(query), design.fingerprint(true),
			cacheStatsFingerprint(nil, true), costModelFingerprint(NewCostContext(nil).Cost),
			optimizeOptionsFingerprint(normalizeOptimizeOptions(backend.applyOptimizerSwitches(options))),
		}, "|")))
		entries = append(entries, persistedOptimizationCacheEntry{Key: fmt.Sprintf("%x", oldKey), ExpiresAt: time.Now().Add(time.Hour), Plan: stale})
	}
	writeContractPlanCache(t, path, entries)
	cfg := &OptimizationCacheConfig{PersistencePath: path}
	cache := newContractPlanCache(t, cfg)
	reopened := NewInternalWhatIfBackendWithCache(nil, nil, cache)
	plan, err := reopened.Optimize(context.Background(), query, design, options)
	if err != nil || plan == nil || !plan.Valid || plan.PlanDigest == stale.PlanDigest || plan.OutputRows != 1 {
		t.Fatalf("the preexisting cache entry must be ignored: plan=%+v err=%v", plan, err)
	}
	if stats := reopened.CacheStats(); stats.PlanHits != 0 || stats.PlanMisses != 1 {
		t.Fatalf("expected a miss in the new plan namespace: %+v", stats)
	}
	marked := &QueryPlanEstimate{Valid: true, Root: &PlanNode{Operator: PlanFirstMatch,
		Details: map[string]any{"lookup_estimate_basis": "unconditioned_ref_fanout"}}}
	cache.put("marked_first_match", marked)
	if err := cache.Flush(); err != nil {
		t.Fatal(err)
	}
	reloaded := newContractPlanCache(t, cfg)
	got, ok := reloaded.get("marked_first_match")
	if !ok || got.Root.Details["lookup_estimate_basis"] != "unconditioned_ref_fanout" {
		t.Fatalf("publication evidence did not survive persistence: %#v", got)
	}
}

func TestOptimizationCacheReplansPreviousSampleEqualityCosts(t *testing.T) {
	query := &LogicalQuery{Statement: testParseSQLToNode(t, "SELECT 1"), ConstantRows: 1, Root: &explain.VirtualTable{}}
	design := NewPhysicalDesign(nil)
	for _, tc := range []struct {
		name, oldSemantics string
		options            OptimizeOptions
	}{
		{"classic", "access-semantics-v8", OptimizeOptions{}},
		{"whole_query", "access-semantics-v12", RecommendationOptimizeOptions()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "plans.json")
			cache := newContractPlanCache(t, &OptimizationCacheConfig{PersistencePath: path})
			backend := NewInternalWhatIfBackendWithCache(nil, nil, cache)
			normalized := normalizeOptimizeOptions(backend.applyOptimizerSwitches(tc.options))
			oldKey := sha256.Sum256([]byte(strings.Join([]string{
				tc.oldSemantics, RecommendationModelVersion, logicalQueryFingerprint(query), design.fingerprint(true),
				cacheStatsFingerprint(nil, tc.options.WholeQueryCost), costModelFingerprint(NewCostContext(nil).Cost),
				optimizeOptionsFingerprint(normalized),
			}, "|")))
			cache.put(fmt.Sprintf("%x", oldKey), &QueryPlanEstimate{Valid: true, PlanDigest: "old equality estimate"})
			plan, err := backend.Optimize(context.Background(), query, design, tc.options)
			if err != nil || plan == nil || !plan.Valid || plan.OutputRows != 1 {
				t.Fatalf("expected a fresh estimate after equality selectivity changed: plan=%+v err=%v", plan, err)
			}
			if stats := backend.CacheStats(); stats.PlanHits != 0 || stats.PlanMisses != 1 {
				t.Fatalf("previous cost namespace should miss: %+v", stats)
			}
		})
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
	if persisted.Version != persistedOptimizationCacheVersion || len(persisted.Entries) != 2 || persisted.Entries[0].Key != "new" || persisted.Entries[1].Key != "recent" {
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

func TestSharedOptimizationCachePersistencePreservesRelationAndFlags(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plans.json")
	cache := newContractPlanCache(t, &OptimizationCacheConfig{MaxEntries: 8, TTL: time.Hour, PersistencePath: path})

	rel := relation.Key{Database: "shop", Table: "orders"}
	plan := &QueryPlanEstimate{
		Valid:            false,
		UnsupportedScope: true,
		SearchTruncated:  true,
		TotalCost:        42.5,
		OutputRows:       10,
		UsedIndexes:      []IndexRef{{Relation: rel, Table: "orders", Name: "idx_hyp_customer"}},
		Root: &PlanNode{
			Operator:    PlanSort,
			TotalCost:   42.5,
			OutputRows:  10,
			UsedIndexes: []IndexRef{{Relation: rel, Table: "orders", Name: "idx_hyp_customer"}},
			Children: []*PlanNode{{
				Operator:    PlanIndexScan,
				TotalCost:   20,
				OutputRows:  10,
				UsedIndexes: []IndexRef{{Relation: rel, Table: "orders", Name: "idx_hyp_customer"}},
			}},
		},
	}

	// Public JSON serialization must still omit json:"-" internal fields.
	publicBytes, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(publicBytes), "UnsupportedScope") || strings.Contains(string(publicBytes), "SearchTruncated") ||
		strings.Contains(string(publicBytes), `"shop"`) {
		t.Fatalf("public JSON contract changed unexpectedly: %s", string(publicBytes))
	}

	cache.put("hyp_plan", plan)
	if err := cache.Flush(); err != nil {
		t.Fatal(err)
	}

	reloaded := newContractPlanCache(t, &OptimizationCacheConfig{MaxEntries: 8, TTL: time.Hour, PersistencePath: path})
	got, ok := reloaded.get("hyp_plan")
	if !ok {
		t.Fatal("expected persisted plan after reload")
	}
	if !got.UnsupportedScope || !got.SearchTruncated {
		t.Fatalf("expected UnsupportedScope and SearchTruncated preserved, got %+v", got)
	}
	if len(got.UsedIndexes) != 1 || got.UsedIndexes[0].Relation != rel {
		t.Fatalf("top-level IndexRef.Relation lost on reload: %+v", got.UsedIndexes)
	}
	if got.Root == nil || len(got.Root.UsedIndexes) != 1 || got.Root.UsedIndexes[0].Relation != rel {
		t.Fatalf("root PlanNode IndexRef.Relation lost on reload: %+v", got.Root)
	}
	if len(got.Root.Children) != 1 || len(got.Root.Children[0].UsedIndexes) != 1 || got.Root.Children[0].UsedIndexes[0].Relation != rel {
		t.Fatalf("child PlanNode IndexRef.Relation lost on reload: %+v", got.Root.Children)
	}

	// Legacy version 2 persisted files must be ignored cleanly.
	v2Path := filepath.Join(t.TempDir(), "v2.json")
	v2Data, err := json.Marshal(persistedOptimizationCache{
		Version: 2,
		Entries: []persistedOptimizationCacheEntry{{Key: "old", ExpiresAt: time.Now().Add(time.Hour), Plan: plan}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(v2Path, v2Data, 0o600); err != nil {
		t.Fatal(err)
	}
	v2Cache := newContractPlanCache(t, &OptimizationCacheConfig{MaxEntries: 8, TTL: time.Hour, PersistencePath: v2Path})
	if _, ok := v2Cache.get("old"); ok {
		t.Fatal("legacy v2 persisted cache entries must be ignored")
	}
}

func TestSharedOptimizationCachePersistencePreservesTypedDetails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plans.json")
	cache := newContractPlanCache(t, &OptimizationCacheConfig{MaxEntries: 8, TTL: time.Hour, PersistencePath: path})

	const maxSigned int64 = 1<<62 + 123456789
	const maxUnsigned uint64 = 1<<63 + 987654321
	scanNode := &PlanNode{
		Operator: PlanIndexScan,
		Properties: PhysicalProperties{
			Ordering: []OrderKey{{Table: "orders", Column: "id", Direction: "ASC"}},
		},
		Details: map[string]any{
			"query_block_id":               1,
			"table":                        "orders",
			"alias":                        "o",
			"scan_direction":               "FORWARD",
			"matched_prefix":               2,
			"lookup_output_upper_estimate": int64(128),
			"partitions":                   []string{"p0", "p1"},
			"delta_rows":                   []int64{10, 5, 0},
			"empty_strings":                []string{},
			"nil_strings":                  []string(nil),
			"calc_found_rows":              false,
			"temp_cost_lower":              12.5,
			"exact_int64":                  maxSigned,
			"exact_uint64":                 maxUnsigned,
			"nil_value":                    nil,
			"nested_map": map[string]any{
				"depth": 3,
				"tags":  []string{"a", "b"},
			},
			"nested_list": []any{int(7), int64(9), "x", true},
		},
	}
	limitNode := &PlanNode{
		Operator: PlanLimit,
		Children: []*PlanNode{scanNode},
		Properties: PhysicalProperties{
			Ordering: []OrderKey{{Table: "orders", Column: "id", Direction: "ASC"}},
		},
		Details: map[string]any{
			"count":  int64(50),
			"offset": int64(10),
		},
	}
	plan := &QueryPlanEstimate{
		Valid:      true,
		TotalCost:  25.5,
		OutputRows: 50,
		Root:       limitNode,
	}
	wantDigest := planDigestText(scanNode)

	cache.put("typed_details", plan)
	if err := cache.Flush(); err != nil {
		t.Fatal(err)
	}

	reloaded := newContractPlanCache(t, &OptimizationCacheConfig{MaxEntries: 8, TTL: time.Hour, PersistencePath: path})
	got, ok := reloaded.get("typed_details")
	if !ok || got.Root == nil || len(got.Root.Children) != 1 {
		t.Fatalf("expected persisted typed plan after reload, got %#v, %v", got, ok)
	}

	// Verify exact Go types survive persistence for all downstream consumers.
	count, countOK := planDetailInt64(got.Root.Details, "count")
	offset, offsetOK := planDetailInt64(got.Root.Details, "offset")
	if !countOK || count != 50 || !offsetOK || offset != 10 {
		t.Fatalf("planDetailInt64 lost LIMIT count/offset after reload: count=(%d,%v) offset=(%d,%v) raw=%#v",
			count, countOK, offset, offsetOK, got.Root.Details)
	}

	gotScan := got.Root.Children[0]
	if gotScan.Details["query_block_id"] != 1 {
		t.Fatalf("query_block_id lost int type after reload: %#v (%T)", gotScan.Details["query_block_id"], gotScan.Details["query_block_id"])
	}
	if prefix, ok := gotScan.Details["matched_prefix"].(int); !ok || prefix != 2 {
		t.Fatalf("matched_prefix lost int type after reload: %#v (%T)", gotScan.Details["matched_prefix"], gotScan.Details["matched_prefix"])
	}
	if upper, ok := gotScan.Details["lookup_output_upper_estimate"].(int64); !ok || upper != 128 {
		t.Fatalf("lookup_output_upper_estimate lost int64 type after reload: %#v (%T)", gotScan.Details["lookup_output_upper_estimate"], gotScan.Details["lookup_output_upper_estimate"])
	}
	if gotDigest := planDigestText(gotScan); gotDigest != wantDigest || !strings.Contains(gotDigest, "partitions=p0,p1") {
		t.Fatalf("planDigestText lost partitions slice type after reload: got %q, want %q", gotDigest, wantDigest)
	}
	if !reflect.DeepEqual(gotScan.Details, scanNode.Details) {
		t.Fatalf("reloaded Details mismatch:\ngot:  %#v\nwant: %#v", gotScan.Details, scanNode.Details)
	}

	// Verify nestedPlanProvidesOrder works on reloaded plan (checks query_block_id == int).
	orderStmt := testParseSQLToNode(t, "SELECT id FROM orders ORDER BY id LIMIT 50 OFFSET 10")
	orderVTable, err := explain.NewVirtualTableBuilder().BuildVirtualTable(orderStmt)
	if err != nil {
		t.Fatal(err)
	}
	orderQuery, err := BuildLogicalQuery(orderStmt, orderVTable)
	if err != nil {
		t.Fatal(err)
	}
	backend := NewInternalWhatIfBackend(nil, nil)
	if !backend.nestedPlanProvidesOrder(orderQuery, got.Root) {
		t.Fatalf("nestedPlanProvidesOrder returned false on reloaded plan: scan details=%#v", gotScan.Details)
	}

	// Verify slice/map copy isolation on cached Details.
	gotScan.Details["partitions"].([]string)[0] = "mutated"
	gotScan.Details["nested_map"].(map[string]any)["depth"] = 99
	again, ok := reloaded.get("typed_details")
	if !ok {
		t.Fatal("expected cached plan on second get")
	}
	if parts := again.Root.Children[0].Details["partitions"].([]string); parts[0] != "p0" {
		t.Fatalf("mutating returned Details slice polluted cache: %#v", parts)
	}
	if nested := again.Root.Children[0].Details["nested_map"].(map[string]any); nested["depth"] != 3 {
		t.Fatalf("mutating returned nested Details map polluted cache: %#v", nested)
	}

	// End-to-end Optimize -> Flush -> reload -> cache hit must preserve exact PlanNode.Details types.
	e2ePath := filepath.Join(t.TempDir(), "e2e_plans.json")
	e2eCache := newContractPlanCache(t, &OptimizationCacheConfig{MaxEntries: 8, TTL: time.Hour, PersistencePath: e2ePath})
	e2eQuery := &LogicalQuery{
		Statement:    testParseSQLToNode(t, "SELECT 1 LIMIT 5 OFFSET 2"),
		ConstantRows: 1,
		Root:         &explain.VirtualTable{},
	}
	e2eDesign := NewPhysicalDesign(nil)
	e2eOpts := RecommendationOptimizeOptions()
	coldBackend := NewInternalWhatIfBackendWithCache(nil, nil, e2eCache)
	coldPlan, err := coldBackend.Optimize(context.Background(), e2eQuery, e2eDesign, e2eOpts)
	if err != nil || coldPlan == nil || !coldPlan.Valid {
		t.Fatalf("cold Optimize failed: plan=%+v err=%v", coldPlan, err)
	}
	if err := e2eCache.Flush(); err != nil {
		t.Fatal(err)
	}
	warmCache := newContractPlanCache(t, &OptimizationCacheConfig{MaxEntries: 8, TTL: time.Hour, PersistencePath: e2ePath})
	warmBackend := NewInternalWhatIfBackendWithCache(nil, nil, warmCache)
	warmPlan, err := warmBackend.Optimize(context.Background(), e2eQuery, e2eDesign, e2eOpts)
	if err != nil || warmPlan == nil || !warmPlan.Valid {
		t.Fatalf("warm Optimize failed: plan=%+v err=%v", warmPlan, err)
	}
	if stats := warmBackend.CacheStats(); stats.PlanHits != 1 || stats.PlanMisses != 0 {
		t.Fatalf("expected persisted cache hit after reload: %+v", stats)
	}
	if !reflect.DeepEqual(warmPlan, cloneQueryPlanEstimate(coldPlan)) {
		t.Fatalf("persisted cache hit diverged from cold plan:\nwarm: %#v\ncold: %#v", warmPlan.Root, coldPlan.Root)
	}
	if c, ok := planDetailInt64(warmPlan.Root.Details, "count"); !ok || c != 5 {
		t.Fatalf("warm Optimize plan lost LIMIT count int64 type: (%d,%v) details=%#v", c, ok, warmPlan.Root.Details)
	}

	// Counterexample 1: legacy v3 file with untagged Details must be ignored without decode error.
	v3Path := filepath.Join(t.TempDir(), "v3.json")
	v3Raw := fmt.Sprintf(`{"version":3,"entries":[{"key":"legacy_v3","expires_at":%q,"plan":{"Valid":true,"Root":{"Operator":"INDEX_SCAN","Details":{"query_block_id":1,"partitions":["p0"]}}}}]}`,
		time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano))
	if err := os.WriteFile(v3Path, []byte(v3Raw), 0o600); err != nil {
		t.Fatal(err)
	}
	v3Cache := newContractPlanCache(t, &OptimizationCacheConfig{MaxEntries: 8, TTL: time.Hour, PersistencePath: v3Path})
	if _, ok := v3Cache.get("legacy_v3"); ok {
		t.Fatal("legacy v3 persisted cache entries must be ignored")
	}

	// Counterexample 2: malformed current-version detail type tag must fail explicitly on load.
	badPath := filepath.Join(t.TempDir(), "bad_v4.json")
	badRaw := fmt.Sprintf(`{"version":%d,"entries":[{"key":"bad","expires_at":%q,"plan":{"Valid":true,"Root":{"Operator":"INDEX_SCAN","Details":{"x":{"t":"unsupported_type","v":1}}}}}]}`,
		persistedOptimizationCacheVersion, time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano))
	if err := os.WriteFile(badPath, []byte(badRaw), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSharedOptimizationCache(&OptimizationCacheConfig{MaxEntries: 8, TTL: time.Hour, PersistencePath: badPath}); err == nil {
		t.Fatal("expected decode error for unknown persisted detail type tag")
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

func TestOptimizationCacheDetailsIsolationAndAtomicCounters(t *testing.T) {
	// Concurrent cache reads update atomic counters cleanly,
	// isolate Details slices, and preserve typed Details across persistence.
	path := filepath.Join(t.TempDir(), "plans.json")
	shared, err := NewSharedOptimizationCache(&OptimizationCacheConfig{
		MaxEntries:      16,
		TTL:             time.Hour,
		PersistencePath: path,
	})
	if err != nil {
		t.Fatalf("NewSharedOptimizationCache failed: %v", err)
	}
	defer func() { _ = shared.Close() }()

	plan := &QueryPlanEstimate{
		Valid:     true,
		TotalCost: 42.5,
		Root: &PlanNode{
			Operator: PlanLimit,
			Details: map[string]any{
				"query_block_id": 2,
				"count":          int64(50),
				"offset":         int64(10),
				"matched_prefix": 2,
				"partitions":     []string{"p0", "p1"},
			},
		},
	}
	shared.put("k1", plan)
	got1, ok := shared.get("k1")
	if !ok {
		t.Fatal("expected cached entry k1")
	}
	parts := got1.Root.Details["partitions"].([]string)
	parts[0] = "MUTATED"

	got2, ok := shared.get("k1")
	if !ok {
		t.Fatal("expected cached entry k1 on second read")
	}
	if !reflect.DeepEqual([]string{"p0", "p1"}, got2.Root.Details["partitions"]) {
		t.Fatalf("mutating caller slice corrupted cached PlanNode: %v", got2.Root.Details["partitions"])
	}

	if err := shared.Flush(); err != nil {
		t.Fatalf("Flush failed: %v", err)
	}
	reloaded, err := NewSharedOptimizationCache(&OptimizationCacheConfig{
		MaxEntries:      16,
		TTL:             time.Hour,
		PersistencePath: path,
	})
	if err != nil {
		t.Fatalf("reload NewSharedOptimizationCache failed: %v", err)
	}
	defer func() { _ = reloaded.Close() }()

	persisted, ok := reloaded.get("k1")
	if !ok {
		t.Fatal("expected persisted entry k1")
	}
	if persisted.Root.Details["query_block_id"] != 2 ||
		persisted.Root.Details["count"] != int64(50) ||
		persisted.Root.Details["offset"] != int64(10) ||
		persisted.Root.Details["matched_prefix"] != 2 ||
		!reflect.DeepEqual([]string{"p0", "p1"}, persisted.Root.Details["partitions"]) {
		t.Fatalf("persisted Details mismatch: %#v", persisted.Root.Details)
	}

	// Concurrent atomic counters on in-memory caches under -race.
	localCache := newOptimizationPlanCache()
	localCache.put("p", plan)
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				_, _ = localCache.get("p")
				_, _ = localCache.get("missing")
			}
		}()
	}
	wg.Wait()
	st := localCache.stats()
	if st.Hits != 320 || st.Misses != 320 {
		t.Fatalf("atomic stats = %+v, want Hits=320 Misses=320", st)
	}
}

func TestOptimizationCacheKeyExistsSensitivity(t *testing.T) {
	makeKey := func(outerColType, outerCollation, switchStr string, probe *OrderedProbeProfile) string {
		pInfo := makeTypedSemijoinTableInfo("p", 1000,
			[]*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
				{Name: "k", NameL: "k", DataType: "varchar", ColumnType: outerColType, DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: outerCollation},
			},
			[]*db.ColumnStats{{Name: "id", DistinctCount: 1000}, {Name: "k", DistinctCount: 1000}},
		)
		cInfo := makeTypedSemijoinTableInfo("c", 50000,
			[]*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
				{Name: "k", NameL: "k", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
			},
			[]*db.ColumnStats{{Name: "id", DistinctCount: 50000}, {Name: "k", DistinctCount: 1000}},
		)
		v := util.ParseVersion("8.0.36")
		sw := db.ParseOptimizerSwitchFor(switchStr, &v)
		pInfo.Stats.OptimizerSwitches = sw
		cInfo.Stats.OptimizerSwitches = sw

		q, keyed := buildSemijoinTestQuery(t,
			"SELECT p.id FROM p WHERE EXISTS (SELECT 1 FROM c WHERE c.k = p.k)",
			map[string]*db.TableInfo{"p": pInfo, "c": cInfo})
		var dbCtx *db.DBContext
		if probe != nil {
			dbCtx = &db.DBContext{Context: WithOrderedProbeProfile(context.Background(), *probe)}
		}
		backend := NewInternalWhatIfBackend(dbCtx, keyed)
		opts := RecommendationOptimizeOptions()
		opts.hasWhereExists = true
		return backend.optimizationCacheKey(q, NewPhysicalDesign(keyed), opts)
	}

	const defaultSwitches = "semijoin=on,firstmatch=on,loosescan=on,duplicateweedout=on,materialization=on"
	baseKey := makeKey("varchar(32)", "utf8mb4_0900_ai_ci", defaultSwitches, nil)
	sameKey := makeKey("varchar(32)", "utf8mb4_0900_ai_ci", defaultSwitches, nil)
	diffTypeKey := makeKey("varchar(64)", "utf8mb4_0900_ai_ci", defaultSwitches, nil)
	diffCollationKey := makeKey("varchar(32)", "utf8mb4_bin", defaultSwitches, nil)
	diffSwitchKey := makeKey("varchar(32)", "utf8mb4_0900_ai_ci", "semijoin=off", nil)
	diffProbeKey := makeKey("varchar(32)", "utf8mb4_0900_ai_ci", defaultSwitches,
		&OrderedProbeProfile{
			StatisticsIdentity: "snap-1",
			Levels: []ProbeLevel{
				{Relation: relation.Key{Database: "test", Table: "p"}, OrderKey: []string{"id"}},
				{Relation: relation.Key{Database: "test", Table: "c"}, Links: []ProbeLink{{Column: "k", ParentColumn: "k"}}},
			},
			OuterKey: []string{"id"},
			Required: 10,
			Full:     ProbeWorkCounts{Bindings: 1000, Hits: 100, MiddleMisses: 0, LeafProbes: 1000},
			Prefix:   ProbeWorkCounts{Bindings: 100, Hits: 10, MiddleMisses: 0, LeafProbes: 100},
		})

	if baseKey == "" {
		t.Fatal("expected non-empty cache key")
	}
	if baseKey != sameKey {
		t.Fatalf("identical inputs produced different cache keys: %s vs %s", baseKey, sameKey)
	}
	for name, other := range map[string]string{
		"column_type":           diffTypeKey,
		"collation":             diffCollationKey,
		"optimizer_switch":      diffSwitchKey,
		"ordered_probe_profile": diffProbeKey,
	} {
		if baseKey == other {
			t.Fatalf("%s change must invalidate cache key", name)
		}
	}
}
