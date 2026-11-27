package cost

import (
	"context"
	"math"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/stretchr/testify/require"
)

func TestBoundRefUsesCompleteEqualityPrefix(t *testing.T) {
	const table = "users"
	for _, tc := range []struct {
		name, predicate    string
		keys               []string
		ndvs               []int64
		addReverse, unique bool
		prefix             int
		mean               float64
		basis              string
	}{
		{"two equalities", "d.city=p.id AND d.age=2", []string{"city", "age"}, []int64{100, 1000}, true, false, 2, 1, "index_prefix_ndv"},
		{"unbound tail", "2=d.age AND p.id=d.city", []string{"city", "age", "id"}, []int64{100, 1000, 1000}, true, false, 2, 1, "index_prefix_ndv"},
		{"only leading bound", "d.city=p.id", []string{"city", "age"}, []int64{100, 1000}, true, false, 1, 10, "index_prefix_ndv"},
		{"binding gap", "d.city=p.id AND d.age=2", []string{"city", "id", "age"}, []int64{100, 1000, 1000}, false, false, 1, 10, "index_prefix_ndv"},
		{"missing joint count", "d.city=p.id AND d.age=2", []string{"city", "age", "id"}, []int64{100}, false, false, 2, 10, "shorter_prefix_ndv"},
		{"unique full probe", "d.city=p.id AND d.age=2", []string{"city", "age"}, nil, false, true, 2, 1, "unique_equality"},
		{"range on unique suffix", "d.city=p.id AND d.age>2", []string{"city", "age"}, []int64{100, 1000}, false, true, 1, 10, "index_prefix_ndv"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stmt := testParseSQLToNode(t, "SELECT p.id FROM users p WHERE EXISTS (SELECT 1 FROM users d WHERE "+tc.predicate+")")
			root, err := explain.NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
			require.NoError(t, err)
			query, err := BuildLogicalQuery(stmt, root)
			require.NoError(t, err)
			info := populationFixtureInfo(table, 1000, "city", "age", "id")
			info.Stats.OptimizerSwitches = db.ParseOptimizerSwitch("semijoin=off")
			infos := keyedTableInfos(map[string]*db.TableInfo{table: info})
			backend := NewInternalWhatIfBackend(nil, infos)
			design := NewPhysicalDesign(infos)
			existing := db.NewVirtualIndex(table, "existing", tc.keys, &db.IndexStats{Cardinality: 1000, PrefixCardinalities: tc.ndvs, IsUnique: tc.unique, KeyLength: 12})
			existing.Exist = true
			design.Tables[tableKey(table)].ExistingIndexes = []*db.VirtualIndex{existing}
			reverse := db.NewVirtualIndex(table, "alt", []string{"age", "city"}, &db.IndexStats{Cardinality: 1000, PrefixCardinalities: []int64{10, 1000}, KeyLength: 12})
			var previous *QueryPlanEstimate
			for _, withReverse := range []bool{false, true} {
				if withReverse {
					if !tc.addReverse {
						break
					}
					design = design.Clone()
					design.Tables[tableKey(table)].AddedIndexes = []*db.VirtualIndex{reverse}
				}
				options := RecommendationOptimizeOptions()
				plan, err := backend.Optimize(context.Background(), query, design, options)
				require.NoError(t, err)
				require.True(t, plan.Valid, "%+v", plan)
				lookup := findCorrelatedSubqueryTestPlanNode(plan.Root, PlanParameterizedLookup)
				require.NotNil(t, lookup, "%s", plan.Root)
				t.Logf("reverse=%v key=%v used=%v output=%d examined=%d unit=%.6f whole=%.6f", withReverse, lookup.Details["index_used"], lookup.Details["matched_prefix"], lookup.OutputRows, lookup.RowsExamined, lookup.TotalCost, plan.TotalCost)
				if tc.name != "range on unique suffix" {
					require.Equal(t, int64(math.Round(tc.mean)), lookup.RowsExamined)
				}
				if tc.unique && tc.name == "range on unique suffix" {
					require.NotEqual(t, string(AccessMethodIndexEqRef), lookup.Details["access_method"])
				}
				require.Equal(t, tc.prefix, lookup.Details["equality_prefix"])
				require.Equal(t, tc.basis, lookup.Details["ref_fanout_basis"])
				require.Equal(t, tc.mean, lookup.Details["mean_rows_per_key"])
				require.Equal(t, existing.Name, lookup.Details["index_used"])
				if withReverse {
					require.Equal(t, previous.OutputRows, plan.OutputRows)
					require.InDelta(t, previous.TotalCost, plan.TotalCost, 1e-9)
				}
				previous = plan
			}
		})
	}
}

func TestBoundRefFractionalFanoutAndAlternativeReadWork(t *testing.T) {
	b, q, design, _ := looseScanFixture(t, "", "d.age=2", 500, true)
	sub := q.Subqueries[0]
	inner := sub.Query.Tables[0]
	td := design.Tables[tableKey("users")]
	for _, ndv := range []int64{333, 250, 200} {
		index := db.NewVirtualIndex("users", "a", []string{"city"}, &db.IndexStats{PrefixCardinalities: []int64{ndv}})
		td.ExistingIndexes = []*db.VirtualIndex{index}
		td.AddedIndexes = nil
		plan, _, _, _ := b.chooseParameterizedLookup(inner, sub.Correlations, nil, design, &PlanNode{}, RecommendationOptimizeOptions(), 0, nil)
		mean := 1000 / float64(ndv)
		t.Logf("NDV=%d avg=%.6f displayed=%d unit=%.6f", ndv, mean, plan.RowsExamined, plan.TotalCost)
		require.Equal(t, int64(math.Round(mean)), plan.RowsExamined)
		require.InDelta(t, mean, plan.Details["mean_rows_per_key"], 1e-9)
	}
	// The first column can be either a literal or a supplier lookup. Both
	// complete tuples match the same records; denser index leaves cost less.
	wide := db.NewVirtualIndex("users", "wide", []string{"city", "age"}, &db.IndexStats{PrefixCardinalities: []int64{100, 200}, LeafPages: 400, KeyLength: 8})
	wide.Exist = true
	dense := db.NewVirtualIndex("users", "dense", []string{"age", "city"}, &db.IndexStats{PrefixCardinalities: []int64{10, 1000}, LeafPages: 10, KeyLength: 8})
	td.ExistingIndexes = []*db.VirtualIndex{wide}
	td.AddedIndexes = nil
	price := func() *PlanNode {
		p, _, _, _ := b.chooseParameterizedLookup(inner, sub.Correlations, nil, design, &PlanNode{}, RecommendationOptimizeOptions(), 2, nil)
		return p
	}
	baseline := price()
	td.AddedIndexes = []*db.VirtualIndex{dense}
	after := price()
	t.Logf("wide=%v rows=%d %.6f winner=%v rows=%d %.6f", baseline.Details["index_used"], baseline.RowsExamined, baseline.TotalCost, after.Details["index_used"], after.RowsExamined, after.TotalCost)
	require.Equal(t, int64(5), baseline.RowsExamined)
	require.Equal(t, baseline.RowsExamined, after.RowsExamined)
	require.Equal(t, "equivalent_tuple_ndv", after.Details["ref_fanout_basis"])
	require.InDelta(t, 5.0, after.Details["mean_rows_per_key"], 1e-9)
	require.Equal(t, dense.Name, after.Details["index_used"])
	require.Less(t, after.TotalCost, baseline.TotalCost)
}

func TestBoundRefFullWidthAndNullableEquality(t *testing.T) {
	b, q, design, _ := looseScanFixture(t, "", "d.age=2", 500, true)
	s := q.Subqueries[0]
	table := s.Query.Tables[0]
	info := b.tableInfoForLogical(table)
	idx := db.NewVirtualIndex("users", "u", []string{"city"}, &db.IndexStats{IsUnique: true})
	idx.Exist = true
	td := design.Tables[tableKey("users")]
	td.ExistingIndexes = []*db.VirtualIndex{idx}
	td.AddedIndexes = nil
	for _, tc := range []struct {
		name     string
		op       parser.Op
		nullable bool
		method   AccessMethod
	}{
		{"ordinary_equality_rejects_null", parser.OpEQ, true, AccessMethodIndexEqRef},
		{"nullsafe_nonnull_unique", parser.OpNullEQ, false, AccessMethodIndexEqRef},
		{"nullsafe_nullable_unique_with_many_nulls", parser.OpNullEQ, true, AccessMethodTableScan},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info.GetColumn("city").IsNullable = tc.nullable
			info.GetColumn("id").IsNullable = true
			stmt := testParseSQLToNode(t, "SELECT p.id FROM users p JOIN users d ON d.city "+map[parser.Op]string{parser.OpEQ: "=", parser.OpNullEQ: "<=>"}[tc.op]+" p.id")
			vt, err := explain.NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
			require.NoError(t, err)
			query, err := BuildLogicalQuery(stmt, vt)
			require.NoError(t, err)
			require.Equal(t, tc.op, query.Joins[0].Op)
			result, _, _, _ := b.chooseParameterizedLookup(query.Tables[1], query.Joins, nil, design, &PlanNode{OutputRows: 1000, RowsExamined: 1000}, RecommendationOptimizeOptions(), 0, nil)
			require.Equal(t, string(tc.method), result.Details["access_method"])
		})
	}
	wide := db.NewVirtualIndex("users", "persisted", []string{"age", "city"}, &db.IndexStats{PrefixCardinalities: []int64{10, 200}})
	wide.Exist = true
	hyp := db.NewVirtualIndex("users", "hyp", []string{"city", "age"}, &db.IndexStats{PrefixCardinalities: []int64{100, 1000}})
	td.ExistingIndexes = []*db.VirtualIndex{wide}
	td.AddedIndexes = []*db.VirtualIndex{hyp}
	price := func() refFanout { return equivalentRefFanout(info, hyp, 2, td, refPrefixFanout(info, hyp, 2)) }
	require.Equal(t, 5.0, price().mean)
	// An older string catalog can describe distinct truncated prefixes.
	// Those counts do not establish the NDV of the full text tuple.
	info.GetColumn("age").DataType = "varchar"
	require.Equal(t, 1.0, price().mean)
}

func TestRefReadCostAtExtremeStats(t *testing.T) {
	info := populationFixtureInfo("orders", 1000, "id")
	index := db.NewVirtualIndex("orders", "ix", []string{"id"}, &db.IndexStats{KeyLength: math.MaxInt64})
	ctx := NewCostContext(nil)
	ctx.wholeQueryCost = true
	ctx.Cost.IOBlockReadCost = 0
	require.Equal(t, 5*ctx.Cost.MemoryBlockReadCost, refReadCost(ctx, info, index, 5, true))
	index.Statistics.LeafPages = math.MaxInt64
	require.Zero(t, refReadCost(ctx, info, index, 5, true), "an overflowing enormous index is not resident")
	info.Stats.TotalPages = math.MaxInt64
	require.Zero(t, refReadCost(ctx, info, index, 5, false))
}

func TestBoundRefPricesSuppliedValueInsteadOfKeyAverage(t *testing.T) {
	// One row for each of 100 keys, then another 900 for key 7.
	var counts [100]int
	for i := range counts {
		counts[i]++
	}
	for i := 0; i < 900; i++ {
		counts[7]++
	}
	for _, tc := range []struct {
		name, where string
		rate        float64
		want        int64
		basis       string
	}{
		{"hot supplied key", "p.age=7 AND ", 1, 901, "bound_value_histogram"},
		{"cold supplied key", "p.age=2 AND ", 1, 1, "bound_value_histogram"},
		{"absent supplied key", "p.age=100 AND ", 1, 0, "bound_value_histogram"},
		{"partial distribution", "p.age=7 AND ", 0.1, 10, "index_prefix_ndv"},
		{"unknown supplied value", "", 1, 10, "index_prefix_ndv"},
		{"wrong histogram column", "p.age=7 AND ", 1, 10, "index_prefix_ndv"},
		{"malformed singleton upper", "p.age=7 AND ", 1, 10, "index_prefix_ndv"},
		{"inconsistent NULL evidence", "p.age=7 AND ", 1, 10, "index_prefix_ndv"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := populationFixtureInfo("users", 1000, "id", "age", "city")
			info.Stats.OptimizerSwitches = db.ParseOptimizerSwitch("semijoin=off")
			h := &db.Histogram{DataType: "numeric", HistogramType: "singleton", SamplingRate: tc.rate}
			n := 0
			for key, f := range counts {
				n += f
				h.Buckets = append(h.Buckets, db.HistogramBucket{LowerBound: int64(key), UpperBound: int64(key), Frequency: float64(n) / 1000, DistinctCount: 1})
			}
			switch tc.name {
			case "wrong histogram column":
				h.ColumnName = "id"
			case "malformed singleton upper":
				h.Buckets[7].UpperBound = int64(8)
			case "inconsistent NULL evidence":
				info.Stats.Columns = []*db.ColumnStats{{Name: "city", NullCount: 1}}
				info.Stats.InitColumnsMap()
			}
			info.Stats.Histograms = map[string]*db.Histogram{"city": h}
			infos := keyedTableInfos(map[string]*db.TableInfo{"users": info})
			b := NewInternalWhatIfBackend(nil, infos)
			d := NewPhysicalDesign(infos)
			idx := db.NewVirtualIndex("users", "city", []string{"city"}, &db.IndexStats{PrefixCardinalities: []int64{100}})
			d.Tables[tableKey("users")].ExistingIndexes = []*db.VirtualIndex{idx}
			stmt := testParseSQLToNode(t, "SELECT p.id FROM users p WHERE "+tc.where+"EXISTS (SELECT 1 FROM users d WHERE d.city=p.age)")
			vt, err := explain.NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
			require.NoError(t, err)
			q, err := BuildLogicalQuery(stmt, vt)
			require.NoError(t, err)
			result, err := b.Optimize(context.Background(), q, d, RecommendationOptimizeOptions())
			require.NoError(t, err)
			ref := findCorrelatedSubqueryTestPlanNode(result.Root, PlanParameterizedLookup)
			require.NotNil(t, ref, "%s", result.Root)
			require.Equal(t, tc.want, ref.OutputRows)
			require.Equal(t, max(tc.want, 1), ref.RowsExamined)
			require.Equal(t, tc.basis, ref.Details["ref_fanout_basis"])
			require.InDelta(t, tc.want, ref.Details["mean_rows_per_key"], 1e-9)
			require.Positive(t, ref.TotalCost)
		})
	}
}

func TestNestedPlanRequiresBoundOrder(t *testing.T) {
	tables, parse, _ := newNestedProbeFixture(t)
	b := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
	t.Run("fixed column belongs to another occurrence", func(t *testing.T) {
		q, _ := parse(nestedProbeEvidenceSQL)
		outer := VirtualRelationKey(q.Tables[0].Node)
		inner := VirtualRelationKey(q.Subqueries[0].Query.Tables[0].Node)
		root := &PlanNode{Operator: PlanNestedLoopJoin, OutputRows: 10, RowsExamined: 20}
		root.Properties.Ordering = []OrderKey{
			{Table: inner, Column: "tenant_id", Direction: "ASC"},
			{Table: outer, Column: "id", Direction: "ASC"},
		}
		finished := b.finishNestedExistsPlan(q, root)
		require.Equal(t, PlanSort, finished.Children[0].Operator)
	})
	for _, tc := range []struct {
		order                  string
		columns                []string
		direction              string
		sameOccurrence, sorted bool
	}{
		{"c.id", []string{"id"}, "ASC", true, false},
		{"c.tenant_id,c.id", []string{"id"}, "ASC", true, false},
		{"c.email", []string{"id"}, "ASC", true, true},
		{"c.id DESC", []string{"id"}, "ASC", true, true},
		{"c.id, c.email", []string{"id"}, "ASC", true, false},
		{"c.tier,c.email", []string{"tier"}, "ASC", true, true},
		{"c.id", []string{"id"}, "ASC", false, true},
	} {
		t.Run(tc.order, func(t *testing.T) {
			q, _ := parse(strings.Replace(nestedProbeEvidenceSQL, "ORDER BY c.id", "ORDER BY "+tc.order, 1))
			relation := VirtualRelationKey(q.Tables[0].Node)
			if !tc.sameOccurrence {
				relation = VirtualRelationKey(q.Subqueries[0].Query.Tables[0].Node)
			}
			root := &PlanNode{Operator: PlanNestedLoopJoin, TotalCost: 12, OutputRows: 10, RowsExamined: 20}
			for _, col := range tc.columns {
				root.Properties.Ordering = append(root.Properties.Ordering, OrderKey{Table: relation, Column: col, Direction: tc.direction})
			}
			finished := b.finishNestedExistsPlan(q, root)
			require.Equal(t, tc.sorted, finished.Children[0].Operator == PlanSort)
			if tc.sorted {
				require.Equal(t, root.RowsExamined, finished.RowsExamined)
				require.Greater(t, finished.TotalCost, root.TotalCost)
			}
		})
	}
}
