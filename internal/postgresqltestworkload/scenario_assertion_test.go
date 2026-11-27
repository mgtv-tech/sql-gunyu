package postgresqltestworkload_test

// The shared fixture assertion API is engine-neutral despite its historical
// tests/mysql location. Reuse it for PG observations; do not fork a second DSL.
import (
	"encoding/json"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/testkit"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type Scenario = testkit.Scenario
type ScenarioGroup = testkit.ScenarioGroup
type Run = testkit.Run
type Input = testkit.Input
type Assertion = testkit.Assertion
type Observation = testkit.Observation
type Catalog = testkit.Catalog

var Decode = testkit.Decode
var Load = testkit.Load
var Read = testkit.Read
var Validate = testkit.Validate
var Check = testkit.Check

func staticCase(t *testing.T) Scenario {
	t.Helper()
	var s Scenario
	err := Decode([]byte(`{"schema_version":1,"id":"static.select_star.absent","description":"PG fixture contract","tags":["postgresql"],"input":{"sql":"SELECT * FROM public.orders WHERE id IS DISTINCT FROM NULL"},"expectations":{"static":[{"id":"english","assertions":[{"id":"error","kind":"error","error":"none"},{"id":"star","kind":"issue","select":{"code":"SELECT_STAR"},"count":{"eq":1}}]}]},"provenance":{"kind":"synthetic","rationale":"reviewed PostgreSQL-shaped input for shared fixture infrastructure"}}`), &s)
	if err != nil {
		t.Fatal(err)
	}
	if err = Validate(s); err != nil {
		t.Fatal(err)
	}
	return s
}
func checkAssertion(a Assertion, got Observation) error {
	return Check(Scenario{ID: "pg.case", Input: Input{SQL: "SELECT * FROM public.orders"}}, "analyze", Run{ID: "english", Assertions: []Assertion{a}}, got)
}
func validateAssertion(a Assertion) error {
	var required Assertion
	if err := Decode([]byte(`{"id":"required_error","kind":"error","error":"none"}`), &required); err != nil {
		return err
	}
	assertions := []Assertion{required, a}
	if a.Kind == "error" {
		assertions = []Assertion{a}
	}
	s := Scenario{SchemaVersion: 1, ID: "pg.case", Description: "PG contract validation", Tags: []string{"postgresql"}, Input: Input{SQL: "SELECT 1", CatalogRef: "catalogs/pg.json", Explain: json.RawMessage(`{}`)}, Expectations: map[string][]Run{"analyze": {{ID: "english", Assertions: assertions}}}, Provenance: testkit.Provenance{Kind: "synthetic", Rationale: "Shared assertion schema only; no database evidence is simulated"}}
	return Validate(s)
}

func assertion(t *testing.T, raw string) Assertion {
	t.Helper()
	var a Assertion
	if err := Decode([]byte(raw), &a); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestSharedAssertionsRejectPerturbedOutputs(t *testing.T) {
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

func TestSharedIssueAssertionsInspectEveryMatchAndNeverPassVacuously(t *testing.T) {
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

func TestSharedCollectionUsesOneToOneNonGreedyMatching(t *testing.T) {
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

func TestSharedInvalidAssertionsFailValidation(t *testing.T) {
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

func TestSharedFailureContainsStableCaseContext(t *testing.T) {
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

func TestSharedMatrixAssertionsRejectWrongIdentityAndAttribution(t *testing.T) {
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

func TestSharedMatrixContractRejectsIgnoredOptionsAndSelectors(t *testing.T) {
	cases := []Scenario{staticCase(t)}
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

func TestSharedStrictDecode(t *testing.T) {
	for _, raw := range []string{`{"schema_version":1,"schema_version":1}`, `{"input":{"sql":"a","sql":"b"}}`, `{"unknown":1}`, `{} {}`, `{"input":{"typo":1}}`} {
		var s Scenario
		if err := Decode([]byte(raw), &s); err == nil {
			t.Fatalf("invalid JSON accepted: %s", raw)
		}
	}
	var s Scenario
	if err := Decode([]byte(`{"input":{"sql":"SELECT 1"}}`), &s); err != nil {
		t.Fatal(err)
	}
}

func writeJSON(t *testing.T, root, path string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, raw, 0644); err != nil {
		t.Fatal(err)
	}
}

func TestSharedLoaderRejectsMissingDuplicateAndEmptySelection(t *testing.T) {
	root := t.TempDir()
	if _, err := Load(root, "static", ""); err == nil {
		t.Fatal("missing fixture directory accepted")
	}
	s := staticCase(t)
	writeJSON(t, root, "scenarios/one.json", ScenarioGroup{SchemaVersion: 1, Cases: []Scenario{s}})
	if _, err := Load(root, "static", s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root, "static", "static.*"); err == nil {
		t.Fatal("CASE treated as a regular expression")
	}
	if _, err := Load(root, "analyze", ""); err == nil {
		t.Fatal("zero suite matches accepted")
	}
	writeJSON(t, root, "scenarios/two.json", ScenarioGroup{SchemaVersion: 1, Cases: []Scenario{s}})
	if _, err := Load(root, "static", ""); err == nil {
		t.Fatal("duplicate case accepted")
	}
}

func TestSharedLoaderValidatesUnselectedCases(t *testing.T) {
	root := t.TempDir()
	s := staticCase(t)
	writeJSON(t, root, "scenarios/one.json", ScenarioGroup{SchemaVersion: 1, Cases: []Scenario{s}})
	bad := staticCase(t)
	bad.ID = "other"
	bad.Expectations = nil
	writeJSON(t, root, "scenarios/bad.json", ScenarioGroup{SchemaVersion: 1, Cases: []Scenario{bad}})
	if _, err := Load(root, "static", s.ID); err == nil {
		t.Fatal("invalid unselected fixture accepted")
	}
}

func TestSharedReferenceOwnershipAndSymlinks(t *testing.T) {
	root := t.TempDir()
	writeJSON(t, root, "catalogs/good.json", Catalog{ID: "test"})
	for _, path := range []string{"../catalogs/good.json", "/tmp/test.json", "statistics/good.json", "catalogs/missing.json", "catalogs/../catalogs/good.json"} {
		var c Catalog
		if err := Read(root, path, "catalogs", &c); err == nil {
			t.Fatalf("invalid reference accepted: %s", path)
		}
	}
	if err := os.Symlink(filepath.Join(root, "catalogs/good.json"), filepath.Join(root, "catalogs/link.json")); err != nil {
		t.Fatal(err)
	}
	var c Catalog
	if err := Read(root, "catalogs/link.json", "catalogs", &c); err == nil {
		t.Fatal("symlink accepted")
	}
}

func TestSharedInvalidScenarioContracts(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Scenario)
	}{
		{"unknown suite", func(s *Scenario) { s.Expectations["unknown"] = s.Expectations["static"] }},
		{"empty assertions", func(s *Scenario) { s.Expectations["static"][0].Assertions = nil }},
		{"missing error assertion", func(s *Scenario) { s.Expectations["static"][0].Assertions = s.Expectations["static"][0].Assertions[1:] }},
		{"duplicate assertion", func(s *Scenario) {
			r := &s.Expectations["static"][0]
			r.Assertions = append(r.Assertions, r.Assertions[0])
		}},
		{"duplicate run", func(s *Scenario) {
			s.Expectations["static"] = append(s.Expectations["static"], s.Expectations["static"][0])
		}},
		{"recorded evidence", func(s *Scenario) { s.Provenance.Kind = "recorded" }},
		{"missing connected evidence", func(s *Scenario) { s.Expectations["dynamic"] = s.Expectations["static"] }},
		{"metadata without catalog", func(s *Scenario) {
			s.Input.Execution = "metadata"
			s.Expectations["dynamic"] = s.Expectations["static"]
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := staticCase(t)
			tc.mutate(&s)
			if err := Validate(s); err == nil {
				t.Fatal("invalid scenario accepted")
			}
		})
	}
}

func TestSharedScenarioGroupsPreserveSelectionAndIsolation(t *testing.T) {
	root := t.TempDir()
	first := staticCase(t)
	second := staticCase(t)
	second.ID = "static.group.second"
	writeJSON(t, root, "scenarios/group.json", ScenarioGroup{SchemaVersion: 1, Cases: []Scenario{first, second}})
	got, err := Load(root, "static", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != second.ID || got[1].ID != first.ID {
		t.Fatalf("group discovery or stable ordering changed: %+v", got)
	}
	for _, s := range got {
		if s.Path != "scenarios/group.json" {
			t.Fatalf("missing group path: %s", s.Path)
		}
	}
	selected, err := Load(root, "static", first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(selected) != 1 || !reflect.DeepEqual(selected[0].Expectations, first.Expectations) {
		t.Fatal("group filtering changed runs or assertions")
	}
	got[0].Expectations["static"][0].Assertions[0].ID = "mutated"
	if got[1].Expectations["static"][0].Assertions[0].ID == "mutated" {
		t.Fatal("group cases share mutable assertions")
	}
	again, err := Load(root, "static", second.ID)
	if err != nil {
		t.Fatal(err)
	}
	if again[0].Expectations["static"][0].Assertions[0].ID == "mutated" {
		t.Fatal("group reload leaked state")
	}
}

func TestSharedScenarioGroupsRejectInvalidMembers(t *testing.T) {
	for _, name := range []string{"empty", "version", "duplicate", "invalid unselected", "unknown field", "duplicate key", "trailing document"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			s := staticCase(t)
			group := ScenarioGroup{SchemaVersion: 1, Cases: []Scenario{s}}
			switch name {
			case "empty":
				group.Cases = nil
			case "version":
				group.SchemaVersion = 2
			case "duplicate":
				group.Cases = append(group.Cases, s)
			case "invalid unselected":
				bad := staticCase(t)
				bad.ID = "other"
				bad.Expectations = nil
				group.Cases = append(group.Cases, bad)
			}
			raw, err := json.Marshal(group)
			if err != nil {
				t.Fatal(err)
			}
			switch name {
			case "unknown field":
				raw = []byte(strings.Replace(string(raw), "{", "{\"unknown\":1,", 1))
			case "duplicate key":
				raw = []byte(strings.Replace(string(raw), "{", "{\"schema_version\":1,", 1))
			case "trailing document":
				raw = append(raw, []byte(" {}")...)
			}
			if err := os.MkdirAll(filepath.Join(root, "scenarios"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "scenarios/group.json"), raw, 0644); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(root, "static", s.ID); err == nil {
				t.Fatal("invalid group accepted")
			}
		})
	}
}

func TestSharedLiveOfflineSeparation(t *testing.T) {
	scenario := staticCase(t)
	scenario.ID = "dynamic.live.pg-migration"
	scenario.Input = testkit.Input{SQL: "SELECT id FROM public.orders", Database: "disposable", Version: "17.0", Execution: "live"}
	scenario.Provenance = testkit.Provenance{Kind: "historical", LegacyID: "P3-IDX-PG-MIGRATION", Rationale: "Source contract adapts to PostgreSQL; offline parsing does not prove native acceptance"}
	scenario.Expectations = nil
	scenario.RetainedLiveContract = json.RawMessage(`{"expected_rules":[],"unexpected_rules":[],"expected_table":"orders","expected_columns":["id"],"historical_verdict":"GAP"}`)
	if err := Validate(scenario); err != nil {
		t.Fatal(err)
	}
	if err := Check(scenario, "dynamic", staticCase(t).Expectations["static"][0], Observation{Error: "none"}); err == nil {
		t.Fatal("live asset acquired offline acceptance")
	}
	for _, tc := range []struct {
		name   string
		mutate func(*Scenario)
	}{
		{"offline expectations", func(s *Scenario) { s.Expectations = staticCase(t).Expectations }},
		{"missing contract", func(s *Scenario) { s.RetainedLiveContract = nil }},
		{"unknown contract", func(s *Scenario) { s.RetainedLiveContract = json.RawMessage(`{"unknown":true}`) }},
		{"missing index target", func(s *Scenario) {
			s.RetainedLiveContract = json.RawMessage(`{"expected_rules":[],"unexpected_rules":[],"expected_columns":["id"],"historical_verdict":"GAP"}`)
		}},
		{"offline evidence", func(s *Scenario) { s.Input.CatalogRef = "catalogs/pg.json" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := scenario
			tc.mutate(&bad)
			if Validate(bad) == nil {
				t.Fatal("mixed live/offline contract accepted")
			}
		})
	}
}
