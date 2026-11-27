package optimizer_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql"
)

// TestAnalyzeStaticIssuesCarryCompleteMessageRefs asserts that every message the
// rule layer materializes is accompanied by a persisted template reference, so
// a stored result can be re-rendered without re-running analysis.
func TestAnalyzeStaticIssuesCarryCompleteMessageRefs(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)

	result, err := agent.AnalyzeStatic(context.Background(), "SELECT * FROM accounts", analysis.WithLanguage("en"))
	if err != nil {
		t.Fatal(err)
	}
	if result.Context.Language != "en" {
		t.Fatalf("result language=%q", result.Context.Language)
	}
	if len(result.Issues) == 0 {
		t.Fatal("expected at least one issue for SELECT *")
	}
	for _, issue := range result.Issues {
		if issue.Description.Text == "" {
			t.Fatalf("issue %s has an empty description", issue.Rule)
		}
		ref := &issue.Description.Ref
		if ref == nil {
			t.Fatalf("issue %s is missing DescriptionRef", issue.Rule)
		}
		if ref.ID == "" || ref.Default == "" {
			t.Fatalf("issue %s ref is incomplete: %#v", issue.Rule, ref)
		}
		for _, suggestion := range issue.Suggestions {
			if suggestion.Summary != "" && suggestion.SummaryRef == nil {
				t.Fatalf("suggestion %s is missing SummaryRef", suggestion.ID)
			}
			if suggestion.Reason != "" && suggestion.ReasonRef == nil {
				t.Fatalf("suggestion %s is missing ReasonRef", suggestion.ID)
			}
			if suggestion.Action != nil && suggestion.Action.Explanation != "" && suggestion.Action.ExplanationRef == nil {
				t.Fatalf("action of suggestion %s is missing ExplanationRef", suggestion.ID)
			}
		}
	}
}

// TestPersistedResultRerendersOffline covers the reported requirement end to
// end: a result produced in English is serialized, restored, and then switched
// to Chinese through the public agent API without re-running the analysis.
func TestPersistedResultRerendersOffline(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)

	english, err := agent.AnalyzeStatic(context.Background(), "SELECT * FROM accounts", analysis.WithLanguage("en"))
	if err != nil {
		t.Fatal(err)
	}
	pair := func(result *analysis.AnalyzeResult) (*analysis.Issue, *analysis.Issue) {
		if len(result.Issues) != 2 {
			t.Fatalf("expected independent STAR and no-WHERE: %#v", result.Issues)
		}
		var star, noWhere *analysis.Issue
		for _, issue := range result.Issues {
			switch issue.Rule {
			case "PG.SELECT_STAR":
				star = issue
			case "PG.SELECT_WITHOUT_WHERE":
				noWhere = issue
			default:
				t.Fatalf("unexpected issue: %#v", issue)
			}
		}
		if star == nil || noWhere == nil || noWhere.Source != analysis.IssueSourceAST || noWhere.Description.Ref.ID != "PGSelectWithoutWhereSyntaxDescription" {
			t.Fatalf("missing independent facts: %#v", result.Issues)
		}
		return star, noWhere
	}
	englishStar, englishNoWhere := pair(english)
	englishText := englishStar.Description.Text
	if !strings.Contains(englishNoWhere.Description.Text, "no WHERE clause") {
		t.Fatal("missing English no-WHERE semantics")
	}
	if englishText != "Avoid selecting every column when only a subset is needed." {
		t.Fatalf("unexpected English description=%q", englishText)
	}

	payload, err := json.Marshal(english)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	var persisted analysis.AnalyzeResult
	if err := json.Unmarshal(payload, &persisted); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	persistedStar, persistedNoWhere := pair(&persisted)
	if persistedStar.Description.Ref.ID == "" || persistedNoWhere.Description.Ref.ID == "" {
		t.Fatalf("DescriptionRef did not survive persistence: %#v", persistedStar)
	}

	chinese := agent.RenderResult(&persisted, "zh-CN")
	if chinese == &persisted {
		t.Fatal("RenderResult must not return the input pointer")
	}
	if chinese.Context.Language != "zh-CN" {
		t.Fatalf("rendered language=%q", chinese.Context.Language)
	}
	chineseStar, chineseNoWhere := pair(chinese)
	if !strings.Contains(chineseNoWhere.Description.Text, "没有 WHERE") || agent.RenderMessage(&persistedNoWhere.Description.Ref, "zh-CN") != chineseNoWhere.Description.Text || persistedNoWhere.Description.Text != englishNoWhere.Description.Text {
		t.Fatal("no-WHERE persisted localization or immutability changed")
	}
	if chineseStar.Description.Text != "仅需要部分列时应避免选择所有列。" {
		t.Fatalf("re-rendered description=%q", chineseStar.Description.Text)
	}
	// Re-rendering must not disturb the persisted artifact or its own language.
	if persistedStar.Description.Text != englishText || persisted.Context.Language != "en" {
		t.Fatalf("persisted result mutated: description=%q language=%q", persistedStar.Description.Text, persisted.Context.Language)
	}

	// A single persisted reference can also be rendered on its own.
	if got := agent.RenderMessage(&persistedStar.Description.Ref, "zh-CN"); got != chineseStar.Description.Text {
		t.Fatalf("RenderMessage=%q want %q", got, chineseStar.Description.Text)
	}
	if got := agent.RenderMessage(nil, "zh-CN"); got != "" {
		t.Fatalf("nil ref must render empty, got %q", got)
	}
}
