package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestLargeWindowSortRequiresLargeDirectWindowInputSort(t *testing.T) {
	rule := NewRegistry(largeWindowSortRule{minimumInputRows: 10000})
	positive := planWithRoot(t, `{"Node Type":"WindowAgg","Plan Rows":10000,"Plans":[{"Node Type":"Sort","Plan Rows":10000,"Plans":[{"Node Type":"Seq Scan","Relation Name":"events","Plan Rows":10000}]}]}`)
	issue := findIssueByRule(rule.Analyze(&AnalyzeContext{Plan: positive, Language: "en"}), "PG.LARGE_WINDOW_SORT")
	if issue == nil || issue.Source != analysis.IssueSourceExplain || issue.Clause != "WINDOW" {
		t.Fatalf("issue=%#v", issue)
	}

	for name, root := range map[string]string{
		"small sort": `{"Node Type":"WindowAgg","Plan Rows":9999,"Plans":[{"Node Type":"Sort","Plan Rows":9999}]}`,
		"no sort":    `{"Node Type":"WindowAgg","Plan Rows":20000,"Plans":[{"Node Type":"Index Scan","Plan Rows":20000}]}`,
		"plain sort": `{"Node Type":"Sort","Plan Rows":20000}`,
	} {
		t.Run(name, func(t *testing.T) {
			if got := rule.Analyze(&AnalyzeContext{Plan: planWithRoot(t, root)}); len(got) != 0 {
				t.Fatalf("issues=%#v", got)
			}
		})
	}
}

func TestHashJoinBuildSideLargeUsesHashInputEstimate(t *testing.T) {
	rule := NewRegistry(hashJoinBuildSideLargeRule{minimumRows: 100000, minimumBytes: 64 << 20})
	positive := planWithRoot(t, `{"Node Type":"Hash Join","Plan Rows":10,"Plans":[{"Node Type":"Seq Scan","Parent Relationship":"Outer","Relation Name":"small_probe","Plan Rows":10,"Plan Width":8},{"Node Type":"Hash","Parent Relationship":"Inner","Plan Rows":200000,"Plan Width":512,"Plans":[{"Node Type":"Seq Scan","Schema":"public","Relation Name":"wide_build","Plan Rows":200000,"Plan Width":512}]}]}`)
	issue := findIssueByRule(rule.Analyze(&AnalyzeContext{Plan: positive, Language: "en"}), "PG.HASH_JOIN_BUILD_SIDE_LARGE")
	if issue == nil || issue.Source != analysis.IssueSourceExplain || issue.Table != "wide_build" || issue.Clause != "JOIN" {
		t.Fatalf("issue=%#v", issue)
	}

	negative := planWithRoot(t, `{"Node Type":"Hash Join","Plan Rows":10,"Plans":[{"Node Type":"Seq Scan","Plan Rows":200000,"Plan Width":512},{"Node Type":"Hash","Plan Rows":100,"Plan Width":16,"Plans":[{"Node Type":"Index Scan","Relation Name":"small_build","Plan Rows":100,"Plan Width":16}]}]}`)
	if got := rule.Analyze(&AnalyzeContext{Plan: negative}); len(got) != 0 {
		t.Fatalf("issues=%#v", got)
	}
}
