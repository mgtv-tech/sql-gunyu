package mysql

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	sqlgunyu "github.com/mgtv-tech/sql-gunyu"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func TestAgentExplainRejectsUnsupportedStatementBeforeDatabaseAccess(t *testing.T) {
	agent := &Agent{}
	result, err := agent.Explain(context.Background(), "SHOW TABLES")
	if result == nil || result.Execution == nil || result.Execution.Status != "FAILED" || result.NativeExplain != nil {
		t.Fatalf("Explain() must retain failure execution without plan: %+v", result)
	}
	if !errors.Is(err, sqlgunyu.ErrExplainUnsupported) {
		t.Fatalf("Explain() error = %v, want sqlgunyu.ErrExplainUnsupported", err)
	}
}

func TestCheckExplainCapabilityDefersParserErrorsToDatabase(t *testing.T) {
	if err := checkExplainCapability("SELECT FROM"); err != nil {
		t.Fatalf("checkExplainCapability() error = %v, want database fallback", err)
	}
}

func TestAgentExplainRejectsUnsafePayloadsBeforeDatabaseAccess(t *testing.T) {
	cases := []struct {
		name string
		sql  string
	}{
		{name: "explain_analyze", sql: "ANALYZE SELECT SLEEP(60)"},
		{name: "explain_analyze_block_comment", sql: "/* comment */ ANALYZE SELECT * FROM orders"},
		{name: "explain_analyze_dash_comment", sql: "-- comment\nANALYZE SELECT 1"},
		{name: "explain_analyze_hash_comment", sql: "# comment\nANALYZE SELECT 1"},
		{name: "for_connection", sql: "FOR CONNECTION 42"},
		{name: "format_modifier", sql: "FORMAT=TREE SELECT 1"},
		{name: "mysql_conditional_comment_analyze", sql: "/*!80045 ANALYZE */ SELECT SLEEP(60)"},
		{name: "mariadb_conditional_comment_analyze", sql: "/*M!100500 ANALYZE */ SELECT 1"},
		{name: "multi_statement", sql: "SELECT 1; DROP TABLE users"},
		{name: "mid_query_conditional_comment", sql: "SELECT 1 /*!80045 ; DROP TABLE users */"},
		{name: "nul_byte", sql: "SELECT 1\x00"},
		{name: "bare_table_show_columns", sql: "orders"},
	}

	agent := &Agent{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := agent.Explain(context.Background(), tc.sql)
			if result == nil || result.Execution == nil || result.Execution.Status != "FAILED" || result.NativeExplain != nil {
				t.Fatalf("Explain(%q) must fail without native plan: %+v", tc.sql, result)
			}
			if !errors.Is(err, sqlgunyu.ErrExplainUnsupported) {
				t.Fatalf("Explain(%q) error = %v, want sqlgunyu.ErrExplainUnsupported", tc.sql, err)
			}
		})
	}
}

func TestConnectedAnalyzeDoesNotExecuteExplainForConditionalCommentBypass(t *testing.T) {
	cases := []struct {
		name string
		sql  string
	}{
		{
			name: "mariadb_executable_analyze_comment",
			sql:  "/*M!100500 ANALYZE */ SELECT id FROM orders WHERE user_id = 1",
		},
		{
			name: "mysql_executable_conditional_comment",
			sql:  "SELECT /*!80045 id */ FROM orders WHERE user_id = 1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			agent, mock := newMockConnectedAgent(t, "db_a")
			// Both queries parse cleanly in TiDB as SELECT, yet contain
			// executable conditional comments. Connected analysis must refuse
			// online EXPLAIN without sending any query to the database.
			res, err := agent.Analyze(context.Background(), tc.sql)
			if err != nil {
				t.Fatalf("Analyze(%q) error = %v, want static fallback without DB execution", tc.sql, err)
			}
			if res == nil {
				t.Fatalf("Analyze(%q) result is nil", tc.sql)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatalf("unexpected database query executed for %q: %v", tc.sql, err)
			}
		})
	}
}

func TestParseSafeMySQLDSNDisablesDangerousFlags(t *testing.T) {
	cfg, err := parseSafeMySQLDSN("user:pass@tcp(127.0.0.1:3306)/app_db?parseTime=true&multiStatements=true&allowAllFiles=true")
	if err != nil {
		t.Fatalf("parseSafeMySQLDSN() error = %v", err)
	}
	if cfg.MultiStatements {
		t.Fatal("parseSafeMySQLDSN() left MultiStatements = true, want false")
	}
	if cfg.AllowAllFiles {
		t.Fatal("parseSafeMySQLDSN() left AllowAllFiles = true, want false")
	}
	if !cfg.ParseTime || cfg.DBName != "app_db" {
		t.Fatalf("parseSafeMySQLDSN() unexpectedly altered safe DSN settings: ParseTime=%v DBName=%q", cfg.ParseTime, cfg.DBName)
	}
}

//go:noinline
func runAgentExplainAndCloseForGC(t *testing.T, finalized chan struct{}) {
	t.Helper()

	pool, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	conn, err := gorm.Open(gormmysql.New(gormmysql.Config{
		Conn:                      pool,
		SkipInitializeWithVersion: true,
	}), &gorm.Config{
		DisableAutomaticPing: true,
		Logger:               logger.Discard,
	})
	if err != nil {
		_ = pool.Close()
		t.Fatalf("gorm.Open: %v", err)
	}

	agent, err := NewAgent(
		context.Background(),
		"",
		WithSchema("demo"),
		WithDefaultLanguage("en"),
		WithCharset("utf8mb4"),
		WithCollation("utf8mb4_bin"),
	)
	if err != nil {
		_ = pool.Close()
		t.Fatalf("NewAgent: %v", err)
	}
	agent.openResources = func(context.Context, string) (*onlineResources, error) {
		return &onlineResources{
			db:            conn,
			canonicalizer: relation.MustCanonicalizer(1),
			server:        analysis.ServerVersion{Raw: "8.0.36", Num: 80036, Major: 8, Minor: 0},
		}, nil
	}

	runtime.SetFinalizer(agent.catalog, func(*sqli18n.Catalog) {
		close(finalized)
	})

	const query = "SELECT id FROM orders WHERE user_id = 1"
	mock.ExpectExec("USE `demo`").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("EXPLAIN " + query).WillReturnRows(sqlmock.NewRows([]string{
		"id", "select_type", "table", "partitions", "type", "possible_keys",
		"key", "key_len", "ref", "rows", "filtered", "Extra",
	}).AddRow(
		1, "SIMPLE", "orders", nil, "ALL", nil,
		nil, nil, nil, 2048, 100, "Using where",
	))

	result, err := agent.Explain(context.Background(), query)
	if err != nil {
		agent.Close()
		t.Fatalf("Explain() error = %v", err)
	}
	if result == nil || result.Database != "demo" || len(result.Rows) != 1 {
		agent.Close()
		t.Fatalf("Explain() result = %+v, want 1 row in demo", result)
	}
	if result.Rows[0].RelationLabel != "orders" || result.Rows[0].NativeMethod != "ALL" {
		agent.Close()
		t.Fatalf("Explain() row = %+v, want orders/ALL", result.Rows[0])
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		agent.Close()
		t.Fatalf("sqlmock expectations: %v", err)
	}

	agent.Close()
}

func TestAgentExplainDoesNotRetainCatalogAfterClose(t *testing.T) {
	finalized := make(chan struct{})
	runAgentExplainAndCloseForGC(t, finalized)

	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		runtime.GC()
		select {
		case <-finalized:
			return
		case <-deadline.C:
			t.Fatal("agent i18n.Catalog was still retained after Agent.Explain and Agent.Close")
		default:
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func TestParseSafeMySQLDSNDecodesCatalogTimes(t *testing.T) {
	for _, suffix := range []string{"", "?parseTime=false"} {
		cfg, err := parseSafeMySQLDSN("user@tcp(127.0.0.1:3306)/app_db" + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.ParseTime {
			t.Errorf("DSN suffix %q must support scanning catalog timestamps into sql.NullTime", suffix)
		}
	}
}
