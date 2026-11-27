package mysql

import (
	"context"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
)

func TestWithBuiltinRuleSetProfiles(t *testing.T) {
	opts := defaultOptions()
	WithBuiltinRuleSet("static")(opts)
	if opts.ruleSetErr != nil {
		t.Fatalf("static: %v", opts.ruleSetErr)
	}
	if opts.ruleSet == nil || opts.ruleSet.Name != "static" {
		t.Fatalf("static rule set = %+v", opts.ruleSet)
	}

	WithBuiltinRuleSet("dynamic")(opts)
	if opts.ruleSetErr != nil {
		t.Fatalf("dynamic: %v", opts.ruleSetErr)
	}
	if opts.ruleSet.Name != "dynamic" {
		t.Fatalf("dynamic name = %q", opts.ruleSet.Name)
	}

	WithBuiltinRuleSet("all")(opts)
	if opts.ruleSetErr != nil {
		t.Fatalf("all: %v", opts.ruleSetErr)
	}
	if opts.ruleSet.Name != "all" {
		t.Fatalf("all name = %q", opts.ruleSet.Name)
	}

	WithBuiltinRuleSet("not-a-profile")(opts)
	if opts.ruleSetErr == nil {
		t.Fatal("unknown builtin name should fail")
	}
}

func TestNewAgentRejectsUnknownBuiltinRuleSet(t *testing.T) {
	_, err := NewAgent(context.Background(), "user:pass@tcp(127.0.0.1:3306)/db", WithBuiltinRuleSet("not-a-profile"))
	if err == nil {
		t.Fatal("NewAgent should reject unknown builtin rule set before connecting")
	}
	if !strings.Contains(err.Error(), "unknown builtin rule set") {
		t.Fatalf("error = %v", err)
	}
}

func TestNewAgentRejectsInvalidDiagnosticPolicyBeforeConnecting(t *testing.T) {
	policies := []analysis.DiagnosticPolicy{
		{Thresholds: analysis.DiagnosticThresholds{LargeTableRows: -1}},
		{Severity: analysis.SeverityPolicy{Overrides: map[string]analysis.Severity{"SELECT_STAR": analysis.Severity(5)}}},
	}
	for _, policy := range policies {
		config := DefaultAgentConfig()
		config.DiagnosticPolicy = policy
		_, err := NewAgent(context.Background(), "user:pass@tcp(127.0.0.1:3306)/db", WithResolvedAgentConfig(config))
		if err == nil || !strings.Contains(err.Error(), "invalid MySQL diagnostic policy") {
			t.Fatalf("NewAgent error = %v, want policy validation before connection", err)
		}
	}
}

func TestAgentDiagnosticPolicyIsFrozenAndTypeOverrideWins(t *testing.T) {
	policy := analysis.DefaultDiagnosticPolicy()
	policy.Severity.Overrides["sql_style"] = analysis.SeverityWarning
	policy.Severity.Overrides[string(optimizer.IssueSelectStar)] = analysis.SeverityCritical

	options := defaultOptions()
	config := DefaultAgentConfig()
	config.DiagnosticPolicy = policy
	WithResolvedAgentConfig(config)(options)
	resolved, err := options.agentConfig.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	options.agentConfig = resolved.Clone()
	catalog, err := buildLocaleCatalog(options)
	if err != nil {
		t.Fatal(err)
	}
	agent := &Agent{
		opts:      options,
		optimizer: optimizer.NewOptimizerWithPolicies(resolved.RulePolicy, resolved.OptimizationConfig, resolved.DiagnosticPolicy),
		catalog:   catalog,
	}

	policy.Severity.Overrides[string(optimizer.IssueSelectStar)] = analysis.SeverityInfo
	result, err := agent.AnalyzeStatic(context.Background(), "SELECT * FROM users")
	if err != nil {
		t.Fatal(err)
	}
	issue := findIssueByType(result, optimizer.IssueSelectStar)
	if issue == nil || issue.Severity != analysis.SeverityCritical {
		t.Fatalf("SELECT_STAR issue = %#v, want frozen type override Critical", issue)
	}
}

func TestAgentConfigResolveFreezesCallerOwnedState(t *testing.T) {
	config := DefaultAgentConfig()
	config.DiagnosticPolicy.Severity.Overrides[string(optimizer.IssueSelectStar)] = analysis.SeverityCritical
	config.RulePolicy.DisabledRules["sql_style.limit_no_order_by"] = true
	config.RulePolicy.ForbiddenFunctions = []string{"sleep"}
	config.RulePolicy.PriorityOverrides[optimizer.IssueSelectStar] = 8
	config.RulePolicy.ExplainThresholds.RowsMax = 123
	config.OptimizationConfig.MaxIndexColumns = 2

	options := defaultOptions()
	options.agentConfig = config.Clone()
	options.agentConfigErr = nil
	config.DiagnosticPolicy.Severity.Overrides[string(optimizer.IssueSelectStar)] = analysis.SeverityInfo
	config.RulePolicy.DisabledRules["sql_style.limit_no_order_by"] = false
	config.RulePolicy.ForbiddenFunctions[0] = "benchmark"
	config.RulePolicy.PriorityOverrides[optimizer.IssueSelectStar] = 1
	config.RulePolicy.ExplainThresholds.RowsMax = 999
	config.OptimizationConfig.MaxIndexColumns = 9

	resolved, err := options.agentConfig.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	options.agentConfig = resolved.Clone()
	resolved.DiagnosticPolicy.Severity.Overrides[string(optimizer.IssueSelectStar)] = analysis.SeverityWarning
	resolved.RulePolicy.DisabledRules["sql_style.limit_no_order_by"] = false
	resolved.RulePolicy.ForbiddenFunctions[0] = "connection_id"
	resolved.RulePolicy.PriorityOverrides[optimizer.IssueSelectStar] = 2
	resolved.RulePolicy.ExplainThresholds.RowsMax = 456

	frozen := options.agentConfig
	if frozen.DiagnosticPolicy.Severity.Overrides[string(optimizer.IssueSelectStar)] != analysis.SeverityCritical ||
		!frozen.RulePolicy.DisabledRules["sql_style.limit_no_order_by"] ||
		frozen.RulePolicy.ForbiddenFunctions[0] != "sleep" ||
		frozen.RulePolicy.PriorityOverrides[optimizer.IssueSelectStar] != 8 ||
		frozen.RulePolicy.ExplainThresholds.RowsMax != 123 ||
		frozen.OptimizationConfig.MaxIndexColumns != 2 {
		t.Fatalf("frozen Agent config changed after caller mutation: %#v", frozen)
	}
}

func TestNewAgentRejectsInvalidRuleAndOptimizationConfigBeforeConnecting(t *testing.T) {
	tests := []struct {
		name   string
		config AgentConfig
		want   string
	}{
		{name: "rule policy", config: func() AgentConfig {
			config := DefaultAgentConfig()
			config.RulePolicy.MaxJoinTables = -1
			return config
		}(), want: "invalid MySQL rule policy"},
		{name: "optimization config", config: func() AgentConfig {
			config := DefaultAgentConfig()
			config.OptimizationConfig.MaxGlobalCandidates = -1
			return config
		}(), want: "invalid MySQL optimization configuration"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := NewAgent(context.Background(), "user:pass@tcp(127.0.0.1:1)/db", WithResolvedAgentConfig(test.config))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("NewAgent error = %v, want %q before connection", err, test.want)
			}
		})
	}
}

func TestAgentRulePolicyDisabledRulesAffectStaticAnalysis(t *testing.T) {
	config := DefaultAgentConfig()
	config.RulePolicy.DisabledRules["sql_style.select_star"] = true
	resolved, err := config.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := buildLocaleCatalog(nil)
	if err != nil {
		t.Fatal(err)
	}
	agent := &Agent{
		opts:      &agentOptions{language: "en", agentConfig: resolved.Clone()},
		optimizer: optimizer.NewOptimizerWithPolicies(resolved.RulePolicy, resolved.OptimizationConfig, resolved.DiagnosticPolicy),
		catalog:   catalog,
	}
	result, err := agent.AnalyzeStatic(context.Background(), "SELECT * FROM users")
	if err != nil {
		t.Fatal(err)
	}
	if issue := findIssueByType(result, optimizer.IssueSelectStar); issue != nil {
		t.Fatalf("disabled SELECT_STAR issue survived: %#v", issue)
	}
}

func TestAnalyzeStaticRequestBuiltinRuleSet(t *testing.T) {
	catalog, err := buildLocaleCatalog(nil)
	if err != nil {
		t.Fatalf("build locale catalog: %v", err)
	}
	agent := &Agent{
		opts:      &agentOptions{language: "en"},
		optimizer: optimizer.NewOptimizer(),
		catalog:   catalog,
	}
	sql := "SELECT * FROM users WHERE id = 42"

	staticResult, err := agent.AnalyzeStatic(context.Background(), sql, WithRequestBuiltinRuleSet("static"))
	if err != nil {
		t.Fatalf("static: %v", err)
	}
	if findIssueByType(staticResult, optimizer.IssueSelectStar) == nil {
		t.Fatalf("static request set should keep AST issues; got %#v", staticResult.Issues)
	}

	dynamicResult, err := agent.AnalyzeStatic(context.Background(), sql, WithRequestBuiltinRuleSet("dynamic"))
	if err != nil {
		t.Fatalf("dynamic: %v", err)
	}
	if issue := findIssueByType(dynamicResult, optimizer.IssueSelectStar); issue != nil {
		t.Fatalf("dynamic request set should not run AST-only rules: %#v", issue)
	}

	_, err = agent.AnalyzeStatic(context.Background(), sql, WithRequestBuiltinRuleSet("not-a-profile"))
	if err == nil {
		t.Fatal("unknown request builtin name should fail")
	}
}

// Explicit empty request rule set or zero-match request rule filter must run 0 rules
// instead of silently falling back to Agent default or all rules.
func TestAnalyzeStaticHonorsEmptyRequestRuleSetAndZeroMatchFilter(t *testing.T) {
	agent, err := NewAgent(context.Background(), "", WithBuiltinRuleSet("static"))
	if err != nil {
		t.Fatalf("NewAgent failed: %v", err)
	}
	t.Cleanup(agent.Close)

	const sql = "SELECT * FROM users"

	// Baseline: Agent default static rule set flags SELECT *.
	baseRes, err := agent.AnalyzeStatic(context.Background(), sql)
	if err != nil {
		t.Fatalf("baseline AnalyzeStatic failed: %v", err)
	}
	if len(baseRes.Issues) == 0 {
		t.Fatalf("expected baseline static analysis to report issues for SELECT *")
	}

	// Explicit empty RuleSet must execute 0 rules and report 0 issues.
	emptyRes, err := agent.AnalyzeStatic(context.Background(), sql, WithRequestRuleSet(&optimizer.RuleSet{Name: "empty"}))
	if err != nil {
		t.Fatalf("empty RuleSet AnalyzeStatic failed: %v", err)
	}
	if len(emptyRes.Issues) != 0 {
		t.Fatalf("explicit empty request RuleSet must execute 0 rules, got %d issues: %+v", len(emptyRes.Issues), emptyRes.Issues)
	}

	// Zero-match RuleFilter must execute 0 rules and report 0 issues.
	zeroFilterRes, err := agent.AnalyzeStatic(context.Background(), sql, WithRequestRuleFilter(optimizer.RuleFilter{
		Tags: []string{"nonexistent-tag-that-matches-nothing"},
	}))
	if err != nil {
		t.Fatalf("zero-match RuleFilter AnalyzeStatic failed: %v", err)
	}
	if len(zeroFilterRes.Issues) != 0 {
		t.Fatalf("zero-match WithRequestRuleFilter must execute 0 rules, got %d issues: %+v", len(zeroFilterRes.Issues), zeroFilterRes.Issues)
	}

	// Counterexample: WithRequestRuleSet(nil) restores Agent default rule set.
	nilRes, err := agent.AnalyzeStatic(context.Background(), sql, WithRequestRuleSet(nil))
	if err != nil {
		t.Fatalf("nil RuleSet AnalyzeStatic failed: %v", err)
	}
	if len(nilRes.Issues) == 0 {
		t.Fatalf("WithRequestRuleSet(nil) should fall back to Agent default rule set")
	}
}
