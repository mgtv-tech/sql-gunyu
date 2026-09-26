package mysql

import (
	"context"
	"strings"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer"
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
