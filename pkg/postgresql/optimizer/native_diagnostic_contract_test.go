package optimizer

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestNativeIssuesRetainMessageReferences(t *testing.T) {
	for _, tc := range []struct{ name, raw, rule, kind, ref string }{
		{"full scan", `{"Node Type":"Seq Scan","Schema":"public","Relation Name":"users","Alias":"u","Plan Rows":200000}`, "PG.SEQUENTIAL_SCAN", "SEQUENTIAL_SCAN", "PGSequentialScanDescription"},
		{"explicit sort", `{"Node Type":"Sort","Plan Rows":200000,"Sort Key":["id"]}`, "PG.EXPLICIT_SORT", "EXPLICIT_SORT", "PGExplicitSortDescription"},
		{"materialization", `{"Node Type":"Materialize","Plan Rows":200000}`, "PG.LARGE_MATERIALIZATION", "LARGE_MATERIALIZATION", "PGLargeMaterializationDescription"},
		{"large rows", `{"Node Type":"Nested Loop","Plan Rows":200000}`, "PG.HIGH_NESTED_LOOP", "HIGH_NESTED_LOOP", "PGHighNestedLoopDescription"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := testCatalog(t)
			issues := NewDefaultRegistry().Analyze(&AnalyzeContext{Plan: planWithRoot(t, tc.raw), Language: "en", Catalog: catalog})
			issue := findIssueByRule(issues, tc.rule)
			if issue == nil || issue.Type != tc.kind || issue.Source != analysis.IssueSourceExplain || issue.Description.Text == "" || issue.Description.Ref.ID != tc.ref || issue.Description.Ref.Default == "" || issue.DescriptionRef == nil || issue.DescriptionRef.ID != tc.ref {
				t.Fatalf("native diagnostic evidence=%+v", issue)
			}
			raw, err := json.Marshal(&analysis.AnalyzeResult{Issues: []*analysis.Issue{issue}})
			if err != nil {
				t.Fatal(err)
			}
			var restored analysis.AnalyzeResult
			if err := json.Unmarshal(raw, &restored); err != nil {
				t.Fatal(err)
			}
			chinese := RenderResult(&restored, catalog, "zh-CN").Issues[0]
			if chinese.Description.Text == issue.Description.Text || chinese.Description.Ref.ID != tc.ref || chinese.Rule != issue.Rule || chinese.Type != issue.Type || chinese.Severity != issue.Severity || chinese.Clause != issue.Clause || !reflect.DeepEqual(chinese.Targets, issue.Targets) {
				t.Fatalf("message persistence/localization changed semantic identity: en=%+v zh=%+v", issue, chinese)
			}
		})
	}
}

func TestNativeRowThresholds(t *testing.T) {
	policy := analysis.DefaultDiagnosticPolicy()
	policy.Thresholds.LargeScanRows = 300000
	policy.Thresholds.LargeSortRows = 300000
	registry := NewDefaultRegistryWithPolicies(DefaultRulePolicy(), policy)
	policy.Thresholds.LargeScanRows = 1 // The registry owns a frozen policy snapshot.
	for _, tc := range []struct {
		rows  int
		count int
	}{{200000, 0}, {299999, 0}, {300000, 2}, {300001, 2}} {
		t.Run(fmt.Sprint(tc.rows), func(t *testing.T) {
			plan := planWithRoot(t, fmt.Sprintf(`{"Node Type":"Sort","Plan Rows":%d,"Sort Key":["id"],"Plans":[{"Node Type":"Seq Scan","Schema":"public","Relation Name":"users","Plan Rows":%d}]}`, tc.rows, tc.rows))
			issues := registry.Analyze(&AnalyzeContext{Plan: plan})
			if len(issues) != tc.count {
				t.Fatalf("inclusive row threshold %d: issues=%+v", tc.rows, issues)
			}
			if tc.count > 0 && (findIssueByRule(issues, "PG.SEQUENTIAL_SCAN") == nil || findIssueByRule(issues, "PG.EXPLICIT_SORT") == nil) {
				t.Fatalf("row/sort facts lost=%+v", issues)
			}
		})
	}
}

func TestNativeThresholdResolution(t *testing.T) {
	zero := analysis.DiagnosticPolicy{}
	resolved, err := zero.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Thresholds != (analysis.DiagnosticThresholds{LargeTableRows: 10000, LargeScanRows: 1000, LargeSortRows: 10000}) || zero.Thresholds != (analysis.DiagnosticThresholds{}) {
		t.Fatalf("default/frozen threshold contract=%+v original=%+v", resolved, zero)
	}
	for _, bad := range []analysis.DiagnosticThresholds{{LargeScanRows: -1}, {LargeSortRows: -1}, {LargeTableRows: -1}} {
		if _, err := (analysis.DiagnosticPolicy{Thresholds: bad}).Resolve(); err == nil {
			t.Fatalf("negative public threshold accepted=%+v", bad)
		}
	}
	for _, rows := range []int{999, 1000} {
		plan := planWithRoot(t, fmt.Sprintf(`{"Node Type":"Seq Scan","Schema":"public","Relation Name":"users","Plan Rows":%d}`, rows))
		got := findIssueByRule(NewDefaultRegistryWithPolicies(DefaultRulePolicy(), zero).Analyze(&AnalyzeContext{Plan: plan}), "PG.SEQUENTIAL_SCAN")
		if (got != nil) != (rows == 1000) {
			t.Fatalf("default inclusive threshold rows=%d issue=%+v", rows, got)
		}
	}
}
