package mysql

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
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

func TestBuildLocaleCatalogChineseOptimizerTranslations(t *testing.T) {
	catalog, err := buildLocaleCatalog(nil)
	if err != nil {
		t.Fatalf("build default locale catalog: %v", err)
	}

	tests := []struct {
		name    string
		msg     *i18n.Message
		data    map[string]any
		want    string
		notWant string
	}{
		{
			name:    "filesort",
			msg:     optimizer.OptFilesortMessage,
			data:    map[string]any{"Table": "orders", "Rows": 123},
			want:    "触发 filesort",
			notWant: "triggered filesort",
		},
		{
			name:    "missing index",
			msg:     optimizer.OptMissingIndexMessage,
			data:    map[string]any{"Table": "orders"},
			want:    "缺少可用的索引查找路径",
			notWant: "usable index search path",
		},
		{
			name:    "create index suggestion",
			msg:     optimizer.OptSugCreateIndexMessage,
			want:    "创建索引",
			notWant: "Create index",
		},
		{
			name:    "where index check",
			msg:     optimizer.OptWhereCheckHasIndexMessage,
			data:    map[string]any{"Table": "orders", "Columns": "user_id"},
			want:    "未命中任何索引",
			notWant: "do not hit any index",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := catalog.Localize("zh", tt.msg, tt.data)
			if !strings.Contains(got, tt.want) {
				t.Fatalf("localized message = %q, want it to contain %q", got, tt.want)
			}
			if strings.Contains(got, tt.notWant) {
				t.Fatalf("localized message = %q, should not contain English fallback %q", got, tt.notWant)
			}
		})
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

func TestAgentAnalyzeStaticUsesAgentCatalogAndRequestLanguage(t *testing.T) {
	dir := t.TempDir()
	translationFile := filepath.Join(dir, "zh.toml")
	content := `
[OptSelectStarMessage]
other = "Custom agent title"
[OptSelectStarDetail]
other = "Custom agent detail"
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

	result, err := agent.AnalyzeStatic(context.Background(), "SELECT * FROM t", WithRequestLanguage("zh"))
	if err != nil {
		t.Fatalf("AnalyzeStatic() error = %v", err)
	}

	title, detail := "", ""
	for _, issue := range result.Issues {
		if issue != nil && issue.Code == string(optimizer.IssueSelectStar) {
			title = issue.Title.Text
			detail = issue.Description.Text
			break
		}
	}
	if title != "Custom agent title" {
		t.Fatalf("AnalyzeStatic() title = %q, want custom title translation", title)
	}
	if detail != "Custom agent detail" {
		t.Fatalf("AnalyzeStatic() detail = %q, want custom detail translation", detail)
	}
}

func TestAgentAnalyzeStaticLanguageSelectionIsOffline(t *testing.T) {
	catalog, err := buildLocaleCatalog(nil)
	if err != nil {
		t.Fatalf("build locale catalog: %v", err)
	}

	tests := []struct {
		name            string
		defaultLanguage string
		requestLanguage string
		wantText        string
	}{
		{name: "default English", defaultLanguage: "en", wantText: "SELECT *"},
		{name: "default Chinese", defaultLanguage: "zh", wantText: "避免"},
		{name: "request overrides English", defaultLanguage: "en", requestLanguage: "zh", wantText: "避免"},
		{name: "request overrides Chinese", defaultLanguage: "zh", requestLanguage: "en", wantText: "SELECT *"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			agent := &Agent{
				opts:      &agentOptions{language: test.defaultLanguage},
				optimizer: optimizer.NewOptimizer(),
				catalog:   catalog,
			}
			var options []RequestOption
			if test.requestLanguage != "" {
				options = append(options, WithRequestLanguage(test.requestLanguage))
			}
			result, err := agent.AnalyzeStatic(context.Background(), "SELECT * FROM users", options...)
			if err != nil {
				t.Fatalf("AnalyzeStatic: %v", err)
			}
			message := ""
			for _, issue := range result.Issues {
				if issue != nil && issue.Code == string(optimizer.IssueSelectStar) {
					message = issue.Message
					break
				}
			}
			if !strings.Contains(message, test.wantText) {
				t.Fatalf("SELECT_STAR message=%q, want text %q", message, test.wantText)
			}
			if result.Assessment.NativePlan != nil || len(result.Assessment.Evaluations) != 0 {
				t.Fatalf("static analysis unexpectedly returned connected evidence: %#v", result)
			}
		})
	}
}

func TestPublicExplainDiagnosticLocalization(t *testing.T) {
	// Traditional EXPLAIN limitation message respects default English,
	// Chinese catalog, and request-level language selection.
	agent, err := NewAgent(context.Background(), "", WithDefaultLanguage("en"))
	if err != nil {
		t.Fatalf("NewAgent failed: %v", err)
	}
	defer agent.Close()

	facts := &sqlExplainFacts{sql: "SELECT 1", database: "app"}

	en := agent.publicExplain(facts, "en")
	if en.NativeExplain == nil || len(en.NativeExplain.Limitations) != 1 {
		t.Fatalf("expected 1 English limitation, got %+v", en.NativeExplain)
	}
	const wantEN = "Traditional EXPLAIN does not record a whole-query native cost or verified physical bindings."
	if got := en.NativeExplain.Limitations[0].Message; got != wantEN {
		t.Fatalf("English limitation = %q, want %q", got, wantEN)
	}

	zh := agent.publicExplain(facts, "zh")
	if zh.NativeExplain == nil || len(zh.NativeExplain.Limitations) != 1 {
		t.Fatalf("expected 1 Chinese limitation, got %+v", zh.NativeExplain)
	}
	const wantZH = "传统 EXPLAIN 未记录整条查询的原生代价或经验证的物理表绑定。"
	if got := zh.NativeExplain.Limitations[0].Message; got != wantZH {
		t.Fatalf("Chinese limitation = %q, want %q", got, wantZH)
	}
}
