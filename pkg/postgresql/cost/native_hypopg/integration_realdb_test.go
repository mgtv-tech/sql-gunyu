//go:build postgresql_integration

package native_hypopg

import (
	"context"
	"database/sql"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	pgtestenv "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestenv"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	pgoptimizer "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
)

func TestHypoPGSameSessionVisibilityIsolationAndCleanup(t *testing.T) {
	const schema = "sql_gunyu_hypopg_test"
	dsn, _ := pgtestenv.IntegrationDSN()
	if dsn == "" {
		t.Skipf("set %s to run HypoPG integration tests", pgtestenv.IntegrationDSNEnv)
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
			t.Errorf("close PostgreSQL HypoPG database: %v", err)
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
	probeConn, err := database.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	probeSession := &sqlSession{connection: probeConn}
	extension, err := probeSession.Probe(ctx)
	closeErr := probeConn.Close()
	if err != nil {
		t.Fatalf("configured test database must provide HypoPG: %v", err)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	t.Logf("PostgreSQL %s, HypoPG %s", version, extension.Version)
	quotedSchema := `"` + schema + `"`
	const countNamespace = `SELECT count(*) FROM pg_catalog.pg_namespace WHERE nspname=$1`
	var namespaces int
	if err := database.QueryRowContext(ctx, countNamespace, schema).Scan(&namespaces); err != nil {
		t.Fatal(err)
	}
	if namespaces != 0 {
		t.Fatalf("integration schema %q already exists", schema)
	}
	if _, err := database.ExecContext(ctx, `CREATE SCHEMA `+quotedSchema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		if _, err := database.ExecContext(cleanupCtx, `DROP SCHEMA IF EXISTS `+quotedSchema+` CASCADE`); err != nil {
			t.Errorf("drop PostgreSQL HypoPG schema: %v", err)
		}
		var remaining int
		if err := database.QueryRowContext(cleanupCtx, countNamespace, schema).Scan(&remaining); err != nil {
			t.Errorf("audit PostgreSQL HypoPG schema cleanup: %v", err)
		} else if remaining != 0 {
			t.Error("PostgreSQL HypoPG schema remains after cleanup")
		}
	})
	if _, err := database.ExecContext(ctx, `CREATE TABLE `+quotedSchema+`."items" ("id" bigint NOT NULL, "payload" text NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, `INSERT INTO `+quotedSchema+`."items" SELECT g, repeat('x', 32) FROM generate_series(1,10000) g`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, `ANALYZE `+quotedSchema+`."items"`); err != nil {
		t.Fatal(err)
	}
	design := pgoptimizer.GenerateIndexCandidates(pgoptimizer.RecommendationInput{
		Table:           pgoptimizer.TableModel{Schema: schema, Name: "items", Columns: []pgoptimizer.ColumnModel{{Name: "id"}, {Name: "payload"}}},
		EqualityColumns: []string{"id"}, ProjectionColumns: []string{"payload"},
	})
	if len(design) != 1 {
		t.Fatalf("candidate=%#v", design)
	}
	planning, err := pgdb.CapturePlanningContext(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	profileID := "postgresql/16/v1"
	if major == 17 {
		profileID = "postgresql/17/v1"
	}
	query := `SELECT "payload" FROM ` + quotedSchema + `."items" WHERE "id"=4242`
	func() {
		firstConnection, err := database.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		secondConnection, err := database.Conn(ctx)
		if err != nil {
			_ = firstConnection.Close()
			t.Fatal(err)
		}
		first := &sqlSession{connection: firstConnection}
		second := &sqlSession{connection: secondConnection}
		defer func() {
			cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cleanupCancel()
			cleanups := []struct {
				name string
				run  func() error
			}{
				{name: "first rollback", run: func() error { return first.Rollback(cleanupCtx) }},
				{name: "second rollback", run: func() error { return second.Rollback(cleanupCtx) }},
				{name: "first reset", run: func() error { return first.Reset(cleanupCtx, extension) }},
				{name: "second reset", run: func() error { return second.Reset(cleanupCtx, extension) }},
				{name: "first release", run: first.Release},
				{name: "second release", run: second.Release},
			}
			for _, cleanup := range cleanups {
				if err := cleanup.run(); err != nil {
					t.Errorf("%s: %v", cleanup.name, err)
				}
			}
		}()
		if err := first.Begin(ctx); err != nil {
			t.Fatal(err)
		}
		if err := second.Begin(ctx); err != nil {
			t.Fatal(err)
		}
		if err := first.Reset(ctx, extension); err != nil {
			t.Fatal(err)
		}
		if err := second.Reset(ctx, extension); err != nil {
			t.Fatal(err)
		}
		firstBaseline, err := first.Explain(ctx, query, version)
		if err != nil {
			t.Fatal(err)
		}
		secondBaseline, err := second.Explain(ctx, query, version)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := first.CreateIndex(ctx, extension, design[0].Suggestion.Action.SQL); err != nil {
			t.Fatal(err)
		}
		firstCandidate, err := first.Explain(ctx, query, version)
		if err != nil {
			t.Fatal(err)
		}
		secondStillBaseline, err := second.Explain(ctx, query, version)
		if err != nil {
			t.Fatal(err)
		}
		if !(firstCandidate.Root.TotalCost < firstBaseline.Root.TotalCost) {
			t.Fatalf("hypothetical index is not visible on its creating session: baseline=%f candidate=%f", firstBaseline.Root.TotalCost, firstCandidate.Root.TotalCost)
		}
		if secondStillBaseline.Root.TotalCost != secondBaseline.Root.TotalCost {
			t.Fatalf("hypothetical index leaked across sessions: before=%f after=%f", secondBaseline.Root.TotalCost, secondStillBaseline.Root.TotalCost)
		}
	}()
	// Force reuse of the provider backend so a clean second session cannot
	// accidentally satisfy the check.
	database.SetMaxOpenConns(1)
	database.SetMaxIdleConns(1)
	var providerPID int
	if err := database.QueryRowContext(ctx, `SELECT pg_catalog.pg_backend_pid()`).Scan(&providerPID); err != nil {
		t.Fatal(err)
	}
	result, err := NewProvider(NewSQLFactory(database)).Evaluate(ctx, Request{
		SQL: query, Profile: profileID, ServerVersion: version,
		Identity: planning.Identity(profileID, "test-snapshot"), Candidates: design,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Provider != analysis.CostProviderPostgreSQLNativeHypoPG ||
		result.ModelIdentity.Unit != "POSTGRESQL_NATIVE_COST" || result.ModelIdentity.Profile != profileID ||
		result.ModelIdentity.ExtensionVersion != extension.Version ||
		result.Baseline == nil || len(result.Candidates) != 1 || result.Candidates[0].Estimate == nil || !(result.Candidates[0].Estimate.Cost < result.Baseline.Cost) {
		t.Fatalf("native evaluation=%#v extension=%s", result, extension.Version)
	}
	if used := result.Candidates[0].UsedHypotheticalIndexes; len(used) != 1 || used[0] != design[0].Design.Name {
		t.Fatalf("native plan did not attribute the hypothetical index to its submitted design: %v", used)
	}
	if selected := result.SelectedSuggestions; len(selected) != 1 || selected[0] != design[0].Suggestion.ID {
		t.Fatalf("native adoption did not select the submitted design: %v", selected)
	}
	// Provider cleanup reset the dedicated session; a normal pool EXPLAIN must
	// not retain any hypothetical index state.
	var actualPID, hypotheticalCount int
	if err := database.QueryRowContext(ctx, `SELECT pg_catalog.pg_backend_pid(), count(*) FROM `+quoteIdentifier(extension.Schema)+`.hypopg_list_indexes`).Scan(&actualPID, &hypotheticalCount); err != nil {
		t.Fatalf("verify HypoPG cleanup: %v", err)
	}
	if actualPID != providerPID {
		t.Fatalf("HypoPG cleanup was checked on backend %d, want %d", actualPID, providerPID)
	}
	if hypotheticalCount != 0 {
		t.Fatalf("HypoPG state leaked after provider cleanup: %d indexes", hypotheticalCount)
	}
	var physicalCount int
	if err := database.QueryRowContext(ctx, `SELECT count(*) FROM pg_catalog.pg_index WHERE indrelid=pg_catalog.to_regclass($1)`, quotedSchema+`."items"`).Scan(&physicalCount); err != nil {
		t.Fatalf("audit physical index catalog: %v", err)
	}
	if physicalCount != 0 {
		t.Fatalf("HypoPG evaluation left %d physical indexes", physicalCount)
	}
}
