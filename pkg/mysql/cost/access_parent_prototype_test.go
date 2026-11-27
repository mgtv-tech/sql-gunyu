package cost

import (
	"context"
	"math"
	"slices"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/stretchr/testify/require"
)

// The access enumerator is shared. The parent supplies the physical operation
// and score for each child path that it can use. This bounded experiment
// visits each already-enumerated path at most once and introduces no new paths.
func chooseAccessForParent(paths []*AccessPathEstimate, build func(*AccessPathEstimate) *PlanNode) (*PlanNode, int) {
	var best *PlanNode
	var bestPath *AccessPathEstimate
	compared := 0
	for _, path := range paths {
		plan := build(path)
		compared++
		if best == nil || plan.TotalCost < best.TotalCost ||
			(plan.TotalCost == best.TotalCost && accessPathIdentity(path) < accessPathIdentity(bestPath)) {
			best, bestPath = plan, path
		}
	}
	return best, compared
}

type parentAccessExperiment struct {
	enumerate func() []*AccessPathEstimate
	baseline  func([]*AccessPathEstimate) []*AccessPathEstimate
	build     func(*AccessPathEstimate) *PlanNode
	light     func([]*AccessPathEstimate) *PlanNode
	optimize  func(testing.TB, OptimizeOptions) *PlanNode
}

func newGroupAccessExperiment(t testing.TB, scenario indexmatrix.Scenario, pageMultiplier int64) parentAccessExperiment {
	t.Helper()
	info := indexmatrix.Infos(scenario)[0]
	require.Equal(t, "InnoDB", info.Meta.Engine)
	require.Empty(t, info.Meta.Partitions)
	parsed, err := parser.ParseOneStmt(scenario.SQL)
	require.NoError(t, err)
	stmt := parser.ConvertTiDBStmtToCustom(parsed)
	root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).
		WithCanonicalizer(relation.MustCanonicalizer(1)).
		WithColumnProvider(indexmatrix.Provider{Tables: map[string]*db.TableInfo{"orders": info}}).BuildVirtualTable(stmt)
	require.NoError(t, err)
	query, err := BuildLogicalQuery(stmt, root)
	require.NoError(t, err)
	require.False(t, query.Table.HasOrderBy())
	require.Nil(t, logicalQueryLimit(query.Statement))
	key := physicalRelationKey(query.Table)
	infos := map[relation.Key]*db.TableInfo{key: info}
	design := NewPhysicalDesign(infos)
	if pageMultiplier > 0 {
		// Keep the original G01-B catalog and data. Add the declared
		// contiguous-key candidate, then vary only its leaf page estimate.
		k := scenario.Keys[0]
		index, err := info.BuildVirtualIndex(k.Table, k.Columns, false)
		require.NoError(t, err)
		extraPages := (pageMultiplier - 1) * index.Statistics.LeafPages
		index.Statistics.LeafPages += extraPages
		index.Statistics.IndexPages += extraPages
		design.Tables[key].AddedIndexes = []*db.VirtualIndex{index}
	}
	indexes := design.AvailableIndexes(key)
	constants := fixedOrderColumns(query.Table, info)
	fields := query.Table.GroupFields.All()
	require.Len(t, fields, 1)
	require.False(t, fields[0].IsExpr)
	groupKey := fields[0].Name()
	require.True(t, isNumericCostType(info.GetColumn(groupKey).DataType))
	model := NewCostContext(nil).Cost
	options := RecommendationOptimizeOptions()
	options.PlanConstraints = BuildPlanConstraints(root)
	work := newGroupedAccessWork(query, info, options, model)
	require.NotNil(t, work, "the G01 shape must enter the grouped access comparison")
	return parentAccessExperiment{
		light: func(paths []*AccessPathEstimate) *PlanNode {
			_, plan := work.selectPlan(query, paths)
			return plan
		},
		optimize: func(t testing.TB, options OptimizeOptions) *PlanNode {
			options.PlanConstraints = BuildPlanConstraints(root)
			estimate, err := NewInternalWhatIfBackend(nil, infos).Optimize(context.Background(), query, design, options)
			require.NoError(t, err)
			require.True(t, estimate.Valid)
			return estimate.Root
		},
		enumerate: func() []*AccessPathEstimate {
			return EnumerateAccessPaths(nil, indexes, query.Table, TableInfoMap{TableInfos: infos}, &AccessPathOptions{WholeQueryCost: true})
		},
		baseline: func(paths []*AccessPathEstimate) []*AccessPathEstimate {
			return []*AccessPathEstimate{BestAccessPath(paths)}
		},
		build: func(path *AccessPathEstimate) *PlanNode {
			child := path.PlanNode(key, query.Table.GetRealNameL(), query.Table.GetNameL())
			groups := estimateGroupedRows(query.Table, info, child.OutputRows)
			// Both strategies process the full input, compare each key and
			// update COUNT. The in-memory temp strategy also pays for creation,
			// one state update per input row and one read per emitted group.
			// These are uncalibrated relative work estimates for the prototype.
			work := float64(child.OutputRows) * (model.RowEvaluateCost + model.KeyCompareCost)
			strategy := "STREAM_GROUP"
			if !suppliesContiguousGroup(path, groupKey, constants) {
				strategy = "TEMP_GROUP"
				work += model.MemoryTempTableCreateCost +
					(float64(child.OutputRows)+float64(groups))*model.MemoryTempTableRowCost
			}
			// This experiment only accounts for complete consumption. It
			// intentionally exports no startup or early-stop advantage.
			plan := wrapPlanNode(child, PlanGroup, work, groups, true)
			plan.CostRows = groups
			plan.Details = map[string]any{"strategy": strategy}
			return plan
		},
	}
}

func suppliesContiguousGroup(path *AccessPathEstimate, groupKey string, constants map[string]bool) bool {
	// One plain, full-width numeric group key in an unpartitioned InnoDB
	// table. Direction is immaterial to group contiguity.
	switch path.AccessMethod {
	case AccessMethodIndexScan, AccessMethodIndexRef, AccessMethodIndexEqRef, AccessMethodConstRow:
	default:
		return false
	}
	if len(path.UsedIndexes) != 1 {
		return false
	}
	for _, key := range path.Properties.Ordering {
		if key.Column == groupKey {
			return true
		}
		if !constants[key.Column] {
			return false
		}
	}
	return false
}

func newBufferedJoinAccessExperiment(t testing.TB) parentAccessExperiment {
	t.Helper()
	// Same input data and probe cardinality as TestRangeRetainsBufferedScan.
	parsed, err := parser.ParseOneStmt("SELECT city FROM users WHERE age > 95 AND age < 100")
	require.NoError(t, err)
	stmt := parser.ConvertTiDBStmtToCustom(parsed)
	node, err := explain.NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
	require.NoError(t, err)
	info := createTestTableInfo("users", 100000)
	info.Stats.Columns = []*db.ColumnStats{{Name: "age", DataType: "int", DistinctCount: 100, MinValue: int64(1), MaxValue: int64(100)}}
	info.Stats.InitColumnsMap()
	infos := keyedTableInfos(map[string]*db.TableInfo{"users": info})
	index := db.NewVirtualIndex("users", "idx_age", []string{"age"}, &db.IndexStats{Cardinality: 100, PrefixCardinalities: []int64{100}})
	backend := NewInternalWhatIfBackend(nil, infos)
	probe := &PlanNode{OutputRows: 1000, CostRows: 1000, TotalCost: 100, RowsExamined: 1000}
	predicates := []LogicalJoinPredicate{{Op: parser.OpEQ}}
	model := NewCostContext(nil).Cost
	build := func(path *AccessPathEstimate) *PlanNode {
		return backend.buildHashJoinPlan(probe, path.PlanNode(tableKey("users"), "users", "users"), 1000, 1000, predicates)
	}
	return parentAccessExperiment{
		light: func(paths []*AccessPathEstimate) *PlanNode {
			path := selectParentAccessPath(paths, func(path *AccessPathEstimate) float64 {
				rows := path.CostRows
				if rows <= 0 {
					rows = path.OutputRows
				}
				return classicHashJoinTotalCost(model, probe.TotalCost, path.TotalCost,
					planCostRows(probe), maxInt64(rows, 1), path.AccessMethod == AccessMethodIndexRangeScan)
			})
			return build(path)
		},
		enumerate: func() []*AccessPathEstimate {
			return EnumerateAccessPaths(nil, []*db.VirtualIndex{index}, node, TableInfoMap{TableInfos: infos}, nil)
		},
		baseline: func(paths []*AccessPathEstimate) []*AccessPathEstimate {
			winner := BestAccessPath(paths)
			if winner.AccessMethod == AccessMethodIndexRangeScan {
				for _, path := range paths {
					if path.AccessMethod == AccessMethodTableScan || path.AccessMethod == AccessMethodIndexScan {
						return []*AccessPathEstimate{winner, path}
					}
				}
			}
			return []*AccessPathEstimate{winner}
		},
		build: build,
	}
}

func groupExperimentCases(t testing.TB) []struct {
	name       string
	experiment parentAccessExperiment
	strategy   string
	index      string
	reversal   bool
} {
	t.Helper()
	cases := indexmatrix.ReviewCasesByPrefix("G01")
	require.Len(t, cases, 2)
	require.Equal(t, "G01-A", cases[0].ID)
	require.Equal(t, "G01-B", cases[1].ID)
	return []struct {
		name       string
		experiment parentAccessExperiment
		strategy   string
		index      string
		reversal   bool
	}{
		{"G01-A", newGroupAccessExperiment(t, cases[0], 0), "STREAM_GROUP", "existing_group_contiguous", false},
		{"G01-B", newGroupAccessExperiment(t, cases[1], 0), "TEMP_GROUP", "existing_group_interrupted", false},
		{"G01-B-both-keys", newGroupAccessExperiment(t, cases[1], 1), "STREAM_GROUP", "idx_orders_tenant_id_customer_id", false},
		{"G01-B-contiguous-4x-pages", newGroupAccessExperiment(t, cases[1], 4), "STREAM_GROUP", "idx_orders_tenant_id_customer_id", true},
	}
}

func TestParentAccessPrototypeGroup(t *testing.T) {
	for _, tc := range groupExperimentCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			e := tc.experiment
			paths := e.enumerate()
			before, beforeCount := chooseAccessForParent(e.baseline(paths), e.build)
			after, afterCount := chooseAccessForParent(paths, e.build)
			require.Equal(t, PlanGroup, after.Operator)
			require.Equal(t, tc.strategy, after.Details["strategy"])
			require.Len(t, after.UsedIndexes, 1)
			require.Equal(t, tc.index, after.UsedIndexes[0].Name)
			require.EqualValues(t, 100000, after.Children[0].OutputRows)
			require.Equal(t, before.OutputRows, after.OutputRows)
			require.Equal(t, len(paths), afterCount)
			require.Equal(t, 1, beforeCount)
			light := e.light(paths)
			requireGroupPlanEquivalent(t, after, light)
			got := e.optimize(t, RecommendationOptimizeOptions())
			require.Equal(t, light, got)
			classic := e.optimize(t, DefaultGlobalOptimizeOptions())
			require.NotEqual(t, tc.strategy, classic.Details["strategy"])
			if tc.reversal {
				require.Equal(t, "TEMP_GROUP", before.Details["strategy"])
				require.Equal(t, "existing_group_interrupted", before.UsedIndexes[0].Name)
				require.Less(t, before.Children[0].TotalCost, after.Children[0].TotalCost)
				require.Less(t, after.TotalCost, before.TotalCost)
			} else {
				require.Equal(t, before.TotalCost, after.TotalCost)
			}
			logAccessExperiment(t, before, after, beforeCount, afterCount)
			slices.Reverse(paths)
			reversed, _ := chooseAccessForParent(paths, e.build)
			require.Equal(t, after, reversed)
			require.Equal(t, light, e.light(paths))
		})
	}
}

func TestParentAccessPrototypeBufferedJoin(t *testing.T) {
	e := newBufferedJoinAccessExperiment(t)
	paths := e.enumerate()
	leafOnly, _ := chooseAccessForParent(paths[:1], e.build)
	before, beforeCount := chooseAccessForParent(e.baseline(paths), e.build)
	after, afterCount := chooseAccessForParent(paths, e.build)
	require.Equal(t, PlanOperator(PlanHashJoin), after.Operator)
	require.Equal(t, string(AccessMethodIndexRangeScan), planAccessMethod(leafOnly.Children[1]))
	require.Equal(t, string(AccessMethodTableScan), planAccessMethod(after.Children[1]))
	require.Empty(t, after.UsedIndexes)
	require.Less(t, leafOnly.Children[1].TotalCost, after.Children[1].TotalCost)
	require.Less(t, after.TotalCost, leafOnly.TotalCost)
	require.Equal(t, leafOnly.OutputRows, after.OutputRows)
	require.Equal(t, before, after)
	require.Equal(t, after, e.light(paths))
	require.Equal(t, 2, beforeCount)
	require.Equal(t, len(paths), afterCount)
	t.Logf("leaf-only=%s leaf=%.2f complete=%.2f", planAccessMethod(leafOnly.Children[1]), leafOnly.Children[1].TotalCost, leafOnly.TotalCost)
	logAccessExperiment(t, before, after, beforeCount, afterCount)
	slices.Reverse(paths)
	reversed, _ := chooseAccessForParent(paths, e.build)
	require.Equal(t, after, reversed)
	require.Equal(t, after, e.light(paths))
}

func requireGroupPlanEquivalent(t *testing.T, eager, light *PlanNode) {
	t.Helper()
	require.Equal(t, eager.Operator, light.Operator)
	require.Equal(t, eager.UsedIndexes, light.UsedIndexes)
	require.Equal(t, eager.OutputRows, light.OutputRows)
	require.Equal(t, eager.CostRows, light.CostRows)
	require.Equal(t, eager.RowsExamined, light.RowsExamined)
	require.Equal(t, eager.TotalCost, light.TotalCost)
	require.Equal(t, eager.Details["strategy"], light.Details["strategy"])
}

func TestParentAccessPrototypeTieBreak(t *testing.T) {
	paths := []*AccessPathEstimate{
		{AccessMethod: AccessMethodIndexRef, IndexUsed: "z", UsedIndexes: []IndexRef{{Name: "z"}}, TotalCost: 1},
		{AccessMethod: AccessMethodIndexRef, IndexUsed: "a", UsedIndexes: []IndexRef{{Name: "a"}}, TotalCost: 1},
	}
	build := func(path *AccessPathEstimate) *PlanNode { return path.PlanNode(tableKey("users"), "users", "users") }
	first, _ := chooseAccessForParent(paths, build)
	require.Equal(t, "a", first.UsedIndexes[0].Name)
	slices.Reverse(paths)
	second, _ := chooseAccessForParent(paths, build)
	require.Equal(t, first, second)
	score := func(path *AccessPathEstimate) float64 { return path.TotalCost }
	require.Equal(t, "a", selectParentAccessPath(paths, score).IndexUsed)
	slices.Reverse(paths)
	require.Equal(t, "a", selectParentAccessPath(paths, score).IndexUsed)
	require.Nil(t, selectParentAccessPath(paths, func(*AccessPathEstimate) float64 { return math.NaN() }))
}

func TestGroupedAccessCacheMetadata(t *testing.T) {
	scenario := indexmatrix.ReviewCasesByPrefix("G01-A")[0]
	info := indexmatrix.Infos(scenario)[0]
	infos := map[relation.Key]*db.TableInfo{{Database: indexmatrix.Database, Table: "orders"}: info}
	fingerprint := planningStatsFingerprint(infos, true)
	for _, tc := range []struct {
		name   string
		change func(*db.TableInfo)
	}{
		{"engine", func(info *db.TableInfo) { info.Meta.Engine = "MyISAM" }},
		{"version", func(info *db.TableInfo) { info.Stats.MySQLVersion.Major = 5 }},
		{"partitioning", func(info *db.TableInfo) { info.Meta.Partitions = []*db.PartitionMeta{{}} }},
		{"column type", func(info *db.TableInfo) { info.GetColumn("customer_id").DataType = "varchar" }},
		{"signedness", func(info *db.TableInfo) { info.GetColumn("customer_id").ColumnType = "bigint unsigned" }},
		{"nullability", func(info *db.TableInfo) {
			column := info.GetColumn("customer_id")
			column.IsNullable = !column.IsNullable
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := indexmatrix.Infos(scenario)[0]
			tc.change(changed)
			other := map[relation.Key]*db.TableInfo{{Database: indexmatrix.Database, Table: "orders"}: changed}
			require.NotEqual(t, fingerprint, planningStatsFingerprint(other, true))
		})
	}
	slices.Reverse(info.Meta.Columns)
	require.Equal(t, fingerprint, planningStatsFingerprint(infos, true))
}

func logAccessExperiment(t *testing.T, before, after *PlanNode, beforeCount, afterCount int) {
	t.Helper()
	for _, item := range []struct {
		label string
		plan  *PlanNode
		count int
	}{{"baseline", before, beforeCount}, {"prototype", after, afterCount}} {
		p := item.plan
		child := p.Children[len(p.Children)-1]
		require.False(t, math.IsNaN(p.TotalCost) || math.IsInf(p.TotalCost, 0))
		require.Positive(t, p.TotalCost)
		t.Logf("%s compared=%d access=%s index=%v strategy=%v leaf=%.2f complete=%.2f output=%d",
			item.label, item.count, planAccessMethod(child), child.UsedIndexes, p.Details["strategy"], child.TotalCost, p.TotalCost, p.OutputRows)
	}
}

func BenchmarkParentAccessPrototype(b *testing.B) {
	var cases []struct {
		name       string
		experiment parentAccessExperiment
	}
	for _, tc := range groupExperimentCases(b) {
		cases = append(cases, struct {
			name       string
			experiment parentAccessExperiment
		}{tc.name, tc.experiment})
	}
	cases = append(cases, struct {
		name       string
		experiment parentAccessExperiment
	}{"JOIN-buffered-scan", newBufferedJoinAccessExperiment(b)})
	for _, tc := range cases {
		for _, scope := range []string{"selection", "enumerate"} {
			for _, mode := range []string{"eager", "light"} {
				b.Run(tc.name+"/"+scope+"/"+mode, func(b *testing.B) {
					e := tc.experiment
					paths := e.enumerate()
					b.ReportAllocs()
					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						if scope == "enumerate" {
							paths = e.enumerate()
						}
						if mode == "eager" {
							_, _ = chooseAccessForParent(paths, e.build)
						} else {
							_ = e.light(paths)
						}
					}
					b.StopTimer()
					b.ReportMetric(float64(len(paths)), "compared/op")
					built := 1
					if mode == "eager" {
						built = len(paths)
					}
					b.ReportMetric(float64(built), "built/op")
				})
			}
		}
	}
}
