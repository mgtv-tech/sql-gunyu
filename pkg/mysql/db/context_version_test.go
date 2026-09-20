package db

import (
	"context"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNewDBContextWithTableCacheDoesNotPanicWhenVersionLookupFails(t *testing.T) {
	gormDB, mock := newMockDB(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT VERSION()")).
		WillReturnError(context.DeadlineExceeded)

	require.NotPanics(t, func() {
		ctx := NewDBContextWithTableCache(context.Background(), gormDB, nil)
		require.NotNil(t, ctx)
	})
	require.NoError(t, mock.ExpectationsWereMet())
}
