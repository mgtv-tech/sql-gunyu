package optimizer

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

func estimateSemanticSafetyPlan(t *testing.T, sql string, infos map[string]*db.TableInfo, design *cost.PhysicalDesign) *cost.QueryPlanEstimate {
	t.Helper()

	ctx := buildGlobalCostContext(t, sql, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatalf("build logical query: %v", err)
	}
	if design == nil {
		design = cost.NewPhysicalDesign(keyedTableInfos(infos))
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, design, cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("optimize: plan=%#v err=%v", plan, err)
	}
	return plan
}

func TestInternalWhatIfPreservesDistinctWithCandidateIndex(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000, "tenant_id": 1000})
	infos := map[string]*db.TableInfo{"orders": info}
	sql := "SELECT DISTINCT user_id FROM orders WHERE tenant_id = 42"

	before := estimateSemanticSafetyPlan(t, sql, infos, nil)
	candidate := cost.NewPhysicalDesign(keyedTableInfos(infos))
	index, err := info.BuildVirtualIndex("orders", []string{"tenant_id", "user_id"}, false)
	if err != nil {
		t.Fatal(err)
	}
	candidate.Tables[tableKey("orders")].AddedIndexes = append(candidate.Tables[tableKey("orders")].AddedIndexes, index)
	after := estimateSemanticSafetyPlan(t, sql, infos, candidate)

	if !planHasOperator(before.Root, cost.PlanDistinct) || !planHasOperator(after.Root, cost.PlanDistinct) {
		t.Fatalf("DISTINCT operator must remain before=%s after=%s", before.Root, after.Root)
	}
	if after.OutputRows != before.OutputRows {
		t.Fatalf("DISTINCT output changed after candidate index: before=%d after=%d", before.OutputRows, after.OutputRows)
	}
}

func TestInternalWhatIfPreservesLimitRowsWithOrderingCandidate(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{
		"id": 100000, "tenant_id": 1000, "created_at": 100000,
	})
	infos := map[string]*db.TableInfo{"orders": info}
	sql := "SELECT id FROM orders WHERE tenant_id = 42 ORDER BY created_at LIMIT 10"

	before := estimateSemanticSafetyPlan(t, sql, infos, nil)
	candidate := cost.NewPhysicalDesign(keyedTableInfos(infos))
	index, err := info.BuildVirtualIndex("orders", []string{"tenant_id", "created_at"}, false)
	if err != nil {
		t.Fatal(err)
	}
	candidate.Tables[tableKey("orders")].AddedIndexes = append(candidate.Tables[tableKey("orders")].AddedIndexes, index)
	after := estimateSemanticSafetyPlan(t, sql, infos, candidate)

	if before.Root.Operator != cost.PlanLimit || after.Root.Operator != cost.PlanLimit {
		t.Fatalf("LIMIT operator must remain at root before=%s after=%s", before.Root, after.Root)
	}
	if before.OutputRows != 10 || after.OutputRows != 10 {
		t.Fatalf("LIMIT output changed: before=%d after=%d", before.OutputRows, after.OutputRows)
	}
}

func TestInternalWhatIfPreservesSingleTableUpdateLimit(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{
		"tenant_id": 1000, "created_at": 100000, "amount": 100000,
	})
	infos := map[string]*db.TableInfo{"orders": info}
	sql := "UPDATE orders SET amount = amount + 1 WHERE tenant_id = 42 ORDER BY created_at LIMIT 5"

	before := estimateSemanticSafetyPlan(t, sql, infos, nil)
	candidate := cost.NewPhysicalDesign(keyedTableInfos(infos))
	index, err := info.BuildVirtualIndex("orders", []string{"tenant_id", "created_at"}, false)
	if err != nil {
		t.Fatal(err)
	}
	candidate.Tables[tableKey("orders")].AddedIndexes = append(candidate.Tables[tableKey("orders")].AddedIndexes, index)
	after := estimateSemanticSafetyPlan(t, sql, infos, candidate)

	if !planHasOperator(before.Root, cost.PlanUpdate) || !planHasOperator(after.Root, cost.PlanUpdate) {
		t.Fatalf("UPDATE operator must remain before=%s after=%s", before.Root, after.Root)
	}
	if !planHasOperator(before.Root, cost.PlanLimit) || !planHasOperator(after.Root, cost.PlanLimit) {
		t.Fatalf("DML LIMIT operator must remain before=%s after=%s", before.Root, after.Root)
	}
	if before.OutputRows != 5 || after.OutputRows != 5 {
		t.Fatalf("UPDATE LIMIT affected rows changed: before=%d after=%d", before.OutputRows, after.OutputRows)
	}
}
