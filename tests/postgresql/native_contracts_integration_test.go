//go:build postgresql_integration

package postgresql_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

type migrationCleanupExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}
type migrationCleanupAuditor interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Failed cleanup remains a failure even if the independent audit sees no rows.
func migrationRollbackAndAudit(ctx context.Context, executor migrationCleanupExecutor, auditor migrationCleanupAuditor, schema string) error {
	_, rollbackErr := executor.ExecContext(ctx, "ROLLBACK")
	var remaining int
	auditErr := auditor.QueryRowContext(ctx, `SELECT count(*) FROM pg_catalog.pg_namespace WHERE nspname=$1`, schema).Scan(&remaining)
	if auditErr == nil && remaining != 0 {
		auditErr = fmt.Errorf("migration schema leftover audit found %d namespaces", remaining)
	}
	return errors.Join(rollbackErr, auditErr)
}

func TestNativeCleanupFailures(t *testing.T) {
	for _, tc := range []struct {
		name            string
		rollback, audit error
		remaining       int
	}{
		{name: "clean"}, {name: "rollback failure empty audit", rollback: errors.New("rollback failure")}, {name: "audit failure", audit: errors.New("audit failure")}, {name: "leftover", remaining: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
			if err != nil {
				t.Fatal(err)
			}
			defer database.Close()
			rollback := mock.ExpectExec("ROLLBACK")
			if tc.rollback != nil {
				rollback.WillReturnError(tc.rollback)
			} else {
				rollback.WillReturnResult(sqlmock.NewResult(0, 0))
			}
			audit := mock.ExpectQuery(`SELECT count(*) FROM pg_catalog.pg_namespace WHERE nspname=$1`).WithArgs("sql_gunyu_mysql_migration")
			if tc.audit != nil {
				audit.WillReturnError(tc.audit)
			} else {
				audit.WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(tc.remaining)).RowsWillBeClosed()
			}
			err = migrationRollbackAndAudit(context.Background(), database, database, "sql_gunyu_mysql_migration")
			if (err != nil) != (tc.rollback != nil || tc.audit != nil || tc.remaining > 0) {
				t.Fatalf("cleanup error=%v", err)
			}
			if tc.rollback != nil && !errors.Is(err, tc.rollback) || tc.audit != nil && !errors.Is(err, tc.audit) {
				t.Fatal("cleanup error cause lost")
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
