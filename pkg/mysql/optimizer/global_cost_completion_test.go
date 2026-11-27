package optimizer

import (
	"context"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func TestInternalWhatIfRecursiveCTEPlansMultipleTablesNonEquiAndNonlinearBound(t *testing.T) {
	orders := globalCostTableInfo("orders", 10000, map[string]int64{"id": 10000, "user_id": 1000})
	users := globalCostTableInfo("users", 1000, map[string]int64{"id": 1000})
	infos := map[string]*db.TableInfo{"orders": orders, "users": users}
	ctx := buildGlobalCostContext(t, `WITH RECURSIVE walk(n,user_id) AS (
		SELECT 1, 1
		UNION ALL
		SELECT w.n * 2, o.user_id
		FROM walk w
		JOIN orders o ON o.user_id = w.user_id
		JOIN users u ON u.id <= o.user_id
		WHERE w.n < 16
	) SELECT n FROM walk`, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos)).Optimize(context.Background(), logical,
		cost.NewPhysicalDesign(keyedTableInfos(infos)), cost.DefaultGlobalOptimizeOptions())
	if err != nil || plan == nil || !plan.Valid {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
	recursive := findPlanNode(plan.Root, cost.PlanRecursiveCTE)
	if recursive == nil || recursive.Details["iterations"] != 4 ||
		recursive.Details["termination"] != "simulated_nonlinear_predicate_bound" {
		t.Fatalf("recursive details=%#v", recursive)
	}
	memberJoin := findPlanNode(recursive, cost.PlanNestedLoopJoin)
	if memberJoin == nil && findPlanNode(recursive, cost.PlanHashJoin) == nil {
		t.Fatalf("multi-table recursive member plan missing: %s", recursive)
	}
	foundNonEquiWarning := false
	for _, warning := range plan.Warnings {
		foundNonEquiWarning = foundNonEquiWarning || strings.Contains(warning, "non-equality")
	}
	if !foundNonEquiWarning {
		t.Fatalf("non-equality recursive warning missing: %v", plan.Warnings)
	}
}

func TestValidateStructuredBaselineCoversBlockingSubqueryAndSetTrees(t *testing.T) {
	model := &cost.PlanNode{Operator: cost.PlanSort, Children: []*cost.PlanNode{{
		Operator: cost.PlanGroup, Children: []*cost.PlanNode{{
			Operator: cost.PlanScalarSubqueryOnce, Children: []*cost.PlanNode{
				completionAccessPlan("users", "ALL", "", 1000),
				completionAccessPlan("orders", "range", "idx_status", 100),
			},
		}},
	}}}
	native := &explain.ExplainResult{QueryBlock: &explain.ExplainQueryBlock{
		Table:             completionNativeAccess("users", "ALL", nil, 1000),
		OrderingOperation: &explain.ExplainOrderingOperation{UsingFilesort: true},
		GroupingOperation: &explain.ExplainGroupingOperation{UsingTemporaryTable: true},
		SelectListSubqueries: []*explain.ExplainAttachedSubquery{{Explain: &explain.ExplainQueryBlock{
			Table: completionNativeAccess("orders", "range", []string{"idx_status"}, 100),
		}}},
	}}
	if warnings, ok := validateStructuredBaseline(model, native); !ok {
		t.Fatalf("extended structured validation failed: %v", warnings)
	}

	setModel := &cost.PlanNode{Operator: cost.PlanAppend, Children: []*cost.PlanNode{
		completionAccessPlan("users", "ALL", "", 1000), completionAccessPlan("orders", "ALL", "", 10000),
	}}
	setNative := &explain.ExplainResult{QueryBlock: &explain.ExplainQueryBlock{UnionResult: &explain.ExplainUnionResult{
		QuerySpecifications: []*explain.ExplainUnionQuerySpecification{
			{Explain: &explain.ExplainQueryBlock{Table: completionNativeAccess("users", "ALL", nil, 1000)}},
			{Explain: &explain.ExplainQueryBlock{Table: completionNativeAccess("orders", "ALL", nil, 10000)}},
		},
	}}}
	if warnings, ok := validateStructuredBaseline(setModel, setNative); !ok {
		t.Fatalf("set-operation structured validation failed: %v", warnings)
	}
}

func TestValidateStructuredBaselineCoversMaterializedDerivedProducer(t *testing.T) {
	producer := completionAccessPlan("orders", "range", "idx_status", 100)
	model := &cost.PlanNode{Operator: cost.PlanDerivedScan, Children: []*cost.PlanNode{producer},
		RowsExamined: 100, OutputRows: 100,
		Details: map[string]any{"table": "recent", "alias": "recent"}}
	native := &explain.ExplainResult{QueryBlock: &explain.ExplainQueryBlock{Table: &explain.ExplainTableAccess{
		TableName: "<derived2>", AccessType: "ALL", RowsExaminedPerScan: 100,
		MaterializedFromSubquery: &explain.ExplainMaterializedSubquery{UsingTemporaryTable: true,
			Explain: &explain.ExplainQueryBlock{Table: completionNativeAccess("orders", "range", []string{"idx_status"}, 100)}},
	}}}
	if warnings, ok := validateStructuredBaseline(model, native); !ok {
		t.Fatalf("materialized derived validation failed: %v", warnings)
	}
}

func TestValidateStructuredBaselineCoversMaterializedCTEProducer(t *testing.T) {
	producer := completionAccessPlan("orders", "range", "idx_status", 100)
	model := &cost.PlanNode{Operator: cost.PlanCTEMaterialize, Children: []*cost.PlanNode{producer},
		RowsExamined: 200, OutputRows: 100,
		Details: map[string]any{"cte": "recent", "materialized_rows": int64(100)}}
	native := &explain.ExplainResult{QueryBlock: &explain.ExplainQueryBlock{Table: &explain.ExplainTableAccess{
		TableName: "<derived2>", AccessType: "ALL", RowsExaminedPerScan: 100,
		MaterializedFromSubquery: &explain.ExplainMaterializedSubquery{UsingTemporaryTable: true,
			Explain: &explain.ExplainQueryBlock{Table: completionNativeAccess("orders", "range", []string{"idx_status"}, 100)}},
	}}}
	if warnings, ok := validateStructuredBaseline(model, native); !ok {
		t.Fatalf("materialized CTE validation failed: %v", warnings)
	}
}

func TestValidateDMLStatementShape(t *testing.T) {
	if warnings, ok := validateDMLStatementShape(&cost.PlanNode{Operator: cost.PlanUpdate}, &parser.UpdateStmt{}); !ok {
		t.Fatalf("UPDATE shape rejected: %v", warnings)
	}
	if _, ok := validateDMLStatementShape(&cost.PlanNode{Operator: cost.PlanDelete}, &parser.UpdateStmt{}); ok {
		t.Fatal("mismatched DML shape was accepted")
	}
}

func completionAccessPlan(table, method, index string, rows int64) *cost.PlanNode {
	used := []cost.IndexRef(nil)
	if index != "" {
		used = []cost.IndexRef{{Table: table, Name: index}}
	}
	operator := cost.PlanTableScan
	if method != "ALL" {
		operator = cost.PlanIndexScan
	}
	return &cost.PlanNode{Operator: operator, RowsExamined: rows, OutputRows: rows, CostRows: rows,
		UsedIndexes: used, Details: map[string]any{"table": table, "alias": table, "access_method": method}}
}

func completionNativeAccess(table, method string, indexes []string, rows int64) *explain.ExplainTableAccess {
	return &explain.ExplainTableAccess{TableName: table, AccessType: method, Keys: indexes, RowsExaminedPerScan: rows}
}
