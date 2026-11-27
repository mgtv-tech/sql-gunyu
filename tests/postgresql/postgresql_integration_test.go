//go:build postgresql_integration

package postgresql_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	pgtestenv "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestenv"
	workloads "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestworkload"
	pgexplain "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
)

const syntaxMatrixSchema = "sql_gunyu_syntax_matrix"

// TestCanonicalPostgreSQLSyntaxPlansOnRealServer proves that every canonical
// PostgreSQL-specific statement is accepted by the selected native major. DML
// is planned without ANALYZE, so no submitted mutation executes.
func TestCanonicalPostgreSQLSyntaxPlansOnRealServer(t *testing.T) {
	dsn, _ := pgtestenv.IntegrationDSN()
	if dsn == "" {
		t.Skipf("set %s to run the native PostgreSQL syntax matrix", pgtestenv.IntegrationDSNEnv)
	}
	if err := pgtestenv.ValidateMutationTarget(dsn, syntaxMatrixSchema, pgtestenv.AllowRemoteDDL()); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(filepath.Join("workloads", "canonical.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	manifest, err := workloads.Load(file)
	if err != nil {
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
			t.Errorf("close PostgreSQL syntax-matrix database: %v", err)
		}
	})
	connection, err := database.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := connection.Close(); err != nil {
			t.Errorf("close PostgreSQL syntax-matrix connection: %v", err)
		}
	})
	var versionNum int
	var version string
	if err := connection.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::int, current_setting('server_version')`).Scan(&versionNum, &version); err != nil {
		t.Fatal(err)
	}
	if err := pgtestenv.ValidateServerMajor(versionNum / 10000); err != nil {
		t.Fatal(err)
	}
	var existing int
	if err := connection.QueryRowContext(ctx, `SELECT count(*) FROM pg_catalog.pg_namespace WHERE nspname=$1`, syntaxMatrixSchema).Scan(&existing); err != nil {
		t.Fatal(err)
	}
	if existing != 0 {
		t.Fatalf("PostgreSQL syntax-matrix schema %q already exists", syntaxMatrixSchema)
	}
	if _, err := connection.ExecContext(ctx, `BEGIN`); err != nil {
		t.Fatal(err)
	}
	transactionOpen := true
	t.Cleanup(func() {
		if !transactionOpen {
			return
		}
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		if _, err := connection.ExecContext(cleanupCtx, `ROLLBACK`); err != nil {
			t.Errorf("rollback PostgreSQL syntax matrix: %v", err)
		}
	})
	for _, statement := range syntaxMatrixDDL() {
		if _, err := connection.ExecContext(ctx, statement); err != nil {
			t.Fatalf("set up PostgreSQL syntax matrix: %v", err)
		}
	}

	count := 0
	for _, definition := range manifest.Cases {
		if !strings.HasPrefix(definition.ID, "PG-SYNTAX-") {
			continue
		}
		count++
		t.Run(definition.ID, func(t *testing.T) {
			plan, explainErr := pgexplain.Execute(ctx, connection, definition.SQL, version)
			if explainErr != nil {
				t.Fatalf("native PostgreSQL %s rejected canonical SQL: %v", version, explainErr)
			}
			if plan == nil || plan.Root == nil || plan.Root.NodeType == "" {
				t.Fatalf("native PostgreSQL returned an empty plan: %#v", plan)
			}
		})
	}
	if count != 45 {
		t.Fatalf("native PostgreSQL syntax inventory=%d want=45", count)
	}
	if _, err := connection.ExecContext(ctx, `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	transactionOpen = false
	if err := database.QueryRowContext(ctx, `SELECT count(*) FROM pg_catalog.pg_namespace WHERE nspname=$1`, syntaxMatrixSchema).Scan(&existing); err != nil {
		t.Fatal(err)
	}
	if existing != 0 {
		t.Fatalf("PostgreSQL syntax-matrix schema %q survived rollback", syntaxMatrixSchema)
	}
}

func syntaxMatrixDDL() []string {
	return []string{
		`CREATE SCHEMA "sql_gunyu_syntax_matrix"`,
		`SET LOCAL search_path = "sql_gunyu_syntax_matrix", pg_catalog`,
		`CREATE TABLE pg_events (id bigint, metadata jsonb, tag_ids integer[], created_at timestamptz)`,
		`CREATE TABLE pg_campaigns (id bigint, active_period daterange)`,
		`CREATE TABLE pg_accounts (id bigint PRIMARY KEY, display_name text, optional_code text, previous_code text, tenant_id bigint, active boolean, disabled boolean)`,
		`CREATE TABLE pg_orders (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, tenant_id bigint, status text, created_at timestamptz, tag_ids integer[], amount numeric, account_id bigint)`,
		`CREATE TABLE pg_large_events (id bigint)`,
		`CREATE TABLE pg_nodes (id bigint, parent_id bigint)`,
		`CREATE TABLE pg_account_updates (id bigint, tenant_id bigint)`,
		`CREATE TABLE pg_documents (id bigint, body text)`,
		`CREATE TABLE pg_network_events (id bigint, network cidr, ip_address inet)`,
		`CREATE TABLE pg_places (id bigint, location point)`,
		`CREATE TABLE pg_xml_messages (payload text)`,
		`CREATE TABLE pg_reservations (id bigint, starts_at timestamptz, ends_at timestamptz)`,
		`CREATE TABLE pg_audit_events (id bigint GENERATED BY DEFAULT AS IDENTITY, created_at timestamptz DEFAULT clock_timestamp())`,
	}
}
