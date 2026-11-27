package postgresql

import (
	"context"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestNotInNullabilityAgentLanguages(t *testing.T) {
	ctx := context.Background()
	english, err := NewAnalysisAgent(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(english.Close)
	chinese, err := NewAnalysisAgent(ctx, "", WithLanguage("zh"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(chinese.Close)
	for _, query := range []string{
		`SELECT id FROM public.accounts WHERE id NOT IN (SELECT id FROM public.owners)`,
		`SELECT id FROM public.accounts WHERE (id, other_id) NOT IN (SELECT id, other_id FROM public.owners)`,
	} {
		for _, tc := range []struct {
			name    string
			agent   *AnalysisAgent
			opts    []analysis.RequestOption
			chinese bool
		}{
			{"default English", english, nil, false}, {"agent Chinese", chinese, nil, true},
			{"request Chinese", english, []analysis.RequestOption{analysis.WithLanguage("zh")}, true},
			{"request English", chinese, []analysis.RequestOption{analysis.WithLanguage("en")}, false},
		} {
			t.Run(tc.name+query, func(t *testing.T) {
				result, err := tc.agent.AnalyzeStatic(ctx, query, tc.opts...)
				if err != nil {
					t.Fatal(err)
				}
				count := 0
				for _, issue := range result.Issues {
					if issue.Rule != "PG.NOT_IN_SUBQUERY_NULL_SEMANTICS" {
						continue
					}
					count++
					wantColumn := "id"
					if strings.Contains(query, "(id, other_id)") {
						wantColumn = ""
					}
					if issue.Column != wantColumn {
						t.Fatalf("column=%q want=%q", issue.Column, wantColumn)
					}
					if issue.Source != analysis.IssueSourceAST || issue.Category != "CORRECTNESS" || issue.Type != "NOT_IN_SUBQUERY_NULL_SEMANTICS" || issue.Severity != analysis.SeverityWarning || issue.Clause != "WHERE" || issue.Schema != "public" || issue.Table != "accounts" || issue.Location == nil {
						t.Fatalf("fields=%#v", issue)
					}
					if len(issue.Suggestions) != 1 || issue.Suggestions[0].Action != nil {
						t.Fatalf("unsafe action=%#v", issue)
					}
					if tc.chinese {
						if !strings.Contains(issue.Description.Text, "子查询") || !strings.Contains(issue.Suggestions[0].Summary, "三值逻辑") || !strings.Contains(issue.Suggestions[0].Reason, "不能无条件替换") {
							t.Fatalf("Chinese not selected=%#v", issue)
						}
					} else if !strings.Contains(issue.Description.Text, "NULL-sensitive") || !strings.Contains(issue.Suggestions[0].Summary, "three-valued logic") || !strings.Contains(issue.Suggestions[0].Reason, "not an unconditional replacement") {
						t.Fatalf("English not selected=%#v", issue)
					}
				}
				if count != 1 {
					t.Fatalf("rule count=%d", count)
				}
			})
		}
	}
}
