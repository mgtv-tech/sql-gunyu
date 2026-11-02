package db

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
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

func TestVersionLookupDoesNotLogDriverDetails(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	gormDB, mock := newMockDB(t)
	const privateDetail = "access denied for synthetic_user@synthetic_host"
	mock.ExpectQuery(regexp.QuoteMeta("SELECT VERSION()")).WillReturnError(errors.New(privateDetail))
	version := GetMySQLVersion(context.Background(), gormDB)
	require.False(t, version.IsValid())
	require.NotContains(t, logs.String(), privateDetail)
	require.NoError(t, mock.ExpectationsWereMet())
}
