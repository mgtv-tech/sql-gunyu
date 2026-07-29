//go:build postgresql_integration

package native_hypopg

import (
	"context"
	"database/sql"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	pgtestenv "git.imgo.tv/ft/sql-gunyu/internal/postgresqltestenv"
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	pgoptimizer "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer"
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
	probeConn, err := database.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	probeSession := &sqlSession{connection: probeConn}
	extension, err := probeSession.Probe(ctx)
	_ = probeConn.Close()
	if err != nil {
		t.Skipf("HypoPG is not installed or callable: %v", err)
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
			t.Errorf("drop PostgreSQL HypoPG schema: %v", err)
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
	var versionNum int
	var version string
	if err := database.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::int, current_setting('server_version')`).Scan(&versionNum, &version); err != nil {
		t.Fatal(err)
	}
	major := versionNum / 10000
	if err := pgtestenv.ValidateServerMajor(major); err != nil {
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
	result, err := NewProvider(NewSQLFactory(database)).Evaluate(ctx, Request{
		SQL: query, Profile: profileID, ServerVersion: version,
		Identity: planning.Identity(profileID, "test-snapshot"), Candidates: design,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Provider != analysis.CostProviderPostgreSQLNativeHypoPG || len(result.Candidates) != 1 || result.Candidates[0].Estimate == nil || !(result.Candidates[0].Estimate.Cost < result.Baseline.Cost) {
		t.Fatalf("native evaluation=%#v extension=%s", result, extension.Version)
	}
	// Provider cleanup reset the dedicated session; a normal pool EXPLAIN must
	// not retain any hypothetical index state.
	var hypotheticalCount int
	if err := database.QueryRowContext(ctx, `SELECT count(*) FROM `+quoteIdentifier(extension.Schema)+`.hypopg_list_indexes`).Scan(&hypotheticalCount); err != nil {
		t.Fatalf("verify HypoPG cleanup: %v", err)
	}
	if hypotheticalCount != 0 {
		t.Fatalf("HypoPG state leaked after provider cleanup: %d indexes", hypotheticalCount)
	}
}
