package explain

import (
	"context"
	"errors"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
	"regexp"
	"testing"
)

func TestExplainIterationFailureIsNotSuccess(t *testing.T) {
	for _, at := range []int{0, 1} {
		database, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = database.Close() })
		failure := errors.New("iteration evidence unavailable")
		rows := sqlmock.NewRows([]string{"QUERY PLAN"}).AddRow(`[{"Plan":{"Node Type":"Result","Plan Rows":1}}]`).AddRow(`[]`).RowError(at, failure)
		mock.ExpectQuery("^" + regexp.QuoteMeta(ExplainPrefix+"SELECT 1") + "$").WillReturnRows(rows).RowsWillBeClosed()
		plan, err := Execute(context.Background(), database, "SELECT 1", "17.10")
		if plan != nil || !errors.Is(err, failure) {
			t.Fatalf("iteration %d plan=%+v error=%v", at, plan, err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExplainStatementSupportMatrix(t *testing.T) {
	for _, tc := range []struct {
		sql       string
		supported bool
	}{
		{"SELECT * FROM orders WHERE user_id=42", true},
		{"WITH recent AS (SELECT id FROM orders) SELECT id FROM recent", true},
		{"SELECT id FROM current_orders UNION ALL SELECT id FROM archived_orders", true},
		{"UPDATE orders SET status='paid' WHERE id=42", true},
		{"SHOW ALL", false}, {"COMMIT", false}, {"ALTER TABLE orders ADD COLUMN note text", false}, {"SELECT FROM", false},
	} {
		t.Run(tc.sql, func(t *testing.T) {
			database, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = database.Close() })
			if tc.supported {
				mock.ExpectQuery("^" + regexp.QuoteMeta(ExplainPrefix+tc.sql) + "$").WillReturnRows(sqlmock.NewRows([]string{"QUERY PLAN"}).AddRow(`[{"Plan":{"Node Type":"Result","Plan Rows":1}}]`)).RowsWillBeClosed()
			}
			plan, err := Execute(context.Background(), database, tc.sql, "16.6")
			if tc.supported && (err != nil || plan == nil) {
				t.Fatalf("supported query failed: %v", err)
			}
			if !tc.supported && (err == nil || plan != nil) {
				t.Fatal("unsupported statement reached planner")
			}
			if !tc.supported {
				var syntax *parser.SyntaxError
				var capability *parser.UnsupportedStatementError
				if tc.sql == "SELECT FROM" {
					if !errors.As(err, &syntax) || errors.As(err, &capability) {
						t.Fatalf("syntax error became capability error: %v", err)
					}
				} else if !errors.As(err, &capability) {
					t.Fatalf("unsupported statement lost capability error: %v", err)
				}
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
