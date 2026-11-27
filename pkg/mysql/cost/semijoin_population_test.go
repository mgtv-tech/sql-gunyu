package cost

import (
	"context"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/stretchr/testify/require"
)

func TestCorrelatedLooseScanBoundsRowsEmittedFromUniqueLookups(t *testing.T) {
	for _, tc := range []struct {
		name, localPredicate string
		parentRows           int
		passingLocal         int
		localRangeStart      int
		qualifyingDetails    int
		duplicateDetails     bool
		wantBuildRows        int64
	}{
		{"distinct hit keys", "", 500, 500, 0, 200, false, 200},
		{"duplicates, misses and filtered hits", "p.age = 3 AND ", 120, 90, 0, 300, true, 90},
		{"unique key bounds hits", "", 120, 120, 0, 300, false, 120},
		{"disjoint residual population", "p.age = 3 AND ", 500, 300, 200, 200, false, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stmt := testParseSQLToNode(t, "SELECT p.id FROM users p WHERE "+tc.localPredicate+
				"EXISTS (SELECT 1 FROM orders d WHERE d.user_id = p.id AND d.amount = 4)")
			root, err := explain.NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
			require.NoError(t, err)
			query, err := BuildLogicalQuery(stmt, root)
			require.NoError(t, err)

			parent := populationFixtureInfo("users", int64(tc.parentRows), "id", "age")
			detail := populationFixtureInfo("orders", 1000, "user_id", "amount")
			keys := make(map[int]bool)
			page := &db.PageSample{}
			for i := 0; i < 1000; i++ {
				key := i
				if tc.duplicateDetails {
					key = i / 2
				}
				value := 5
				if i < tc.qualifyingDetails {
					keys[key] = true
					value = 4
				}
				page.Rows = append(page.Rows, map[string]any{"user_id": key, "amount": value})
			}
			detail.Stats.PageSamples = []*db.PageSample{page}
			var matched, survived int
			for key := range keys {
				if key < tc.parentRows {
					matched++
					if key >= tc.localRangeStart && key < tc.localRangeStart+tc.passingLocal {
						survived++
					}
				}
			}

			infos := keyedTableInfos(map[string]*db.TableInfo{"users": parent, "orders": detail})
			backend := NewInternalWhatIfBackend(nil, infos)
			design := NewPhysicalDesign(infos)
			design.Tables[tableKey("users")].ExistingIndexes = []*db.VirtualIndex{
				db.NewVirtualIndex("users", "parent_key", []string{"id"}, &db.IndexStats{IsPrimary: true, IsUnique: true}),
			}
			design.Tables[tableKey("orders")].AddedIndexes = []*db.VirtualIndex{
				db.NewVirtualIndex("orders", "detail_key", []string{"user_id", "amount"}, &db.IndexStats{KeyLength: 8}),
			}
			base := &PlanNode{OutputRows: int64(tc.passingLocal), CostRows: int64(tc.passingLocal)}
			plan := backend.buildCorrelatedLooseScanSubqueryPlan(query, base, query.Subqueries[0], design, RecommendationOptimizeOptions())
			require.NotNil(t, plan)
			require.Equal(t, base.OutputRows, plan.OutputRows)
			require.Equal(t, int64(tc.qualifyingDetails), plan.Details["lookup_attempts_estimate"])
			require.Equal(t, int64(1000+tc.qualifyingDetails), plan.RowsExamined)
			require.Equal(t, tc.wantBuildRows, planCostRows(plan), "rows emitted to the consumer are bounded after the lookup")
			require.Equal(t, int64(matched), plan.Details["lookup_matches_upper_estimate"])
			require.Equal(t, tc.wantBuildRows, plan.Details["lookup_output_upper_estimate"])
			require.LessOrEqual(t, int64(survived), tc.wantBuildRows, "the estimate uses marginal bounds when actual overlap is unknown")
			require.InDelta(t, plan.Children[0].TotalCost+float64(tc.qualifyingDetails)*plan.Children[1].TotalCost, plan.TotalCost, 1e-9)
		})
	}
}

func TestHashSemiJoinConsumesPhysicalInputPopulations(t *testing.T) {
	probe := &PlanNode{OutputRows: 100, CostRows: 60, TotalCost: 10, StartupCost: 1}
	build := &PlanNode{OutputRows: 500, CostRows: 200, TotalCost: 20}
	backend, query, _, _ := looseScanFixture(t, "", "d.age=2", 50, true)
	stats := backend.TableInfos[tableKey("users")].Stats
	stats.MySQLVersion = util.ParseVersion("8.0.36")
	stats.OptimizerSwitches = db.ParseOptimizerSwitch(enabledExistsStrategies)
	subquery := query.Subqueries[0]
	semi := backend.buildSemiJoinSubqueryPlan(query, probe, build, subquery, RecommendationOptimizeOptions())
	require.NotNil(t, semi)
	rates := NewCostContext(nil).Cost
	require.Equal(t, int64(200), semi.Details["build_rows"])
	require.Equal(t, int64(60), planCostRows(semi))
	require.Equal(t, probe.OutputRows, semi.OutputRows)
	require.InDelta(t, build.TotalCost+probe.StartupCost+200*(rates.KeyCompareCost+rates.RowEvaluateCost), semi.StartupCost, 1e-9)
	require.InDelta(t, probe.TotalCost+build.TotalCost+200*(rates.KeyCompareCost+rates.RowEvaluateCost)+60*rates.KeyCompareCost, semi.TotalCost, 1e-9)

	classic := backend.buildSemiJoinSubqueryPlan(query, probe, build, subquery, DefaultGlobalOptimizeOptions())
	require.Equal(t, int64(500), classic.Details["build_rows"])
	require.InDelta(t, probe.TotalCost+build.TotalCost+500*(rates.KeyCompareCost+rates.RowEvaluateCost)+100*rates.KeyCompareCost, classic.TotalCost, 1e-9)

	// Leaf inputs without a separate work population still supply their output.
	build.CostRows = 0
	fallback := backend.buildSemiJoinSubqueryPlan(query, probe, build, subquery, RecommendationOptimizeOptions())
	require.Equal(t, build.OutputRows, fallback.Details["build_rows"])
}

// A build witness can match only one outer primary-key binding. Repeated
// witnesses still cost work, and every candidate outer row must probe the hash.
func TestHashSemiJoinBoundsSortInputByUniqueProbeKey(t *testing.T) {
	const witnesses int64 = 100 // Full census: one build record per order.
	parent := populationFixtureInfo("users", 1000, "id", "age")
	parent.Meta.Columns[0].PrimaryKey = true
	parent.Columns = []*db.TableColumnInfo{{Meta: parent.Meta.Columns[0]}}
	orders := populationFixtureInfo("orders", witnesses, "user_id", "amount")
	infos := keyedTableInfos(map[string]*db.TableInfo{"users": parent, "orders": orders})
	backend := NewInternalWhatIfBackend(nil, infos)
	options := RecommendationOptimizeOptions()
	design := NewPhysicalDesign(infos)
	optimize := func(t *testing.T, sql string) *PlanNode {
		t.Helper()
		q := buildExistsLimitQuery(t, sql)
		estimate, err := backend.Optimize(context.Background(), q, design, options)
		require.NoError(t, err)
		require.True(t, estimate.Valid)
		return estimate.Root
	}
	probe := optimize(t, "SELECT p.id,p.age FROM users p")
	build := optimize(t, "SELECT d.user_id,d.amount FROM orders d")
	require.EqualValues(t, 1000, planCostRows(probe))
	require.Equal(t, witnesses, planCostRows(build))
	// Supply a measured bound on the build input. Matching N records can
	// yield at most N different primary keys even if several orders repeat.
	build.Details["lookup_output_upper_estimate"] = witnesses
	for _, tc := range []struct {
		name, correlation string
		sortRows          int64
	}{
		{"outer primary key", "d.user_id=p.id", witnesses},
		{"reversed key and residual", "p.age=d.amount AND p.id=d.user_id", witnesses},
		{"repeated outer values", "p.age=d.amount", 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := buildExistsLimitQuery(t, "SELECT p.age FROM users p WHERE EXISTS "+
				"(SELECT 1 FROM orders d WHERE "+tc.correlation+") ORDER BY p.age LIMIT 17 OFFSET 3")
			semi := backend.buildSemiJoinSubqueryPlan(query, probe, build, query.Subqueries[0], options)
			require.NotNil(t, semi)
			require.Equal(t, "HASH_SEMI_JOIN", semi.Details["strategy"])
			require.Equal(t, witnesses, semi.Details["build_rows"])
			require.Equal(t, tc.sortRows, planCostRows(semi))
			rates := NewCostContext(nil).Cost
			hashWork := float64(witnesses)*(rates.RowEvaluateCost+rates.KeyCompareCost) + 1000*rates.KeyCompareCost
			require.InDelta(t, probe.TotalCost+build.TotalCost+hashWork, semi.TotalCost, 1e-8)
			limited := backend.finishNestedExistsPlan(query, semi)
			require.Equal(t, PlanLimit, limited.Operator)
			require.EqualValues(t, 17, limited.OutputRows)
			require.EqualValues(t, 3, limited.Details["offset"])
			require.Equal(t, PlanSort, limited.Children[0].Operator)
			rowWidth := sortRowSizeBytes(parent)
			require.InDelta(t, semi.TotalCost+estimateSortCostForOptions(NewCostContext(nil), tc.sortRows, rowWidth, options), limited.TotalCost, 1e-8)
			require.Equal(t, probe.RowsExamined+build.RowsExamined, limited.RowsExamined)
		})
	}
}

func TestNestedExistsUsesFullPopulationBeforeBlockingSort(t *testing.T) {
	s := indexmatrix.Select(t, "SQ09-B", false)[0]
	tables := make(map[string]*db.TableInfo)
	for _, info := range indexmatrix.Infos(s) {
		tables[info.Meta.Name] = info
	}
	stmt := testParseSQLToNode(t, strings.Replace(s.SQL, "LIMIT 50", "LIMIT 4 OFFSET 3", 1))
	root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).
		WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
	require.NoError(t, err)
	query, err := BuildLogicalQuery(stmt, root)
	require.NoError(t, err)
	infos := keyedTableInfos(tables)
	design := NewPhysicalDesign(infos) // No ordered middle probe, so compare the ordinary path.
	levels := []ProbeLevel{
		{Relation: logicalRelationKey(query.Tables[0]), Filters: []ProbeFilter{{Column: "tenant_id", Kind: "integer", Value: "1001"}}},
		{Relation: logicalRelationKey(query.Subqueries[0].Query.Tables[0]), Filters: []ProbeFilter{{Column: "status", Kind: "string", Value: "PAID"}},
			Links: []ProbeLink{{Column: "customer_id", ParentColumn: "id"}, {Column: "tenant_id", ParentColumn: "tenant_id"}}},
		{Relation: logicalRelationKey(query.Subqueries[0].Query.Subqueries[0].Query.Tables[0]), Filters: []ProbeFilter{{Column: "sku_id", Kind: "integer", Value: "9001"}},
			Links: []ProbeLink{{Column: "order_id", ParentColumn: "id"}}},
	}
	options := RecommendationOptimizeOptions()
	options.PlanConstraints = BuildPlanConstraints(root)
	var earlyCost float64
	var earlyReads int64
	for _, tc := range []struct {
		name                                         string
		fullHits, prefixBindings, prefixHits, output int64
	}{
		{"sufficient hits", 10, 7, 7, 4},
		{"seven early hits", 7, 7, 7, 4},
		{"same seven hits later", 7, 10, 7, 4},
		{"exhausted", 5, 10, 5, 2},
		{"offset exhausts result", 2, 10, 2, 0},
		{"empty result", 0, 10, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Ten buyers each supply one middle row. Moving the seventh hit to
			// the last buyer changes the ordered prefix but not a blocking build.
			p := OrderedProbeProfile{StatisticsIdentity: analysisStatsFingerprint(nil, infos, true), Levels: levels, OuterKey: []string{"id"}, MiddleKey: []string{"id"}, Required: 7,
				Full:   ProbeWorkCounts{Bindings: 10, Hits: tc.fullHits, LeafProbes: 10},
				Prefix: ProbeWorkCounts{Bindings: tc.prefixBindings, Hits: tc.prefixHits, LeafProbes: tc.prefixBindings}}
			ctx := WithOrderedProbeProfile(context.Background(), p)
			d := db.NewDBContextForRequestWithVersion(ctx, nil, indexmatrix.Database, relation.MustCanonicalizer(1), nil, tables["customers"].Stats.MySQLVersion)
			backend := NewInternalWhatIfBackend(d, infos)
			plan, err := backend.Optimize(ctx, query, design, options)
			require.NoError(t, err)
			require.True(t, plan.Valid)
			require.Equal(t, PlanLimit, plan.Root.Operator)
			require.Equal(t, tc.output, plan.OutputRows)
			sort := plan.Root.Children[0]
			require.Equal(t, PlanSort, sort.Operator)
			weedout := sort.Children[0]
			require.EqualValues(t, PlanDuplicateWeedout, weedout.Operator)
			require.Equal(t, []string{"c.id"}, weedout.Details["row_identity"])
			// With buffer-pool-aware refReadCost parity, leaf-driven DuplicateWeedout
			// (order_items -> orders(PK) -> customers(PK)) beats full-scanning orders.
			require.Equal(t, "i", weedout.Details["driving_table"])
			require.Equal(t, tc.fullHits, weedout.OutputRows)
			require.Equal(t, tc.fullHits, weedout.CostRows)
			witnesses := weedout.Children[0]
			require.EqualValues(t, PlanNestedLoopJoin, witnesses.Operator)
			require.Equal(t, witnesses.RowsExamined, plan.RowsExamined)
			rates := NewCostContext(d).Cost
			probes := weedout.Details["input_rows"].(int64)
			distinctBound := weedout.Details["temp_writes_upper"].(int64)
			require.Equal(t, tc.fullHits, distinctBound)
			require.Equal(t, tc.fullHits, weedout.Details["temp_writes_lower"])
			require.LessOrEqual(t, distinctBound, probes)
			require.EqualValues(t, probes, weedout.Details["temp_probes"])
			require.Equal(t, distinctBound, weedout.Details["temp_writes_upper"])
			require.Equal(t, "MEMORY_OR_DISK", weedout.Details["temp_storage"])
			tempCost := rates.DiskTempTableCreateCost + float64(probes+distinctBound)*rates.DiskTempTableRowCost
			require.InDelta(t, witnesses.TotalCost+tempCost, weedout.TotalCost, 1e-8)
			if tc.fullHits == 7 {
				if tc.prefixBindings == 7 {
					earlyCost, earlyReads = plan.TotalCost, plan.RowsExamined
				} else {
					require.Equal(t, earlyReads, plan.RowsExamined)
					require.InDelta(t, earlyCost, plan.TotalCost, 1e-8)
				}
			}
			rowWidth := sortRowSizeBytes(tables["customers"])
			require.InDelta(t, weedout.TotalCost+estimateSortCostForOptions(NewCostContext(d), tc.fullHits, rowWidth, options), plan.TotalCost, 1e-8)
		})
	}
}

func populationFixtureInfo(name string, rows int64, columns ...string) *db.TableInfo {
	info := createTestTableInfo(name, rows)
	info.Stats.MySQLVersion = util.ParseVersion("8.0.36")
	info.Stats.OptimizerSwitches = db.ParseOptimizerSwitch(enabledExistsStrategies)
	info.Meta.Engine = "InnoDB"
	for _, name := range columns {
		info.Meta.Columns = append(info.Meta.Columns, &db.TableColumnMeta{
			Name: name, NameL: name, DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt,
		})
	}
	return info
}
