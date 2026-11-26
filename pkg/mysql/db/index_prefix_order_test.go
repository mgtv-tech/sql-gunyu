package db

import (
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSampledIndexPrefixOrderWithCatalogAndSampleMarginals(t *testing.T) {
	// The population has 2,000 groups of 50 rows. The first 200 groups
	// share one value; all other rows carry distinct values. A block sample
	// sees two rows from each shared-value group and 500 singletons.
	const totalRows = 100000
	var rows []map[string]any
	for group := 0; group < 200; group++ {
		for rep := 0; rep < 2; rep++ {
			rows = append(rows, map[string]any{"group_id": strconv.Itoa(group), "value": "0"})
		}
	}
	for group := 200; group < 700; group++ {
		value := (group-200)*50 + 1
		rows = append(rows, map[string]any{"group_id": strconv.Itoa(group), "value": strconv.Itoa(value)})
	}
	pages := []*PageSample{{Rows: rows, RecordCount: len(rows)}}
	cols := []*TableColumnMeta{
		{Name: "group_id", NameL: "group_id", DataType: "varchar", DataTypeClass: ColumnDataTypeString},
		{Name: "value", NameL: "value", DataType: "varchar", DataTypeClass: ColumnDataTypeString},
	}
	stats := &TableStats{
		TotalRows: totalRows, TotalPages: 1000, PageSamples: pages,
		Columns: calculateColumnStatsFromPagesForRows(pages, cols, totalRows),
	}
	stats.InitColumnsMap()
	indexes := []*TableIndexMeta{{Name: "idx_grp", Columns: []*IndexColMeta{{
		ColumnName: "group_id", ColumnNameL: "group_id", Cardinality: 2000, indexType: "BTREE", fullWidth: true,
	}}}}
	calibrateColumnStatsWithCatalogIndexes(stats, &TableMeta{Rows: totalRows, Columns: cols}, indexes)
	group := stats.GetColumnStats("group_id")
	value := stats.GetColumnStats("value")
	require.True(t, group.catalogAnchored)
	require.Equal(t, int64(2000), group.DistinctCount)
	require.False(t, value.catalogAnchored)
	require.Greater(t, value.DistinctCount, group.DistinctCount)

	byGroup := sampledIndexPrefixes([]string{"group_id", "value"}, stats)
	byValue := sampledIndexPrefixes([]string{"value", "group_id"}, stats)
	require.Len(t, byGroup, 2)
	require.Len(t, byValue, 2)
	require.Equal(t, group.DistinctCount, byGroup[0])
	require.Equal(t, value.DistinctCount, byValue[0])
	require.Equal(t, byValue[1], byGroup[1], "same sample and same complete tuples")
	// The sample has 200 duplicate pairs and 500 singleton tuples. The
	// frequency estimate is below the value marginal, and every repeated
	// group matches just one value. Neither source raises the marginal floor.
	require.Equal(t, value.DistinctCount, byGroup[1])
}

func TestSampledIndexPrefixWideSubsetBudget(t *testing.T) {
	names := []string{"a", "b", "c", "d", "e", "f", "g", "row_id"}
	const totalRows = 1000
	var rows []map[string]any
	exactSeven := make(map[[2]int]bool)
	for id := 0; id < totalRows; id++ {
		firstSix, seventh := id%100, id%100
		if id >= 200 && id < 217 {
			seventh++
		}
		exactSeven[[2]int{firstSix, seventh}] = true
		if id == 0 || id == 1 || id == 100 {
			rows = append(rows, map[string]any{
				"a": firstSix, "b": firstSix, "c": firstSix, "d": firstSix,
				"e": firstSix, "f": firstSix, "g": seventh, "row_id": id,
			})
		}
	}
	require.Len(t, exactSeven, 117)
	stats := &TableStats{TotalRows: totalRows, TotalPages: 100, PageSamples: []*PageSample{{Rows: rows}}}
	meta := &TableMeta{}
	parts := make([]*IndexColMeta, 0, len(names))
	for i, name := range names {
		domain := int64(100)
		if name == "row_id" {
			domain = totalRows
		}
		stats.Columns = append(stats.Columns, &ColumnStats{Name: name, DistinctCount: domain})
		meta.Columns = append(meta.Columns, &TableColumnMeta{Name: name, NameL: name, DataType: "int"})
		parts = append(parts, &IndexColMeta{ColumnName: name, ColumnNameL: name, SeqInIndex: i + 1, fullWidth: true})
	}
	stats.InitColumnsMap()
	// Two sampled values (one repeated) leave unseen tuples possible in
	// every subset. Check the budget boundary with and without a catalog.
	for _, width := range []int{5, 6, 7} {
		order := slices.Clone(names[:width])
		want := []int64{100, 100, 100, 100, 100, 100}[:min(width, 6)]
		require.Equal(t, want, sampledIndexPrefixes(order, stats), "width %d", width)
		slices.Reverse(order)
		require.Equal(t, want, sampledIndexPrefixes(order, stats), "reversed width %d", width)
	}
	withGap := []int64{100, 100, 100, 100, 100, 100, 0, totalRows}
	require.Equal(t, withGap, sampledIndexPrefixes(names, stats))
	reordered := slices.Clone(names)
	slices.Reverse(reordered[:7])
	require.Equal(t, withGap, sampledIndexPrefixes(reordered, stats))
	hypothetical, err := CreateVirtualIndex("t", names, stats, false)
	require.NoError(t, err)
	require.Equal(t, withGap, hypothetical.Statistics.PrefixCardinalities)
	require.EqualValues(t, totalRows, hypothetical.Statistics.Cardinality)

	// An actual full-width index supplies the missing seventh prefix. Both
	// entry points must keep the direct eighth-prefix evidence independently.
	parts[6].Cardinality = int64(len(exactSeven))
	catalog := []*TableIndexMeta{{Name: "existing", Columns: parts}}
	stats.Indexes = convertToIndexStats(catalog, stats, meta)
	require.Len(t, stats.Indexes, 1)
	filled := slices.Clone(withGap)
	filled[6] = int64(len(exactSeven))
	require.Equal(t, filled, stats.Indexes[0].PrefixCardinalities)
	require.EqualValues(t, totalRows, stats.Indexes[0].Cardinality)
	hypothetical, err = CreateVirtualIndex("t", names, stats, false)
	require.NoError(t, err)
	require.Equal(t, filled, hypothetical.Statistics.PrefixCardinalities)
	require.EqualValues(t, totalRows, hypothetical.Statistics.Cardinality)

	// Make the eighth estimate smaller than the table so a catalog estimate
	// inside (0, TotalRows] can conflict with either known neighbor.
	// All rows witnessing the duplicated tuple agree on the eighth part.
	stats.Columns[7].DistinctCount = 500
	for _, row := range rows {
		row["row_id"] = row["a"]
	}
	withGap[7] = 500
	require.Equal(t, withGap, sampledIndexPrefixes(names, stats))
	for _, stale := range []int64{17, 800} {
		t.Run("inconsistent_catalog_"+strconv.FormatInt(stale, 10), func(t *testing.T) {
			t.Run("existing", func(t *testing.T) {
				parts[6].Cardinality = stale
				existing := convertToIndexStats(catalog, stats, meta)
				require.Equal(t, withGap, existing[0].PrefixCardinalities)
				require.Equal(t, int64(500), existing[0].Cardinality)
			})
			t.Run("virtual", func(t *testing.T) {
				// Model a previously captured catalog prefix, independently
				// of whether current catalog conversion accepts the value.
				captured := *stats.Indexes[0]
				captured.PrefixCardinalities = slices.Clone(withGap[:7])
				captured.PrefixCardinalities[6] = stale
				table := *stats
				table.Indexes = []*IndexStats{&captured}
				candidate, err := CreateVirtualIndex("t", names, &table, false)
				require.NoError(t, err)
				require.Equal(t, withGap, candidate.Statistics.PrefixCardinalities)
				require.Equal(t, int64(500), candidate.Statistics.Cardinality)
			})
		})
	}

	t.Run("stale catalog after last sampled prefix", func(t *testing.T) {
		parts[6].Cardinality = 17
		shortKey := []*TableIndexMeta{{Name: "short_key", Columns: parts[:7]}}
		want := withGap[:6]
		existing := convertToIndexStats(shortKey, stats, meta)
		require.Equal(t, want, existing[0].PrefixCardinalities)
		require.Zero(t, existing[0].Cardinality)
		captured := *stats.Indexes[0]
		captured.PrefixCardinalities = append(slices.Clone(want), 17)
		table := *stats
		table.Indexes = []*IndexStats{&captured}
		candidate, err := CreateVirtualIndex("t", names[:7], &table, false)
		require.NoError(t, err)
		require.Equal(t, want, candidate.Statistics.PrefixCardinalities)
		require.Zero(t, candidate.Statistics.Cardinality)
	})
}

func TestSampledIndexPrefixWideCompleteRows(t *testing.T) {
	names := []string{"a", "b", "c", "d", "e", "f", "g"}
	var rows []map[string]any
	for i := 0; i < 20; i++ {
		row := make(map[string]any, len(names))
		for col, name := range names {
			row[name] = (i % 4) >> (col % 2) & 1
		}
		rows = append(rows, row)
	}
	stats := &TableStats{TotalRows: 20, TotalPages: 1, PageSamples: []*PageSample{{Rows: rows}}}
	// Both low bits occur together in all four combinations. The remaining
	// key parts repeat a bit, so the entire observed table has four keys.
	for _, order := range [][]string{names, {"f", "e", "d", "c", "b", "a", "g"}} {
		require.Equal(t, []int64{2, 4, 4, 4, 4, 4, 4}, sampledIndexPrefixes(order, stats))
	}

	// A separately supplied full-population singleton histogram disagrees
	// with these row windows. Counting as many sample entries as TotalRows
	// alone cannot establish distinct row coverage and override the marginal.
	stats.Histograms = map[string]*Histogram{"g": {HistogramType: "singleton", SamplingRate: 1}}
	for i := 0; i < 8; i++ {
		stats.Histograms["g"].Buckets = append(stats.Histograms["g"].Buckets, HistogramBucket{
			LowerBound: i, UpperBound: i, DistinctCount: 1, Frequency: float64(i+1) / 8,
		})
	}
	for _, order := range [][]string{names, {"g", "f", "e", "d", "c", "b", "a"}} {
		prefixes := sampledIndexPrefixes(order, stats)
		require.Len(t, prefixes, 7)
		require.Equal(t, int64(8), prefixes[6], "full-width result must respect the same marginal in either order")
	}
}

func TestSampledIndexPrefixOrderWithThreeColumns(t *testing.T) {
	orders := [][]string{
		{"a", "b", "c"}, {"a", "c", "b"}, {"b", "a", "c"},
		{"b", "c", "a"}, {"c", "a", "b"}, {"c", "b", "a"},
	}
	checkOrders := func(t *testing.T, stats *TableStats, floor int64) int64 {
		t.Helper()
		var joint int64
		for _, order := range orders {
			prefix := sampledIndexPrefixes(order, stats)
			require.Len(t, prefix, 3, "order %v", order)
			require.GreaterOrEqual(t, prefix[1], prefix[0], "order %v", order)
			require.GreaterOrEqual(t, prefix[2], prefix[1], "order %v", order)
			require.GreaterOrEqual(t, prefix[2], floor, "order %v", order)
			if joint == 0 {
				joint = prefix[2]
			}
			require.Equal(t, joint, prefix[2], "order %v", order)
		}
		return joint
	}

	t.Run("proper subset has a higher population estimate", func(t *testing.T) {
		// (0,0) occurs four times. c splits it into two doubletons; all
		// remaining pairs are unique. This changes the frequency evidence
		// for joint estimation without changing any individual marginal.
		var rows []map[string]any
		for _, c := range []int{0, 0, 1, 1} {
			rows = append(rows, map[string]any{"a": 0, "b": 0, "c": c})
		}
		for i := 1; i <= 12; i++ {
			rows = append(rows, map[string]any{"a": i % 10, "b": i / 10, "c": 0})
		}
		stats := &TableStats{
			TotalRows: 1000, TotalPages: 100, PageSamples: []*PageSample{{Rows: rows}},
			Columns: []*ColumnStats{{Name: "a", DistinctCount: 10}, {Name: "b", DistinctCount: 10}, {Name: "c", DistinctCount: 2}},
		}
		pair := sampledIndexPrefixes([]string{"a", "b"}, stats)
		require.Len(t, pair, 2)
		require.Greater(t, pair[1], int64(20), "a,b has more estimated values than either a,c or b,c can have")
		checkOrders(t, stats, pair[1])
	})

	for _, available := range []int{6, 2, 0} {
		t.Run("projected_rows_"+strconv.Itoa(available), func(t *testing.T) {
			rows := []map[string]any{
				{"a": 0, "b": 0}, {"a": 0, "b": 0}, {"a": 0, "b": 0},
				{"a": 0, "b": 1}, {"a": 1, "b": 0}, {"a": 1, "b": 1},
			}
			for _, row := range rows[:available] {
				row["c"] = nil
			}
			stats := &TableStats{TotalRows: 6, TotalPages: 1, PageSamples: []*PageSample{{Rows: rows}}}
			// All rows project a,b: the observed four combinations are exact.
			require.Equal(t, []int64{2, 4}, sampledIndexPrefixes([]string{"a", "b"}, stats))
			if available == 0 {
				require.Equal(t, []int64{2, 4}, sampledIndexPrefixes([]string{"a", "b", "c"}, stats))
				require.Empty(t, sampledIndexPrefixes([]string{"c", "a", "b"}, stats))
				return
			}
			joint := checkOrders(t, stats, 4)
			if available == len(rows) {
				require.Equal(t, int64(4), joint, "a constant NULL component preserves every distinct pair")
			}
		})
	}
}
