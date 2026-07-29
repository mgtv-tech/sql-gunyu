package explain

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser"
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
