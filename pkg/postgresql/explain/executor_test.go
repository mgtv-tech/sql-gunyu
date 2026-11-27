package explain

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestExecuteUsesSafeExplainWithoutAnalyze(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	raw, err := os.ReadFile("testdata/postgresql16_hash_join.json")
	if err != nil {
		t.Fatal(err)
	}
	sql := "SELECT a.id FROM accounts a JOIN events e ON e.account_id = a.id"
	wantQuery := ExplainPrefix + sql
	if strings.Contains(strings.ToUpper(ExplainPrefix), "ANALYZE") {
		t.Fatalf("unsafe EXPLAIN prefix: %s", ExplainPrefix)
	}
	mock.ExpectQuery(regexp.QuoteMeta(wantQuery)).WillReturnRows(
		sqlmock.NewRows([]string{"QUERY PLAN"}).AddRow(string(raw)),
	)

	plan, err := Execute(context.Background(), database, sql, "16.6")
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if plan.Root.TotalCost != 48.2 {
		t.Fatalf("plan=%#v", plan)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestExecuteDMLUsesOnlyPlanningExplain(t *testing.T) {
	for _, statement := range []string{"UPDATE events SET active = false WHERE id = 1", "DELETE FROM events WHERE id = 1", "INSERT INTO events(id) VALUES (1)"} {
		t.Run(statement, func(t *testing.T) {
			database, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = database.Close() })
			mock.ExpectQuery("^" + regexp.QuoteMeta(ExplainPrefix+statement) + "$").WillReturnRows(sqlmock.NewRows([]string{"QUERY PLAN"}).AddRow(`[{"Plan":{"Node Type":"ModifyTable","Plan Rows":0}}]`))
			plan, err := Execute(context.Background(), database, statement, "17.10")
			if err != nil {
				t.Fatal(err)
			}
			if plan.Root.NodeType != "ModifyTable" || plan.Root.Runtime().Executed() {
				t.Fatalf("plan=%+v", plan.Root)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestParamRefAndMultipleStatementsNeverReachExplainExecutor(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })

	_, err = Execute(context.Background(), database, "SELECT * FROM accounts WHERE id = $1", "17.2")
	var parameterized *parser.ParameterizedSQLError
	if !errors.As(err, &parameterized) {
		t.Fatalf("parameter error=%T %v", err, err)
	}
	_, err = Execute(context.Background(), database, "SELECT 1; SELECT 2", "17.2")
	var multiple *parser.MultipleStatementsError
	if !errors.As(err, &multiple) {
		t.Fatalf("multiple statement error=%T %v", err, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unsafe EXPLAIN query was executed: %v", err)
	}
}
