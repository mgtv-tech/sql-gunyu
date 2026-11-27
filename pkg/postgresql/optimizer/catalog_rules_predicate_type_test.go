package optimizer

import (
	"testing"

	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestPredicateTypeMismatchUsesClauseScopedKnownValueTypes(t *testing.T) {
	for _, tt := range []struct {
		name    string
		sql     string
		typeOID uint32
		want    bool
	}{
		{name: "array is not text scalar", sql: `SELECT id FROM events WHERE id = '{7}'::text[]`, typeOID: 23},
		{name: "quoted dotted type is not builtin", sql: `SELECT id FROM events WHERE id = '7'::"pg_catalog.text"`, typeOID: 23},
		{name: "explicit pg_catalog text", sql: `SELECT id FROM events WHERE id = '7'::pg_catalog.text`, typeOID: 23, want: true},
		{name: "integer versus text", sql: `SELECT id FROM events WHERE label = 7`, typeOID: 25, want: true},
		{name: "integer versus numeric", sql: `SELECT id FROM events WHERE id = 7`, typeOID: 23},
		{name: "unknown string inferred", sql: `SELECT id FROM events WHERE id = '7'`, typeOID: 23},
		{name: "explicit text versus numeric", sql: `SELECT id FROM events WHERE id = '7'::text`, typeOID: 23, want: true},
		{name: "explicit bigint versus numeric", sql: `SELECT id FROM events WHERE id = '7'::bigint`, typeOID: 23},
		{name: "boolean mismatch", sql: `SELECT id FROM events WHERE id = true`, typeOID: 23, want: true},
		{name: "projection excluded", sql: `SELECT label = 7 FROM events`, typeOID: 25},
	} {
		t.Run(tt.name, func(t *testing.T) {
			statement, err := parser.Parse(tt.sql)
			if err != nil {
				t.Fatal(err)
			}
			ref := statement.Relations[0]
			bound := &parser.BoundStatement{Statement: statement, Relations: []parser.RelationBinding{{Reference: ref, OID: 10}}}
			columns := []pgdb.Column{{AttributeNumber: 1, Name: "id", TypeOID: tt.typeOID}, {AttributeNumber: 2, Name: "label", TypeOID: tt.typeOID}}
			ctx := &AnalyzeContext{Statement: statement, Bound: bound, Relations: []*pgdb.Relation{{OID: 10, Schema: "public", Name: "events", Columns: columns}}}
			issues := NewRegistry(predicateTypeMismatchRule{}).Analyze(ctx)
			if (len(issues) == 1) != tt.want {
				t.Fatalf("conditions=%#v issues=%#v", statement.Conditions, issues)
			}
		})
	}
}
