package optimizer

import (
	"slices"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
)

func TestTopNInRecommendationChoosesFilterOrOrderFirst(t *testing.T) {
	filter := []string{"tenant_id", "status", "created_at"}
	order := []string{"tenant_id", "created_at", "status"}
	for _, tc := range []struct {
		name, values string
		want         []string
		filterSort   bool
	}{
		{"single_status", "'PAID'", filter, false},
		{"multiple_statuses", "'PAID', 'PENDING'", order, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := "SELECT created_at FROM orders WHERE tenant_id=1001 AND status IN (" + tc.values + ") ORDER BY created_at DESC LIMIT 20"
			info := demoTopNTableInfo()
			page := &db.PageSample{PageNumber: 1}
			for i := 0; i < 60; i++ {
				page.Rows = append(page.Rows, map[string]any{
					"tenant_id": int64(1001 + i%2), "status": []string{"PAID", "PENDING", "CANCELLED"}[i%3],
				})
			}
			page.RecordCount = len(page.Rows)
			info.Stats.PageSamples = []*db.PageSample{page}
			ctx := buildGlobalCostContext(t, sql, map[string]*db.TableInfo{"orders": info})
			ctx.AllPhyTables = ctx.VTable.AllPhysicalTables()
			ctx.EnabledRules = map[string]bool{"table_index": true}
			native := parseNativeExplainJSON(t, `{"query_block":{"select_id":1,"ordering_operation":{"using_filesort":true,"table":{"table_name":"orders","access_type":"ALL","rows_examined_per_scan":120000}}}}`)
			ctx.fetchExplainFn = func() (*explain.ExplainResult, error) {
				ctx.VTable.MapToExplain(*native)
				return native, nil
			}
			results := runConnectedRules(ctx, []Rule{&TableIndexRule{}})
			eval := computeWhatIfEvaluation(ctx, collectEvaluationInputs(flattenRuleResults(results), collectRuleOpportunities(results)))
			if eval == nil || eval.CandidateOutcome == nil {
				t.Fatal("missing whole-query evaluation")
			}
			var filterPlan, orderPlan *ModelPlanEstimate
			var recommended [][]string
			for _, candidate := range eval.CandidateOutcome.Candidates {
				if candidate.Recommended {
					recommended = append(recommended, candidate.Columns)
				}
				if candidate.Index == nil || candidate.IndependentEvaluation == nil || candidate.IndependentEvaluation.Plan == nil {
					continue
				}
				plan := candidate.IndependentEvaluation.Plan
				if plan.IndexUsed != candidate.Index.Name {
					continue
				}
				switch {
				case slices.Equal(candidate.Columns, filter):
					filterPlan = plan
				case slices.Equal(candidate.Columns, order):
					orderPlan = plan
				}
			}
			if len(recommended) != 1 || !slices.Equal(recommended[0], tc.want) {
				t.Errorf("recommended %v, want %v", recommended, tc.want)
			}
			if filterPlan == nil || orderPlan == nil {
				t.Fatalf("expected independent adoption of both candidates: filter=%+v order=%+v", filterPlan, orderPlan)
			}
			if filterPlan.NeedsSorting != tc.filterSort || orderPlan.NeedsSorting || filterPlan.OutputRows != 20 || orderPlan.OutputRows != 20 {
				t.Errorf("unexpected sorting or output cardinality: filter=%+v order=%+v", filterPlan, orderPlan)
			}
			if (filterPlan.RowsExamined > orderPlan.RowsExamined) != tc.filterSort || (filterPlan.TotalCost > orderPlan.TotalCost) != tc.filterSort {
				t.Errorf("unexpected scan work or cost: filter=%d/%g order=%d/%g", filterPlan.RowsExamined, filterPlan.TotalCost, orderPlan.RowsExamined, orderPlan.TotalCost)
			}
		})
	}
}
