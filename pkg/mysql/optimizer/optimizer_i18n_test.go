package optimizer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisreport"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
)

func TestAnalyzeStaticUsesExplicitCatalogWithoutDependingOnDefaultCatalog(t *testing.T) {
	dir := t.TempDir()
	translationFile := filepath.Join(dir, "zh.toml")
	content := `
[OptSelectStarMessage]
other = "自定义 SELECT 星号提示"
`
	if err := os.WriteFile(translationFile, []byte(content), 0o644); err != nil {
		t.Fatalf("write translation file: %v", err)
	}

	if err := sqli18n.LoadTranslateFile(translationFile); err != nil {
		t.Fatalf("load default catalog translation file: %v", err)
	}

	result, err := NewOptimizer().AnalyzeStatic("SELECT * FROM t", "zh")
	if err != nil {
		t.Fatalf("AnalyzeStatic() error = %v", err)
	}
	if got := findIssueMessageByType(result, IssueSelectStar); got == "自定义 SELECT 星号提示" {
		t.Fatalf("AnalyzeStatic() unexpectedly used the default catalog")
	}

	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(translationFile); err != nil {
		t.Fatalf("load explicit catalog translation file: %v", err)
	}

	result, err = NewOptimizer().AnalyzeStatic("SELECT * FROM t", "zh", WithAnalyzeCatalog(catalog))
	if err != nil {
		t.Fatalf("AnalyzeStatic() with catalog error = %v", err)
	}
	if got := findIssueMessageByType(result, IssueSelectStar); got != "自定义 SELECT 星号提示" {
		t.Fatalf("AnalyzeStatic() message = %q, want custom catalog translation", got)
	}
}

func findIssueMessageByType(result *OptimizeResult, issueType IssueType) string {
	if result == nil {
		return ""
	}
	for _, issue := range result.Issues {
		if issue != nil && issue.Type == issueType {
			return issue.Message
		}
	}
	return ""
}

// Request-level Chinese language override must apply to issues, diagnostics, and shared common keys.
func TestPublicReportProjectorUsesResolvedRequestLanguage(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "common", "zh.toml")); err != nil {
		t.Fatalf("load common zh catalog: %v", err)
	}
	facts := &OptimizeResult{
		Language: "en", // Facts captured in English, request overrides to Chinese.
		Warnings: []Diagnostic{{Code: "METADATA_UNAVAILABLE", Message: "relation metadata is unavailable"}},
		Issues: []*Issue{{
			Rule:       "select_star",
			Type:       IssueType("PERFORMANCE"),
			Severity:   analysis.SeverityWarning,
			Message:    "Avoid SELECT *",
			MessageRef: NewMessageRef(OptWhatIfPlanEnumerationBudgetReached, nil),
		}},
	}
	report := BuildPublicReport(facts, analysis.AnalysisContext{Engine: analysis.EngineMySQL}, analysis.RequestOptions{Language: "zh"}, catalog)
	if report.Context.Language != "zh" {
		t.Fatalf("expected resolved language zh, got %q", report.Context.Language)
	}
	if len(report.Issues) != 1 || !strings.Contains(report.Issues[0].Title.Text, "内部计划枚举预算") {
		t.Fatalf("expected Chinese issue title using request language override, got %+v", report.Issues)
	}
	foundMetaNotice := false
	for _, lim := range report.Assessment.Limitations {
		if lim.Code == "METADATA_UNAVAILABLE" {
			foundMetaNotice = true
			if !strings.Contains(lim.Message.Text, "元数据") {
				t.Fatalf("expected Chinese METADATA_UNAVAILABLE notice, got %q", lim.Message.Text)
			}
		}
	}
	if !foundMetaNotice {
		t.Fatalf("expected METADATA_UNAVAILABLE limitation in report: %+v", report.Assessment.Limitations)
	}
	for _, id := range []string{
		"report.notice.COMBINED_EFFECT_NOT_EVALUATED",
		"report.notice.GENERATION_REASON_NOT_RECORDED",
		"report.notice.STRUCTURED_ACTION_NOT_RECORDED",
		"report.notice.MODEL_PLAN_TREE_NOT_RECORDED",
		"report.notice.CORE_REPORT_EXCEEDS_BUDGET",
		"report.notice.DETAIL_BUDGET_TRUNCATED",
		"report.notice.DATABASE_UNRESOLVED",
		"report.notice.EXPLAIN_RELATION_AMBIGUOUS",
		"report.notice.EXPLAIN_RELATION_MISSING",
		"report.rewrite.recommended",
		"report.not_evaluable",
		"report.model_comparison",
		"report.advice",
		"report.evaluation.not_evaluable_title",
	} {
		msg := analysisreport.Message(catalog, "zh", id, "FALLBACK_EN", map[string]any{"Strategy": "S1"})
		if strings.TrimSpace(msg.Text) == "" || msg.Text == "FALLBACK_EN" {
			t.Fatalf("expected Chinese translation for %q, got %q", id, msg.Text)
		}
	}
}

// Unbound native EXPLAIN access limitation is localized in Chinese and falls back to English default.
func TestPublicNativePlanLocalization(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "common", "zh.toml")); err != nil {
		t.Fatalf("load common zh catalog: %v", err)
	}

	baseline := &NativeExplainBaseline{
		EngineVersion: "8.0.36",
		Accesses: []NativeAccessSnapshot{
			{Table: "derived2", BindingStatus: "UNMAPPED"},
		},
	}

	en := publicNativePlan(catalog, "en", baseline)
	if en == nil || len(en.Summary.Limitations) != 1 {
		t.Fatalf("expected 1 English native plan limitation, got %+v", en)
	}
	if en.Summary.Limitations[0].Code != analysis.DiagnosticNotEvaluablePlan {
		t.Fatalf("limitation code = %q, want %q", en.Summary.Limitations[0].Code, analysis.DiagnosticNotEvaluablePlan)
	}
	const wantEN = "native access has no unique physical relation binding"
	if en.Summary.Limitations[0].Message != wantEN {
		t.Fatalf("English limitation = %q, want %q", en.Summary.Limitations[0].Message, wantEN)
	}

	zh := publicNativePlan(catalog, "zh", baseline)
	if zh == nil || len(zh.Summary.Limitations) != 1 {
		t.Fatalf("expected 1 Chinese native plan limitation, got %+v", zh)
	}
	const wantZH = "原生执行计划访问节点缺少唯一的物理表绑定。"
	if zh.Summary.Limitations[0].Message != wantZH {
		t.Fatalf("Chinese limitation = %q, want %q", zh.Summary.Limitations[0].Message, wantZH)
	}
}
