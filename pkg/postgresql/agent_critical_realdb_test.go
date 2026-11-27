//go:build postgresql_integration

package postgresql

import (
	"context"
	"database/sql"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	pgtestenv "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestenv"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestRemainingCriticalRulesOnRealPostgreSQL(t *testing.T) {
	const schema = "sql_gunyu_critical"
	dsn, _ := pgtestenv.IntegrationDSN()
	if dsn == "" {
		t.Skipf("set %s to run remaining critical-rule integration tests", pgtestenv.IntegrationDSNEnv)
	}
	if err := pgtestenv.ValidateMutationTarget(dsn, schema, pgtestenv.AllowRemoteDDL()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	database, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open test database failed")
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error("close test database failed")
		}
	})
	var version int
	if err := database.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&version); err != nil {
		t.Fatal("read test server version failed")
	}
	if err := pgtestenv.ValidateServerMajor(version / 10000); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal("create owned test schema failed; existing objects were not removed")
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		if _, err := database.ExecContext(cleanupCtx, `DROP SCHEMA IF EXISTS `+schema+` CASCADE`); err != nil {
			t.Errorf("cleanup schema failed: %v", err)
		}
	})
	table := schema + `.accounts`
	if _, err := database.ExecContext(ctx, `CREATE TABLE `+table+` (id integer)`); err != nil {
		t.Fatal(err)
	}
	pub := `sql_gunyu_critical_pub`
	if _, err := database.ExecContext(ctx, `CREATE PUBLICATION `+pub+` FOR TABLE `+table+` WITH (publish = 'insert, update, delete')`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		if _, err := database.ExecContext(cleanupCtx, `DROP PUBLICATION IF EXISTS `+pub); err != nil {
			t.Errorf("cleanup publication failed: %v", err)
		}
	})

	agent, err := NewAnalysisAgent(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)

	analyzed, err := agent.Analyze(ctx, `SELECT id FROM `+schema+`.accounts`)
	if err != nil {
		t.Fatal(err)
	}
	if findAnalyzeDDLIssue(analyzed.Issues, "PG.REPLICA_IDENTITY_MISSING") == nil {
		t.Fatalf("expected replica identity issue: %#v", analyzed.Issues)
	}

	rls, err := agent.AnalyzeDDL(ctx, `ALTER TABLE `+schema+`.accounts ENABLE ROW LEVEL SECURITY`, analysis.WithLanguage("en"))
	if err != nil {
		t.Fatal(err)
	}
	if findAnalyzeDDLIssue(rls.Issues, "PG.RLS_ENABLED_WITHOUT_POLICY") == nil {
		t.Fatalf("expected RLS issue: %#v", rls.Issues)
	}
}
