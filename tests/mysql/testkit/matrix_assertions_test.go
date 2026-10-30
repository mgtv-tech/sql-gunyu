package testkit

import (
	"encoding/json"
	"testing"
)

func TestMatrixAssertionsRejectWrongIdentityAndAttribution(t *testing.T) {
	tests := []struct {
		name, raw string
		good, bad Observation
	}{
		{"model comparison", `{"id":"comparison","kind":"recommendation","select":{"kind":"INDEX"},"count":{"eq":1},"fields":{"same_cost_space":{"eq":true},"same_output_rows":{"eq":true},"model_cost_decreased":{"eq":true}}}`, Observation{Recommendations: []map[string]any{{"kind": "INDEX", "same_cost_space": true, "same_output_rows": true, "model_cost_decreased": true}}}, Observation{Recommendations: []map[string]any{{"kind": "INDEX", "same_cost_space": true, "same_output_rows": false, "model_cost_decreased": true}}}},
		{"candidate attribution", `{"id":"candidate","kind":"candidate","select":{"kind":"INDEX"},"count":{"eq":1},"fields":{"issue_codes":{"eq":["FULL_TABLE_SCAN"]},"columns":{"eq":[["city","id"]]}}}`, Observation{Candidates: []map[string]any{{"kind": "INDEX", "issue_codes": []string{"FULL_TABLE_SCAN"}, "columns": [][]string{{"city", "id"}}}}}, Observation{Candidates: []map[string]any{{"kind": "INDEX", "issue_codes": []string{"SELECT_STAR"}, "columns": [][]string{{"city", "id"}}}}}},
		{"recommendation safety", `{"id":"recommendation","kind":"recommendation","select":{"kind":"INDEX"},"count":{"eq":1},"fields":{"availability":{"eq":["UNAVAILABLE"]}}}`, Observation{Recommendations: []map[string]any{{"kind": "INDEX", "availability": []string{"UNAVAILABLE"}}}}, Observation{Recommendations: []map[string]any{{"kind": "INDEX", "availability": []string{"AVAILABLE"}}}}},
		{"same name relation", `{"id":"table","kind":"table","select":{"database":"archive","table":"users"},"count":{"eq":1},"fields":{"aliases":{"eq":["a","b"]}}}`, Observation{Tables: []map[string]any{{"database": "archive", "table": "users", "aliases": []string{"a", "b"}}}}, Observation{Tables: []map[string]any{{"database": "fixture", "table": "users", "aliases": []string{"a", "b"}}}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := assertion(t, tc.raw)
			if err := checkAssertion(a, tc.good); err != nil {
				t.Fatal(err)
			}
			if err := checkAssertion(a, tc.bad); err == nil {
				t.Fatal("wrong identity or attribution accepted")
			}
			if err := checkAssertion(a, Observation{}); err == nil {
				t.Fatal("missing output passed vacuously")
			}
		})
	}
	a := assertion(t, `{"id":"candidate","kind":"candidate","select":{"kind":"INDEX"},"count":{"eq":1},"fields":{"columns":{"eq":[["city","id"]]}}}`)
	if err := checkAssertion(a, Observation{Candidates: []map[string]any{{"kind": "INDEX", "columns": [][]string{{"id", "city"}}}}}); err == nil {
		t.Fatal("wrong index order accepted")
	}
}

func TestMatrixContractRejectsIgnoredOptionsAndSelectors(t *testing.T) {
	cases, err := Load(Root(), "static", "static.select_star.message")
	if err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*Scenario){
		func(s *Scenario) { s.Input.Fault = "explain_permission" },
		func(s *Scenario) { s.Expectations["static"][0].RequestDatabases = []string{"fixture"} },
		func(s *Scenario) { s.Expectations["static"][0].DiagnosticDetails = true },
		func(s *Scenario) {
			s.Expectations["static"][0].Assertions = append(s.Expectations["static"][0].Assertions, assertion(t, `{"id":"table","kind":"table","select":{"database":"fixture","table":"users"},"count":{"eq":1}}`))
		},
	} {
		raw, _ := json.Marshal(cases[0])
		var s Scenario
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatal(err)
		}
		mutate(&s)
		if Validate(s) == nil {
			t.Fatal("ignored public option or fault accepted")
		}
	}
	for _, raw := range []string{
		`{"id":"a","kind":"candidate","select":{"kind":"typo"},"count":{"eq":0}}`,
		`{"id":"a","kind":"recommendation","select":{"kind":"INDEX","rule":"unknown"},"count":{"eq":0}}`,
		`{"id":"a","kind":"table","select":{"table":"users"},"count":{"eq":1}}`,
		`{"id":"a","kind":"candidate","select":{"kind":"INDEX"},"count":{"eq":0},"fields":{"columns":{"present":false}}}`,
		`{"id":"a","kind":"recommendation","select":{"kind":"INDEX"},"count":{"eq":1},"fields":{"disposition":{"present":false}}}`,
	} {
		if validateAssertion(assertion(t, raw)) == nil {
			t.Fatalf("invalid selector accepted: %s", raw)
		}
	}
}
