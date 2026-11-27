package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func TestFilesortSeverityAtLargePlanBoundary(t *testing.T) {
	for _, tc := range []struct {
		name string
		rows int64
		want analysis.Severity
	}{
		{name: "unknown remains warning", rows: 0, want: analysis.SeverityWarning},
		{name: "small plan is informational", rows: 999, want: analysis.SeverityInfo},
		{name: "medium boundary", rows: 1_000, want: analysis.SeverityWarning},
		{name: "below error boundary", rows: 9_999, want: analysis.SeverityWarning},
		{name: "at error boundary", rows: 10_000, want: analysis.SeverityError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pt := planSeverityTestTable("orders", "ALL", tc.rows)
			pt.TableAccess.UsingFilesort = true

			issues := (&SortGroupRule{}).checkFilesort(&AnalyzeContext{Language: "en"}, pt, 0)
			if len(issues) != 1 || issues[0].Severity != tc.want {
				t.Fatalf("filesort issues=%+v, want one issue with severity %s", issues, tc.want)
			}
		})
	}
}

func TestFilesortSeverityUsesConfiguredDiagnosticPolicy(t *testing.T) {
	policy := analysis.DefaultDiagnosticPolicy()
	policy.Thresholds.LargeScanRows = 10
	policy.Thresholds.LargeSortRows = 20
	pt := planSeverityTestTable("orders", "ALL", 20)
	pt.TableAccess.UsingFilesort = true

	issues := (&SortGroupRule{}).checkFilesort(&AnalyzeContext{Language: "en", DiagnosticPolicy: policy}, pt, 0)
	if len(issues) != 1 || issues[0].Severity != analysis.SeverityError {
		t.Fatalf("filesort issues=%+v, want configured large boundary to produce Error", issues)
	}
}

func TestJoinFullScanSeverityAtLargePlanBoundary(t *testing.T) {
	for _, tc := range []struct {
		name string
		rows int64
		want analysis.Severity
	}{
		{name: "below scan boundary", rows: 999, want: analysis.SeverityInfo},
		{name: "at scan boundary", rows: 1_000, want: analysis.SeverityWarning},
		{name: "large scan without table metadata", rows: 10_000, want: analysis.SeverityWarning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pt := planSeverityTestTable("orders", "ALL", tc.rows)

			issues := (&JoinRule{}).checkJoinType(&AnalyzeContext{Language: "en"}, pt, 0)
			if len(issues) != 1 || issues[0].Severity != tc.want {
				t.Fatalf("join full scan issues=%+v, want one issue with severity %s", issues, tc.want)
			}
		})
	}
}

func TestJoinFullScanSeverityUsesConfiguredDiagnosticPolicy(t *testing.T) {
	policy := analysis.DefaultDiagnosticPolicy()
	policy.Thresholds.LargeScanRows = 10
	policy.Thresholds.LargeTableRows = 20
	ctx := joinCoordinationContext(t,
		"SELECT * FROM orders JOIN customers ON orders.id = customers.id",
		map[string]joinCoordTable{
			"orders":    {columns: []string{"id"}, rows: 20},
			"customers": {columns: []string{"id"}},
		},
		map[string]explain.ExplainTableAccess{"orders": {AccessType: "ALL", RowsExaminedPerScan: 10}},
	)
	pt := ctx.AllPhyTables[0]
	ctx.DiagnosticPolicy = policy

	issues := (&JoinRule{}).checkJoinType(ctx, pt, 0)
	if len(issues) != 1 || issues[0].Severity != analysis.SeverityError {
		t.Fatalf("join full scan issues=%+v, want configured large boundary to produce Error", issues)
	}
}

func TestDiagnosticThresholdDimensionsRemainIndependent(t *testing.T) {
	policy := analysis.DefaultDiagnosticPolicy()
	policy.Thresholds.LargeScanRows = 100
	policy.Thresholds.LargeTableRows = 20
	policy.Thresholds.LargeSortRows = 30
	ctx := &AnalyzeContext{DiagnosticPolicy: policy}

	if got := joinFullScanSeverity(ctx, 20, 0); got != analysis.SeverityInfo {
		t.Fatalf("scan-only severity=%s, want Info", got)
	}
	if got := joinFullScanSeverity(ctx, 20, 20); got != analysis.SeverityError {
		t.Fatalf("table-backed scan severity=%s, want Error", got)
	}
	if got := sortOperationSeverity(ctx, 30); got != analysis.SeverityError {
		t.Fatalf("sort severity=%s, want Error", got)
	}
}

func TestTableIndexSmallTableUsesDiagnosticPolicy(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE a = 1", []string{"a"}, nil, "ALL")
	ctx.TableInfos[tableKey("users")].Meta.Rows = 1_500
	for _, table := range ctx.AllPhyTables {
		table.TableAccess.RowsExaminedPerScan = 1_500
	}
	policy := analysis.DefaultDiagnosticPolicy()
	policy.Thresholds.LargeTableRows = 2_000
	ctx.DiagnosticPolicy = policy
	issues := issuesOfType((&TableIndexRule{}).Analyze(ctx).Issues, IssueFullTableScan)
	if len(issues) != 1 || issues[0].Severity != analysis.SeverityInfo {
		t.Fatalf("full-scan issues=%+v, want one Info issue for a policy-defined small table", issues)
	}
}

func planSeverityTestTable(name, accessType string, rows int64) *explain.VirtualTable {
	pt := explain.NewVirtualTable(parser.NewCIStr(name), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr(name)
	pt.TableAccess = &explain.ExplainTableAccess{
		TableName:           name,
		AccessType:          accessType,
		RowsExaminedPerScan: rows,
	}
	return pt
}
