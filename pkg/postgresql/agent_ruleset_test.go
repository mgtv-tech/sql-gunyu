package postgresql

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
)

func TestBuiltinRuleSetProfiles(t *testing.T) {
	for _, name := range []string{"all", "static", "dynamic", "plan"} {
		t.Run(name, func(t *testing.T) {
			a, err := NewAnalysisAgent(context.Background(), "", WithBuiltinRuleSet(name))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(a.Close)
			if a.options.ruleSet.Name != name {
				t.Fatal("profile name lost")
			}
			r, err := a.AnalyzeStatic(context.Background(), "SELECT * FROM users WHERE id=42")
			if err != nil {
				t.Fatal(err)
			}
			star := false
			for _, i := range r.Issues {
				star = star || i.Type == "SELECT_STAR"
			}
			if star != (name == "all" || name == "static") {
				t.Fatalf("profile=%s STAR=%v", name, star)
			}
			if a.requestIndexRecommendationsEnabled(analysis.RequestOptions{}) != (name != "static") {
				t.Fatal("Agent stage ignored profile")
			}
		})
	}
	if _, err := NewAnalysisAgent(context.Background(), "host=127.0.0.1 port=1 dbname=offline", WithBuiltinRuleSet("unknown")); err == nil || !strings.Contains(err.Error(), "unknown builtin rule set") {
		t.Fatalf("unknown profile=%v", err)
	}
}

func TestRequestBuiltinRuleSetOverridesDefault(t *testing.T) {
	a, err := NewAnalysisAgent(context.Background(), "", WithBuiltinRuleSet("dynamic"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	for _, name := range []string{"static", "dynamic", "all"} {
		r, err := a.AnalyzeStatic(context.Background(), "SELECT * FROM users WHERE id=42", WithRequestBuiltinRuleSet(name))
		if err != nil {
			t.Fatal(err)
		}
		star := false
		for _, i := range r.Issues {
			star = star || i.Type == "SELECT_STAR"
		}
		if star != (name != "dynamic") {
			t.Fatal("request did not override Agent selection")
		}
	}
	if _, err := a.AnalyzeStatic(context.Background(), "SELECT 1", WithRequestBuiltinRuleSet("unknown")); err == nil {
		t.Fatal("unknown request profile accepted")
	}
	r, err := a.AnalyzeStatic(context.Background(), "SELECT * FROM users", func(o *analysis.RequestOptions) { o.RuleNames = []string{} })
	if err != nil || len(r.Issues) != 0 {
		t.Fatal("explicit empty selection lost")
	}
	static, _ := optimizer.BuiltinRuleSet("static")
	dynamic, _ := optimizer.BuiltinRuleSet("dynamic")
	plan, _ := optimizer.BuiltinRuleSet("plan")
	all, _ := optimizer.BuiltinRuleSet("all")
	if !reflect.DeepEqual(dynamic.Rules, plan.Rules) {
		t.Fatal("plan alias differs")
	}
	seen := map[string]bool{}
	for _, name := range static.Rules {
		seen[name] = true
	}
	for _, name := range dynamic.Rules {
		if seen[name] {
			t.Fatal("profiles overlap")
		}
		seen[name] = true
	}
	if len(seen) != len(all.Rules) {
		t.Fatal("profiles do not partition catalog")
	}
}

func TestRequestRules(t *testing.T) {
	for _, tc := range []struct {
		id       string
		disabled bool
		rules    []string
		want     int
	}{
		{"matrix.request.rules.agent_default", false, nil, 1},
		{"matrix.request.rules.disabled_by_selection", false, []string{"PG.DML_WITHOUT_WHERE"}, 0},
		{"matrix.request.rules.request_override", false, []string{"PG.SELECT_STAR"}, 1},
		{"explicit_empty_selection", false, []string{}, 0},
	} {
		t.Run(tc.id, func(t *testing.T) {
			config := DefaultAgentConfig()
			config.RulePolicy.DisabledRules["PG.SELECT_STAR"] = tc.disabled
			agent, err := NewAnalysisAgent(context.Background(), "", WithAgentConfig(config))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(agent.Close)
			option := func(o *analysis.RequestOptions) { o.RuleNames = tc.rules }
			result, err := agent.AnalyzeStatic(context.Background(), `SELECT * FROM users WHERE id=1`, option)
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, issue := range result.Issues {
				if issue.Rule == "PG.SELECT_STAR" {
					count++
				}
			}
			if count != tc.want {
				t.Fatalf("selected issues=%+v want=%d", result.Issues, tc.want)
			}
			assertSharedMigrationNoExecutable(t, result)
			if len(result.Assessment.Evaluations) != 0 {
				t.Fatal("rule selection manufactured executable evidence")
			}
		})
	}
}
