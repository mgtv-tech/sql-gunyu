package optimizer_test

import (
	"context"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql"
)

func TestStaticRulesSemanticFieldsMessagesAndLanguageOverride(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "", postgresql.WithLanguage("zh-CN"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)

	english, err := agent.AnalyzeStatic(
		context.Background(),
		"SELECT * FROM accounts",
		analysis.WithLanguage("en"),
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(english.Issues) != 2 {
		t.Fatalf("issues=%#v", english.Issues)
	}
	var issue *analysis.Issue
	seen := map[string]int{}
	for _, candidate := range english.Issues {
		seen[candidate.Rule]++
		if candidate.Rule == "PG.SELECT_STAR" {
			issue = candidate
			continue
		}
		if candidate.Rule != "PG.SELECT_WITHOUT_WHERE" || candidate.Source != analysis.IssueSourceAST || candidate.Severity != analysis.SeverityWarning || candidate.Description.Ref.ID != "PGSelectWithoutWhereSyntaxDescription" || !strings.Contains(candidate.Description.Text, "no WHERE clause") {
			t.Fatalf("independent no-WHERE fact=%#v", candidate)
		}
	}
	if issue == nil || seen["PG.SELECT_STAR"] != 1 || seen["PG.SELECT_WITHOUT_WHERE"] != 1 {
		t.Fatal("SELECT_STAR disappeared")
	}
	if issue.Rule != "PG.SELECT_STAR" || issue.Source != analysis.IssueSourceAST || issue.Category != "READABILITY" || issue.Type != "SELECT_STAR" || issue.Severity != analysis.SeverityNotice || issue.Clause != "SELECT" {
		t.Fatalf("semantic fields=%#v", issue)
	}
	if issue.Location == nil || issue.Location.StartOffset != 7 || issue.Location.EndOffset != 8 || issue.Location.Line != 1 || issue.Location.Column != 8 {
		t.Fatalf("location=%#v", issue.Location)
	}
	if issue.Description.Text != "Avoid selecting every column when only a subset is needed." {
		t.Fatalf("English description=%q", issue.Description.Text)
	}

	chinese, err := agent.AnalyzeStatic(context.Background(), "SELECT * FROM accounts")
	if err != nil {
		t.Fatal(err)
	}
	if len(chinese.Issues) != 2 {
		t.Fatalf("Chinese request/default override=%#v", chinese.Issues)
	}
	seen = map[string]int{}
	for _, candidate := range chinese.Issues {
		seen[candidate.Rule]++
		switch candidate.Rule {
		case "PG.SELECT_STAR":
			if candidate.Description.Text != "仅需要部分列时应避免选择所有列。" {
				t.Fatalf("Chinese STAR=%#v", candidate)
			}
		case "PG.SELECT_WITHOUT_WHERE":
			if candidate.Description.Ref.ID != "PGSelectWithoutWhereSyntaxDescription" || !strings.Contains(candidate.Description.Text, "没有 WHERE") {
				t.Fatalf("Chinese no-WHERE=%#v", candidate)
			}
		default:
			t.Fatalf("unexpected finding=%#v", candidate)
		}
	}
	if seen["PG.SELECT_STAR"] != 1 || seen["PG.SELECT_WITHOUT_WHERE"] != 1 {
		t.Fatalf("Chinese independent rules=%v", seen)
	}
}

func TestStaticDMLWithoutWherePositiveNegativeAndBoundary(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name     string
		sql      string
		wantRule string
	}{
		{name: "update positive", sql: "UPDATE accounts SET active = false", wantRule: "PG.DML_WITHOUT_WHERE"},
		{name: "delete positive", sql: "DELETE FROM accounts", wantRule: "PG.DML_WITHOUT_WHERE"},
		{name: "update negative", sql: "UPDATE accounts SET active = false WHERE id = 1"},
		{name: "delete negative", sql: "DELETE FROM accounts WHERE id = 1"},
		{name: "insert boundary", sql: "INSERT INTO accounts(id) VALUES (1)"},
		{name: "merge boundary", sql: "MERGE INTO accounts a USING staging s ON a.id = s.id WHEN MATCHED THEN DELETE"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, analyzeErr := agent.AnalyzeStatic(context.Background(), tt.sql)
			if analyzeErr != nil {
				t.Fatal(analyzeErr)
			}
			found := false
			for _, issue := range result.Issues {
				if issue.Rule == "PG.DML_WITHOUT_WHERE" {
					found = true
					if issue.Source != analysis.IssueSourceAST || issue.Category != "SAFETY" || issue.Type != "DML_WITHOUT_WHERE" || issue.Severity != analysis.SeverityCritical || issue.Clause != "WHERE" {
						t.Fatalf("semantic fields=%#v", issue)
					}
				}
			}
			if found != (tt.wantRule != "") {
				t.Fatalf("found=%v issues=%#v", found, result.Issues)
			}
		})
	}
}

func TestStaticDMLMessagesRespectRequestLanguage(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	english, err := agent.AnalyzeStatic(context.Background(), "DELETE FROM accounts")
	if err != nil {
		t.Fatal(err)
	}
	chinese, err := agent.AnalyzeStatic(context.Background(), "DELETE FROM accounts", analysis.WithLanguage("zh"))
	if err != nil {
		t.Fatal(err)
	}
	if len(english.Issues) != 1 || english.Issues[0].Description.Text != "UPDATE or DELETE without WHERE affects every visible target row and may hold broad row locks." || english.Issues[0].Suggestions[0].Reason != "The SQL text does not prove a safe target-row scope." {
		t.Fatalf("English DML messages=%#v", english.Issues)
	}
	if len(chinese.Issues) != 1 || chinese.Issues[0].Description.Text != "不带 WHERE 的 UPDATE 或 DELETE 会影响所有可见目标行，并可能持有大范围行锁。" || chinese.Issues[0].Suggestions[0].Reason != "SQL 文本无法证明安全的目标行范围。" {
		t.Fatalf("Chinese DML messages=%#v", chinese.Issues)
	}
}
