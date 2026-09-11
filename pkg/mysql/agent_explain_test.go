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
	if result != nil {
		t.Fatalf("Explain() result = %+v, want nil", result)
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
