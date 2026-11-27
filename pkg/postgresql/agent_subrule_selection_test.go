package postgresql

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestAgentDisabledSubrulePreservesFindingWithoutRecommendation(t *testing.T) {
	for _, disabled := range []string{"", "PG.SELECT_STAR.EXPLICIT_COLUMNS", "PG.SELECT_STAR"} {
		config := DefaultAgentConfig()
		if disabled != "" {
			config.RulePolicy.DisabledRules[disabled] = true
		}
		agent, err := NewAnalysisAgent(context.Background(), "", WithAgentConfig(config))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(agent.Close)
		for _, selection := range [][]string{nil, {"PG.SELECT_STAR"}, {"PG.SELECT_STAR.EXPLICIT_COLUMNS"}} {
			result, err := agent.AnalyzeStatic(context.Background(), "SELECT * FROM users", func(request *analysis.RequestOptions) { request.RuleNames = selection })
			if err != nil {
				t.Fatal(err)
			}
			withoutWhere := 0
			for _, issue := range result.Issues {
				if issue.Rule == "PG.SELECT_WITHOUT_WHERE" {
					withoutWhere++
				}
			}
			wantOther := 0
			if selection == nil {
				wantOther = 1
			}
			if withoutWhere != wantOther {
				t.Fatal("independent no-WHERE selection changed")
			}
			if disabled == "PG.SELECT_STAR" {
				if len(result.Issues) != wantOther || len(result.Recommendations) != 0 {
					t.Fatalf("disabled parent emitted public findings: %+v", result)
				}
				continue
			}
			star := migrationIssueByRule(result, "PG.SELECT_STAR")
			if len(result.Issues) != 1+wantOther || star == nil || star.ID == "" || star.Location == nil {
				t.Fatalf("public Issue lost verified evidence: %+v", result.Issues)
			}
			want := 1
			if disabled != "" {
				want = 0
			}
			if len(star.Suggestions) != want || len(result.Recommendations) != want {
				t.Fatalf("disabled=%q selection=%v suggestions=%d recommendations=%d want=%d", disabled, selection, len(star.Suggestions), len(result.Recommendations), want)
			}
			if err := result.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
		}
	}
}
