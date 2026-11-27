package postgresql

import (
	"context"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestAnalyzeDDLCriticalGovernanceOfflineNoExplainOrActions(t *testing.T) {
	ctx := context.Background()
	agent, err := NewAnalysisAgent(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.connected = panicConnectedServices{}

	for _, tc := range []struct {
		sql, rule string
	}{
		{`COPY accounts FROM '/tmp/accounts.csv'`, "PG.COPY_SERVER_FILE"},
		{`COPY accounts FROM PROGRAM 'rm -rf /tmp/secret'`, "PG.COPY_PROGRAM"},
		{`VACUUM FULL accounts`, "PG.VACUUM_FULL_LOCK"},
		{`CREATE EXTENSION hstore`, "PG.CREATE_EXTENSION_TRUST_BOUNDARY"},
		{`CREATE UNLOGGED TABLE cache (id int)`, "PG.UNLOGGED_DURABILITY"},
		{`CREATE FUNCTION unsafe_fn() RETURNS integer LANGUAGE sql SECURITY DEFINER AS $$SELECT 1$$`, "PG.SECURITY_DEFINER_UNSAFE_SEARCH_PATH"},
	} {
		t.Run(tc.rule, func(t *testing.T) {
			result, err := agent.AnalyzeDDL(ctx, tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			if result.Assessment.NativePlan != nil || len(result.Assessment.Evaluations) != 0 {
				t.Fatalf("AnalyzeDDL must not EXPLAIN: %#v", result)
			}
			issue := findAnalyzeDDLIssue(result.Issues, tc.rule)
			if issue == nil || issue.Severity != analysis.SeverityCritical || issue.Type != strings.TrimPrefix(tc.rule, "PG.") || strings.TrimSpace(issue.Description.Text) == "" {
				t.Fatalf("issues=%#v", result.Issues)
			}
			for _, suggestion := range issue.Suggestions {
				if suggestion != nil && suggestion.Action != nil {
					t.Fatalf("action=%#v", suggestion)
				}
			}
			if tc.rule == "PG.COPY_PROGRAM" && (strings.Contains(issue.Description.Text, "rm -rf") || strings.Contains(issue.Description.Text, "/tmp/secret")) {
				t.Fatalf("description echoed program text: %q", issue.Description.Text)
			}
		})
	}
}

func TestAnalyzeDDLCopyStdIODoesNotFireCopyRules(t *testing.T) {
	ctx := context.Background()
	agent, err := NewAnalysisAgent(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.connected = panicConnectedServices{}
	for _, sql := range []string{`COPY accounts FROM STDIN`, `COPY accounts TO STDOUT`} {
		t.Run(sql, func(t *testing.T) {
			result, err := agent.AnalyzeDDL(ctx, sql)
			if err != nil {
				t.Fatal(err)
			}
			if findAnalyzeDDLIssue(result.Issues, "PG.COPY_SERVER_FILE") != nil || findAnalyzeDDLIssue(result.Issues, "PG.COPY_PROGRAM") != nil {
				t.Fatalf("stdio copy issues=%#v", result.Issues)
			}
			if result.Assessment.NativePlan != nil {
				t.Fatalf("AnalyzeDDL must not EXPLAIN: %#v", result.Assessment.NativePlan)
			}
		})
	}
}

func TestAnalyzeStaticDistinctOnOrderMismatch(t *testing.T) {
	ctx := context.Background()
	agent, err := NewAnalysisAgent(ctx, "", WithLanguage("zh-CN"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.connected = panicConnectedServices{}

	sql := `SELECT DISTINCT ON (account_id) account_id, created_at FROM events ORDER BY created_at`
	english, err := agent.AnalyzeStatic(ctx, sql, analysis.WithLanguage("en"))
	if err != nil {
		t.Fatal(err)
	}
	if english.Assessment.NativePlan != nil {
		t.Fatalf("AnalyzeStatic must not EXPLAIN: %#v", english.Assessment.NativePlan)
	}
	issue := findAnalyzeDDLIssue(english.Issues, "PG.DISTINCT_ON_ORDER_MISMATCH")
	if issue == nil || issue.Severity != analysis.SeverityCritical || issue.Category != "CORRECTNESS" || issue.Type != "DISTINCT_ON_ORDER_MISMATCH" || issue.Clause != "DISTINCT_ON" || issue.Source != analysis.IssueSourceAST {
		t.Fatalf("issue=%#v", issue)
	}
	for _, suggestion := range issue.Suggestions {
		if suggestion != nil && suggestion.Action != nil {
			t.Fatalf("action=%#v", suggestion)
		}
	}

	chinese, err := agent.AnalyzeStatic(ctx, sql)
	if err != nil {
		t.Fatal(err)
	}
	zhIssue := findAnalyzeDDLIssue(chinese.Issues, "PG.DISTINCT_ON_ORDER_MISMATCH")
	if zhIssue == nil || zhIssue.Description.Text == "" || zhIssue.Description.Text == issue.Description.Text {
		t.Fatalf("request/default language English=%q Chinese=%q", issue.Description.Text, zhIssue.Description.Text)
	}

	matching, err := agent.AnalyzeStatic(ctx, `SELECT DISTINCT ON (account_id) account_id, created_at FROM events ORDER BY account_id, created_at`, analysis.WithLanguage("en"))
	if err != nil {
		t.Fatal(err)
	}
	if findAnalyzeDDLIssue(matching.Issues, "PG.DISTINCT_ON_ORDER_MISMATCH") != nil {
		t.Fatalf("matching prefix must not fire: %#v", matching.Issues)
	}
}
