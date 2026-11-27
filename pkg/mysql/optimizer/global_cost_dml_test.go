package optimizer

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

func TestInternalWhatIfUpdateBalancesLookupAndWriteCost(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"tenant_id": 1000, "created_at": 100000})
	infos := map[string]*db.TableInfo{"orders": info}
	ctx := buildGlobalCostContext(t, "UPDATE orders SET created_at = 1 WHERE tenant_id = 42", infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	backend := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos))
	baseline := cost.NewPhysicalDesign(keyedTableInfos(infos))
	before, err := backend.Optimize(context.Background(), logical, baseline, cost.DefaultGlobalOptimizeOptions())
	if err != nil || before == nil || !before.Valid {
		t.Fatalf("before=%#v err=%v", before, err)
	}
	index, err := info.BuildVirtualIndex("orders", []string{"tenant_id"}, false)
	if err != nil {
		t.Fatal(err)
	}
	candidate := baseline.Clone()
	candidate.Tables[tableKey("orders")].AddedIndexes = append(candidate.Tables[tableKey("orders")].AddedIndexes, index)
	after, err := backend.Optimize(context.Background(), logical, candidate, cost.DefaultGlobalOptimizeOptions())
	if err != nil || after == nil || !after.Valid {
		t.Fatalf("after=%#v err=%v", after, err)
	}
	if after.TotalCost >= before.TotalCost || !planHasOperator(after.Root, cost.PlanUpdate) || !planHasOperator(after.Root, cost.PlanIndexScan) {
		t.Fatalf("before=%s after=%s", before.Root, after.Root)
	}
	maintained, _ := after.Root.Details["maintained_indexes"].(int)
	if maintained != 0 {
		t.Fatalf("unmodified lookup index should not be maintained, got %d", maintained)
	}
}

func TestInternalWhatIfInsertCandidateIndexAddsWriteAmplification(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"tenant_id": 1000})
	infos := map[string]*db.TableInfo{"orders": info}
	ctx := buildGlobalCostContext(t, "INSERT INTO orders (id, tenant_id) VALUES (1, 42), (2, 43)", infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	backend := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos))
	baseline := cost.NewPhysicalDesign(keyedTableInfos(infos))
	before, err := backend.Optimize(context.Background(), logical, baseline, cost.DefaultGlobalOptimizeOptions())
	if err != nil || before == nil || !before.Valid {
		t.Fatalf("before=%#v err=%v", before, err)
	}
	index, err := info.BuildVirtualIndex("orders", []string{"tenant_id"}, false)
	if err != nil {
		t.Fatal(err)
	}
	candidate := baseline.Clone()
	candidate.Tables[tableKey("orders")].AddedIndexes = append(candidate.Tables[tableKey("orders")].AddedIndexes, index)
	after, err := backend.Optimize(context.Background(), logical, candidate, cost.DefaultGlobalOptimizeOptions())
	if err != nil || after == nil || !after.Valid {
		t.Fatalf("after=%#v err=%v", after, err)
	}
	if after.TotalCost <= before.TotalCost || after.OutputRows != 2 || !planHasOperator(after.Root, cost.PlanInsert) {
		t.Fatalf("before=%s after=%s", before.Root, after.Root)
	}
	maintained, _ := after.Root.Details["maintained_indexes"].(int)
	if maintained != 1 {
		t.Fatalf("maintained indexes=%d, want 1", maintained)
	}
}

func TestInternalWhatIfDeleteMaintainsAllSecondaryIndexes(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"tenant_id": 1000})
	existing, err := info.BuildVirtualIndex("orders", []string{"tenant_id"}, false)
	if err != nil {
		t.Fatal(err)
	}
	infos := map[string]*db.TableInfo{"orders": info}
	ctx := buildGlobalCostContext(t, "DELETE FROM orders WHERE tenant_id = 42 LIMIT 10", infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	design := cost.NewPhysicalDesign(keyedTableInfos(infos))
	design.Tables[tableKey("orders")].AddedIndexes = append(design.Tables[tableKey("orders")].AddedIndexes, existing)
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, design, cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	if plan.OutputRows != 10 || !planHasOperator(plan.Root, cost.PlanDelete) {
		t.Fatalf("plan=%s", plan.Root)
	}
	maintained, _ := plan.Root.Details["maintained_indexes"].(int)
	if maintained != 1 {
		t.Fatalf("maintained indexes=%d, want 1", maintained)
	}
}

func TestInternalWhatIfMultiTableUpdateDistributesWriteCost(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"users":  globalCostTableInfo("users", 10000, map[string]int64{"id": 10000, "name": 10000}),
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000, "tenant_id": 1000, "status": 4}),
	}
	ctx := buildGlobalCostContext(t,
		"UPDATE users u JOIN orders o ON u.id = o.user_id SET u.name = 'active', o.status = 1 WHERE o.tenant_id = 42", infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	if logical.DML == nil || len(logical.DML.Targets) != 2 || logical.DML.Read == nil {
		t.Fatalf("logical DML=%#v", logical.DML)
	}
	if logical.DML.Targets[0].Table != "users" || logical.DML.Targets[0].UpdatedColumns[0] != "name" ||
		logical.DML.Targets[1].Table != "orders" || logical.DML.Targets[1].UpdatedColumns[0] != "status" {
		t.Fatalf("targets=%#v", logical.DML.Targets)
	}

	backend := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos))
	baseline := cost.NewPhysicalDesign(keyedTableInfos(infos))
	updatedIndex, err := infos["users"].BuildVirtualIndex("users", []string{"name"}, false)
	if err != nil {
		t.Fatal(err)
	}
	baseline.Tables[tableKey("users")].AddedIndexes = append(baseline.Tables[tableKey("users")].AddedIndexes, updatedIndex)
	before, err := backend.Optimize(context.Background(), logical, baseline, cost.DefaultGlobalOptimizeOptions())
	if err != nil || before == nil || !before.Valid {
		t.Fatalf("before=%#v err=%v", before, err)
	}
	lookup, err := infos["orders"].BuildVirtualIndex("orders", []string{"tenant_id"}, false)
	if err != nil {
		t.Fatal(err)
	}
	candidate := baseline.Clone()
	candidate.Tables[tableKey("orders")].AddedIndexes = append(candidate.Tables[tableKey("orders")].AddedIndexes, lookup)
	after, err := backend.Optimize(context.Background(), logical, candidate, cost.DefaultGlobalOptimizeOptions())
	if err != nil || after == nil || !after.Valid {
		t.Fatalf("after=%#v err=%v", after, err)
	}
	if after.TotalCost >= before.TotalCost || !planHasOperator(after.Root, cost.PlanUpdate) {
		t.Fatalf("before=%s after=%s", before.Root, after.Root)
	}
	writes, ok := after.Root.Details["target_writes"].([]map[string]any)
	if !ok || len(writes) != 2 || after.OutputRows <= 0 {
		t.Fatalf("details=%v output_rows=%d", after.Root.Details, after.OutputRows)
	}
	for _, write := range writes {
		if rows, _ := write["affected_rows"].(int64); rows <= 0 {
			t.Fatalf("target write has no affected rows: %v", write)
		}
	}
	if maintained, _ := after.Root.Details["maintained_indexes"].(int); maintained != 1 {
		t.Fatalf("maintained_indexes=%d, want only users(name)", maintained)
	}
}

func TestInternalWhatIfMultiTableDeleteTracksEachTarget(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"users":  globalCostTableInfo("users", 10000, map[string]int64{"id": 10000}),
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000, "tenant_id": 1000}),
	}
	ctx := buildGlobalCostContext(t,
		"DELETE u, o FROM users u JOIN orders o ON u.id = o.user_id WHERE o.tenant_id = 42", infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	if logical.DML == nil || len(logical.DML.Targets) != 2 || logical.DML.Read == nil {
		t.Fatalf("logical DML=%#v", logical.DML)
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(
		context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	writes, ok := plan.Root.Details["target_writes"].([]map[string]any)
	if !planHasOperator(plan.Root, cost.PlanDelete) || !ok || len(writes) != 2 || plan.OutputRows <= 0 {
		t.Fatalf("plan=%s details=%v", plan.Root, plan.Root.Details)
	}
}

func TestInternalWhatIfInsertSelectCombinesSourceAndTargetWrite(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"tenant_id": 1000}),
		"users":  globalCostTableInfo("users", 10000, map[string]int64{"id": 10000}),
	}
	ctx := buildGlobalCostContext(t, "INSERT INTO orders (id, tenant_id) SELECT id, id FROM users WHERE id = 1", infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	if logical.DML == nil || logical.DML.Source == nil {
		t.Fatalf("logical DML source missing: %#v", logical.DML)
	}
	design := cost.NewPhysicalDesign(keyedTableInfos(infos))
	targetIndex, err := infos["orders"].BuildVirtualIndex("orders", []string{"tenant_id"}, false)
	if err != nil {
		t.Fatal(err)
	}
	design.Tables[tableKey("orders")].AddedIndexes = append(design.Tables[tableKey("orders")].AddedIndexes, targetIndex)
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, design, cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	if !planHasOperator(plan.Root, cost.PlanInsert) || len(plan.Root.Children) != 1 || plan.OutputRows != 1 {
		t.Fatalf("plan=%s", plan.Root)
	}
	maintained, _ := plan.Root.Details["maintained_indexes"].(int)
	if maintained != 1 || plan.Root.Details["read_cost"].(float64) <= 0 {
		t.Fatalf("details=%v", plan.Root.Details)
	}
}
