package cost

import (
	"strings"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pginternal "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/internal"
)

func TestCanonicalPlanComparison(t *testing.T) {
	indexPlan := &canonicalPlanNodeReport{
		Operator: "INDEX_SCAN", Relation: "public.items", Index: "idx_items_tenant",
	}
	if !plansMatch(indexPlan, &canonicalPlanNodeReport{
		Operator: "INDEX_SCAN", Relation: "public.items", Index: "idx_items_tenant",
	}) {
		t.Fatal("identical physical plans did not match")
	}
	if plansMatch(indexPlan, &canonicalPlanNodeReport{
		Operator: "SEQ_SCAN", Relation: "public.items",
	}) {
		t.Fatal("different access paths unexpectedly matched")
	}
	if !plansMatch(nil, nil) {
		t.Fatal("two absent boundary plans should match")
	}
}

func TestBuildCanonicalRealIndexMarkdownReportIncludesMismatchPlans(t *testing.T) {
	report := canonicalRealIndexReport{
		PostgreSQLVersion: "17.test", Provider: analysis.CostProviderPostgreSQLInternal,
		ModelRevision: "test-model", TotalCases: 1, NativeBaselinePlans: 1,
		Cases: []canonicalRealIndexCaseReport{{
			ID: "PG-TEST-01", NoCandidateReason: "diagnostic case has no candidate design",
			NativeBaseline: canonicalNativePlanReport{
				TotalCost: 100, Plan: &canonicalPlanNodeReport{Operator: "SEQ_SCAN", Relation: "public.items"},
			},
			ModelBaseline: canonicalModelEstimateReport{
				Status: pginternal.StatusEvaluable, Cost: 90,
				Plan: &canonicalPlanNodeReport{Operator: "INDEX_SCAN", Relation: "public.items", Index: "idx_items"},
			},
			BaselineErrorPct: float64Pointer(10), BaselinePlanMatches: false,
		}},
	}
	markdown := buildCanonicalRealIndexMarkdownReport(report)
	for _, want := range []string{
		"## 测试流程", "PG-TEST-01", "10.00%", "不一致（见明细）",
		"PG=`SEQ_SCAN[public.items]`", "internal=`INDEX_SCAN[public.items via idx_items]`",
		"不适用（未声明候选索引）", "diagnostic case has no candidate design",
	} {
		if !strings.Contains(markdown, want) {
			t.Fatalf("Markdown report does not contain %q:\n%s", want, markdown)
		}
	}
}

func TestCanonicalRealIndexSetupDisablesAutovacuumDuringCapture(t *testing.T) {
	setup := strings.Join(canonicalRealIndexSetupSQL(), "\n")
	for _, want := range []string{"autovacuum_enabled=false", "toast.autovacuum_enabled=false"} {
		if !strings.Contains(setup, want) {
			t.Fatalf("canonical real-index setup does not contain %q", want)
		}
	}
}

func float64Pointer(value float64) *float64 {
	return &value
}
