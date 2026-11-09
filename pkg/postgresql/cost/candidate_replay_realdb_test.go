//go:build postgresql_integration

package cost

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"os"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	pginternal "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/internal"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	pgexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
	pgprofile "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/profile"
)

const candidateReplayDSNEnv = "SQL_GUNYU_POSTGRES_REPLAY_DSN"

// TestReadOnlyArchivedCandidateCalibration refreshes native baseline plans and
// metadata while reusing candidate plans captured by the physical-index bulk
// run. Baseline costs must match the archive exactly before candidate numbers
// are compared. The test issues EXPLAIN without ANALYZE and never executes DDL
// or workload DML.
func TestReadOnlyArchivedCandidateCalibration(t *testing.T) {
	dsn := os.Getenv(candidateReplayDSNEnv)
	if dsn == "" {
		t.Skip("set " + candidateReplayDSNEnv + " to run the read-only archived candidate calibration")
	}
	reportRaw, err := os.ReadFile("../../../docs/postgresql/postgresql_pg17_bulk_load_report.json")
	if err != nil {
		t.Fatal(err)
	}
	var archived bulkLoadRealIndexReport
	if err := json.Unmarshal(reportRaw, &archived); err != nil {
		t.Fatal(err)
	}
	if archived.Schema == "" || archived.PostgreSQLVersion == "" || archived.Matrix.DeclaredCandidates != 53 {
		t.Fatalf("archived bulk report identity is incomplete: %#v", archived.Matrix)
	}

	manifest := loadCanonicalCostManifest(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	database, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Errorf("close read-only replay database: %v", err)
		}
	})
	connection, err := database.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := connection.Close(); err != nil {
			t.Errorf("close read-only replay connection: %v", err)
		}
	})
	if _, err := connection.ExecContext(ctx, `SET search_path = `+quoteReplayIdentifier(archived.Schema)+`, pg_catalog`); err != nil {
		t.Fatal(err)
	}

	archivedByID := make(map[string]canonicalRealIndexCaseReport, len(archived.Matrix.Cases))
	for _, item := range archived.Matrix.Cases {
		archivedByID[item.ID] = item
	}
	modelCandidates, comparableCandidates, scopeExcluded := 0, 0, 0
	directionMatches, withinThirty, rawWithinThirty, strictPass := 0, 0, 0, 0
	declared := 0
	for _, definition := range manifest.Cases {
		if len(definition.CandidateIndexes) == 0 {
			continue
		}
		archivedCase, ok := archivedByID[definition.ID]
		if !ok {
			t.Fatalf("candidate case %s is absent from archived report", definition.ID)
		}
		baseline, err := pgexplain.Execute(ctx, connection, definition.SQL, archived.PostgreSQLVersion)
		if err != nil {
			t.Fatalf("%s native baseline EXPLAIN: %v", definition.ID, err)
		}
		if baseline.Root.TotalCost != archivedCase.NativeBaseline.TotalCost {
			t.Fatalf("%s archive identity drift: current baseline=%g archived=%g", definition.ID, baseline.Root.TotalCost, archivedCase.NativeBaseline.TotalCost)
		}
		relations, byName, err := collectCanonicalRealRelations(ctx, database, archived.Schema)
		if err != nil {
			t.Fatal(err)
		}
		planning, err := pgdb.CapturePlanningContext(ctx, connection)
		if err != nil {
			t.Fatal(err)
		}
		settings, err := SettingsFromPlanningContext(planning)
		if err != nil {
			t.Fatal(err)
		}
		model := newPlanModel(InternalRequest{Settings: settings, Relations: relations})
		baselineEstimate := model.estimate(baseline.Root, nil)
		for _, candidate := range definition.CandidateIndexes {
			declared++
			relation := byName[candidate.Table]
			if relation == nil {
				t.Fatalf("%s relation %s is absent", definition.ID, candidate.Table)
			}
			archivedCandidate, ok := archivedCandidateByName(archivedCase, candidate.Name)
			if !ok {
				t.Fatalf("%s candidate %s is absent from archived report", definition.ID, candidate.Name)
			}
			if !finiteReplayCost(archivedCandidate.Native.TotalCost) || archivedCandidate.Native.TotalCost <= 0 {
				t.Fatalf("%s candidate %s has invalid archived native cost %g", definition.ID, candidate.Name, archivedCandidate.Native.TotalCost)
			}
			estimate := model.estimate(baseline.Root, &candidateReplacement{
				relation: relation, design: canonicalRealIndexDesign(candidate, archived.Schema),
			})
			if estimate.Status != pginternal.StatusEvaluable {
				t.Logf("candidate calibration N/A: %s/%s status=%s reason=%s", definition.ID, candidate.Name, estimate.Status, estimate.Reason)
				continue
			}
			modelCandidates++
			errorPct := relativeErrorPercent(estimate.TotalCost, archivedCandidate.Native.TotalCost)
			if errorPct <= 30 {
				rawWithinThirty++
			}
			modelDirection := "not_evaluable"
			if baselineEstimate.Status == pginternal.StatusEvaluable {
				modelDirection = numericDirection(baselineEstimate.TotalCost, estimate.TotalCost)
			}
			nativeDirection := numericDirection(archivedCase.NativeBaseline.TotalCost, archivedCandidate.Native.TotalCost)
			if comparable, reason := nativeCandidateCalibrationComparable(baseline.Root, relation); !comparable {
				scopeExcluded++
				t.Logf("candidate calibration ROW\t%s\t%s\t%s\t%s\t%.6f\t%.6f\t%.6f\t%.6f\t%s\t%s\t%s\t%s\t%.2f\t%t\tSCOPE_NA",
					definition.ID, definition.Title, candidate.Table, candidate.Name,
					archivedCase.NativeBaseline.TotalCost, baselineEstimate.TotalCost, archivedCandidate.Native.TotalCost, estimate.TotalCost,
					archivedCandidate.Native.RootOperator, estimate.Path, nativeDirection, modelDirection, errorPct, archivedCandidate.NativeUsedCandidate)
				t.Logf("candidate calibration SCOPE N/A: %s/%s error=%.2f%% reason=%s", definition.ID, candidate.Name, errorPct, reason)
				continue
			}
			comparableCandidates++
			if errorPct <= 30 {
				withinThirty++
			}
			if baselineEstimate.Status != pginternal.StatusEvaluable {
				t.Logf("candidate calibration N/A: %s/%s baseline=%s candidate_error=%.2f%%", definition.ID, candidate.Name, baselineEstimate.Status, errorPct)
				continue
			}
			verdict := "FAIL"
			if modelDirection == nativeDirection {
				directionMatches++
				if errorPct <= 30 {
					strictPass++
					verdict = "PASS"
				}
			}
			t.Logf("candidate calibration ROW\t%s\t%s\t%s\t%s\t%.6f\t%.6f\t%.6f\t%.6f\t%s\t%s\t%s\t%s\t%.2f\t%t\t%s",
				definition.ID, definition.Title, candidate.Table, candidate.Name,
				archivedCase.NativeBaseline.TotalCost, baselineEstimate.TotalCost, archivedCandidate.Native.TotalCost, estimate.TotalCost,
				archivedCandidate.Native.RootOperator, estimate.Path, nativeDirection, modelDirection, errorPct, archivedCandidate.NativeUsedCandidate, verdict)
			if modelDirection != nativeDirection || errorPct > 30 {
				t.Logf("candidate calibration FAIL: %s/%s direction=%s/%s error=%.2f%% model=%g native=%g", definition.ID, candidate.Name, modelDirection, nativeDirection, errorPct, estimate.TotalCost, archivedCandidate.Native.TotalCost)
			}
		}
	}
	if declared != 53 {
		t.Fatalf("read-only replay candidates=%d want=53", declared)
	}
	// Native EXPLAIN and the internal model have intentionally different cost
	// scopes for target indexes on DML. Keep those visible, but exclude them
	// from the like-for-like native calibration denominator.
	if comparableCandidates != 49 || scopeExcluded != 4 || strictPass < 49 {
		t.Fatalf("%s regression: model=%d comparable=%d scope_excluded=%d direction=%d within30=%d strict=%d raw_within30=%d",
			pgprofile.CostModelRevision, modelCandidates, comparableCandidates, scopeExcluded, directionMatches, withinThirty, strictPass, rawWithinThirty)
	}
	t.Logf("%s read-only archived calibration: model=%d/53 comparable=%d/53 scope_excluded=%d direction=%d/%d within30=%d/%d strict=%d/%d raw_within30=%d/53",
		pgprofile.CostModelRevision, modelCandidates, comparableCandidates, scopeExcluded, directionMatches, comparableCandidates,
		withinThirty, comparableCandidates, strictPass, comparableCandidates, rawWithinThirty)
}

func archivedCandidateByName(caseReport canonicalRealIndexCaseReport, name string) (canonicalRealIndexCandidateReport, bool) {
	for _, candidate := range caseReport.Candidates {
		if candidate.Name == name {
			return candidate, true
		}
	}
	return canonicalRealIndexCandidateReport{}, false
}

func quoteReplayIdentifier(identifier string) string {
	result := `"`
	for _, character := range identifier {
		if character == '"' {
			result += `"`
		}
		result += string(character)
	}
	return result + `"`
}

func finiteReplayCost(value float64) bool {
	return value >= 0 && !math.IsNaN(value) && !math.IsInf(value, 0)
}
