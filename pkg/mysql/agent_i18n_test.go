package mysql

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer"
	"github.com/nicksnyder/go-i18n/v2/i18n"
)

func TestBuildLocaleCatalogUsesAgentScopedTranslations(t *testing.T) {
	t.Helper()

	dir := t.TempDir()
	translationFile := filepath.Join(dir, "zh.toml")
	content := `
[CustomAgentMessage]
other = "Agent scoped translation"
`
	if err := os.WriteFile(translationFile, []byte(content), 0o644); err != nil {
		t.Fatalf("write translation file: %v", err)
	}

	catalog, err := buildLocaleCatalog(&agentOptions{
		translationFiles: []string{translationFile},
	})
	if err != nil {
		t.Fatalf("build locale catalog: %v", err)
	}

	msg := &i18n.Message{ID: "CustomAgentMessage", Other: "Default message"}
	got := catalog.Localize("zh", msg, nil)
	if got != "Agent scoped translation" {
		t.Fatalf("unexpected localized message: %q", got)
	}

	defaultGot := sqli18n.DefaultCatalog().Localize("zh", msg, nil)
	if defaultGot != "Default message" {
		t.Fatalf("default catalog should remain isolated, got %q", defaultGot)
	}
}

func TestBuildLocaleCatalogPrefersExplicitCatalog(t *testing.T) {
	customCatalog := sqli18n.NewCatalog()

	catalog, err := buildLocaleCatalog(&agentOptions{
		localeCatalog:    customCatalog,
		translationFiles: []string{"ignored.zh.toml"},
	})
	if err != nil {
		t.Fatalf("build locale catalog with explicit catalog: %v", err)
	}
	if catalog != customCatalog {
		t.Fatalf("expected explicit catalog to be returned")
	}
}

func TestBuildLocaleCatalogDefaultIsAgentScopedWithBuiltins(t *testing.T) {
	catalog, err := buildLocaleCatalog(nil)
	if err != nil {
		t.Fatalf("build default locale catalog: %v", err)
	}
	if catalog == sqli18n.DefaultCatalog() {
		t.Fatalf("expected agent-scoped catalog instead of shared default catalog")
	}

	commonMsg := &i18n.Message{ID: "SQLNoSchema", Other: "No schema specified"}
	if got := catalog.Localize("zh", commonMsg, nil); got != "没有指定schema" {
		t.Fatalf("unexpected common translation: %q", got)
	}

	mysqlMsg := &i18n.Message{ID: "SQLExplainAccessTypeAll", Other: "Worst case scenario, full table scan from start to end."}
	if got := catalog.Localize("zh", mysqlMsg, nil); got != "最坏的情况，从头到尾全表扫描。" {
		t.Fatalf("unexpected mysql translation: %q", got)
	}
}

func TestBuildLocaleCatalogLoadsSplitBuiltins(t *testing.T) {
	catalog, err := buildLocaleCatalog(&agentOptions{
		translationFiles: []string{
			filepath.Join("..", "..", "locales", "common", "zh.toml"),
			filepath.Join("..", "..", "locales", "mysql", "zh.toml"),
		},
	})
	if err != nil {
		t.Fatalf("build locale catalog from split builtins: %v", err)
	}

	commonMsg := &i18n.Message{ID: "SQLNoSchema", Other: "No schema specified"}
	if got := catalog.Localize("zh", commonMsg, nil); got != "没有指定schema" {
		t.Fatalf("unexpected common translation: %q", got)
	}

	mysqlMsg := &i18n.Message{ID: "SQLExplainAccessTypeAll", Other: "Worst case scenario, full table scan from start to end."}
	if got := catalog.Localize("zh", mysqlMsg, nil); got != "最坏的情况，从头到尾全表扫描。" {
		t.Fatalf("unexpected mysql translation: %q", got)
	}
}

func TestResolveLanguagePrefersRequestLanguage(t *testing.T) {
	agent := &Agent{opts: &agentOptions{language: "en"}}

	got := agent.resolveLanguage(WithRequestLanguage("zh"))
	if got != "zh" {
		t.Fatalf("expected request language zh, got %q", got)
	}
}

func TestResolveLanguageFallsBackToDefaultAndEnglish(t *testing.T) {
	agent := &Agent{opts: &agentOptions{language: "en"}}
	if got := agent.resolveLanguage(); got != "en" {
		t.Fatalf("expected agent default language en, got %q", got)
	}

	agent = &Agent{}
	if got := agent.resolveLanguage(); got != "en" {
		t.Fatalf("expected english fallback, got %q", got)
	}
}

func TestWithLanguageAliasIsBackwardCompatible(t *testing.T) {
	opts := defaultOptions()
	WithLanguage("zh")(opts)

	agent := &Agent{opts: opts}
	if got := agent.resolveLanguage(); got != "zh" {
		t.Fatalf("expected default language zh via WithLanguage alias, got %q", got)
	}
}

func TestAgentAnalyzeASTUsesAgentCatalogAndRequestLanguage(t *testing.T) {
	dir := t.TempDir()
	translationFile := filepath.Join(dir, "zh.toml")
	content := `
[OptSelectStarMessage]
other = "Agent AST 自定义提示"
`
	if err := os.WriteFile(translationFile, []byte(content), 0o644); err != nil {
		t.Fatalf("write translation file: %v", err)
	}

	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(translationFile); err != nil {
		t.Fatalf("load translation file: %v", err)
	}

	agent := &Agent{
		opts:      &agentOptions{language: "en"},
		optimizer: optimizer.NewOptimizer(),
		catalog:   catalog,
	}

	result, err := agent.AnalyzeAST(context.Background(), "SELECT * FROM t", WithRequestLanguage("zh"))
	if err != nil {
		t.Fatalf("AnalyzeAST() error = %v", err)
	}

	msg := ""
	for _, issue := range result.Issues {
		if issue != nil && issue.Type == optimizer.IssueSelectStar {
			msg = issue.Message
			break
		}
	}
	if msg != "Agent AST 自定义提示" {
		t.Fatalf("AnalyzeAST() message = %q, want custom translation", msg)
	}
}
