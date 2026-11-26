package db

import (
	"context"
	"math"
	"math/rand"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

func buildAnchorTestMeta(rows int64, cols []*TableColumnMeta) *TableMeta {
	return &TableMeta{
		Schema:  "test",
		Name:    "orders",
		Rows:    rows,
		Columns: cols,
	}
}

func TestCatalogAnchorCalibrationAndConditionalOccupancy(t *testing.T) {
	t.Run("periodic PK-block regression anchors user_id and estimates composite (user_id, status) accurately", func(t *testing.T) {
		const (
			totalRows  = 200000
			userDomain = 50000
			statuses   = 4
		)
		cols := []*TableColumnMeta{
			{Name: "id", NameL: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt, PrimaryKey: true},
			{Name: "user_id", NameL: "user_id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt},
			{Name: "status", NameL: "status", DataType: "tinyint", DataTypeClass: ColumnDataTypeInt},
		}
		meta := buildAnchorTestMeta(totalRows, cols)

		// Simulate periodic PK-block sampling where contiguous windows repeat users
		// across 4 cycles (id = 1..200000, user_id = (id % 50000) + 1) and status is
		// deterministic pseudo-random per row in [0, 3].
		rng := rand.New(rand.NewSource(101))
		pages := make([]*PageSample, 0, 20)
		// 20 windows aligned across the 4 periodic blocks so sampled users have
		// repeated occurrences (2-4 times) while still seeing singletons.
		windowStarts := []int{
			0, 1000, 2000, 3000, 4000,
			50000, 51000, 52000, 53000, 54000,
			100000, 101000, 102000, 103000, 104000,
			150000, 151000, 152000, 153000, 154000,
		}
		for w, start := range windowStarts {
			rows := make([]map[string]any, 0, 250)
			for off := 0; off < 250; off++ {
				id := int64(start + off + 1)
				uid := int64((start+off)%userDomain) + 1
				// Add some extra singletons on the last 50 rows of window 19 so
				// sampleSingletons > 0 is guaranteed.
				if w == 19 && off >= 200 {
					uid = int64(40000 + off)
				}
				rows = append(rows, map[string]any{
					"id":      id,
					"user_id": uid,
					"status":  int64(rng.Intn(statuses)),
				})
			}
			pages = append(pages, &PageSample{PageNumber: w + 1, RecordCount: len(rows), Rows: rows})
		}

		indexMeta := []*TableIndexMeta{
			{
				Table: "orders", Name: "PRIMARY",
				Columns: []*IndexColMeta{{
					IndexName: "PRIMARY", ColumnName: "id", ColumnNameL: "id",
					IsPrimary: true, IsUnique: true, SeqInIndex: 1, Cardinality: totalRows,
					indexType: "BTREE", fullWidth: true,
				}},
			},
			{
				Table: "orders", Name: "idx_user_id",
				Columns: []*IndexColMeta{{
					IndexName: "idx_user_id", ColumnName: "user_id", ColumnNameL: "user_id",
					SeqInIndex: 1, Cardinality: userDomain,
					indexType: "BTREE", fullWidth: true,
				}},
			},
		}

		for _, dialect := range []string{"mysql57", "mysql80"} {
			t.Run(dialect, func(t *testing.T) {
				var colStats []*ColumnStats
				var hists map[string]*Histogram
				if dialect == "mysql57" {
					colStats = calculateColumnStatsFromPagesForRows(pages, cols, totalRows)
				} else {
					colStats, hists = calculateColumnStatsWithHistogramForRows(pages, cols, totalRows, DefaultHistogramConfig())
				}
				stats := &TableStats{
					Database:    "test",
					Table:       "orders",
					TotalRows:   totalRows,
					TotalPages:  2000,
					RowsPerPage: 100,
					Columns:     colStats,
					Histograms:  hists,
					PageSamples: pages,
				}
				stats.InitColumnsMap()
				calibrateColumnStatsWithCatalogIndexes(stats, meta, indexMeta)

				userStats := stats.GetColumnStats("user_id")
				require.NotNil(t, userStats)
				require.True(t, userStats.catalogAnchored, "user_id must be catalog anchored")
				require.Equal(t, int64(userDomain), userStats.DistinctCount)

				idStats := stats.GetColumnStats("id")
				require.NotNil(t, idStats)
				require.True(t, idStats.catalogAnchored, "PRIMARY id must be catalog anchored")
				require.Equal(t, int64(totalRows), idStats.DistinctCount)

				statusStats := stats.GetColumnStats("status")
				require.NotNil(t, statusStats)
				require.False(t, statusStats.catalogAnchored, "saturated status with 0 singletons must stay unanchored")
				require.Equal(t, int64(statuses), statusStats.DistinctCount)

				// Expected distinct (user_id, status) = 50000 * 4 * (1 - 0.75^4) = 136718.75
				prefixes := sampledIndexPrefixes([]string{"user_id", "status"}, stats)
				require.Len(t, prefixes, 2)
				require.Equal(t, int64(userDomain), prefixes[0])
				expected := float64(userDomain) * 4.0 * (1.0 - math.Pow(0.75, 4))
				require.InDelta(t, expected, float64(prefixes[1]), expected*0.10,
					"anchored composite (user_id, status) got %d, want ~%.0f", prefixes[1], expected)
			})
		}
	})

	t.Run("qualifying variants: functional dependency, unique within anchor, partial correlation, whale skew", func(t *testing.T) {
		const (
			totalRows  = 200000
			userDomain = 50000
		)
		baseColumns := []*ColumnStats{
			{Name: "user_id", DistinctCount: userDomain, catalogAnchored: true},
			{Name: "country", DistinctCount: 50},
			{Name: "seq", DistinctCount: totalRows},
			{Name: "bucket", DistinctCount: 10},
			{Name: "status", DistinctCount: 4},
		}

		// 1. 1:1 functional dependency: every row of user_id maps to one country -> pColl == 1.0 -> 50000.
		t.Run("functional_dependency", func(t *testing.T) {
			rows := make([]map[string]any, 0, 200)
			for u := 1; u <= 50; u++ {
				for rep := 0; rep < 4; rep++ {
					rows = append(rows, map[string]any{"user_id": int64(u), "country": int64(u % 50)})
				}
			}
			stats := &TableStats{TotalRows: totalRows, TotalPages: 2000, Columns: baseColumns, PageSamples: []*PageSample{{Rows: rows}}}
			prefixes := sampledIndexPrefixes([]string{"user_id", "country"}, stats)
			require.Equal(t, []int64{userDomain, userDomain}, prefixes)
		})

		// 2. Unique within anchor: every row of user_id has a unique seq -> pColl == 0.0 -> TotalRows.
		t.Run("unique_within_anchor", func(t *testing.T) {
			rows := make([]map[string]any, 0, 200)
			seq := int64(1)
			for u := 1; u <= 50; u++ {
				for rep := 0; rep < 4; rep++ {
					rows = append(rows, map[string]any{"user_id": int64(u), "seq": seq})
					seq++
				}
			}
			stats := &TableStats{TotalRows: totalRows, TotalPages: 2000, Columns: baseColumns, PageSamples: []*PageSample{{Rows: rows}}}
			prefixes := sampledIndexPrefixes([]string{"user_id", "seq"}, stats)
			require.Equal(t, []int64{userDomain, totalRows}, prefixes)
		})

		// 3. Partial correlation (A,A,B,B per user across a full 200,000-row table,
		// with 10 global bucket values so maxKeys=200,000 does not cap the result):
		// true joint NDV enumerated over the whole table is exactly 100,000 (50,000 * 2).
		t.Run("partial_correlation_against_enumerated_ground_truth", func(t *testing.T) {
			type pair struct{ u, b int64 }
			rngOrder := rand.New(rand.NewSource(42))
			perUser := make([][4]int64, userDomain)
			for u := 0; u < userDomain; u++ {
				a := int64((u * 2) % 10)
				b := int64((u*2 + 1) % 10)
				vals := [4]int64{a, a, b, b}
				rngOrder.Shuffle(4, func(i, j int) { vals[i], vals[j] = vals[j], vals[i] })
				perUser[u] = vals
			}
			fullTable := make([]pair, totalRows)
			trueSet := make(map[pair]struct{}, 100000)
			for i := 0; i < totalRows; i++ {
				uIdx := i % userDomain
				rep := i / userDomain
				p := pair{int64(uIdx + 1), perUser[uIdx][rep]}
				fullTable[i] = p
				trueSet[p] = struct{}{}
			}
			trueDistinct := int64(len(trueSet))
			require.Equal(t, int64(100000), trueDistinct)

			// Draw 20x1000 PK-ordered blocks across the complete table.
			rng := rand.New(rand.NewSource(77))
			const strata, block = 20, 1000
			step := totalRows / strata
			pages := make([]*PageSample, 0, strata)
			for s := 0; s < strata; s++ {
				start := s*step + rng.Intn(step-block)
				rows := make([]map[string]any, block)
				for off := 0; off < block; off++ {
					p := fullTable[start+off]
					rows[off] = map[string]any{"user_id": p.u, "bucket": p.b}
				}
				pages = append(pages, &PageSample{PageNumber: s + 1, RecordCount: block, Rows: rows})
			}
			stats := &TableStats{TotalRows: totalRows, TotalPages: 2000, Columns: baseColumns, PageSamples: pages}
			prefixes := sampledIndexPrefixes([]string{"user_id", "bucket"}, stats)
			require.Len(t, prefixes, 2)
			require.InDelta(t, float64(trueDistinct), float64(prefixes[1]), float64(trueDistinct)*0.25,
				"joint NDV %d drifted too far from enumerated ground truth %d", prefixes[1], trueDistinct)
		})

		// 4. Whale skew: 1 whale user has 500 identical-status rows (pColl=1.0),
		// while 199 normal users each have 4 rows with 4 distinct statuses (pColl=0.0).
		// Group-averaged pColl = 1/200 = 0.005 (NOT ~1.0 as pair-weighting would yield).
		t.Run("whale_skew_does_not_dominate_group_average", func(t *testing.T) {
			rows := make([]map[string]any, 0, 1300)
			for i := 0; i < 500; i++ {
				rows = append(rows, map[string]any{"user_id": int64(1), "status": int64(0)})
			}
			for u := 2; u <= 200; u++ {
				for s := 0; s < 4; s++ {
					rows = append(rows, map[string]any{"user_id": int64(u), "status": int64(s)})
				}
			}
			stats := &TableStats{TotalRows: totalRows, TotalPages: 2000, Columns: baseColumns, PageSamples: []*PageSample{{Rows: rows}}}
			prefixes := sampledIndexPrefixes([]string{"user_id", "status"}, stats)
			require.Len(t, prefixes, 2)
			// With 200 repeated groups (rRep=1.0, w≈0.93) and pColl=0.005, estimate stays
			// well above the 50,000 whale-collapsed floor.
			require.Greater(t, prefixes[1], int64(160000))
			require.LessOrEqual(t, prefixes[1], int64(totalRows))
		})
	})

	t.Run("counterexamples reject ineligible catalog anchors", func(t *testing.T) {
		mkSample := func(col string, n int, withNull bool) []*PageSample {
			rows := make([]map[string]any, 0, n)
			for i := 1; i <= n; i++ {
				if withNull && i == 1 {
					rows = append(rows, map[string]any{col: nil})
					continue
				}
				// Half singletons, half doubletons so sampleSingletons > 0.
				val := int64(i)
				if i > n/2 {
					val = int64(i - n/4)
				}
				rows = append(rows, map[string]any{col: val})
			}
			return []*PageSample{{PageNumber: 1, RecordCount: len(rows), Rows: rows}}
		}

		// 1. Prefix index on varchar must NOT anchor.
		t.Run("prefix_index_rejected", func(t *testing.T) {
			col := &TableColumnMeta{Name: "code", NameL: "code", DataType: "varchar", DataTypeClass: ColumnDataTypeString}
			meta := buildAnchorTestMeta(100000, []*TableColumnMeta{col})
			pages := mkSample("code", 100, false)
			colStats := calculateColumnStatsFromPagesForRows(pages, []*TableColumnMeta{col}, 100000)
			before := colStats[0].DistinctCount
			stats := &TableStats{TotalRows: 100000, Columns: colStats, PageSamples: pages}
			stats.InitColumnsMap()
			calibrateColumnStatsWithCatalogIndexes(stats, meta, []*TableIndexMeta{{
				Name: "idx_code_prefix",
				Columns: []*IndexColMeta{{
					ColumnName: "code", ColumnNameL: "code", Cardinality: 50000,
					indexType: "BTREE", fullWidth: false, prefixOnly: true,
				}},
			}})
			require.False(t, colStats[0].catalogAnchored)
			require.Equal(t, before, colStats[0].DistinctCount)
		})

		// 2. FULLTEXT, SPATIAL, expression, and invisible indexes must NOT anchor.
		for _, tc := range []struct {
			name string
			part *IndexColMeta
		}{
			{"fulltext", &IndexColMeta{ColumnName: "k", ColumnNameL: "k", Cardinality: 50000, indexType: "FULLTEXT", fullWidth: true}},
			{"spatial", &IndexColMeta{ColumnName: "k", ColumnNameL: "k", Cardinality: 50000, indexType: "SPATIAL", fullWidth: true}},
			{"expression", &IndexColMeta{ColumnName: "k", ColumnNameL: "k", Cardinality: 50000, indexType: "BTREE", isExpression: true, fullWidth: true}},
			{"invisible", &IndexColMeta{ColumnName: "k", ColumnNameL: "k", Cardinality: 50000, indexType: "BTREE", invisible: true, fullWidth: true}},
		} {
			t.Run(tc.name+"_rejected", func(t *testing.T) {
				col := &TableColumnMeta{Name: "k", NameL: "k", DataType: "bigint", DataTypeClass: ColumnDataTypeInt}
				meta := buildAnchorTestMeta(100000, []*TableColumnMeta{col})
				pages := mkSample("k", 100, false)
				colStats := calculateColumnStatsFromPagesForRows(pages, []*TableColumnMeta{col}, 100000)
				before := colStats[0].DistinctCount
				stats := &TableStats{TotalRows: 100000, Columns: colStats, PageSamples: pages}
				stats.InitColumnsMap()
				calibrateColumnStatsWithCatalogIndexes(stats, meta, []*TableIndexMeta{{Name: "idx_" + tc.name, Columns: []*IndexColMeta{tc.part}}})
				require.False(t, colStats[0].catalogAnchored)
				require.Equal(t, before, colStats[0].DistinctCount)
			})
		}

		// 3. Stale catalog cardinality (< observedDistinct) or > TotalRows must NOT anchor.
		t.Run("stale_or_out_of_bounds_cardinality_rejected", func(t *testing.T) {
			col := &TableColumnMeta{Name: "k", NameL: "k", DataType: "bigint", DataTypeClass: ColumnDataTypeInt}
			meta := buildAnchorTestMeta(100000, []*TableColumnMeta{col})
			pages := mkSample("k", 100, false)
			colStats := calculateColumnStatsFromPagesForRows(pages, []*TableColumnMeta{col}, 100000)
			before := colStats[0].DistinctCount
			stats := &TableStats{TotalRows: 100000, Columns: colStats, PageSamples: pages}
			stats.InitColumnsMap()
			calibrateColumnStatsWithCatalogIndexes(stats, meta, []*TableIndexMeta{
				{Name: "idx_stale", Columns: []*IndexColMeta{{ColumnName: "k", ColumnNameL: "k", Cardinality: 10, indexType: "BTREE", fullWidth: true}}},
				{Name: "idx_huge", Columns: []*IndexColMeta{{ColumnName: "k", ColumnNameL: "k", Cardinality: 200000, indexType: "BTREE", fullWidth: true}}},
			})
			require.False(t, colStats[0].catalogAnchored)
			require.Equal(t, before, colStats[0].DistinctCount)
		})

		// 4. Nullable column with observed NULLs must NOT anchor.
		t.Run("nullable_with_nulls_rejected", func(t *testing.T) {
			col := &TableColumnMeta{Name: "k", NameL: "k", DataType: "bigint", DataTypeClass: ColumnDataTypeInt, IsNullable: true}
			meta := buildAnchorTestMeta(100000, []*TableColumnMeta{col})
			pages := mkSample("k", 100, true)
			colStats := calculateColumnStatsFromPagesForRows(pages, []*TableColumnMeta{col}, 100000)
			before := colStats[0].DistinctCount
			stats := &TableStats{TotalRows: 100000, Columns: colStats, PageSamples: pages}
			stats.InitColumnsMap()
			calibrateColumnStatsWithCatalogIndexes(stats, meta, []*TableIndexMeta{{
				Name:    "idx_k",
				Columns: []*IndexColMeta{{ColumnName: "k", ColumnNameL: "k", Cardinality: 50000, indexType: "BTREE", fullWidth: true}},
			}})
			require.False(t, colStats[0].catalogAnchored)
			require.Equal(t, before, colStats[0].DistinctCount)
		})

		// 5. Conflicting catalog indexes (> 2x ratio) must NOT anchor; <= 2x takes median.
		t.Run("conflicting_catalog_indexes_over_2x_rejected", func(t *testing.T) {
			col := &TableColumnMeta{Name: "k", NameL: "k", DataType: "bigint", DataTypeClass: ColumnDataTypeInt}
			meta := buildAnchorTestMeta(100000, []*TableColumnMeta{col})
			pages := mkSample("k", 100, false)
			colStats := calculateColumnStatsFromPagesForRows(pages, []*TableColumnMeta{col}, 100000)
			before := colStats[0].DistinctCount
			stats := &TableStats{TotalRows: 100000, Columns: colStats, PageSamples: pages}
			stats.InitColumnsMap()
			calibrateColumnStatsWithCatalogIndexes(stats, meta, []*TableIndexMeta{
				{Name: "idx_low", Columns: []*IndexColMeta{{ColumnName: "k", ColumnNameL: "k", Cardinality: 10000, indexType: "BTREE", fullWidth: true}}},
				{Name: "idx_high", Columns: []*IndexColMeta{{ColumnName: "k", ColumnNameL: "k", Cardinality: 25000, indexType: "BTREE", fullWidth: true}}},
			})
			require.False(t, colStats[0].catalogAnchored)
			require.Equal(t, before, colStats[0].DistinctCount)

			// Consistent within 2x: [12000, 15000, 20000] -> median 15000.
			calibrateColumnStatsWithCatalogIndexes(stats, meta, []*TableIndexMeta{
				{Name: "idx_c", Columns: []*IndexColMeta{{ColumnName: "k", ColumnNameL: "k", Cardinality: 20000, indexType: "BTREE", fullWidth: true}}},
				{Name: "idx_a", Columns: []*IndexColMeta{{ColumnName: "k", ColumnNameL: "k", Cardinality: 12000, indexType: "BTREE", fullWidth: true}}},
				{Name: "idx_b", Columns: []*IndexColMeta{{ColumnName: "k", ColumnNameL: "k", Cardinality: 15000, indexType: "BTREE", fullWidth: true}}},
			})
			require.True(t, colStats[0].catalogAnchored)
			require.Equal(t, int64(15000), colStats[0].DistinctCount)
		})

		// 6. Full-table sample must NOT anchor.
		t.Run("full_table_sample_rejected", func(t *testing.T) {
			col := &TableColumnMeta{Name: "k", NameL: "k", DataType: "bigint", DataTypeClass: ColumnDataTypeInt}
			meta := buildAnchorTestMeta(100, []*TableColumnMeta{col})
			pages := mkSample("k", 100, false)
			colStats := calculateColumnStatsFromPagesForRows(pages, []*TableColumnMeta{col}, 100)
			before := colStats[0].DistinctCount
			stats := &TableStats{TotalRows: 100, Columns: colStats, PageSamples: pages}
			stats.InitColumnsMap()
			calibrateColumnStatsWithCatalogIndexes(stats, meta, []*TableIndexMeta{{
				Name:    "idx_k",
				Columns: []*IndexColMeta{{ColumnName: "k", ColumnNameL: "k", Cardinality: 90, indexType: "BTREE", fullWidth: true}},
			}})
			require.False(t, colStats[0].catalogAnchored)
			require.Equal(t, before, colStats[0].DistinctCount)
		})

		// 7. Full-population singleton histogram must NOT anchor.
		t.Run("full_singleton_histogram_rejected", func(t *testing.T) {
			col := &TableColumnMeta{Name: "k", NameL: "k", DataType: "bigint", DataTypeClass: ColumnDataTypeInt}
			meta := buildAnchorTestMeta(100000, []*TableColumnMeta{col})
			pages := mkSample("k", 100, false)
			colStats := calculateColumnStatsFromPagesForRows(pages, []*TableColumnMeta{col}, 100000)
			before := colStats[0].DistinctCount
			stats := &TableStats{
				TotalRows:   100000,
				Columns:     colStats,
				PageSamples: pages,
				Histograms: map[string]*Histogram{
					"k": {HistogramType: "singleton", SamplingRate: 1, Buckets: []HistogramBucket{{LowerBound: 1, UpperBound: 1, Frequency: 1, DistinctCount: 1}}},
				},
			}
			stats.InitColumnsMap()
			calibrateColumnStatsWithCatalogIndexes(stats, meta, []*TableIndexMeta{{
				Name:    "idx_k",
				Columns: []*IndexColMeta{{ColumnName: "k", ColumnNameL: "k", Cardinality: 50000, indexType: "BTREE", fullWidth: true}},
			}})
			require.False(t, colStats[0].catalogAnchored)
			require.Equal(t, before, colStats[0].DistinctCount)
		})

		// 8. Too few repeated anchor groups (< minGroups) falls back to WOR bounded by anchorCard.
		t.Run("below_min_groups_falls_back_cleanly", func(t *testing.T) {
			rows := make([]map[string]any, 0, 100)
			// Only 3 repeated anchor groups (< minGroups=20 for anchorCard=50000).
			for i := 1; i <= 94; i++ {
				rows = append(rows, map[string]any{"user_id": int64(i), "status": int64(i % 4)})
			}
			for g := 1; g <= 3; g++ {
				rows = append(rows,
					map[string]any{"user_id": int64(1000 + g), "status": int64(0)},
					map[string]any{"user_id": int64(1000 + g), "status": int64(1)},
				)
			}
			stats := &TableStats{
				TotalRows:  200000,
				TotalPages: 2000,
				Columns: []*ColumnStats{
					{Name: "user_id", DistinctCount: 50000, catalogAnchored: true},
					{Name: "status", DistinctCount: 4},
				},
				PageSamples: []*PageSample{{Rows: rows}},
			}
			prefixes := sampledIndexPrefixes([]string{"user_id", "status"}, stats)
			require.Len(t, prefixes, 2)
			require.Equal(t, int64(50000), prefixes[0])
			require.GreaterOrEqual(t, prefixes[1], int64(50000))
			require.LessOrEqual(t, prefixes[1], int64(200000))
		})
	})

	t.Run("cloneTableInfo and ComputeTableInfoFingerprint preserve and distinguish catalogAnchored", func(t *testing.T) {
		mkInfo := func(anchored bool) *TableInfo {
			cs := &ColumnStats{
				Name:             "user_id",
				DataType:         "bigint",
				DistinctCount:    50000,
				MinValue:         int64(1),
				MaxValue:         int64(50000),
				observedRows:     2000,
				observedDistinct: 1500,
				sampleSingletons: 800,
				catalogAnchored:  anchored,
			}
			meta := buildAnchorTestMeta(200000, []*TableColumnMeta{{Name: "user_id", NameL: "user_id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt}})
			stats := &TableStats{
				Database: "test", Table: "orders", TotalRows: 200000, TotalPages: 2000, RowsPerPage: 100,
				Columns:     []*ColumnStats{cs},
				PageSamples: []*PageSample{{PageNumber: 1, RecordCount: 1, Rows: []map[string]any{{"user_id": int64(1)}}}},
			}
			stats.InitColumnsMap()
			return buildTableInfo(meta, stats, nil, []*TableColumnInfo{{Meta: meta.Columns[0], Stats: cs}}, nil)
		}

		unanchored := mkInfo(false)
		anchored := mkInfo(true)

		cloned := cloneTableInfo(anchored)
		require.True(t, cloned.GetColumnStats("user_id").catalogAnchored)
		require.Equal(t, int64(2000), cloned.GetColumnStats("user_id").observedRows)

		fpUnanchored, ok1 := ComputeTableInfoFingerprint(context.Background(), unanchored)
		fpAnchored, ok2 := ComputeTableInfoFingerprint(context.Background(), anchored)
		fpCloned, ok3 := ComputeTableInfoFingerprint(context.Background(), cloned)
		require.True(t, ok1 && ok2 && ok3)
		require.NotEqual(t, fpUnanchored, fpAnchored, "anchored and unanchored snapshots must have distinct fingerprints")
		require.Equal(t, fpAnchored, fpCloned, "cloned anchored snapshot must keep identical fingerprint")

		// Check determinism of anchored composite prefixes across repeated calls.
		rows := make([]map[string]any, 0, 100)
		for u := 1; u <= 25; u++ {
			for s := 0; s < 4; s++ {
				rows = append(rows, map[string]any{"user_id": int64(u), "status": int64((u + s) % 3)})
			}
		}
		stats := &TableStats{
			TotalRows: 100000, TotalPages: 1000,
			Columns: []*ColumnStats{
				{Name: "user_id", DistinctCount: 25000, catalogAnchored: true},
				{Name: "status", DistinctCount: 3},
			},
			PageSamples: []*PageSample{{Rows: rows}},
		}
		want := sampledIndexPrefixes([]string{"user_id", "status"}, stats)
		for i := 0; i < 20; i++ {
			got := sampledIndexPrefixes([]string{"user_id", "status"}, stats)
			require.True(t, slices.Equal(want, got))
		}
	})
}

func TestSampledIndexPrefixesRenameAndPermutationInvariant(t *testing.T) {
	// Reproduces column-rename sensitivity: two catalog-anchored columns with
	// equal NDV=1000 on a 10,000-row table, where 100 values of col1 repeat twice
	// and map 5:1 onto col2, plus 20 singleton rows.
	buildStats := func(col1, col2 string) *TableStats {
		rows := make([]map[string]any, 0, 220)
		for a := 0; a < 100; a++ {
			m := a / 5
			rows = append(rows,
				map[string]any{col1: int64(a), col2: int64(m)},
				map[string]any{col1: int64(a), col2: int64(m)},
			)
		}
		for s := 0; s < 20; s++ {
			rows = append(rows, map[string]any{col1: int64(1000 + s), col2: int64(1000 + s)})
		}
		stats := &TableStats{
			TotalRows:  10000,
			TotalPages: 200,
			Columns: []*ColumnStats{
				{Name: col1, DistinctCount: 1000, catalogAnchored: true},
				{Name: col2, DistinctCount: 1000, catalogAnchored: true},
			},
			PageSamples: []*PageSample{{PageNumber: 1, RecordCount: len(rows), Rows: rows}},
		}
		stats.InitColumnsMap()
		return stats
	}

	am := sampledIndexPrefixes([]string{"a", "m"}, buildStats("a", "m"))
	zm := sampledIndexPrefixes([]string{"z", "m"}, buildStats("z", "m"))
	ma := sampledIndexPrefixes([]string{"m", "a"}, buildStats("a", "m"))

	require.Len(t, am, 2)
	require.Len(t, zm, 2)
	require.Len(t, ma, 2)
	require.Equal(t, am[1], zm[1], "renaming column a -> z must not change joint NDV: (a,m)=%v vs (z,m)=%v", am, zm)
	require.Equal(t, am[1], ma[1], "permuting (a,m) -> (m,a) must not change joint NDV: (a,m)=%v vs (m,a)=%v", am, ma)
	require.Equal(t, int64(1000), am[1], "functional dependency a -> m must yield joint NDV 1000")
}

func TestSampledIndexPrefixesContinuousAcrossSingleRowAddition(t *testing.T) {
	// Reproduces the 19 -> 20 repeated-group cliff on a 200,000-row table
	// (50,000 users, 4 statuses): adding one row must change joint NDV smoothly.
	buildStats := func(repeatedUsers int) *TableStats {
		rows := make([]map[string]any, 0, 5020+repeatedUsers)
		for u := 0; u < 5020; u++ {
			rows = append(rows, map[string]any{"user_id": int64(u), "status": int64(0)})
		}
		for u := 0; u < repeatedUsers; u++ {
			rows = append(rows, map[string]any{"user_id": int64(u), "status": int64(0)})
		}
		stats := &TableStats{
			TotalRows:  200000,
			TotalPages: 2000,
			Columns: []*ColumnStats{
				{Name: "user_id", DistinctCount: 50000, catalogAnchored: true},
				{Name: "status", DistinctCount: 4},
			},
			PageSamples: []*PageSample{{PageNumber: 1, RecordCount: len(rows), Rows: rows}},
		}
		stats.InitColumnsMap()
		return stats
	}

	var prev int64
	for _, rep := range []int{18, 19, 20, 21} {
		prefixes := sampledIndexPrefixes([]string{"user_id", "status"}, buildStats(rep))
		require.Len(t, prefixes, 2)
		got := prefixes[1]
		if prev > 0 {
			relChange := math.Abs(float64(got-prev)) / float64(prev)
			require.Less(t, relChange, 0.05,
				"adding 1 row (%d -> %d repeated groups) caused discontinuous jump: %d -> %d (%.1f%%)",
				rep-1, rep, prev, got, relChange*100)
		}
		prev = got
	}
}

func TestSampledIndexPrefixesEnumeratedFullTableAccuracy(t *testing.T) {
	const (
		totalRows  = 200000
		userDomain = 50000
	)
	type pair struct{ u, v int64 }
	rngData := rand.New(rand.NewSource(42))

	makeFullTable := func(gen func(i int) pair) ([]pair, int64) {
		rows := make([]pair, totalRows)
		distinct := make(map[pair]struct{}, userDomain*2)
		for i := 0; i < totalRows; i++ {
			p := gen(i)
			rows[i] = p
			distinct[p] = struct{}{}
		}
		return rows, int64(len(distinct))
	}

	cases := []struct {
		name     string
		attrCard int64
		maxMAPE  float64
		gen      func(i int) pair
	}{
		{
			name:     "functional_dependency",
			attrCard: 5,
			maxMAPE:  0.10,
			gen: func(i int) pair {
				u := int64(i%userDomain) + 1
				return pair{u, u % 5}
			},
		},
		{
			name:     "independent_uniform_5",
			attrCard: 5,
			maxMAPE:  0.08,
			gen: func(i int) pair {
				u := int64(i%userDomain) + 1
				return pair{u, int64(rngData.Intn(5))}
			},
		},
		{
			name:     "deterministic_aabb_10_buckets",
			attrCard: 10,
			maxMAPE:  0.25,
			gen: func() func(i int) pair {
				rngShuffle := rand.New(rand.NewSource(123))
				perUser := make([][4]int64, userDomain)
				for u := 0; u < userDomain; u++ {
					a := int64((u * 2) % 10)
					b := int64((u*2 + 1) % 10)
					vals := [4]int64{a, a, b, b}
					rngShuffle.Shuffle(4, func(i, j int) { vals[i], vals[j] = vals[j], vals[i] })
					perUser[u] = vals
				}
				return func(i int) pair {
					uIdx := i % userDomain
					return pair{int64(uIdx + 1), perUser[uIdx][i/userDomain]}
				}
			}(),
		},
		{
			name:     "unique_within_anchor",
			attrCard: 4,
			maxMAPE:  0.01,
			gen: func(i int) pair {
				u := int64(i%userDomain) + 1
				return pair{u, int64(i / userDomain)}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fullTable, trueDistinct := makeFullTable(tc.gen)
			rngSample := rand.New(rand.NewSource(99))
			const (
				draws  = 10
				strata = 20
				block  = 1000
			)
			step := totalRows / strata
			var sumAPE float64
			for d := 0; d < draws; d++ {
				pages := make([]*PageSample, 0, strata)
				for s := 0; s < strata; s++ {
					start := s*step + rngSample.Intn(step-block)
					rows := make([]map[string]any, block)
					for off := 0; off < block; off++ {
						p := fullTable[start+off]
						rows[off] = map[string]any{"user_id": p.u, "attr": p.v}
					}
					pages = append(pages, &PageSample{PageNumber: s + 1, RecordCount: block, Rows: rows})
				}
				stats := &TableStats{
					TotalRows:  totalRows,
					TotalPages: 2000,
					Columns: []*ColumnStats{
						{Name: "user_id", DistinctCount: userDomain, catalogAnchored: true},
						{Name: "attr", DistinctCount: tc.attrCard},
					},
					PageSamples: pages,
				}
				stats.InitColumnsMap()
				// Verify both column orders (attr, user_id) and (user_id, attr) agree on full-prefix NDV.
				p1 := sampledIndexPrefixes([]string{"attr", "user_id"}, stats)
				p2 := sampledIndexPrefixes([]string{"user_id", "attr"}, stats)
				require.Len(t, p1, 2)
				require.Len(t, p2, 2)
				require.Equal(t, p1[1], p2[1], "permuting (attr, user_id) vs (user_id, attr) changed joint NDV")
				sumAPE += math.Abs(float64(p1[1]-trueDistinct)) / float64(trueDistinct)
			}
			mape := sumAPE / float64(draws)
			require.LessOrEqual(t, mape, tc.maxMAPE,
				"%s MAPE=%.2f%% exceeded limit %.2f%% (trueDistinct=%d)", tc.name, mape*100, tc.maxMAPE*100, trueDistinct)
		})
	}
}
