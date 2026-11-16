package parser

import "testing"

func TestFunctionCallSQLRetainsCompleteArguments(t *testing.T) {
	for _, tc := range []struct{ sql, name, want string }{
		{`SELECT abs(id) FROM events`, "abs", `abs(id)`},
		{`SELECT pg_catalog.abs /* ) */ (id + (2 * 3)) FROM events`, "pg_catalog.abs", `pg_catalog.abs /* ) */ (id + (2 * 3))`},
		{`SELECT lower(concat(')', $q$($q$, "Odd)Column")) FROM events`, "lower", `lower(concat(')', $q$($q$, "Odd)Column"))`},
		{`SELECT "Case)Function"(id, E'\\(') FROM events`, "Case)Function", `"Case)Function"(id, E'\\(')`},
		{`SELECT id FROM events WHERE EXISTS (SELECT 1 FROM audit WHERE abs(audit.id)=events.id)`, "abs", `abs(audit.id)`},
	} {
		t.Run(tc.name+tc.want, func(t *testing.T) {
			s, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			matched := false
			for _, call := range s.FunctionCalls {
				if call.Name != tc.name {
					continue
				}
				got, ok := s.FunctionCallSQL(call)
				if !ok || got != tc.want {
					t.Fatalf("full call=%q,%v want%q", got, ok, tc.want)
				}
				matched = true
			}
			if !matched {
				t.Fatal("AST function missing")
			}
			if _, ok := s.FunctionCallSQL(FunctionCall{Name: tc.name}); ok {
				t.Fatal("unobserved function accepted")
			}
		})
	}
	var nilStatement *Statement
	if _, ok := nilStatement.FunctionCallSQL(FunctionCall{}); ok {
		t.Fatal("nil statement accepted")
	}
}
