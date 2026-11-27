package cost

import (
	"context"
	"slices"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/stretchr/testify/require"
)

// Use the deterministic SQ09-B population to isolate a version-dependent
// difference in the available evidence: 5.7 has page samples, while 8.0 also
// builds histograms. These inputs are independent of live sample windows.
func TestSQ09BOrderedProbeVersionEvidence(t *testing.T) {
	scenario := indexmatrix.Select(t, "SQ09-B", false)[0]
	for _, tc := range []struct {
		name, version string
		missingStatus bool
		wantProbe     bool
	}{
		{name: "legacy_page_samples", version: "5.7.44", wantProbe: true},
		{name: "legacy_missing_status", version: "5.7.44", missingStatus: true},
		{name: "modern_histogram", version: "8.0.36", missingStatus: true, wantProbe: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			tables := make(map[string]*db.TableInfo)
			version := util.ParseVersion(tc.version)
			for _, info := range indexmatrix.Infos(scenario) {
				info.Stats.MySQLVersion = version
				if !version.GEV8() {
					info.Stats.Histograms = nil
				}
				tables[info.Meta.Name] = info
			}
			orders := tables["orders"]
			if tc.missingStatus {
				delete(orders.Stats.PageSamples[0].Rows[0], "status")
			}
			parsed, err := parser.ParseOneStmt(scenario.SQL)
			require.NoError(t, err)
			stmt := parser.ConvertTiDBStmtToCustom(parsed)
			stmt.SetText(scenario.SQL)
			root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).
				WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
			require.NoError(t, err)
			query, err := BuildLogicalQuery(stmt, root)
			require.NoError(t, err)

			infos := keyedTableInfos(tables)
			backend := NewInternalWhatIfBackend(nil, infos)
			baseline := NewPhysicalDesign(infos)
			candidate := baseline.Clone()
			middle := query.Subqueries[0]
			orderIndex, err := orders.BuildVirtualIndex("orders", scenario.Keys[0].Columns, false)
			require.NoError(t, err)
			candidate.Tables[logicalRelationKey(middle.Query.Tables[0])].AddedIndexes = []*db.VirtualIndex{orderIndex}

			options := RecommendationOptimizeOptions()
			options.PlanConstraints = BuildPlanConstraints(root)
			before, err := backend.Optimize(ctx, query, baseline, options)
			require.NoError(t, err)
			after, err := backend.Optimize(ctx, query, candidate, options)
			require.NoError(t, err)
			require.True(t, before.Valid && after.Valid)
			require.Equal(t, int64(50), before.OutputRows)
			require.Equal(t, before.OutputRows, after.OutputRows)

			effective := normalizeOptimizeOptions(backend.applyOptimizerSwitches(options))
			regular, paths, err := backend.optimizeSingleTable(ctx, query, candidate, effective)
			require.NoError(t, err)
			regular, err = backend.attachSubqueryPlans(ctx, query, candidate, regular, effective)
			require.NoError(t, err)
			outer := query.Tables[0]
			customer := tables["customers"]
			require.True(t, customer.Stats.OptimizerSwitches.UsesIndexExtensions())
			driver := existenceDriver{table: outer, info: customer, design: candidate, options: effective,
				indexes: candidate.Tables[logicalRelationKey(outer)].ExistingIndexes,
				fixed:   fixedOrderColumns(outer.Node, customer)}
			i := slices.IndexFunc(paths, func(path *AccessPathEstimate) bool {
				return path.AccessMethod == AccessMethodIndexRef && len(path.UsedIndexes) == 1 &&
					path.UsedIndexes[0].Name == "existing_customer_tenant"
			})
			require.NotEqual(t, -1, i)
			path := paths[i]
			order, support := driver.ordering(path)
			require.Equal(t, orderSupported, support)
			require.Equal(t, []OrderKey{{Table: "customers", Column: "id", Direction: "ASC"}}, order)
			require.Nil(t, backend.buildExistenceProbe(middle, outer, baseline, effective, 5), "baseline has no full order lookup key")
			probe := backend.buildExistenceProbe(middle, outer, candidate, effective, 5)
			t.Logf("%s baseline=%.5f regular candidate=%.5f selected=%.5f examined=%d",
				tc.version, before.TotalCost, regular.TotalCost, after.TotalCost, after.RowsExamined)
			if !tc.wantProbe {
				require.Nil(t, probe, "missing status evidence must stop probe construction")
				require.Equal(t, regular.PlanDigest, after.PlanDigest)
				require.Equal(t, regular.TotalCost, after.TotalCost)
				// On 5.7 the ordinary alternative evaluates the nested EXISTS
				// per customer. A covering order scan changes only its scan
				// cost, and the outer binding count multiplies that delta.
				outerBefore := findCorrelatedSubqueryTestPlanNode(before.Root, PlanCorrelatedSubquery)
				outerAfter := findCorrelatedSubqueryTestPlanNode(after.Root, PlanCorrelatedSubquery)
				require.NotNil(t, outerBefore)
				require.NotNil(t, outerAfter)
				ordersBefore := outerBefore.Children[1].Children[0]
				ordersAfter := outerAfter.Children[1].Children[0]
				require.Equal(t, string(AccessMethodTableScan), ordersBefore.Details["access_method"])
				require.Equal(t, string(AccessMethodIndexScan), ordersAfter.Details["access_method"])
				require.Equal(t, orderIndex.Name, ordersAfter.Details["index_used"])
				require.Equal(t, ordersBefore.RowsExamined, ordersAfter.RowsExamined)
				require.Equal(t, outerBefore.Details["executions"], outerAfter.Details["executions"])
				calls := outerBefore.Details["executions"].(int64)
				require.InDelta(t, float64(calls)*(ordersBefore.TotalCost-ordersAfter.TotalCost), before.TotalCost-after.TotalCost, 1e-5)
				require.Equal(t, outerAfter.Children[0].RowsExamined+calls*outerAfter.Children[1].RowsExamined, outerAfter.RowsExamined)
				require.Equal(t, before.RowsExamined, after.RowsExamined)
				require.Nil(t, findCorrelatedSubqueryTestPlanNode(after.Root, PlanSemiJoin))
				requireCorrelatedCustomerOrder(t, after)
				return
			}
			require.NotNil(t, probe, "ordered driver is available, but the probe was rejected before scoring")
			require.NotNil(t, probe.child)
			require.Equal(t, orderIndex.Name, probe.lookup.Details["index_used"])
			require.Equal(t, 3, probe.lookup.Details["matched_prefix"])
			require.Equal(t, []string{"c.id", "c.tenant_id"}, probe.lookup.Properties.ParameterizedBy)
			require.Equal(t, "existing_item_order_sku", probe.child.lookup.Details["index_used"])
			require.Equal(t, 2, probe.child.lookup.Details["matched_prefix"])
			require.Equal(t, []string{"o.id"}, probe.child.lookup.Properties.ParameterizedBy)
			prefix := costExistencePrefix(path, probe, 50)
			require.Less(t, prefix.bindings, path.OutputRows)
			require.LessOrEqual(t, prefix.total, regular.TotalCost)
			require.Equal(t, parameterizedExistenceStrategy, regular.Root.Children[0].Details["strategy"])
			require.Equal(t, PlanLimit, after.Root.Operator)
			require.Equal(t, parameterizedExistenceStrategy, after.Root.Children[0].Details["strategy"])
			require.Nil(t, findCorrelatedSubqueryTestPlanNode(after.Root, PlanSort))
			require.Equal(t, prefix.total, after.TotalCost)
			require.Equal(t, prefix.examined, after.RowsExamined)
			require.Less(t, after.TotalCost, before.TotalCost)
			require.Less(t, after.RowsExamined, before.RowsExamined)
			t.Logf("ordered prefix bindings=%d of %d hit=%.6f", prefix.bindings, path.OutputRows, probe.hit)
		})
	}
}
