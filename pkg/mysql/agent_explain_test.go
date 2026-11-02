package mysql

import (
	"context"
	"errors"
	"testing"

	sqlgunyu "git.imgo.tv/ft/sql-gunyu"
)

func TestAgentExplainRejectsUnsupportedStatementBeforeDatabaseAccess(t *testing.T) {
	agent := &Agent{}
	result, err := agent.Explain(context.Background(), "SHOW TABLES")
	if result == nil || result.Execution == nil || result.Execution.Status != "FAILED" || result.NativeExplain != nil {
		t.Fatalf("Explain() must retain failure execution without plan: %+v", result)
	}
	if !errors.Is(err, sqlgunyu.ErrExplainUnsupported) {
		t.Fatalf("Explain() error = %v, want sqlgunyu.ErrExplainUnsupported", err)
	}
}

func TestCheckExplainCapabilityDefersParserErrorsToDatabase(t *testing.T) {
	if err := checkExplainCapability("SELECT FROM"); err != nil {
		t.Fatalf("checkExplainCapability() error = %v, want database fallback", err)
	}
}
