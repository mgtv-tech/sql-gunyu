package postgresql

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestAnalyzeDDLBatchOfflineCriticalRules(t *testing.T) {
	ctx := context.Background()
	agent, err := NewAnalysisAgent(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)

	result, err := agent.AnalyzeDDLBatch(ctx, "BEGIN;\nCREATE INDEX CONCURRENTLY idx ON accounts (id);\n", analysis.WithLanguage("en"))
	if err != nil {
		t.Fatal(err)
	}
	if findAnalyzeDDLIssue(result.Issues, "PG.CONCURRENT_INDEX_IN_TRANSACTION") == nil || findAnalyzeDDLIssue(result.Issues, "PG.TRANSACTION_LEFT_OPEN") == nil {
		t.Fatalf("issues=%#v", result.Issues)
	}
	if result.Assessment.NativePlan != nil {
		t.Fatalf("batch path must not EXPLAIN: %#v", result.Assessment.NativePlan)
	}
	for _, issue := range result.Issues {
		for _, suggestion := range issue.Suggestions {
			if suggestion != nil && suggestion.Action != nil {
				t.Fatalf("action=%#v", suggestion)
			}
		}
	}

	closed, err := agent.AnalyzeDDLBatch(ctx, "BEGIN;\nCOMMIT;\nCREATE INDEX CONCURRENTLY idx ON accounts (id);")
	if err != nil {
		t.Fatal(err)
	}
	if findAnalyzeDDLIssue(closed.Issues, "PG.CONCURRENT_INDEX_IN_TRANSACTION") != nil || findAnalyzeDDLIssue(closed.Issues, "PG.TRANSACTION_LEFT_OPEN") != nil {
		t.Fatalf("closed batch=%#v", closed.Issues)
	}
}

func TestAnalyzeDDLStillRejectsMultipleStatements(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	_, err = agent.AnalyzeDDL(context.Background(), "BEGIN; COMMIT;")
	if err == nil {
		t.Fatal("AnalyzeDDL must keep the one-statement contract")
	}
}
