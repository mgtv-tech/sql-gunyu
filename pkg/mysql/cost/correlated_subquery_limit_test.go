package cost

import (
	"context"
	"math"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

const correlatedAggregateLimitSQL = "SELECT e.id, e.first_name, e.department, e.score FROM employees e WHERE e.score > (SELECT AVG(e2.score) FROM employees e2 WHERE e2.department = e.department) LIMIT 20"
const correlatedAggregateEqualityLimitSQL = "SELECT e.id, e.first_name, e.department, e.score FROM employees e WHERE e.score = (SELECT AVG(e2.score) FROM employees e2 WHERE e2.department = e.department) LIMIT 20"
const correlatedAggregateSelectListLimitSQL = "SELECT e.id, (SELECT AVG(e2.score) FROM employees e2 WHERE e2.department = e.department) AS department_avg FROM employees e LIMIT 20"

type correlatedSubqueryTestColumns struct{}

func (correlatedSubqueryTestColumns) GetTableColumns(_, table string) []string {
	if strings.EqualFold(table, "employees") {
		return []string{"id", "first_name", "department", "score"}
	}
	return nil
}

func (correlatedSubqueryTestColumns) GetPrimaryKeyColumns(_, table string) []string {
	if strings.EqualFold(table, "employees") {
		return []string{"id"}
	}
	return nil
}

func TestCorrelatedAggregateLimitStopsBetweenBlockingProbes(t *testing.T) {
	limited := optimizeCorrelatedSubqueryTestQuery(t, correlatedAggregateLimitSQL, 100000, nil)
	unlimited := optimizeCorrelatedSubqueryTestQuery(t,
		strings.TrimSuffix(correlatedAggregateLimitSQL, " LIMIT 20"), 100000, nil)

	if limited.Root.Operator != PlanLimit {
		t.Fatalf("limited root operator = %s, want %s", limited.Root.Operator, PlanLimit)
	}
	correlated := findCorrelatedSubqueryTestPlanNode(limited.Root, PlanCorrelatedSubquery)
	if correlated == nil {
		t.Fatalf("limited plan has no correlated subquery: %s", limited.Root)
	}
	if executions, _ := correlated.Details["executions"].(int64); executions != 100000 {
		t.Fatalf("correlated executions = %d, want 100000 complete-plan probes", executions)
	}
	if correlated.OutputRows != 33330 || correlated.CostRows != 33330 {
		t.Fatalf("correlated rows = output:%d cost:%d, want 33330 after inequality selectivity",
			correlated.OutputRows, correlated.CostRows)
	}
	if !correlated.Pipeline {
		t.Fatal("correlated WHERE plan must allow LIMIT to stop between blocking inner probes")
	}
	if limited.RowsExamined >= unlimited.RowsExamined {
		t.Fatalf("limited rows examined = %d, unlimited = %d, want early-stop reduction",
			limited.RowsExamined, unlimited.RowsExamined)
	}
	if limited.TotalCost >= unlimited.TotalCost {
		t.Fatalf("limited total cost = %f, unlimited = %f, want early-stop reduction",
			limited.TotalCost, unlimited.TotalCost)
	}
	wantRowsExamined := int64(math.Ceil(float64(correlated.RowsExamined) * 20 / float64(correlated.CostRows)))
	if limited.RowsExamined != wantRowsExamined {
		t.Fatalf("limited rows examined = %d, want %d from output-driven early stop",
			limited.RowsExamined, wantRowsExamined)
	}
	if limited.RowsExamined < 6000000 || limited.RowsExamined > 6200000 {
		t.Fatalf("limited rows examined = %d, want approximately 61 full-table inner probes", limited.RowsExamined)
	}
	const wantUnlimitedRowsExamined int64 = 100000 + 100000*100000
	if unlimited.RowsExamined != wantUnlimitedRowsExamined {
		t.Fatalf("unlimited rows examined = %d, want %d from all correlated probes",
			unlimited.RowsExamined, wantUnlimitedRowsExamined)
	}
	outer := correlated.Children[0]
	if outer.Operator != PlanTableScan {
		t.Fatalf("outer access operator = %s, want table scan", outer.Operator)
	}
}

func TestCorrelatedAggregateLimitMatchesReportedTableCardinality(t *testing.T) {
	const tableRows int64 = 299443
	limited := optimizeCorrelatedSubqueryTestQuery(t, correlatedAggregateLimitSQL, tableRows, nil)
	unlimited := optimizeCorrelatedSubqueryTestQuery(t,
		strings.TrimSuffix(correlatedAggregateLimitSQL, " LIMIT 20"), tableRows, nil)
	correlated := findCorrelatedSubqueryTestPlanNode(limited.Root, PlanCorrelatedSubquery)
	if correlated == nil {
		t.Fatalf("plan has no correlated subquery: %s", limited.Root)
	}
	if executions, _ := correlated.Details["executions"].(int64); executions != tableRows {
		t.Fatalf("correlated executions = %d, want %d complete-plan probes", executions, tableRows)
	}
	if correlated.OutputRows != 99805 {
		t.Fatalf("correlated output rows = %d, want 99805 from inequality selectivity", correlated.OutputRows)
	}
	const wantUnlimitedRowsExamined int64 = 89666409692
	if unlimited.RowsExamined != wantUnlimitedRowsExamined {
		t.Fatalf("unlimited rows examined = %d, want %d", unlimited.RowsExamined, wantUnlimitedRowsExamined)
	}
	const wantLimitedRowsExamined int64 = 17968321
	if limited.RowsExamined != wantLimitedRowsExamined {
		t.Fatalf("limited rows examined = %d, want %d after LIMIT early stop",
			limited.RowsExamined, wantLimitedRowsExamined)
	}
}

func TestCorrelatedAggregateEqualityLimitUsesPredicateOutputRate(t *testing.T) {
	plan := optimizeCorrelatedSubqueryTestQuery(t, correlatedAggregateEqualityLimitSQL, 100000, nil)
	correlated := findCorrelatedSubqueryTestPlanNode(plan.Root, PlanCorrelatedSubquery)
	if correlated == nil {
		t.Fatalf("plan has no correlated subquery: %s", plan.Root)
	}
	if executions, _ := correlated.Details["executions"].(int64); executions != 100000 {
		t.Fatalf("correlated executions = %d, want 100000 complete-plan probes", executions)
	}
	if correlated.OutputRows != 10000 || correlated.CostRows != 10000 {
		t.Fatalf("correlated rows = output:%d cost:%d, want 10000 after equality selectivity",
			correlated.OutputRows, correlated.CostRows)
	}
	const wantRowsExamined int64 = 20000200
	if plan.RowsExamined != wantRowsExamined {
		t.Fatalf("limited rows examined = %d, want %d from approximately 200 probes",
			plan.RowsExamined, wantRowsExamined)
	}
}

func TestCorrelatedAggregateSelectListKeepsRootCostAccounting(t *testing.T) {
	plan := optimizeCorrelatedSubqueryTestQuery(t, correlatedAggregateSelectListLimitSQL, 100000, nil)
	if plan.Root.Operator != PlanCorrelatedSubquery {
		t.Fatalf("root operator = %s, want %s", plan.Root.Operator, PlanCorrelatedSubquery)
	}
	if location, _ := plan.Root.Details["location"].(string); location != "SELECT" {
		t.Fatalf("subquery location = %q, want SELECT", location)
	}
	if strategy, _ := plan.Root.Details["strategy"].(string); strategy != "DEPENDENT_SELECT_LIST" {
		t.Fatalf("subquery strategy = %q, want DEPENDENT_SELECT_LIST", strategy)
	}
	if plan.OutputRows != 20 || plan.Root.CostRows != 20 {
		t.Fatalf("select-list plan rows = output:%d cost:%d, want LIMIT output 20",
			plan.OutputRows, plan.Root.CostRows)
	}
	if len(plan.Root.Children) != 2 || plan.Root.Children[0].Operator != PlanLimit {
		t.Fatalf("select-list correlated children = %#v, want limited outer plan and inner probe", plan.Root.Children)
	}
	outer := plan.Root.Children[0]
	if plan.TotalCost != outer.TotalCost || plan.RowsExamined != outer.RowsExamined {
		t.Fatalf("select-list root accounting = cost:%f rows:%d, outer cost:%f rows:%d",
			plan.TotalCost, plan.RowsExamined, outer.TotalCost, outer.RowsExamined)
	}
}

func TestSelectListWorkDoesNotExecuteProbesForZeroLimit(t *testing.T) {
	sql := strings.TrimSuffix(correlatedAggregateSelectListLimitSQL, " LIMIT 20") + " LIMIT 0"
	stmt, root := buildCorrelatedSubqueryTestQuery(t, sql)
	logical, err := BuildLogicalQuery(stmt, root)
	if err != nil {
		t.Fatal(err)
	}
	infos := keyedTableInfos(map[string]*db.TableInfo{"employees": createTestTableInfo("employees", 100000)})
	plan, err := NewInternalWhatIfBackend(nil, infos).Optimize(
		context.Background(), logical, NewPhysicalDesign(infos), RecommendationOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid || plan.Root.Operator != PlanCorrelatedSubquery {
		t.Fatalf("select-list work plan=%#v err=%v", plan, err)
	}
	outer := plan.Root.Children[0]
	if plan.Root.Details["executions"] != int64(0) || plan.OutputRows != 0 ||
		plan.TotalCost != outer.TotalCost || plan.RowsExamined != outer.RowsExamined {
		t.Fatalf("LIMIT 0 executes no select-list probes: %s", plan.Root)
	}
}

func TestOrdinaryLimitPreservesCompletePlanCost(t *testing.T) {
	root := &PlanNode{
		Operator: PlanTableScan, StartupCost: 5, RunCost: 95, TotalCost: 100,
		OutputRows: 1000, CostRows: 1000, RowsExamined: 1000, Pipeline: true,
	}
	limited := buildLimitPlan(root, 10, 0)
	if limited.TotalCost != root.TotalCost || limited.StartupCost != root.StartupCost || limited.RunCost != root.RunCost {
		t.Fatalf("ordinary LIMIT cost = startup:%f run:%f total:%f, want complete plan cost %#v",
			limited.StartupCost, limited.RunCost, limited.TotalCost, root)
	}
	if limited.RowsExamined != 10 {
		t.Fatalf("ordinary LIMIT rows examined = %d, want prefix estimate 10", limited.RowsExamined)
	}
}

func TestCorrelatedAggregatePredicateIsNotAnOuterRangeAccessPath(t *testing.T) {
	_, root := buildCorrelatedSubqueryTestQuery(t, correlatedAggregateLimitSQL)
	info := createTestTableInfo("employees", 100000)
	index := db.NewVirtualIndex("employees", "idx_score", []string{"score"}, &db.IndexStats{
		Name: "idx_score", Cardinality: 1000, PrefixCardinalities: []int64{1000}, TreeHeight: 3,
	})

	paths := EnumerateAccessPaths(nil, []*db.VirtualIndex{index}, root,
		TableInfoMap{TableInfos: keyedTableInfos(map[string]*db.TableInfo{"employees": info})},
		nil)
	if len(paths) == 0 {
		t.Fatal("no access paths were enumerated")
	}
	for _, path := range paths {
		if path.AccessMethod == AccessMethodIndexRangeScan || path.AccessMethod == AccessMethodIndexRef ||
			path.AccessMethod == AccessMethodConstRow {
			t.Fatalf("subquery-dependent predicate produced outer index access path: %#v", path)
		}
		if path.OutputRows != 100000 {
			t.Fatalf("outer path output rows = %d, want all 100000 rows before correlated predicate", path.OutputRows)
		}
	}
}

func TestCorrelatedAggregateAccessPathKeepsIndependentAndPredicate(t *testing.T) {
	const sqlText = "SELECT e.id FROM employees e WHERE e.department = 'sales' AND e.score > (SELECT AVG(e2.score) FROM employees e2 WHERE e2.department = e.department) LIMIT 20"
	_, root := buildCorrelatedSubqueryTestQuery(t, sqlText)
	info := createTestTableInfo("employees", 100000)
	departmentIndex := db.NewVirtualIndex("employees", "idx_department", []string{"department"}, &db.IndexStats{
		Name: "idx_department", Cardinality: 100, PrefixCardinalities: []int64{100}, TreeHeight: 3,
	})
	scoreIndex := db.NewVirtualIndex("employees", "idx_score", []string{"score"}, &db.IndexStats{
		Name: "idx_score", Cardinality: 1000, PrefixCardinalities: []int64{1000}, TreeHeight: 3,
	})

	paths := EnumerateAccessPaths(nil, []*db.VirtualIndex{departmentIndex, scoreIndex}, root,
		TableInfoMap{TableInfos: keyedTableInfos(map[string]*db.TableInfo{"employees": info})}, nil)
	var departmentPathFound bool
	for _, path := range paths {
		if path.IndexUsed == "idx_score" && (path.AccessMethod == AccessMethodIndexRangeScan || path.AccessMethod == AccessMethodIndexRef) {
			t.Fatalf("subquery-dependent score predicate produced outer access path: %#v", path)
		}
		if path.IndexUsed == "idx_department" && path.AccessMethod == AccessMethodIndexRef {
			departmentPathFound = true
		}
	}
	if !departmentPathFound {
		t.Fatalf("access paths = %#v, want independent department equality index path", paths)
	}
}

func TestCorrelatedAggregateAccessPathTreatsOrBranchConservatively(t *testing.T) {
	const sqlText = "SELECT e.id FROM employees e WHERE e.department = 'sales' OR e.score > (SELECT AVG(e2.score) FROM employees e2 WHERE e2.department = e.department) LIMIT 20"
	_, root := buildCorrelatedSubqueryTestQuery(t, sqlText)
	info := createTestTableInfo("employees", 100000)
	departmentIndex := db.NewVirtualIndex("employees", "idx_department", []string{"department"}, &db.IndexStats{
		Name: "idx_department", Cardinality: 100, PrefixCardinalities: []int64{100}, TreeHeight: 3,
	})

	paths := EnumerateAccessPaths(nil, []*db.VirtualIndex{departmentIndex}, root,
		TableInfoMap{TableInfos: keyedTableInfos(map[string]*db.TableInfo{"employees": info})}, nil)
	for _, path := range paths {
		if path.AccessMethod == AccessMethodIndexRangeScan || path.AccessMethod == AccessMethodIndexRef ||
			path.AccessMethod == AccessMethodConstRow {
			t.Fatalf("partial OR predicate produced selective outer access path: %#v", path)
		}
		if path.OutputRows != 100000 {
			t.Fatalf("OR path output rows = %d, want conservative all-row estimate", path.OutputRows)
		}
	}
}

func TestLimitRequiredRowsDoesNotOverflow(t *testing.T) {
	root := &PlanNode{
		Operator: PlanTableScan, RunCost: 100, TotalCost: 100,
		OutputRows: 100, CostRows: 100, RowsExamined: 100, Pipeline: true,
	}
	limited := buildLimitPlan(root, math.MaxInt64, 1)
	if limited.RowsExamined != root.RowsExamined {
		t.Fatalf("overflowing LIMIT prefix rows examined = %d, want complete scan %d",
			limited.RowsExamined, root.RowsExamined)
	}
	if limited.OutputRows != 99 {
		t.Fatalf("overflowing LIMIT output rows = %d, want 99 after offset", limited.OutputRows)
	}
}

func optimizeCorrelatedSubqueryTestQuery(t *testing.T, sqlText string, rows int64,
	indexes []*db.VirtualIndex) *QueryPlanEstimate {
	t.Helper()
	stmt, root := buildCorrelatedSubqueryTestQuery(t, sqlText)
	logical, err := BuildLogicalQuery(stmt, root)
	if err != nil {
		t.Fatalf("build logical query: %v", err)
	}
	infos := keyedTableInfos(map[string]*db.TableInfo{"employees": createTestTableInfo("employees", rows)})
	design := NewPhysicalDesign(infos)
	design.Tables[tableKey("employees")].AddedIndexes = append([]*db.VirtualIndex(nil), indexes...)
	plan, err := NewInternalWhatIfBackend(nil, infos).Optimize(
		context.Background(), logical, design, DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid || plan.Root == nil {
		t.Fatalf("optimize plan=%#v err=%v", plan, err)
	}
	return plan
}

func buildCorrelatedSubqueryTestQuery(t *testing.T, sqlText string) (parser.StmtNode, *explain.VirtualTable) {
	t.Helper()
	stmt, err := parser.ParseOneStmt(sqlText)
	if err != nil {
		t.Fatalf("parse SQL: %v", err)
	}
	custom := parser.ConvertTiDBStmtToCustom(stmt)
	root, err := explain.NewVirtualTableBuilder().
		WithColumnProvider(correlatedSubqueryTestColumns{}).
		BuildVirtualTable(custom)
	if err != nil {
		t.Fatalf("build virtual table: %v", err)
	}
	return custom, root
}

func findCorrelatedSubqueryTestPlanNode(root *PlanNode, operator PlanOperator) *PlanNode {
	if root == nil {
		return nil
	}
	if root.Operator == operator {
		return root
	}
	for _, child := range root.Children {
		if found := findCorrelatedSubqueryTestPlanNode(child, operator); found != nil {
			return found
		}
	}
	return nil
}
