package parser

import (
	"strings"
	"testing"
)

func TestFunctionCallsPreserveNormalizedNamesAndScopes(t *testing.T) {
	sql := `SELECT Pg_Catalog . LoWeR(a.name), "App"."Mixed.Name"(a.name), (SELECT MAX(b.id) FROM b) FROM a`
	statement, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{`SELECT Pg_Catalog /* name separator */ . LoWeR('x')`, `SELECT substring('abc' FROM 1)`} {
		parsed, err := Parse(query)
		if err != nil {
			t.Fatal(err)
		}
		if len(parsed.FunctionCalls) != 1 || parsed.FunctionCalls[0].Name == "" || parsed.FunctionCalls[0].Location.EndOffset <= parsed.FunctionCalls[0].Location.StartOffset {
			t.Fatalf("source function missing: %#v", parsed.FunctionCalls)
		}
	}
	calls := statement.FunctionCalls
	if len(calls) != 3 {
		t.Fatalf("calls=%#v", calls)
	}
	if calls[0].Name != "pg_catalog.lower" || calls[0].QueryBlockID != 0 || len(calls[0].Parts) != 2 || calls[0].Parts[0].Quoted {
		t.Fatalf("normalized call=%#v", calls[0])
	}
	if calls[1].Name != "App.Mixed.Name" || len(calls[1].Parts) != 2 || !calls[1].Parts[0].Quoted || !calls[1].Parts[1].Quoted || calls[1].Parts[1].Value != "Mixed.Name" {
		t.Fatalf("quoted call=%#v", calls[1])
	}
	if calls[2].Name != "max" || calls[2].QueryBlockID == 0 {
		t.Fatalf("nested call=%#v", calls[2])
	}
	for _, call := range calls {
		text := sql[call.Location.StartOffset:call.Location.EndOffset]
		if text == "" || strings.Contains(text, "(") {
			t.Fatalf("function source span=%q", text)
		}
	}
}

func TestInsertColumnAndDefaultEvidence(t *testing.T) {
	statement, err := Parse(`INSERT INTO t("ID", name) VALUES (DEFAULT, 'x'), (7, DEFAULT)`)
	if err != nil {
		t.Fatal(err)
	}
	nested, err := Parse(`WITH ins AS (INSERT INTO t(id) VALUES (DEFAULT) RETURNING id) SELECT * FROM ins`)
	if err != nil {
		t.Fatal(err)
	}
	if len(nested.InsertTargetColumns) != 0 || len(nested.InsertValueDefaults) != 0 {
		t.Fatalf("nested INSERT contaminated root evidence: %#v", nested)
	}
	columns := statement.InsertTargetColumns
	if len(columns) != 2 || columns[0].Value != "ID" || !columns[0].Quoted || columns[1].Value != "name" {
		t.Fatalf("columns=%#v", columns)
	}
	rows := statement.InsertValueDefaults
	if len(rows) != 2 || len(rows[0]) != 2 || len(rows[1]) != 2 || !rows[0][0] || rows[0][1] || rows[1][0] || !rows[1][1] {
		t.Fatalf("default positions=%#v", rows)
	}
	positional, err := Parse(`INSERT INTO t VALUES (DEFAULT, 7)`)
	if err != nil {
		t.Fatal(err)
	}
	if len(positional.InsertTargetColumns) != 0 || len(positional.InsertValueDefaults) != 1 || !positional.InsertValueDefaults[0][0] {
		t.Fatalf("positional evidence=%#v", positional)
	}
	source, err := Parse(`INSERT INTO t(id) SELECT id FROM s`)
	if err != nil {
		t.Fatal(err)
	}
	if len(source.InsertValueDefaults) != 0 {
		t.Fatalf("SELECT must not invent VALUES positions: %#v", source.InsertValueDefaults)
	}
}

func TestCTEMaterializationAndShadowedDefinitionScopes(t *testing.T) {
	statement, err := Parse(`WITH x AS MATERIALIZED (SELECT 1 AS id), y AS NOT MATERIALIZED (SELECT 2 AS id) SELECT * FROM x, (WITH x AS (SELECT 3 AS id) SELECT * FROM x) s`)
	if err != nil {
		t.Fatal(err)
	}
	if len(statement.CTEDefinitions) != 3 {
		t.Fatalf("definitions=%#v", statement.CTEDefinitions)
	}
	modes := map[string]int{}
	var outer, inner CTEDefinition
	for _, definition := range statement.CTEDefinitions {
		modes[definition.Materialization]++
		if definition.DefinitionQueryBlockID <= 0 {
			t.Fatalf("definition block missing: %#v", definition)
		}
		if definition.Name.Value == "x" {
			if definition.QueryBlockID == 0 {
				outer = definition
			} else {
				inner = definition
			}
		}
	}
	if modes["DEFAULT"] != 1 || modes["MATERIALIZED"] != 1 || modes["NOT MATERIALIZED"] != 1 || outer.QueryBlockID == inner.QueryBlockID || outer.DefinitionQueryBlockID == inner.DefinitionQueryBlockID {
		t.Fatalf("shadowing evidence=%#v", statement.CTEDefinitions)
	}
}

func TestStaticAuditFactsKeepNestedOwnershipAndColumnLocations(t *testing.T) {
	sql := `SELECT name, (SELECT name FROM c,d WHERE lower(code) = 'x') FROM a,b WHERE id NOT BETWEEN 1 AND 3`
	statement, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	var outer, inner int
	for _, fact := range statement.StaticAuditFacts {
		if fact.Column.Column.Value != "" {
			if sql[fact.Location.StartOffset:fact.Location.EndOffset] != fact.Column.Column.Original {
				t.Fatalf("column source=%#v", fact)
			}
			if fact.Column.QueryBlockID != fact.QueryBlockID {
				t.Fatalf("column ownership=%#v", fact)
			}
		}
		if fact.Kind == "UNQUALIFIED_PROJECTION_COLUMN" {
			if fact.QueryBlockID == 0 {
				outer++
			} else {
				inner++
			}
		}
	}
	if outer != 1 || inner != 1 {
		t.Fatalf("outer=%d inner=%d facts=%#v", outer, inner, statement.StaticAuditFacts)
	}
}
func TestStringPaddingAllSourceLocations(t *testing.T) {
	for _, tc := range []struct {
		sql, clause string
		count       int
	}{
		{"INSERT INTO t(v) VALUES (' padded '), ('clean')", "VALUES", 1},
		{"SELECT upper(' padded ')", "SELECT", 1},
		{"UPDATE t SET v = ' padded ' WHERE id = 1", "SET", 1},
		{"DELETE FROM t RETURNING ' padded '", "RETURNING", 1},
		{"SELECT 1 FROM t WHERE v IN (' padded ', 'clean')", "WHERE", 1},
		{"SELECT 'clean' /* ' padded ' */", "SELECT", 0},
		{"SELECT 1 FROM t WHERE v = ' padded '", "WHERE", 1},
		{"SELECT $$ padded $$", "SELECT", 1},
		{"SELECT E'\\tvalue'", "SELECT", 1},
	} {
		t.Run(tc.sql, func(t *testing.T) {
			statement, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			var found []Condition
			for _, condition := range statement.Conditions {
				if condition.Kind == ConditionStringPadding {
					found = append(found, condition)
				}
			}
			if len(found) != tc.count {
				t.Fatalf("got %d padding facts, want %d: %#v", len(found), tc.count, found)
			}
			for _, fact := range found {
				if fact.Clause != tc.clause || fact.Location.StartOffset < 0 || fact.Location.EndOffset <= fact.Location.StartOffset {
					t.Fatalf("invalid source fact: %#v", fact)
				}
				first := tc.sql[fact.Location.StartOffset]
				if first != '\'' && first != '$' && first != 'E' {
					t.Fatalf("location does not identify literal: %#v", fact)
				}
			}
		})
	}
}

func TestInsertOverrideAndRootAssignments(t *testing.T) {
	insert, err := Parse(`INSERT INTO t(id, name) OVERRIDING USER VALUE VALUES (7, 'x') ON CONFLICT (id) DO UPDATE SET id = DEFAULT, name = excluded.name`)
	if err != nil {
		t.Fatal(err)
	}
	if insert.InsertOverride != "USER" || len(insert.UpdateAssignments) != 2 || !insert.UpdateAssignments[0].Default || insert.UpdateAssignments[0].Clause != "ON_CONFLICT" {
		t.Fatalf("insert assignment evidence=%#v override=%q", insert.UpdateAssignments, insert.InsertOverride)
	}
	update, err := Parse(`UPDATE t SET id = 8, name = DEFAULT WHERE id = 1`)
	if err != nil {
		t.Fatal(err)
	}
	if len(update.UpdateAssignments) != 2 || update.UpdateAssignments[0].Default || !update.UpdateAssignments[1].Default || update.UpdateAssignments[0].Clause != "SET" {
		t.Fatalf("update assignment evidence=%#v", update.UpdateAssignments)
	}
}
