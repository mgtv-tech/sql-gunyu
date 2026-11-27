package postgresql

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestStaticNamespace(t *testing.T) {
	cases := []struct {
		name, initial, sql, wantSchema string
		options                        []analysis.RequestOption
		tables                         []string
		cross                          bool
	}{
		{name: "default", initial: "a", sql: "SELECT u.id FROM users u JOIN b.orders o ON u.id=o.user_id", wantSchema: "a", tables: []string{"a.users", "b.orders"}, cross: true},
		{name: "override", initial: "a", sql: "SELECT u.id FROM users u JOIN a.orders o ON u.id=o.user_id", wantSchema: "b", options: []analysis.RequestOption{WithRequestDefaultSchema("b")}, tables: []string{"a.orders", "b.users"}, cross: true},
		{name: "empty preserves", initial: "a", sql: "SELECT u.id FROM users u JOIN b.orders o ON u.id=o.user_id", wantSchema: "a", options: []analysis.RequestOption{WithRequestDefaultSchema("")}, tables: []string{"a.users", "b.orders"}, cross: true},
		{name: "last nonempty", initial: "a", sql: "SELECT id FROM users", wantSchema: "c", options: []analysis.RequestOption{WithRequestDefaultSchema("b"), WithRequestDefaultSchema(""), WithRequestDefaultSchema("c")}, tables: []string{"c.users"}},
		{name: "cte excluded", initial: "a", sql: "WITH q AS (SELECT id FROM b.users) SELECT id FROM q", wantSchema: "a", tables: []string{"b.users"}},
		{name: "unresolved", sql: "SELECT id FROM users WHERE id=1", tables: []string{".users"}},
		{name: "explicit", sql: "SELECT u.id FROM a.users u JOIN b.orders o ON u.id=o.user_id", tables: []string{"a.users", "b.orders"}, cross: true},
		{name: "explicit is not default", initial: "a", sql: "SELECT u.id FROM b.users u JOIN orders o ON u.id=o.user_id", wantSchema: "a", tables: []string{"a.orders", "b.users"}, cross: true},
		{name: "same", initial: "a", sql: "SELECT u.id FROM users u JOIN a.orders o ON u.id=o.user_id", wantSchema: "a", tables: []string{"a.orders", "a.users"}},
		{name: "nested separate", sql: "SELECT id FROM a.users WHERE id IN (SELECT user_id FROM b.orders)", tables: []string{"a.users", "b.orders"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			agent, err := NewAnalysisAgent(context.Background(), "", WithDefaultSchema(tc.initial))
			if err != nil {
				t.Fatal(err)
			}
			defer agent.Close()
			result, err := agent.AnalyzeStatic(context.Background(), tc.sql, tc.options...)
			if err != nil {
				t.Fatal(err)
			}
			if result.Context.DefaultSchema != tc.wantSchema || result.Context.Database != "" {
				t.Fatalf("context mixes schema/database: %+v", result.Context)
			}
			var tables []string
			for _, table := range result.Tables {
				tables = append(tables, table.Identity.Schema+"."+table.Identity.Name)
				if table.Structure.Status != "NOT_COLLECTED" {
					t.Fatal("static schema fabricated catalog")
				}
				if len(table.References) != 0 {
					t.Fatal("static namespace must not fabricate catalog-bound occurrences")
				}
			}
			sort.Strings(tables)
			if !reflect.DeepEqual(tables, tc.tables) {
				t.Fatalf("tables=%v want=%v", tables, tc.tables)
			}
			cross := false
			for _, issue := range result.Issues {
				cross = cross || issue.Rule == "PG.CROSS_SCHEMA_JOIN"
			}
			if cross != tc.cross {
				t.Fatalf("cross-schema=%v want=%v", cross, tc.cross)
			}
			if err := result.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestStaticNamespaceValidationAndFreeze(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "", WithDefaultSchema("a"))
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Close()
	for _, value := range []string{"bad\x00name", strings.Repeat("界", 22), string([]byte{0xff})} {
		_, err := agent.AnalyzeStatic(context.Background(), "SELECT 1", WithRequestDefaultSchema(value))
		if !errors.Is(err, ErrInvalidSchemaName) {
			t.Fatalf("invalid namespace accepted: %v", err)
		}
	}
	calls := 0
	option := func(r *analysis.RequestOptions) { calls++; r.DefaultSchema = "b" }
	first, err := agent.AnalyzeStatic(context.Background(), "SELECT * FROM users", option)
	if err != nil {
		t.Fatal(err)
	}
	second, err := agent.AnalyzeStatic(context.Background(), "SELECT * FROM users")
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || first.Context.DefaultSchema != "b" || second.Context.DefaultSchema != "a" || first.Context.Identity == second.Context.Identity {
		t.Fatal("request namespace not frozen/isolated/identity-qualified")
	}
	if _, err := agent.Analyze(context.Background(), "SELECT 1", WithRequestDefaultSchema("b")); err == nil {
		t.Fatal("connected request silently changed/ignored explicit namespace")
	}
	agent.options.defaultSchema = "b" // sequential internal default update, as in source fixture
	third, err := agent.AnalyzeStatic(context.Background(), "SELECT * FROM users")
	if err != nil || third.Context.DefaultSchema != "b" || second.Context.DefaultSchema != "a" {
		t.Fatal("request-start default snapshot changed prior result")
	}
}
