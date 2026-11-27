package db

import (
	"context"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func TestMySQL57SystematicIntegerUsesMinIntMaxInt(t *testing.T) {
	gormDB, mock := newMockDB(t)
	table, err := relation.QuoteQualified("testdb", "users")
	require.NoError(t, err)
	col, err := relation.QuoteIdentifier("id")
	require.NoError(t, err)
	boundSQL := "SELECT MIN(" + col + ") as min_val, MAX(" + col + ") as max_val FROM " + table
	rangeSQL, err := samplingRangeQuery(table, "id")
	require.NoError(t, err)

	mock.ExpectQuery(regexp.QuoteMeta(boundSQL)).
		WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(int64(1), int64(10001)))
	mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
		WithArgs(int64(1), int64(1001), DefaultSampleRangeSize).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
		WithArgs(int64(5001), int64(6001), DefaultSampleRangeSize).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(5001))

	meta := &TableMeta{Schema: "testdb", Name: "users", Rows: 10001}
	index := &SamplingIndex{
		Columns: []string{"id"},
		Column1: &TableColumnMeta{Name: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt},
	}
	samples, err := performSampling(context.Background(), gormDB, meta, index, 2, SamplingMethodSystematic)
	require.NoError(t, err)
	require.NotEmpty(t, samples)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestMySQL57SystematicFloatUsesMinFltMaxFlt(t *testing.T) {
	gormDB, mock := newMockDB(t)
	table, err := relation.QuoteQualified("testdb", "measures")
	require.NoError(t, err)
	col, err := relation.QuoteIdentifier("amount")
	require.NoError(t, err)
	boundSQL := "SELECT MIN(" + col + ") as min_val, MAX(" + col + ") as max_val FROM " + table
	rangeSQL, err := samplingRangeQuery(table, "amount")
	require.NoError(t, err)

	mock.ExpectQuery(regexp.QuoteMeta(boundSQL)).
		WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(1.5, 9.5))
	mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
		WithArgs(1.5, 2.5, DefaultSampleRangeSize).
		WillReturnRows(sqlmock.NewRows([]string{"amount"}).AddRow(1.6))
	mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
		WithArgs(5.5, 6.5, DefaultSampleRangeSize).
		WillReturnRows(sqlmock.NewRows([]string{"amount"}).AddRow(5.6))

	meta := &TableMeta{Schema: "testdb", Name: "measures", Rows: 1000}
	index := &SamplingIndex{
		Columns: []string{"amount"},
		Column1: &TableColumnMeta{Name: "amount", DataType: "double", DataTypeClass: ColumnDataTypeFloat},
	}
	samples, err := performSampling(context.Background(), gormDB, meta, index, 2, SamplingMethodSystematic)
	require.NoError(t, err)
	require.NotEmpty(t, samples)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestMySQL57SystematicOffsetSkipsIntegerBounds(t *testing.T) {
	gormDB, mock := newMockDB(t)
	table, err := relation.QuoteQualified("testdb", "logs")
	require.NoError(t, err)
	offsetSQL := "SELECT * FROM " + table + " LIMIT ? OFFSET ?"
	mock.ExpectQuery(regexp.QuoteMeta(offsetSQL)).
		WithArgs(DefaultSampleRangeSize, int64(0)).
		WillReturnRows(sqlmock.NewRows([]string{"city"}).AddRow("a"))
	mock.ExpectQuery(regexp.QuoteMeta(offsetSQL)).
		WithArgs(DefaultSampleRangeSize, int64(2500)).
		WillReturnRows(sqlmock.NewRows([]string{"city"}).AddRow("b"))

	meta := &TableMeta{Schema: "testdb", Name: "logs", Rows: 5000}
	index := &SamplingIndex{
		Columns: []string{"city"},
		Column1: &TableColumnMeta{Name: "city", DataType: "varchar", DataTypeClass: ColumnDataTypeString},
	}
	samples, err := performSampling(context.Background(), gormDB, meta, index, 2, SamplingMethodSystematic)
	require.NoError(t, err)
	require.Len(t, samples, 2)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestDefaultSamplingBudgetsFitDefaultCacheLimit(t *testing.T) {
	cfg := DefaultTableInfoCacheConfig()
	require.Equal(t, DefaultMaxSampledRows, cfg.MaxSampledRowsPerEntry)
	require.LessOrEqual(t, DefaultSamplePages*DefaultSampleRangeSize, cfg.MaxSampledRowsPerEntry)
	require.LessOrEqual(t, MySQL80SamplePages*DefaultSampleRangeSize, cfg.MaxSampledRowsPerEntry)

	require.Equal(t, DefaultSampleRangeSize, nextSampleWindowLimit(0, DefaultMaxSampledRows))
	require.Equal(t, DefaultSampleRangeSize, nextSampleWindowLimit(DefaultMaxSampledRows-DefaultSampleRangeSize, DefaultMaxSampledRows))
	require.Equal(t, 250, nextSampleWindowLimit(DefaultMaxSampledRows-250, DefaultMaxSampledRows))
	require.Equal(t, 0, nextSampleWindowLimit(DefaultMaxSampledRows, DefaultMaxSampledRows))
	require.Equal(t, 0, nextSampleWindowLimit(DefaultMaxSampledRows+50, DefaultMaxSampledRows))
}

func TestMySQL80SystematicSamplingRespectsDefaultRowBudgetAndCaches(t *testing.T) {
	gormDB, mock := newMockDB(t)
	table, err := relation.QuoteQualified("testdb", "orders")
	require.NoError(t, err)
	col, err := relation.QuoteIdentifier("id")
	require.NoError(t, err)
	boundSQL := "SELECT MIN(" + col + ") as min_val, MAX(" + col + ") as max_val FROM " + table
	rangeSQL, err := samplingRangeQuery(table, "id")
	require.NoError(t, err)

	mock.ExpectQuery(regexp.QuoteMeta(boundSQL)).
		WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(int64(1), int64(200001)))

	for i := 0; i < MySQL80SamplePages; i++ {
		start := int64(1 + i*10000)
		end := start + DefaultSampleRangeSize
		rows := sqlmock.NewRows([]string{"id"})
		for r := 0; r < DefaultSampleRangeSize; r++ {
			rows.AddRow(start + int64(r))
		}
		mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
			WithArgs(start, end, DefaultSampleRangeSize).
			WillReturnRows(rows)
	}

	meta := &TableMeta{Schema: "testdb", Name: "orders", Rows: 200000}
	index := &SamplingIndex{
		Columns: []string{"id"},
		Column1: &TableColumnMeta{Name: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt},
	}
	samples, err := sampleTablePages80WithMethod(context.Background(), gormDB, meta, index, SamplingMethodSystematic)
	require.NoError(t, err)
	require.Len(t, samples, MySQL80SamplePages)
	require.Equal(t, DefaultMaxSampledRows, sampledRows(samples))
	require.NoError(t, mock.ExpectationsWereMet())

	cache := NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)
	info := &TableInfo{
		Meta: meta,
		Stats: &TableStats{
			TotalRows:   meta.Rows,
			PageSamples: samples,
		},
	}
	cache.SetTableInfo("testdb", "orders", info)
	got, ok := cache.GetTableInfo("testdb", "orders")
	require.True(t, ok)
	require.Equal(t, DefaultMaxSampledRows, sampledRows(got.Stats.PageSamples))
	require.Greater(t, got.sampleRevision, uint64(0))
}

func TestSystematicSamplingStopsAtDefaultMaxSampledRows(t *testing.T) {
	gormDB, mock := newMockDB(t)
	table, err := relation.QuoteQualified("testdb", "events")
	require.NoError(t, err)
	col, err := relation.QuoteIdentifier("id")
	require.NoError(t, err)
	boundSQL := "SELECT MIN(" + col + ") as min_val, MAX(" + col + ") as max_val FROM " + table
	rangeSQL, err := samplingRangeQuery(table, "id")
	require.NoError(t, err)

	numPages := 25
	mock.ExpectQuery(regexp.QuoteMeta(boundSQL)).
		WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(int64(1), int64(250001)))

	// Only 20 windows should be queried before hitting DefaultMaxSampledRows=20000.
	for i := 0; i < 20; i++ {
		start := int64(1 + i*10000)
		end := start + DefaultSampleRangeSize
		rows := sqlmock.NewRows([]string{"id"})
		for r := 0; r < DefaultSampleRangeSize; r++ {
			rows.AddRow(start + int64(r))
		}
		mock.ExpectQuery(regexp.QuoteMeta(rangeSQL)).
			WithArgs(start, end, DefaultSampleRangeSize).
			WillReturnRows(rows)
	}

	meta := &TableMeta{Schema: "testdb", Name: "events", Rows: 250000}
	index := &SamplingIndex{
		Columns: []string{"id"},
		Column1: &TableColumnMeta{Name: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt},
	}
	samples, err := performSampling(context.Background(), gormDB, meta, index, numPages, SamplingMethodSystematic)
	require.NoError(t, err)
	require.Len(t, samples, 20)
	require.Equal(t, DefaultMaxSampledRows, sampledRows(samples))
	require.NoError(t, mock.ExpectationsWereMet())
}
