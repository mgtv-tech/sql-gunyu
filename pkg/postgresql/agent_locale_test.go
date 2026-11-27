package postgresql

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
)

func TestAgentLocaleIsolation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "zh.toml")
	if err := os.WriteFile(path, []byte("[PGSelectStarDescription]\nother = \"本次代理专用提示\"\n[MigrationPrivateMessage]\nother = \"代理专用消息\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if err := catalog.LoadTranslateFile(path); err != nil {
		t.Fatal(err)
	}
	custom, err := NewAnalysisAgent(context.Background(), "", WithLocaleCatalog(catalog), WithLanguage("zh-CN"))
	if err != nil {
		t.Fatal(err)
	}
	ordinary, err := NewAnalysisAgent(context.Background(), "", WithLanguage("zh-CN"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(custom.Close)
	t.Cleanup(ordinary.Close)
	custom.connected = panicConnectedServices{}
	ordinary.connected = panicConnectedServices{}
	if custom.catalog != catalog || ordinary.catalog == sqli18n.DefaultCatalog() {
		t.Fatal("agent catalog ownership lost")
	}
	for _, tc := range []struct {
		name       string
		agent      *AnalysisAgent
		lang, want string
	}{
		{"agent_default", custom, "", "本次代理专用提示"},
		{"request_override", custom, "en", "Avoid selecting every column when only a subset is needed."},
		{"regional_request", custom, "zh-CN", "本次代理专用提示"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report, err := tc.agent.AnalyzeStatic(context.Background(), "SELECT * FROM users", analysis.WithLanguage(tc.lang))
			if err != nil {
				t.Fatal(err)
			}
			var text string
			for _, issue := range report.Issues {
				if issue.Rule == "PG.SELECT_STAR" {
					text = issue.Description.Text
				}
			}
			if text != tc.want {
				t.Fatalf("localized=%q want=%q", text, tc.want)
			}
		})
	}
	message := &goi18n.Message{ID: "MigrationPrivateMessage", Other: "default"}
	if got := ordinary.catalog.Localize("zh", message, nil); got != "default" {
		t.Fatalf("another agent catalog contaminated: %q", got)
	}
	if got := sqli18n.DefaultCatalog().Localize("zh", message, nil); got != "default" {
		t.Fatalf("global catalog contaminated: %q", got)
	}
	if got := catalog.Localize("zh", message, nil); got != "代理专用消息" {
		t.Fatalf("file translation lost: %q", got)
	}
}

func TestAgentIndependentTitleAndDescription(t *testing.T) {
	path := filepath.Join(t.TempDir(), "zh.toml")
	if err := os.WriteFile(path, []byte("[PGSelectStarTitle]\nother = \"独立标题\"\n[PGSelectStarDescription]\nother = \"独立详细说明\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if err := catalog.LoadTranslateFile(path); err != nil {
		t.Fatal(err)
	}
	a, err := NewAnalysisAgent(context.Background(), "", WithLocaleCatalog(catalog), WithLanguage("zh"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	r, err := a.AnalyzeStatic(context.Background(), "SELECT * FROM users")
	if err != nil {
		t.Fatal(err)
	}
	var issue *analysis.Issue
	for _, i := range r.Issues {
		if i.Rule == "PG.SELECT_STAR" {
			issue = i
		}
	}
	if issue == nil || issue.Title.Text != "独立标题" || issue.Description.Text != "独立详细说明" || issue.Title.Ref.ID != "PGSelectStarTitle" || issue.Description.Ref.ID != "PGSelectStarDescription" {
		t.Fatalf("independent messages=%+v", issue)
	}
	english := a.RenderResult(r, "en")
	for _, i := range english.Issues {
		if i.Rule == "PG.SELECT_STAR" && (i.Title.Text != "SELECT * requests every column." || i.Description.Text != "Avoid selecting every column when only a subset is needed.") {
			t.Fatalf("English messages=%+v", i)
		}
	}
	if issue.Title.Text != "独立标题" || issue.Description.Text != "独立详细说明" {
		t.Fatal("render mutated original report")
	}
	if err := r.ValidateResult(); err != nil {
		t.Fatal(err)
	}
}

func TestAgentBuiltinTranslations(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ id, fallback, fragment string }{
		{"SQLNoSchema", "No schema specified", "没有指定schema"},
		{"PGSelectStarDescription", "Avoid selecting every column when only a subset is needed.", "避免"},
		{"PGWhereColumnWithoutIndexDescription", "Predicate has no usable index", "索引"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			message := &goi18n.Message{ID: tc.id, Other: tc.fallback}
			for _, lang := range []string{"zh", "zh-CN"} {
				if got := catalog.Localize(lang, message, nil); !strings.Contains(got, tc.fragment) || got == tc.fallback {
					t.Fatalf("%s translation=%q", lang, got)
				}
			}
			if got := catalog.Localize("en", message, nil); got != tc.fallback {
				t.Fatalf("English fallback=%q", got)
			}
		})
	}
}

func TestAgentLanguageFallback(t *testing.T) {
	for _, tc := range []struct{ agent, request, want string }{
		{"", "", "en"}, {"zh", "", "zh"}, {"zh", "en", "en"}, {"en", "zh-CN", "zh-CN"},
	} {
		t.Run(tc.agent+"/"+tc.request, func(t *testing.T) {
			agent, err := NewAnalysisAgent(context.Background(), "", WithLanguage(tc.agent))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(agent.Close)
			if got := agent.requestLanguage(analysis.RequestOptions{Language: tc.request}); got != tc.want {
				t.Fatalf("language=%q want=%q", got, tc.want)
			}
		})
	}
	if got := (*AnalysisAgent)(nil).requestLanguage(analysis.RequestOptions{}); got != "en" {
		t.Fatalf("nil agent fallback=%q", got)
	}
}

func TestOfflineLanguagePrecedence(t *testing.T) {
	for _, tc := range []struct {
		name, agentLanguage, requestLanguage, fragment string
	}{
		{"default_english", "en", "", "Avoid selecting"},
		{"default_chinese", "zh", "", "避免"},
		{"request_chinese", "en", "zh", "避免"},
		{"request_english", "zh", "en", "Avoid selecting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent, err := NewAnalysisAgent(context.Background(), "", WithLanguage(tc.agentLanguage))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(agent.Close)
			agent.connected = panicConnectedServices{}
			var options []analysis.RequestOption
			if tc.requestLanguage != "" {
				options = append(options, analysis.WithLanguage(tc.requestLanguage))
			}
			report, err := agent.AnalyzeStatic(context.Background(), "SELECT * FROM users", options...)
			if err != nil {
				t.Fatal(err)
			}
			star := migrationIssueByRule(report, "PG.SELECT_STAR")
			if len(report.Issues) != 2 || migrationIssueByRule(report, "PG.SELECT_WITHOUT_WHERE") == nil || star == nil || star.Code != "SELECT_STAR" || !strings.Contains(star.Description.Text, tc.fragment) {
				t.Fatalf("language precedence=%+v", report.Issues)
			}
			if report.Assessment.NativePlan != nil || len(report.Assessment.Evaluations) != 0 || agent.store != nil {
				t.Fatal("language selection required connected evidence")
			}
		})
	}
}

func TestChineseOptimizerMessageFamilies(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, fallback, fragment string
		args                   map[string]any
	}{
		{"PGExplicitSortDescription", "The PostgreSQL plan sorts approximately {{.Rows}} rows explicitly.", "显式排序约 123 行", map[string]any{"Rows": 123}},
		{"PGJoinColumnWithoutIndexDescription", "Join has no usable index", "没有以该键为完整前缀的可用 B-tree", map[string]any{"Table": "orders", "Column": "user_id", "Work": 123}},
		{"PGBtreeIndexSummary", "Consider a structured PostgreSQL B-tree index.", "可考虑结构化的 PostgreSQL B-tree 索引", nil},
		{"PGWhereColumnWithoutIndexDescription", "Predicate has no usable index", "WHERE 列 user_id 没有", map[string]any{"Column": "user_id"}},
	} {
		t.Run(tc.id, func(t *testing.T) {
			for _, language := range []string{"zh", "zh-CN"} {
				got := catalog.Localize(language, &goi18n.Message{ID: tc.id, Other: tc.fallback}, tc.args)
				if !strings.Contains(got, tc.fragment) || strings.Contains(got, "{{") || strings.Contains(got, "<no value>") || got == tc.fallback {
					t.Fatalf("%s translated message=%q", language, got)
				}
			}
		})
	}
}

func TestProjectionLanguages(t *testing.T) {
	for _, tc := range []struct {
		name, agentLanguage, requestLanguage string
		wantChinese                          bool
	}{{"default", "", "", false}, {"english", "en", "", false}, {"chinese", "zh-CN", "", true}, {"request-override", "zh-CN", "en", false}, {"fallback", "", "zz-unknown", false}} {
		t.Run(tc.name, func(t *testing.T) {
			agent, err := NewAnalysisAgent(context.Background(), "", WithLanguage(tc.agentLanguage))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(agent.Close)
			var options []analysis.RequestOption
			if tc.requestLanguage != "" {
				options = append(options, analysis.WithLanguage(tc.requestLanguage))
			}
			report, err := agent.AnalyzeStatic(context.Background(), `SELECT * FROM users WHERE id=1`, options...)
			if err != nil {
				t.Fatal(err)
			}
			if len(report.Issues) != 1 || report.Issues[0].Rule != "PG.SELECT_STAR" {
				t.Fatalf("issues=%+v", report.Issues)
			}
			message := report.Issues[0].Description.Text
			if tc.wantChinese {
				if !strings.Contains(message, "列") {
					t.Fatalf("Chinese message=%q", message)
				}
			} else if message != "Avoid selecting every column when only a subset is needed." {
				t.Fatalf("English fallback/override=%q", message)
			}
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
