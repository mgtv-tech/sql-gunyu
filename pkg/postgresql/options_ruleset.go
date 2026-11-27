package postgresql

import (
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
)

// WithRuleRegistry replaces the builtin diagnostic registry. Registry structure
// and Agent policies are frozen at construction; custom Rule implementations
// must be safe for concurrent requests. Nil restores the builtin registry.
func WithRuleRegistry(registry *optimizer.Registry) Option {
	return func(options *agentOptions) { options.registry = registry }
}

// WithBuiltinRuleSet selects an Agent default profile: all, static, dynamic or
// plan. An unknown name is rejected locally by NewAnalysisAgent.
func WithBuiltinRuleSet(name string) Option {
	return func(options *agentOptions) { options.ruleSet, options.ruleSetErr = optimizer.BuiltinRuleSet(name) }
}

// WithRequestBuiltinRuleSet selects a profile for one request. Explicit request
// selections override the Agent default while disabled-rule policy still wins.
func WithRequestBuiltinRuleSet(name string) analysis.RequestOption {
	return func(options *analysis.RequestOptions) {
		set, err := optimizer.BuiltinRuleSet(name)
		options.RuleSelectionError = err
		if err == nil {
			options.RuleNames = append([]string{}, set.Rules...)
		}
	}
}

func (agent *AnalysisAgent) effectiveRuleNames(request analysis.RequestOptions) []string {
	if request.RuleNames != nil {
		return request.RuleNames
	}
	if agent != nil && agent.options.ruleSet != nil {
		return agent.options.ruleSet.Rules
	}
	return nil
}
