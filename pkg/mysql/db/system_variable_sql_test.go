package db

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

func TestGetSystemVariableRejectsMaliciousNamesBeforeSQL(t *testing.T) {
	malicious := []struct {
		name  string
		value string
	}{
		{name: "quote-semicolon", value: "foo'; DROP TABLE t; --"},
		{name: "double-quote", value: `foo" OR "1"="1`},
		{name: "spaces", value: "max allowed packet"},
		{name: "hyphen", value: "sql-mode"},
		{name: "semicolon", value: "foo;SHOW VARIABLES"},
		{name: "backtick", value: "foo`bar"},
		{name: "empty", value: ""},
	}
	for _, test := range malicious {
		t.Run(test.name, func(t *testing.T) {
			gormDB, mock := newMockDB(t)
			_, err := GetSystemVariable(context.Background(), gormDB, test.value)
			require.Error(t, err)
			require.Contains(t, err.Error(), "invalid variable name")
			require.NoError(t, mock.ExpectationsWereMet(), "malicious varName %q must be rejected before any SQL", test.value)
		})
	}
}

func TestGetSystemVariableAllowsUnderscoreNames(t *testing.T) {
	gormDB, mock := newMockDB(t)
	query := "SHOW GLOBAL VARIABLES LIKE 'max_allowed_packet'"
	mock.ExpectQuery(regexp.QuoteMeta(query)).
		WillReturnRows(sqlmock.NewRows([]string{"Variable_name", "Value"}).AddRow("max_allowed_packet", "67108864"))
	got, err := GetSystemVariable(context.Background(), gormDB, "max_allowed_packet")
	require.NoError(t, err)
	require.Equal(t, "67108864", got)
	require.NoError(t, mock.ExpectationsWereMet())
	require.True(t, strings.Contains(query, "max_allowed_packet"))
}
