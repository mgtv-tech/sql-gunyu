package optimizer

import (
	"os"
	"path/filepath"
	"testing"

	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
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
