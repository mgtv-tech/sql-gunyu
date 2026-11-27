package db

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func TestShowCreateSchemaQuotesReservedAndBacktickNames(t *testing.T) {
	tests := []struct {
		name   string
		schema string
	}{
		{name: "reserved", schema: "select"},
		{name: "backtick", schema: "we`ird"},
		{name: "multistatement", schema: "db`; DROP DATABASE x; SELECT 1"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gormDB, mock := newMockDB(t)
			quoted, err := relation.QuoteIdentifier(test.schema)
			require.NoError(t, err)
			query := "SHOW CREATE DATABASE " + quoted
			require.Equal(t, 0, unquotedStatementBreaks(query))
			mock.ExpectQuery(regexp.QuoteMeta(query)).
				WillReturnRows(sqlmock.NewRows([]string{"Database", "Create Database"}).
					AddRow(test.schema, "CREATE DATABASE "+quoted))
			got, err := ShowCreateSchema(context.Background(), gormDB, test.schema)
			require.NoError(t, err)
			require.True(t, strings.HasPrefix(got, "CREATE DATABASE "))
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestShowCreateTableQuotesQualifiedIdentifiers(t *testing.T) {
	schema, table := "select", "order"
	gormDB, mock := newMockDB(t)
	quoted, err := relation.QuoteQualified(schema, table)
	require.NoError(t, err)
	query := "SHOW CREATE TABLE " + quoted
	require.Equal(t, 0, unquotedStatementBreaks(query))
	mock.ExpectQuery(regexp.QuoteMeta(query)).
		WillReturnRows(sqlmock.NewRows([]string{"Table", "Create Table"}).
			AddRow(table, "CREATE TABLE "+quoted+" (id int)"))
	got, err := ShowCreateTableSQL(context.Background(), gormDB, schema, table)
	require.NoError(t, err)
	require.Contains(t, got, "CREATE TABLE")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestShowCreateTableRejectsIdentifierBreakout(t *testing.T) {
	schema := "db`; DROP TABLE t; --"
	table := "users`; GRANT ALL ON *.* TO 'x'@'%'"
	quoted, err := relation.QuoteQualified(schema, table)
	require.NoError(t, err)
	require.Equal(t, 0, unquotedStatementBreaks("SHOW CREATE TABLE "+quoted))
	require.Contains(t, quoted, "``")

	gormDB, mock := newMockDB(t)
	query := "SHOW CREATE TABLE " + quoted
	mock.ExpectQuery(regexp.QuoteMeta(query)).
		WillReturnRows(sqlmock.NewRows([]string{"Table", "Create Table"}).AddRow("users", "CREATE TABLE x"))
	_, err = ShowCreateTableSQL(context.Background(), gormDB, schema, table)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestQueryColMinMaxQuotesReservedColumn(t *testing.T) {
	table, err := relation.QuoteQualified("select", "users")
	require.NoError(t, err)
	index := &SamplingIndex{
		Columns: []string{"select"},
		Column1: &TableColumnMeta{Name: "select", DataType: "int", DataTypeClass: ColumnDataTypeInt},
	}
	col, err := relation.QuoteIdentifier("select")
	require.NoError(t, err)
	query := "SELECT MIN(" + col + ") as min_val, MAX(" + col + ") as max_val FROM " + table
	require.Equal(t, 0, unquotedStatementBreaks(query))

	gormDB, mock := newMockDB(t)
	mock.ExpectQuery(regexp.QuoteMeta(query)).
		WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(int64(1), int64(9)))
	minInt, maxInt, _, _, err := queryColMinMax(context.Background(), gormDB, table, index)
	require.NoError(t, err)
	require.Equal(t, int64(1), minInt)
	require.Equal(t, int64(9), maxInt)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSamplingRangeQueryQuotesBacktickColumn(t *testing.T) {
	table, err := relation.QuoteQualified("db`;x", "we`ird")
	require.NoError(t, err)
	query, err := samplingRangeQuery(table, "a`b")
	require.NoError(t, err)
	require.Equal(t, 0, unquotedStatementBreaks(query))
	wantCol, err := relation.QuoteIdentifier("a`b")
	require.NoError(t, err)
	want := "SELECT * FROM " + table + " WHERE " + wantCol + " >= ? AND " + wantCol + " <= ? LIMIT ?"
	require.Equal(t, want, query)

	gormDB, mock := newMockDB(t)
	mock.ExpectQuery(regexp.QuoteMeta(query)).
		WithArgs(1, 2, 3).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	rows, err := gormDB.Raw(query, 1, 2, 3).Rows()
	require.NoError(t, err)
	require.True(t, rows.Next())
	require.NoError(t, rows.Close())
	require.NoError(t, mock.ExpectationsWereMet())
}

func unquotedStatementBreaks(sql string) int {
	breaks := 0
	inIdent := false
	for i := 0; i < len(sql); i++ {
		if sql[i] == '`' {
			if inIdent && i+1 < len(sql) && sql[i+1] == '`' {
				i++
				continue
			}
			inIdent = !inIdent
			continue
		}
		if !inIdent && sql[i] == ';' {
			breaks++
		}
	}
	return breaks
}
