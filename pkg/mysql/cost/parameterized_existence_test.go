package cost

import (
	"context"
	"math"
	"slices"
	"strings"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
	"git.imgo.tv/ft/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/stretchr/testify/require"
)

func TestParameterizedExistsChoosesBetweenProbeAndScan(t *testing.T) {
	scenario := indexmatrix.Select(t, "SQ09-B", false)[0]
	for _, tc := range []struct {
		name, orderBy, extraPredicate, extensions string
		rewriteSQL                                *strings.Replacer
		parentType, childType                     string
		caseSensitive                             bool
		multipleUnboundColumns                    bool
		rare, disjoint, expensive, explicitKey    bool
		shortKeyFirst, shortKeyLast, wantProbe    bool
	}{
		{name: "ordered", orderBy: "c.id", wantProbe: true},
		{name: "uppercase_aliases", orderBy: "c.id", rewriteSQL: strings.NewReplacer("AS c", "AS C", "c.", "C.", "AS o", "AS O", "o.", "O."), caseSensitive: true, wantProbe: true},
		{name: "case_sensitive_mismatch", orderBy: "c.id", rewriteSQL: strings.NewReplacer("AS c", "AS C", "c.", "C.", "= c.id", "= c.id"), caseSensitive: true},
		{name: "case_insensitive_alias", orderBy: "c.id", rewriteSQL: strings.NewReplacer("AS c", "AS C"), wantProbe: true},
		{name: "unaliased_tables", orderBy: "c.id", rewriteSQL: strings.NewReplacer(" AS c", "", "c.", "customers.", " AS o", "", "o.", "orders."), wantProbe: true},
		{name: "shadowed_alias", orderBy: "c.id", rewriteSQL: strings.NewReplacer("AS i", "AS o", "i.", "o.")},
		{name: "hidden_physical_name", orderBy: "c.id", rewriteSQL: strings.NewReplacer("= c.id", "= customers.id")},
		{name: "fixed_prefix_desc", orderBy: "c.tenant_id ASC, c.id DESC", wantProbe: true},
		{name: "fixed_suffix", orderBy: "c.id, c.tenant_id DESC", wantProbe: true},
		{name: "two_varying_keys", orderBy: "c.tenant_id, c.id", rewriteSQL: strings.NewReplacer("c.tenant_id = 1001", "c.tenant_id IN (1001, 1002)")},
		{name: "multi_value_prefix_cannot_order_id", orderBy: "c.id", rewriteSQL: strings.NewReplacer("c.tenant_id = 1001", "c.tenant_id IN (1001, 1002)")},
		{name: "fixed_plus_expression", orderBy: "c.tenant_id, ABS(c.id)"},
		{name: "different_display_width", orderBy: "c.id", parentType: "int(10)", childType: "int(11)", wantProbe: true},
		{name: "zerofill_implies_unsigned", orderBy: "c.id", parentType: "int(10) zerofill", childType: "int unsigned", wantProbe: true},
		{name: "signedness_mismatch", orderBy: "c.id", parentType: "int(10)", childType: "int(10) unsigned"},
		{name: "integer_family_mismatch", orderBy: "c.id", parentType: "int(10)", childType: "bigint(10)"},
		{name: "two_unbound_parent_columns", orderBy: "c.id", multipleUnboundColumns: true},
		{name: "low_match_rate", orderBy: "c.id", rare: true, wantProbe: true},
		{name: "order_mismatch", orderBy: "c.email"},
		{name: "duplicate_correlation", orderBy: "c.id", extraPredicate: "i.order_id = o.customer_id"},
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
				require.Nil(t, lookup, "individual column NDVs do not prove the joint parent cardinality")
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
			if !tc.explicitKey {
				require.NotNil(t, findCorrelatedSubqueryTestPlanNode(before.Root, PlanSort))
			}
			if !tc.wantProbe {
				require.NotNil(t, findCorrelatedSubqueryTestPlanNode(after.Root, PlanSort))
				require.NotEqual(t, parameterizedExistenceStrategy, after.Root.Children[0].Details["strategy"])
				if tc.name == "order_mismatch" {
					require.GreaterOrEqual(t, after.TotalCost, before.TotalCost)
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
