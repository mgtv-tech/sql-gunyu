package native_hypopg

import (
	"context"
	"strings"
	"testing"

	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
)

// MySQL's shadow-backend regression requires both execution and cleanup
// failures to survive. PostgreSQL's equivalent cleans session-local HypoPG
// state and must discard that session rather than return a partial estimate.
func TestSQLDiversityNativeExecutionAndCleanupFailuresRemainVisible(t *testing.T) {
	session := &fakeSession{extension: Extension{Schema: "public", Version: "1.4.2"}, resetErrAt: 2}
	result, err := NewProvider(&fakeFactory{session: session}).Evaluate(context.Background(), Request{
		SQL: "SELECT 1", Profile: "postgresql/17/v1", Identity: pgdb.PlanningIdentity{Profile: "postgresql/17/v1"},
	})
	if result != nil || err == nil || !strings.Contains(err.Error(), "no fake explain cost") || !strings.Contains(err.Error(), "reset failed") {
		t.Fatalf("execution/cleanup causes lost: result=%#v error=%v", result, err)
	}
	if !session.discarded || session.released {
		t.Fatalf("failed cleanup returned a reusable session: %v", session.calls)
	}
}
