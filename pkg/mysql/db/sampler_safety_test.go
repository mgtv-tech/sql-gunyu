package db

import (
	"context"
	"errors"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func TestQueryColMinMaxHandlesNullBoundsAndNilGuards(t *testing.T) {
	table, err := relation.QuoteQualified("testdb", "orders")
	require.NoError(t, err)
	col, err := relation.QuoteIdentifier("id")
	require.NoError(t, err)
	boundSQL := "SELECT MIN(" + col + ") as min_val, MAX(" + col + ") as max_val FROM " + table

	t.Run("all-null integer column returns explicit empty-bounds error instead of scan error", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		mock.ExpectQuery(regexp.QuoteMeta(boundSQL)).
			WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(nil, nil))

		idx := &SamplingIndex{
			Columns: []string{"id"},
			Column1: &TableColumnMeta{Name: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt, IsNullable: true},
		}
		_, _, _, _, err := queryColMinMax(context.Background(), gormDB, table, idx)
		require.ErrorIs(t, err, errEmptySamplingBounds)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("all-null float column returns explicit empty-bounds error instead of scan error", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		amtCol, err := relation.QuoteIdentifier("amount")
		require.NoError(t, err)
		amtSQL := "SELECT MIN(" + amtCol + ") as min_val, MAX(" + amtCol + ") as max_val FROM " + table
		mock.ExpectQuery(regexp.QuoteMeta(amtSQL)).
			WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(nil, nil))

		idx := &SamplingIndex{
			Columns: []string{"amount"},
			Column1: &TableColumnMeta{Name: "amount", DataType: "decimal", DataTypeClass: ColumnDataTypeFloat, IsNullable: true},
		}
		_, _, _, _, err = queryColMinMax(context.Background(), gormDB, table, idx)
		require.ErrorIs(t, err, errEmptySamplingBounds)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("decimal strings scan cleanly as float bounds", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		amtCol, err := relation.QuoteIdentifier("amount")
		require.NoError(t, err)
		amtSQL := "SELECT MIN(" + amtCol + ") as min_val, MAX(" + amtCol + ") as max_val FROM " + table
		mock.ExpectQuery(regexp.QuoteMeta(amtSQL)).
			WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow("12.34", "99.50"))

		idx := &SamplingIndex{
			Columns: []string{"amount"},
			Column1: &TableColumnMeta{Name: "amount", DataType: "decimal", DataTypeClass: ColumnDataTypeFloat},
		}
		_, _, minFlt, maxFlt, err := queryColMinMax(context.Background(), gormDB, table, idx)
		require.NoError(t, err)
		assert.InDelta(t, 12.34, minFlt, 1e-9)
		assert.InDelta(t, 99.50, maxFlt, 1e-9)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("nil db does not panic", func(t *testing.T) {
		idx := &SamplingIndex{
			Columns: []string{"id"},
			Column1: &TableColumnMeta{Name: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt},
		}
		require.NotPanics(t, func() {
			_, _, _, _, err := queryColMinMax(context.Background(), nil, table, idx)
			require.Error(t, err)
		})
	})

	t.Run("nil row from gorm callback error does not panic", func(t *testing.T) {
		gormDB, _ := newMockDB(t)
		require.NoError(t, gormDB.Callback().Row().Before("gorm:row").Register("force_nil_row", func(tx *gorm.DB) {
			tx.AddError(errors.New("driver closed"))
			tx.Statement.Dest = nil
		}))
		idx := &SamplingIndex{
			Columns: []string{"id"},
			Column1: &TableColumnMeta{Name: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt},
		}
		require.NotPanics(t, func() {
			_, _, _, _, err := queryColMinMax(context.Background(), gormDB, table, idx)
			require.Error(t, err)
		})
	})
}

func TestSamplingRespectsCanceledContext(t *testing.T) {
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	meta := &TableMeta{Schema: "testdb", Name: "users", Rows: 1000}
	intIdx := &SamplingIndex{
		Columns: []string{"id"},
		Column1: &TableColumnMeta{Name: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt},
	}

	t.Run("MySQL 8.0 sampling aborts before issuing SQL", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		_, err := sampleTablePages80WithMethod(canceledCtx, gormDB, meta, intIdx, SamplingMethodRandom)
		require.ErrorIs(t, err, context.Canceled)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("MySQL 5.7 sampling aborts before issuing SQL", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		_, err := sampleTablePagesWithMethod(canceledCtx, gormDB, meta, intIdx, SamplingMethodSystematic)
		require.ErrorIs(t, err, context.Canceled)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("mid-sampling cancellation is not swallowed by loop continue", func(t *testing.T) {
		ctx, cancelNow := context.WithCancel(context.Background())
		gormDB, mock := newMockDB(t)
		table, err := relation.QuoteQualified("testdb", "users")
		require.NoError(t, err)
		rangeSQL, err := samplingRangeQuery(table, "id")
		require.NoError(t, err)

		// For [1, 5000] across 10 disjoint strata, window 0 covers [1, 499].
		mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
			WithArgs(int64(1), int64(499), DefaultSampleRangeSize).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
		require.NoError(t, gormDB.Callback().Row().After("gorm:row").Register("cancel_after_first_bucket", func(tx *gorm.DB) {
			cancelNow()
		}))
		_, err = systematicSamplingInteger(ctx, gormDB, table, "id", int64(1), int64(5000), 10)
		require.ErrorIs(t, err, context.Canceled)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestSamplingSingleValueMinEqualsMaxDegradesToSingleBucket(t *testing.T) {
	table, err := relation.QuoteQualified("testdb", "orders")
	require.NoError(t, err)
	rangeSQL, err := samplingRangeQuery(table, "tenant_id")
	require.NoError(t, err)

	t.Run("random integer min==max", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
			WithArgs(int64(7), int64(7), DefaultSampleRangeSize).
			WillReturnRows(sqlmock.NewRows([]string{"tenant_id"}).AddRow(7).AddRow(7))

		pages, err := randomSamplingInteger(context.Background(), gormDB, table, "tenant_id", 7, 7, 10)
		require.NoError(t, err)
		require.Len(t, pages, 1)
		assert.Equal(t, 2, pages[0].RecordCount)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("systematic integer min==max", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
			WithArgs(int64(7), int64(7), DefaultSampleRangeSize).
			WillReturnRows(sqlmock.NewRows([]string{"tenant_id"}).AddRow(7))

		pages, err := systematicSamplingInteger(context.Background(), gormDB, table, "tenant_id", int64(7), int64(7), 10)
		require.NoError(t, err)
		require.Len(t, pages, 1)
		assert.Equal(t, 1, pages[0].RecordCount)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("random and systematic float min==max", func(t *testing.T) {
		floatRangeSQL, err := samplingRangeQuery(table, "rate")
		require.NoError(t, err)
		for _, fn := range []func(context.Context, *gorm.DB) ([]*PageSample, error){
			func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return randomSamplingFloat(ctx, gdb, table, "rate", 1.25, 1.25, 10)
			},
			func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return systematicSamplingFloat(ctx, gdb, table, "rate", 1.25, 1.25, 10)
			},
		} {
			gormDB, mock := newMockDB(t)
			mock.ExpectQuery(regexp.QuoteMeta(floatRangeSQL)).
				WithArgs(1.25, 1.25, DefaultSampleRangeSize).
				WillReturnRows(sqlmock.NewRows([]string{"rate"}).AddRow(1.25))
			pages, err := fn(context.Background(), gormDB)
			require.NoError(t, err)
			require.Len(t, pages, 1)
			require.NoError(t, mock.ExpectationsWereMet())
		}
	})

	t.Run("counterexample max < min still returns invalid range error", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		_, err := randomSamplingInteger(context.Background(), gormDB, table, "tenant_id", 10, 5, 10)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid range")
		_, err = systematicSamplingInteger(context.Background(), gormDB, table, "tenant_id", int64(10), int64(5), 10)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid range")
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestSamplingMySQL57And80UnifyEmptySampleContract(t *testing.T) {
	table, err := relation.QuoteQualified("testdb", "empty_windows")
	require.NoError(t, err)
	col, err := relation.QuoteIdentifier("id")
	require.NoError(t, err)
	boundSQL := "SELECT MIN(" + col + ") as min_val, MAX(" + col + ") as max_val FROM " + table
	rangeSQL, err := samplingRangeQuery(table, "id")
	require.NoError(t, err)

	meta := &TableMeta{Schema: "testdb", Name: "empty_windows", Rows: 5000}
	index := &SamplingIndex{
		Columns: []string{"id"},
		Column1: &TableColumnMeta{Name: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt},
	}

	for _, tc := range []struct {
		name string
		fn   func(context.Context, *gorm.DB) ([]*PageSample, error)
	}{
		{"MySQL 5.7", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
			return sampleTablePagesWithMethod(ctx, gdb, meta, index, SamplingMethodSystematic)
		}},
		{"MySQL 8.0", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
			return sampleTablePages80WithMethod(ctx, gdb, meta, index, SamplingMethodSystematic)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gormDB, mock := newMockDB(t)
			mock.ExpectQuery(regexp.QuoteMeta(boundSQL)).
				WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(int64(1), int64(1)))
			mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
				WithArgs(int64(1), int64(1), DefaultSampleRangeSize).
				WillReturnRows(sqlmock.NewRows([]string{"id"}))

			pages, err := tc.fn(context.Background(), gormDB)
			require.NoError(t, err)
			assert.Nil(t, pages)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}

	emptyMeta := &TableMeta{Schema: "testdb", Name: "empty_windows", Rows: 0}
	for _, tc := range []struct {
		name string
		fn   func(context.Context, *gorm.DB) ([]*PageSample, error)
	}{
		{"MySQL 5.7 empty table", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
			return sampleTablePagesWithMethod(ctx, gdb, emptyMeta, index, SamplingMethodSystematic)
		}},
		{"MySQL 8.0 empty table", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
			return sampleTablePages80WithMethod(ctx, gdb, emptyMeta, index, SamplingMethodSystematic)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gormDB, mock := newMockDB(t)
			pages, err := tc.fn(context.Background(), gormDB)
			require.NoError(t, err)
			assert.Nil(t, pages)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestSamplingNumericPrecisionOverflowAndConcurrentRNG(t *testing.T) {
	t.Run("parseSamplingInt64 and parseSamplingFloat64 guard overflow and non-finite values", func(t *testing.T) {
		v, err := parseSamplingInt64(uint64(math.MaxInt64))
		require.NoError(t, err)
		assert.Equal(t, int64(math.MaxInt64), v)

		_, err = parseSamplingInt64(uint64(math.MaxInt64) + 1)
		require.Error(t, err)

		_, err = parseSamplingInt64("not_a_number")
		require.Error(t, err)

		f, err := parseSamplingFloat64("123456.789012")
		require.NoError(t, err)
		assert.InDelta(t, 123456.789012, f, 1e-9)

		for _, bad := range []any{math.NaN(), math.Inf(1), math.Inf(-1), "NaN", "Inf", "abc"} {
			_, err = parseSamplingFloat64(bad)
			require.Error(t, err, "expected error for %v", bad)
		}
	})

	t.Run("systematicSamplingInteger handles full int64 span without float64 precision overflow", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		table, err := relation.QuoteQualified("testdb", "wide_int")
		require.NoError(t, err)
		rangeSQL, err := samplingRangeQuery(table, "id")
		require.NoError(t, err)

		mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
			WithArgs(int64(math.MinInt64), int64(math.MinInt64+DefaultSampleRangeSize), DefaultSampleRangeSize).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(math.MinInt64)))
		mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
			WithArgs(int64(-4611686018427387905), int64(-4611686018427387905+DefaultSampleRangeSize), DefaultSampleRangeSize).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(-4611686018427387905)))
		mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
			WithArgs(int64(-1), int64(-1+DefaultSampleRangeSize), DefaultSampleRangeSize).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(-1)))
		mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
			WithArgs(int64(4611686018427387903), int64(4611686018427387903+DefaultSampleRangeSize), DefaultSampleRangeSize).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(4611686018427387903)))

		pages, err := systematicSamplingInteger(context.Background(), gormDB, table, "id", int64(math.MinInt64), int64(math.MaxInt64), 4)
		require.NoError(t, err)
		require.Len(t, pages, 4)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("systematicSamplingFloat handles extreme float64 span without Inf/NaN", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		table, err := relation.QuoteQualified("testdb", "wide_flt")
		require.NoError(t, err)
		rangeSQL, err := samplingRangeQuery(table, "val")
		require.NoError(t, err)

		minF := -1e308
		maxF := 1e308
		for i := 0; i < 2; i++ {
			mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
				WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), DefaultSampleRangeSize).
				WillReturnRows(sqlmock.NewRows([]string{"val"}).AddRow(0.0))
		}
		pages, err := systematicSamplingFloat(context.Background(), gormDB, table, "val", minF, maxF, 2)
		require.NoError(t, err)
		require.Len(t, pages, 2)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("concurrent local RNG creation is race-free", func(t *testing.T) {
		var wg sync.WaitGroup
		for range 16 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				rng := newSamplingRNG()
				for range 64 {
					_ = rng.Int63n(1000)
					_ = rng.Float64()
				}
			}()
		}
		wg.Wait()
	})
}

func TestSelectBestIndexNilAndMalformedDefense(t *testing.T) {
	require.Nil(t, selectBestIndex(nil, nil))
	var nilSI *SamplingIndex
	assert.Equal(t, ColumnDataTypeOther, nilSI.LeadingColType())
	assert.Equal(t, ColumnDataTypeOther, (&SamplingIndex{}).LeadingColType())

	// TableMeta with nil ColumnMap and malformed index entries (nil index, nil
	// column part, functional leading key part) must not panic and must resolve
	// Column1 from TableMeta.Columns cleanly.
	meta := &TableMeta{
		Schema: "testdb",
		Name:   "t",
		Columns: []*TableColumnMeta{
			nil,
			{Name: "ID", NameL: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt},
		},
	}
	indexes := []*TableIndexMeta{
		nil,
		{Name: "idx_empty", Columns: nil},
		{Name: "idx_nil_part", Columns: []*IndexColMeta{nil}},
		{Name: "idx_func", Columns: []*IndexColMeta{{ColumnName: "", ColumnNameL: ""}}},
		{Name: "PRIMARY", Columns: []*IndexColMeta{{ColumnName: "ID", ColumnNameL: "id", IsPrimary: true, IsUnique: true}}},
	}
	require.NotPanics(t, func() {
		best := selectBestIndex(meta, indexes)
		require.NotNil(t, best)
		assert.Equal(t, "PRIMARY", best.Name)
		require.NotNil(t, best.Column1)
		assert.Equal(t, ColumnDataTypeInt, best.LeadingColType())
	})
}

func TestSamplerBigintUnsignedBoundsAndByteSliceHistogramKeys(t *testing.T) {
	// BIGINT UNSIGNED values > math.MaxInt64 must not fail boundary scanning.
	gormDB, mock := newMockDB(t)
	minU := uint64(math.MaxInt64) + 10
	maxU := uint64(math.MaxInt64) + 5000
	mock.ExpectQuery("SELECT MIN\\(`id`\\) as min_val, MAX\\(`id`\\) as max_val FROM `app`.`big_unsigned`").
		WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(
			[]byte(strconv.FormatUint(minU, 10)),
			[]byte(strconv.FormatUint(maxU, 10)),
		))

	idx := &SamplingIndex{
		Name:    "PRIMARY",
		Columns: []string{"id"},
		Column1: &TableColumnMeta{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint unsigned", DataTypeClass: ColumnDataTypeInt},
	}
	bounds, err := queryColMinMaxBounds(context.Background(), gormDB, "`app`.`big_unsigned`", idx)
	require.NoError(t, err)
	require.True(t, bounds.isUint64)
	require.Equal(t, minU, bounds.minUint)
	require.Equal(t, maxU, bounds.maxUint)
	require.NoError(t, mock.ExpectationsWereMet())

	// []byte values in buildHistogram must share keys cleanly with strings
	// and never format as "[97 98 99]".
	pages := []*PageSample{
		{PageNumber: 0, Rows: []map[string]any{
			{"code": []byte("alpha")},
			{"code": []byte("alpha")},
			{"code": "alpha"},
			{"code": []byte("beta")},
		}},
	}
	colMeta := &TableColumnMeta{Name: "code", NameL: "code", DataType: "varchar", CharacterSetName: "utf8mb4", CollationName: "utf8mb4_bin"}
	hist := buildHistogram(colMeta, pages, DefaultHistogramConfig())
	require.NotNil(t, hist)
	require.Equal(t, "singleton", hist.HistogramType)
	require.Len(t, hist.Buckets, 2)
	require.InDelta(t, 0.75, hist.Buckets[0].Frequency, 1e-9)
	require.InDelta(t, 1.0, hist.Buckets[1].Frequency, 1e-9)
}

func TestSamplingUnindexedNumericTableAvoidsFullTableScans(t *testing.T) {
	t.Run("large unindexed table with numeric first column degrades with zero SQL queries", func(t *testing.T) {
		for _, colSpec := range []struct {
			name     string
			col      *TableColumnMeta
			rowCount int64
		}{
			{
				name:     "bigint above offset limit",
				col:      &TableColumnMeta{Name: "id", NameL: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt},
				rowCount: maxOffsetSamplingRows + 1,
			},
			{
				name:     "decimal far above offset limit",
				col:      &TableColumnMeta{Name: "amount", NameL: "amount", DataType: "decimal", DataTypeClass: ColumnDataTypeFloat},
				rowCount: 10_000_000,
			},
		} {
			t.Run(colSpec.name, func(t *testing.T) {
				meta := &TableMeta{
					Schema:  "testdb",
					Name:    "unindexed_events",
					Rows:    colSpec.rowCount,
					Columns: []*TableColumnMeta{colSpec.col},
				}
				idx := selectBestIndex(meta, nil)
				require.NotNil(t, idx)
				assert.Equal(t, "NO_INDEX", idx.Name)

				for _, method := range []SamplingMethod{SamplingMethodRandom, SamplingMethodSystematic} {
					for _, runner := range []struct {
						label string
						fn    func(context.Context, *gorm.DB) ([]*PageSample, error)
					}{
						{"mysql57", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
							return sampleTablePagesWithMethod(ctx, gdb, meta, idx, method)
						}},
						{"mysql80", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
							return sampleTablePages80WithMethod(ctx, gdb, meta, idx, method)
						}},
					} {
						t.Run(string(method)+"_"+runner.label, func(t *testing.T) {
							gormDB, mock := newMockDB(t)
							pages, err := runner.fn(context.Background(), gormDB)
							require.NoError(t, err)
							assert.Nil(t, pages)
							require.NoError(t, mock.ExpectationsWereMet())
						})
					}
				}

				// Direct queryColMinMaxBounds call with NO_INDEX must also issue zero SQL.
				gormDB, mock := newMockDB(t)
				table, err := relation.QuoteQualified(meta.Schema, meta.Name)
				require.NoError(t, err)
				bounds, err := queryColMinMaxBounds(context.Background(), gormDB, table, idx)
				require.NoError(t, err)
				assert.Equal(t, samplingBounds{}, bounds)
				require.NoError(t, mock.ExpectationsWereMet())
			})
		}
	})

	t.Run("small unindexed table with numeric first column uses bounded OFFSET instead of MIN/MAX and BETWEEN", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		meta := &TableMeta{
			Schema: "testdb",
			Name:   "small_unindexed",
			Rows:   maxOffsetSamplingRows,
			Columns: []*TableColumnMeta{
				{Name: "id", NameL: "id", DataType: "int", DataTypeClass: ColumnDataTypeInt},
			},
		}
		idx := selectBestIndex(meta, nil)
		require.NotNil(t, idx)
		assert.Equal(t, "NO_INDEX", idx.Name)

		table, err := relation.QuoteQualified(meta.Schema, meta.Name)
		require.NoError(t, err)
		offsetSQL := "SELECT * FROM " + table + " LIMIT ? OFFSET ?"
		mock.ExpectQuery(regexp.QuoteMeta(offsetSQL)).
			WithArgs(DefaultSampleRangeSize, int64(0)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
		mock.ExpectQuery(regexp.QuoteMeta(offsetSQL)).
			WithArgs(DefaultSampleRangeSize, int64(maxOffsetSamplingRows/2)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(10001))

		pages, err := performSampling(context.Background(), gormDB, meta, idx, 2, SamplingMethodSystematic)
		require.NoError(t, err)
		require.Len(t, pages, 2)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("large table with only non-BTREE HASH index falls back to NO_INDEX and issues zero SQL", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		col := &TableColumnMeta{Name: "id", NameL: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt}
		meta := &TableMeta{
			Schema:  "testdb",
			Name:    "hash_only_mem",
			Rows:    500_000,
			Columns: []*TableColumnMeta{col},
		}
		indexes := []*TableIndexMeta{
			{
				Name: "idx_hash_id",
				Columns: []*IndexColMeta{
					{IndexName: "idx_hash_id", ColumnName: "id", ColumnNameL: "id", indexType: "HASH"},
				},
			},
		}
		idx := selectBestIndex(meta, indexes)
		require.NotNil(t, idx)
		assert.Equal(t, "NO_INDEX", idx.Name)

		pages, err := sampleTablePages80WithMethod(context.Background(), gormDB, meta, idx, SamplingMethodSystematic)
		require.NoError(t, err)
		assert.Nil(t, pages)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("counterexample: large table with real BTREE primary key still uses indexed range sampling", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		col := &TableColumnMeta{Name: "id", NameL: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt}
		meta := &TableMeta{
			Schema:  "testdb",
			Name:    "indexed_events",
			Rows:    500_000,
			Columns: []*TableColumnMeta{col},
		}
		indexes := []*TableIndexMeta{
			{
				Name: "PRIMARY",
				Columns: []*IndexColMeta{
					{IndexName: "PRIMARY", ColumnName: "id", ColumnNameL: "id", IsPrimary: true, IsUnique: true, indexType: "BTREE"},
				},
			},
		}
		idx := selectBestIndex(meta, indexes)
		require.NotNil(t, idx)
		assert.Equal(t, "PRIMARY", idx.Name)

		table, err := relation.QuoteQualified(meta.Schema, meta.Name)
		require.NoError(t, err)
		boundSQL := "SELECT MIN(`id`) as min_val, MAX(`id`) as max_val FROM " + table
		rangeSQL, err := samplingRangeQuery(table, "id")
		require.NoError(t, err)

		mock.ExpectQuery(regexp.QuoteMeta(boundSQL)).
			WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(int64(1), int64(500_000)))
		mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
			WithArgs(int64(1), int64(1001), DefaultSampleRangeSize).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
		mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
			WithArgs(int64(250_000), int64(251_000), DefaultSampleRangeSize).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(250_000))

		pages, err := performSampling(context.Background(), gormDB, meta, idx, 2, SamplingMethodSystematic)
		require.NoError(t, err)
		require.Len(t, pages, 2)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestSamplingFailsFastOnWindowErrors(t *testing.T) {
	table, err := relation.QuoteQualified("testdb", "orders")
	require.NoError(t, err)
	rangeSQL, err := samplingRangeQuery(table, "id")
	require.NoError(t, err)
	offsetSQL := "SELECT * FROM " + table + " LIMIT ? OFFSET ?"

	permErr := &mysqldriver.MySQLError{Number: 1142, Message: "SELECT command denied to user 'audit'@'%' for table 'orders'"}
	maxExecErr := &mysqldriver.MySQLError{Number: 3024, Message: "Query execution was interrupted, maximum statement execution time exceeded"}

	type samplerCase struct {
		name      string
		expectSQL string
		run       func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error)
	}
	cases := []samplerCase{
		{
			name:      "randomSamplingInteger",
			expectSQL: rangeSQL,
			run: func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return randomSamplingInteger(ctx, gdb, table, "id", 1, 100_000, 20)
			},
		},
		{
			name:      "randomSamplingUint64",
			expectSQL: rangeSQL,
			run: func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return randomSamplingUint64(ctx, gdb, table, "id", 1, 100_000, 20)
			},
		},
		{
			name:      "systematicSamplingUint64",
			expectSQL: rangeSQL,
			run: func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return systematicSamplingUint64(ctx, gdb, table, "id", 1, 100_000, 20)
			},
		},
		{
			name:      "randomSamplingFloat",
			expectSQL: rangeSQL,
			run: func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return randomSamplingFloat(ctx, gdb, table, "id", 1.0, 1000.0, 20)
			},
		},
		{
			name:      "randomSamplingOffset",
			expectSQL: offsetSQL,
			run: func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return randomSamplingOffset(ctx, gdb, table, 5000, 20)
			},
		},
		{
			name:      "systematicSamplingInteger",
			expectSQL: rangeSQL,
			run: func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return systematicSamplingInteger(ctx, gdb, table, "id", int64(1), int64(100_000), 20)
			},
		},
		{
			name:      "systematicSamplingFloat",
			expectSQL: rangeSQL,
			run: func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return systematicSamplingFloat(ctx, gdb, table, "id", 1.0, 1000.0, 20)
			},
		},
		{
			name:      "systematicSamplingOffset",
			expectSQL: offsetSQL,
			run: func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return systematicSamplingOffset(ctx, gdb, table, 5000, 20)
			},
		},
	}

	t.Run("MySQL 1142 permission error aborts on first window across all 8 loops", func(t *testing.T) {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				gormDB, mock := newMockDB(t)
				// Register only 1 window query: retrying 20 times fails mock verification.
				mock.ExpectQuery(regexp.QuoteMeta(tc.expectSQL)).WillReturnError(permErr)

				pages, err := tc.run(context.Background(), gormDB)
				require.Error(t, err)
				var mysqlErr *mysqldriver.MySQLError
				require.ErrorAs(t, err, &mysqlErr)
				assert.Equal(t, uint16(1142), mysqlErr.Number)
				assert.Nil(t, pages)
				require.NoError(t, mock.ExpectationsWereMet())
			})
		}
	})

	t.Run("MySQL 3024 max_execution_time, bad connection, and driver context deadline fail fast", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			dbErr  error
			assert func(t *testing.T, err error)
		}{
			{
				name:  "max_execution_time_3024",
				dbErr: maxExecErr,
				assert: func(t *testing.T, err error) {
					var mysqlErr *mysqldriver.MySQLError
					require.ErrorAs(t, err, &mysqlErr)
					assert.Equal(t, uint16(3024), mysqlErr.Number)
				},
			},
			{
				name:  "connection_eof",
				dbErr: io.EOF,
				assert: func(t *testing.T, err error) {
					require.ErrorIs(t, err, io.EOF)
				},
			},
			{
				name:  "driver_deadline_exceeded",
				dbErr: context.DeadlineExceeded,
				assert: func(t *testing.T, err error) {
					require.ErrorIs(t, err, context.DeadlineExceeded)
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				gormDB, mock := newMockDB(t)
				mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).WillReturnError(tc.dbErr)

				pages, err := systematicSamplingInteger(context.Background(), gormDB, table, "id", int64(1), int64(100_000), 20)
				require.Error(t, err)
				tc.assert(t, err)
				assert.Nil(t, pages)
				require.NoError(t, mock.ExpectationsWereMet())
			})
		}
	})

	t.Run("counterexample: empty range window with nil error still continues across remaining windows", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
			WithArgs(int64(1), int64(1001), DefaultSampleRangeSize).
			WillReturnRows(sqlmock.NewRows([]string{"id"}))
		mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
			WithArgs(int64(5000), int64(6000), DefaultSampleRangeSize).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(5001))

		pages, err := systematicSamplingInteger(context.Background(), gormDB, table, "id", int64(1), int64(10000), 2)
		require.NoError(t, err)
		require.Len(t, pages, 1)
		assert.Equal(t, 1, pages[0].RecordCount)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestSamplingWideRowProjectionAndByteCircuitBreaker(t *testing.T) {
	t.Run("table with LONGTEXT/LONGBLOB/JSON projects only non-oversized columns", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		idCol := &TableColumnMeta{Name: "id", NameL: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt}
		meta := &TableMeta{
			Schema: "testdb",
			Name:   "articles",
			Rows:   50000,
			Columns: []*TableColumnMeta{
				idCol,
				{Name: "status", NameL: "status", DataType: "varchar", DataTypeClass: ColumnDataTypeString},
				{Name: "body", NameL: "body", DataType: "longtext", DataTypeClass: ColumnDataTypeString},
				{Name: "raw_blob", NameL: "raw_blob", DataType: "longblob", DataTypeClass: ColumnDataTypeOther},
				{Name: "extra_json", NameL: "extra_json", DataType: "json", DataTypeClass: ColumnDataTypeOther},
			},
		}
		idx := &SamplingIndex{Name: "PRIMARY", Columns: []string{"id"}, Column1: idCol}

		table, err := relation.QuoteQualified(meta.Schema, meta.Name)
		require.NoError(t, err)
		boundSQL := "SELECT MIN(`id`) as min_val, MAX(`id`) as max_val FROM " + table
		projectedSQL := "SELECT `id`, `status` FROM " + table + " WHERE `id` >= ? AND `id` <= ? LIMIT ?"

		mock.ExpectQuery(regexp.QuoteMeta(boundSQL)).
			WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(int64(1), int64(50000)))
		mock.ExpectQuery(regexp.QuoteMeta(projectedSQL)).
			WithArgs(int64(1), int64(1001), DefaultSampleRangeSize).
			WillReturnRows(sqlmock.NewRows([]string{"id", "status"}).AddRow(1, "published"))

		pages, err := performSampling(context.Background(), gormDB, meta, idx, 1, SamplingMethodSystematic)
		require.NoError(t, err)
		require.Len(t, pages, 1)
		assert.Equal(t, 1, pages[0].RecordCount)
		assert.Greater(t, pages[0].ApproxBytes, int64(0))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("table containing only oversized LOB/JSON columns degrades with zero SQL", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		col := &TableColumnMeta{Name: "payload", NameL: "payload", DataType: "longtext", DataTypeClass: ColumnDataTypeString}
		meta := &TableMeta{
			Schema: "testdb",
			Name:   "blobs_only",
			Rows:   100,
			Columns: []*TableColumnMeta{
				col,
				{Name: "meta_json", NameL: "meta_json", DataType: "json", DataTypeClass: ColumnDataTypeOther},
			},
		}
		idx := selectBestIndex(meta, nil)
		require.NotNil(t, idx)

		pages, err := performSampling(context.Background(), gormDB, meta, idx, 2, SamplingMethodSystematic)
		require.NoError(t, err)
		assert.Nil(t, pages)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("streaming byte circuit breaker stops mid-window and skips remaining windows", func(t *testing.T) {
		origMaxBytes := defaultMaxSampledBytes.Swap(2048)
		t.Cleanup(func() { defaultMaxSampledBytes.Store(origMaxBytes) })

		gormDB, mock := newMockDB(t)
		table, err := relation.QuoteQualified("testdb", "wide_varchar")
		require.NoError(t, err)
		rangeSQL, err := samplingRangeQuery(table, "id")
		require.NoError(t, err)

		rows := sqlmock.NewRows([]string{"id", "wide_col"})
		payload := strings.Repeat("x", 600)
		for i := 1; i <= 10; i++ {
			rows.AddRow(int64(i), payload)
		}
		// Expect only window 0; windows 1..19 must not be queried after byte budget trips.
		mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
			WithArgs(int64(1), int64(1001), DefaultSampleRangeSize).
			WillReturnRows(rows).
			RowsWillBeClosed()

		pages, err := systematicSamplingInteger(context.Background(), gormDB, table, "id", int64(1), int64(100_000), 20)
		require.NoError(t, err)
		require.Len(t, pages, 1)
		assert.Greater(t, pages[0].RecordCount, 0)
		assert.Less(t, pages[0].RecordCount, 10)
		assert.LessOrEqual(t, pages[0].ApproxBytes, int64(2048))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("boundary: single row exceeding entire byte budget is dropped and halts sampling", func(t *testing.T) {
		origMaxBytes := defaultMaxSampledBytes.Swap(512)
		t.Cleanup(func() { defaultMaxSampledBytes.Store(origMaxBytes) })

		gormDB, mock := newMockDB(t)
		table, err := relation.QuoteQualified("testdb", "giant_row")
		require.NoError(t, err)
		rangeSQL, err := samplingRangeQuery(table, "id")
		require.NoError(t, err)

		rows := sqlmock.NewRows([]string{"id", "wide_col"}).AddRow(int64(1), strings.Repeat("y", 2048))
		mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
			WithArgs(int64(1), int64(1001), DefaultSampleRangeSize).
			WillReturnRows(rows).
			RowsWillBeClosed()

		pages, err := systematicSamplingInteger(context.Background(), gormDB, table, "id", int64(1), int64(100_000), 20)
		require.NoError(t, err)
		assert.Empty(t, pages)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestSamplingBuiltInTimeoutAndNonNilPublicContext(t *testing.T) {
	t.Run("performSampling installs DefaultSamplingTimeout deadline when caller passes context.Background", func(t *testing.T) {
		origTimeout := defaultSamplingTimeout.Swap(int64(40 * time.Millisecond))
		t.Cleanup(func() { defaultSamplingTimeout.Store(origTimeout) })

		gormDB, mock := newMockDB(t)
		var sawDeadline bool
		require.NoError(t, gormDB.Callback().Row().Before("gorm:row").Register("verify_builtin_sampling_timeout", func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Context != nil {
				_, sawDeadline = tx.Statement.Context.Deadline()
				<-tx.Statement.Context.Done()
				tx.AddError(tx.Statement.Context.Err())
			}
		}))

		idCol := &TableColumnMeta{Name: "id", NameL: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt}
		meta := &TableMeta{Schema: "testdb", Name: "slow_table", Rows: 10000, Columns: []*TableColumnMeta{idCol}}
		idx := &SamplingIndex{Name: "PRIMARY", Columns: []string{"id"}, Column1: idCol}

		_, err := performSampling(context.Background(), gormDB, meta, idx, 5, SamplingMethodSystematic)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.True(t, sawDeadline, "expected built-in sampling timeout deadline on context.Background()")
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("counterexample: caller shorter deadline is preserved and not extended", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		callerCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		callerDeadline, _ := callerCtx.Deadline()

		var observedDeadline time.Time
		require.NoError(t, gormDB.Callback().Row().Before("gorm:row").Register("capture_caller_deadline", func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Context != nil {
				observedDeadline, _ = tx.Statement.Context.Deadline()
			}
		}))

		table, err := relation.QuoteQualified("testdb", "fast_table")
		require.NoError(t, err)
		boundSQL := "SELECT MIN(`id`) as min_val, MAX(`id`) as max_val FROM " + table
		rangeSQL, err := samplingRangeQuery(table, "id")
		require.NoError(t, err)
		mock.ExpectQuery(regexp.QuoteMeta(boundSQL)).
			WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(int64(1), int64(1)))
		mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
			WithArgs(int64(1), int64(1), DefaultSampleRangeSize).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))

		idCol := &TableColumnMeta{Name: "id", NameL: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt}
		meta := &TableMeta{Schema: "testdb", Name: "fast_table", Rows: 100, Columns: []*TableColumnMeta{idCol}}
		idx := &SamplingIndex{Name: "PRIMARY", Columns: []string{"id"}, Column1: idCol}

		pages, err := performSampling(callerCtx, gormDB, meta, idx, 1, SamplingMethodSystematic)
		require.NoError(t, err)
		require.Len(t, pages, 1)
		assert.True(t, observedDeadline.Equal(callerDeadline), "expected caller deadline %v, got %v", callerDeadline, observedDeadline)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("NewHistogramConfigFromDB and GetOptimizerSwitches propagate context instead of nil", func(t *testing.T) {
		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()

		t.Run("canceled context aborts before issuing SQL", func(t *testing.T) {
			gormDB, mock := newMockDB(t)

			cfg1 := NewHistogramConfigFromDBWithContext(canceledCtx, gormDB, "app", "orders")
			assert.Equal(t, DefaultHistogramBuckets, cfg1.NumBuckets)

			cfg2 := NewHistogramConfigFromDB(gormDB.WithContext(canceledCtx), "app", "orders")
			assert.Equal(t, DefaultHistogramBuckets, cfg2.NumBuckets)

			sw1 := GetOptimizerSwitchesWithContext(canceledCtx, gormDB)
			assert.NotNil(t, sw1)

			sw2 := GetOptimizerSwitches(gormDB.WithContext(canceledCtx))
			assert.NotNil(t, sw2)

			require.NoError(t, mock.ExpectationsWereMet())
		})

		t.Run("positive case attaches non-nil deadline context when querying", func(t *testing.T) {
			gormDB, mock := newMockDB(t)
			var deadlinesSeen int
			require.NoError(t, gormDB.Callback().Row().Before("gorm:row").Register("verify_public_ctx_deadline", func(tx *gorm.DB) {
				if tx.Statement != nil && tx.Statement.Context != nil {
					if _, ok := tx.Statement.Context.Deadline(); ok {
						deadlinesSeen++
					}
				}
			}))

			mock.ExpectQuery(`FROM information_schema\.column_statistics`).
				WithArgs("app", "orders").
				WillReturnRows(sqlmock.NewRows([]string{"buckets_specified", "buckets_created"}).AddRow("64", "64"))
			mock.ExpectQuery(`SELECT @@optimizer_switch AS optimizer_switch`).
				WillReturnRows(sqlmock.NewRows([]string{"optimizer_switch", "max_heap_table_size"}).AddRow("batched_key_access=on", uint64(16777216)))

			cfg := NewHistogramConfigFromDB(gormDB, "app", "orders")
			assert.Equal(t, 64, cfg.NumBuckets)

			sw := GetOptimizerSwitches(gormDB)
			assert.True(t, sw.BatchedKeyAccess)
			assert.Equal(t, 2, deadlinesSeen)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	})
}

// P2-03: A real BTREE index whose user-chosen name is "NO_INDEX" must not be
// misclassified as unindexed and skipped on tables exceeding maxOffsetSamplingRows.
func TestSelectBestIndexRealIndexNamedNOINDEX(t *testing.T) {
	idCol := &TableColumnMeta{Name: "id", NameL: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt}
	meta := &TableMeta{
		Schema:  "testdb",
		Name:    "named_no_index",
		Rows:    maxOffsetSamplingRows + 500_000,
		Columns: []*TableColumnMeta{idCol},
	}

	t.Run("real BTREE index named NO_INDEX still uses indexed range sampling", func(t *testing.T) {
		indexes := []*TableIndexMeta{
			{
				Name: noIndexSamplingName,
				Columns: []*IndexColMeta{
					{IndexName: noIndexSamplingName, ColumnName: "id", ColumnNameL: "id", IsUnique: true, indexType: "BTREE"},
				},
			},
		}
		idx := selectBestIndex(meta, indexes)
		require.NotNil(t, idx)
		assert.Equal(t, noIndexSamplingName, idx.Name)
		assert.False(t, idx.isUnindexed(), "real BTREE index named NO_INDEX must not be treated as unindexed")

		gormDB, mock := newMockDB(t)
		table, err := relation.QuoteQualified(meta.Schema, meta.Name)
		require.NoError(t, err)
		boundSQL := "SELECT MIN(`id`) as min_val, MAX(`id`) as max_val FROM " + table
		rangeSQL, err := samplingRangeQuery(table, "id")
		require.NoError(t, err)

		mock.ExpectQuery(regexp.QuoteMeta(boundSQL)).
			WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(int64(1), int64(520_000)))
		mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
			WithArgs(int64(1), int64(1001), DefaultSampleRangeSize).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
		mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
			WithArgs(int64(260_000), int64(261_000), DefaultSampleRangeSize).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(260_000))

		pages, err := performSampling(context.Background(), gormDB, meta, idx, 2, SamplingMethodSystematic)
		require.NoError(t, err)
		require.Len(t, pages, 2)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("counterexample: synthesized unindexed fallback remains marked unindexed", func(t *testing.T) {
		idx := selectBestIndex(meta, nil)
		require.NotNil(t, idx)
		assert.Equal(t, noIndexSamplingName, idx.Name)
		assert.True(t, idx.isUnindexed())

		gormDB, mock := newMockDB(t)
		pages, err := performSampling(context.Background(), gormDB, meta, idx, 2, SamplingMethodSystematic)
		require.NoError(t, err)
		assert.Nil(t, pages)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// P1-12: OFFSET sampling must issue strictly non-overlapping windows so small
// tables are not scanned repeatedly at OFFSET 0 (inflating NULL/frequency counts).
func TestOffsetSamplingAvoidsOverlappingWindows(t *testing.T) {
	table, err := relation.QuoteQualified("testdb", "small_logs")
	require.NoError(t, err)
	offsetSQL := "SELECT * FROM " + table + " LIMIT ? OFFSET ?"

	t.Run("small table within single window issues exactly one OFFSET 0 query", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			run  func(context.Context, *gorm.DB) ([]*PageSample, error)
		}{
			{"random", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return randomSamplingOffset(ctx, gdb, table, 100, DefaultSamplePages)
			}},
			{"systematic", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return systematicSamplingOffset(ctx, gdb, table, 100, DefaultSamplePages)
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				gormDB, mock := newMockDB(t)
				rows := sqlmock.NewRows([]string{"v"})
				for i := 0; i < 100; i++ {
					if i < 50 {
						rows.AddRow(nil)
					} else {
						rows.AddRow(int64(i))
					}
				}
				// Exactly 1 query; repeating 20 times fails mock expectations.
				mock.ExpectQuery(regexp.QuoteMeta(offsetSQL)).
					WithArgs(DefaultSampleRangeSize, int64(0)).
					WillReturnRows(rows)

				pages, err := tc.run(context.Background(), gormDB)
				require.NoError(t, err)
				require.Len(t, pages, 1)
				assert.Equal(t, 100, pages[0].RecordCount)
				require.NoError(t, mock.ExpectationsWereMet())
			})
		}
	})

	t.Run("medium table covered by budget partitions into disjoint chunks without overlap", func(t *testing.T) {
		const totalRows = int64(3500)
		expectedOffsets := []int64{0, 1000, 2000, 3000}
		for _, tc := range []struct {
			name string
			run  func(context.Context, *gorm.DB) ([]*PageSample, error)
		}{
			{"random", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return randomSamplingOffset(ctx, gdb, table, totalRows, DefaultSamplePages)
			}},
			{"systematic", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return systematicSamplingOffset(ctx, gdb, table, totalRows, DefaultSamplePages)
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				gormDB, mock := newMockDB(t)
				for _, off := range expectedOffsets {
					mock.ExpectQuery(regexp.QuoteMeta(offsetSQL)).
						WithArgs(DefaultSampleRangeSize, off).
						WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(off))
				}

				pages, err := tc.run(context.Background(), gormDB)
				require.NoError(t, err)
				require.Len(t, pages, len(expectedOffsets))
				require.NoError(t, mock.ExpectationsWereMet())
			})
		}
	})

	t.Run("stratified random OFFSET keeps sub-sampled windows strictly disjoint", func(t *testing.T) {
		const totalRows = int64(10000)
		const numPages = 3
		gormDB, mock := newMockDB(t)
		var observedOffsets []int64
		for i := 0; i < numPages; i++ {
			mock.ExpectQuery(regexp.QuoteMeta(offsetSQL)).
				WithArgs(DefaultSampleRangeSize, sqlmock.AnyArg()).
				WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(int64(i)))
		}
		require.NoError(t, gormDB.Callback().Row().Before("gorm:row").Register("capture_random_offsets", func(tx *gorm.DB) {
			if len(tx.Statement.Vars) == 2 {
				if off, ok := tx.Statement.Vars[1].(int64); ok {
					observedOffsets = append(observedOffsets, off)
				}
			}
		}))

		pages, err := randomSamplingOffset(context.Background(), gormDB, table, totalRows, numPages)
		require.NoError(t, err)
		require.Len(t, pages, numPages)
		require.Len(t, observedOffsets, numPages)
		for i := 1; i < len(observedOffsets); i++ {
			assert.GreaterOrEqual(t, observedOffsets[i], observedOffsets[i-1]+int64(DefaultSampleRangeSize),
				"stratified random OFFSET windows must not overlap: offsets=%v", observedOffsets)
		}
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("counterexample: table above maxOffsetSamplingRows still degrades with zero SQL", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			run  func(context.Context, *gorm.DB) ([]*PageSample, error)
		}{
			{"random", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return randomSamplingOffset(ctx, gdb, table, maxOffsetSamplingRows+1, DefaultSamplePages)
			}},
			{"systematic", func(ctx context.Context, gdb *gorm.DB) ([]*PageSample, error) {
				return systematicSamplingOffset(ctx, gdb, table, maxOffsetSamplingRows+1, DefaultSamplePages)
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				gormDB, mock := newMockDB(t)
				pages, err := tc.run(context.Background(), gormDB)
				require.NoError(t, err)
				assert.Nil(t, pages)
				require.NoError(t, mock.ExpectationsWereMet())
			})
		}
	})
}

func TestSelectBestIndexSkipsInvisibleIndexes(t *testing.T) {
	idCol := &TableColumnMeta{Name: "id", NameL: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt}
	seqCol := &TableColumnMeta{Name: "seq", NameL: "seq", DataType: "bigint", DataTypeClass: ColumnDataTypeInt}
	meta := &TableMeta{
		Schema:  "testdb",
		Name:    "hidden_idx_tbl",
		Rows:    500_000,
		Columns: []*TableColumnMeta{idCol, seqCol},
	}

	t.Run("table with only invisible BTREE index falls back to unindexed and issues zero SQL", func(t *testing.T) {
		indexes := []*TableIndexMeta{
			{
				Name: "idx_hidden_id",
				Columns: []*IndexColMeta{
					{IndexName: "idx_hidden_id", ColumnName: "id", ColumnNameL: "id", IsUnique: true, indexType: "BTREE", invisible: true},
				},
			},
		}
		idx := selectBestIndex(meta, indexes)
		require.NotNil(t, idx)
		assert.True(t, idx.isUnindexed(), "invisible-only table must fall back to unindexed")

		gormDB, mock := newMockDB(t)
		pages, err := performSampling(context.Background(), gormDB, meta, idx, 2, SamplingMethodSystematic)
		require.NoError(t, err)
		assert.Nil(t, pages)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("selectBestIndex prefers visible secondary index over higher-priority invisible unique index", func(t *testing.T) {
		indexes := []*TableIndexMeta{
			{
				Name: "uk_hidden_id",
				Columns: []*IndexColMeta{
					{IndexName: "uk_hidden_id", ColumnName: "id", ColumnNameL: "id", IsUnique: true, indexType: "BTREE", invisible: true},
				},
			},
			{
				Name: "idx_visible_seq",
				Columns: []*IndexColMeta{
					{IndexName: "idx_visible_seq", ColumnName: "seq", ColumnNameL: "seq", indexType: "BTREE", invisible: false},
				},
			},
		}
		idx := selectBestIndex(meta, indexes)
		require.NotNil(t, idx)
		assert.False(t, idx.isUnindexed())
		assert.Equal(t, "idx_visible_seq", idx.Name)
	})
}
