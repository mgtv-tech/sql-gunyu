package explain

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

const sampleExplainJSON = `[
  {
    "Plan": {
      "Node Type": "Limit",
      "Startup Cost": 0.42,
      "Total Cost": 12.34,
      "Plan Rows": 10,
      "Plan Width": 16,
      "Plans": [
        {
          "Node Type": "Sort",
          "Sort Key": ["u.created_at"],
          "Plan Rows": 10,
          "Plans": [
            {
              "Node Type": "Hash Join",
              "Hash Cond": "(o.user_id = u.id)",
              "Plan Rows": 1000,
              "Plans": [
                {
                  "Node Type": "Seq Scan",
                  "Relation Name": "users",
                  "Alias": "u",
                  "Filter": "(city = 'shanghai'::text)",
                  "Plan Rows": 1000,
                  "Plan Width": 64
                },
                {
                  "Node Type": "Index Scan",
                  "Relation Name": "orders",
                  "Alias": "o",
                  "Index Name": "idx_orders_user_id",
                  "Index Cond": "(user_id = u.id)",
                  "Plan Rows": 100,
                  "Plan Width": 32
                }
              ]
            }
          ]
        }
      ]
    },
    "Planning Time": 0.2
  }
]`

func TestBuildExplainSQLUsesPostgreSQLSafeOptions(t *testing.T) {
	got, err := BuildExplainSQL(" SELECT * FROM users; ")
	if err != nil {
		t.Fatalf("BuildExplainSQL() error = %v", err)
	}
	want := "EXPLAIN (FORMAT JSON, COSTS TRUE, ANALYZE FALSE) SELECT * FROM users"
	if got != want {
		t.Fatalf("unexpected explain SQL:\n got: %s\nwant: %s", got, want)
	}
	if strings.Contains(got, "ANALYZE TRUE") {
		t.Fatalf("Explain SQL must not enable ANALYZE: %s", got)
	}
}

func TestParseRecognizesPostgreSQLPlanNodes(t *testing.T) {
	result, err := Parse("SELECT * FROM users", []byte(sampleExplainJSON))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if result.Plan == nil || result.Plan.NodeType != "Limit" {
		t.Fatalf("unexpected root plan: %#v", result.Plan)
	}
	if len(result.FindNodesByType("Seq Scan")) != 1 {
		t.Fatalf("expected one Seq Scan node")
	}
	if len(result.FindNodesByType("Index Scan")) != 1 {
		t.Fatalf("expected one Index Scan node")
	}
	if len(result.FindNodesByType("Sort")) != 1 {
		t.Fatalf("expected one Sort node")
	}
	joins := result.JoinNodes()
	if len(joins) != 1 || joins[0].NodeType != "Hash Join" {
		t.Fatalf("expected one Hash Join node, got %#v", joins)
	}
	if result.NormalizedPlan == nil || result.NormalizedPlan.Children[0].SortKeys[0] != "u.created_at" {
		t.Fatalf("unexpected normalized plan: %#v", result.NormalizedPlan)
	}
}

func TestExplainRunsPostgreSQLExplainAndParsesJSON(t *testing.T) {
	conn, mock, cleanup := newMockPostgresDB(t)
	defer cleanup()

	sqlText := "SELECT * FROM users WHERE city = 'shanghai';"
	explainSQL := "EXPLAIN (FORMAT JSON, COSTS TRUE, ANALYZE FALSE) SELECT * FROM users WHERE city = 'shanghai'"
	mock.ExpectQuery(regexp.QuoteMeta(explainSQL)).
		WillReturnRows(sqlmock.NewRows([]string{"QUERY PLAN"}).AddRow(sampleExplainJSON))

	result, err := Explain(context.Background(), conn, sqlText)
	if err != nil {
		t.Fatalf("Explain() error = %v", err)
	}
	if result.SQL != sqlText {
		t.Fatalf("unexpected SQL: %q", result.SQL)
	}
	if len(result.FindNodesByType("Seq Scan", "Index Scan", "Sort")) != 3 {
		t.Fatalf("expected Seq Scan, Index Scan, and Sort nodes, got %#v", result.Plan)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sql expectations: %v", err)
	}
}

func newMockPostgresDB(t *testing.T) (*gorm.DB, sqlmock.Sqlmock, func()) {
	t.Helper()

	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New() error = %v", err)
	}
	conn, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{
		DisableAutomaticPing: true,
	})
	if err != nil {
		_ = sqlDB.Close()
		t.Fatalf("gorm.Open() error = %v", err)
	}
	return conn, mock, func() {
		_ = sqlDB.Close()
	}
}
