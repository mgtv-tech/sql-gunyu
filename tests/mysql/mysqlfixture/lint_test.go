package mysqlfixture

import (
	"fmt"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer"
	"git.imgo.tv/ft/sql-gunyu/tests/mysql/testkit"
)

func TestLegacyCaseInventory(t *testing.T) {
	if err := testkit.ValidateLegacyInventory(testkit.Root()); err != nil {
		t.Fatal(err)
	}
}

func TestFixtureLint(t *testing.T) {
	if err := testkit.ValidateCoverage(testkit.Root(), ruleInventory()); err != nil {
		t.Fatal(err)
	}
	for _, suite := range []string{"static", "dynamic", "analyze"} {
		cases, err := testkit.Load(testkit.Root(), suite, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range cases {
			for _, run := range s.Expectations[suite] {
				if err := ValidateRules(run.AgentRules); err != nil {
					t.Fatalf("%s/%s Agent defaults: %v", s.ID, run.ID, err)
				}
				if err := ValidateRules(run.Rules); err != nil {
					t.Fatalf("%s/%s: %v", s.ID, run.ID, err)
				}
			}
		}
	}
}

func TestRuleSelectionRejectsUnknownAndDuplicateNames(t *testing.T) {
	for _, names := range [][]string{{"unknown"}, {"sql_style", "sql_style"}} {
		if err := ValidateRules(names); err == nil {
			t.Fatalf("invalid selection accepted: %v", names)
		}
	}
	if err := ValidateRules([]string{"sql_style.select_star"}); err != nil {
		t.Fatal(err)
	}
}

func TestCoverageDetectsNewRegistryRules(t *testing.T) {
	names := ruleInventory()
	names["new_uncovered_rule"] = nil
	if err := testkit.ValidateCoverage(testkit.Root(), names); err == nil {
		t.Fatal("uncovered new registry rule accepted")
	}
}

func ruleInventory() map[string][]string {
	result := map[string][]string{}
	for _, name := range optimizer.DefaultRegistry().AllRuleNames() {
		result[name] = nil
	}
	// The production catalog leaves IssueTypes empty. Admit only reviewed
	// legacy mappings; fixture tags are not proof of coverage.
	for name, code := range ReviewedLegacyIssueCodes {
		if _, ok := result[name]; !ok {
			panic("reviewed issue code is not a registered rule: " + name)
		}
		result[name] = []string{code}
	}
	return result
}

func ExampleValidateRules() {
	fmt.Println(ValidateRules([]string{"sql_style.select_star"}))
	// Output: <nil>
}
