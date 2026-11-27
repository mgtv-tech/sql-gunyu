package optimizer

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
)

func unionDesignContext(t *testing.T) *AnalyzeContext {
	t.Helper()
	const sql = `SELECT COUNT(*) FROM (
SELECT o.id FROM orders o JOIN order_items i ON i.sku_id = o.user_id
WHERE o.note LIKE 'prefix-a%' AND o.amount > 15 AND i.price >= 10 AND i.price < 22
UNION
SELECT o.id FROM orders o JOIN order_items i ON i.sku_id = o.user_id
WHERE o.note LIKE 'prefix-b%' AND o.amount BETWEEN 40 AND 90 AND i.qty = 5 AND i.price < 18
) u`
	ctx := joinCoordinationContext(t, sql, map[string]joinCoordTable{
		"orders":      {columns: []string{"id", "user_id", "status", "created_at", "amount", "note"}, rows: 298785, colTypes: map[string]string{"note": "varchar"}},
		"order_items": {columns: []string{"id", "order_id", "sku_id", "price", "qty"}, rows: 797819},
	}, map[string]explain.ExplainTableAccess{
		"orders":      {TableName: "o", AccessType: "ref", RawKey: "idx_user", RowsExaminedPerScan: 59},
		"order_items": {TableName: "i", AccessType: "ALL", RowsExaminedPerScan: 797819},
	})
	for name, columns := range map[string]map[string]int64{
		"orders":      {"id": 298785, "user_id": 5000, "status": 5, "created_at": 10000, "amount": 100, "note": 298785},
		"order_items": {"id": 797819, "order_id": 298785, "sku_id": 2000, "price": 50, "qty": 5},
	} {
		old := ctx.TableInfos[tableKey(name)]
		info := globalCostTableInfo(name, old.Meta.Rows, columns)
		info.Meta.ColumnMap = old.Meta.ColumnMap
		addGlobalCostExistingIndex(info, "PRIMARY", []string{"id"}, old.Meta.Rows)
		if name == "orders" {
			addGlobalCostExistingIndex(info, "idx_user", []string{"user_id"}, 5000)
			addGlobalCostExistingIndex(info, "idx_status_created", []string{"status", "created_at"}, 10000)
		} else {
			addGlobalCostExistingIndex(info, "idx_order", []string{"order_id"}, 298785)
		}
		ctx.TableInfos[tableKey(name)] = info
	}
	// Native evidence is an explicit synthetic transcription, not a live EXPLAIN.
	union := &explain.ExplainUnionResult{}
	for branch, filtered := range []float64{11.11, 3.333} {
		block := &explain.ExplainQueryBlock{SelectID: branch + 2, NestedLoop: []*explain.ExplainNestedLoopItem{
			{Table: &explain.ExplainTableAccess{TableName: "i", AccessType: "ALL", RowsExaminedPerScan: 797819, Filtered: filtered}},
			{Table: &explain.ExplainTableAccess{TableName: "o", AccessType: "ref", RawKey: "idx_user", Keys: []string{"idx_user"}, RowsExaminedPerScan: 59}},
		}}
		union.QuerySpecifications = append(union.QuerySpecifications, &explain.ExplainUnionQuerySpecification{Explain: block})
	}
	ctx.ExplainJSON = &explain.ExplainResult{QueryBlock: &explain.ExplainQueryBlock{UnionResult: union}}
	ctx.DBCtx = nil
	return ctx
}
func TestUnionPhysicalDesignsPreserveBaselineAndRows(t *testing.T) {
	ctx := unionDesignContext(t)
	for _, branch := range ctx.ExplainJSON.QueryBlock.UnionResult.QuerySpecifications {
		if order := explain.GetExplainJoinOrder(&explain.ExplainResult{QueryBlock: branch.Explain}); !reflect.DeepEqual(order, []string{"i", "o"}) || branch.Explain.NestedLoop[1].Table.RawKey != "idx_user" {
			t.Fatalf("native branch evidence changed: %v", order)
		}
	}
	issues := (&JoinRule{}).Analyze(ctx).Issues
	groups, _, _ := collectIssueCandidates(ctx, issues, nil)
	found := false
	for _, group := range groups {
		for _, candidate := range group.Candidates {
			found = found || (candidate.Table == "order_items" && reflect.DeepEqual(candidate.Columns, []string{"sku_id"}))
		}
	}
	if !found {
		t.Fatal("sku_id did not reach the virtual candidate collector")
	}
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	baseline := cost.NewPhysicalDesign(ctx.TableInfos)
	var before *cost.QueryPlanEstimate
	for _, tc := range []struct {
		name    string
		columns []string
	}{
		{"baseline", nil}, {"sku_only", []string{"sku_id"}}, {"price_only", []string{"price"}}, {"sku_and_price", []string{"sku_id", "price"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := cost.NewInternalWhatIfBackend(nil, ctx.TableInfos)
			design := baseline.Clone()
			for _, column := range tc.columns {
				index, err := ctx.TableInfos[tableKey("order_items")].BuildVirtualIndex("order_items", []string{column}, false)
				if err != nil {
					t.Fatal(err)
				}
				design.Tables[tableKey("order_items")].AddedIndexes = append(design.Tables[tableKey("order_items")].AddedIndexes, index)
			}
			plan, err := backend.Optimize(context.Background(), logical, design, cost.DefaultGlobalOptimizeOptions())
			if err != nil || plan == nil || !plan.Valid || math.IsNaN(plan.TotalCost) || math.IsInf(plan.TotalCost, 0) || plan.TotalCost < 0 {
				t.Fatalf("invalid design evaluation: plan=%+v error=%v", plan, err)
			}
			if before == nil {
				before = plan
			} else if plan.OutputRows != before.OutputRows || plan.TotalCost > before.TotalCost+1e-9 {
				t.Fatalf("optional indexes changed output cardinality or lost the baseline path: before rows=%d cost=%v after rows=%d cost=%v", before.OutputRows, before.TotalCost, plan.OutputRows, plan.TotalCost)
			}
			// The root explicitly excludes producer work and is not a whole-query
			// objective. Compare the independently optimized UNION producer instead.
			for _, estimate := range []*cost.QueryPlanEstimate{before, plan} {
				if estimate.Root == nil || estimate.Root.Details["cost_accounting"] != "MYSQL_ROOT_EXCLUDES_DERIVED_PRODUCER" || len(estimate.Root.Children) != 1 {
					t.Fatal("expected the explicit unsupported derived-accounting boundary")
				}
			}
			if plan.Root.Children[0].TotalCost > before.Root.Children[0].TotalCost+1e-9 {
				t.Fatalf("optional indexes lost the producer baseline: before=%v after=%v", before.Root.Children[0].TotalCost, plan.Root.Children[0].TotalCost)
			}
			trace := planTraceFromEstimate(plan)
			encoded, err := json.Marshal(struct {
				Actions               []string
				Valid                 bool
				Cost                  float64
				Rows                  int64
				Used                  []cost.IndexRef
				Trace                 PlanTrace
				Tree                  unionDesignPlanNode
				Warnings, Unsupported []string
			}{tc.columns, plan.Valid, plan.TotalCost, plan.OutputRows, plan.UsedIndexes, trace, unionDesignPlanTree(plan.Root), plan.Warnings, plan.Unsupported})
			if err != nil {
				t.Fatal(err)
			}
			t.Log(string(encoded))
		})
	}
}

// Keep branch boundaries and recorded join roles instead of flattening aliases.
type unionDesignPlanNode struct {
	Operator cost.PlanOperator
	Cost     float64
	Rows     int64
	Details  map[string]any
	Children []unionDesignPlanNode
}

func unionDesignPlanTree(node *cost.PlanNode) unionDesignPlanNode {
	if node == nil {
		return unionDesignPlanNode{}
	}
	result := unionDesignPlanNode{Operator: node.Operator, Cost: node.TotalCost, Rows: node.OutputRows, Details: node.Details}
	for _, child := range node.Children {
		result.Children = append(result.Children, unionDesignPlanTree(child))
	}
	return result
}
