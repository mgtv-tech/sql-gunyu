package optimizer

import (
	"testing"

	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestIdentityColumnExplicitValueUsesAssignmentsAndCatalog(t *testing.T) {
	tests := []struct {
		name     string
		sql      string
		identity string
		sequence bool
		want     int
	}{
		{name: "row assignment default", sql: `UPDATE events SET (id, name) = (DEFAULT, 'x') WHERE id = 7`, sequence: true},
		{name: "row assignment explicit", sql: `UPDATE events SET (id, name) = (8, 'x') WHERE id = 7`, sequence: true, want: 1},
		{name: "nested DML target isolated", sql: `WITH removed AS (DELETE FROM staged RETURNING id) INSERT INTO events(id) SELECT id FROM removed`, sequence: true, want: 1},
		{name: "CTE target name shadow", sql: `WITH events AS (SELECT 7 AS id) INSERT INTO events(id) SELECT id FROM events`, sequence: true, want: 1},
		{name: "identity value", sql: `INSERT INTO events(id, name) VALUES (7, 'x')`, identity: "d", want: 1},
		{name: "identity default", sql: `INSERT INTO events(id, name) VALUES (DEFAULT, 'x')`, identity: "d"},
		{name: "mixed rows", sql: `INSERT INTO events(id, name) VALUES (DEFAULT, 'x'), (8, 'y')`, identity: "d", want: 1},
		{name: "overriding user", sql: `INSERT INTO events(id, name) OVERRIDING USER VALUE VALUES (7, 'x')`, identity: "a"},
		{name: "overriding system", sql: `INSERT INTO events(id, name) OVERRIDING SYSTEM VALUE VALUES (7, 'x')`, identity: "a", want: 1},
		{name: "insert select", sql: `INSERT INTO events(id, name) SELECT id, name FROM staged`, identity: "d", want: 1},
		{name: "positional unknown", sql: `INSERT INTO events VALUES (7, 'x')`, identity: "d"},
		{name: "serial value", sql: `INSERT INTO events(id, name) VALUES (7, 'x')`, sequence: true, want: 1},
		{name: "serial overriding user still explicit", sql: `INSERT INTO events(id, name) OVERRIDING USER VALUE VALUES (7, 'x')`, sequence: true, want: 1},
		{name: "plain default", sql: `INSERT INTO events(id, name) VALUES (7, 'x')`},
		{name: "update value", sql: `UPDATE events SET id = 8 WHERE id = 7`, sequence: true, want: 1},
		{name: "update default", sql: `UPDATE events SET id = DEFAULT WHERE id = 7`, sequence: true},
		{name: "conflict assignment", sql: `INSERT INTO events(id, name) VALUES (DEFAULT, 'x') ON CONFLICT (id) DO UPDATE SET id = excluded.id`, sequence: true, want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			statement, err := parser.Parse(tt.sql)
			if err != nil {
				t.Fatal(err)
			}
			catalog := []parser.RelationMetadata{{OID: 10, Schema: "public", Name: "events"}, {OID: 11, Schema: "public", Name: "staged"}}
			bound, err := parser.Bind(statement, catalog, []string{"public"})
			if err != nil {
				t.Fatal(err)
			}
			relations := []*pgdb.Relation{{OID: 10, Schema: "public", Name: "events", Columns: []pgdb.Column{
				{AttributeNumber: 1, Name: "id", TypeOID: 23, Identity: tt.identity, SequenceBacked: tt.sequence},
				{AttributeNumber: 2, Name: "name", TypeOID: 25},
			}}, {OID: 11, Schema: "public", Name: "staged"}}
			issues := NewRegistry(identityColumnExplicitValueRule{}).Analyze(&AnalyzeContext{Statement: statement, Bound: bound, Relations: relations, Language: "en"})
			if len(issues) != tt.want {
				t.Fatalf("issues=%#v", issues)
			}
			if len(issues) == 1 && (issues[0].Table != "events" || issues[0].Column != "id" || issues[0].Description.Text == "" || len(issues[0].Suggestions) != 1 || issues[0].Suggestions[0].Action != nil) {
				t.Fatalf("issue=%#v", issues[0])
			}
		})
	}
}
