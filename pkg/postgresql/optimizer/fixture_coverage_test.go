package optimizer

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/testkit"
)

func migrationCoverageInputs(t *testing.T) (map[string]testkit.Scenario, testkit.Coverage, map[string][]string) {
	t.Helper()
	data, err := os.ReadFile("testdata/rule_inventory.json")
	if err != nil {
		t.Fatal(err)
	}
	var reviewed []string
	if err := json.Unmarshal(data, &reviewed); err != nil {
		t.Fatal(err)
	}
	manifest := testkit.Coverage{SchemaVersion: 1, Cases: map[string]testkit.CaseCoverage{}, Rules: map[string]testkit.RuleCoverage{}}
	for _, name := range reviewed {
		manifest.Rules[name] = testkit.RuleCoverage{Pending: "This fixture graph does not establish diagnostic coverage beyond the explicitly linked SELECT_STAR assertions."}
	}
	registered := map[string][]string{}
	for _, rule := range NewDefaultRegistry().rules {
		registered[rule.Name()] = nil
	}
	registered["PG.SELECT_STAR"] = []string{"SELECT_STAR"}
	cases := map[string]testkit.Scenario{}
	for _, tc := range []struct {
		id, sql, dimension string
		count              int
	}{{"pg.star.present", "SELECT * FROM public.users", "positive", 1}, {"pg.star.absent", "SELECT id FROM public.users", "negative", 0}} {
		var a testkit.Assertion
		raw := `{"id":"star","kind":"issue","select":{"code":"SELECT_STAR"},"count":{"eq":0}}`
		if err := testkit.Decode([]byte(raw), &a); err != nil {
			t.Fatal(err)
		}
		a.Count.Eq = &tc.count
		none := "none"
		run := testkit.Run{ID: "english", Language: "en", Rules: []string{"PG.SELECT_STAR"}, Assertions: []testkit.Assertion{{ID: "error", Kind: "error", Error: &none}, a}}
		s := testkit.Scenario{SchemaVersion: 1, ID: tc.id, Description: "PostgreSQL registry fixture coverage", Tags: []string{"postgresql"}, Input: testkit.Input{SQL: tc.sql}, Expectations: map[string][]testkit.Run{"static": {run}}, Provenance: testkit.Provenance{Kind: "synthetic", Rationale: "Real PostgreSQL parser and selected production registry rule"}, Path: "fixture_coverage_test.go"}
		if err := testkit.Validate(s); err != nil {
			t.Fatal(err)
		}
		statement, err := parser.Parse(tc.sql)
		if err != nil {
			t.Fatal(err)
		}
		registry, err := NewDefaultRegistry().WithRuleSelection(run.Rules)
		if err != nil {
			t.Fatal(err)
		}
		// Registry output is the internal computation form: its stable code is
		// Type. Public report Code is populated by the separate report projector.
		issues := []map[string]any{}
		for _, issue := range registry.Analyze(&AnalyzeContext{Statement: statement, Language: "en"}) {
			if issue == nil {
				t.Fatal("nil registry issue")
			}
			issues = append(issues, map[string]any{"code": issue.Type, "rule": issue.Rule, "description": issue.Description.Text})
		}
		if err := testkit.Check(s, "static", run, testkit.Observation{Error: "none", Issues: issues}); err != nil {
			t.Fatal(err)
		}
		cases[s.ID] = s
		manifest.Cases[s.ID] = testkit.CaseCoverage{Path: s.Path, Runs: map[string][]string{"static/english": {"error", "star"}}}
		r := manifest.Rules["PG.SELECT_STAR"]
		r.Evidence = append(r.Evidence, testkit.EvidenceLink{Case: s.ID, Suite: "static", Run: "english", Assertion: "star", Dimension: tc.dimension})
		manifest.Rules["PG.SELECT_STAR"] = r
	}
	return cases, manifest, registered
}

func TestFixtureCoverageUsesActualRegistry(t *testing.T) {
	cases, manifest, registered := migrationCoverageInputs(t)
	if err := testkit.ValidateCoverageInputs(cases, manifest, registered); err != nil {
		t.Fatal(err)
	}
	registered["PG.NEW_UNCOVERED_RULE"] = nil
	if err := testkit.ValidateCoverageInputs(cases, manifest, registered); err == nil {
		t.Fatal("new untracked registry rule accepted")
	}
}

func TestFixtureCoverageRejectsLostEvidence(t *testing.T) {
	for _, name := range []string{"missing grouped case", "moved source path", "missing run", "wrong assertion", "false negative label", "hidden pending", "unadmitted issue code"} {
		t.Run(name, func(t *testing.T) {
			cases, manifest, registered := migrationCoverageInputs(t)
			if err := testkit.ValidateCoverageInputs(cases, manifest, registered); err != nil {
				t.Fatal(err)
			}
			switch name {
			case "missing grouped case":
				delete(cases, "pg.star.present")
			case "moved source path":
				s := cases["pg.star.present"]
				s.Path = "missing.go"
				cases[s.ID] = s
			case "missing run":
				c := manifest.Cases["pg.star.present"]
				delete(c.Runs, "static/english")
				manifest.Cases["pg.star.present"] = c
			case "wrong assertion":
				r := manifest.Rules["PG.SELECT_STAR"]
				r.Evidence[0].Assertion = "missing"
				manifest.Rules["PG.SELECT_STAR"] = r
			case "false negative label":
				r := manifest.Rules["PG.SELECT_STAR"]
				r.Evidence[0].Dimension = "negative"
				manifest.Rules["PG.SELECT_STAR"] = r
			case "hidden pending":
				r := manifest.Rules["PG.SELECT_STAR"]
				r.Pending = ""
				manifest.Rules["PG.SELECT_STAR"] = r
			case "unadmitted issue code":
				registered["PG.SELECT_STAR"] = []string{"UNRELATED"}
			}
			if err := testkit.ValidateCoverageInputs(cases, manifest, registered); err == nil {
				t.Fatal("false coverage evidence accepted")
			}
		})
	}
}
