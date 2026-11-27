package cost

import (
	"context"
	"math"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/stretchr/testify/require"
)

func TestNestedExistsComparesCompleteDrivers(t *testing.T) {
	// The same outer filter, order and limit apply to either join direction.
	const sqlTemplate = `SELECT buyer.email FROM customers AS buyer
		WHERE buyer.tenant_id = 1001 AND EXISTS (
			SELECT 1 FROM orders AS purchase
			WHERE purchase.customer_id = buyer.id AND purchase.status = 'PAID'
			AND EXISTS (SELECT 1 FROM order_items AS line
				WHERE line.sku_id = 9001 AND line.order_id = purchase.id))
		ORDER BY buyer.email DESC LIMIT 17 OFFSET 3`
	scenario := indexmatrix.Select(t, "SQ09-B", false)[0]
	for _, tc := range []struct {
		name   string
		sparse bool
	}{
		{"many qualifying middle rows", false},
		{"five qualifying middle rows", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := sqlTemplate
			tables := make(map[string]*db.TableInfo)
			for _, info := range indexmatrix.Infos(scenario) {
				tables[info.Meta.Name] = info
			}
			if tc.sparse {
				orders := tables["orders"].Stats
				sql = strings.Replace(sql, "purchase.status = 'PAID'", "purchase.priority = 1", 1)
				sql = strings.Replace(sql, "customers AS buyer", "customers AS buyer FORCE INDEX (PRIMARY)", 1)
				sql = strings.Replace(sql, "ORDER BY buyer.email", "ORDER BY buyer.id", 1)
				orders.PageSamples = nil
				orders.Histograms["priority"] = &db.Histogram{HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
					Buckets: []db.HistogramBucket{
						{LowerBound: int64(1), UpperBound: int64(1), DistinctCount: 1, Frequency: 5 / float64(orders.TotalRows)},
						{LowerBound: int64(2), UpperBound: int64(2), DistinctCount: 1, Frequency: 1},
					},
				}
			}
			build := func(sql string) (*LogicalQuery, OptimizeOptions) {
				t.Helper()
				stmt := testParseSQLToNode(t, sql)
				root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).
					WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
				require.NoError(t, err)
				query, err := BuildLogicalQuery(stmt, root)
				require.NoError(t, err)
				options := RecommendationOptimizeOptions()
				options.PlanConstraints = BuildPlanConstraints(root)
				return query, options
			}
			query, options := build(sql)
			infos := keyedTableInfos(tables)
			ctx := context.Background()
			backend := NewInternalWhatIfBackend(nil, infos)
			design := NewPhysicalDesign(infos)
			middle := query.Subqueries[0]
			index, err := tables["orders"].BuildVirtualIndex("orders", []string{"customer_id", "status", "id"}, false)
			require.NoError(t, err)
			design.Tables[logicalRelationKey(middle.Query.Tables[0])].AddedIndexes = []*db.VirtualIndex{index}
			index.Statistics.LeafPages = 1000000

			plan, err := backend.Optimize(ctx, query, design, options)
			require.NoError(t, err)
			require.True(t, plan.Valid)
			require.Equal(t, PlanLimit, plan.Root.Operator)
			wantOutput := int64(17)
			if tc.sparse {
				wantOutput = 5 - 3 // Five possible witnesses, one outer row per witness, then OFFSET.
			}
			require.Equal(t, wantOutput, plan.OutputRows)
			sort := plan.Root.Children[0]
			require.Equal(t, PlanSort, sort.Operator)
			require.False(t, sort.Pipeline)
			require.Equal(t, plan.RowsExamined, sort.RowsExamined)
			outer, _, err := backend.optimizeSingleTable(ctx, query, design, options)
			require.NoError(t, err)
			outerBase, _ := detachPostFilterRootOperators(outer.Root)
			// The complete detail-first path scans the detail rows, probes both
			// ancestor PKs, and groups by the buyer identity. Its cost plus the
			// full sort bounds the winner even if another driver becomes cheaper.
			detail, _ := backend.mergedExistsCandidates(ctx, query, outerBase, design, options)
			require.NotNil(t, detail)
			require.Equal(t, []string{"buyer.id"}, detail.Details["row_identity"])
			require.Equal(t, "line", detail.Details["driving_table"])
			rowWidth := sortRowSizeBytes(tables["customers"])
			upper := detail.TotalCost + estimateSortCostForOptions(NewCostContext(nil), planCostRows(detail), rowWidth, options)
			reverse, _, _ := backend.buildNestedExistsDriver(ctx, query, outerBase, middle, design, options, nil)
			require.NotNil(t, reverse)
			require.Equal(t, detail.OutputRows, reverse.OutputRows)
			if tc.sparse {
				require.Equal(t, []OrderKey{{Table: "customers", Column: "id", Direction: "DESC"}}, outerBase.Properties.Ordering,
					"the original outer scan provides the requested order, which the reversed driver must restore")
				require.EqualValues(t, PlanDuplicateWeedout, sort.Children[0].Operator)
				require.LessOrEqual(t, planCostRows(reverse), int64(5))
				require.Equal(t, reverse.RowsExamined, plan.RowsExamined)
				sortCost := estimateSortCostForOptions(NewCostContext(nil), planCostRows(reverse), rowWidth, options)
				require.InDelta(t, reverse.TotalCost+sortCost, plan.TotalCost, 1e-8)
				require.Less(t, plan.TotalCost, upper)
				probeDesign := design.Clone()
				complete, err := tables["orders"].BuildVirtualIndex("orders", []string{"customer_id", "priority"}, false)
				require.NoError(t, err)
				probeDesign.Tables[logicalRelationKey(middle.Query.Tables[0])].AddedIndexes = []*db.VirtualIndex{complete}
				orderedOuter, paths, err := backend.optimizeSingleTable(ctx, query, probeDesign, options)
				require.NoError(t, err)
				ordinary, err := backend.attachSubqueryPlans(ctx, query, probeDesign, orderedOuter, options)
				require.NoError(t, err)
				ordinary.Root.TotalCost = math.MaxFloat64 // Inspect the alternative even if full consumption loses.
				backend.compareParameterizedExistence(query, probeDesign, options, paths, ordinary)
				probe := ordinary.Root.Children[0]
				require.Equal(t, parameterizedExistenceStrategy, probe.Details["strategy"])
				require.Equal(t, probe.Children[0].OutputRows, ordinary.Root.Details["processed_outer_bindings"])
				require.Equal(t, wantOutput, ordinary.OutputRows)
				require.LessOrEqual(t, ordinary.Root.CostRows, wantOutput)
				leaf := middle.Query.Subqueries[0].Query.Tables[0]
				probeDesign.Tables[logicalRelationKey(leaf)].RemovedIndexes["existing_item_order_sku"] = true
				recheck, err := backend.Optimize(ctx, query, probeDesign, options)
				require.NoError(t, err)
				require.Equal(t, wantOutput, recheck.OutputRows, "the bound also applies with both specialized paths unavailable")
				tables["orders"].Stats.Histograms["priority"].SamplingRate = 0.5
				partial, err := NewInternalWhatIfBackend(nil, infos).Optimize(ctx, query, probeDesign, options)
				require.NoError(t, err)
				require.EqualValues(t, 17, partial.OutputRows, "a sampled frequency cannot bound the population")
				tables["orders"].Stats.Histograms["priority"].SamplingRate = 1
				nonunique, opts := build(strings.Replace(sql, "purchase.customer_id = buyer.id", "purchase.tenant_id = buyer.tenant_id", 1))
				shared, err := NewInternalWhatIfBackend(nil, infos).Optimize(ctx, nonunique, probeDesign, opts)
				require.NoError(t, err)
				require.EqualValues(t, 17, shared.OutputRows, "one qualifying order can witness many buyers in the same tenant")
				return
			}
			require.Greater(t, reverse.TotalCost, upper)
			require.LessOrEqual(t, plan.TotalCost, upper)
			require.EqualValues(t, PlanFirstMatch, sort.Children[0].Operator)
			require.Equal(t, parameterizedExistenceStrategy, sort.Children[0].Details["strategy"])
			// Without the added middle lookup index, parameterized probing is
			// unavailable and the detail-first DuplicateWeedout wins under Sort.
			baselinePlan, err := backend.Optimize(ctx, query, NewPhysicalDesign(infos), options)
			require.NoError(t, err)
			require.True(t, baselinePlan.Valid)
			require.Equal(t, PlanSort, baselinePlan.Root.Children[0].Operator)
			require.EqualValues(t, PlanDuplicateWeedout, baselinePlan.Root.Children[0].Children[0].Operator)
			require.Equal(t, "line", baselinePlan.Root.Children[0].Children[0].Details["driving_table"])
			withoutLeaf := design.Clone()
			leaf := middle.Query.Subqueries[0].Query.Tables[0]
			withoutLeaf.Tables[logicalRelationKey(leaf)].RemovedIndexes["existing_item_order_sku"] = true
			unavailable, _, _ := backend.buildNestedExistsDriver(ctx, query, outerBase, middle, withoutLeaf, options, nil)
			require.Nil(t, unavailable, "the reverse route requires a bound detail lookup")
			fallback, err := backend.Optimize(ctx, query, withoutLeaf, options)
			require.NoError(t, err)
			require.True(t, fallback.Valid)
			require.Equal(t, plan.OutputRows, fallback.OutputRows)
			require.Equal(t, PlanSort, fallback.Root.Children[0].Operator)
		})
	}
}
