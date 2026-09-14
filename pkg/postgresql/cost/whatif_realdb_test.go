//go:build postgresql_integration

package cost_test

import (
	"context"
	"database/sql"
	"math"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	pgtestenv "git.imgo.tv/ft/sql-gunyu/internal/postgresqltestenv"
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pgcost "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	pgexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
	pgoptimizer "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer"
)

func TestRealIndexWholeQueryWhatIfDirectionAndCalibration(t *testing.T) {
	const schema = "sql_gunyu_whatif_calibration"
	dsn, _ := pgtestenv.IntegrationDSN()
	if dsn == "" {
		t.Skipf("set %s to run the destructive disposable-schema whole-query calibration", pgtestenv.IntegrationDSNEnv)
	}
	if err := pgtestenv.ValidateMutationTarget(dsn, schema, pgtestenv.AllowRemoteDDL()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	database, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Errorf("close PostgreSQL what-if database: %v", err)
		}
	})
	var versionNum int
	var version string
	if err := database.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::int, current_setting('server_version')`).Scan(&versionNum, &version); err != nil {
		t.Fatal(err)
	}
	major := versionNum / 10000
	if err := pgtestenv.ValidateServerMajor(major); err != nil {
		t.Fatal(err)
	}
	quotedSchema := `"` + schema + `"`
	if _, err := database.ExecContext(ctx, `DROP SCHEMA IF EXISTS `+quotedSchema+` CASCADE`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, `CREATE SCHEMA `+quotedSchema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		if _, err := database.ExecContext(cleanupCtx, `DROP SCHEMA IF EXISTS `+quotedSchema+` CASCADE`); err != nil {
			t.Errorf("drop PostgreSQL what-if schema: %v", err)
		}
	})
	if _, err := database.ExecContext(ctx, `CREATE TABLE `+quotedSchema+`."items" ("id" bigint NOT NULL, "payload" text NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, `INSERT INTO `+quotedSchema+`."items" SELECT g, repeat('x', 32) FROM generate_series(1, 10000) AS g`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, `ANALYZE `+quotedSchema+`."items"`); err != nil {
		t.Fatal(err)
	}

	query := `SELECT "payload" FROM ` + quotedSchema + `."items" WHERE "id" = 4242`
	baselineNative, err := pgexplain.Execute(ctx, database, query, version)
	if err != nil {
		t.Fatal(err)
	}
	relation := &pgdb.Relation{Schema: schema, Name: "items", Columns: []pgdb.Column{{Name: "id", TypeName: "int8"}, {Name: "payload", TypeName: "text"}}, Statistics: []pgdb.ColumnStatistics{{Column: "id", NDistinct: -1, AverageWidth: 8}, {Column: "payload", AverageWidth: 33}}}
	if err := database.QueryRowContext(ctx, `SELECT c.oid, c.relpages::bigint, c.reltuples::float8, c.relallvisible::bigint FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname='items'`, schema).Scan(&relation.OID, &relation.Pages, &relation.Tuples, &relation.AllVisiblePages); err != nil {
		t.Fatal(err)
	}
	designInput := pgoptimizer.RecommendationInput{
		Table:           pgoptimizer.TableModel{Schema: schema, Name: "items", Columns: []pgoptimizer.ColumnModel{{Name: "id", NDistinct: -1}, {Name: "payload"}}},
		EqualityColumns: []string{"id"}, ProjectionColumns: []string{"payload"},
	}
	candidates := pgoptimizer.GenerateIndexCandidates(designInput)
	if len(candidates) != 1 || !candidates[0].Safe || candidates[0].Suggestion == nil || candidates[0].Suggestion.Action == nil {
		t.Fatalf("project recommendation=%#v", candidates)
	}
	planning, err := pgdb.CapturePlanningContext(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	settings, err := pgcost.SettingsFromPlanningContext(planning)
	if err != nil {
		t.Fatal(err)
	}
	profileID := "postgresql/16/v1"
	if major == 17 {
		profileID = "postgresql/17/v1"
	}
	identity := planning.Identity(profileID, pgdb.SnapshotDigest([]*pgdb.Relation{relation}))
	evaluation := pgcost.EvaluateInternal(pgcost.InternalRequest{
		Profile: profileID, ServerVersion: version, Identity: identity, Settings: settings,
		Plan: baselineNative, Relations: []*pgdb.Relation{relation},
		Candidates: []pgoptimizer.RelationCandidates{{Relation: relation, Candidates: candidates}},
	})
	if evaluation.Status != analysis.WhatIfComplete || len(evaluation.Candidates) != 1 || len(evaluation.SelectedSuggestions) != 1 {
		t.Fatalf("whole-query evaluation=%#v", evaluation)
	}
	if _, err := database.ExecContext(ctx, candidates[0].Suggestion.Action.SQL); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, `ANALYZE `+quotedSchema+`."items"`); err != nil {
		t.Fatal(err)
	}
	candidateNative, err := pgexplain.Execute(ctx, database, query, version)
	if err != nil {
		t.Fatal(err)
	}
	if !(evaluation.Candidates[0].Estimate.Cost < evaluation.Baseline.Cost) || !(candidateNative.Root.TotalCost < baselineNative.Root.TotalCost) {
		t.Fatalf("cost direction differs: model baseline=%f candidate=%f; native baseline=%f candidate=%f", evaluation.Baseline.Cost, evaluation.Candidates[0].Estimate.Cost, baselineNative.Root.TotalCost, candidateNative.Root.TotalCost)
	}
	relative := math.Abs(evaluation.Candidates[0].Estimate.Cost-candidateNative.Root.TotalCost) / candidateNative.Root.TotalCost
	if relative > 0.30 {
		t.Fatalf("whole-query candidate relative error %.2f%% exceeds 30%%: model=%f native=%f", relative*100, evaluation.Candidates[0].Estimate.Cost, candidateNative.Root.TotalCost)
	}
	t.Logf("PostgreSQL version=%s baseline(model=%0.4f native=%0.4f) candidate(model=%0.4f native=%0.4f) relative_error=%0.2f%%", version, evaluation.Baseline.Cost, baselineNative.Root.TotalCost, evaluation.Candidates[0].Estimate.Cost, candidateNative.Root.TotalCost, relative*100)
}
