package testkit

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// Coverage records required assets and explicitly pending rule dimensions.
type Coverage struct {
	SchemaVersion int                     `json:"schema_version"`
	Cases         map[string]CaseCoverage `json:"cases"`
	Rules         map[string]RuleCoverage `json:"rules"`
}

// CaseCoverage pins maintained run/assertion identities, not product output.
type CaseCoverage struct {
	Path string              `json:"path"`
	Runs map[string][]string `json:"runs"`
}

// RuleCoverage never treats a pending migration as passing coverage.
type RuleCoverage struct {
	Pending  string         `json:"pending"`
	Evidence []EvidenceLink `json:"evidence"`
}

// EvidenceLink identifies an actual assertion proving a limited dimension.
type EvidenceLink struct {
	Case      string `json:"case"`
	Suite     string `json:"suite"`
	Run       string `json:"run"`
	Assertion string `json:"assertion"`
	Dimension string `json:"dimension"`
}

// ValidateCoverage detects lost fixtures, assertions, and newly untracked rules.
func ValidateCoverage(root string, registered map[string][]string) error {
	var manifest Coverage
	if err := Read(root, "coverage/spike.json", "coverage", &manifest); err != nil {
		return err
	}
	if manifest.SchemaVersion != 1 {
		return fmt.Errorf("unknown coverage version")
	}
	cases := map[string]Scenario{}
	for _, suite := range []string{"static", "dynamic", "analyze", "live"} {
		loaded, err := Load(root, suite, "")
		if err != nil {
			return err
		}
		for _, s := range loaded {
			cases[s.ID] = s
		}
	}
	return ValidateCoverageInputs(cases, manifest, registered)
}

// ValidateCoverageInputs checks the engine-neutral coverage graph after a
// dialect's fixture loader has supplied validated scenarios. It shares exactly
// the same assertion and registry checks as ValidateCoverage without imposing
// the historical MySQL catalog/statistics loader on another dialect.
func ValidateCoverageInputs(cases map[string]Scenario, manifest Coverage, registered map[string][]string) error {
	if manifest.SchemaVersion != 1 {
		return fmt.Errorf("unknown coverage version")
	}
	if len(cases) != len(manifest.Cases) {
		return fmt.Errorf("case manifest mismatch: actual=%d required=%d", len(cases), len(manifest.Cases))
	}
	for id, s := range cases {
		expected, ok := manifest.Cases[id]
		if !ok || expected.Path != s.Path {
			return fmt.Errorf("unowned case %s at %s", id, s.Path)
		}
		actual := map[string][]string{}
		for suite, runs := range s.Expectations {
			for _, run := range runs {
				key := suite + "/" + run.ID
				for _, a := range run.Assertions {
					actual[key] = append(actual[key], a.ID)
				}
				sort.Strings(actual[key])
			}
		}
		for k := range expected.Runs {
			sort.Strings(expected.Runs[k])
		}
		if !reflect.DeepEqual(actual, expected.Runs) {
			return fmt.Errorf("run/assertion coverage mismatch for %s", id)
		}
	}
	if len(registered) != len(manifest.Rules) {
		return fmt.Errorf("rule registry coverage inventory changed")
	}
	for rule, codes := range registered {
		entry, ok := manifest.Rules[rule]
		if !ok {
			return fmt.Errorf("untracked registered rule %s", rule)
		}
		if strings.TrimSpace(entry.Pending) == "" {
			return fmt.Errorf("spike must disclose remaining dimensions for %s", rule)
		}
		for _, link := range entry.Evidence {
			s, ok := cases[link.Case]
			if !ok {
				return fmt.Errorf("missing coverage case %s", link.Case)
			}
			var selected *Assertion
			for _, run := range s.Expectations[link.Suite] {
				if run.ID == link.Run {
					for _, a := range run.Assertions {
						if a.ID == link.Assertion {
							copy := a
							selected = &copy
						}
					}
				}
			}
			if selected == nil {
				return fmt.Errorf("unresolved evidence link %+v", link)
			}
			a := selected
			parent := strings.Split(rule, ".")[0]
			if a.Kind != "issue" || a.Select["code"] == "" || (a.Select["rule"] != "" && a.Select["rule"] != parent) {
				return fmt.Errorf("coverage lacks diagnostic identity: %+v", link)
			}
			knownCode := false
			for _, code := range codes {
				if code == a.Select["code"] {
					knownCode = true
				}
			}
			if !knownCode {
				return fmt.Errorf("assertion code %s does not prove registered rule %s", a.Select["code"], rule)
			}
			switch link.Dimension {
			case "negative":
				if a.Count.Eq == nil || *a.Count.Eq != 0 {
					return fmt.Errorf("negative coverage lacks absence assertion")
				}
			case "positive", "message":
				if a.Count.Eq != nil && *a.Count.Eq == 0 {
					return fmt.Errorf("positive coverage has absence assertion")
				}
				if link.Dimension == "message" {
					found := false
					for _, name := range []string{"title", "description"} {
						p := a.Fields[name]
						if len(p.Eq) > 0 || p.Contains != nil {
							found = true
						}
					}
					if !found {
						return fmt.Errorf("message coverage lacks rendered text assertion")
					}
				}
			default:
				return fmt.Errorf("unsupported coverage dimension %s", link.Dimension)
			}
		}
	}
	return nil
}
