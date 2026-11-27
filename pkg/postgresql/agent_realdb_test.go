//go:build postgresql_integration

package postgresql

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	pgtestenv "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestenv"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestPostgreSQLConnectedCatalogReadOnly(t *testing.T) {
	dsn, _ := pgtestenv.IntegrationDSN()
	if dsn == "" {
		t.Skipf("set %s to run PostgreSQL catalog integration tests", pgtestenv.IntegrationDSNEnv)
	}
	agent, err := NewAnalysisAgent(context.Background(), dsn)
	if err != nil {
		t.Fatalf("connect PostgreSQL: %v", err)
	}
	t.Cleanup(agent.Close)
	if err := agent.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := pgtestenv.ValidateServerMajor(agent.ServerVersion().Major); err != nil {
		t.Fatal(err)
	}
	if agent.ServerVersion().Major != 16 && agent.ServerVersion().Major != 17 {
		t.Fatalf("unexpected supported server version: %#v", agent.ServerVersion())
	}
	if agent.planningIdentity.DatabaseOID == 0 || agent.planningIdentity.EffectiveRoleOID == 0 {
		t.Fatalf("incomplete planning identity: %#v", agent.planningIdentity)
	}
}

func TestPostgreSQLConnectedExplainSmoke(t *testing.T) {
	dsn, _ := pgtestenv.IntegrationDSN()
	if dsn == "" {
		t.Skipf("set %s to run PostgreSQL EXPLAIN smoke tests", pgtestenv.IntegrationDSNEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	agent, err := NewAnalysisAgent(ctx, dsn)
	if err != nil {
		t.Fatalf("connect PostgreSQL: %v", err)
	}
	t.Cleanup(agent.Close)
	result, err := agent.Explain(ctx, "SELECT 1")
	if err != nil {
		t.Fatalf("explain SELECT 1: %v", err)
	}
	if result.NativeExplain == nil || result.NativeExplain.RootNodeType == "" {
		t.Fatalf("incomplete native EXPLAIN summary: %#v", result)
	}
}

func TestPostgreSQLDiagnosticsWithHypoPGDisabled(t *testing.T) {
	const schema = "sql_gunyu_internal_provider"
	dsn, _ := pgtestenv.IntegrationDSN()
	if dsn == "" {
		t.Skipf("set %s to run the PostgreSQL diagnostics integration test", pgtestenv.IntegrationDSNEnv)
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
			t.Errorf("close PostgreSQL diagnostics database: %v", err)
		}
	})
	var versionNum int
	var version string
	if err := database.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::int, current_setting('server_version')`).Scan(&versionNum, &version); err != nil {
		t.Fatal(err)
	}
	if err := pgtestenv.ValidateServerMajor(versionNum / 10000); err != nil {
		t.Fatal(err)
	}
	quotedSchema := `"` + schema + `"`
	var exists bool
	if err := database.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_namespace WHERE nspname=$1)`, schema).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatalf("refuse to replace existing integration schema %q", schema)
	}
	if _, err := database.ExecContext(ctx, `CREATE SCHEMA `+quotedSchema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		if _, err := database.ExecContext(cleanupCtx, `DROP SCHEMA IF EXISTS `+quotedSchema+` CASCADE`); err != nil {
			t.Errorf("drop PostgreSQL internal-provider schema: %v", err)
		}
		var remaining int
		if err := database.QueryRowContext(cleanupCtx, `SELECT count(*) FROM pg_catalog.pg_namespace WHERE nspname=$1`, schema).Scan(&remaining); err != nil {
			t.Errorf("audit PostgreSQL internal-provider cleanup: %v", err)
		} else if remaining != 0 {
			t.Errorf("PostgreSQL internal-provider schema remains after cleanup: %d", remaining)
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
	cases := []struct {
		name    string
		options []Option
	}{
		{name: "default_configuration"},
		{name: "explicitly_disabled", options: []Option{WithAgentConfig(testAgentConfigWithOptimization(HypoPGDisabled))}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			agent, err := NewAnalysisAgent(ctx, dsn, test.options...)
			if err != nil {
				t.Fatalf("connect PostgreSQL: %v", err)
			}
			t.Cleanup(agent.Close)
			if agent.options.agentConfig.OptimizationConfig.HypoPGMode != HypoPGDisabled || agent.hypoPGProvider != nil {
				t.Fatalf("HypoPG must remain uninitialized: mode=%q provider=%T", agent.options.agentConfig.OptimizationConfig.HypoPGMode, agent.hypoPGProvider)
			}
			assertCapabilityUnavailable(t, agent.Capabilities(), analysis.CapabilityHypoPG)

			result, err := agent.Analyze(ctx, query)
			if err != nil {
				t.Fatalf("analyze with HypoPG disabled: %v (cause: %v)", err, errors.Unwrap(err))
			}
			if len(result.Assessment.Evaluations) != 0 || result.Execution.Stages[5].ReasonCode != "HYPOPG_DISABLED" {
				t.Fatalf("disabled HypoPG did not skip what-if: %+v", result.Execution)
			}
			if result.Assessment.NativePlan == nil || len(result.Assessment.Candidates) == 0 || len(result.Issues) == 0 {
				t.Fatal("disabled HypoPG lost existing native plan, candidates or issues")
			}
			if err := result.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			if len(result.Tables) != 1 || result.Tables[0].Identity.Schema != schema || result.Tables[0].Identity.Name != "items" {
				t.Fatalf("collected physical table identity lost: %+v", result.Tables)
			}
			snapshot := result.Tables[0]
			if len(snapshot.Structure.Columns) != 2 || snapshot.Structure.Columns[0].Name != "id" || snapshot.Structure.Columns[1].Name != "payload" || snapshot.Statistics.EstimatedRows.Value == nil || *snapshot.Statistics.EstimatedRows.Value != 10000 {
				t.Fatalf("seeded catalog projection lost: %+v", snapshot)
			}
			if len(snapshot.References) != 1 || snapshot.References[0].Role != "READ" || len(snapshot.Statistics.Columns) != 2 {
				t.Fatalf("catalog statistics/occurrence projection lost: %+v", snapshot)
			}
			for _, warning := range result.Assessment.Limitations {
				if warning.Code == string(analysis.DiagnosticProviderFallback) {
					t.Fatalf("disabled HypoPG must not be represented as provider fallback: %#v", warning)
				}
			}
		})
	}

	t.Run("cost_failure_retains_native_and_static", func(t *testing.T) {
		agent, err := NewAnalysisAgent(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(agent.Close)
		if err := agent.Connect(ctx); err != nil {
			t.Fatal(err)
		}
		cause := errors.New("injected private provider failure")
		provider := &fakeHypoPGProvider{err: cause}
		agent.options.agentConfig.OptimizationConfig.HypoPGMode = HypoPGRequired
		agent.hypoPGProvider = provider
		result, err := agent.Analyze(ctx, `SELECT * FROM `+quotedSchema+`."items" WHERE "id"=4242`)
		if err == nil || !errors.Is(err, cause) || result == nil || provider.calls != 1 {
			t.Fatalf("provider failure lost: result=%+v error=%v calls=%d", result, err, provider.calls)
		}
		if result.Execution.Status != "PARTIAL" || result.Execution.Stages[5].Status != "FAILED" || result.Execution.Stages[3].Status != "COMPLETED" || result.Explain == nil || result.Explain.ValidateEvidence() != nil || result.Assessment.NativePlan == nil || len(result.Tables) != 1 {
			t.Fatalf("completed evidence lost: %+v", result)
		}
		static := 0
		for _, issue := range result.Issues {
			if issue.Rule == "PG.SELECT_STAR" {
				static++
			}
		}
		if static != 1 {
			t.Fatalf("completed static check count=%d", static)
		}
		if err := result.ValidateResult(); err != nil {
			t.Fatal(err)
		}
	})

	var createdIndexes int
	if err := database.QueryRowContext(ctx, `SELECT count(*) FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND c.relkind IN ('i', 'I')`, schema).Scan(&createdIndexes); err != nil {
		t.Fatal(err)
	}
	if createdIndexes != 0 {
		t.Fatalf("diagnostic analysis created physical indexes: %d", createdIndexes)
	}
	t.Logf("PostgreSQL version=%s HypoPG disabled, advisory candidates retained, physical_indexes=%d", version, createdIndexes)
}

func assertCapabilityUnavailable(t *testing.T, capabilities []analysis.CapabilityStatus, id analysis.CapabilityID) {
	t.Helper()
	for _, capability := range capabilities {
		if capability.ID != id {
			continue
		}
		if capability.Status != analysis.CapabilityUnavailable || capability.Reason == "" {
			t.Fatalf("capability %s is not explicitly unavailable: %#v", id, capability)
		}
		return
	}
	t.Fatalf("capability %s is missing: %#v", id, capabilities)
}

func TestPostgreSQLManagedObjectsAreFullyCleaned(t *testing.T) {
	if os.Getenv("SQL_GUNYU_POSTGRES_VERIFY_RESIDUE") != "1" {
		t.Skip("set SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1 only after the complete PostgreSQL integration suite")
	}
	dsn, _ := pgtestenv.IntegrationDSN()
	if dsn == "" {
		t.Fatalf("%s is required for the final residue audit", pgtestenv.IntegrationDSNEnv)
	}
	agent, err := NewAnalysisAgent(context.Background(), dsn)
	if err != nil {
		t.Fatalf("connect PostgreSQL for residue audit: %v", err)
	}
	t.Cleanup(agent.Close)
	if err := agent.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := pgtestenv.ValidateServerMajor(agent.ServerVersion().Major); err != nil {
		t.Fatal(err)
	}
	var schemas, indexes int
	err = agent.store.SQLDB().QueryRowContext(context.Background(), `SELECT
  (SELECT count(*) FROM pg_catalog.pg_namespace WHERE nspname ~ '^sql_gunyu_'),
  (SELECT count(*) FROM pg_catalog.pg_class WHERE relkind IN ('i', 'I') AND relname ~ '^idx_pg_')`).Scan(&schemas, &indexes)
	if err != nil {
		t.Fatalf("inspect PostgreSQL managed-object residue: %v", err)
	}
	if schemas != 0 || indexes != 0 {
		t.Fatalf("PostgreSQL integration cleanup left managed objects: schemas=%d indexes=%d", schemas, indexes)
	}
}
