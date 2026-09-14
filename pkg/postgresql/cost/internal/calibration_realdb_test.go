//go:build postgresql_integration

package internal_test

import (
	"context"
	"database/sql"
	"math"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	pgtestenv "git.imgo.tv/ft/sql-gunyu/internal/postgresqltestenv"
	pgcost "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/internal"
	pgexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
	pgoptimizer "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer"
)

const calibrationSchema = "sql_gunyu_cost_calibration"

func TestRealIndexCalibrationWithinThirtyPercent(t *testing.T) {
	dsn, _ := pgtestenv.IntegrationDSN()
	if dsn == "" {
		t.Skipf("set %s to run the destructive disposable-schema calibration", pgtestenv.IntegrationDSNEnv)
	}
	if err := pgtestenv.ValidateMutationTarget(dsn, calibrationSchema, pgtestenv.AllowRemoteDDL()); err != nil {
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
			t.Errorf("close PostgreSQL calibration database: %v", err)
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
	quotedSchema := `"` + calibrationSchema + `"`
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
			t.Errorf("drop PostgreSQL calibration schema: %v", err)
		}
	})
	if _, err := database.ExecContext(ctx, `CREATE TABLE `+quotedSchema+`."items" ("id" bigint NOT NULL, "tenant_id" integer NOT NULL, "payload" text NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, `INSERT INTO `+quotedSchema+`."items" SELECT g, g % 100, repeat('x', 32) FROM generate_series(1, 10000) AS g`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, `ANALYZE `+quotedSchema+`."items"`); err != nil {
		t.Fatal(err)
	}

	settings, err := readSettings(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	relation, err := readRelationStats(ctx, database, calibrationSchema, "items")
	if err != nil {
		t.Fatal(err)
	}
	baselineSQL := `SELECT "payload" FROM ` + quotedSchema + `."items"`
	baselineNative, err := pgexplain.Execute(ctx, database, baselineSQL, version)
	if err != nil {
		t.Fatal(err)
	}
	baselineModel := pgcost.CostSeqScan(settings, pgcost.SeqScanInput{Relation: relation, Selectivity: 1})
	assertCalibrated(t, "baseline seq scan", baselineModel, baselineNative.Root.TotalCost)

	candidates := pgoptimizer.GenerateIndexCandidates(pgoptimizer.RecommendationInput{
		Table:           pgoptimizer.TableModel{Schema: calibrationSchema, Name: "items", Columns: []pgoptimizer.ColumnModel{{Name: "id"}, {Name: "payload"}}},
		EqualityColumns: []string{"id"}, ProjectionColumns: []string{"payload"},
	})
	if len(candidates) != 1 || !candidates[0].Safe || candidates[0].Suggestion == nil || candidates[0].Suggestion.Action == nil {
		t.Fatalf("project did not produce one executable candidate: %#v", candidates)
	}
	if _, err := database.ExecContext(ctx, candidates[0].Suggestion.Action.SQL); err != nil {
		t.Fatalf("execute project recommendation: %v", err)
	}
	if _, err := database.ExecContext(ctx, `ANALYZE `+quotedSchema+`."items"`); err != nil {
		t.Fatal(err)
	}
	index, err := readIndexStats(ctx, database, calibrationSchema, candidates[0].Design.Name)
	if err != nil {
		t.Fatal(err)
	}
	candidateSQL := `SELECT "payload" FROM ` + quotedSchema + `."items" WHERE "id" = 4242`
	candidateNative, err := pgexplain.Execute(ctx, database, candidateSQL, version)
	if err != nil {
		t.Fatal(err)
	}
	selectivity := pgcost.EstimateSelectivity(pgcost.SelectivityInput{Kind: pgcost.PredicateEquality, NDistinct: -1, RelationRows: relation.Tuples})
	candidateModel := pgcost.CostBTreeIndex(settings, pgcost.BTreeIndexInput{
		Relation: relation, Index: index, Selectivity: selectivity.Fraction, QualOperators: 1, IndexOnly: true,
	})
	usedRecommendedIndex := false
	for _, access := range pgexplain.Summarize(candidateNative).Relations {
		if access.IndexUsed == candidates[0].Design.Name {
			usedRecommendedIndex = true
		}
	}
	if !usedRecommendedIndex {
		t.Fatalf("native EXPLAIN did not use the project recommendation %q", candidates[0].Design.Name)
	}
	assertCalibrated(t, "recommended btree equality", candidateModel, candidateNative.Root.TotalCost)
	t.Logf("PostgreSQL version=%s baseline(model=%0.4f native=%0.4f) candidate(model=%0.4f native=%0.4f)", version, baselineModel.TotalCost, baselineNative.Root.TotalCost, candidateModel.TotalCost, candidateNative.Root.TotalCost)
}

func readSettings(ctx context.Context, database *sql.DB) (pgcost.Settings, error) {
	settings := pgcost.DefaultSettings()
	row := database.QueryRowContext(ctx, `SELECT current_setting('seq_page_cost')::float8, current_setting('random_page_cost')::float8, current_setting('cpu_tuple_cost')::float8, current_setting('cpu_index_tuple_cost')::float8, current_setting('cpu_operator_cost')::float8, current_setting('effective_cache_size'), current_setting('work_mem')`)
	var cache, workMem string
	if err := row.Scan(&settings.SeqPageCost, &settings.RandomPageCost, &settings.CPUTupleCost, &settings.CPUIndexTupleCost, &settings.CPUOperatorCost, &cache, &workMem); err != nil {
		return pgcost.Settings{}, err
	}
	return settings, nil
}

func readRelationStats(ctx context.Context, database *sql.DB, schema, table string) (pgcost.RelationStats, error) {
	var stats pgcost.RelationStats
	err := database.QueryRowContext(ctx, `SELECT c.relpages::float8, c.reltuples::float8, c.relallvisible::float8 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname=$2`, schema, table).Scan(&stats.Pages, &stats.Tuples, &stats.AllVisiblePages)
	return stats, err
}

func readIndexStats(ctx context.Context, database *sql.DB, schema, index string) (pgcost.IndexStats, error) {
	var stats pgcost.IndexStats
	err := database.QueryRowContext(ctx, `SELECT c.relpages::float8, c.reltuples::float8 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname=$2`, schema, index).Scan(&stats.Pages, &stats.Tuples)
	stats.TreeHeight = -1
	return stats, err
}

func assertCalibrated(t *testing.T, name string, model pgcost.Estimate, native float64) {
	t.Helper()
	if model.Status != pgcost.StatusEvaluable {
		t.Fatalf("%s is not evaluable: %#v", name, model)
	}
	if native <= 0 || math.IsNaN(native) || math.IsInf(native, 0) {
		t.Fatalf("%s native cost is invalid: %v", name, native)
	}
	relative := math.Abs(model.TotalCost-native) / native
	if relative > 0.30 {
		t.Fatalf("%s relative error %.2f%% exceeds 30%%: model=%f native=%f reason=%s", name, relative*100, model.TotalCost, native, model.Reason)
	}
}
