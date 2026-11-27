package cost

import (
	"context"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/stretchr/testify/require"
)

func TestParameterizedExistsChoosesBetweenProbeAndScan(t *testing.T) {
	scenario := indexmatrix.Select(t, "SQ09-B", false)[0]
	for _, tc := range []struct {
		name, orderBy, extraPredicate, extensions  string
		rewriteSQL                                 *strings.Replacer
		parentType, childType, customerKeyDir      string
		caseSensitive                              bool
		multipleUnboundColumns, ordinaryKeepsOrder bool
		rare, disjoint, expensive, explicitKey     bool
		shortKeyFirst, shortKeyLast, wantProbe     bool
		wantUnsupportedOrder                       bool
		wantHeuristicNoEarlyStop                   bool
	}{
		{name: "ordered", orderBy: "c.id", wantProbe: true},
		{name: "uppercase_aliases", orderBy: "c.id", rewriteSQL: strings.NewReplacer("AS c", "AS C", "c.", "C.", "AS o", "AS O", "o.", "O."), caseSensitive: true, wantProbe: true},
		{name: "case_sensitive_mismatch", ordinaryKeepsOrder: true, orderBy: "c.id", rewriteSQL: strings.NewReplacer("AS c", "AS C", "c.", "C.", "= c.id", "= c.id"), caseSensitive: true},
		{name: "case_insensitive_alias", orderBy: "c.id", rewriteSQL: strings.NewReplacer("AS c", "AS C"), wantProbe: true},
		{name: "unaliased_tables", orderBy: "c.id", rewriteSQL: strings.NewReplacer(" AS c", "", "c.", "customers.", " AS o", "", "o.", "orders."), wantProbe: true},
		{name: "shadowed_alias", ordinaryKeepsOrder: true, orderBy: "c.id", rewriteSQL: strings.NewReplacer("AS i", "AS o", "i.", "o.")},
		{name: "hidden_physical_name", ordinaryKeepsOrder: true, orderBy: "c.id", rewriteSQL: strings.NewReplacer("= c.id", "= customers.id")},
		{name: "fixed_prefix_desc", orderBy: "c.tenant_id ASC, c.id DESC", wantProbe: true},
		{name: "fixed_suffix", orderBy: "c.id, c.tenant_id DESC", wantProbe: true},
		{name: "two_varying_keys", orderBy: "c.tenant_id, c.id", customerKeyDir: "A", ordinaryKeepsOrder: true, wantHeuristicNoEarlyStop: true, rewriteSQL: strings.NewReplacer("c.tenant_id = 1001", "c.tenant_id IN (1001, 1002)")},
		{name: "two_varying_keys_mixed_direction", orderBy: "c.tenant_id, c.id", customerKeyDir: "D", rewriteSQL: strings.NewReplacer("c.tenant_id = 1001", "c.tenant_id IN (1001, 1002)")},
		{name: "two_varying_keys_missing_direction", orderBy: "c.tenant_id, c.id", wantUnsupportedOrder: true, rewriteSQL: strings.NewReplacer("c.tenant_id = 1001", "c.tenant_id IN (1001, 1002)")},
		{name: "multi_value_prefix_cannot_order_id", orderBy: "c.id", rewriteSQL: strings.NewReplacer("c.tenant_id = 1001", "c.tenant_id IN (1001, 1002)")},
		{name: "fixed_plus_expression", orderBy: "c.tenant_id, ABS(c.id)"},
		{name: "different_display_width", orderBy: "c.id", parentType: "int(10)", childType: "int(11)", wantProbe: true},
		{name: "zerofill_implies_unsigned", orderBy: "c.id", parentType: "int(10) zerofill", childType: "int unsigned", wantProbe: true},
		{name: "signedness_mismatch", ordinaryKeepsOrder: true, orderBy: "c.id", parentType: "int(10)", childType: "int(10) unsigned"},
		{name: "integer_family_mismatch", ordinaryKeepsOrder: true, orderBy: "c.id", parentType: "int(10)", childType: "bigint(10)"},
		{name: "two_unbound_parent_columns", orderBy: "c.id", multipleUnboundColumns: true, wantHeuristicNoEarlyStop: true},
		{name: "low_match_rate", orderBy: "c.id", rare: true, wantProbe: true},
		{name: "order_mismatch", orderBy: "c.email"},
		{name: "duplicate_correlation", ordinaryKeepsOrder: true, orderBy: "c.id", extraPredicate: "i.order_id = o.customer_id"},
		{name: "correlation_with_conflicting_literal", orderBy: "c.id", extraPredicate: "i.order_id = 1"},
		{name: "index_extensions_off", orderBy: "c.id", extensions: "off", wantProbe: true},
		{name: "index_extensions_unknown", orderBy: "c.id", extensions: "unknown", wantProbe: true},
		{name: "explicit_key_with_extensions_off", orderBy: "c.id", extensions: "off", explicitKey: true, wantProbe: true},
		{name: "disjoint_bound_tenant", orderBy: "c.id", disjoint: true, wantProbe: true},
		{name: "short_key_before_complete_key", orderBy: "c.id", shortKeyFirst: true, wantProbe: true},
		{name: "short_key_after_complete_key", orderBy: "c.id", shortKeyLast: true, wantProbe: true},
		{name: "legal_but_more_expensive", orderBy: "c.id", expensive: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tables := make(map[string]*db.TableInfo)
			for _, info := range indexmatrix.Infos(scenario) {
				tables[info.Meta.Name] = info
			}
			if tc.rare {
				items := tables["order_items"].Stats
				items.PageSamples = nil
				items.Histograms["sku_id"] = &db.Histogram{HistogramType: "singleton", DataType: "numeric",
					Buckets: []db.HistogramBucket{
						{LowerBound: int64(9001), UpperBound: int64(9001), Frequency: 2 / float64(items.TotalRows), DistinctCount: 1},
						{LowerBound: int64(9002), UpperBound: int64(9002), Frequency: 1, DistinctCount: 1},
					},
				}
			}
			if tc.disjoint {
				orders := tables["orders"].Stats
				tenant := orders.GetColumnStats("tenant_id")
				tenant.DistinctCount, tenant.MinValue, tenant.MaxValue = 1, int64(1002), int64(1002)
				orders.Histograms["tenant_id"] = &db.Histogram{SamplingRate: 1, HistogramType: "singleton", DataType: "numeric",
					Buckets: []db.HistogramBucket{{LowerBound: int64(1002), UpperBound: int64(1002), Frequency: 1, DistinctCount: 1}},
				}
				for _, page := range orders.PageSamples {
					for _, row := range page.Rows {
						row["tenant_id"] = int64(1002)
					}
				}
			}
			switch tc.extensions {
			case "off":
				tables["customers"].Stats.OptimizerSwitches = db.ParseOptimizerSwitch("use_index_extensions=off")
			case "unknown":
				tables["customers"].Stats.OptimizerSwitches = nil
			}
			sql := strings.Replace(scenario.SQL, "ORDER BY c.id", "ORDER BY "+tc.orderBy, 1)
			if tc.rewriteSQL != nil {
				sql = tc.rewriteSQL.Replace(sql)
			}
			if tc.parentType != "" {
				tables["customers"].GetColumn("tenant_id").ColumnType = tc.parentType
				tables["orders"].GetColumn("tenant_id").ColumnType = tc.childType
			}
			if tc.multipleUnboundColumns {
				sql = strings.Replace(sql, "o.tenant_id = c.tenant_id", "o.tenant_id = c.tier", 1)
			}
			if tc.extraPredicate != "" {
				sql = strings.Replace(sql, "i.sku_id = 9001", "i.sku_id = 9001 AND "+tc.extraPredicate, 1)
			}
			buildQuery := func(mode relation.CaseMode) *LogicalQuery {
				t.Helper()
				parsed, err := parser.ParseOneStmt(sql)
				require.NoError(t, err)
				stmt := parser.ConvertTiDBStmtToCustom(parsed)
				stmt.SetText(sql)
				root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).
					WithCanonicalizer(relation.MustCanonicalizer(int(mode))).
					WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
				require.NoError(t, err)
				query, err := BuildLogicalQuery(stmt, root)
				require.NoError(t, err)
				return query
			}
			mode := relation.CaseLower
			if tc.caseSensitive {
				mode = relation.CaseSensitive
			}
			query := buildQuery(mode)
			if tc.customerKeyDir != "" {
				full := true
				customers := tables["customers"]
				for i, idx := range customers.Indexes {
					if idx != nil && idx.Meta != nil && idx.Meta.Name == "existing_customer_tenant" {
						updated := idx.WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
							"tenant_id": {FullWidth: &full, Collation: tc.customerKeyDir, IndexType: "BTREE"},
						})
						customers.Indexes[i] = updated
						customers.Meta.Indexes.Set(updated.Meta.Name, updated.Meta)
						customers.Stats.Indexes[i] = updated.Stats
					}
				}
			}
			infos := keyedTableInfos(tables)
			backend := NewInternalWhatIfBackend(nil, infos)
			baseline := NewPhysicalDesign(infos)
			if tc.explicitKey {
				customers := baseline.Tables[logicalRelationKey(query.Tables[0])]
				for i, existing := range customers.ExistingIndexes {
					if existing.Name == "existing_customer_tenant" {
						stats := *existing.Statistics
						stats.PrefixCardinalities = []int64{stats.PrefixCardinalities[0], tables["customers"].GetTableRows()}
						index := db.NewVirtualIndex(existing.TableO, existing.Name, []string{"tenant_id", "id"}, &stats)
						index.Exist = true
						customers.ExistingIndexes[i] = index
					}
				}
			}
			if tc.shortKeyFirst || tc.shortKeyLast {
				items := baseline.Tables[logicalRelationKey(query.Subqueries[0].Query.Subqueries[0].Query.Tables[0])]
				full := items.ExistingIndexes[1]
				require.Equal(t, "existing_item_order_sku", full.Name)
				short, err := db.CreateVirtualIndex("order_items", []string{"order_id"}, nil, false)
				require.NoError(t, err)
				short.Exist = true
				short.Statistics.PrefixCardinalities = []int64{full.Statistics.PrefixCardinalities[0]}
				at := len(items.ExistingIndexes)
				if tc.shortKeyFirst {
					at = 0
				}
				items.ExistingIndexes = slices.Insert(items.ExistingIndexes, at, short)
			}
			candidate := baseline.Clone()
			orders := tables["orders"]
			index, err := orders.BuildVirtualIndex("orders", scenario.Keys[0].Columns, false)
			require.NoError(t, err)
			if tc.expensive {
				index.Statistics.PrefixCardinalities = []int64{1, 1, 1}
			}
			candidate.Tables[logicalRelationKey(query.Subqueries[0].Query.Tables[0])].AddedIndexes = []*db.VirtualIndex{index}
			if tc.multipleUnboundColumns {
				middle := query.Subqueries[0]
				lookup := backend.parameterizedExistenceLookup(middle, query.Tables[0], middle.Query.Tables[0],
					middle.Query.Subqueries[0].PredicateExpr, candidate, RecommendationOptimizeOptions(), existenceParentBindings(query.Tables[0]))
				require.NotNil(t, lookup, "multi-column unbound correlation builds a physical probe under heuristic tier")
				require.Equal(t, EvidenceHeuristic, lookup.tier, "individual column NDVs do not prove the joint parent cardinality for statistical early-stop")
			}
			if tc.wantUnsupportedOrder {
				for _, design := range []*PhysicalDesign{baseline, candidate} {
					plan, err := backend.Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
					require.NoError(t, err)
					require.False(t, plan.Valid, "%+v", plan)
					require.True(t, plan.UnsupportedScope)
					require.Contains(t, plan.Unsupported, missingIndexOrderEvidence)
				}
				return
			}
			estimate := func(design *PhysicalDesign) *QueryPlanEstimate {
				t.Helper()
				plan, err := backend.Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
				require.NoError(t, err)
				require.True(t, plan.Valid, "%+v", plan)
				return plan
			}
			before, after := estimate(baseline), estimate(candidate)
			if tc.name == "case_insensitive_alias" {
				strict, err := backend.Optimize(context.Background(), buildQuery(relation.CaseSensitive), candidate, RecommendationOptimizeOptions())
				require.NoError(t, err)
				require.NotEqual(t, parameterizedExistenceStrategy, strict.Root.Children[0].Details["strategy"], "cached plans must respect the alias case mode")
			}
			require.Equal(t, int64(50), before.OutputRows)
			require.Equal(t, before.OutputRows, after.OutputRows)
			wantOrder := []OrderKey{{Table: "customers", Column: "id", Direction: "ASC"}}
			if tc.orderBy == "c.tenant_id, c.id" {
				wantOrder = []OrderKey{
					{Table: "customers", Column: "tenant_id", Direction: "ASC"},
					{Table: "customers", Column: "id", Direction: "ASC"},
				}
			}
			if tc.ordinaryKeepsOrder {
				requireCorrelatedCustomerOrder(t, before, wantOrder...)
			} else if !tc.explicitKey {
				require.NotNil(t, findCorrelatedSubqueryTestPlanNode(before.Root, PlanSort))
			}
			if tc.wantHeuristicNoEarlyStop {
				// Multi-column varying correlation builds a physical FirstMatch
				// probe under EvidenceHeuristic without outer LIMIT early-stop.
				require.Equal(t, PlanLimit, after.Root.Operator)
				join := after.Root.Children[0]
				require.EqualValues(t, PlanFirstMatch, join.Operator)
				require.Equal(t, parameterizedExistenceStrategy, join.Details["strategy"])
				_, hasEarlyStop := planDetailInt64(after.Root.Details, "processed_outer_bindings")
				require.False(t, hasEarlyStop, "EvidenceHeuristic must never apply outer LIMIT early-stop")
				require.NotContains(t, after.Warnings, parameterizedExistenceWarning)
				require.Equal(t, join.TotalCost, after.TotalCost)
				require.Equal(t, join.RowsExamined, after.RowsExamined)
				require.Less(t, after.TotalCost, before.TotalCost)
				return
			}
			if !tc.wantProbe {
				if tc.ordinaryKeepsOrder {
					requireCorrelatedCustomerOrder(t, after, wantOrder...)
				} else if tc.expensive {
					// The ordered middle driver supplies customer IDs directly to a
					// unique customer lookup; no filesort is needed on the result.
					join := after.Root.Children[0]
					require.EqualValues(t, PlanNestedLoopJoin, join.Operator)
					require.EqualValues(t, PlanLooseScan, join.Children[0].Operator)
					require.Equal(t, "PRIMARY", join.Children[1].Details["index_used"])
					require.Equal(t, OrderKey{Table: VirtualRelationKey(query.Tables[0].Node), Column: "id", Direction: "ASC"}, after.Root.Properties.Ordering[0])
				} else {
					require.NotNil(t, findCorrelatedSubqueryTestPlanNode(after.Root, PlanSort))
				}
				require.NotEqual(t, parameterizedExistenceStrategy, after.Root.Children[0].Details["strategy"])
				if tc.name == "order_mismatch" {
					// Parameterized outer-driven probing remains eligible even
					// when ORDER BY c.email requires a blocking filesort, but
					// LIMIT above the sort cannot early-stop the probe.
					sort := after.Root.Children[0]
					require.Equal(t, PlanSort, sort.Operator)
					driver := sort.Children[0]
					require.EqualValues(t, PlanFirstMatch, driver.Operator)
					require.Equal(t, parameterizedExistenceStrategy, driver.Details["strategy"])
					require.Equal(t, int64(1000), driver.Details["executions"])
					require.True(t, slices.ContainsFunc(driver.UsedIndexes, func(ref IndexRef) bool { return ref.Name == index.Name }))
					require.Less(t, after.TotalCost, before.TotalCost)
					rowWidth := sortRowSizeBytes(tables["customers"])
					require.InDelta(t, driver.TotalCost+estimateSortCostForOptions(NewCostContext(nil), planCostRows(driver), rowWidth, RecommendationOptimizeOptions()), after.TotalCost, 1e-8)
					require.Equal(t, driver.RowsExamined, after.RowsExamined, "LIMIT above the blocking sort cannot discount its input")
				}
				if tc.expensive {
					options := RecommendationOptimizeOptions()
					_, paths, err := backend.optimizeSingleTable(context.Background(), query, candidate, options)
					require.NoError(t, err)
					alternative := *after
					limit := *after.Root
					limit.TotalCost = math.MaxFloat64
					alternative.Root = &limit
					backend.compareParameterizedExistence(query, candidate, options, paths, &alternative)
					require.Equal(t, parameterizedExistenceStrategy, alternative.Root.Children[0].Details["strategy"],
						"a complete lookup must be eligible before comparing costs")
					require.Greater(t, alternative.TotalCost, after.TotalCost)
					require.Equal(t, after.OutputRows, alternative.OutputRows)
				}
				return
			}

			require.Nil(t, findCorrelatedSubqueryTestPlanNode(after.Root, PlanSort), "%s", after.Root)
			require.Less(t, after.TotalCost, before.TotalCost)
			require.Less(t, after.RowsExamined, before.RowsExamined)
			join := after.Root.Children[0]
			if tc.name == "fixed_prefix_desc" {
				require.Equal(t, []OrderKey{{Table: "customers", Column: "tenant_id", Direction: "ASC"}, {Table: "customers", Column: "id", Direction: "DESC"}}, join.Properties.Ordering)
			}
			require.EqualValues(t, PlanFirstMatch, join.Operator)
			require.Equal(t, parameterizedExistenceStrategy, join.Details["strategy"])
			if tc.extensions != "" && !tc.explicitKey {
				require.Equal(t, "PRIMARY", join.Children[0].Details["index_used"],
					"uncaptured or disabled index extensions must not establish tenant-index ordering")
			} else {
				require.Equal(t, "existing_customer_tenant", join.Children[0].Details["index_used"])
			}
			if tc.extensions == "off" && !tc.explicitKey {
				tables["customers"].Stats.OptimizerSwitches = db.ParseOptimizerSwitch("use_index_extensions=on")
				enabled := estimate(candidate)
				require.Equal(t, "existing_customer_tenant", enabled.Root.Children[0].Children[0].Details["index_used"],
					"the plan cache must distinguish the captured optimizer switch")
			}
			if tc.name == "ordered" {
				options := RecommendationOptimizeOptions()
				_, paths, err := backend.optimizeSingleTable(context.Background(), query, candidate, options)
				require.NoError(t, err)
				t.Run("global_means_do_not_establish_the_supplier_fanout", func(t *testing.T) {
					detail := query.Subqueries[0].Query.Subqueries[0]
					table := detail.Query.Tables[0]
					choose := func(design *PhysicalDesign) (*PlanNode, bool) {
						lookup, _, _, unconditioned := backend.chooseParameterizedLookup(table, detail.Correlations, nil,
							design, &PlanNode{}, options, 0, nil)
						require.Equal(t, string(AccessMethodIndexRef), lookup.Details["access_method"])
						return lookup, unconditioned
					}
					full, unconditioned := choose(baseline)
					require.True(t, unconditioned)
					require.Equal(t, 2, full.Details["matched_prefix"])

					short := baseline.Clone()
					itemDesign := short.Tables[logicalRelationKey(table)]
					itemDesign.ExistingIndexes = slices.DeleteFunc(itemDesign.ExistingIndexes,
						func(index *db.VirtualIndex) bool { return index.Name == "existing_item_order_sku" })
					index, err := tables["order_items"].BuildVirtualIndex("order_items", []string{"order_id"}, false)
					require.NoError(t, err)
					itemDesign.AddedIndexes = []*db.VirtualIndex{index}
					leading, unconditioned := choose(short)
					require.True(t, unconditioned, "the global mean for a single bound key is also independent of ancestor filtering")
					require.Equal(t, 1, leading.Details["statistics_prefix"])
					require.Equal(t, 2, full.Details["statistics_prefix"])
					require.Equal(t, 1, leading.Details["matched_prefix"])
				})
				for _, malformed := range []*PlanNode{nil, {Operator: PlanLimit}, {Operator: PlanLimit, Children: []*PlanNode{nil}},
					{Operator: PlanLimit, Children: []*PlanNode{join, join}}} {
					untouched := &QueryPlanEstimate{Root: malformed}
					backend.compareParameterizedExistence(query, candidate, options, paths, untouched)
					require.Equal(t, malformed, untouched.Root)
				}
				t.Run("third_probe_keeps_its_immediate_supplier", func(t *testing.T) {
					sql = strings.Replace(sql, "i.sku_id = 9001", "i.sku_id = 9001 AND EXISTS ("+
						"SELECT 1 FROM order_items AS j WHERE j.order_id = i.order_id AND j.sku_id = 9001)", 1)
					three := buildQuery(mode)
					probe := backend.buildExistenceProbe(three.Subqueries[0], three.Tables[0], candidate, options, 3)
					require.NotNil(t, probe)
					require.NotNil(t, probe.child)
					require.NotNil(t, probe.child.child)
					require.Equal(t, []string{"i.order_id"}, probe.child.child.lookup.Properties.ParameterizedBy)
					require.Nil(t, backend.buildExistenceProbe(three.Subqueries[0], three.Tables[0], candidate, options, 2))
				})

			}
			probe := join.Children[1]
			require.EqualValues(t, PlanFirstMatch, probe.Operator)
			require.EqualValues(t, PlanParameterizedLookup, probe.Children[0].Operator)
			require.Equal(t, index.Name, probe.Children[0].Details["index_used"])
			require.Equal(t, 3, probe.Children[0].Details["matched_prefix"])
			require.EqualValues(t, PlanParameterizedLookup, probe.Children[1].Operator)
			require.Equal(t, "existing_item_order_sku", probe.Children[1].Details["index_used"])
			require.Equal(t, 2, probe.Children[1].Details["matched_prefix"])
			canonical := query.Tables[0].Node.Canonicalizer()
			parameters := func(node *PlanNode) []string {
				keys := slices.Clone(node.Properties.ParameterizedBy)
				for i, key := range keys {
					keys[i] = canonical.Identifier(key)
				}
				return keys
			}
			outerAlias := canonical.Identifier(query.Tables[0].Alias)
			orderAlias := canonical.Identifier(query.Subqueries[0].Query.Tables[0].Alias)
			require.Equal(t, []string{outerAlias + ".id", outerAlias + ".tenant_id"}, parameters(probe.Children[0]))
			require.Equal(t, []string{orderAlias + ".id"}, parameters(probe.Children[1]))
			require.Equal(t, int64(1000), join.Details["executions"])
			bindings, ok := planDetailInt64(after.Root.Details, "processed_outer_bindings")
			require.True(t, ok)
			if tc.rare || tc.disjoint {
				require.Equal(t, int64(1000), bindings)
				require.Equal(t, join.RowsExamined, after.RowsExamined)
				require.Equal(t, join.TotalCost, after.TotalCost)
			} else {
				require.Greater(t, bindings, int64(50))
				require.Less(t, bindings, int64(1000))
				require.Greater(t, after.RowsExamined, after.OutputRows*3, "each returned row can require several customer probes")
				require.Less(t, after.RowsExamined, join.RowsExamined)
				require.Less(t, after.TotalCost, join.TotalCost)
			}
			t.Logf("model cost %.2f -> %.2f, examined %d -> %d, candidate work before LIMIT %d",
				before.TotalCost, after.TotalCost, before.RowsExamined, after.RowsExamined, join.RowsExamined)
		})
	}
}

func TestExistenceWorkDemand(t *testing.T) {
	path := &AccessPathEstimate{OutputRows: 1000, RowsExamined: 2000, StartupCost: 10, RunCost: 100, TotalCost: 110}
	probe := &existenceProbe{hit: 0.25, cost: 2, rowsRead: 3}
	first := costExistencePrefix(path, probe, limitRequiredRows(50, 0))
	second := costExistencePrefix(path, probe, limitRequiredRows(50, 100))
	full := costExistencePrefix(path, probe, limitRequiredRows(50, math.MaxInt64))
	require.Equal(t, existencePrefixWork{bindings: 200, total: 430, examined: 1000}, first)
	require.Equal(t, existencePrefixWork{bindings: 600, total: 1270, examined: 3000}, second)
	require.Equal(t, existencePrefixWork{bindings: 1000, total: 2110, examined: 5000}, full)
	probe.hit = 0
	require.Equal(t, full, costExistencePrefix(path, probe, 50))

	population := existenceLookupPopulation{mean: 2, coverage: 1}
	for _, childHit := range []float64{0, 0.5, 1} {
		hit, attempts := population.firstMatch(childHit)
		require.InDelta(t, 1-math.Exp(-2*childHit), hit, 1e-12)
		if childHit == 0 {
			require.Equal(t, 2.0, attempts)
		} else {
			require.InDelta(t, hit/childHit, attempts, 1e-12)
		}
	}
}

// The ordinary correlated executor filters bindings without reordering them.
// A constant tenant leaves the implicit clustered id as the first varying key.
func requireCorrelatedCustomerOrder(t *testing.T, plan *QueryPlanEstimate, want ...OrderKey) {
	t.Helper()
	if len(want) == 0 {
		want = []OrderKey{{Table: "customers", Column: "id", Direction: "ASC"}}
	}
	require.Nil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanSort))
	require.Equal(t, PlanLimit, plan.Root.Operator)
	outer := plan.Root.Children[0]
	require.EqualValues(t, PlanCorrelatedSubquery, outer.Operator)
	scan := outer.Children[0]
	require.Equal(t, PlanIndexScan, scan.Operator)
	require.Equal(t, "existing_customer_tenant", scan.Details["index_used"])
	require.Equal(t, want, scan.Properties.Ordering)
	require.Equal(t, want, outer.Properties.Ordering)
	require.Equal(t, want, plan.Root.Properties.Ordering)
}

func TestParameterizedExistsNormalizesModifiersSiblingsAndDepthBudget(t *testing.T) {
	scenario := indexmatrix.Select(t, "SQ09-B", false)[0]
	tables := make(map[string]*db.TableInfo)
	for _, info := range indexmatrix.Infos(scenario) {
		tables[info.Meta.Name] = info
	}
	infos := keyedTableInfos(tables)
	orderKey, err := tables["orders"].BuildVirtualIndex("orders", scenario.Keys[0].Columns, false)
	require.NoError(t, err)

	optimizeSQL := func(t *testing.T, sql string, opts OptimizeOptions) *QueryPlanEstimate {
		t.Helper()
		parsed, err := parser.ParseOneStmt(sql)
		require.NoError(t, err)
		stmt := parser.ConvertTiDBStmtToCustom(parsed)
		stmt.SetText(sql)
		root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).
			WithCanonicalizer(relation.MustCanonicalizer(int(relation.CaseLower))).
			WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
		require.NoError(t, err)
		query, err := BuildLogicalQuery(stmt, root)
		require.NoError(t, err)
		design := NewPhysicalDesign(infos)
		design.Tables[logicalRelationKey(query.Subqueries[0].Query.Tables[0])].AddedIndexes = []*db.VirtualIndex{orderKey}
		opts.PlanConstraints = BuildPlanConstraints(root)
		plan, err := NewInternalWhatIfBackend(nil, infos).Optimize(context.Background(), query, design, opts)
		require.NoError(t, err)
		return plan
	}

	opts := RecommendationOptimizeOptions()
	baseline := optimizeSQL(t, scenario.SQL, opts)
	require.True(t, baseline.Valid)
	require.Equal(t, parameterizedExistenceStrategy, baseline.Root.Children[0].Details["strategy"])

	t.Run("equivalent EXISTS modifiers and idempotent duplicate conjunct keep same probe", func(t *testing.T) {
		for _, tc := range []struct {
			name, oldPart, newPart string
		}{
			{
				"duplicate EXISTS with new alias",
				"AND i.sku_id = 9001\n      )",
				"AND i.sku_id = 9001\n      )\n      AND EXISTS (\n        SELECT 1\n        FROM order_items AS i2\n        WHERE i2.order_id = o.id\n          AND i2.sku_id = 9001\n      )",
			},
			{
				"leaf ORDER BY without LIMIT",
				"AND i.sku_id = 9001",
				"AND i.sku_id = 9001 ORDER BY i.order_id",
			},
			{
				"leaf SELECT DISTINCT",
				"SELECT 1\n        FROM order_items AS i",
				"SELECT DISTINCT 1\n        FROM order_items AS i",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sql := strings.Replace(scenario.SQL, tc.oldPart, tc.newPart, 1)
				require.NotEqual(t, scenario.SQL, sql, "replacement must modify SQL")
				got := optimizeSQL(t, sql, opts)
				require.True(t, got.Valid, "unsupported=%v", got.Unsupported)
				require.Equal(t, parameterizedExistenceStrategy, got.Root.Children[0].Details["strategy"])
				require.Equal(t, baseline.OutputRows, got.OutputRows)
				require.InDelta(t, baseline.TotalCost, got.TotalCost, 1e-6)
			})
		}
	})

	t.Run("non-zero OFFSET inside EXISTS preserves semantic barrier", func(t *testing.T) {
		sql := strings.Replace(scenario.SQL, "AND i.sku_id = 9001", "AND i.sku_id = 9001 ORDER BY i.order_id LIMIT 1 OFFSET 1", 1)
		got := optimizeSQL(t, sql, opts)
		require.False(t, got.Valid)
		require.True(t, got.UnsupportedScope)
	})

	t.Run("distinct sibling EXISTS predicates are verified independently", func(t *testing.T) {
		sqlBoth := strings.Replace(scenario.SQL,
			"AND i.sku_id = 9001\n      )",
			"AND i.sku_id = 9001\n      )\n      AND EXISTS (\n        SELECT 1\n        FROM order_items AS i2\n        WHERE i2.order_id = o.id\n          AND i2.sku_id = 9002\n      )", 1)
		require.NotEqual(t, scenario.SQL, sqlBoth)
		both := optimizeSQL(t, sqlBoth, opts)
		require.True(t, both.Valid)
		require.Equal(t, parameterizedExistenceStrategy, both.Root.Children[0].Details["strategy"])
		require.Greater(t, both.TotalCost, baseline.TotalCost, "verifying a distinct second sibling adds work and lowers hit probability")

		sqlDisj := strings.Replace(scenario.SQL,
			"AND i.sku_id = 9001\n      )",
			"AND i.sku_id = 9001\n      )\n      AND EXISTS (\n        SELECT 1\n        FROM order_items AS i2\n        WHERE i2.order_id = o.id\n          AND (i2.sku_id = 9002 OR i2.sku_id = 9003)\n      )", 1)
		require.NotEqual(t, scenario.SQL, sqlDisj)
		disj := optimizeSQL(t, sqlDisj, opts)
		require.True(t, disj.Valid)
		require.NotEqual(t, parameterizedExistenceStrategy, disj.Root.Children[0].Details["strategy"])
	})

	t.Run("depth budget distinguishes depth 5 from depth 6 truncation and records incomplete search", func(t *testing.T) {
		buildChainSQL := func(depth int) string {
			var b strings.Builder
			b.WriteString("SELECT p0.id FROM users p0 WHERE p0.age = 2")
			for i := 1; i <= depth; i++ {
				b.WriteString(" AND EXISTS (SELECT 1 FROM users p")
				b.WriteString(strings.Repeat("x", i))
				b.WriteString(" WHERE p")
				b.WriteString(strings.Repeat("x", i))
				b.WriteString(".city = ")
				if i == 1 {
					b.WriteString("p0")
				} else {
					b.WriteString("p")
					b.WriteString(strings.Repeat("x", i-1))
				}
				b.WriteString(".id AND p")
				b.WriteString(strings.Repeat("x", i))
				b.WriteString(".age = 2")
			}
			for i := 1; i <= depth; i++ {
				b.WriteString(")")
			}
			b.WriteString(" ORDER BY p0.id LIMIT 10")
			return b.String()
		}
		backend, _, _, _ := looseScanFixture(t, "", "d.age = 2", 500, false)
		info := backend.TableInfos[tableKey("users")]
		info.GetColumn("id").PrimaryKey = true
		fullWidth := true
		pkIdx := readOrderTestIndex(t, "PRIMARY", []string{"id"}, []string{"A"}, []*bool{&fullWidth}, "BTREE")
		pkIdx.Meta.Columns[0].IsPrimary = true
		pkIdx.Meta.Columns[0].IsUnique = true
		pkIdx.Stats = &db.IndexStats{IsPrimary: true, IsUnique: true, Cardinality: 1000, PrefixCardinalities: []int64{1000}}
		info.Indexes = append(info.Indexes, pkIdx)
		info.Stats.Columns = []*db.ColumnStats{
			{Name: "id", DistinctCount: 1000},
			{Name: "city", DistinctCount: 500},
			{Name: "age", DistinctCount: 2},
		}
		info.Stats.InitColumnsMap()
		design := NewPhysicalDesign(backend.TableInfos)
		design.Tables[tableKey("users")].AddedIndexes = []*db.VirtualIndex{
			db.NewVirtualIndex("users", "detail_key", []string{"city", "age"}, &db.IndexStats{
				Cardinality: 550, PrefixCardinalities: []int64{100, 550}, KeyLength: 8,
			}),
			db.NewVirtualIndex("users", "idx_age_id", []string{"age", "id"}, &db.IndexStats{
				Cardinality: 1000, PrefixCardinalities: []int64{2, 1000}, KeyLength: 8,
			}),
		}

		runChain := func(depth int, budget int) *QueryPlanEstimate {
			sql := buildChainSQL(depth)
			stmt := testParseSQLToNode(t, sql)
			stmt.SetText(sql)
			root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase("test").WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
			require.NoError(t, err)
			q, err := BuildLogicalQuery(stmt, root)
			require.NoError(t, err)
			o := RecommendationOptimizeOptions()
			o.MaxExistenceProbeDepth = budget
			o.PlanConstraints = BuildPlanConstraints(root)
			plan, err := backend.Optimize(context.Background(), q, design, o)
			require.NoError(t, err)
			require.True(t, plan.Valid)
			return plan
		}

		depth5 := runChain(5, 0)
		require.Equal(t, parameterizedExistenceStrategy, depth5.Root.Children[0].Details["strategy"])
		require.False(t, depth5.SearchTruncated)
		require.NotContains(t, depth5.Warnings, existenceProbeDepthTruncatedWarning)

		depth6Default := runChain(6, 0)
		require.NotEqual(t, parameterizedExistenceStrategy, depth6Default.Root.Children[0].Details["strategy"])
		require.True(t, depth6Default.SearchTruncated)
		require.Contains(t, depth6Default.Warnings, existenceProbeDepthTruncatedWarning)

		depth6HigherBudget := runChain(6, 6)
		require.Equal(t, parameterizedExistenceStrategy, depth6HigherBudget.Root.Children[0].Details["strategy"])
		require.False(t, depth6HigherBudget.SearchTruncated)
		require.NotContains(t, depth6HigherBudget.Warnings, existenceProbeDepthTruncatedWarning)
	})
}

func TestParameterizedExistsGeneralizesBeyondSingleTableOrderLimit(t *testing.T) {
	scenario := indexmatrix.Select(t, "SQ09-B", false)[0]
	tables := make(map[string]*db.TableInfo)
	for _, info := range indexmatrix.Infos(scenario) {
		tables[info.Meta.Name] = info
	}
	// Add a unique email index on customers so selective outer point lookups hit 1 row.
	fullWidth := true
	emailInfo := readOrderTestIndex(t, "uk_customer_email", []string{"email"}, []string{"A"}, []*bool{&fullWidth}, "BTREE")
	emailInfo.Meta.Table = "customers"
	emailInfo.Meta.Columns[0].IsUnique = true
	emailInfo.Stats = &db.IndexStats{
		Name:                "uk_customer_email",
		IsUnique:            true,
		Cardinality:         tables["customers"].GetTableRows(),
		PrefixCardinalities: []int64{tables["customers"].GetTableRows()},
		LeafPages:           32,
	}
	tables["customers"].Indexes = append(tables["customers"].Indexes, emailInfo)
	infos := keyedTableInfos(tables)
	orderKey, err := tables["orders"].BuildVirtualIndex("orders", []string{"customer_id", "status"}, false)
	require.NoError(t, err)

	parseAndOptimize := func(t *testing.T, sql string, withOrderKey bool) *QueryPlanEstimate {
		t.Helper()
		parsed, err := parser.ParseOneStmt(sql)
		require.NoError(t, err)
		stmt := parser.ConvertTiDBStmtToCustom(parsed)
		stmt.SetText(sql)
		root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).
			WithCanonicalizer(relation.MustCanonicalizer(int(relation.CaseLower))).
			WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
		require.NoError(t, err)
		query, err := BuildLogicalQuery(stmt, root)
		require.NoError(t, err)
		design := NewPhysicalDesign(infos)
		if withOrderKey {
			design.Tables[logicalRelationKey(query.Subqueries[0].Query.Tables[0])].AddedIndexes = []*db.VirtualIndex{orderKey}
		}
		opts := RecommendationOptimizeOptions()
		opts.PlanConstraints = BuildPlanConstraints(root)
		plan, err := NewInternalWhatIfBackend(nil, infos).Optimize(context.Background(), query, design, opts)
		require.NoError(t, err)
		require.True(t, plan.Valid, "unsupported=%v", plan.Unsupported)
		return plan
	}

	t.Run("selective outer point lookup without LIMIT or ORDER BY uses cascading parameterized EXISTS", func(t *testing.T) {
		const sql = `SELECT c.id FROM customers c
			WHERE c.email = 'u1@example.com'
			  AND EXISTS (
				SELECT 1 FROM orders o
				WHERE o.customer_id = c.id AND o.status = 'PAID'
				  AND EXISTS (SELECT 1 FROM order_items i WHERE i.order_id = o.id AND i.sku_id = 9001)
			  )`
		before := parseAndOptimize(t, sql, false)
		after := parseAndOptimize(t, sql, true)
		require.Equal(t, before.OutputRows, after.OutputRows)
		require.EqualValues(t, PlanFirstMatch, after.Root.Operator)
		require.Equal(t, parameterizedExistenceStrategy, after.Root.Details["strategy"])
		require.Less(t, after.TotalCost, before.TotalCost)
		require.Less(t, after.RowsExamined, before.RowsExamined)
		require.NotContains(t, after.Warnings, parameterizedExistenceWarning, "full outer evaluation without LIMIT must not emit ordered prefix warning")
		probe := after.Root.Children[1]
		require.EqualValues(t, PlanFirstMatch, probe.Operator)
		require.Equal(t, orderKey.Name, probe.Children[0].Details["index_used"])
		require.Equal(t, "existing_item_order_sku", probe.Children[1].Details["index_used"])
	})

	t.Run("LIMIT without ORDER BY still uses parameterized EXISTS with prefix early-stop", func(t *testing.T) {
		const sql = `SELECT c.id FROM customers c
			WHERE c.tenant_id = 1001
			  AND EXISTS (
				SELECT 1 FROM orders o
				WHERE o.customer_id = c.id AND o.status = 'PAID'
				  AND EXISTS (SELECT 1 FROM order_items i WHERE i.order_id = o.id AND i.sku_id = 9001)
			  )
			LIMIT 50`
		before := parseAndOptimize(t, sql, false)
		after := parseAndOptimize(t, sql, true)
		require.Equal(t, before.OutputRows, after.OutputRows)
		require.Equal(t, PlanLimit, after.Root.Operator)
		require.EqualValues(t, PlanFirstMatch, after.Root.Children[0].Operator)
		require.Equal(t, parameterizedExistenceStrategy, after.Root.Children[0].Details["strategy"])
		bindings, ok := planDetailInt64(after.Root.Details, "processed_outer_bindings")
		require.True(t, ok)
		require.Greater(t, bindings, int64(50))
		require.Less(t, bindings, int64(1000))
		require.Less(t, after.TotalCost, before.TotalCost)
	})

	t.Run("multi-table outer JOIN uses parameterized EXISTS without illegal LIMIT early-stop", func(t *testing.T) {
		const sql = `SELECT c.id FROM customers c JOIN customers c2 ON c2.id = c.id
			WHERE c.email = 'u1@example.com'
			  AND EXISTS (
				SELECT 1 FROM orders o
				WHERE o.customer_id = c.id AND o.status = 'PAID'
				  AND EXISTS (SELECT 1 FROM order_items i WHERE i.order_id = o.id AND i.sku_id = 9001)
			  )`
		before := parseAndOptimize(t, sql, false)
		after := parseAndOptimize(t, sql, true)
		require.Equal(t, before.OutputRows, after.OutputRows)
		require.EqualValues(t, PlanFirstMatch, after.Root.Operator)
		require.Equal(t, parameterizedExistenceStrategy, after.Root.Details["strategy"])
		require.Less(t, after.TotalCost, before.TotalCost)

		// Counterexample: correlations referencing two distinct outer tables cannot
		// bind a single parent table and must fall back safely.
		const multiParentSQL = `SELECT c.id FROM customers c JOIN customers c2 ON c2.id = c.id
			WHERE c.email = 'u1@example.com'
			  AND EXISTS (
				SELECT 1 FROM orders o
				WHERE o.customer_id = c.id AND o.tenant_id = c2.tenant_id AND o.status = 'PAID'
				  AND EXISTS (SELECT 1 FROM order_items i WHERE i.order_id = o.id AND i.sku_id = 9001)
			  )`
		fallback := parseAndOptimize(t, multiParentSQL, true)
		require.NotEqual(t, parameterizedExistenceStrategy, fallback.Root.Details["strategy"])
	})
}

func TestParameterizedExistsLimitEarlyStopGate(t *testing.T) {
	makeGateSchema := func(includeUnknownOrderIdx bool) map[string]*db.TableInfo {
		cInfo := makeTypedSemijoinTableInfo("customers", 10000,
			[]*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
				{Name: "rank_col", NameL: "rank_col", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
			},
			[]*db.ColumnStats{
				{Name: "id", DistinctCount: 10000},
				{Name: "rank_col", DistinctCount: 10000},
			},
		)
		cInfo.Stats.Histograms = map[string]*db.Histogram{
			"id": {
				ColumnName: "id",
				Buckets:    []db.HistogramBucket{{BucketNumber: 1, LowerBound: int64(1), UpperBound: int64(10000), Frequency: 1.0, DistinctCount: 10000}},
			},
		}
		if includeUnknownOrderIdx {
			full := true
			uMeta := &db.TableIndexMeta{
				Name: "idx_rank_unknown", Table: "customers",
				Columns: []*db.IndexColMeta{
					{IndexName: "idx_rank_unknown", ColumnName: "rank_col", ColumnNameL: "rank_col", SeqInIndex: 1, Cardinality: 1000},
					{IndexName: "idx_rank_unknown", ColumnName: "id", ColumnNameL: "id", SeqInIndex: 2, Cardinality: 10000},
				},
			}
			uStats := &db.IndexStats{
				Name: "idx_rank_unknown", Cardinality: 10000, PrefixCardinalities: []int64{1000, 10000},
				Columns: []*db.IndexColumn{
					{Name: "rank_col", NameL: "rank_col", Position: 1},
					{Name: "id", NameL: "id", Position: 2},
				},
				IndexPages: 20, LeafPages: 18, TreeHeight: 2, KeyLength: 12,
			}
			uIdx := (&db.TableIndexInfo{Meta: uMeta, Stats: uStats}).WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
				"rank_col": {FullWidth: &full, Collation: "", IndexType: "BTREE"},
				"id":       {FullWidth: &full, Collation: "", IndexType: "BTREE"},
			})
			cInfo.Meta.Indexes.Set("idx_rank_unknown", uIdx.Meta)
			cInfo.Indexes = append(cInfo.Indexes, uIdx)
			cInfo.Stats.Indexes = append(cInfo.Stats.Indexes, uStats)
			cInfo.FirstColIndexes["rank_col"] = append(cInfo.FirstColIndexes["rank_col"], uIdx)
			cInfo.ColIndexes["rank_col"] = append(cInfo.ColIndexes["rank_col"], uIdx)
		}
		oInfo := makeTypedSemijoinTableInfo("orders", 100000,
			[]*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
				{Name: "customer_id", NameL: "customer_id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
				{Name: "status", NameL: "status", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
				{Name: "amount", NameL: "amount", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
			},
			[]*db.ColumnStats{
				{Name: "id", DistinctCount: 100000},
				{Name: "customer_id", DistinctCount: 10000},
				{Name: "status", DistinctCount: 20},
				{Name: "amount", DistinctCount: 1000},
			},
		)
		oInfo.Stats.Histograms = map[string]*db.Histogram{
			"customer_id": {
				ColumnName: "customer_id",
				Buckets:    []db.HistogramBucket{{BucketNumber: 1, LowerBound: int64(1), UpperBound: int64(10000), Frequency: 1.0, DistinctCount: 10000}},
			},
		}
		sampleRows := make([]map[string]any, 200)
		for i := range sampleRows {
			st := int64(2 + (i % 19))
			if i == 0 {
				st = 1
			}
			sampleRows[i] = map[string]any{"status": st, "customer_id": int64(1 + i*50)}
		}
		oInfo.Stats.PageSamples = []*db.PageSample{{Rows: sampleRows}}
		return map[string]*db.TableInfo{"customers": cInfo, "orders": oInfo}
	}

	t.Run("supported_ASC_and_DESC_early_stop_vs_blocking_sort_vs_calc_found_rows", func(t *testing.T) {
		runSQL := func(sql string) *QueryPlanEstimate {
			infos := makeGateSchema(false)
			q, keyed := buildSemijoinTestQuery(t, sql, infos)
			backend := NewInternalWhatIfBackend(nil, keyed)
			design := NewPhysicalDesign(keyed)
			addSemijoinTestCandidateIndex(t, design, keyed, "orders", []string{"customer_id", "status"})
			plan, err := backend.Optimize(context.Background(), q, design, RecommendationOptimizeOptions())
			require.NoError(t, err)
			require.True(t, plan.Valid)
			return plan
		}

		ascPlan := runSQL("SELECT c.id FROM customers c WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 1) ORDER BY c.id ASC LIMIT 10")
		descPlan := runSQL("SELECT c.id FROM customers c WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 1) ORDER BY c.id DESC LIMIT 10")
		blockingSortPlan := runSQL("SELECT c.id FROM customers c WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 1) ORDER BY c.rank_col ASC LIMIT 10")
		calcFoundPlan := runSQL("SELECT SQL_CALC_FOUND_ROWS c.id FROM customers c WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 1) ORDER BY c.id ASC LIMIT 10")

		ascLimit := findCorrelatedSubqueryTestPlanNode(ascPlan.Root, PlanLimit)
		descLimit := findCorrelatedSubqueryTestPlanNode(descPlan.Root, PlanLimit)
		require.NotNil(t, ascLimit)
		require.NotNil(t, descLimit)
		ascBindings, ok := ascLimit.Details["processed_outer_bindings"].(int64)
		require.True(t, ok, "ASC supported order should record processed_outer_bindings")
		require.Less(t, ascBindings, int64(10000), "ASC should early-stop before scanning all 10000 keys")
		descBindings, ok := descLimit.Details["processed_outer_bindings"].(int64)
		require.True(t, ok, "DESC supported order should record processed_outer_bindings")
		require.Less(t, descBindings, int64(10000), "DESC should early-stop before scanning all 10000 keys")
		require.Contains(t, ascPlan.Warnings, parameterizedExistenceWarning)

		require.NotNil(t, findCorrelatedSubqueryTestPlanNode(blockingSortPlan.Root, PlanSort))
		require.Greater(t, blockingSortPlan.TotalCost, ascPlan.TotalCost*5.0)
		require.NotContains(t, blockingSortPlan.Warnings, parameterizedExistenceWarning)

		require.Greater(t, calcFoundPlan.TotalCost, ascPlan.TotalCost*5.0)
		require.NotContains(t, calcFoundPlan.Warnings, parameterizedExistenceWarning)
	})

	t.Run("heuristic_tier_range_forbids_early_stop", func(t *testing.T) {
		infos := makeGateSchema(false)
		q, keyed := buildSemijoinTestQuery(t,
			"SELECT c.id FROM customers c WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.amount >= 900) ORDER BY c.id ASC LIMIT 10",
			infos)
		backend := NewInternalWhatIfBackend(nil, keyed)
		design := NewPhysicalDesign(keyed)
		addSemijoinTestCandidateIndex(t, design, keyed, "orders", []string{"customer_id", "amount"})
		plan, err := backend.Optimize(context.Background(), q, design, RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.True(t, plan.Valid)
		require.NotContains(t, plan.Warnings, parameterizedExistenceWarning)
		if limitNode := findCorrelatedSubqueryTestPlanNode(plan.Root, PlanLimit); limitNode != nil {
			_, hasEarly := limitNode.Details["processed_outer_bindings"]
			require.False(t, hasEarly, "EvidenceHeuristic range probe must not early-stop outer LIMIT")
		}
	})

	t.Run("orderUnknown_index_returns_UnsupportedScope_missingIndexOrderEvidence", func(t *testing.T) {
		infos := makeGateSchema(true)
		q, keyed := buildSemijoinTestQuery(t,
			"SELECT c.id FROM customers c FORCE INDEX (idx_rank_unknown) WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 1) ORDER BY c.rank_col ASC, c.id ASC LIMIT 10",
			infos)
		backend := NewInternalWhatIfBackend(nil, keyed)
		design := NewPhysicalDesign(keyed)
		addSemijoinTestCandidateIndex(t, design, keyed, "orders", []string{"customer_id", "status"})
		opts := RecommendationOptimizeOptions()
		opts.PlanConstraints = BuildPlanConstraints(q.Root)
		plan, err := backend.Optimize(context.Background(), q, design, opts)
		require.NoError(t, err)
		require.True(t, plan.UnsupportedScope, "potential cheaper orderUnknown path must return UnsupportedScope")
		require.Contains(t, plan.Unsupported, missingIndexOrderEvidence)
	})
}

func TestOuterLeftJoinAndNotExistsExcludeReverseSemijoinDrivers(t *testing.T) {
	t.Run("multi_table_outer_LEFT_JOIN_never_uses_reverse_weedout_or_loosescan", func(t *testing.T) {
		cInfo := makeTypedSemijoinTableInfo("customers", 1000,
			[]*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
				{Name: "tier", NameL: "tier", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
			},
			[]*db.ColumnStats{{Name: "id", DistinctCount: 1000}, {Name: "tier", DistinctCount: 20}},
		)
		pInfo := makeTypedSemijoinTableInfo("profiles", 1000,
			[]*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
				{Name: "customer_id", NameL: "customer_id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
			},
			[]*db.ColumnStats{{Name: "id", DistinctCount: 1000}, {Name: "customer_id", DistinctCount: 1000}},
		)
		oInfo := makeTypedSemijoinTableInfo("orders", 100000,
			[]*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
				{Name: "customer_id", NameL: "customer_id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
				{Name: "status", NameL: "status", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
			},
			[]*db.ColumnStats{{Name: "id", DistinctCount: 100000}, {Name: "customer_id", DistinctCount: 1000}, {Name: "status", DistinctCount: 10}},
		)
		q, keyed := buildSemijoinTestQuery(t,
			"SELECT c.id, p.id FROM customers c LEFT JOIN profiles p ON p.customer_id = c.id WHERE c.tier = 1 AND EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 1)",
			map[string]*db.TableInfo{"customers": cInfo, "profiles": pInfo, "orders": oInfo})
		backend := NewInternalWhatIfBackend(nil, keyed)
		design := NewPhysicalDesign(keyed)
		addSemijoinTestCandidateIndex(t, design, keyed, "customers", []string{"tier"})
		addSemijoinTestCandidateIndex(t, design, keyed, "profiles", []string{"customer_id"})
		addSemijoinTestCandidateIndex(t, design, keyed, "orders", []string{"customer_id", "status"})
		addSemijoinTestCandidateIndex(t, design, keyed, "orders", []string{"status", "customer_id"})

		plan, err := backend.Optimize(context.Background(), q, design, RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.True(t, plan.Valid)
		require.Nil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanDuplicateWeedout), "LEFT JOIN outer must NEVER use DuplicateWeedout")
		require.Nil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanLooseScan), "LEFT JOIN outer must NEVER use LooseScan")
		require.NotNil(t, findPlanByStrategy(plan.Root, parameterizedExistenceStrategy), "LEFT JOIN outer should use forward PARAMETERIZED_EXISTS, got %s", plan.Root)
	})

	t.Run("anti_join_NOT_EXISTS_never_uses_loosescan_weedout_or_materialize_scan", func(t *testing.T) {
		cInfo := makeTypedSemijoinTableInfo("customers", 1000,
			[]*db.TableColumnMeta{{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true}},
			[]*db.ColumnStats{{Name: "id", DistinctCount: 1000}},
		)
		oInfo := makeTypedSemijoinTableInfo("orders", 100000,
			[]*db.TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
				{Name: "customer_id", NameL: "customer_id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
				{Name: "status", NameL: "status", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
			},
			[]*db.ColumnStats{{Name: "id", DistinctCount: 100000}, {Name: "customer_id", DistinctCount: 1000}, {Name: "status", DistinctCount: 10}},
		)
		q, keyed := buildSemijoinTestQuery(t,
			"SELECT c.id FROM customers c WHERE NOT EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 1)",
			map[string]*db.TableInfo{"customers": cInfo, "orders": oInfo})
		backend := NewInternalWhatIfBackend(nil, keyed)
		design := NewPhysicalDesign(keyed)
		addSemijoinTestCandidateIndex(t, design, keyed, "orders", []string{"status", "customer_id"})
		addSemijoinTestCandidateIndex(t, design, keyed, "orders", []string{"customer_id", "status"})

		plan, err := backend.Optimize(context.Background(), q, design, RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.True(t, plan.Valid)
		require.Nil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanDuplicateWeedout))
		require.Nil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanLooseScan))
		require.Nil(t, findPlanByStrategy(plan.Root, "MATERIALIZATION_EQ_REF"))
	})
}
