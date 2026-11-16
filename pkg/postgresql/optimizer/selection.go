package optimizer

import "fmt"

// WithRuleSelection returns an immutable request-specific subset. Nil keeps
// the configured defaults; an explicit empty slice selects no rules. Existing
// disabled-rule policy remains authoritative, including for selected subrules.
func (registry *Registry) WithRuleSelection(names []string) (*Registry, error) {
	if err := registry.Validate(); err != nil {
		return nil, err
	}
	if names == nil {
		return registry, nil
	}
	known := make(map[string]bool)
	for _, rule := range registry.rules {
		known[rule.Name()] = true
		if parent := ruleParentName(rule); parent != "" {
			known[parent] = true
		}
		for _, name := range rule.SubRules() {
			known[name] = true
		}
	}
	selected := make(map[string]bool, len(names))
	for _, name := range names {
		if !known[name] {
			return nil, fmt.Errorf("unknown PostgreSQL rule %q", name)
		}
		if selected[name] {
			return nil, fmt.Errorf("duplicate PostgreSQL rule %q", name)
		}
		selected[name] = true
	}
	policy := registry.rulePolicy.Clone()
	var rules []Rule
	for _, rule := range registry.rules {
		include := selected[rule.Name()] || selected[ruleParentName(rule)]
		for _, name := range rule.SubRules() {
			include = include || selected[name]
		}
		if !include {
			continue
		}
		if !selected[rule.Name()] {
			for _, name := range rule.SubRules() {
				if !selected[name] {
					policy.DisabledRules[name] = true
				}
			}
		}
		rules = append(rules, rule)
	}
	return newRegistry(policy, registry.diagnosticPolicy, rules...), nil
}
