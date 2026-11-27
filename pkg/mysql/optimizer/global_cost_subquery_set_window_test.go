package optimizer

import (
	"context"
	"math"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

func TestInternalWhatIfNotExistsUsesAntiJoinStrategy(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"users":  globalCostTableInfo("users", 10000, map[string]int64{"id": 10000}),
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000}),
	}
	ctx := buildGlobalCostContext(t, `
		SELECT u.id FROM users u
		WHERE NOT EXISTS (SELECT 1 FROM orders o WHERE o.user_id = u.id)`, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	antiJoin := findPlanNode(plan.Root, cost.PlanSemiJoin)
	if antiJoin == nil {
		t.Fatalf("NOT EXISTS anti-join strategy missing: %s", plan.Root)
	}
	if strategy, _ := antiJoin.Details["strategy"].(string); strategy != "HASH_ANTI_JOIN" {
		t.Fatalf("NOT EXISTS strategy = %q, want HASH_ANTI_JOIN", strategy)
	}
}

func TestInternalWhatIfNotInUsesNullAwareSemantics(t *testing.T) {
	users := globalCostTableInfo("users", 10000, map[string]int64{"id": 10000, "status": 4})
	orders := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000, "status": 5})
	orders.Meta.Columns = []*db.TableColumnMeta{{
		TableName: "orders", Name: "user_id", NameL: "user_id", DataType: "bigint", IsNullable: true,
	}}
	orders.GetColumnStats("user_id").NullCount = 100
	infos := map[string]*db.TableInfo{"users": users, "orders": orders}
	ctx := buildGlobalCostContext(t, `
		SELECT u.id FROM users u
		WHERE u.status = 1
		  AND u.id NOT IN (
		    SELECT o.user_id FROM orders o WHERE o.status = 2
		  )`, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	if len(logical.Subqueries) != 1 || logical.Subqueries[0].Type != cost.SubqueryTypeNotIn {
		t.Fatalf("subqueries=%+v, want one NOT_IN subquery", logical.Subqueries)
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(
		context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	if plan.OutputRows != 0 {
		t.Fatalf("NOT IN nullable output rows=%d, want 0", plan.OutputRows)
	}
	nullAware := findPlanNode(plan.Root, cost.PlanSemiJoin)
	if nullAware == nil {
		nullAware = findPlanNode(plan.Root, cost.PlanSubqueryMaterialize)
	}
	if nullAware == nil || nullAware.Details["null_aware"] != true {
		t.Fatalf("NULL-aware NOT IN operator missing: %s", plan.Root)
	}
}

func TestInternalWhatIfUnionAllAndDistinctHaveDifferentOperators(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000, "tenant_id": 10000}),
	}
	estimate := func(sql string) *cost.QueryPlanEstimate {
		ctx := buildGlobalCostContext(t, sql, infos)
		logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
		if err != nil {
			t.Fatalf("build logical query: %v", err)
		}
		plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
		if err != nil || plan == nil || !plan.Valid {
			t.Fatalf("plan=%#v err=%v", plan, err)
		}
		return plan
	}
	unionAll := estimate(`
		SELECT user_id FROM orders WHERE tenant_id = 1
		UNION ALL
		SELECT user_id FROM orders WHERE tenant_id = 2`)
	unionDistinct := estimate(`
		SELECT user_id FROM orders WHERE tenant_id = 1
		UNION
		SELECT user_id FROM orders WHERE tenant_id = 2`)
	if !planHasOperator(unionAll.Root, cost.PlanAppend) {
		t.Fatalf("UNION ALL plan does not append: %s", unionAll.Root)
	}
	if !planHasOperator(unionDistinct.Root, cost.PlanUnionDistinct) {
		t.Fatalf("UNION DISTINCT plan does not deduplicate: %s", unionDistinct.Root)
	}
	if math.Abs(unionDistinct.TotalCost-unionAll.TotalCost) > 1e-9 {
		t.Fatalf("UNION DISTINCT statement cost=%f, want MySQL query-block sum %f", unionDistinct.TotalCost, unionAll.TotalCost)
	}
	if unionDistinct.Root.Pipeline {
		t.Fatal("UNION DISTINCT must remain blocking even though classic statement cost excludes dedup runtime")
	}
	if unionDistinct.OutputRows > unionAll.OutputRows {
		t.Fatalf("UNION DISTINCT rows=%d exceed UNION ALL rows=%d", unionDistinct.OutputRows, unionAll.OutputRows)
	}
}

func TestComputeWhatIfEvaluationUnionBranchesShareCandidateDesign(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000, "tenant_id": 10000}),
	}
	ctx := buildGlobalCostContext(t, `
		SELECT user_id FROM orders WHERE tenant_id = 1
		UNION ALL
		SELECT user_id FROM orders WHERE tenant_id = 2`, infos)
	issues := []*Issue{{ID: "IDX_UNION", Suggestions: []*Suggestion{{
		ID: "SUG_UNION_TENANT", Table: "orders", IndexColumns: []string{"tenant_id"}, Actions: []*SugAction{{Type: SugCreateIndex}},
	}}}}
	comparison := evaluateIssueSuggestions(ctx, issues)
	if comparison == nil || comparison.Status != StatusEvaluatedImproved {
		t.Fatalf("comparison=%#v, want improved UNION ALL", comparison)
	}
	if len(comparison.UsedSuggestedIndexes) != 1 {
		t.Fatalf("used indexes=%v, want shared candidate index", comparison.UsedSuggestedIndexes)
	}
	if comparison.Baseline.OutputRows != comparison.Candidate.OutputRows {
		t.Fatalf("UNION output changed: before=%d after=%d", comparison.Baseline.OutputRows, comparison.Candidate.OutputRows)
	}
}

func TestInternalWhatIfIntersectAndExceptPlans(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000, "tenant_id": 10000}),
	}
	for _, test := range []struct {
		sql      string
		operator cost.PlanOperator
	}{
		{`SELECT user_id FROM orders WHERE tenant_id = 1 INTERSECT SELECT user_id FROM orders WHERE tenant_id = 2`, cost.PlanIntersect},
		{`SELECT user_id FROM orders WHERE tenant_id = 1 EXCEPT SELECT user_id FROM orders WHERE tenant_id = 2`, cost.PlanExcept},
	} {
		ctx := buildGlobalCostContext(t, test.sql, infos)
		logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
		if err != nil {
			t.Fatalf("build %s: %v", test.sql, err)
		}
		plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
		if err != nil || plan == nil || !plan.Valid {
			t.Fatalf("plan=%#v err=%v", plan, err)
		}
		if !planHasOperator(plan.Root, test.operator) {
			t.Fatalf("plan %s does not contain %s", plan.Root, test.operator)
		}
	}
}

func TestComputeWhatIfEvaluationWindowReusesSuggestedOrdering(t *testing.T) {
	infos := map[string]*db.TableInfo{
		"orders": globalCostTableInfo("orders", 100000, map[string]int64{
			"user_id": 10000, "customer_id": 1000, "created_at": 100000,
		}),
	}
	ctx := buildGlobalCostContext(t, `
		SELECT user_id,
		       ROW_NUMBER() OVER (PARTITION BY customer_id ORDER BY created_at) AS rn
		FROM orders
		WHERE customer_id = 42`, infos)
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
	beforeWindow := findPlanNode(before.Root, cost.PlanWindow)
	if beforeWindow == nil || beforeWindow.Details["sort_reused"] != false {
		t.Fatalf("baseline window should require sort: %#v", beforeWindow)
	}

	candidate := baseline.Clone()
	index, _ := infos["orders"].BuildVirtualIndex("orders", []string{"customer_id", "created_at"}, false)
	candidate.Tables[tableKey("orders")].AddedIndexes = append(candidate.Tables[tableKey("orders")].AddedIndexes, index)
	after, err := backend.Optimize(context.Background(), logical, candidate, cost.DefaultGlobalOptimizeOptions())
	if err != nil || after == nil || !after.Valid {
		t.Fatalf("after=%#v err=%v", after, err)
	}
	afterWindow := findPlanNode(after.Root, cost.PlanWindow)
	if afterWindow == nil || afterWindow.Details["sort_reused"] != true {
		t.Fatalf("indexed window should reuse ordering: %#v", afterWindow)
	}
	if after.TotalCost >= before.TotalCost {
		t.Fatalf("window index did not improve cost: before=%f after=%f", before.TotalCost, after.TotalCost)
	}

	issues := []*Issue{{ID: "IDX_WINDOW", Suggestions: []*Suggestion{{
		ID: "SUG_WINDOW_ORDER", Table: "orders", IndexColumns: []string{"customer_id", "created_at"}, Actions: []*SugAction{{Type: SugCreateIndex}},
	}}}}
	comparison := evaluateIssueSuggestions(ctx, issues)
	if comparison == nil || comparison.Status != StatusEvaluatedImproved || len(comparison.UsedSuggestedIndexes) != 1 {
		t.Fatalf("comparison=%#v, want selected window index", comparison)
	}
}

func planHasOperator(root *cost.PlanNode, operator cost.PlanOperator) bool {
	if root == nil {
		return false
	}
	if root.Operator == operator {
		return true
	}
	for _, child := range root.Children {
		if planHasOperator(child, operator) {
			return true
		}
	}
	return false
}

func countPlanOperator(root *cost.PlanNode, operator cost.PlanOperator) int {
	if root == nil {
		return 0
	}
	count := 0
	if root.Operator == operator {
		count++
	}
	for _, child := range root.Children {
		count += countPlanOperator(child, operator)
	}
	return count
}

func findPlanNode(root *cost.PlanNode, operator cost.PlanOperator) *cost.PlanNode {
	if root == nil {
		return nil
	}
	if root.Operator == operator {
		return root
	}
	for _, child := range root.Children {
		if found := findPlanNode(child, operator); found != nil {
			return found
		}
	}
	return nil
}

func firstPlanAccessAlias(root *cost.PlanNode) string {
	if root == nil {
		return ""
	}
	if root.Operator == cost.PlanTableScan || root.Operator == cost.PlanIndexScan {
		alias, _ := root.Details["alias"].(string)
		return alias
	}
	for _, child := range root.Children {
		if alias := firstPlanAccessAlias(child); alias != "" {
			return alias
		}
	}
	return ""
}

func TestInternalWhatIfTopNUsesClassicMySQLSortCost(t *testing.T) {
	info := globalCostTableInfo("orders", 100000, map[string]int64{"user_id": 10000})
	tableInfos := map[string]*db.TableInfo{"orders": info}
	withoutLimit := buildGlobalCostContext(t, "SELECT user_id FROM orders ORDER BY user_id", tableInfos)
	withLimit := buildGlobalCostContext(t, "SELECT user_id FROM orders ORDER BY user_id LIMIT 10", tableInfos)

	estimate := func(ctx *AnalyzeContext) *cost.QueryPlanEstimate {
		logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
		if err != nil {
			t.Fatalf("build logical query: %v", err)
		}
		backend := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(tableInfos))
		plan, err := backend.Optimize(context.Background(), logical, cost.NewPhysicalDesign(keyedTableInfos(tableInfos)), cost.DefaultGlobalOptimizeOptions())
		if err != nil || plan == nil || !plan.Valid {
			t.Fatalf("optimize: plan=%#v err=%v", plan, err)
		}
		return plan
	}
	fullPlan := estimate(withoutLimit)
	limitedPlan := estimate(withLimit)
	if limitedPlan.Root.Operator != cost.PlanLimit || len(limitedPlan.Root.Children) != 1 || limitedPlan.Root.Children[0].Operator != cost.PlanSort {
		t.Fatalf("unexpected limited plan shape: %#v", limitedPlan.Root)
	}
	if limitedPlan.TotalCost >= fullPlan.TotalCost || math.Abs((fullPlan.TotalCost-limitedPlan.TotalCost)-100000) > 1e-9 {
		t.Fatalf("top-N filesort cost mismatch: full=%f limited=%f", fullPlan.TotalCost, limitedPlan.TotalCost)
	}
	if limitedPlan.OutputRows != 10 {
		t.Fatalf("limited output rows = %d, want 10", limitedPlan.OutputRows)
	}
}
