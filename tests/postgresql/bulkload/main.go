// Command bulkload destructively rebuilds an explicitly selected PostgreSQL
// test schema with deterministic, type-rich canonical data. It is opt-in test
// infrastructure and must never be used by library analysis paths.
package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	_ "github.com/jackc/pgx/v5/stdlib"

	pgtestenv "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestenv"
	pgexplain "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
)

const rebuildAuthorizationEnv = "SQL_GUNYU_POSTGRES_REBUILD_BULK"

func main() {
	major := flag.Int("major", 17, "expected PostgreSQL major")
	schema := flag.String("schema", "", "destructive sql_gunyu_* target schema")
	flag.Parse()
	if err := run(*major, *schema); err != nil {
		fmt.Fprintln(os.Stderr, "PostgreSQL bulk load failed without logging the DSN:", err)
		os.Exit(1)
	}
}

func run(expectedMajor int, schema string) error {
	if expectedMajor != 17 {
		return fmt.Errorf("-major must be 17 for the canonical bulk fixture")
	}
	if !explicitlyEnabled(os.Getenv(rebuildAuthorizationEnv)) {
		return fmt.Errorf("%s=1 is required because this command drops and recreates the target schema", rebuildAuthorizationEnv)
	}
	dsn, _ := pgtestenv.IntegrationDSN()
	if dsn == "" {
		return fmt.Errorf("%s is not set", pgtestenv.IntegrationDSNEnv)
	}
	if err := pgtestenv.ValidateMutationTarget(dsn, schema, pgtestenv.AllowRemoteDDL()); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
	defer cancel()
	database, err := sql.Open("pgx", dsn)
	if err != nil {
		return err
	}
	defer database.Close()
	connection, err := database.Conn(ctx)
	if err != nil {
		return err
	}
	defer connection.Close()

	var versionNum int
	var version, databaseName, socketDirectories string
	if err := connection.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::int,
current_setting('server_version'), current_database(), current_setting('unix_socket_directories')`).Scan(
		&versionNum, &version, &databaseName, &socketDirectories,
	); err != nil {
		return err
	}
	if versionNum/10000 != expectedMajor {
		return fmt.Errorf("connected server major is %d, expected %d", versionNum/10000, expectedMajor)
	}
	statements, err := buildSchemaStatements(schema, databaseName, socketDirectories, canonicalLargeCounts())
	if err != nil {
		return err
	}

	fmt.Printf("rebuilding PostgreSQL %s schema %s with %d deterministic phases\n", version, schema, len(statements))
	for i, statement := range statements {
		started := time.Now()
		if _, err := connection.ExecContext(ctx, statement.SQL); err != nil {
			return fmt.Errorf("phase %d/%d %s: %w", i+1, len(statements), statement.Name, err)
		}
		fmt.Printf("phase %d/%d %-38s %s\n", i+1, len(statements), statement.Name, time.Since(started).Round(time.Millisecond))
	}

	var relations int
	var rows float64
	if err := connection.QueryRowContext(ctx, `SELECT count(*), COALESCE(sum(c.reltuples) FILTER (WHERE c.relkind='r'),0)
FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
WHERE n.nspname=$1 AND c.relkind IN ('r','p','f')`, schema).Scan(&relations, &rows); err != nil {
		return err
	}
	if relations < 27 || rows < 10_000_000 {
		return fmt.Errorf("rebuilt schema verification failed: relations=%d catalog rows=%.0f", relations, rows)
	}
	if _, err := connection.ExecContext(ctx, `SET search_path = `+pgx.Identifier{schema}.Sanitize()+`, pg_catalog`); err != nil {
		return err
	}
	foreignPlan, err := pgexplain.Execute(ctx, connection, `SELECT id FROM pg_foreign_orders WHERE tenant_id = 42`, version)
	if err != nil {
		return fmt.Errorf("verify foreign table plan: %w", err)
	}
	if foreignPlan.Root.NodeType != "Foreign Scan" {
		return fmt.Errorf("pg_foreign_orders root operator=%s want Foreign Scan", foreignPlan.Root.NodeType)
	}
	fmt.Printf("bulk schema ready: database=%s schema=%s relations=%d catalog_rows=%.0f foreign_operator=%s\n",
		databaseName, schema, relations, rows, foreignPlan.Root.NodeType)
	return nil
}

func explicitlyEnabled(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}
