package db

import (
	"context"
	"math"
	"regexp"
	"strconv"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

func TestIntegerRangeSamplingConvergesAndStaysDisjoint(t *testing.T) {
	table, err := relation.QuoteQualified("testdb", "narrow_keys")
	require.NoError(t, err)
	rangeSQL, err := samplingRangeQuery(table, "k")
	require.NoError(t, err)

	t.Run("narrow int64 domain [1,2] with 20-window budget converges to 2 disjoint singleton windows", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			run  func(context.Context, *gorm.DB) ([]*PageSample, error)
		}{
			{"random", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return randomSamplingInteger(ctx, gdb, table, "k", 1, 2, DefaultSamplePages)
			}},
			{"systematic", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return systematicSamplingInteger(ctx, gdb, table, "k", int64(1), int64(2), DefaultSamplePages)
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				gormDB, mock := newMockDB(t)
				for _, keyVal := range []int64{1, 2} {
					rows := sqlmock.NewRows([]string{"k", "note"})
					for r := 0; r < 50; r++ {
						if r < 25 {
							rows.AddRow(keyVal, nil)
						} else {
							rows.AddRow(keyVal, "ok")
						}
					}
					mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
						WithArgs(keyVal, keyVal, DefaultSampleRangeSize).
						WillReturnRows(rows)
				}

				pages, err := tc.run(context.Background(), gormDB)
				require.NoError(t, err)
				require.Len(t, pages, 2)
				assert.Equal(t, 100, sampledRows(pages))
				require.NoError(t, mock.ExpectationsWereMet())
			})
		}
	})

	t.Run("narrow negative-to-positive int64 domain [-2,1] converges to 4 disjoint singleton windows", func(t *testing.T) {
		for _, random := range []bool{false, true} {
			mode := "systematic"
			if random {
				mode = "random"
			}
			t.Run(mode, func(t *testing.T) {
				gormDB, mock := newMockDB(t)
				for keyVal := int64(-2); keyVal <= 1; keyVal++ {
					mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
						WithArgs(keyVal, keyVal, DefaultSampleRangeSize).
						WillReturnRows(sqlmock.NewRows([]string{"k"}).AddRow(keyVal))
				}

				pages, err := samplingInt64WithSelect(context.Background(), gormDB, "*", table, "k", -2, 1, DefaultSamplePages, random)
				require.NoError(t, err)
				require.Len(t, pages, 4)
				require.NoError(t, mock.ExpectationsWereMet())
			})
		}
	})

	t.Run("narrow uint64 domain near MaxUint64 converges to 2 disjoint singleton windows without overflow", func(t *testing.T) {
		minU := uint64(math.MaxUint64) - 1
		maxU := uint64(math.MaxUint64)
		for _, tc := range []struct {
			name string
			run  func(context.Context, *gorm.DB) ([]*PageSample, error)
		}{
			{"random", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return randomSamplingUint64(ctx, gdb, table, "k", minU, maxU, DefaultSamplePages)
			}},
			{"systematic", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return systematicSamplingUint64(ctx, gdb, table, "k", minU, maxU, DefaultSamplePages)
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				gormDB, mock := newMockDB(t)
				for _, v := range []uint64{minU, maxU} {
					s := strconv.FormatUint(v, 10)
					mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
						WithArgs(s, s, DefaultSampleRangeSize).
						WillReturnRows(sqlmock.NewRows([]string{"k"}).AddRow(s))
				}

				pages, err := tc.run(context.Background(), gormDB)
				require.NoError(t, err)
				require.Len(t, pages, 2)
				require.NoError(t, mock.ExpectationsWereMet())
			})
		}
	})

	t.Run("medium domain [1,100] with 20 windows partitions into strictly disjoint strata covering [1,100]", func(t *testing.T) {
		for _, random := range []bool{false, true} {
			mode := "systematic"
			if random {
				mode = "random"
			}
			t.Run(mode, func(t *testing.T) {
				gormDB, mock := newMockDB(t)
				var windows [][2]int64
				for i := 0; i < DefaultSamplePages; i++ {
					mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
						WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), DefaultSampleRangeSize).
						WillReturnRows(sqlmock.NewRows([]string{"k"}).AddRow(int64(i + 1)))
				}
				require.NoError(t, gormDB.Callback().Row().Before("gorm:row").Register("capture_medium_windows", func(tx *gorm.DB) {
					if len(tx.Statement.Vars) == 3 {
						s, ok1 := tx.Statement.Vars[0].(int64)
						e, ok2 := tx.Statement.Vars[1].(int64)
						if ok1 && ok2 {
							windows = append(windows, [2]int64{s, e})
						}
					}
				}))

				pages, err := samplingInt64WithSelect(context.Background(), gormDB, "*", table, "k", 1, 100, DefaultSamplePages, random)
				require.NoError(t, err)
				require.Len(t, pages, DefaultSamplePages)
				require.Len(t, windows, DefaultSamplePages)
				assert.Equal(t, int64(1), windows[0][0])
				assert.Equal(t, int64(100), windows[len(windows)-1][1])
				for i, w := range windows {
					assert.LessOrEqual(t, w[0], w[1], "window %d inverted: %v", i, w)
					if i > 0 {
						assert.Equal(t, windows[i-1][1]+1, w[0], "windows must partition without gap or overlap: prev=%v cur=%v", windows[i-1], w)
					}
				}
				require.NoError(t, mock.ExpectationsWereMet())
			})
		}
	})

	t.Run("wide random int64 domain [1,100000] uses stratified strictly disjoint windows", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		var windows [][2]int64
		for i := 0; i < DefaultSamplePages; i++ {
			mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
				WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), DefaultSampleRangeSize).
				WillReturnRows(sqlmock.NewRows([]string{"k"}).AddRow(int64(i + 1)))
		}
		require.NoError(t, gormDB.Callback().Row().Before("gorm:row").Register("capture_wide_random_windows", func(tx *gorm.DB) {
			if len(tx.Statement.Vars) == 3 {
				s, ok1 := tx.Statement.Vars[0].(int64)
				e, ok2 := tx.Statement.Vars[1].(int64)
				if ok1 && ok2 {
					windows = append(windows, [2]int64{s, e})
				}
			}
		}))

		pages, err := randomSamplingInteger(context.Background(), gormDB, table, "k", 1, 100_000, DefaultSamplePages)
		require.NoError(t, err)
		require.Len(t, pages, DefaultSamplePages)
		require.Len(t, windows, DefaultSamplePages)
		for i, w := range windows {
			assert.GreaterOrEqual(t, w[0], int64(1))
			assert.LessOrEqual(t, w[1], int64(100_000))
			assert.Equal(t, int64(DefaultSampleRangeSize), w[1]-w[0], "wide stratum window width must equal DefaultSampleRangeSize")
			if i > 0 {
				assert.Greater(t, w[0], windows[i-1][1], "stratified random windows must remain strictly disjoint: prev=%v cur=%v", windows[i-1], w)
			}
		}
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestColumnStatsExtrapolationDoesNotUseOverlappingObservationsAsRowLowerBound(t *testing.T) {
	columns := []*TableColumnMeta{
		{Name: "k", NameL: "k", DataType: "int", DataTypeClass: ColumnDataTypeInt},
		{Name: "note", NameL: "note", DataType: "varchar", DataTypeClass: ColumnDataTypeString, IsNullable: true},
	}

	// Build 20 overlapping windows repeating the exact same 100-row table
	// (k in {1, 2}, note has 50 NULLs and 50 non-NULLs -> 2,000 raw observations).
	singleTableRows := make([]map[string]any, 0, 100)
	for i := 0; i < 100; i++ {
		keyVal := int64(1)
		if i >= 50 {
			keyVal = 2
		}
		var note any
		if i%2 == 1 {
			note = "v" + strconv.Itoa(i%10)
		}
		singleTableRows = append(singleTableRows, map[string]any{"k": keyVal, "note": note})
	}
	overlapping := make([]*PageSample, 0, 20)
	for p := 0; p < 20; p++ {
		overlapping = append(overlapping, &PageSample{
			PageNumber:  p,
			RecordCount: len(singleTableRows),
			Rows:        singleTableRows,
			PageSource:  PageSampleSourceLogicalWindow,
		})
	}

	t.Run("MySQL 8.0 and 5.7 do not inflate NullCount to 1000 when estimated rows <= 2000", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			totalPages  int64
			rowsPerPage int64
			wantNulls   int
		}{
			{"exact_100_rows", 1, 100, 50},
			{"zero_estimated_rows_uses_single_window_floor_100", 0, 0, 50},
			{"page_estimate_1000_not_bumped_to_2000", 10, 100, 500},
		} {
			t.Run(tc.name, func(t *testing.T) {
				stats80, hist := CalculateColumnStatsWithHistogram(
					overlapping, columns, tc.totalPages, int64(len(overlapping)), tc.rowsPerPage, DefaultHistogramConfig(),
				)
				require.Len(t, stats80, 2)
				assert.Equal(t, int64(2), stats80[0].DistinctCount)
				assert.Equal(t, tc.wantNulls, stats80[1].NullCount, "MySQL 8.0 NullCount must not treat overlapping observedRows=2000 as table row lower bound")
				require.NotNil(t, hist["note"])
				assert.InDelta(t, 0.5, hist["note"].NullValuesFraction, 1e-9)

				stats57 := calculateColumnStatsFromPages(
					overlapping, columns, tc.totalPages, int64(len(overlapping)), tc.rowsPerPage,
				)
				require.Len(t, stats57, 2)
				assert.Equal(t, int64(2), stats57[0].DistinctCount)
				assert.Equal(t, tc.wantNulls, stats57[1].NullCount, "MySQL 5.7 NullCount must agree with proven row bound")
			})
		}
	})

	t.Run("counterexample: multi-window distinct values still establish valid set-union lower bound", func(t *testing.T) {
		cols := []*TableColumnMeta{{Name: "uid", NameL: "uid", DataType: "bigint", DataTypeClass: ColumnDataTypeInt}}
		page1 := make([]map[string]any, 0, 100)
		page2 := make([]map[string]any, 0, 100)
		for i := 1; i <= 100; i++ {
			page1 = append(page1, map[string]any{"uid": int64(i)})
			page2 = append(page2, map[string]any{"uid": int64(100 + i)})
		}
		samples := []*PageSample{
			{PageNumber: 0, RecordCount: len(page1), Rows: page1},
			{PageNumber: 1, RecordCount: len(page2), Rows: page2},
		}

		// Stale estimate of 10 rows must still preserve all 200 observed distinct values.
		stats80, _ := CalculateColumnStatsWithHistogram(samples, cols, 1, 2, 10, DefaultHistogramConfig())
		require.Len(t, stats80, 1)
		assert.Equal(t, int64(200), stats80[0].DistinctCount)

		stats57 := calculateColumnStatsFromPages(samples, cols, 1, 2, 10)
		require.Len(t, stats57, 1)
		assert.Equal(t, int64(200), stats57[0].DistinctCount)
	})

	t.Run("nullable column DistinctCount is bounded by non-NULL population", func(t *testing.T) {
		cols := []*TableColumnMeta{{Name: "city", NameL: "city", DataType: "varchar", DataTypeClass: ColumnDataTypeString, IsNullable: true}}
		samples := []*PageSample{
			{PageNumber: 0, RecordCount: 1, Rows: []map[string]any{{"city": "North"}}},
			{PageNumber: 1, RecordCount: 1, Rows: []map[string]any{{"city": nil}}},
		}
		stats80, _ := CalculateColumnStatsWithHistogram(samples, cols, 1, 2, 2, DefaultHistogramConfig())
		require.Len(t, stats80, 1)
		assert.Equal(t, 1, stats80[0].NullCount)
		assert.Equal(t, int64(1), stats80[0].DistinctCount, "2-row table with 1 NULL can have at most 1 distinct non-NULL value")

		stats57 := calculateColumnStatsFromPages(samples, cols, 1, 2, 2)
		require.Len(t, stats57, 1)
		assert.Equal(t, 1, stats57[0].NullCount)
		assert.Equal(t, int64(1), stats57[0].DistinctCount)
	})
}

func TestCollectTableStatsNarrowTableKey12Preserves50PercentNullCount(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version string
		method  SamplingMethod
	}{
		{"mysql80_random", "8.0.36", SamplingMethodRandom},
		{"mysql80_systematic", "8.0.36", SamplingMethodSystematic},
		{"mysql57_random", "5.7.44", SamplingMethodRandom},
		{"mysql57_systematic", "5.7.44", SamplingMethodSystematic},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gormDB, mock := newMockDB(t)
			colK := &TableColumnMeta{Name: "k", NameL: "k", DataType: "int", DataTypeClass: ColumnDataTypeInt}
			colNote := &TableColumnMeta{Name: "note", NameL: "note", DataType: "varchar", DataTypeClass: ColumnDataTypeString, IsNullable: true}
			idxMeta := &TableIndexMeta{
				Name:  "idx_k",
				Table: "narrow_t",
				Columns: []*IndexColMeta{
					{IndexName: "idx_k", ColumnName: "k", ColumnNameL: "k", SeqInIndex: 1, indexType: "BTREE", fullWidth: true},
				},
			}
			// Narrow 100-row table: AvgRowLength=20 gives RowsPerPage=765 >> Rows=100.
			// Page capacity (1 * 765 = 765) must NOT inflate NullCount above 50.
			meta := &TableMeta{
				Schema:       "test_db",
				Name:         "narrow_t",
				Engine:       "InnoDB",
				RowFormat:    "Dynamic",
				Rows:         100,
				AvgRowLength: 20,
				DataLength:   16384,
				Columns:      []*TableColumnMeta{colK, colNote},
				ColumnMap:    collections.NewMap[string, *TableColumnMeta](),
				Indexes:      collections.NewMap[string, *TableIndexMeta](),
			}
			meta.ColumnMap.Set("k", colK)
			meta.ColumnMap.Set("note", colNote)
			meta.Indexes.Set("idx_k", idxMeta)

			base := buildTableInfo(
				meta, nil, nil,
				[]*TableColumnInfo{{Meta: colK}, {Meta: colNote}},
				[]*TableIndexInfo{{Meta: idxMeta}},
			)

			mock.ExpectQuery(`SELECT MIN\(\x60k\x60\) as min_val, MAX\(\x60k\x60\) as max_val FROM \x60test_db\x60\.\x60narrow_t\x60`).
				WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(int64(1), int64(2)))

			// Expect exactly 2 disjoint windows: [1,1] and [2,2].
			for _, keyVal := range []int64{1, 2} {
				rows := sqlmock.NewRows([]string{"k", "note"})
				for r := 0; r < 50; r++ {
					if r < 25 {
						rows.AddRow(keyVal, nil)
					} else {
						rows.AddRow(keyVal, "x"+strconv.Itoa(r))
					}
				}
				mock.ExpectQuery(`SELECT \* FROM \x60test_db\x60\.\x60narrow_t\x60 WHERE \x60k\x60 >= \? AND \x60k\x60 <= \? LIMIT \?`).
					WithArgs(keyVal, keyVal, DefaultSampleRangeSize).
					WillReturnRows(rows)
			}

			if tc.version == "8.0.36" {
				mock.ExpectQuery(`FROM information_schema\.column_statistics`).
					WithArgs("test_db", "narrow_t").
					WillReturnRows(sqlmock.NewRows([]string{"buckets_specified", "buckets_created"}))
			}
			mock.ExpectQuery(`SHOW GLOBAL VARIABLES WHERE Variable_name IN`).
				WillReturnRows(sqlmock.NewRows([]string{"Variable_name", "Value"}).
					AddRow("innodb_buffer_pool_size", "268435456").
					AddRow("innodb_page_size", "16384"))
			mock.ExpectQuery(`SELECT @@join_buffer_size`).
				WillReturnRows(sqlmock.NewRows([]string{"join_buffer_size", "read_rnd_buffer_size"}).AddRow(int64(262144), int64(262144)))
			mock.ExpectQuery(`SELECT @@eq_range_index_dive_limit`).
				WillReturnRows(sqlmock.NewRows([]string{"@@eq_range_index_dive_limit"}).AddRow(int64(200)))
			mock.ExpectQuery(`SELECT @@optimizer_switch`).
				WillReturnRows(sqlmock.NewRows([]string{"optimizer_switch", "max_heap_table_size"}).AddRow("mrr=on", uint64(16777216)))

			upgraded, err := CollectTableStatsByTableMetaWithHistogramConfig(
				context.Background(), gormDB, base, util.ParseVersion(tc.version), tc.method, nil,
			)
			require.NoError(t, err)
			require.NoError(t, mock.ExpectationsWereMet())

			require.NotNil(t, upgraded.Stats)
			assert.Equal(t, 2, upgraded.Stats.SampledPages)
			assert.Equal(t, 100, sampledRows(upgraded.Stats.PageSamples))

			noteStats := upgraded.GetColumnStats("note")
			require.NotNil(t, noteStats)
			assert.Equal(t, 50, noteStats.NullCount, "100-row table with 50 NULLs must report NullCount=50, not page-capacity or overlap inflated count")

			kStats := upgraded.GetColumnStats("k")
			require.NotNil(t, kStats)
			assert.Equal(t, int64(2), kStats.DistinctCount)
		})
	}
}
