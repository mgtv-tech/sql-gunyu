package optimizer

import (
	"fmt"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

// RuleCheck is one independently scheduled check of a registered parent rule.
// Name may be relative to the parent or its fully qualified child name.
// Analyze must be safe for concurrent requests, like Rule.Analyze.
type RuleCheck struct {
	Name     string
	Requires Requirement
	Analyze  func(*AnalyzeContext) []*analysis.Issue
}

// CheckedRule optionally declares executable checks with distinct dependencies.
// When Checks is nonempty, the registry schedules those callbacks and never
// calls the parent's Analyze. Ordinary advice SubRules are not executable checks.
type CheckedRule interface {
	Rule
	Checks() []RuleCheck
}

type registeredRuleCheck struct {
	name, parent   string
	parentRequires Requirement
	check          RuleCheck
}

func (r registeredRuleCheck) Name() string              { return r.name }
func (registeredRuleCheck) SubRules() []string          { return nil }
func (r registeredRuleCheck) Requirements() Requirement { return r.check.Requires }
func (r registeredRuleCheck) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return r.check.Analyze(ctx)
}

func normalizeRuleChecks(rules []Rule) ([]Rule, error) {
	var result []Rule
	for _, rule := range rules {
		if rule == nil {
			return nil, fmt.Errorf("PostgreSQL registry contains a nil rule")
		}
		mixed, ok := rule.(CheckedRule)
		if !ok {
			result = append(result, rule)
			continue
		}
		checks := mixed.Checks()
		if len(checks) == 0 {
			result = append(result, rule)
			continue
		}
		for _, check := range checks {
			if check.Name == "" || check.Analyze == nil {
				return nil, fmt.Errorf("PostgreSQL rule %q has an incomplete executable check", rule.Name())
			}
			switch check.Requires {
			case RequiresAST, RequiresMetadata, RequiresExplain, RequiresBoth:
			default:
				return nil, fmt.Errorf("PostgreSQL rule %q check %q has unknown requirement %q", rule.Name(), check.Name, check.Requires)
			}
			name := check.Name
			if !strings.HasPrefix(name, rule.Name()+".") {
				name = rule.Name() + "." + name
			}
			if name == rule.Name()+"." {
				return nil, fmt.Errorf("PostgreSQL rule %q has an empty check name", rule.Name())
			}
			result = append(result, registeredRuleCheck{name: name, parent: rule.Name(), parentRequires: rule.Requirements(), check: check})
		}
	}
	seen := map[string]bool{}
	for _, rule := range result {
		if seen[rule.Name()] {
			return nil, fmt.Errorf("duplicate PostgreSQL executable rule %q", rule.Name())
		}
		seen[rule.Name()] = true
	}
	return result, nil
}

// Validate reports invalid executable-check definitions before any analysis or
// I/O. NewRegistry retains construction errors for this method and preparation.
func (registry *Registry) Validate() error {
	if registry == nil {
		return fmt.Errorf("PostgreSQL rule registry is nil")
	}
	return registry.validationError
}

func ruleParentName(rule Rule) string {
	if check, ok := rule.(registeredRuleCheck); ok {
		return check.parent
	}
	return ""
}
