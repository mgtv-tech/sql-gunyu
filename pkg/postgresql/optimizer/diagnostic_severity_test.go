package optimizer

import (
	"fmt"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
)

func TestSequentialScanSeverityUsesPlanAndCatalogEvidence(t *testing.T) {
	tests := []struct {
		name       string
		planRows   int64
		tableRows  float64
		wantCount  int
		want       analysis.Severity
		wantSource analysis.IssueSource
	}{
		{name: "unknown small scan stays silent", planRows: 999, wantCount: 0},
		{name: "known small relation is informational", planRows: 100, tableRows: 999, wantCount: 1, want: analysis.SeverityInfo, wantSource: analysis.IssueSourceCombined},
		{name: "warning boundary", planRows: 1000, wantCount: 1, want: analysis.SeverityWarning, wantSource: analysis.IssueSourceExplain},
		{name: "large scan without table cardinality is warning", planRows: 10000, wantCount: 1, want: analysis.SeverityWarning, wantSource: analysis.IssueSourceExplain},
		{name: "catalog cardinality upgrades filtered output", planRows: 10, tableRows: 10000, wantCount: 1, want: analysis.SeverityError, wantSource: analysis.IssueSourceCombined},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan := planWithRoot(t, fmt.Sprintf("{\"Node Type\":\"Seq Scan\",\"Schema\":\"public\",\"Relation Name\":\"events\",\"Plan Rows\":%d}", tt.planRows))
			ctx := &AnalyzeContext{Plan: plan}
			if tt.tableRows > 0 {
				ctx.Relations = []*pgdb.Relation{{Schema: "public", Name: "events", Tuples: tt.tableRows}}
			}
			issues := NewRegistry(sequentialScanRule{minimumRows: 1000}).Analyze(ctx)
			if len(issues) != tt.wantCount {
				t.Fatalf("issues=%#v, want count %d", issues, tt.wantCount)
			}
			if tt.wantCount == 1 && (issues[0].Severity != tt.want || issues[0].Source != tt.wantSource) {
				t.Fatalf("severity/source=%s/%s, want %s/%s", issues[0].Severity, issues[0].Source, tt.want, tt.wantSource)
			}
		})
	}
}

func TestPlanAndRuntimeHeavyOperationsEscalateToError(t *testing.T) {
	sortIssues := NewRegistry(explicitSortRule{minimumRows: 1000}).Analyze(&AnalyzeContext{Plan: planWithRoot(t, "{\"Node Type\":\"Sort\",\"Plan Rows\":10000}")})
	if len(sortIssues) != 1 || sortIssues[0].Severity != analysis.SeverityError {
		t.Fatalf("large estimated sort=%#v", sortIssues)
	}

	for _, tt := range []struct {
		name string
		rows int64
		want analysis.Severity
	}{
		{name: "small spill", rows: 9999, want: analysis.SeverityWarning},
		{name: "large spill", rows: 10000, want: analysis.SeverityError},
	} {
		t.Run(tt.name, func(t *testing.T) {
			raw := fmt.Sprintf("{\"Node Type\":\"Sort\",\"Plan Rows\":%d,\"Actual Rows\":%d,\"Actual Loops\":1,\"Sort Method\":\"external merge\"}", tt.rows, tt.rows)
			issues := NewRegistry(NewSortDiskSpillRule()).Analyze(&AnalyzeContext{Plan: planWithRoot(t, raw)})
			if len(issues) != 1 || issues[0].Severity != tt.want {
				t.Fatalf("spill issues=%#v, want %s", issues, tt.want)
			}
		})
	}
}

func TestSequentialScanUsesConfiguredThresholds(t *testing.T) {
	policy := analysis.DefaultDiagnosticPolicy()
	policy.Thresholds.LargeScanRows = 10
	policy.Thresholds.LargeTableRows = 20
	registry := NewDefaultRegistryWithPolicies(DefaultRulePolicy(), policy)
	issues := registry.Analyze(&AnalyzeContext{
		Plan:      planWithRoot(t, `{"Node Type":"Seq Scan","Schema":"public","Relation Name":"events","Plan Rows":20}`),
		Relations: []*pgdb.Relation{{Schema: "public", Name: "events", Tuples: 20}},
	})
	issue := findIssueByRule(issues, "PG.SEQUENTIAL_SCAN")
	if issue == nil || issue.Severity != analysis.SeverityError {
		t.Fatalf("configured scan issues=%#v, want SEQUENTIAL_SCAN Error", issues)
	}
}

func TestDiagnosticThresholdDimensionsRemainIndependent(t *testing.T) {
	policy := analysis.DefaultDiagnosticPolicy()
	policy.Thresholds.LargeScanRows = 100
	policy.Thresholds.LargeTableRows = 20
	policy.Thresholds.LargeSortRows = 30
	ctx := &AnalyzeContext{DiagnosticPolicy: policy}

	if got := sequentialScanSeverity(ctx, 20, 0); got != analysis.SeverityInfo {
		t.Fatalf("scan-only severity=%s, want Info", got)
	}
	if got := sequentialScanSeverity(ctx, 20, 20); got != analysis.SeverityError {
		t.Fatalf("table-backed scan severity=%s, want Error", got)
	}
	if got := explicitSortSeverity(ctx, 30); got != analysis.SeverityError {
		t.Fatalf("sort severity=%s, want Error", got)
	}
}
