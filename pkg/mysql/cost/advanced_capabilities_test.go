package cost

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
)

func advancedCostTableInfo(rows int64) *db.TableInfo {
	stats := &db.TableStats{
		TotalRows: rows, TotalPages: rows / 100, RowsPerPage: 100,
		BufferPoolSize: 64 * 1024 * 1024,
		OptimizerSwitches: &db.OptimizerSwitches{
			IndexConditionPushdown: true, MRR: true, BatchedKeyAccess: true,
		},
	}
	return &db.TableInfo{
		Meta: &db.TableMeta{Name: "orders", Rows: rows, DataLength: rows * 128}, Stats: stats,
		PageConfig: &db.PageConfig{RowsPerPage: 100, EstimatedPages: rows / 100, DataLength: rows * 128},
	}
}

func TestApplyOptimizerSwitchesUsesServerBuffers(t *testing.T) {
	info := advancedCostTableInfo(10000)
	info.Stats.JoinBufferSize = 2 * 1024 * 1024
	info.Stats.ReadRndBufferSize = 3 * 1024 * 1024
	backend := NewInternalWhatIfBackend(nil, keyedTableInfos(map[string]*db.TableInfo{"orders": info}))
	options := backend.applyOptimizerSwitches(DefaultGlobalOptimizeOptions())
	if options.BKAJoinBufferBytes != info.Stats.JoinBufferSize || options.MRRBufferBytes != info.Stats.ReadRndBufferSize {
		t.Fatalf("server buffers not applied: %#v", options)
	}
	info.Stats.OptimizerSwitches.BatchedKeyAccess = false
	info.Stats.OptimizerSwitches.MRR = false
	options = backend.applyOptimizerSwitches(DefaultGlobalOptimizeOptions())
	if !options.DisableBKA || !options.DisableMRR {
		t.Fatalf("optimizer switches not applied: %#v", options)
	}
}

func TestIndexConditionPushdownAndClusterFactorReduceLookupCost(t *testing.T) {
	info := advancedCostTableInfo(100000)
	index := db.NewVirtualIndex("orders", "idx_status_created", []string{"status", "created_at"}, &db.IndexStats{
		TreeHeight: 2, LeafPages: 500, ClusterFactor: 0.1, ClusterFactorValid: true,
	})
	ctx := NewCostContext(nil)
	withoutICP := estimateSingleIndexCost80WithOptions(ctx, index, info, 0.2, 20000, false, false,
		indexAccessCostOptions{RowsAfterICP: 20000, ClusterFactor: 0.9})
	withICP := estimateSingleIndexCost80WithOptions(ctx, index, info, 0.2, 20000, false, false,
		indexAccessCostOptions{RowsAfterICP: 2000, ICPSelectivity: 0.1, UseICP: true, ClusterFactor: 0.1})
	if withICP.TotalCost >= withoutICP.TotalCost {
		t.Fatalf("ICP/locality did not reduce lookup cost: without=%v with=%v", withoutICP.TotalCost, withICP.TotalCost)
	}
	if !strings.Contains(withICP.Details, "rows_after_icp=2000") || !strings.Contains(withICP.Details, "cluster_factor=0.100") {
		t.Fatalf("ICP details missing: %s", withICP.Details)
	}
}

func TestIndexMergeAllowsPrimaryRangeRORIntersection(t *testing.T) {
	info := advancedCostTableInfo(100000)
	primary := &IndexCandidate{Index: db.NewVirtualIndex("orders", "PRIMARY", []string{"id"}, &db.IndexStats{
		IsPrimary: true, IsUnique: true, TreeHeight: 2, LeafPages: 1000,
	}), Selectivity: 0.2, ROREligible: true}
	status := &IndexCandidate{Index: db.NewVirtualIndex("orders", "idx_status", []string{"status"}, &db.IndexStats{
		TreeHeight: 2, LeafPages: 300,
	}), Selectivity: 0.1, IsEquality: true, ROREligible: true}
	cost := estimateIndexMergeIntersectionCandidates(NewCostContext(nil), []*IndexCandidate{primary, status}, info, 0.02, 2000)
	if cost == nil || !strings.Contains(cost.Details, "2-way") {
		t.Fatalf("range ROR intersection was not costed: %#v", cost)
	}
}

func TestIndexMergeUnionOfIntersections(t *testing.T) {
	info := advancedCostTableInfo(100000)
	branches := []*ConjunctCostResult{
		{CanUseIndex: true, IsIndexMerge: true, Cost: &QueryCost{IOCost: 20, CPUCost: 5,
			RowsExaminedPerScan: 5000, indexesUsed: []string{"idx_a", "idx_b"}}},
		{CanUseIndex: true, Cost: &QueryCost{IOCost: 10, CPUCost: 3,
			RowsExaminedPerScan: 2000, indexesUsed: []string{"idx_c"}}},
	}
	result := estimateIndexMergeUnionOfIntersections(NewCostContext(nil), branches, info, 0.05, 5000)
	if result == nil || !strings.Contains(result.Details, "Union-of-Intersections") || len(result.indexesUsed) != 3 {
		t.Fatalf("union-of-intersections was not costed: %#v", result)
	}
}

func TestSharedOptimizationCacheCapacityAndPersistence(t *testing.T) {
	path := t.TempDir() + "/global-cost-cache.json"
	cache, err := NewSharedOptimizationCache(&OptimizationCacheConfig{MaxEntries: 2, TTL: time.Hour, PersistencePath: path})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"a", "b", "c"} {
		cache.put(key, &QueryPlanEstimate{Valid: true, TotalCost: 1, Root: &PlanNode{Operator: PlanValues, TotalCost: 1, OutputRows: 1}})
	}
	if _, ok := cache.get("a"); ok {
		t.Fatal("LRU capacity did not evict the oldest plan")
	}
	if err := cache.Flush(); err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.get("c"); !ok {
		t.Fatal("Flush dropped the in-memory plan")
	}
	reloaded, err := NewSharedOptimizationCache(&OptimizationCacheConfig{MaxEntries: 2, TTL: time.Hour, PersistencePath: path})
	if err != nil {
		t.Fatal(err)
	}
	if plan, ok := reloaded.get("c"); !ok || plan == nil || !plan.Valid {
		t.Fatalf("persistent plan was not restored: %#v %v", plan, ok)
	}
	if err := reloaded.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.get("c"); ok {
		t.Fatal("Close left an in-memory plan")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("persistence file after Close = %v, want removed", err)
	}
	if err := reloaded.Close(); err != nil {
		t.Fatal(err)
	}

	memory, err := NewSharedOptimizationCache(&OptimizationCacheConfig{MaxEntries: 2, TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	memory.put("memory", &QueryPlanEstimate{Valid: true, TotalCost: 1, Root: &PlanNode{Operator: PlanValues, TotalCost: 1, OutputRows: 1}})
	if err := memory.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := memory.get("memory"); ok {
		t.Fatal("Close left a memory-only plan")
	}
}

func TestSharedOptimizationCacheReusesPlanAcrossBackends(t *testing.T) {
	cache, err := NewSharedOptimizationCache(&OptimizationCacheConfig{MaxEntries: 4, TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	query := &LogicalQuery{Statement: testParseSQLToNode(t, "SELECT 1"), ConstantRows: 1, Root: &explain.VirtualTable{}}
	design := NewPhysicalDesign(nil)
	first := NewInternalWhatIfBackendWithCache(nil, nil, cache)
	if _, err := first.Optimize(context.Background(), query, design, DefaultGlobalOptimizeOptions()); err != nil {
		t.Fatal(err)
	}
	second := NewInternalWhatIfBackendWithCache(nil, nil, cache)
	if _, err := second.Optimize(context.Background(), query, design, DefaultGlobalOptimizeOptions()); err != nil {
		t.Fatal(err)
	}
	if stats := second.CacheStats(); stats.PlanHits == 0 {
		t.Fatalf("shared cache did not record a cross-backend hit: %#v", stats)
	}
}
