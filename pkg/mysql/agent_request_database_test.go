package mysql

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func TestWithDefaultDatabaseAndWithSchemaShareLastWriter(t *testing.T) {
	opts := defaultOptions()
	WithDefaultDatabase("db_a")(opts)
	if opts.schema != "db_a" {
		t.Fatalf("WithDefaultDatabase did not set schema, got %q", opts.schema)
	}
	WithSchema("db_b")(opts)
	if opts.schema != "db_b" {
		t.Fatalf("WithSchema must be the same last-writer setting, got %q", opts.schema)
	}
	WithDefaultDatabase("db_c")(opts)
	if opts.schema != "db_c" {
		t.Fatalf("later WithDefaultDatabase must win, got %q", opts.schema)
	}
}

func TestAnalyzeStaticRequestDatabaseOverridesAgentDefault(t *testing.T) {
	agent := newOfflineMySQLAgent("db_a")
	result, err := agent.AnalyzeStatic(context.Background(),
		"SELECT a.id FROM users a JOIN db_a.orders b ON a.id = b.user_id",
		WithRequestDatabase("db_b"))
	if err != nil {
		t.Fatalf("AnalyzeStatic: %v", err)
	}
	if issue := findIssueByType(result, optimizer.IssueJoinCrossSchema); issue == nil {
		t.Fatalf("request db_b.users vs explicit db_a.orders must be cross-schema; issues=%#v", result.Issues)
	}
	assertResultDatabase(t, result, "db_b")
	assertTablesAnalyzed(t, result, []optimizer.RelationRef{
		{Database: "db_b", Table: "users"},
		{Database: "db_a", Table: "orders"},
	})
}

func TestAnalyzeStaticEmptyRequestDatabaseDoesNotClearAgentDefault(t *testing.T) {
	agent := newOfflineMySQLAgent("db_a")
	result, err := agent.AnalyzeStatic(context.Background(),
		"SELECT a.id FROM users a JOIN db_b.orders b ON a.id = b.user_id",
		WithRequestDatabase(""))
	if err != nil {
		t.Fatalf("AnalyzeStatic: %v", err)
	}
	if findIssueByType(result, optimizer.IssueJoinCrossSchema) == nil {
		t.Fatalf("empty WithRequestDatabase must keep agent default db_a; issues=%#v", result.Issues)
	}
	assertResultDatabase(t, result, "db_a")
}

func TestAnalyzeStaticLastNonEmptyRequestDatabaseWins(t *testing.T) {
	agent := newOfflineMySQLAgent("db_a")
	result, err := agent.AnalyzeStatic(context.Background(),
		"SELECT id FROM users",
		WithRequestDatabase("db_b"),
		WithRequestDatabase(""),
		WithRequestDatabase("db_c"))
	if err != nil {
		t.Fatalf("AnalyzeStatic: %v", err)
	}
	assertResultDatabase(t, result, "db_c")
	assertTablesAnalyzed(t, result, []optimizer.RelationRef{{Database: "db_c", Table: "users"}})
}

func TestAnalyzeStaticReportsBoundPhysicalTablesNotCTENames(t *testing.T) {
	agent := newOfflineMySQLAgent("db_a")
	result, err := agent.AnalyzeStatic(context.Background(),
		"WITH active AS (SELECT id FROM db_b.users) SELECT id FROM active")
	if err != nil {
		t.Fatalf("AnalyzeStatic: %v", err)
	}
	assertTablesAnalyzed(t, result, []optimizer.RelationRef{{Database: "db_b", Table: "users"}})
}

func TestAnalyzeStaticUnresolvedRelationsKeepEmptyDatabase(t *testing.T) {
	agent := newOfflineMySQLAgent("")
	result, err := agent.AnalyzeStatic(context.Background(), "SELECT id FROM users WHERE id = 1")
	if err != nil {
		t.Fatalf("AnalyzeStatic: %v", err)
	}
	assertResultDatabase(t, result, "")
	assertTablesAnalyzed(t, result, []optimizer.RelationRef{{Table: "users"}})
}

func TestAnalyzeStaticAllowsFullyQualifiedSQLWithoutDefaultDatabase(t *testing.T) {
	agent := newOfflineMySQLAgent("")
	result, err := agent.AnalyzeStatic(context.Background(),
		"SELECT u.id FROM db_a.users u JOIN db_b.orders o ON u.id = o.user_id")
	if err != nil {
		t.Fatalf("AnalyzeStatic: %v", err)
	}
	if findIssueByType(result, optimizer.IssueJoinCrossSchema) == nil {
		t.Fatalf("two explicit databases must still prove JOIN_CROSS_SCHEMA; issues=%#v", result.Issues)
	}
	assertTablesAnalyzed(t, result, []optimizer.RelationRef{
		{Database: "db_a", Table: "users"},
		{Database: "db_b", Table: "orders"},
	})
}

func TestAnalyzeStaticRejectsInvalidRequestDatabaseName(t *testing.T) {
	agent := newOfflineMySQLAgent("db_a")
	_, err := agent.AnalyzeStatic(context.Background(), "SELECT 1", WithRequestDatabase("bad\x00name"))
	if !errors.Is(err, ErrInvalidDatabaseName) {
		t.Fatalf("error = %v, want ErrInvalidDatabaseName", err)
	}
	if !errors.Is(err, relation.ErrInvalidIdentifier) {
		t.Fatalf("error = %v, want relation.ErrInvalidIdentifier", err)
	}

	_, err = agent.AnalyzeStatic(context.Background(), "SELECT 1", WithRequestDatabase(strings.Repeat("x", 65)))
	if !errors.Is(err, ErrInvalidDatabaseName) {
		t.Fatalf("overlong database error = %v, want ErrInvalidDatabaseName", err)
	}
	if !errors.Is(err, relation.ErrInvalidIdentifier) {
		t.Fatalf("overlong database error = %v, want relation.ErrInvalidIdentifier", err)
	}
}
func assertResultDatabase(t *testing.T, result *analysis.AnalyzeResult, want string) {
	t.Helper()
	if result == nil {
		t.Fatal("result is nil")
	}
	if result.Context.Database != want {
		t.Fatalf("result.Context.Database = %q, want %q", result.Context.Database, want)
	}
}

func assertTablesAnalyzed(t *testing.T, result *analysis.AnalyzeResult, want []optimizer.RelationRef) {
	t.Helper()
	if result == nil {
		t.Fatal("result is nil")
	}
	got := map[optimizer.RelationRef]bool{}
	for _, table := range result.Tables {
		if table.Identity.Schema == "" && table.Identity.Name == "" {
			continue
		}
		got[optimizer.RelationRef{Database: table.Identity.Schema, Table: table.Identity.Name}] = true
	}
	if len(got) != len(want) {
		t.Fatalf("tables = %#v, want %#v", got, want)
	}
	for _, ref := range want {
		if !got[ref] {
			t.Fatalf("tables missing %+v: %#v", ref, got)
		}
	}
}
