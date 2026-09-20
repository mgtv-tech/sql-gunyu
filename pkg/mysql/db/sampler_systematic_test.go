package db

import (
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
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
	samples, err := performSampling(gormDB, meta, index, 2, SamplingMethodSystematic)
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
	samples, err := performSampling(gormDB, meta, index, 2, SamplingMethodSystematic)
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
		WithArgs(DefaultSampleRangeSize, int64(50)).
		WillReturnRows(sqlmock.NewRows([]string{"city"}).AddRow("b"))

	meta := &TableMeta{Schema: "testdb", Name: "logs", Rows: 100}
	index := &SamplingIndex{
		Columns: []string{"city"},
		Column1: &TableColumnMeta{Name: "city", DataType: "varchar", DataTypeClass: ColumnDataTypeString},
	}
	samples, err := performSampling(gormDB, meta, index, 2, SamplingMethodSystematic)
	require.NoError(t, err)
	require.NotEmpty(t, samples)
	require.NoError(t, mock.ExpectationsWereMet())
}
