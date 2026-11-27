package optimizer

import (
	"context"
	"math"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
)

func TestWholeQueryAccounting(t *testing.T) {
	ctx := unionDesignContext(t)
	query, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	backend := cost.NewInternalWhatIfBackend(nil, ctx.TableInfos)
	options := cost.DefaultGlobalOptimizeOptions()
	options.WholeQueryCost = true
	baseline := cost.NewPhysicalDesign(ctx.TableInfos)
	var before *cost.QueryPlanEstimate
	for _, columns := range [][]string{nil, {"sku_id"}, {"price"}, {"sku_id", "price"}} {
		design := baseline.Clone()
		for _, column := range columns {
			index, err := ctx.TableInfos[tableKey("order_items")].BuildVirtualIndex("order_items", []string{column}, false)
			if err != nil {
				t.Fatal(err)
			}
			design.Tables[tableKey("order_items")].AddedIndexes = append(design.Tables[tableKey("order_items")].AddedIndexes, index)
		}
		plan, err := backend.Optimize(context.Background(), query, design, options)
		if err != nil || plan == nil || !plan.Valid {
			t.Fatalf("optimization failed: %v %+v", err, plan)
		}
		if plan.OutputRows != 1 || plan.Root.Operator != cost.PlanGroup {
			t.Fatalf("scalar aggregate omitted: rows=%d operator=%s", plan.OutputRows, plan.Root.Operator)
		}
		if unsupportedRecommendationScope(plan) {
			t.Fatal("producer accounting is incomplete")
		}
		derived := plan.Root.Children[0]
		union := derived.Children[0]
		if derived.Operator != cost.PlanDerivedScan || union.Operator != cost.PlanUnionDistinct || len(union.Children) != 2 {
			t.Fatalf("query boundaries lost: %s", plan.Root)
		}
		if derived.Details["write_cost"] != float64(0) {
			t.Fatal("the materialized UNION result must not be written into a second temporary table")
		}
		if union.TotalCost <= union.Children[0].TotalCost+union.Children[1].TotalCost || derived.TotalCost <= union.TotalCost || plan.TotalCost <= derived.TotalCost {
			t.Fatal("deduplication, materialization or aggregation work omitted")
		}
		if plan.Root.CostRows != 1 || derived.CostRows != union.OutputRows {
			t.Fatal("producer work rows leaked into consumer cardinality")
		}
		if math.IsNaN(plan.TotalCost) || math.IsInf(plan.TotalCost, 0) {
			t.Fatal("nonfinite cost")
		}
		if before == nil {
			before = plan
		} else if plan.TotalCost > before.TotalCost || plan.OutputRows != before.OutputRows {
			t.Fatal("optional indexes lost baseline paths or changed semantics")
		}
		t.Logf("design=%v cost=%f rows=%d branch_costs=%f,%f", columns, plan.TotalCost, plan.OutputRows, union.Children[0].TotalCost, union.Children[1].TotalCost)
	}
	// Both modes share one backend: the cache must not confuse accounting scopes.
	legacy, err := backend.Optimize(context.Background(), query, baseline, cost.DefaultGlobalOptimizeOptions())
	if err != nil || !unsupportedRecommendationScope(legacy) || legacy.TotalCost == before.TotalCost {
		t.Fatal("accounting scope missing from cache identity")
	}
}
