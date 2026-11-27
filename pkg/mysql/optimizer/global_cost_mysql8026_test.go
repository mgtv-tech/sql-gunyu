package optimizer

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

func TestInternalWhatIfThreeTableJoinReordersAroundSelectiveDriver(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"customers": globalCostTableInfo("customers", 100, map[string]int64{"id": 100}),
		"orders":    globalCostTableInfo("orders", 100000, map[string]int64{"id": 100000, "customer_id": 100}),
		"items":     globalCostTableInfo("items", 1000000, map[string]int64{"order_id": 100000}),
	}
	ctx := buildGlobalCostContext(t, `
		SELECT c.id
		FROM items i
		JOIN orders o ON o.id = i.order_id
		JOIN customers c ON c.id = o.customer_id
		WHERE c.id = 1`, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatalf("build logical query: %v", err)
	}
	baseline := cost.NewPhysicalDesign(keyedTableInfos(infos))
	ordersIndex, err := infos["orders"].BuildVirtualIndex("orders", []string{"customer_id"}, false)
	if err != nil {
		t.Fatal(err)
	}
	itemsIndex, err := infos["items"].BuildVirtualIndex("items", []string{"order_id"}, false)
	if err != nil {
		t.Fatal(err)
	}
	candidate := baseline.Clone()
	candidate.Tables[tableKey("orders")].AddedIndexes = append(candidate.Tables[tableKey("orders")].AddedIndexes, ordersIndex)
	candidate.Tables[tableKey("items")].AddedIndexes = append(candidate.Tables[tableKey("items")].AddedIndexes, itemsIndex)

	backend := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos))
	before, err := backend.Optimize(context.Background(), logical, baseline, cost.DefaultGlobalOptimizeOptions())
	if err != nil {
		t.Fatal(err)
	}
	after, err := backend.Optimize(context.Background(), logical, candidate, cost.DefaultGlobalOptimizeOptions())
	if err != nil {
		t.Fatal(err)
	}
	if before == nil || after == nil || !before.Valid || !after.Valid {
		t.Fatalf("before=%#v after=%#v", before, after)
	}
	if !planHasOperator(before.Root, cost.PlanHashJoin) {
		t.Fatalf("baseline plan does not use hash join: %s", before.Root)
	}
	if (!planHasOperator(after.Root, cost.PlanNestedLoopJoin) && !planHasOperator(after.Root, cost.PlanBatchedKeyAccess)) ||
		(!planHasOperator(after.Root, cost.PlanParameterizedLookup) && !planHasOperator(after.Root, cost.PlanMultiRangeRead)) {
		t.Fatalf("candidate plan does not use parameterized lookup joins: %s", after.Root)
	}
	if after.TotalCost > before.TotalCost {
		t.Fatalf("candidate plan is worse: before=%f after=%f", before.TotalCost, after.TotalCost)
	}
	if alias := firstPlanAccessAlias(after.Root); alias != "c" {
		t.Fatalf("driver alias = %q, want selective customers alias c", alias)
	}
	if len(after.UsedIndexes) != 2 {
		t.Fatalf("used indexes = %v, want both parameterized indexes", after.UsedIndexes)
	}
}

func TestComputeWhatIfEvaluationNonCorrelatedInSubquery(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"users":  globalCostTableInfo("users", 10000, map[string]int64{"id": 10000}),
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000, "tenant_id": 10000}),
	}
	ctx := buildGlobalCostContext(t, `
		SELECT id FROM users
		WHERE id IN (SELECT user_id FROM orders WHERE tenant_id = 42)`, infos)
	issues := []*Issue{{ID: "IDX_SUB", Suggestions: []*Suggestion{{
		ID: "SUG_ORDERS_TENANT", Table: "orders", IndexColumns: []string{"tenant_id"}, Actions: []*SugAction{{Type: SugCreateIndex}},
	}}}}
	comparison := evaluateIssueSuggestions(ctx, issues)
	if comparison == nil || comparison.Status != StatusEvaluatedImproved {
		t.Fatalf("comparison = %#v, want improved IN subquery evaluation", comparison)
	}
	if len(comparison.UsedSuggestedIndexes) != 1 || !comparison.PlanChanged {
		t.Fatalf("used=%v planChanged=%v", comparison.UsedSuggestedIndexes, comparison.PlanChanged)
	}

	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	design := cost.NewPhysicalDesign(keyedTableInfos(infos))
	index, _ := infos["orders"].BuildVirtualIndex("orders", []string{"tenant_id"}, false)
	design.Tables[tableKey("orders")].AddedIndexes = append(design.Tables[tableKey("orders")].AddedIndexes, index)
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, design, cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	if !planHasOperator(plan.Root, cost.PlanSemiJoin) {
		t.Fatalf("IN subquery plan does not contain semi join: %s", plan.Root)
	}
}

func TestComputeWhatIfEvaluationCorrelatedExistsUsesLookupIndex(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"users":  globalCostTableInfo("users", 100, map[string]int64{"id": 100}),
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000}),
	}
	ctx := buildGlobalCostContext(t, `
		SELECT u.id FROM users u
		WHERE EXISTS (SELECT 1 FROM orders o WHERE o.user_id = u.id)`, infos)
	issues := []*Issue{{ID: "IDX_CORRELATED", Suggestions: []*Suggestion{{
		ID: "SUG_ORDERS_USER", Table: "orders", IndexColumns: []string{"user_id"}, Actions: []*SugAction{{Type: SugCreateIndex}},
	}}}}
	comparison := evaluateIssueSuggestions(ctx, issues)
	if comparison == nil || comparison.Status != StatusEvaluatedImproved {
		t.Fatalf("comparison = %#v, want improved correlated subquery evaluation", comparison)
	}
	if len(comparison.SelectedSuggestions) != 1 || len(comparison.UsedSuggestedIndexes) != 1 {
		t.Fatalf("selected=%v used=%v", comparison.SelectedSuggestions, comparison.UsedSuggestedIndexes)
	}
	if comparison.Baseline.OutputRows != comparison.Candidate.OutputRows {
		t.Fatalf("correlated subquery changed logical output rows: before=%d after=%d", comparison.Baseline.OutputRows, comparison.Candidate.OutputRows)
	}
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	design := cost.NewPhysicalDesign(keyedTableInfos(infos))
	index, _ := infos["orders"].BuildVirtualIndex("orders", []string{"user_id"}, false)
	design.Tables[tableKey("orders")].AddedIndexes = append(design.Tables[tableKey("orders")].AddedIndexes, index)
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, design, cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	if !planHasOperator(plan.Root, cost.PlanFirstMatch) {
		t.Fatalf("indexed correlated EXISTS does not use First Match: %s", plan.Root)
	}
}

func TestInternalWhatIfWhereExistsRunsBeforeOrderAndLimit(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"users":  globalCostTableInfo("users", 10000, map[string]int64{"id": 10000, "created_at": 10000}),
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000, "created_at": 100000}),
	}
	ctx := buildGlobalCostContext(t, `
		SELECT u.id FROM users u
		WHERE EXISTS (
			SELECT 1 FROM orders o
			WHERE o.user_id = u.id AND o.created_at >= u.created_at
		)
		ORDER BY u.id LIMIT 10`, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	design := cost.NewPhysicalDesign(keyedTableInfos(infos))
	index, _ := infos["orders"].BuildVirtualIndex("orders", []string{"user_id", "created_at"}, false)
	design.Tables[tableKey("orders")].AddedIndexes = append(design.Tables[tableKey("orders")].AddedIndexes, index)
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, design, cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	if plan.Root.Operator != cost.PlanLimit || len(plan.Root.Children) != 1 || plan.Root.Children[0].Operator != cost.PlanSort {
		t.Fatalf("unexpected root operators: %s", plan.Root)
	}
	firstMatch := findPlanNode(plan.Root, cost.PlanFirstMatch)
	if firstMatch == nil || len(firstMatch.Children) == 0 {
		t.Fatalf("WHERE EXISTS plan does not contain FirstMatch: %s", plan.Root)
	}
	if firstMatch.Children[0].Operator == cost.PlanLimit || firstMatch.Children[0].Operator == cost.PlanSort {
		t.Fatalf("WHERE EXISTS was attached after ORDER/LIMIT: %#v", firstMatch.Children[0])
	}
}

func TestComputeWhatIfEvaluationCorrelatedExistsSuffixFilterUsesLooseScan(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"users": mysql8026ReportTableInfo("users", 50000, 500, []*db.TableColumnMeta{
			mysql8026Column("id", "bigint", true, 0),
		}, []*db.ColumnStats{{Name: "id", DataType: "bigint", DistinctCount: 50000}}),
		"orders": mysql8026ReportTableInfo("orders", 200000, 2000, []*db.TableColumnMeta{
			mysql8026Column("id", "bigint", true, 0),
			mysql8026Column("user_id", "bigint", false, 0),
			mysql8026Column("status", "varchar", false, 16),
		}, []*db.ColumnStats{
			{Name: "id", DataType: "bigint", DistinctCount: 200000},
			{Name: "user_id", DataType: "bigint", DistinctCount: 50000},
			{Name: "status", DataType: "varchar", DistinctCount: 5},
		}),
	}
	ctx := buildGlobalCostContext(t, `
		SELECT u.id FROM users u
		WHERE EXISTS (SELECT 1 FROM orders o WHERE o.user_id = u.id AND o.status = 'PAID')`, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	design := cost.NewPhysicalDesign(keyedTableInfos(infos))
	index, _ := infos["orders"].BuildVirtualIndex("orders", []string{"user_id", "status"}, false)
	design.Tables[tableKey("orders")].AddedIndexes = append(design.Tables[tableKey("orders")].AddedIndexes, index)
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, design, cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	if !planHasOperator(plan.Root, cost.PlanLooseScan) {
		t.Fatalf("indexed correlated EXISTS suffix filter does not use Loose Scan: %s", plan.Root)
	}
	loose := findPlanNode(plan.Root, cost.PlanLooseScan)
	if len(loose.Children) != 2 {
		t.Fatalf("LooseScan must record both the driving scan and outer lookup, got %d children", len(loose.Children))
	}
	scan, lookup := loose.Children[0], loose.Children[1]
	if lookup.Operator != cost.PlanParameterizedLookup || lookup.Details["alias"] != "u" || lookup.Details["access_method"] != "eq_ref" {
		t.Fatalf("missing unique outer lookup: %#v", lookup)
	}
	lookups, ok := globalDetailInt64(loose.Details["distinct_rows"])
	if !ok || lookups <= 1 {
		t.Fatalf("expected repeated outer lookups, got %#v", loose.Details)
	}
	if want := scan.TotalCost + float64(lookups)*lookup.TotalCost; math.Abs(loose.TotalCost-want) > 1e-9 {
		t.Fatalf("lookup cost must be counted once: got %f, want %f", loose.TotalCost, want)
	}
	if loose.RowsExamined != scan.RowsExamined+lookups*lookup.RowsExamined {
		t.Fatalf("lookup rows must be counted once: %#v", loose)
	}
	snapshot := modelPlanEstimateFromPlan(plan)
	if len(snapshot.Accesses) != 2 || snapshot.Accesses[1].PhysicalTable != "users" || snapshot.Accesses[1].RowsExamined != 1 {
		t.Fatalf("incomplete per-invocation access snapshot: %#v", snapshot.Accesses)
	}
	public := publicPlanAlternative(&snapshot, analysis.EvaluationContext{}, "candidate")
	if len(public.Plan.Accesses) != 2 || len(public.UsedIndexes) != 2 || public.Plan.Accesses[1].RowScope != "PER_INVOCATION" || public.Plan.Accesses[1].Method != "eq_ref" {
		t.Fatalf("public plan lost the outer lookup: %#v", public)
	}
	if public.Plan.Summary.TotalCost != snapshot.TotalCost || *public.Plan.Summary.RowsExamined != float64(snapshot.RowsExamined) {
		t.Fatalf("public projection changed whole-query estimates: %#v", public.Plan.Summary)
	}
	baseline, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
	if err != nil || baseline == nil || !baseline.Valid || plan.OutputRows != baseline.OutputRows {
		t.Fatalf("physical design changed logical output rows: baseline=%#v candidate=%#v err=%v", baseline, plan, err)
	}
}

func TestComputeWhatIfEvaluationInSubquerySwitchesToLooseScan(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"users":  globalCostTableInfo("users", 10000, map[string]int64{"id": 10000}),
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 1000}),
	}
	ctx := buildGlobalCostContext(t, `
		SELECT id FROM users
		WHERE id IN (SELECT user_id FROM orders)`, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	backend := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos))
	baselineDesign := cost.NewPhysicalDesign(keyedTableInfos(infos))
	before, err := backend.Optimize(context.Background(), logical, baselineDesign, cost.DefaultGlobalOptimizeOptions())
	if err != nil || before == nil || !before.Valid {
		t.Fatalf("before=%#v err=%v", before, err)
	}
	if !planHasOperator(before.Root, cost.PlanDuplicateWeedout) {
		t.Fatalf("high-duplicate baseline does not use Duplicate Weedout: %s", before.Root)
	}

	candidateDesign := baselineDesign.Clone()
	index, _ := infos["orders"].BuildVirtualIndex("orders", []string{"user_id"}, false)
	candidateDesign.Tables[tableKey("orders")].AddedIndexes = append(candidateDesign.Tables[tableKey("orders")].AddedIndexes, index)
	after, err := backend.Optimize(context.Background(), logical, candidateDesign, cost.DefaultGlobalOptimizeOptions())
	if err != nil || after == nil || !after.Valid {
		t.Fatalf("after=%#v err=%v", after, err)
	}
	if !planHasOperator(after.Root, cost.PlanLooseScan) {
		t.Fatalf("indexed IN subquery does not use Loose Scan: %s", after.Root)
	}
	if after.TotalCost >= before.TotalCost {
		t.Fatalf("Loose Scan did not improve cost: before=%f after=%f", before.TotalCost, after.TotalCost)
	}

	issues := []*Issue{{ID: "IDX_LOOSE_SCAN", Suggestions: []*Suggestion{{
		ID: "SUG_ORDERS_USER_LOOSE", Table: "orders", IndexColumns: []string{"user_id"}, Actions: []*SugAction{{Type: SugCreateIndex}},
	}}}}
	comparison := evaluateIssueSuggestions(ctx, issues)
	if comparison == nil || comparison.Status != StatusEvaluatedImproved || len(comparison.UsedSuggestedIndexes) != 1 {
		t.Fatalf("comparison=%#v, want selected Loose Scan index", comparison)
	}
}

func TestInternalWhatIfScalarSubqueryExecutesOnce(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"users":  globalCostTableInfo("users", 10000, map[string]int64{"id": 10000}),
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"id": 100000, "tenant_id": 10000}),
	}
	ctx := buildGlobalCostContext(t, `
		SELECT u.id, (SELECT MAX(o.id) FROM orders o WHERE o.tenant_id = 42) AS max_order
		FROM users u LIMIT 10`, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	if !planHasOperator(plan.Root, cost.PlanScalarSubqueryOnce) {
		t.Fatalf("scalar subquery plan does not contain once strategy: %s", plan.Root)
	}
}

func TestInternalWhatIfCompareSubqueryUsesMaterialization(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"users":  globalCostTableInfo("users", 10000, map[string]int64{"id": 10000}),
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000, "tenant_id": 10000}),
	}
	ctx := buildGlobalCostContext(t, `
		SELECT id FROM users
		WHERE id > ALL (SELECT user_id FROM orders WHERE tenant_id = 42)`, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	if !planHasOperator(plan.Root, cost.PlanSubqueryMaterialize) {
		t.Fatalf("comparison subquery plan does not materialize: %s", plan.Root)
	}
}

func TestComputeWhatIfEvaluationSimpleCTEUsesSameDesign(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"id": 100000, "user_id": 10000, "tenant_id": 10000}),
	}
	ctx := buildGlobalCostContext(t, `
		WITH recent AS (
			SELECT id, user_id FROM orders WHERE tenant_id = 42
		)
		SELECT id FROM recent`, infos)
	issues := []*Issue{{ID: "IDX_CTE", Suggestions: []*Suggestion{{
		ID: "SUG_CTE_TENANT", Table: "orders", IndexColumns: []string{"tenant_id"}, Actions: []*SugAction{{Type: SugCreateIndex}},
	}}}}
	comparison := evaluateIssueSuggestions(ctx, issues)
	if comparison == nil || comparison.Status != StatusEvaluatedImproved {
		t.Fatalf("comparison = %#v, want improved CTE evaluation", comparison)
	}
	if len(comparison.UsedSuggestedIndexes) != 1 {
		t.Fatalf("used suggested indexes = %v", comparison.UsedSuggestedIndexes)
	}

	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	if !planHasOperator(plan.Root, cost.PlanCTEInline) {
		t.Fatalf("single-consumer CTE plan does not inline: %s", plan.Root)
	}
}

func TestComputeWhatIfEvaluationSharedCTEMaterialization(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000, "tenant_id": 10000}),
	}
	ctx := buildGlobalCostContext(t, `
		WITH recent AS (
			SELECT user_id FROM orders WHERE tenant_id = 42
		)
		SELECT a.user_id
		FROM recent a
		JOIN recent b ON a.user_id = b.user_id`, infos)
	issues := []*Issue{{ID: "IDX_SHARED_CTE", Suggestions: []*Suggestion{{
		ID: "SUG_SHARED_CTE_TENANT", Table: "orders", IndexColumns: []string{"tenant_id"}, Actions: []*SugAction{{Type: SugCreateIndex}},
	}}}}
	comparison := evaluateIssueSuggestions(ctx, issues)
	if comparison == nil || comparison.Status != StatusEvaluatedImproved {
		t.Fatalf("comparison = %#v, want improved shared CTE evaluation", comparison)
	}
	if len(comparison.UsedSuggestedIndexes) != 1 {
		t.Fatalf("used suggested indexes = %v, want producer index once", comparison.UsedSuggestedIndexes)
	}
	if comparison.Baseline.OutputRows != comparison.Candidate.OutputRows {
		t.Fatalf("shared CTE changed logical output rows: before=%d after=%d", comparison.Baseline.OutputRows, comparison.Candidate.OutputRows)
	}

	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	materialized := findPlanNode(plan.Root, cost.PlanCTEMaterialize)
	if materialized == nil {
		t.Fatalf("multi-consumer CTE plan is not materialized: %s", plan.Root)
	}
	if strategy, _ := materialized.Details["strategy"].(string); strategy != "SHARED_MATERIALIZATION" {
		t.Fatalf("materialization strategy = %q", strategy)
	}
	if refCount, _ := materialized.Details["ref_count"].(int); refCount != 2 {
		t.Fatalf("CTE ref_count = %d, want 2", refCount)
	}
}

func TestInternalWhatIfSharedCTEInDependentSelectListMatchesMySQLRootCost(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"users": globalCostTableInfo("users", 50000, map[string]int64{"id": 50000, "name": 5000}),
		"orders": globalCostTableInfo("orders", 200000, map[string]int64{
			"id": 200000, "user_id": 50000, "status": 5,
		}),
	}
	ctx := buildGlobalCostContext(t, `
		WITH paid AS (
			SELECT user_id, id FROM orders WHERE status = 1
		)
		SELECT u.id,
		       (SELECT COUNT(*) FROM paid p1 WHERE p1.user_id = u.id) AS order_count,
		       (SELECT SUM(id) FROM paid p2 WHERE p2.user_id = u.id) AS total_id
		FROM users u
		WHERE u.name = 'target'`, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatalf("build shared CTE select-list query: %v", err)
	}
	baseline := cost.NewPhysicalDesign(keyedTableInfos(infos))
	candidate := baseline.Clone()
	usersIndex, _ := infos["users"].BuildVirtualIndex("users", []string{"name"}, false)
	ordersIndex, _ := infos["orders"].BuildVirtualIndex("orders", []string{"status", "user_id", "id"}, false)
	candidate.Tables[tableKey("users")].AddedIndexes = append(candidate.Tables[tableKey("users")].AddedIndexes, usersIndex)
	candidate.Tables[tableKey("orders")].AddedIndexes = append(candidate.Tables[tableKey("orders")].AddedIndexes, ordersIndex)

	backend := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos))
	before, err := backend.Optimize(context.Background(), logical, baseline, cost.DefaultGlobalOptimizeOptions())
	if err != nil || before == nil || !before.Valid {
		t.Fatalf("before=%#v err=%v", before, err)
	}
	after, err := backend.Optimize(context.Background(), logical, candidate, cost.DefaultGlobalOptimizeOptions())
	if err != nil || after == nil || !after.Valid {
		t.Fatalf("after=%#v err=%v", after, err)
	}
	if before.TotalCost <= after.TotalCost {
		t.Fatalf("before=%f after=%f, want outer users index improvement", before.TotalCost, after.TotalCost)
	}
	if countPlanOperator(after.Root, cost.PlanCorrelatedSubquery) != 2 {
		t.Fatalf("dependent select-list subqueries missing: %s", after.Root)
	}
	if len(after.UsedIndexes) != 2 {
		t.Fatalf("used indexes=%v, want users and CTE producer indexes", after.UsedIndexes)
	}
	for node := after.Root; node != nil && node.Operator == cost.PlanCorrelatedSubquery; node = node.Children[0] {
		if node.Details["cost_accounting"] != "MYSQL_ROOT_EXCLUDES_SELECT_SUBQUERY" {
			t.Fatalf("unexpected select-list accounting: %#v", node.Details)
		}
	}
}

func TestMySQL8026ReportCasesWithinThirtyPercent(t *testing.T) {
	infos := mysql8026ReportTableInfos()
	tests := []struct {
		name        string
		sql         string
		indexes     map[string][][]string
		mysqlBefore float64
		mysqlAfter  float64
	}{
		{"S1-low-cardinality", "SELECT id, name FROM users WHERE status = 1", map[string][][]string{"users": {{"status"}}}, 5068.95, 2444.55},
		{"S2-range", "SELECT id, user_id, amount FROM orders WHERE created_at >= '2024-06-01' AND created_at < '2024-06-02'", map[string][][]string{"orders": {{"created_at"}}}, 20191.15, 0.71},
		{"S3-equality-range", "SELECT id, amount FROM orders WHERE status = 'PAID' AND created_at >= '2024-06-01' AND created_at < '2024-07-01'", map[string][][]string{"orders": {{"status", "created_at"}}}, 20156.35, 0.71},
		{"S4-covering", "SELECT user_id, created_at FROM orders WHERE user_id = 10001", map[string][][]string{"orders": {{"user_id", "created_at"}}}, 20186.85, 1.41},
		{"S5-top-n", "SELECT id, created_at FROM orders WHERE status = 'PAID' ORDER BY created_at DESC LIMIT 100", map[string][][]string{"orders": {{"status", "created_at"}}}, 20186.85, 9235.65},
		{"S6-offset", "SELECT id, created_at FROM orders WHERE status = 'PAID' ORDER BY created_at DESC LIMIT 100 OFFSET 20000", map[string][][]string{"orders": {{"status", "created_at"}}}, 40054.25, 9235.65},
		{"J1-lookup", "SELECT u.id, o.id, o.amount FROM users u JOIN orders o ON o.user_id = u.id WHERE u.city = 'city_0042'", map[string][][]string{"users": {{"city"}}, "orders": {{"user_id"}}}, 89929.85, 77.43},
		{"J1-filter-range", "SELECT u.id, o.id FROM users u JOIN orders o ON o.user_id = u.id WHERE o.status = 'PAID' AND o.created_at >= '2024-06-01'", map[string][][]string{"orders": {{"status", "created_at", "user_id"}}}, 22490.31, 1.56},
		{"J2-three-table", "SELECT u.id, o.id, l.id FROM users u JOIN orders o ON o.user_id = u.id JOIN logs l ON l.user_id = u.id WHERE u.city = 'city_0042' AND o.status = 'PAID' AND l.level = 'ERROR'", map[string][][]string{"users": {{"city"}}, "orders": {{"user_id", "status"}}, "logs": {{"user_id", "level"}}}, 4030607.19, 363.95},
		{"J3-left-join", "SELECT u.id, o.id FROM users u LEFT JOIN orders o ON o.user_id = u.id AND o.status = 'PAID' WHERE u.city = 'city_0042'", map[string][][]string{"users": {{"city"}}, "orders": {{"user_id", "status"}}}, 99856856.71, 79.02},
		{"Q1-materialized-in", "SELECT id, name FROM users WHERE id IN (SELECT user_id FROM orders WHERE status = 'PAID' AND amount >= 9000)", map[string][][]string{"orders": {{"status", "amount", "user_id"}}}, 23814.82, 3044.55},
		{"C1-dependent-cte", "WITH paid AS (SELECT user_id, amount FROM orders WHERE status = 'PAID') SELECT u.id, (SELECT COUNT(*) FROM paid p1 WHERE p1.user_id = u.id), (SELECT SUM(amount) FROM paid p2 WHERE p2.user_id = u.id) FROM users u WHERE u.city = 'city_0042'", map[string][][]string{"users": {{"city"}}, "orders": {{"status", "user_id", "amount"}}}, 5068.95, 7.58},
		{"W1-window", "SELECT user_id, created_at, ROW_NUMBER() OVER (PARTITION BY user_id ORDER BY created_at DESC) AS rn FROM orders WHERE status = 'PAID'", map[string][][]string{"orders": {{"status", "user_id", "created_at"}}}, 40097.85, 92738.82},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			before, after := optimizeMySQL8026ReportCase(t, test.sql, infos, test.indexes)
			assertOptimizerCostWithin(t, "before", before.TotalCost, test.mysqlBefore, 0.30)
			assertOptimizerCostWithin(t, "after", after.TotalCost, test.mysqlAfter, 0.30)
		})
	}
}

func optimizeMySQL8026ReportCase(t *testing.T, sql string, infos map[string]*db.TableInfo,
	indexes map[string][][]string) (*cost.QueryPlanEstimate, *cost.QueryPlanEstimate) {
	t.Helper()
	ctx := buildGlobalCostContext(t, sql, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatalf("build logical query: %v", err)
	}
	baseline := cost.NewPhysicalDesign(keyedTableInfos(infos))
	candidate := baseline.Clone()
	for table, definitions := range indexes {
		for _, columns := range definitions {
			index, err := infos[table].BuildVirtualIndex(table, columns, false)
			if err != nil {
				t.Fatal(err)
			}
			candidate.Tables[tableKey(table)].AddedIndexes = append(candidate.Tables[tableKey(table)].AddedIndexes, index)
		}
	}
	backend := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos))
	before, err := backend.Optimize(context.Background(), logical, baseline, cost.DefaultGlobalOptimizeOptions())
	if err != nil || before == nil || !before.Valid {
		t.Fatalf("before=%#v err=%v", before, err)
	}
	after, err := backend.Optimize(context.Background(), logical, candidate, cost.DefaultGlobalOptimizeOptions())
	if err != nil || after == nil || !after.Valid {
		t.Fatalf("after=%#v err=%v", after, err)
	}
	return before, after
}

func mysql8026ReportTableInfos() map[string]*db.TableInfo {
	users := mysql8026ReportTableInfo("users", 50127, 225, []*db.TableColumnMeta{
		mysql8026Column("id", "bigint", true, 0),
		mysql8026Column("name", "varchar", false, 258),
		mysql8026Column("city", "varchar", false, 258),
		mysql8026Column("status", "tinyint", false, 1),
	}, []*db.ColumnStats{
		{Name: "id", DataType: "bigint", DistinctCount: 50127},
		{Name: "name", DataType: "varchar", DistinctCount: 50127},
		{Name: "city", DataType: "varchar", DistinctCount: 1000},
		{Name: "status", DataType: "tinyint", DistinctCount: 4},
	})
	users.Stats.Histograms = map[string]*db.Histogram{
		"status": singletonHistogram("status", "numeric", []any{int64(1), int64(2), int64(3), int64(4)}, []float64{0.454, 0.65, 0.83, 1}),
	}

	orders := mysql8026ReportTableInfo("orders", 199328, 932, []*db.TableColumnMeta{
		mysql8026Column("id", "bigint", true, 0),
		mysql8026Column("user_id", "bigint", false, 0),
		mysql8026Column("status", "varchar", false, 66),
		mysql8026Column("created_at", "datetime", false, 8),
		mysql8026Column("amount", "decimal", false, 0),
	}, []*db.ColumnStats{
		{Name: "id", DataType: "bigint", DistinctCount: 199328},
		{Name: "user_id", DataType: "bigint", DistinctCount: 50000},
		{Name: "status", DataType: "varchar", DistinctCount: 5},
		{Name: "created_at", DataType: "datetime", DistinctCount: 199328, MinValue: time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC), MaxValue: time.Date(2024, 5, 1, 0, 0, 0, 0, time.UTC)},
		{Name: "amount", DataType: "decimal", DistinctCount: 10000, MinValue: float64(0), MaxValue: float64(9999)},
	})
	orders.Stats.Histograms = map[string]*db.Histogram{
		"status": singletonHistogram("status", "string", []any{"PAID", "NEW", "CANCELLED", "REFUNDED", "OTHER"}, []float64{0.422, 0.62, 0.78, 0.91, 1}),
		"created_at": {ColumnName: "created_at", HistogramType: "equi-height", DataType: "datetime", Buckets: []db.HistogramBucket{{
			LowerBound: time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC), UpperBound: time.Date(2024, 5, 1, 0, 0, 0, 0, time.UTC), Frequency: 1, DistinctCount: 199328,
		}}},
	}

	logs := mysql8026ReportTableInfo("logs", 199565, 938, []*db.TableColumnMeta{
		mysql8026Column("id", "bigint", true, 0),
		mysql8026Column("user_id", "bigint", false, 0),
		mysql8026Column("level", "varchar", false, 34),
	}, []*db.ColumnStats{
		{Name: "id", DataType: "bigint", DistinctCount: 199565},
		{Name: "user_id", DataType: "bigint", DistinctCount: 50000},
		{Name: "level", DataType: "varchar", DistinctCount: 4},
	})
	logs.Stats.Histograms = map[string]*db.Histogram{
		"level": singletonHistogram("level", "string", []any{"ERROR", "INFO", "WARN", "DEBUG"}, []float64{0.25, 0.55, 0.8, 1}),
	}
	return map[string]*db.TableInfo{"users": users, "orders": orders, "logs": logs}
}

func mysql8026ReportTableInfo(name string, rows, pages int64, columns []*db.TableColumnMeta,
	columnStats []*db.ColumnStats) *db.TableInfo {
	meta := &db.TableMeta{Name: name, Rows: rows, DataLength: rows * 100, Columns: columns}
	stats := &db.TableStats{
		Table: name, TotalRows: rows, TotalPages: pages, RowsPerPage: 100,
		BufferPoolSize: 5 * 1024 * 1024 * 1024, Columns: columnStats,
		OptimizerSwitches: &db.OptimizerSwitches{ConditionFanoutFilter: true, MRR: true, BatchedKeyAccess: false},
	}
	stats.InitColumnsMap()
	primaryStats := &db.IndexStats{
		Name: "PRIMARY", IsPrimary: true, IsUnique: true, Cardinality: rows,
		PrefixCardinalities: []int64{rows}, TreeHeight: 2, KeyLength: 8,
	}
	primaryMeta := &db.TableIndexMeta{Table: name, Name: "PRIMARY", Columns: []*db.IndexColMeta{{
		IndexName: "PRIMARY", ColumnName: "id", ColumnNameL: "id", IsPrimary: true, IsUnique: true, SeqInIndex: 1, Cardinality: rows,
	}}}
	stats.Indexes = []*db.IndexStats{primaryStats}
	return &db.TableInfo{
		Meta: meta, Stats: stats,
		Indexes: []*db.TableIndexInfo{{Meta: primaryMeta, Stats: primaryStats}},
		PageConfig: &db.PageConfig{
			PageSize: 16 * 1024, RowsPerPage: 100, EstimatedPages: pages,
			TotalRows: rows, DataLength: rows * 100,
		},
	}
}

func mysql8026Column(name, dataType string, primary bool, octetLength int64) *db.TableColumnMeta {
	return &db.TableColumnMeta{
		Name: name, NameL: name, DataType: dataType, PrimaryKey: primary,
		CharacterOctetLength: octetLength, CharacterMaximumLength: octetLength,
	}
}

func singletonHistogram(column, dataType string, values []any, cumulative []float64) *db.Histogram {
	histogram := &db.Histogram{ColumnName: column, HistogramType: "singleton", DataType: dataType}
	for i, value := range values {
		histogram.Buckets = append(histogram.Buckets, db.HistogramBucket{
			BucketNumber: i, LowerBound: value, UpperBound: value, Frequency: cumulative[i], DistinctCount: 1,
		})
	}
	return histogram
}

func assertOptimizerCostWithin(t *testing.T, side string, got, want, tolerance float64) {
	t.Helper()
	relative := math.Abs(got-want) / math.Max(math.Abs(want), 1)
	if relative > tolerance {
		t.Fatalf("%s cost=%.4f want=%.4f relative_error=%.2f%%", side, got, want, relative*100)
	}
}
