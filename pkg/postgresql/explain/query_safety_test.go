package explain

import (
	"context"
	"errors"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestExplainFaults(t *testing.T) {
	permission := &pgconn.PgError{Code: "42501", Message: "insufficient privilege"}
	for _, tc := range []struct {
		id      string
		failure error
		raw     string
	}{{"matrix.fault.explain_canceled", context.Canceled, ""}, {"matrix.fault.explain_deadline", context.DeadlineExceeded, ""}, {"matrix.fault.explain_permission", permission, ""}, {"matrix.fault.explain_malformed", nil, `[{"Plan":`}} {
		t.Run(tc.id, func(t *testing.T) {
			database, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = database.Close() })
			query := mock.ExpectQuery("^" + regexp.QuoteMeta(ExplainPrefix+`SELECT * FROM users WHERE id = 1`) + "$")
			if tc.failure != nil {
				query.WillReturnError(tc.failure)
			} else {
				query.WillReturnRows(sqlmock.NewRows([]string{"QUERY PLAN"}).AddRow(tc.raw)).RowsWillBeClosed()
			}
			plan, err := Execute(context.Background(), database, `SELECT * FROM users WHERE id = 1`, "17.10")
			if plan != nil || err == nil {
				t.Fatalf("partial plan escaped failed evidence: plan=%+v error=%v", plan, err)
			}
			if tc.failure != nil && !errors.Is(err, tc.failure) {
				t.Fatalf("lost cause: %v", err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestDMLReadOnly(t *testing.T) {
	for _, tc := range []struct{ id, sql string }{{"matrix.safety.update", `UPDATE users SET city = 'South' WHERE id = 1`}, {"matrix.safety.delete", `DELETE FROM users WHERE id = 1`}} {
		t.Run(tc.id, func(t *testing.T) {
			database, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = database.Close() })
			mock.ExpectQuery("^" + regexp.QuoteMeta(ExplainPrefix+tc.sql) + "$").WillReturnRows(sqlmock.NewRows([]string{"QUERY PLAN"}).AddRow(`[{"Plan":{"Node Type":"ModifyTable","Plan Rows":0,"Plans":[{"Node Type":"Index Scan","Relation Name":"users","Index Name":"users_pkey","Plan Rows":1}]}}]`)).RowsWillBeClosed()
			plan, err := Execute(context.Background(), database, tc.sql, "17.10")
			if err != nil {
				t.Fatal(err)
			}
			if plan.Root.NodeType != "ModifyTable" || len(plan.Root.Children) != 1 || plan.Root.Children[0].Relation != "users" || plan.Root.Runtime().Executed() {
				t.Fatalf("unsafe planning evidence: %+v", plan)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
