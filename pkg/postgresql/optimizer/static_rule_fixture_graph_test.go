package optimizer

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/testkit"
)

// This graph extends the production registry inventory with executable,
// language-specific assertions. Unlinked rules remain explicit pending rows;
// this partial graph does not close the full source fixture-suite contract.
func TestExecutableStaticRuleFixtureGraph(t *testing.T) {
	const path = "testdata/static_rule_cases.json"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var group testkit.ScenarioGroup
	if err := testkit.Decode(raw, &group); err != nil {
		t.Fatal(err)
	}
	cases, manifest, registered := migrationCoverageInputs(t)
	if group.SchemaVersion != 1 || len(group.Cases) != 140 {
		t.Fatalf("reviewed fixture inventory drift: %d", len(group.Cases))
	}
	dimensions := map[string]map[string]bool{}
	for _, scenario := range group.Cases {
		scenario.Path = path
		if _, duplicate := cases[scenario.ID]; duplicate {
			t.Fatal("duplicate fixture case")
		}
		if err := testkit.Validate(scenario); err != nil {
			t.Fatalf("%s: %v", scenario.ID, err)
		}
		cases[scenario.ID] = scenario
		coverage := testkit.CaseCoverage{Path: path, Runs: map[string][]string{}}
		var englishSemantics []string
		for _, run := range scenario.Expectations["static"] {
			t.Run(scenario.ID+"/"+run.ID, func(t *testing.T) {
				statement, err := parser.Parse(scenario.Input.SQL)
				if err != nil {
					t.Fatal(err)
				}
				registry, err := NewDefaultRegistry().WithRuleSelection(run.Rules)
				if err != nil {
					t.Fatal(err)
				}
				issues := registry.Analyze(&AnalyzeContext{Statement: statement, Language: run.Language, Catalog: testCatalog(t)})
				observed := testkit.Observation{Error: "none"}
				var semantics []string
				for _, issue := range issues {
					if issue == nil || issue.Location == nil || issue.Description.Text == "" {
						t.Fatalf("missing semantic issue fields: %#v", issue)
					}
					for _, suggestion := range issue.Suggestions {
						if suggestion.Action != nil {
							t.Fatal("static fixture exposed executable action")
						}
					}
					observed.Issues = append(observed.Issues, map[string]any{"rule": issue.Rule, "code": issue.Type, "source": string(issue.Source), "severity": fixtureSeverity(issue.Severity), "description": issue.Description.Text})
					stable, _ := json.Marshal(struct {
						Rule, Code string
						Severity   analysis.Severity
						Clause     string
						Location   *analysis.Location
					}{issue.Rule, issue.Type, issue.Severity, issue.Clause, issue.Location})
					semantics = append(semantics, string(stable))
				}
				if err := testkit.Check(scenario, "static", run, observed); err != nil {
					t.Fatal(err)
				}
				if run.Language == "en" {
					englishSemantics = semantics
				} else if strings.Join(semantics, "\n") != strings.Join(englishSemantics, "\n") {
					t.Fatal("language changed semantic identities")
				}
			})
			for _, assertion := range run.Assertions {
				coverage.Runs["static/"+run.ID] = append(coverage.Runs["static/"+run.ID], assertion.ID)
			}
			rule := run.Rules[0]
			code := strings.TrimPrefix(rule, "PG.")
			registered[rule] = []string{code}
			dimension := "negative"
			for _, tag := range scenario.Tags {
				if tag == "positive" {
					dimension = "positive"
				}
			}
			if dimensions[rule] == nil {
				dimensions[rule] = map[string]bool{}
			}
			dimensions[rule][dimension] = true
			entry := manifest.Rules[rule]
			entry.Evidence = append(entry.Evidence, testkit.EvidenceLink{Case: scenario.ID, Suite: "static", Run: run.ID, Assertion: "issue", Dimension: dimension})
			entry.Pending = "Positive/negative and language rows are linked; native-plan, metadata and remaining rule-specific dimensions are not implied."
			manifest.Rules[rule] = entry
		}
		manifest.Cases[scenario.ID] = coverage
	}
	if len(dimensions) != 46 {
		t.Fatalf("explicit graph rule count=%d", len(dimensions))
	}
	for rule, seen := range dimensions {
		if !seen["positive"] || !seen["negative"] {
			t.Fatalf("rule %s lacks a real positive or negative fixture", rule)
		}
	}
	if err := testkit.ValidateCoverageInputs(cases, manifest, registered); err != nil {
		t.Fatal(err)
	}
}

func fixtureSeverity(severity analysis.Severity) string {
	switch severity {
	case analysis.SeverityInfo:
		return "INFO"
	case analysis.SeverityNotice:
		return "NOTICE"
	case analysis.SeverityWarning:
		return "WARNING"
	case analysis.SeverityError:
		return "ERROR"
	case analysis.SeverityCritical:
		return "CRITICAL"
	}
	return "UNKNOWN"
}
