package db

import (
	"context"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

func TestGetBufferPoolSizeReadsVariable(t *testing.T) {
	gormDB, mock := newMockDB(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT @@innodb_buffer_pool_size")).
		WillReturnRows(sqlmock.NewRows([]string{"@@innodb_buffer_pool_size"}).AddRow(int64(256 * 1024 * 1024)))

	got := getBufferPoolSize(context.Background(), gormDB)
	require.Equal(t, int64(256*1024*1024), got)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestGetBufferPoolSizeNilDBUsesDefault(t *testing.T) {
	require.Equal(t, int64(100*1024*1024), getBufferPoolSize(context.Background(), nil))
}

func TestScanSQLRowInt64NilRowDoesNotPanic(t *testing.T) {
	require.NotPanics(t, func() {
		var dest int64
		err := scanSQLRowInt64(nil, context.Canceled, &dest)
		require.ErrorIs(t, err, context.Canceled)
		require.Zero(t, dest)
	})
}
