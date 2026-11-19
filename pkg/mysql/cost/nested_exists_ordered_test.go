package cost

import (
	"context"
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

func TestOrderedNestedExistsChoosesBetweenProbeAndScan(t *testing.T) {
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
		{name: "index_extensions_off", orderBy: "c.id", extensions: "off"},
		{name: "index_extensions_unknown", orderBy: "c.id", extensions: "unknown"},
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
				orders.Histograms["tenant_id"] = &db.Histogram{HistogramType: "singleton", DataType: "numeric",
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
				lookup, _ := backend.nestedExistsLookup(middle, query.Tables[0], middle.Query.Tables[0],
					middle.Query.Subqueries[0].PredicateExpr, candidate, RecommendationOptimizeOptions())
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
				require.NotEqual(t, "ORDERED_NESTED_EXISTS", strict.Root.Children[0].Details["strategy"], "cached plans must respect the alias case mode")
			}
			require.Equal(t, int64(50), before.OutputRows)
			require.Equal(t, before.OutputRows, after.OutputRows)
			if !tc.explicitKey {
				require.NotNil(t, findCorrelatedSubqueryTestPlanNode(before.Root, PlanSort))
			}
			if !tc.wantProbe {
				require.NotNil(t, findCorrelatedSubqueryTestPlanNode(after.Root, PlanSort))
				require.NotEqual(t, "ORDERED_NESTED_EXISTS", after.Root.Children[0].Details["strategy"])
				if tc.name == "order_mismatch" {
					require.GreaterOrEqual(t, after.TotalCost, before.TotalCost)
				}
				if tc.expensive {
					options := RecommendationOptimizeOptions()
					outer, err := backend.optimizeSingleTable(context.Background(), query, candidate, options)
					require.NoError(t, err)
					access, _ := detachPostFilterRootOperators(outer.Root)
					alternative := backend.orderedNestedExistsLimit(query, access, after.Root, query.Subqueries[0], candidate, options)
					require.NotNil(t, alternative, "the alternative must be eligible before comparing costs")
					require.Equal(t, "ORDERED_NESTED_EXISTS", alternative.Children[0].Details["strategy"])
					require.Greater(t, alternative.TotalCost, after.TotalCost)
					require.Equal(t, after.OutputRows, alternative.OutputRows)
				}
				if tc.extensions == "off" {
					tables["customers"].Stats.OptimizerSwitches = db.ParseOptimizerSwitch("use_index_extensions=on")
					enabled := estimate(candidate)
					require.Equal(t, "ORDERED_NESTED_EXISTS", enabled.Root.Children[0].Details["strategy"],
						"the plan cache must distinguish the captured optimizer switch")
				}
				return
			}

			require.Nil(t, findCorrelatedSubqueryTestPlanNode(after.Root, PlanSort), "%s", after.Root)
			require.Less(t, after.TotalCost, before.TotalCost)
			require.Less(t, after.RowsExamined, before.RowsExamined)
			join := after.Root.Children[0]
			if tc.name == "ordered" {
				t.Run("malformed_limit", func(t *testing.T) {
					driver := join.Children[0]
					require.Nil(t, backend.orderedNestedExistsLimit(query, driver, nil, query.Subqueries[0], candidate, RecommendationOptimizeOptions()))
					require.Nil(t, backend.orderedNestedExistsLimit(query, nil, after.Root, query.Subqueries[0], candidate, RecommendationOptimizeOptions()))
					for _, children := range [][]*PlanNode{nil, {nil}, {join, join}} {
						limit := *after.Root
						limit.Children = children
						require.Nil(t, backend.orderedNestedExistsLimit(query, driver, &limit, query.Subqueries[0], candidate, RecommendationOptimizeOptions()))
					}
				})
			}
			if tc.name == "fixed_prefix_desc" {
				require.Equal(t, []OrderKey{{Table: "customers", Column: "tenant_id", Direction: "ASC"}, {Table: "customers", Column: "id", Direction: "DESC"}}, join.Properties.Ordering)
			}
			require.EqualValues(t, PlanFirstMatch, join.Operator)
			require.Equal(t, "ORDERED_NESTED_EXISTS", join.Details["strategy"])
			require.Equal(t, "existing_customer_tenant", join.Children[0].Details["index_used"])
			probe := join.Children[1]
			require.EqualValues(t, PlanNestedLoopJoin, probe.Operator)
			require.EqualValues(t, PlanParameterizedLookup, probe.Children[0].Operator)
			require.Equal(t, index.Name, probe.Children[0].Details["index_used"])
			require.Equal(t, 3, probe.Children[0].Details["matched_prefix"])
			require.EqualValues(t, PlanParameterizedLookup, probe.Children[1].Operator)
			require.Equal(t, "existing_item_order_sku", probe.Children[1].Details["index_used"])
			require.Equal(t, 2, probe.Children[1].Details["matched_prefix"])
			require.Equal(t, int64(1000), join.Details["executions"])
			if tc.rare || tc.disjoint {
				require.Equal(t, join.RowsExamined, after.RowsExamined)
				require.Equal(t, join.TotalCost, after.TotalCost)
			} else {
				require.Greater(t, after.RowsExamined, after.OutputRows*3, "each returned row can require several customer probes")
				require.Less(t, after.RowsExamined, join.RowsExamined)
				require.Less(t, after.TotalCost, join.TotalCost)
			}
			t.Logf("model cost %.2f -> %.2f, examined %d -> %d, candidate work before LIMIT %d",
				before.TotalCost, after.TotalCost, before.RowsExamined, after.RowsExamined, join.RowsExamined)
		})
	}
}
