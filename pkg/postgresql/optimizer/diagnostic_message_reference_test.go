package optimizer

import (
	"encoding/json"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"strings"
	"testing"
)

func TestMetadataIssueMessageReferences(t *testing.T) {
	for _, tc := range []struct {
		sql  string
		rule Rule
	}{
		{"SELECT * FROM users WHERE id=created_at", predicateTypeMismatchRule{}},
		{"INSERT INTO users(id,name) VALUES(1,'alice')", identityColumnExplicitValueRule{}},
	} {
		t.Run(tc.rule.Name(), func(t *testing.T) {
			ctx := migrationDynamicContext(t, tc.sql)
			issues := NewRegistry(tc.rule).Analyze(ctx)
			if len(issues) != 1 {
				t.Fatalf("issues=%+v", issues)
			}
			issue := issues[0]
			if issue.Description.Ref.ID == "" || issue.Description.Ref.Default == "" || issue.DescriptionRef == nil {
				t.Fatal("missing persisted reference")
			}
			payload, err := json.Marshal(&analysis.AnalyzeResult{Issues: issues})
			if err != nil {
				t.Fatal(err)
			}
			var restored analysis.AnalyzeResult
			if err := json.Unmarshal(payload, &restored); err != nil {
				t.Fatal(err)
			}
			chinese := RenderResult(&restored, ctx.Catalog, "zh-CN")
			got := chinese.Issues[0]
			if got.Description.Text == issue.Description.Text || got.Rule != issue.Rule || got.Column != issue.Column || got.Schema != issue.Schema || got.Table != issue.Table {
				t.Fatal("relocalization changed identity or failed translation")
			}
		})
	}
}

func TestIndexStrategyDoesNotClaimPlanProof(t *testing.T) {
	input := matrixInput()
	input.EqualityColumns = []string{"tenant_id"}
	input.OrderColumns = []IndexColumn{{Name: "created_at", Direction: DirectionAsc, Nulls: NullsLast}}
	candidates := GenerateIndexCandidates(input)
	if len(candidates) != 1 || !candidates[0].Safe || len(candidates[0].Design.Keys) < 1 {
		t.Fatalf("candidates=%+v", candidates)
	}
	for _, language := range []string{"en", "zh-CN"} {
		candidate := candidates[0]
		candidate.SuggestionLanguage(testCatalog(t), language)
		text := strings.ToLower(candidate.Suggestion.Reason + " " + candidate.Suggestion.Summary)
		for _, unsupported := range []string{"eliminates filesort", "filtered via icp", "eliminates sort", "消除排序", "保证使用"} {
			if strings.Contains(text, unsupported) {
				t.Fatalf("strategy promoted to proof: %s", text)
			}
		}
	}
}
