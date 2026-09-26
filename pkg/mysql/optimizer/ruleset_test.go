package optimizer

import (
	"reflect"
	"testing"
)

func TestDefaultRuleCatalogSubRuleTags(t *testing.T) {
	c := DefaultRuleCatalog()
	got := map[string][]string{}
	for _, d := range c {
		got[d.Name] = d.Tags
	}
	checks := map[string][]string{
		"where_audit.no_where":      {"safety"},
		"where_audit.or_diff_table": {"index", "join"},
		"join.no_index":             {"join", "index", "plan"},
		"join_static.on_not_index":  {"join", "index"},
		"sql_style.forbid_func":     {"style", "safety"},
	}
	for name, want := range checks {
		if len(got[name]) != len(want) {
			t.Fatalf("%s tags=%v want %v", name, got[name], want)
		}
		for i := range want {
			if got[name][i] != want[i] {
				t.Fatalf("%s tags=%v want %v", name, got[name], want)
			}
		}
	}
}

func TestDefaultRegistryRegistersStaticAndDynamicRules(t *testing.T) {
	reg := DefaultRegistryWithConfig(nil)
	got := map[string]AnalyzerRequires{}
	for _, rule := range reg.Rules() {
		got[rule.Name()] = rule.Requires()
	}
	wantAST := []string{"cte", "dml", "groupby_orderby", "join_static", "sql_style", "where_audit"}
	wantExplain := []string{"join", "sort_group", "subquery", "table_index"}
	for _, name := range wantAST {
		if got[name] != RequiresAST {
			t.Fatalf("rule %s Requires()=%v, want RequiresAST", name, got[name])
		}
	}
	for _, name := range wantExplain {
		if got[name] != RequiresExplain {
			t.Fatalf("rule %s Requires()=%v, want RequiresExplain", name, got[name])
		}
	}
	if len(got) != len(wantAST)+len(wantExplain) {
		t.Fatalf("registry parents=%v, want %d AST + %d EXPLAIN", got, len(wantAST), len(wantExplain))
	}
	if len(reg.PostProcessors()) == 0 {
		t.Fatal("default registry must keep post-processors")
	}
}

func TestBuiltinRuleSetAllStaticDynamic(t *testing.T) {
	all, err := BuiltinRuleSet("all")
	if err != nil {
		t.Fatalf("all: %v", err)
	}
	staticSet, err := BuiltinRuleSet("static")
	if err != nil {
		t.Fatalf("static: %v", err)
	}
	dynamicSet, err := BuiltinRuleSet("dynamic")
	if err != nil {
		t.Fatalf("dynamic: %v", err)
	}
	planSet, err := BuiltinRuleSet("plan")
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if _, err := BuiltinRuleSet("not-a-profile"); err == nil {
		t.Fatal("unknown builtin name should fail")
	}

	if staticSet.Name != "static" || dynamicSet.Name != "dynamic" {
		t.Fatalf("names: static=%q dynamic=%q", staticSet.Name, dynamicSet.Name)
	}
	if !reflect.DeepEqual(dynamicSet.Rules, planSet.Rules) {
		t.Fatalf("dynamic members=%v, plan members=%v", dynamicSet.Rules, planSet.Rules)
	}

	byName := map[string]RuleDescriptor{}
	for _, d := range DefaultRuleCatalog() {
		byName[d.Name] = d
	}
	staticSeen := map[string]bool{}
	for _, name := range staticSet.Rules {
		staticSeen[name] = true
		if byName[name].Source != SourceAST {
			t.Fatalf("static member %s source=%s", name, byName[name].Source)
		}
	}
	dynamicSeen := map[string]bool{}
	for _, name := range dynamicSet.Rules {
		dynamicSeen[name] = true
		if byName[name].Source != SourceExplain {
			t.Fatalf("dynamic member %s source=%s", name, byName[name].Source)
		}
		if staticSeen[name] {
			t.Fatalf("rule %s is in both static and dynamic sets", name)
		}
	}
	if len(staticSet.Rules)+len(dynamicSet.Rules) != len(all.Rules) {
		t.Fatalf("static(%d)+dynamic(%d) != all(%d)", len(staticSet.Rules), len(dynamicSet.Rules), len(all.Rules))
	}
	for _, name := range all.Rules {
		if !staticSeen[name] && !dynamicSeen[name] {
			t.Fatalf("all member %s missing from static and dynamic", name)
		}
	}
}

func TestAnalyzeStaticHonorsStaticAndDynamicRuleSets(t *testing.T) {
	sql := "SELECT * FROM users WHERE id = 42"

	staticSet, err := BuiltinRuleSet("static")
	if err != nil {
		t.Fatalf("static: %v", err)
	}
	staticResult, err := NewOptimizer().AnalyzeStatic(sql, "en", WithAnalyzeRuleSet(staticSet))
	if err != nil {
		t.Fatalf("AnalyzeStatic(static): %v", err)
	}
	if findIssueType(staticResult, IssueSelectStar) == nil {
		t.Fatalf("static set should keep AST issues; got %#v", staticResult.Issues)
	}

	dynamicSet, err := BuiltinRuleSet("dynamic")
	if err != nil {
		t.Fatalf("dynamic: %v", err)
	}
	dynamicResult, err := NewOptimizer().AnalyzeStatic(sql, "en", WithAnalyzeRuleSet(dynamicSet))
	if err != nil {
		t.Fatalf("AnalyzeStatic(dynamic): %v", err)
	}
	if issue := findIssueType(dynamicResult, IssueSelectStar); issue != nil {
		t.Fatalf("dynamic set should not run AST-only rules: %#v", issue)
	}
}

func findIssueType(result *OptimizeResult, issueType IssueType) *Issue {
	if result == nil {
		return nil
	}
	for _, issue := range result.Issues {
		if issue != nil && issue.Type == issueType {
			return issue
		}
	}
	return nil
}
