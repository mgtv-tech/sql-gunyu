package optimizer

import (
	"encoding/json"
	"testing"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	locale "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
)

func testCatalog(t *testing.T) *locale.Catalog {
	t.Helper()
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatalf("load PostgreSQL locale catalog: %v", err)
	}
	return catalog
}

// testCatalogWithoutTranslations returns a catalog with no loaded translation
// files, which is the degraded state a deployment would hit if locale resources
// failed to load.
func testCatalogWithoutTranslations(t *testing.T) *locale.Catalog {
	t.Helper()
	return sqli18n.NewCatalog()
}

func TestDescribePopulatesStructuredMessageAndReplacesReference(t *testing.T) {
	issue := describe(&analysis.Issue{}, testCatalog(t), "en", selectStarDescriptionMessage, nil)
	if issue.Description.Text != selectStarDescriptionMessage.Other || issue.Description.Ref.ID != selectStarDescriptionMessage.ID || issue.DescriptionRef.ID != issue.Description.Ref.ID {
		t.Fatalf("inconsistent structured description: %+v", issue.Description)
	}
	describe(issue, nil, "en", btreeIndexSummaryMessage, nil)
	if issue.Description.Ref.ID != btreeIndexSummaryMessage.ID || issue.DescriptionRef.ID != issue.Description.Ref.ID {
		t.Fatal("replacement template retained a stale reference")
	}
	if describe(nil, nil, "en", selectStarDescriptionMessage, nil) != nil {
		t.Fatal("nil issue must remain nil")
	}
}

func TestNewMessageRefPersistsIDAndEnglishDefault(t *testing.T) {
	ref := NewMessageRef(selectStarDescriptionMessage, map[string]any{"Columns": "*"})
	if ref == nil {
		t.Fatal("ref must not be nil for a declared template")
	}
	if ref.ID != selectStarDescriptionMessage.ID || ref.ID == "" {
		t.Fatalf("ref ID=%q", ref.ID)
	}
	if ref.Default != selectStarDescriptionMessage.Other || ref.Default == "" {
		t.Fatalf("ref default=%q", ref.Default)
	}
	if ref.Args["Columns"] != "*" {
		t.Fatalf("ref args=%#v", ref.Args)
	}
	if NewMessageRef(nil, nil) != nil {
		t.Fatal("a nil template must produce a nil ref")
	}
}

func TestNewMessageRefCopiesArguments(t *testing.T) {
	args := map[string]any{"Column": "id"}
	ref := NewMessageRef(selectStarDescriptionMessage, args)
	args["Column"] = "mutated"
	args["Injected"] = true
	if ref.Args["Column"] != "id" {
		t.Fatalf("caller mutation leaked into ref: %#v", ref.Args)
	}
	if _, exists := ref.Args["Injected"]; exists {
		t.Fatalf("caller-added key leaked into ref: %#v", ref.Args)
	}
	ref.Args["Column"] = "ref-mutation"
	if args["Column"] != "mutated" {
		t.Fatalf("ref mutation leaked back to caller: %#v", args)
	}
}

func TestRenderMessageFallsBackToPersistedDefault(t *testing.T) {
	catalog := testCatalog(t)
	// An unknown template ID must keep the stored default text.
	unknown := &analysis.MessageRef{ID: "PGNotARealTemplate", Default: "persisted default"}
	if got := RenderMessage(catalog, "zh-CN", unknown); got != "persisted default" {
		t.Fatalf("unknown id render=%q", got)
	}
	if got := RenderMessage(catalog, "zh-CN", nil); got != "" {
		t.Fatalf("nil ref render=%q", got)
	}
	// A known template without any translation for the requested language falls
	// back to the shipped English template rather than to an empty string.
	untranslated := &analysis.MessageRef{ID: btreeIndexSummaryMessage.ID, Default: "english default"}
	if got := RenderMessage(catalog, "de-DE", untranslated); got != btreeIndexSummaryMessage.Other {
		t.Fatalf("untranslated render=%q want %q", got, btreeIndexSummaryMessage.Other)
	}
	// A persisted default that no longer matches the shipped template text (for
	// example after a version change) is still honored when the template itself is
	// gone from this build, so a stored artifact never loses its message.
	stale := &analysis.MessageRef{ID: "PGTemplateRemovedInANewerVersion", Default: "english default"}
	if got := RenderMessage(testCatalogWithoutTranslations(t), "zh-CN", stale); got != "english default" {
		t.Fatalf("unknown template must fall back to the persisted default=%q", got)
	}
}

func TestRenderMessageSwitchesLanguage(t *testing.T) {
	catalog := testCatalog(t)
	ref := NewMessageRef(btreeIndexSummaryMessage, nil)
	english := RenderMessage(catalog, "en", ref)
	if english != btreeIndexSummaryMessage.Other {
		t.Fatalf("english render=%q", english)
	}
	chinese := RenderMessage(catalog, "zh-CN", ref)
	if chinese == "" || chinese == english {
		t.Fatalf("chinese render=%q english=%q", chinese, english)
	}
}

func TestRenderResultRerendersWithoutMutatingInput(t *testing.T) {
	catalog := testCatalog(t)
	original := &analysis.AnalyzeResult{
		Context: analysis.AnalysisContext{SQL: "SELECT * FROM accounts", Engine: analysis.EnginePostgreSQL, Language: "en"},
		Summary: analysis.AnalysisSummary{Status: analysis.AnalysisStatusComplete}, Language: "en",
		Issues: []*analysis.Issue{{
			Rule: "PG.SELECT_STAR", Source: analysis.IssueSourceAST, Category: "READABILITY", Type: "SELECT_STAR",
			Severity: analysis.SeverityWarning, Clause: "SELECT",
			Description:    analysis.Message{Text: selectStarDescriptionMessage.Other},
			DescriptionRef: NewMessageRef(selectStarDescriptionMessage, nil),
			Suggestions: []*analysis.Suggestion{{
				ID: "PG.INDEX.idx_accounts_id", Type: analysis.SuggestionIndex,
				Summary: btreeIndexSummaryMessage.Other, SummaryRef: NewMessageRef(btreeIndexSummaryMessage, nil),
				Reason: btreeIndexReasonMessage.Other, ReasonRef: NewMessageRef(btreeIndexReasonMessage, nil),
				Action: &analysis.Action{
					Type: analysis.ActionSQL, SQL: "CREATE INDEX idx_accounts_id ON accounts (id)",
					Explanation:    btreeIndexActionMessage.Other,
					ExplanationRef: NewMessageRef(btreeIndexActionMessage, nil),
				},
			}},
		}},
	}

	rendered := RenderResult(original, catalog, "zh-CN")
	if rendered == original {
		t.Fatal("RenderResult must return a copy")
	}
	if rendered.Language != "zh-CN" {
		t.Fatalf("rendered language=%q", rendered.Language)
	}
	if original.Language != "en" {
		t.Fatalf("input language mutated=%q", original.Language)
	}
	issue := rendered.Issues[0]
	if issue == original.Issues[0] {
		t.Fatal("issue must be copied")
	}
	if issue.Description.Text == selectStarDescriptionMessage.Other || issue.Description.Text == "" {
		t.Fatalf("description not re-rendered=%q", issue.Description.Text)
	}
	suggestion := issue.Suggestions[0]
	if suggestion.Summary == btreeIndexSummaryMessage.Other || suggestion.Summary == "" {
		t.Fatalf("summary not re-rendered=%q", suggestion.Summary)
	}
	if suggestion.Reason == btreeIndexReasonMessage.Other || suggestion.Reason == "" {
		t.Fatalf("reason not re-rendered=%q", suggestion.Reason)
	}
	if suggestion.Action == nil || suggestion.Action.Explanation == btreeIndexActionMessage.Other || suggestion.Action.Explanation == "" {
		t.Fatalf("action explanation not re-rendered=%#v", suggestion.Action)
	}
	if suggestion.Action.SQL != "CREATE INDEX idx_accounts_id ON accounts (id)" {
		t.Fatalf("DDL text must be preserved: %q", suggestion.Action.SQL)
	}
	// The original result must still hold the English text and its refs.
	if original.Issues[0].Description.Text != selectStarDescriptionMessage.Other {
		t.Fatalf("input description mutated=%q", original.Issues[0].Description.Text)
	}
	if original.Issues[0].Suggestions[0].Summary != btreeIndexSummaryMessage.Other {
		t.Fatalf("input suggestion mutated=%q", original.Issues[0].Suggestions[0].Summary)
	}

	// The refs must survive the JSON round trip that storage performs, so a
	// persisted artifact can be re-rendered without re-running analysis.
	payload, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	var persisted analysis.AnalyzeResult
	if err := json.Unmarshal(payload, &persisted); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	reloaded := RenderResult(&persisted, catalog, "zh-CN")
	if reloaded.Issues[0].Description.Text != issue.Description.Text {
		t.Fatalf("persisted re-render=%q want %q", reloaded.Issues[0].Description.Text, issue.Description.Text)
	}
	if reloaded.Issues[0].Suggestions[0].Reason != suggestion.Reason {
		t.Fatalf("persisted reason=%q want %q", reloaded.Issues[0].Suggestions[0].Reason, suggestion.Reason)
	}
}

func TestRenderResultKeepsTextWithoutRefs(t *testing.T) {
	catalog := testCatalog(t)
	result := &analysis.AnalyzeResult{
		Context: analysis.AnalysisContext{SQL: "SELECT 1", Engine: analysis.EnginePostgreSQL},
		Summary: analysis.AnalysisSummary{Status: analysis.AnalysisStatusComplete},
		Issues:  []*analysis.Issue{{Rule: "PG.LEGACY", Description: analysis.Message{Text: "legacy text without a ref"}}},
	}
	rendered := RenderResult(result, catalog, "zh-CN")
	if rendered.Issues[0].Description.Text != "legacy text without a ref" {
		t.Fatalf("description without ref must be preserved=%q", rendered.Issues[0].Description.Text)
	}
	if got := RenderResult(nil, catalog, "zh-CN"); got != nil {
		t.Fatalf("nil result must render to nil, got %#v", got)
	}
}

func TestRegisteredMessageIndexCoversEveryTemplate(t *testing.T) {
	ids := sortedMessageIDs()
	if len(ids) < 200 {
		t.Fatalf("registry unexpectedly small: %d ids", len(ids))
	}
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, duplicate := seen[id]; duplicate {
			t.Fatalf("duplicate template ID %q", id)
		}
		seen[id] = struct{}{}
		if messageByID[id] == nil || messageByID[id].Other == "" {
			t.Fatalf("template %q is not renderable", id)
		}
	}
	// A concrete template used by the renderer must be resolvable by ID.
	for _, message := range []*goi18n.Message{
		selectStarDescriptionMessage, btreeIndexSummaryMessage, btreeIndexReasonMessage,
		btreeIndexActionMessage, unsafeIndexSummaryMessage, indexRecommendationDescriptionMessage,
	} {
		if _, ok := messageByID[message.ID]; !ok {
			t.Fatalf("template %q is not registered in messageByID", message.ID)
		}
	}
}
