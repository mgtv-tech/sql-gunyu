package cost

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/stretchr/testify/require"
)

func TestWholeQueryFoundRowsConsumesCompleteInput(t *testing.T) {
	for _, sql := range []string{
		strings.TrimSuffix(correlatedAggregateLimitSQL, " LIMIT 20"),
		"SELECT e.id FROM employees e JOIN employees e2 ON e.department = e2.department",
		"SELECT id FROM (SELECT id FROM employees) e",
	} {
		t.Run(sql, func(t *testing.T) {
			estimate := func(text string) *QueryPlanEstimate {
				stmt, root := buildCorrelatedSubqueryTestQuery(t, text)
				query, err := BuildLogicalQuery(stmt, root)
				require.NoError(t, err)
				infos := keyedTableInfos(map[string]*db.TableInfo{"employees": createTestTableInfo("employees", 1000)})
				plan, err := NewInternalWhatIfBackend(nil, infos).Optimize(context.Background(), query, NewPhysicalDesign(infos), RecommendationOptimizeOptions())
				require.NoError(t, err)
				require.True(t, plan.Valid, "%+v", plan)
				return plan
			}
			full := estimate(sql)
			limited := estimate(strings.Replace(sql, "SELECT ", "SELECT SQL_CALC_FOUND_ROWS ", 1) + " LIMIT 20")
			require.Equal(t, int64(20), limited.OutputRows)
			require.Equal(t, full.RowsExamined, limited.RowsExamined, "FOUND_ROWS requires all input, including correlated probes")
			require.Equal(t, full.TotalCost, limited.TotalCost)
			require.Equal(t, limited.TotalCost, limited.Root.CostForRows(1), "an upper consumer must not discount FOUND_ROWS work")
		})
	}
}

func TestDerivedWorkRowsSaturate(t *testing.T) {
	stmt, root := buildCorrelatedSubqueryTestQuery(t, "SELECT x FROM (SELECT x FROM (SELECT 1 AS x) d) e")
	query, err := BuildLogicalQuery(stmt, root)
	require.NoError(t, err)
	query.Tables[0].SourceQuery.Tables[0].SourceQuery.ConstantRows = math.MaxInt64
	plan, err := NewInternalWhatIfBackend(nil, nil).Optimize(context.Background(), query, NewPhysicalDesign(nil), RecommendationOptimizeOptions())
	require.NoError(t, err)
	require.True(t, plan.Valid)
	require.Equal(t, int64(math.MaxInt64), plan.RowsExamined)
	require.False(t, math.IsInf(plan.TotalCost, 0) || math.IsNaN(plan.TotalCost))
}
func TestConcurrentAccountingModes(t *testing.T) {
	stmt, root := buildCorrelatedSubqueryTestQuery(t, "SELECT COUNT(*) FROM (SELECT id FROM employees UNION SELECT id FROM employees) u")
	query, err := BuildLogicalQuery(stmt, root)
	require.NoError(t, err)
	infos := keyedTableInfos(map[string]*db.TableInfo{"employees": createTestTableInfo("employees", 1000)})
	backend := NewInternalWhatIfBackend(nil, infos)
	design := NewPhysicalDesign(infos)
	failures := make(chan error, 8)
	for worker := 0; worker < 8; worker++ {
		go func(whole bool) {
			options := DefaultGlobalOptimizeOptions()
			options.WholeQueryCost = whole
			for iteration := 0; iteration < 8; iteration++ {
				plan, err := backend.Optimize(context.Background(), query, design, options)
				if err != nil {
					failures <- err
					return
				}
				if !plan.Valid || (whole && (plan.OutputRows != 1 || plan.Root.Operator != PlanGroup)) || (!whole && plan.Root.Operator != PlanDerivedScan) {
					failures <- fmt.Errorf("accounting scope crossed cache boundary: whole=%t plan=%v", whole, plan)
					return
				}
				plan.Root.TotalCost = -1
			}
			failures <- nil
		}(worker%2 == 0)
	}
	for worker := 0; worker < 8; worker++ {
		require.NoError(t, <-failures)
	}
}
func TestAggregateBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		rows      int64
		valid     bool
	}{
		{"scalar_count", "SELECT COUNT(*) FROM employees", 1, true},
		{"scalar_sum", "SELECT SUM(score) FROM employees", 1, true},
		{"distinct_scalar_count", "SELECT DISTINCT COUNT(*) FROM (SELECT id FROM employees UNION SELECT id FROM employees) e", 1, true},
		{"empty_producer_count", "SELECT COUNT(*) FROM (SELECT id FROM employees LIMIT 0) e", 1, true},
		{"empty_producer_scan", "SELECT id FROM (SELECT id FROM employees LIMIT 0) e", 0, true},
		{"empty_producer_filter", "SELECT id FROM (SELECT id FROM employees LIMIT 0) e WHERE id>10", 0, true},
		{"empty_union_all", "(SELECT id FROM employees LIMIT 0) UNION ALL (SELECT id FROM employees LIMIT 0)", 0, true},
		{"scalar_limit_zero", "SELECT COUNT(*) FROM employees LIMIT 0", 0, true},
		{"having_not_silently_ignored", "SELECT COUNT(*) FROM employees HAVING COUNT(*) > 5", 0, false},
		{"subquery_filter_before_aggregate", "SELECT COUNT(*) FROM employees WHERE id IN (SELECT id FROM employees)", 1, true},
		{"distinct_aggregate_not_plain_count", "SELECT COUNT(DISTINCT score) FROM employees", 0, false},
		{"aggregate_expression_not_silently_ignored", "SELECT COALESCE(SUM(score), 0) FROM employees", 0, false},
		{"aggregate_membership_not_silently_ignored", "SELECT COUNT(*) IN (1,2) FROM employees", 0, false},
		{"aggregate_order_only", "SELECT 1 FROM employees ORDER BY COUNT(*)", 0, false},
		{"nested_unsupported_scope", "SELECT id FROM (SELECT id FROM employees GROUP BY id HAVING COUNT(*)>2) e", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stmt, root := buildCorrelatedSubqueryTestQuery(t, tc.sql)
			query, err := BuildLogicalQuery(stmt, root)
			require.NoError(t, err)
			infos := keyedTableInfos(map[string]*db.TableInfo{"employees": createTestTableInfo("employees", 1000)})
			backend := NewInternalWhatIfBackend(nil, infos)
			plan, err := backend.Optimize(context.Background(), query, NewPhysicalDesign(infos), RecommendationOptimizeOptions())
			require.NoError(t, err)
			require.Equal(t, tc.valid, plan.Valid, "%+v", plan)
			if !tc.valid {
				require.True(t, plan.UnsupportedScope, "unsupported semantics must not be mislabeled as missing statistics")
				require.NotEmpty(t, plan.Unsupported)
				return
			}
			require.Equal(t, tc.rows, plan.OutputRows)
			require.GreaterOrEqual(t, plan.TotalCost, 0.0)
			if plan.Root.Operator == PlanGroup {
				child := plan.Root.Children[0]
				require.Equal(t, child.OutputRows, plan.Root.Details["input_rows"])
				require.InDelta(t, child.TotalCost+float64(child.OutputRows)*plan.Root.Details["aggregation_unit_cost"].(float64), plan.TotalCost, 1e-8)
			}
			canceled, cancel := context.WithCancel(context.Background())
			cancel()
			_, err = backend.Optimize(canceled, query, NewPhysicalDesign(infos), RecommendationOptimizeOptions())
			require.ErrorIs(t, err, context.Canceled, "a cache hit must not bypass cancellation")
		})
	}
}
func TestOperatorAccountingEquations(t *testing.T) {
	b := NewInternalWhatIfBackend(nil, nil)
	model := NewCostContext(nil).Cost
	left := &PlanNode{OutputRows: 100, CostRows: 800, TotalCost: 10, RowsExamined: 1000}
	right := &PlanNode{OutputRows: 50, CostRows: 400, TotalCost: 5, RowsExamined: 500}
	// Independent operator-level oracle: duplicate checks consume both branches,
	// but the derived consumer reads result rows rather than access work rows.
	stmt, root := buildCorrelatedSubqueryTestQuery(t, "SELECT id FROM employees UNION SELECT id FROM employees")
	query, err := BuildLogicalQuery(stmt, root)
	require.NoError(t, err)
	union := b.combineSetPlansWithOptions(left, right, query.SetOp.Operators[0], RecommendationOptimizeOptions())
	require.Equal(t, 15+model.MemoryTempTableCreateCost+150*model.KeyCompareCost+100*model.MemoryTempTableRowCost, union.TotalCost)
	require.Equal(t, int64(100), union.CostRows)
	require.Equal(t, "max_branch_rows_overlap_fallback", union.Details["cardinality_assumption"])
	require.Equal(t, int64(1500), union.RowsExamined)
}
