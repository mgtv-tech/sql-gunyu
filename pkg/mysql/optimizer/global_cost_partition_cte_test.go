package optimizer

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

func TestInternalWhatIfExplicitPartitionScopesWholePlan(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"tenant_id": 1000})
	addGlobalCostRangePartitions(info)
	infos := map[string]*db.TableInfo{"orders": info}
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders PARTITION(p1) WHERE tenant_id = 150", infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	access := findPlanNode(plan.Root, cost.PlanTableScan)
	if access == nil {
		access = findPlanNode(plan.Root, cost.PlanIndexScan)
	}
	if access == nil || access.Details["partition_pruned"] != true || access.Details["partition_explicit"] != true {
		t.Fatalf("partition details missing: %#v", access)
	}
	partitions, _ := access.Details["partitions"].([]string)
	if len(partitions) != 1 || partitions[0] != "p1" {
		t.Fatalf("partitions=%v, want [p1]", partitions)
	}
	if plan.RowsExamined > 20000 || info.GetTableRows() != 100000 {
		t.Fatalf("examined=%d cached rows=%d", plan.RowsExamined, info.GetTableRows())
	}
}

func TestInternalWhatIfRecursiveCTEPlansLinearIterations(t *testing.T) {
	ctx := buildGlobalCostContext(t, `WITH RECURSIVE seq(n) AS (
		SELECT 1
		UNION ALL
		SELECT n + 1 FROM seq WHERE n < 10
	) SELECT n FROM seq`, nil)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, nil).Optimize(
		context.Background(), logical, cost.NewPhysicalDesign(nil), cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	recursive := findPlanNode(plan.Root, cost.PlanRecursiveCTE)
	if recursive == nil {
		t.Fatalf("recursive plan missing: %s", plan.Root)
	}
	if got := recursive.Details["iterations"]; got != 9 {
		t.Fatalf("iterations=%v, want 9", got)
	}
	if got := recursive.Details["termination"]; got != "linear_predicate_bound" {
		t.Fatalf("termination=%v", got)
	}
	if plan.OutputRows != 10 {
		t.Fatalf("output rows=%d, want 10", plan.OutputRows)
	}
	deltas, _ := recursive.Details["delta_rows"].([]int64)
	if len(deltas) != 10 || deltas[0] != 1 || deltas[len(deltas)-1] != 1 {
		t.Fatalf("delta rows=%v", deltas)
	}
}

func TestInternalWhatIfRecursiveCTEUsesDepthSafetyBoundary(t *testing.T) {
	ctx := buildGlobalCostContext(t, `WITH RECURSIVE seq(n) AS (
		SELECT 1
		UNION ALL
		SELECT n + 1 FROM seq
	) SELECT n FROM seq`, nil)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	options := cost.DefaultGlobalOptimizeOptions()
	options.RecursiveCTEMaxIterations = 5
	plan, err := cost.NewInternalWhatIfBackend(nil, nil).Optimize(
		context.Background(), logical, cost.NewPhysicalDesign(nil), options)
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	recursive := findPlanNode(plan.Root, cost.PlanRecursiveCTE)
	if recursive == nil || recursive.Details["iterations"] != 5 || recursive.Details["termination"] != "cte_max_recursion_depth" {
		t.Fatalf("recursive details=%#v", recursive)
	}
	if plan.OutputRows != 6 || len(plan.Warnings) == 0 || plan.Confidence > 0.45 {
		t.Fatalf("rows=%d confidence=%v warnings=%v", plan.OutputRows, plan.Confidence, plan.Warnings)
	}
}

func TestInternalWhatIfRecursiveCTESpillsToDisk(t *testing.T) {
	ctx := buildGlobalCostContext(t, `WITH RECURSIVE seq(n) AS (
		SELECT 1
		UNION ALL
		SELECT n + 1 FROM seq WHERE n < 4
	) SELECT n FROM seq`, nil)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	options := cost.DefaultGlobalOptimizeOptions()
	options.RecursiveCTEMemoryBytes = 200
	options.RecursiveCTEDefaultRowWidth = 100
	plan, err := cost.NewInternalWhatIfBackend(nil, nil).Optimize(
		context.Background(), logical, cost.NewPhysicalDesign(nil), options)
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	recursive := findPlanNode(plan.Root, cost.PlanRecursiveCTE)
	if recursive == nil || recursive.Details["spilled_to_disk"] != true {
		t.Fatalf("recursive details=%#v", recursive)
	}
}

func TestInternalWhatIfRecursiveCTECanUseParameterizedIndex(t *testing.T) {
	info := globalCostTableInfo("items", 100000, map[string]int64{"id": 100000, "order_id": 10000})
	infos := map[string]*db.TableInfo{"items": info}
	ctx := buildGlobalCostContext(t, `WITH RECURSIVE tree(id) AS (
		SELECT id FROM items WHERE id = 1
		UNION ALL
		SELECT items.id FROM tree JOIN items ON items.order_id = tree.id WHERE tree.id < 100
	) SELECT id FROM tree`, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	backend := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos))
	options := cost.DefaultGlobalOptimizeOptions()
	options.RecursiveCTEMaxIterations = 2
	baseline := cost.NewPhysicalDesign(keyedTableInfos(infos))
	before, err := backend.Optimize(context.Background(), logical, baseline, options)
	if err != nil || before == nil || !before.Valid {
		t.Fatalf("before=%#v err=%v", before, err)
	}
	index, err := info.BuildVirtualIndex("items", []string{"order_id"}, false)
	if err != nil {
		t.Fatal(err)
	}
	candidate := baseline.Clone()
	candidate.Tables[tableKey("items")].AddedIndexes = append(candidate.Tables[tableKey("items")].AddedIndexes, index)
	after, err := backend.Optimize(context.Background(), logical, candidate, options)
	if err != nil || after == nil || !after.Valid {
		t.Fatalf("after=%#v err=%v", after, err)
	}
	if after.TotalCost >= before.TotalCost {
		t.Fatalf("before=%v after=%v", before.TotalCost, after.TotalCost)
	}
	lookup := findPlanNode(after.Root, cost.PlanParameterizedLookup)
	if lookup == nil || lookup.Details["index_used"] != index.Name {
		t.Fatalf("parameterized lookup=%#v, index=%s", lookup, index.Name)
	}
}

func TestInternalWhatIfUnknownExplicitPartitionIsNotEvaluable(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"tenant_id": 1000})
	addGlobalCostRangePartitions(info)
	infos := map[string]*db.TableInfo{"orders": info}
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders PARTITION(missing)", infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
	if err != nil {
		t.Fatal(err)
	}
	if plan == nil || plan.Valid || len(plan.Unsupported) == 0 {
		t.Fatalf("plan=%#v, want explicit unsupported reason", plan)
	}
}

func TestInternalWhatIfInfersRangePartitionPruning(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"tenant_id": 1000})
	addGlobalCostRangePartitions(info)
	infos := map[string]*db.TableInfo{"orders": info}
	ctx := buildGlobalCostContext(t, "SELECT id FROM orders WHERE tenant_id >= 150", infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	access := findPlanNode(plan.Root, cost.PlanTableScan)
	if access == nil {
		access = findPlanNode(plan.Root, cost.PlanIndexScan)
	}
	partitions, _ := access.Details["partitions"].([]string)
	if access.Details["partition_pruned"] != true || len(partitions) != 3 {
		t.Fatalf("access=%#v partitions=%v", access, partitions)
	}
	for i, want := range []string{"p1", "p2", "pmax"} {
		if partitions[i] != want {
			t.Fatalf("partitions=%v, want [p1 p2 pmax]", partitions)
		}
	}
}
