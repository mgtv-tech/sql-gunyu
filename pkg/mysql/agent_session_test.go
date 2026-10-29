package mysql

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer"
	mysqlparser "git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
)

func mustParseStatement(t *testing.T, sql string) mysqlparser.StmtNode {
	t.Helper()
	stmt, err := parseStatement(sql)
	if err != nil {
		t.Fatalf("parse %q: %v", sql, err)
	}
	return stmt
}

func newMockConnectedAgent(t *testing.T, defaultDatabase string) (*Agent, sqlmock.Sqlmock) {
	t.Helper()
	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	gormDB, err := gorm.Open(mysql.New(mysql.Config{
		Conn:                      sqlDB,
		SkipInitializeWithVersion: true,
	}), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("gorm.Open: %v", err)
	}
	return &Agent{
		opts:             &agentOptions{schema: defaultDatabase, language: "en"},
		db:               gormDB,
		optimizer:        optimizer.NewOptimizer(),
		defaultDatabase:  defaultDatabase,
		canonicalizerSet: true,
	}, mock
}

func TestResolveSessionDatabasePrefersRequestDefault(t *testing.T) {
	agent := newOfflineMySQLAgent("db_a")
	req, err := agent.prepareRequest()
	if err != nil {
		t.Fatalf("prepareRequest: %v", err)
	}
	stmt := mustParseStatement(t, "SELECT id FROM db_b.users JOIN db_c.orders ON db_b.users.id = db_c.orders.user_id")
	if err := agent.resolveSessionDatabase(&req, stmt); err != nil {
		t.Fatalf("resolveSessionDatabase: %v", err)
	}
	if req.requestDefault != "db_a" {
		t.Fatalf("requestDefault = %q, want db_a", req.requestDefault)
	}
	if req.sessionDatabase != "db_a" {
		t.Fatalf("sessionDatabase = %q, want request default db_a", req.sessionDatabase)
	}
}

func TestResolveSessionDatabaseRequestOptionOverridesAgentDefault(t *testing.T) {
	agent := newOfflineMySQLAgent("db_a")
	req, err := agent.prepareRequest(WithRequestDatabase("db_c"))
	if err != nil {
		t.Fatalf("prepareRequest: %v", err)
	}
	stmt := mustParseStatement(t, "SELECT id FROM users")
	if err := agent.resolveSessionDatabase(&req, stmt); err != nil {
		t.Fatalf("resolveSessionDatabase: %v", err)
	}
	if req.requestDefault != "db_c" || req.sessionDatabase != "db_c" {
		t.Fatalf("requestDefault=%q sessionDatabase=%q, want db_c", req.requestDefault, req.sessionDatabase)
	}
}

func TestResolveSessionDatabaseDerivesSingleExplicitDatabase(t *testing.T) {
	agent := newOfflineMySQLAgent("")
	req, err := agent.prepareRequest()
	if err != nil {
		t.Fatalf("prepareRequest: %v", err)
	}
	stmt := mustParseStatement(t, "SELECT u.id FROM db_b.users u JOIN db_b.orders o ON u.id = o.user_id")
	if err := agent.resolveSessionDatabase(&req, stmt); err != nil {
		t.Fatalf("resolveSessionDatabase: %v", err)
	}
	if req.requestDefault != "" {
		t.Fatalf("deriving sessionDatabase must not fill requestDefault, got %q", req.requestDefault)
	}
	if req.sessionDatabase != "db_b" {
		t.Fatalf("sessionDatabase = %q, want derived db_b", req.sessionDatabase)
	}
}

func TestResolveSessionDatabaseExplicitRelationDoesNotChangeRequestDefault(t *testing.T) {
	agent := newOfflineMySQLAgent("db_a")
	req, err := agent.prepareRequest()
	if err != nil {
		t.Fatalf("prepareRequest: %v", err)
	}
	stmt := mustParseStatement(t, "SELECT id FROM db_b.users")
	if err := agent.resolveSessionDatabase(&req, stmt); err != nil {
		t.Fatalf("resolveSessionDatabase: %v", err)
	}
	if req.requestDefault != "db_a" {
		t.Fatalf("explicit db_b.users must not replace requestDefault, got %q", req.requestDefault)
	}
	if req.sessionDatabase != "db_a" {
		t.Fatalf("sessionDatabase = %q, want unchanged request default", req.sessionDatabase)
	}
}

func TestResolveSessionDatabaseRequiresDefaultForUnqualifiedTable(t *testing.T) {
	agent := newOfflineMySQLAgent("")
	req, err := agent.prepareRequest()
	if err != nil {
		t.Fatalf("prepareRequest: %v", err)
	}
	stmt := mustParseStatement(t, "SELECT id FROM users")
	err = agent.resolveSessionDatabase(&req, stmt)
	if !errors.Is(err, ErrDatabaseRequired) {
		t.Fatalf("error = %v, want ErrDatabaseRequired", err)
	}
}

func TestResolveSessionDatabaseRequiresDefaultForMultipleExplicitDatabases(t *testing.T) {
	agent := newOfflineMySQLAgent("")
	req, err := agent.prepareRequest()
	if err != nil {
		t.Fatalf("prepareRequest: %v", err)
	}
	stmt := mustParseStatement(t, "SELECT u.id FROM db_a.users u JOIN db_b.orders o ON u.id = o.user_id")
	err = agent.resolveSessionDatabase(&req, stmt)
	if !errors.Is(err, ErrDatabaseRequired) {
		t.Fatalf("error = %v, want ErrDatabaseRequired", err)
	}
	if req.requestDefault != "" {
		t.Fatalf("failed resolve must not invent requestDefault, got %q", req.requestDefault)
	}
}

func TestResolveSessionDatabaseRequiresDefaultWhenNoPhysicalRelation(t *testing.T) {
	agent := newOfflineMySQLAgent("")
	req, err := agent.prepareRequest()
	if err != nil {
		t.Fatalf("prepareRequest: %v", err)
	}
	stmt := mustParseStatement(t, "SELECT 1")
	err = agent.resolveSessionDatabase(&req, stmt)
	if !errors.Is(err, ErrDatabaseRequired) {
		t.Fatalf("error = %v, want ErrDatabaseRequired", err)
	}
}

func TestResolveSessionDatabaseNilStatementRequiresDatabase(t *testing.T) {
	agent := newOfflineMySQLAgent("")
	req, err := agent.prepareRequest()
	if err != nil {
		t.Fatalf("prepareRequest: %v", err)
	}
	err = agent.resolveSessionDatabase(&req, nil)
	if !errors.Is(err, ErrDatabaseRequired) {
		t.Fatalf("error = %v, want ErrDatabaseRequired", err)
	}
}

func TestUseDatabaseQuotesReservedAndBacktickNames(t *testing.T) {
	tests := []struct {
		name     string
		database string
		sql      string
	}{
		{name: "reserved", database: "select", sql: "USE `select`"},
		{name: "backtick", database: "we`ird", sql: "USE `we``ird`"},
		{name: "plain", database: "db_b", sql: "USE `db_b`"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sqlDB, mock, err := sqlmock.New()
			if err != nil {
				t.Fatalf("sqlmock.New: %v", err)
			}
			t.Cleanup(func() { _ = sqlDB.Close() })
			gormDB, err := gorm.Open(mysql.New(mysql.Config{
				Conn:                      sqlDB,
				SkipInitializeWithVersion: true,
			}), &gorm.Config{Logger: logger.Discard})
			if err != nil {
				t.Fatalf("gorm.Open: %v", err)
			}
			mock.ExpectExec(regexp.QuoteMeta(test.sql)).WillReturnResult(sqlmock.NewResult(0, 0))
			if err := useDatabase(gormDB, test.database); err != nil {
				t.Fatalf("useDatabase(%q): %v", test.database, err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatalf("expected SQL %s: %v", test.sql, err)
			}
		})
	}
}

func TestUseDatabaseRejectsInvalidDatabaseName(t *testing.T) {
	agent := newOfflineMySQLAgent("db_a")
	for _, name := range []string{"", "bad\x00name", strings.Repeat("x", 65)} {
		err := agent.UseDatabase(context.Background(), name)
		if !errors.Is(err, ErrInvalidDatabaseName) {
			t.Fatalf("UseDatabase(%q) = %v, want ErrInvalidDatabaseName", name, err)
		}
		if got := agent.defaultDatabaseSnapshot(); got != "db_a" {
			t.Fatalf("invalid UseDatabase mutated snapshot to %q", got)
		}
	}
}

func TestUseDatabaseFailureLeavesDefaultUnchanged(t *testing.T) {
	agent, mock := newMockConnectedAgent(t, "db_a")
	mock.ExpectExec(regexp.QuoteMeta("USE `db_b`")).WillReturnError(fmt.Errorf("unknown database 'db_b'"))
	err := agent.UseDatabase(context.Background(), "db_b")
	if !errors.Is(err, ErrDatabaseSwitchFailed) {
		t.Fatalf("error = %v, want ErrDatabaseSwitchFailed", err)
	}
	if got := agent.defaultDatabaseSnapshot(); got != "db_a" {
		t.Fatalf("failed UseDatabase mutated snapshot to %q", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
}

func TestUseDatabaseSuccessIsVisibleToLaterRequests(t *testing.T) {
	agent, mock := newMockConnectedAgent(t, "db_a")
	inFlight, err := agent.prepareRequest()
	if err != nil {
		t.Fatalf("prepareRequest: %v", err)
	}
	mock.ExpectExec(regexp.QuoteMeta("USE `db_b`")).WillReturnResult(sqlmock.NewResult(0, 0))
	if err := agent.UseDatabase(context.Background(), "db_b"); err != nil {
		t.Fatalf("UseDatabase: %v", err)
	}
	if inFlight.requestDefault != "db_a" {
		t.Fatalf("in-flight snapshot mutated to %q", inFlight.requestDefault)
	}
	if got := agent.defaultDatabaseSnapshot(); got != "db_b" {
		t.Fatalf("snapshot after success = %q, want db_b", got)
	}
	next, err := agent.prepareRequest()
	if err != nil {
		t.Fatalf("prepareRequest after switch: %v", err)
	}
	if next.requestDefault != "db_b" {
		t.Fatalf("new request snapshot = %q, want db_b", next.requestDefault)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
}

func TestDefaultDatabaseSnapshotIsCompleteUnderConcurrentUseDatabase(t *testing.T) {
	agent, mock := newMockConnectedAgent(t, "db_a")
	mock.ExpectExec(regexp.QuoteMeta("USE `db_b`")).WillReturnResult(sqlmock.NewResult(0, 0))

	var wg sync.WaitGroup
	errCh := make(chan error, 32)
	start := make(chan struct{})
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < 40; j++ {
				snap := agent.defaultDatabaseSnapshot()
				if snap != "db_a" && snap != "db_b" {
					errCh <- fmt.Errorf("incomplete snapshot %q", snap)
					return
				}
				req, err := agent.prepareRequest()
				if err != nil {
					errCh <- err
					return
				}
				if req.requestDefault != "db_a" && req.requestDefault != "db_b" {
					errCh <- fmt.Errorf("incomplete request snapshot %q", req.requestDefault)
					return
				}
			}
		}()
	}
	close(start)
	if err := agent.UseDatabase(context.Background(), "db_b"); err != nil {
		t.Fatalf("UseDatabase: %v", err)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if got := agent.defaultDatabaseSnapshot(); got != "db_b" {
		t.Fatalf("final snapshot = %q, want db_b", got)
	}
}

func TestAnalyzeStaticConcurrentWithUseDatabaseSeesCompleteSnapshot(t *testing.T) {
	agent, mock := newMockConnectedAgent(t, "db_a")
	mock.ExpectExec(regexp.QuoteMeta("USE `db_b`")).WillReturnResult(sqlmock.NewResult(0, 0))

	sqlText := "SELECT a.id FROM users a JOIN db_b.orders b ON a.id = b.user_id"
	var wg sync.WaitGroup
	errCh := make(chan error, 32)
	start := make(chan struct{})
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			result, err := agent.AnalyzeStatic(context.Background(), sqlText)
			if err != nil {
				errCh <- err
				return
			}
			if result == nil {
				errCh <- errors.New("nil AnalyzeStatic result")
				return
			}
			cross := findIssueByType(result, optimizer.IssueJoinCrossSchema)
			switch result.Context.Database {
			case "db_a":
				if cross == nil {
					errCh <- fmt.Errorf("db_a snapshot missing JOIN_CROSS_SCHEMA")
				}
			case "db_b":
				if cross != nil {
					errCh <- fmt.Errorf("db_b snapshot unexpectedly reported JOIN_CROSS_SCHEMA")
				}
			default:
				errCh <- fmt.Errorf("unexpected request database %q", result.Context.Database)
			}
		}()
	}
	close(start)
	if err := agent.UseDatabase(context.Background(), "db_b"); err != nil {
		t.Fatalf("UseDatabase: %v", err)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func TestSQLExplainResultDatabaseJSONContract(t *testing.T) {
	withDB, err := json.Marshal(&SQLExplainResult{SQL: "SELECT 1", Database: "db_a"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(withDB), `"database":"db_a"`) {
		t.Fatalf("SQLExplainResult JSON missing database: %s", withDB)
	}

	omitted, err := json.Marshal(&SQLExplainResult{SQL: "SELECT 1"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(omitted), `"database"`) {
		t.Fatalf("empty SQLExplainResult.Database must omitempty, got %s", omitted)
	}
}

func qualifiedSelectAST(database, table string) mysqlparser.StmtNode {
	return &mysqlparser.SelectStmt{
		Fields: &mysqlparser.FieldList{},
		From: &mysqlparser.TableRefsClause{
			TableRefs: &mysqlparser.Join{
				Left: &mysqlparser.TableSource{
					Source: &mysqlparser.TableName{
						Schema: mysqlparser.NewCIStr(database),
						Name:   mysqlparser.NewCIStr(table),
					},
				},
			},
		},
	}
}

func TestResolveSessionDatabaseRejectsInvalidExplicitDatabaseDespiteDefault(t *testing.T) {
	agent := newOfflineMySQLAgent("db_a")
	req, err := agent.prepareRequest()
	if err != nil {
		t.Fatalf("prepareRequest: %v", err)
	}
	if req.requestDefault != "db_a" {
		t.Fatalf("requestDefault=%q, want db_a", req.requestDefault)
	}
	for _, database := range []string{"bad\x00name", strings.Repeat("x", 65)} {
		err := agent.resolveSessionDatabase(&req, qualifiedSelectAST(database, "users"))
		if err == nil {
			t.Fatalf("resolveSessionDatabase(%q) = nil, want invalid identifier", database)
		}
		if !errors.Is(err, ErrInvalidDatabaseName) && !errors.Is(err, relation.ErrInvalidIdentifier) {
			t.Fatalf("resolveSessionDatabase(%q) = %v, want ErrInvalidDatabaseName or ErrInvalidIdentifier", database, err)
		}
		if req.sessionDatabase != "" && req.sessionDatabase != "db_a" {
			t.Fatalf("invalid explicit database mutated session to %q", req.sessionDatabase)
		}
	}
}

func TestResolveSessionDatabasePreservesLegalBacktickDisplay(t *testing.T) {
	agent := newOfflineMySQLAgent("db_a")
	req, err := agent.prepareRequest()
	if err != nil {
		t.Fatalf("prepareRequest: %v", err)
	}
	stmt := mustParseStatement(t, "SELECT id FROM `we``ird`.users")
	if err := agent.resolveSessionDatabase(&req, stmt); err != nil {
		t.Fatalf("resolveSessionDatabase: %v", err)
	}
	if req.requestDefault != "db_a" {
		t.Fatalf("requestDefault=%q, want db_a", req.requestDefault)
	}
	quoted, err := relation.QuoteIdentifier("we`ird")
	if err != nil {
		t.Fatalf("QuoteIdentifier: %v", err)
	}
	if quoted != "`we``ird`" {
		t.Fatalf("quoted = %q", quoted)
	}
}

func TestUseDatabaseWrapsContextCauseAndSwitchSentinel(t *testing.T) {
	causes := []error{context.Canceled, context.DeadlineExceeded}
	for _, cause := range causes {
		t.Run(cause.Error(), func(t *testing.T) {
			agent, mock := newMockConnectedAgent(t, "db_a")
			mock.ExpectExec(regexp.QuoteMeta("USE `db_b`")).WillReturnError(cause)
			err := agent.UseDatabase(context.Background(), "db_b")
			if err == nil {
				t.Fatal("UseDatabase() error = nil")
			}
			if !errors.Is(err, ErrDatabaseSwitchFailed) {
				t.Fatalf("error = %v, want ErrDatabaseSwitchFailed", err)
			}
			if !errors.Is(err, cause) {
				t.Fatalf("error = %v, want cause %v", err, cause)
			}
			if got := agent.defaultDatabaseSnapshot(); got != "db_a" {
				t.Fatalf("failed switch mutated snapshot to %q", got)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatalf("sqlmock: %v", err)
			}
		})
	}
}

func TestConnectedExplainUseWrapsContextCauseAndSwitchSentinel(t *testing.T) {
	causes := []error{context.Canceled, context.DeadlineExceeded}
	for _, cause := range causes {
		t.Run(cause.Error(), func(t *testing.T) {
			agent, mock := newMockConnectedAgent(t, "db_a")
			mock.ExpectExec(regexp.QuoteMeta("USE `db_a`")).WillReturnError(cause)
			_, err := agent.Explain(context.Background(), "SELECT 1")
			if err == nil {
				t.Fatal("Explain() error = nil")
			}
			if !errors.Is(err, ErrDatabaseSwitchFailed) {
				t.Fatalf("error = %v, want ErrDatabaseSwitchFailed", err)
			}
			if !errors.Is(err, cause) {
				t.Fatalf("error = %v, want cause %v", err, cause)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatalf("sqlmock: %v", err)
			}
		})
	}
}

func TestConnectedAnalyzeUseWrapsContextCauseAndSwitchSentinel(t *testing.T) {
	causes := []error{context.Canceled, context.DeadlineExceeded}
	for _, cause := range causes {
		t.Run(cause.Error(), func(t *testing.T) {
			agent, mock := newMockConnectedAgent(t, "db_a")
			mock.ExpectExec(regexp.QuoteMeta("USE `db_a`")).WillReturnError(cause)
			_, err := agent.Analyze(context.Background(), "SELECT id FROM users")
			if err == nil {
				t.Fatal("Analyze() error = nil")
			}
			if !errors.Is(err, ErrDatabaseSwitchFailed) {
				t.Fatalf("error = %v, want ErrDatabaseSwitchFailed", err)
			}
			if !errors.Is(err, cause) {
				t.Fatalf("error = %v, want cause %v", err, cause)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatalf("sqlmock: %v", err)
			}
		})
	}
}

func TestUseDatabaseWrapsIdentifierCauseAndSentinel(t *testing.T) {
	agent := newOfflineMySQLAgent("db_a")
	for _, name := range []string{"", "bad\x00name", strings.Repeat("x", 65)} {
		err := agent.UseDatabase(context.Background(), name)
		if err == nil {
			t.Fatalf("UseDatabase(%q) = nil", name)
		}
		if !errors.Is(err, ErrInvalidDatabaseName) {
			t.Fatalf("UseDatabase(%q) = %v, want ErrInvalidDatabaseName", name, err)
		}
		if !errors.Is(err, relation.ErrInvalidIdentifier) {
			t.Fatalf("UseDatabase(%q) = %v, want relation.ErrInvalidIdentifier", name, err)
		}
	}
}

func TestPrepareRequestWrapsIdentifierCauseAndSentinel(t *testing.T) {
	agent := newOfflineMySQLAgent("db_a")
	for _, name := range []string{"bad\x00name", strings.Repeat("x", 65)} {
		_, err := agent.prepareRequest(WithRequestDatabase(name))
		if err == nil {
			t.Fatalf("prepareRequest(%q) = nil", name)
		}
		if !errors.Is(err, ErrInvalidDatabaseName) {
			t.Fatalf("prepareRequest(%q) = %v, want ErrInvalidDatabaseName", name, err)
		}
		if !errors.Is(err, relation.ErrInvalidIdentifier) {
			t.Fatalf("prepareRequest(%q) = %v, want relation.ErrInvalidIdentifier", name, err)
		}
	}
}

func TestResolveSessionDatabaseWrapsIdentifierCauseAndSentinel(t *testing.T) {
	agent := newOfflineMySQLAgent("db_a")
	req, err := agent.prepareRequest()
	if err != nil {
		t.Fatalf("prepareRequest: %v", err)
	}
	for _, database := range []string{"bad\x00name", strings.Repeat("x", 65)} {
		err := agent.resolveSessionDatabase(&req, qualifiedSelectAST(database, "users"))
		if err == nil {
			t.Fatalf("resolveSessionDatabase(%q) = nil", database)
		}
		if !errors.Is(err, ErrInvalidDatabaseName) {
			t.Fatalf("resolveSessionDatabase(%q) = %v, want ErrInvalidDatabaseName", database, err)
		}
		if !errors.Is(err, relation.ErrInvalidIdentifier) {
			t.Fatalf("resolveSessionDatabase(%q) = %v, want relation.ErrInvalidIdentifier", database, err)
		}
	}
}

func TestAnalyzeStaticWrapsIdentifierCauseAndSentinel(t *testing.T) {
	agent := newOfflineMySQLAgent("db_a")
	overlong := strings.Repeat("x", 65)
	_, err := agent.AnalyzeStatic(context.Background(), "SELECT id FROM `"+overlong+"`")
	if err == nil {
		t.Fatal("AnalyzeStatic() error = nil, want invalid identifier")
	}
	if !errors.Is(err, ErrInvalidDatabaseName) {
		t.Fatalf("error = %v, want ErrInvalidDatabaseName", err)
	}
	if !errors.Is(err, relation.ErrInvalidIdentifier) {
		t.Fatalf("error = %v, want relation.ErrInvalidIdentifier", err)
	}
}
