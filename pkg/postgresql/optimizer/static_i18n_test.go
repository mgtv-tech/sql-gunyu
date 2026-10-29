package optimizer_test

import (
	"context"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql"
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
	if len(english.Issues) != 1 {
		t.Fatalf("issues=%#v", english.Issues)
	}
	issue := english.Issues[0]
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
	if len(chinese.Issues) != 1 || chinese.Issues[0].Description.Text != "仅需要部分列时应避免选择所有列。" {
		t.Fatalf("Chinese request/default override=%#v", chinese.Issues)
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
