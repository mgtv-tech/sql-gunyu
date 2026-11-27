package postgresql

import (
	"errors"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	pgexplain "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	pgoptimizer "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
	"testing"
)

// Keep the native-plan source distinct from the internal what-if cost space.
func TestPlanEvidence(t *testing.T) {
	for _, tc := range []struct {
		id    string
		rows  float64
		index bool
	}{{"matrix.legacy.full_scan.boundary", 50, false}, {"matrix.native.primary_lookup", 1000, true}, {"matrix.statistics.unavailable", 1000, false}} {
		t.Run(tc.id, func(t *testing.T) {
			statement, bound, relations := sharedMigrationCatalog(t, `SELECT * FROM fixture.users WHERE id=1`)
			relations[0].Tuples = tc.rows
			relations[0].Statistics = nil
			node := &pgexplain.PlanNode{NodeType: "Seq Scan", Schema: "fixture", Relation: "users", RelationOID: 10, PlanRows: 1}
			if tc.index {
				node.NodeType = "Index Scan"
				node.IndexName = "users_pkey"
			}
			ctx := &pgoptimizer.AnalyzeContext{Statement: statement, Bound: bound, Relations: relations, Plan: &pgexplain.NativePlan{Root: node}, Language: "en"}
			issues := pgoptimizer.NewDefaultRegistry().Analyze(ctx)
			scans, stars := 0, 0
			for _, issue := range issues {
				if issue.Rule == "PG.SEQUENTIAL_SCAN" {
					scans++
					if issue.Source != analysis.IssueSourceCombined || issue.Table != "users" {
						t.Fatalf("scan evidence=%+v", issue)
					}
				}
				if issue.Rule == "PG.SELECT_STAR" {
					stars++
				}
			}
			want := 1
			if tc.index {
				want = 0
			}
			if scans != want || stars != 1 {
				t.Fatalf("scan=%d star=%d", scans, stars)
			}
		})
	}
}

func TestMetadataPermissionPublicError(t *testing.T) {
	cause := &pgdb.StatisticsPermissionError{OID: 10, Schema: "fixture", Relation: "users"}
	err := connectedStageError(analysis.StageMetadata, "collect catalog", cause)
	var structured *analysis.AnalysisError
	if !errors.As(err, &structured) || structured.Code != analysis.ErrInsufficientPrivileges || structured.Stage != analysis.StageMetadata || structured.Capability != analysis.CapabilityStatistics || !errors.Is(err, cause) {
		t.Fatalf("metadata failure lost scope/cause: %v", err)
	}
}

func assertSharedMigrationNoExecutable(t *testing.T, report *analysis.AnalyzeResult) {
	t.Helper()
	for _, recommendation := range report.Recommendations {
		if recommendation.Kind == "INDEX" {
			t.Fatalf("missing evidence manufactured an index: %+v", recommendation)
		}
		for _, action := range recommendation.Actions {
			if action.Execution.SQL != "" || action.Execution.Availability == "AVAILABLE" {
				t.Fatalf("missing evidence released executable action: %+v", action)
			}
		}
	}
}
