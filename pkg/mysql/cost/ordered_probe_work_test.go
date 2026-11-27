package cost

import (
	"context"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/stretchr/testify/require"
)

func TestOrderedExistsChargesObservedPrefixAndMisses(t *testing.T) {
	const sql = `SELECT buyer.id FROM customers AS buyer WHERE buyer.tenant_id = 1001 AND EXISTS (
		SELECT 1 FROM orders AS purchase WHERE buyer.id = purchase.customer_id AND purchase.status = 'PAID'
		AND buyer.tenant_id = purchase.tenant_id AND EXISTS
			(SELECT 1 FROM order_items AS detail WHERE purchase.id = detail.order_id AND detail.sku_id = 9001))
		ORDER BY buyer.id LIMIT 2 OFFSET 1`
	cases := indexmatrix.ReviewCasesByPrefix("SQ09-B")
	require.Len(t, cases, 1)
	scenario := cases[0]
	tables := make(map[string]*db.TableInfo)
	for _, info := range indexmatrix.Infos(scenario) {
		info.Stats.OptimizerSwitches.UseIndexExtensions = true
		tables[info.Meta.Name] = info
	}
	setProbePrimaryDirection(t, tables["orders"], "A")
	stmt := testParseSQLToNode(t, sql)
	root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).
		WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
	require.NoError(t, err)
	query, err := BuildLogicalQuery(stmt, root)
	require.NoError(t, err)
	infos := keyedTableInfos(tables)
	outer := query.Tables[0]
	middle := query.Subqueries[0].Query.Tables[0]
	leaf := query.Subqueries[0].Query.Subqueries[0].Query.Tables[0]
	options := RecommendationOptimizeOptions()
	options.PlanConstraints = BuildPlanConstraints(root)
	design := NewPhysicalDesign(infos)
	added, err := tables["orders"].BuildVirtualIndex("orders", scenario.Keys[0].Columns, false)
	require.NoError(t, err)
	design.Tables[logicalRelationKey(middle)].AddedIndexes = []*db.VirtualIndex{added}
	levels := []ProbeLevel{
		{Relation: logicalRelationKey(outer), Filters: []ProbeFilter{{Column: "tenant_id", Kind: "integer", Value: "1001"}}},
		{Relation: logicalRelationKey(middle), Filters: []ProbeFilter{{Column: "status", Kind: "string", Value: "PAID"}},
			Links: []ProbeLink{{Column: "customer_id", ParentColumn: "id"}, {Column: "tenant_id", ParentColumn: "tenant_id"}}},
		{Relation: logicalRelationKey(leaf), Filters: []ProbeFilter{{Column: "sku_id", Kind: "integer", Value: "9001"}},
			Links: []ProbeLink{{Column: "order_id", ParentColumn: "id"}}},
	}
	// Each inner slice lists the child existence results for one customer's
	// qualifying orders, in primary-key order. Equal totals have different first-match work.
	t.Run("empty outer population", func(t *testing.T) {
		p := OrderedProbeProfile{Levels: levels, StatisticsIdentity: OrderedProbeStatisticsIdentity(infos), OuterKey: []string{"id"}, MiddleKey: []string{"id"}, Required: 3}
		ctx := WithOrderedProbeProfile(context.Background(), p)
		d := db.NewDBContextForRequestWithVersion(ctx, nil, indexmatrix.Database, relation.MustCanonicalizer(1), nil, tables["customers"].Stats.MySQLVersion)
		b := NewInternalWhatIfBackend(d, infos)
		for _, useOnlyPK := range []bool{false, true} {
			q, opts := query, options
			if useOnlyPK {
				stmt := testParseSQLToNode(t, strings.Replace(sql, "customers AS buyer", "customers AS buyer FORCE INDEX (PRIMARY)", 1))
				tree, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).
					WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
				require.NoError(t, err)
				q, err = BuildLogicalQuery(stmt, tree)
				require.NoError(t, err)
				opts.PlanConstraints = BuildPlanConstraints(tree)
			}
			var baseline *QueryPlanEstimate
			for _, candidate := range []*PhysicalDesign{NewPhysicalDesign(infos), design} {
				plan, err := b.Optimize(ctx, q, candidate, opts)
				require.NoError(t, err)
				require.True(t, plan.Valid)
				require.EqualValues(t, 0, plan.OutputRows)
				require.Equal(t, int64(0), plan.Root.Details["processed_outer_bindings"])
				require.Equal(t, int64(0), plan.Root.Details["observed_leaf_probes"])
				require.False(t, slices.ContainsFunc(plan.UsedIndexes, func(r IndexRef) bool { return r.Relation != logicalRelationKey(outer) }),
					"no inner index is used when the subquery has zero invocations")
				if useOnlyPK {
					_, paths, err := b.optimizeSingleTable(ctx, q, candidate, opts)
					require.NoError(t, err)
					minCost := math.Inf(1)
					for _, path := range paths {
						minCost = math.Min(minCost, path.TotalCost)
					}
					require.InDelta(t, minCost, plan.TotalCost, 1e-8, "a scan that must test the tenant consumes its whole input")
					require.Greater(t, plan.RowsExamined, int64(1))
				} else {
					require.Equal(t, int64(1), plan.RowsExamined, "one unsuccessful outer seek")
					require.InDelta(t, NewCostContext(d).Cost.MemoryBlockReadCost, plan.TotalCost, 1e-8)
				}
				if baseline == nil {
					baseline = plan
				} else {
					require.Equal(t, baseline.TotalCost, plan.TotalCost)
					require.Equal(t, baseline.RowsExamined, plan.RowsExamined)
					require.Equal(t, baseline.PlanDigest, plan.PlanDigest)
				}
			}
		}
	})
	t.Run("outer bindings all miss", func(t *testing.T) {
		counts := ProbeWorkCounts{Bindings: 6, MiddleMisses: 2, LeafProbes: 4}
		p := OrderedProbeProfile{Levels: levels, StatisticsIdentity: OrderedProbeStatisticsIdentity(infos), OuterKey: []string{"id"}, MiddleKey: []string{"id"}, Required: 3,
			Full: counts, Prefix: counts}
		ctx := WithOrderedProbeProfile(context.Background(), p)
		d := db.NewDBContextForRequestWithVersion(ctx, nil, indexmatrix.Database, relation.MustCanonicalizer(1), nil, tables["customers"].Stats.MySQLVersion)
		plan, err := NewInternalWhatIfBackend(d, infos).Optimize(ctx, query, design, options)
		require.NoError(t, err)
		require.EqualValues(t, 0, plan.OutputRows)
		require.Equal(t, counts.Bindings, plan.Root.Details["processed_outer_bindings"])
		require.Equal(t, counts.LeafProbes, plan.Root.Details["observed_leaf_probes"])
		require.EqualValues(t, 16, plan.RowsExamined)
	})
	for _, tc := range []struct {
		name                   string
		witnesses              [][]bool
		wantBindings, wantLeaf int64
	}{
		{"early", [][]bool{{false, true}, {true}, {true}, {}, {false, false}, {false}}, 3, 4},
		{"late", [][]bool{{false, false}, {}, {false}, {false, true}, {true}, {true}}, 6, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := OrderedProbeProfile{Levels: levels, StatisticsIdentity: OrderedProbeStatisticsIdentity(infos), OuterKey: []string{"id"}, MiddleKey: []string{"id"}, Required: 3}
			for _, orders := range tc.witnesses {
				p.Full.Bindings++
				if len(orders) == 0 {
					p.Full.MiddleMisses++
				}
				for _, matched := range orders {
					p.Full.LeafProbes++
					if matched {
						p.Full.Hits++
						break
					}
				}
				if p.Prefix.Hits < p.Required {
					p.Prefix = p.Full
				}
			}
			require.Equal(t, tc.wantBindings, p.Prefix.Bindings)
			require.Equal(t, tc.wantLeaf, p.Prefix.LeafProbes)
			ctx := WithOrderedProbeProfile(context.Background(), p)
			d := db.NewDBContextForRequestWithVersion(ctx, nil, indexmatrix.Database, relation.MustCanonicalizer(1), nil, tables["customers"].Stats.MySQLVersion)
			backend := NewInternalWhatIfBackend(d, infos)
			plan, err := backend.Optimize(ctx, query, design, options)
			require.NoError(t, err)
			require.True(t, plan.Valid)
			require.Equal(t, tc.wantBindings, plan.Root.Details["processed_outer_bindings"])
			require.Equal(t, tc.wantLeaf, plan.Root.Details["observed_leaf_probes"])
			require.Equal(t, int64(2), plan.OutputRows)
			require.Equal(t, parameterizedExistenceStrategy, plan.Root.Children[0].Details["strategy"])
			require.NotContains(t, plan.Warnings, parameterizedExistenceWarning)
			require.True(t, slices.ContainsFunc(plan.UsedIndexes, func(ref IndexRef) bool { return ref.Name == added.Name }))
			require.Equal(t, p.Prefix.MiddleMisses, plan.Root.Details["observed_middle_misses"])
			require.Equal(t, tc.wantLeaf-3, plan.Root.Details["observed_leaf_misses"])
			require.Equal(t, tc.wantBindings+2*tc.wantLeaf+p.Prefix.MiddleMisses, plan.RowsExamined)
			full := plan.Root.Children[0]
			require.Equal(t, p.Full.Bindings+2*p.Full.LeafProbes+p.Full.MiddleMisses, full.RowsExamined)
			require.Equal(t, p.Full.Bindings, full.Details["executions"])
			require.Equal(t, p.Full.LeafProbes, full.Children[1].Children[1].Details["observed_executions"])
			require.Equal(t, p.Full.Hits, full.CostRows)
			baseline, err := backend.Optimize(ctx, query, NewPhysicalDesign(infos), options)
			require.NoError(t, err)
			require.Equal(t, baseline.OutputRows, plan.OutputRows)
			require.Less(t, plan.TotalCost, baseline.TotalCost)
			require.NotContains(t, baseline.Root.Details, "observed_leaf_probes")
			// For an equality access the driver delivers a contiguous run of
			// bindings. Isolate its cost from both levels of lookup work.
			_, paths, err := backend.optimizeSingleTable(ctx, query, design, options)
			require.NoError(t, err)
			idx := slices.IndexFunc(paths, func(p *AccessPathEstimate) bool {
				return p.AccessMethod == AccessMethodIndexRef && p.IndexUsed == "existing_customer_tenant"
			})
			require.NotEqual(t, -1, idx)
			path := paths[idx]
			costCtx := backend.observedCostContext(options)
			model := costCtx.Cost
			probe := backend.buildExistenceProbe(query.Subqueries[0], query.Tables[0], design, options, 5)
			require.NotNil(t, probe)
			middlePricing, leafPricing := backend.observedProbePricing(query, probe, design, options, len(p.Levels))
			outerCost := path.StartupCost + path.RunCost*float64(tc.wantBindings)/float64(path.RowsExamined)
			middleCost := observedLookupReadCost(costCtx, middlePricing, tc.wantBindings, tc.wantLeaf, p.Prefix.MiddleMisses) + float64(tc.wantLeaf)*model.RowEvaluateCost
			leafCost := observedLookupReadCost(costCtx, leafPricing, tc.wantLeaf, 3, tc.wantLeaf-3) + 3*model.RowEvaluateCost
			require.InDelta(t, outerCost+middleCost+leafCost, plan.TotalCost, 1e-7)
			// A table-wide ordered scan with an unmeasured tenant filter has
			// the same qualifying bindings, but no observed physical scan rank.
			require.InDelta(t, path.TotalCost+middleCost+leafCost, observedProbeWork(path, false, p.Prefix, len(p.Levels), costCtx, middlePricing, leafPricing).total, 1e-7)
			large := *path
			large.RowsExamined = math.MaxInt64
			require.EqualValues(t, math.MaxInt64, observedProbeWork(&large, false, p.Prefix, len(p.Levels), costCtx, middlePricing, leafPricing).examined)
		})
	}
}
