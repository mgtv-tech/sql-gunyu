package testkit

import (
	"encoding/json"
	"strings"
	"testing"
)

func assertion(t *testing.T, raw string) Assertion {
	t.Helper()
	var a Assertion
	if err := Decode([]byte(raw), &a); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestAssertionsRejectPerturbedOutputs(t *testing.T) {
	tests := []struct {
		name, raw string
		good, bad Observation
	}{
		{"issue wording", `{"id":"a","kind":"issue","select":{"code":"X"},"count":{"eq":1},"fields":{"title":{"eq":"Correct title"}}}`, Observation{Issues: []map[string]any{{"code": "X", "title": "Correct title"}}}, Observation{Issues: []map[string]any{{"code": "X", "title": "Wrong language"}}}},
		{"collection duplicates", `{"id":"a","kind":"collection","exact":[{"code":"X"},{"code":"Y"}]}`, Observation{Issues: []map[string]any{{"code": "X"}, {"code": "Y"}}}, Observation{Issues: []map[string]any{{"code": "X"}, {"code": "X"}}}},
		{"empty collection", `{"id":"a","kind":"collection","exact":[]}`, Observation{}, Observation{Issues: []map[string]any{{"code": "X"}}}},
		{"public field", `{"id":"a","kind":"report","fields":{"/context/mode":{"eq":"CONNECTED"}}}`, Observation{Wire: json.RawMessage(`{"context":{"mode":"CONNECTED"}}`)}, Observation{Wire: json.RawMessage(`{"context":{"Mode":"CONNECTED"}}`)}},
		{"null versus omitted", `{"id":"a","kind":"report","fields":{"/assessment/native_plan":{"eq":null}}}`, Observation{Wire: json.RawMessage(`{"assessment":{"native_plan":null}}`)}, Observation{Wire: json.RawMessage(`{"assessment":{}}`)}},
		{"error", `{"id":"a","kind":"error","error":"none"}`, Observation{Error: "none"}, Observation{Error: "database_switch.permission"}},
		{"io", `{"id":"a","kind":"io","count":{"eq":0}}`, Observation{}, Observation{Calls: 1}},
		{"text fragments", `{"id":"a","kind":"issue","select":{"code":"X"},"count":{"gte":1},"fields":{"description":{"contains":"columns","not_contains":"will use"}}}`, Observation{Issues: []map[string]any{{"code": "X", "description": "needed columns"}}}, Observation{Issues: []map[string]any{{"code": "X", "description": "columns will use"}}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := assertion(t, tc.raw)
			if err := checkAssertion(a, tc.good); err != nil {
				t.Fatalf("valid observation rejected: %v", err)
			}
			if err := checkAssertion(a, tc.bad); err == nil {
				t.Fatal("perturbed observation accepted")
			}
		})
	}
}

func TestIssueAssertionsInspectEveryMatchAndNeverPassVacuously(t *testing.T) {
	a := assertion(t, `{"id":"a","kind":"issue","select":{"code":"X"},"count":{"gte":1},"fields":{"title":{"eq":"exact"}}}`)
	for _, issues := range [][]map[string]any{nil, {{"code": "X", "title": "exact"}, {"code": "X", "title": "wrong"}}, {{"code": "X", "title": " exact"}}, {{"code": "X", "title": "EXACT"}}} {
		if err := checkAssertion(a, Observation{Issues: issues}); err == nil {
			t.Fatal("invalid match set accepted")
		}
	}
	good := Observation{Issues: []map[string]any{{"code": "X", "title": "exact"}, {"code": "OTHER"}}}
	if err := checkAssertion(a, good); err != nil {
		t.Fatalf("targeted presence rejected unrelated issue: %v", err)
	}
}

func TestCollectionUsesOneToOneNonGreedyMatching(t *testing.T) {
	a := assertion(t, `{"id":"a","kind":"collection","exact":[{"code":"X"},{"code":"X","table":"users"}]}`)
	good := Observation{Issues: []map[string]any{{"code": "X", "table": "users"}, {"code": "X", "table": "orders"}}}
	if err := checkAssertion(a, good); err != nil {
		t.Fatal(err)
	}
	good.Issues = good.Issues[:1]
	if err := checkAssertion(a, good); err == nil {
		t.Fatal("one actual issue satisfied two expectations")
	}
}

func TestInvalidAssertionsFailValidation(t *testing.T) {
	tests := []string{
		`{"id":"a","kind":"script"}`,
		`{"id":"a","kind":"issue","select":{"title":"X"},"count":{"eq":1}}`,
		`{"id":"a","kind":"issue","select":{"table":"users"},"count":{"eq":1}}`,
		`{"id":"a","kind":"issue","select":{"code":"X"},"count":{"eq":0},"fields":{"title":{"eq":"X"}}}`,
		`{"id":"a","kind":"issue","select":{"code":"X"},"count":{"eq":1},"fields":{"titel":{"eq":"X"}}}`,
		`{"id":"a","kind":"io","count":{"gte":0}}`,
		`{"id":"a","kind":"io","count":{"eq":-1}}`,
		`{"id":"a","kind":"io","count":{"eq":1,"gte":2}}`,
		`{"id":"a","kind":"collection"}`,
		`{"id":"a","kind":"report","fields":{"/context/mod":{"present":false}}}`,
		`{"id":"a","kind":"report","fields":{"/context/mode":{}}}`,
		`{"id":"a","kind":"report","fields":{"/context/mode":{"contains":"abc","not_contains":"b"}}}`,
		`{"id":"a","kind":"error","error":"typo"}`,
	}
	for _, raw := range tests {
		t.Run(raw, func(t *testing.T) {
			if err := validateAssertion(assertion(t, raw)); err == nil {
				t.Fatal("invalid assertion accepted")
			}
		})
	}
}

func TestFailureContainsStableCaseContext(t *testing.T) {
	a := assertion(t, `{"id":"calls","kind":"io","count":{"eq":0}}`)
	err := Check(Scenario{ID: "case", Path: "input.json", Input: Input{SQL: "SELECT 1"}}, "static", Run{ID: "english", Assertions: []Assertion{a}}, Observation{Calls: 1})
	if err == nil {
		t.Fatal("missing failure")
	}
	for _, part := range []string{"case=case", "run=english", "assertion=calls", "suite=static", "input=input.json", "SELECT 1"} {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("missing %q in %v", part, err)
		}
	}
}
