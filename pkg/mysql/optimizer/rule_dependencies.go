package optimizer

// RuleCheck declares the evidence required by one named check within a rule.
// Name is relative to the owning rule. Checks must honor IsEnabled when running.
type RuleCheck struct {
	Name     string
	Requires AnalyzerRequires
	// RequiresServerSemantics defers this check when identifier/version semantics are unprobed.
	RequiresServerSemantics bool
}

// RuleChecks supplies check-level dependencies for mixed rules. Rules without
// this interface inherit Requires for every SubRules entry.
type RuleChecks interface {
	Checks() []RuleCheck
}

type registeredRule struct {
	Rule
	checks          []RuleCheck
	requirements    map[string]AnalyzerRequires
	serverSemantics map[string]bool
	checkOrder      []string
}

func checkNames(checks []RuleCheck) []string {
	names := make([]string, len(checks))
	for i, check := range checks {
		names[i] = check.Name
	}
	return names
}

func registerChecks(rule Rule) *registeredRule {
	if registered, ok := rule.(*registeredRule); ok {
		return registered
	}
	var checks []RuleCheck
	if declared, ok := rule.(RuleChecks); ok {
		checks = append(checks, declared.Checks()...)
	} else {
		for _, name := range rule.SubRules() {
			checks = append(checks, RuleCheck{Name: name, Requires: rule.Requires()})
		}
	}
	r := &registeredRule{Rule: rule, checks: checks, requirements: make(map[string]AnalyzerRequires, len(checks)), serverSemantics: make(map[string]bool, len(checks))}
	for _, check := range checks {
		name := rule.Name() + "." + check.Name
		r.requirements[name] = check.Requires
		r.serverSemantics[name] = check.RequiresServerSemantics
		r.checkOrder = append(r.checkOrder, name)
	}
	if len(checks) == 0 {
		r.requirements[rule.Name()] = rule.Requires()
		r.checkOrder = []string{rule.Name()}
	}
	return r
}

func (r *registeredRule) SubRules() []string { return checkNames(r.checks) }

// enableRuleChecks installs the registered dependencies before selecting pending
// checks. Parent names remain selection groups, not executable checks.
func enableRuleChecks(ctx *AnalyzeContext, rule Rule) (AnalyzerRequires, []string) {
	r := registerChecks(rule)
	ctx.checkRequirements = r.requirements
	ctx.checkServerSemantics = r.serverSemantics
	if !ctx.IsEnabled(r.Name()) {
		return 0, nil
	}
	var requirements AnalyzerRequires
	var pending []string
	for _, name := range r.checkOrder {
		if ctx.IsEnabled(name) {
			requirements |= r.requirements[name]
			pending = append(pending, name)
		}
	}
	return requirements, pending
}
