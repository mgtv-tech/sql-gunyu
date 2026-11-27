//go:build postgresql_integration

package postgresql_test

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	pgtestenv "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestenv"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	pgexplain "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	pgoptimizer "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
	pgparser "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
	pgprofile "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/profile"
)

// Verify native semi-join placement with an independent result oracle before
// and after indexing. The counterexample makes a misplaced LIMIT observable.
func TestExistsOrderAndLimitNativeSemantics(t *testing.T) {
	const schema = "sql_gunyu_mysql_exists_order"
	const query = `SELECT u.id FROM users u WHERE EXISTS (SELECT 1 FROM orders o WHERE o.user_id = u.id AND o.created_at >= u.created_at) ORDER BY u.id LIMIT 10`
	ctx, database, connection, version := existsOrderMigrationDatabase(t, schema)
	statement, err := pgparser.Parse(query)
	if err != nil || statement.Kind != pgparser.StatementSelect || len(statement.QueryBlocks) != 2 || len(statement.Limits) != 1 || len(statement.OrderByTerms) != 1 {
		t.Fatalf("source EXISTS/order/LIMIT query-block structure changed: %v", err)
	}
	var userOID, orderOID uint32
	if err := connection.QueryRowContext(ctx, `SELECT 'users'::regclass::oid,'orders'::regclass::oid`).Scan(&userOID, &orderOID); err != nil {
		t.Fatal("resolve EXISTS fixture relation identities failed")
	}
	relations, err := pgdb.NewCollector(database).Collect(ctx, []uint32{userOID, orderOID}, pgdb.MetadataStats)
	if err != nil {
		t.Fatalf("collect EXISTS fixture: %v", err)
	}
	var orders *pgdb.Relation
	for _, relation := range relations {
		if relation.OID == orderOID && relation.Schema == schema && relation.Name == "orders" && relation.Tuples == 10000 {
			orders = relation
		}
	}
	if orders == nil {
		t.Fatal("collected orders identity/cardinality is incomplete")
	}
	baseline, err := pgexplain.Execute(ctx, connection, query, version)
	if err != nil {
		t.Fatalf("native EXISTS baseline: %v", err)
	}
	existsOrderAssertNative(t, baseline, schema)
	want := make([][]string, 10)
	for i := range want {
		want[i] = []string{fmt.Sprint(i + 10)}
	}
	existsOrderAssertRows(t, ctx, connection, query, want)
	// IDs 1..9 have only older orders. Limiting the outer source first would
	// leave one qualifying row (10), instead of the reviewed result 10..19.
	wrong := `SELECT u.id FROM (SELECT id,created_at FROM users ORDER BY id LIMIT 10) u WHERE EXISTS (SELECT 1 FROM orders o WHERE o.user_id=u.id AND o.created_at>=u.created_at) ORDER BY u.id`
	existsOrderAssertRows(t, ctx, connection, wrong, [][]string{{"10"}})
	design := pgoptimizer.CandidateDesign{Name: "sql_gunyu_exists_lookup", Schema: schema, Table: "orders", AccessMethod: pgoptimizer.AccessMethodBTree, Keys: []pgoptimizer.IndexColumn{{Name: "user_id"}, {Name: "created_at"}}}
	ddl, err := pgoptimizer.RenderCreateIndex(design)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := connection.ExecContext(ctx, ddl); err != nil {
		t.Fatal("create reviewed EXISTS lookup index failed")
	}
	actual, err := pgexplain.Execute(ctx, connection, query, version)
	if err != nil {
		t.Fatalf("native indexed EXISTS query: %v", err)
	}
	existsOrderAssertNative(t, actual, schema)
	existsOrderAssertRows(t, ctx, connection, query, want)
	t.Logf("output_rows=10 native baseline=%g candidate=%g", baseline.Root.TotalCost, actual.Root.TotalCost)
}

func existsOrderAssertNative(t *testing.T, plan *pgexplain.NativePlan, schema string) {
	t.Helper()
	if plan == nil || plan.Root == nil || plan.Root.NodeType != "Limit" || plan.Root.PlanRows != 10 || len(plan.Root.Children) != 1 {
		t.Fatalf("native EXISTS result lost its outer LIMIT: %#v", plan)
	}
	semi, ordering := false, false
	var visit func(*pgexplain.PlanNode)
	visit = func(node *pgexplain.PlanNode) {
		if node == nil {
			return
		}
		if node != plan.Root && node.NodeType == "Limit" {
			t.Fatal("native EXISTS query limited a producer before semi-join filtering")
		}
		if node.Relation != "" && (node.Schema != schema || node.Relation != "users" && node.Relation != "orders") {
			t.Fatal("native EXISTS plan escaped the owned fixture")
		}
		semi = semi || strings.EqualFold(node.JoinType, "Semi")
		for _, key := range node.SortKeys {
			ordering = ordering || key.Expression == "u.id"
		}
		for _, child := range node.Children {
			visit(child)
		}
	}
	visit(plan.Root)
	if !semi || !ordering {
		t.Fatalf("native WHERE EXISTS/order proof missing: semi=%t order=%t", semi, ordering)
	}
}

func existsOrderAssertRows(t *testing.T, ctx context.Context, connection *sql.Conn, query string, want [][]string) {
	t.Helper()
	rows, err := connection.QueryContext(ctx, query)
	if err != nil {
		t.Fatal("execute reviewed EXISTS SELECT failed")
	}
	got, err := realStatsCostReadRows(rows)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("EXISTS order/LIMIT oracle differs: got=%v want=%v read_ok=%t", got, want, err == nil)
	}
}

func existsOrderMigrationDatabase(t *testing.T, schema string) (context.Context, *sql.DB, *sql.Conn, string) {
	t.Helper()
	dsn, _ := pgtestenv.IntegrationDSN()
	if dsn == "" {
		t.Skipf("set %s to run the disposable-schema EXISTS placement contract", pgtestenv.IntegrationDSNEnv)
	}
	if err := pgtestenv.ValidateMutationTarget(dsn, schema, pgtestenv.AllowRemoteDDL()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	database, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open EXISTS migration database failed")
	}
	database.SetMaxOpenConns(2)
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error("close EXISTS migration database failed")
		}
	})
	connection, err := database.Conn(ctx)
	if err != nil {
		t.Fatal("pin EXISTS migration connection failed")
	}
	t.Cleanup(func() {
		if err := connection.Close(); err != nil {
			t.Error("close EXISTS migration connection failed")
		}
	})
	var version string
	var versionNum, existing int
	if err := connection.QueryRowContext(ctx, `SELECT current_setting('server_version'),current_setting('server_version_num')::int`).Scan(&version, &versionNum); err != nil {
		t.Fatal("read EXISTS migration PostgreSQL version failed")
	}
	if _, err := pgprofile.ForServerVersionNum(versionNum); err != nil {
		t.Fatal(err)
	}
	if err := connection.QueryRowContext(ctx, `SELECT count(*) FROM pg_catalog.pg_namespace WHERE nspname=$1`, schema).Scan(&existing); err != nil || existing != 0 {
		t.Fatal("EXISTS migration schema must be absent before setup")
	}
	if _, err := connection.ExecContext(ctx, `CREATE SCHEMA "`+schema+`"`); err != nil {
		t.Fatal("create owned EXISTS migration schema failed")
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := realStatsCostCleanup(cleanupCtx, connection, database, schema); err != nil {
			t.Error("EXISTS migration cleanup or independent audit failed")
		}
	})
	for i, query := range []string{
		`SET search_path="` + schema + `",pg_catalog`, `SET statement_timeout='10s'`, `SET lock_timeout='2s'`,
		`CREATE TABLE users (id integer NOT NULL,created_at timestamp NOT NULL)`,
		`CREATE TABLE orders (user_id integer NOT NULL,created_at timestamp NOT NULL)`,
		`INSERT INTO users SELECT g,TIMESTAMP '2024-01-01' + g*INTERVAL '1 second' FROM generate_series(1,1000) g`,
		`INSERT INTO orders SELECT g%1000+1,TIMESTAMP '2024-01-01' + CASE WHEN g%1000+1>=10 THEN g%1000+2 ELSE 0 END * INTERVAL '1 second' FROM generate_series(0,9999) g`,
		`ANALYZE users`, `ANALYZE orders`,
	} {
		if _, err := connection.ExecContext(ctx, query); err != nil {
			t.Fatalf("EXISTS setup statement %d failed", i)
		}
	}
	var users, orders int
	if err := connection.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM users),(SELECT count(*) FROM orders)`).Scan(&users, &orders); err != nil || users != 1000 || orders != 10000 {
		t.Fatal("EXISTS fixture cardinality mismatch")
	}
	return ctx, database, connection, version
}
