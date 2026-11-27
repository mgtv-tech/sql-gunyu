//go:build postgresql_integration

package postgresql_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	pgtestenv "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestenv"
	workload "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestworkload"
	pgexplain "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	pgparser "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
	pgquery "github.com/pganalyze/pg_query_go/v6"
)

// TestNativeScenarioSemantics retains each live SQL ID and verifies
// PostgreSQL EXPLAIN, exact result multisets and real-index what-if behavior.
// Historical MySQL index adoption is not asserted for the PostgreSQL planner:
// candidate availability must not raise native cost, while an unadopted index
// must retain baseline cost. This checks non-regression, not strict benefit.
// Neither branch may alter rows, duplicates or deterministic ordering.
func TestNativeScenarioSemantics(t *testing.T) {
	const schema = "sql_gunyu_mysql_migration"
	ctx, connection, version := migrationNativeDatabase(t, schema)
	for _, group := range []string{"indexes", "rules"} {
		source, err := workload.ReadMySQLLiveScenarios("../mysql/testdata/scenarios/live/" + group + ".json")
		if err != nil {
			t.Fatal(err)
		}
		for _, scenario := range source {
			scenario := scenario
			// FORCE INDEX is a MySQL syntax/optimizer directive with no PostgreSQL
			// core equivalent; its negative (ordinary SELECT) remains in the matrix.
			if strings.Contains(scenario.Input.SQL, "FORCE INDEX") {
				continue
			}
			t.Run(scenario.ID, func(t *testing.T) {
				sqlText := strings.ReplaceAll(scenario.Input.SQL, "STRAIGHT_JOIN", "JOIN")
				sqlText = strings.ReplaceAll(sqlText, "YEAR(o.created_at)", "EXTRACT(YEAR FROM o.created_at)")
				if scenario.ID == "dynamic.live.p3-rule-subquery-materialize-negative" {
					sqlText = strings.TrimSuffix(sqlText, ")")
				}
				sqlText, ordered := migrationDeterministicSQL(t, sqlText)
				statement, err := pgparser.Parse(sqlText)
				if err != nil || statement.Kind != pgparser.StatementSelect || len(statement.DMLScopes) != 0 {
					t.Fatalf("reviewed corpus must be SELECT: %v", err)
				}
				for _, cte := range statement.CTEDefinitions {
					if cte.Kind != pgparser.StatementSelect {
						t.Fatal("modifying CTE is forbidden")
					}
				}
				if _, err := connection.ExecContext(ctx, `SAVEPOINT migration_case`); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					if _, err := connection.ExecContext(cleanupCtx, `ROLLBACK TO SAVEPOINT migration_case`); err != nil {
						t.Error("rollback migration case failed")
					}
					if _, err := connection.ExecContext(cleanupCtx, `RELEASE SAVEPOINT migration_case`); err != nil {
						t.Error("release migration case failed")
					}
				})
				// PostgreSQL refuses bigint=text instead of MySQL's numeric coercion.
				if scenario.ID == "dynamic.live.p3-rule-table-index-implicit-conversion-complex1" {
					_, err := connection.QueryContext(ctx, "EXPLAIN (FORMAT JSON) "+sqlText)
					var pgError *pgconn.PgError
					if !errors.As(err, &pgError) || pgError.Code != "42883" {
						t.Fatalf("expected undefined equality operator SQLSTATE 42883, got %v", err)
					}
					return
				}
				baseline, err := pgexplain.Execute(ctx, connection, sqlText, version)
				if err != nil {
					t.Fatalf("baseline EXPLAIN: %v", err)
				}
				migrationAssertNativePlan(t, baseline, schema)
				beforeRows, err := connection.QueryContext(ctx, sqlText)
				if err != nil {
					t.Fatalf("baseline SELECT: %v", err)
				}
				before := readDiversityRows(t, beforeRows)
				if migrationNativeExpectedEmpty(scenario.ID) {
					if len(before) != 0 {
						t.Fatalf("reviewed empty-result boundary returned %d rows", len(before))
					}
				} else if len(before) == 0 {
					t.Fatal("fixture does not exercise this SELECT: expected at least one result row")
				}
				if !ordered {
					before = sortedDiversityRows(before)
				}
				candidateName := ""
				if group == "indexes" && len(scenario.Contract.Columns) > 0 {
					candidateName = "sql_gunyu_migration_candidate"
					var columns []string
					for _, name := range scenario.Contract.Columns {
						columns = append(columns, `"`+strings.ReplaceAll(name, `"`, `""`)+`"`)
					}
					ddl := fmt.Sprintf(`CREATE INDEX %s ON %s (%s)`, candidateName, scenario.Contract.Table, strings.Join(columns, ","))
					if _, err := connection.ExecContext(ctx, ddl); err != nil {
						t.Fatalf("reviewed candidate DDL: %v", err)
					}
					var valid, ready bool
					if err := connection.QueryRowContext(ctx, `SELECT i.indisvalid,i.indisready FROM pg_catalog.pg_index i JOIN pg_catalog.pg_class c ON c.oid=i.indexrelid JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname=$2`, schema, candidateName).Scan(&valid, &ready); err != nil || !valid || !ready {
						t.Fatalf("candidate catalog valid=%t ready=%t error=%v", valid, ready, err)
					}
				}
				candidate, err := pgexplain.Execute(ctx, connection, sqlText, version)
				if err != nil {
					t.Fatalf("candidate EXPLAIN: %v", err)
				}
				migrationAssertNativePlan(t, candidate, schema)
				afterRows, err := connection.QueryContext(ctx, sqlText)
				if err != nil {
					t.Fatalf("candidate SELECT: %v", err)
				}
				after := readDiversityRows(t, afterRows)
				if !ordered {
					after = sortedDiversityRows(after)
				}
				if !reflect.DeepEqual(before, after) {
					t.Fatalf("real index changed exact result multiset: before=%d after=%d", len(before), len(after))
				}
				used := false
				migrationWalkPlan(candidate.Root, func(n *pgexplain.PlanNode) {
					if candidateName != "" && n.IndexName == candidateName {
						used = true
					}
				})
				if candidate.Root.TotalCost > baseline.Root.TotalCost {
					t.Fatalf("native candidate cost regressed: baseline=%g candidate=%g used=%t", baseline.Root.TotalCost, candidate.Root.TotalCost, used)
				}
				if candidateName != "" && !used && candidate.Root.TotalCost != baseline.Root.TotalCost {
					t.Fatalf("unadopted candidate must retain baseline: before=%g after=%g", baseline.Root.TotalCost, candidate.Root.TotalCost)
				}
				if candidateName == "" && candidate.Root.TotalCost != baseline.Root.TotalCost {
					t.Fatal("repeated unchanged evidence changed native cost")
				}
				t.Logf("rows=%d native baseline=%g candidate=%g candidate_used=%t", len(before), baseline.Root.TotalCost, candidate.Root.TotalCost, used)
			})
		}
	}
}

// Self-membership excludes every non-NULL value, and NOT IN additionally
// excludes NULL. The quoted-zero case is an intentional absent-key boundary.
// Every other valid SELECT must return rows from the reviewed fixture.
func migrationNativeExpectedEmpty(id string) bool {
	switch id {
	case "dynamic.live.p3-rule-subquery-not-in-null-minimal",
		"dynamic.live.p3-rule-subquery-not-in-null-complex2",
		"dynamic.live.p3-rule-subquery-not-in-null-negative",
		"dynamic.live.p3-rule-table-index-implicit-conversion-boundary":
		return true
	default:
		return false
	}
}

func migrationAssertNativePlan(t *testing.T, plan *pgexplain.NativePlan, schema string) {
	t.Helper()
	if plan == nil || plan.Root == nil {
		t.Fatal("missing native plan")
	}
	migrationWalkPlan(plan.Root, func(n *pgexplain.PlanNode) {
		if n.Relation != "" && n.Schema != schema {
			t.Fatalf("relation outside owned schema: %s.%s", n.Schema, n.Relation)
		}
		if n.PlanRows < 0 || n.TotalCost < 0 || math.IsNaN(n.TotalCost) || math.IsInf(n.TotalCost, 0) {
			t.Fatalf("invalid native node: %+v", n)
		}
	})
}
func migrationWalkPlan(n *pgexplain.PlanNode, visit func(*pgexplain.PlanNode)) {
	if n == nil {
		return
	}
	visit(n)
	for _, child := range n.Children {
		migrationWalkPlan(child, visit)
	}
}

func migrationNativeDatabase(t *testing.T, schema string) (context.Context, *sql.Conn, string) {
	t.Helper()
	dsn, _ := pgtestenv.IntegrationDSN()
	if dsn == "" {
		t.Skipf("set %s for native migration scenarios", pgtestenv.IntegrationDSNEnv)
	}
	if err := pgtestenv.ValidateMutationTarget(dsn, schema, pgtestenv.AllowRemoteDDL()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	database, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open migration database failed")
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error("close migration database failed")
		}
	})
	connection, err := database.Conn(ctx)
	if err != nil {
		t.Fatal("connect migration database failed")
	}
	t.Cleanup(func() {
		if err := connection.Close(); err != nil {
			t.Error("close migration connection failed")
		}
	})
	var version string
	var number, existing int
	if err := connection.QueryRowContext(ctx, `SELECT current_setting('server_version'),current_setting('server_version_num')::int`).Scan(&version, &number); err != nil {
		t.Fatal("read migration version failed")
	}
	if err := pgtestenv.ValidateServerMajor(number / 10000); err != nil {
		t.Fatal(err)
	}
	if err := connection.QueryRowContext(ctx, `SELECT count(*) FROM pg_catalog.pg_namespace WHERE nspname=$1`, schema).Scan(&existing); err != nil || existing != 0 {
		t.Fatal("migration schema must be absent before setup")
	}
	if _, err := connection.ExecContext(ctx, `BEGIN`); err != nil {
		t.Fatal("begin migration transaction failed")
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := migrationRollbackAndAudit(cleanupCtx, connection, database, schema); err != nil {
			t.Error("rollback migration schema or independent leftover audit failed")
		}
	})
	setup := []string{`CREATE SCHEMA ` + schema, `SET LOCAL search_path = ` + schema + `, pg_catalog`, `SET LOCAL statement_timeout = '10s'`, `SET LOCAL lock_timeout = '2s'`,
		`CREATE TABLE tenant(id bigint PRIMARY KEY,name text NOT NULL,region text NOT NULL)`,
		`CREATE TABLE customer(id bigint PRIMARY KEY,tenant_id bigint NOT NULL,email text,status text NOT NULL,created_at timestamp NOT NULL,note text)`,
		`CREATE TABLE orders(id bigint PRIMARY KEY,tenant_id bigint NOT NULL,customer_id bigint NOT NULL,status text NOT NULL,amount numeric(10,2) NOT NULL,created_at timestamp NOT NULL)`,
		`CREATE TABLE order_item(id bigint PRIMARY KEY,order_id bigint NOT NULL,sku text NOT NULL,qty integer NOT NULL,price numeric(10,2) NOT NULL)`,
		`CREATE TABLE payment(id bigint PRIMARY KEY,order_id bigint NOT NULL,method text NOT NULL,paid_at timestamp NOT NULL)`,
		`CREATE TABLE stale_orders(LIKE orders INCLUDING ALL)`,
		`CREATE TABLE wide_note(id bigint PRIMARY KEY,body text NOT NULL)`,
		`INSERT INTO tenant SELECT n,'tenant_'||n,CASE WHEN n%2=0 THEN 'ap-east-1' ELSE 'us-west-1' END FROM generate_series(1,50) n`,
		`INSERT INTO customer SELECT n,1+(n-1)%50,CASE WHEN n=1 THEN 'paid' WHEN n%100=0 THEN NULL ELSE 'user_'||n||'@example.com' END,CASE WHEN n%100=0 THEN 'vip' ELSE 'active' END,TIMESTAMP '2024-01-01'+((n-1)%366)*INTERVAL '1 day'+n*INTERVAL '1 second',CASE WHEN n=1 THEN 'paid' ELSE 'note_'||n END FROM generate_series(1,1000) n`,
		`INSERT INTO customer VALUES (6001,1,'unmatched@example.com','active',TIMESTAMP '2024-12-31','unmatched customer above every order id')`,
		`INSERT INTO orders SELECT n,CASE WHEN n IN (10,20) THEN 1 ELSE 1+(n-1)%50 END,1+(n-1)%1000,CASE WHEN n=42 OR n%20=1 THEN 'paid' WHEN n%20=2 THEN 'pending' ELSE 'completed' END,CASE WHEN n=80 THEN 90.00 WHEN n=1001 THEN 12000.00 ELSE 10+n%490+(n%100)*0.01 END,TIMESTAMP '2024-01-01'+((n-1)%366)*INTERVAL '1 day'+n*INTERVAL '1 second' FROM generate_series(1,5000) n`,
		`INSERT INTO order_item SELECT n,n,'sku-'||(1+(n-1)%1000),1+(n/20)%5,CASE WHEN n=21 THEN 150 ELSE 5+(n%100)*0.5 END FROM generate_series(1,5000) n`,
		`INSERT INTO payment SELECT n,n,CASE WHEN n%5=0 THEN 'alipay' ELSE 'card' END,TIMESTAMP '2024-01-01'+((n-1)%366)*INTERVAL '1 day'+n*INTERVAL '1 second' FROM generate_series(1,5000) n`,
		`INSERT INTO stale_orders SELECT * FROM orders WHERE id<=1000`,
		`INSERT INTO wide_note SELECT n,repeat('body-'||n,100) FROM generate_series(1,1000) n`,
		`CREATE INDEX sql_gunyu_customer_tenant ON customer(tenant_id)`,
		`CREATE INDEX sql_gunyu_orders_status ON orders(status)`,
		`CREATE INDEX sql_gunyu_item_order ON order_item(order_id)`,
		`CREATE INDEX sql_gunyu_payment_order ON payment(order_id)`,
	}
	for i, query := range setup {
		if _, err := connection.ExecContext(ctx, query); err != nil {
			t.Fatalf("migration seed statement %d: %v", i, err)
		}
	}
	for _, item := range []struct {
		name string
		rows int
	}{{"tenant", 50}, {"customer", 1001}, {"orders", 5000}, {"order_item", 5000}, {"payment", 5000}, {"stale_orders", 1000}, {"wide_note", 1000}} {
		var count int
		if err := connection.QueryRowContext(ctx, "SELECT count(*) FROM "+item.name).Scan(&count); err != nil || count != item.rows {
			t.Fatalf("seed %s rows=%d want=%d error=%v", item.name, count, item.rows, err)
		}
		if _, err := connection.ExecContext(ctx, "ANALYZE "+item.name); err != nil {
			t.Fatalf("analyze owned table %s: %v", item.name, err)
		}
	}
	return ctx, connection, version
}

// The migration keeps explicit ORDER BY semantics. Appending all projected
// values makes ties deterministic without changing the primary ordering. The
// one unordered scalar Top-1 source receives its physical unique id tie-break.
func migrationDeterministicSQL(t *testing.T, sqlText string) (string, bool) {
	t.Helper()
	sqlText = strings.ReplaceAll(sqlText, "WHERE o.customer_id = c.id LIMIT 1", "WHERE o.customer_id = c.id ORDER BY o.id LIMIT 1")
	tree, err := pgquery.Parse(sqlText)
	if err != nil {
		t.Fatal(err)
	}
	root := tree.GetStmts()[0].GetStmt().GetSelectStmt()
	if root == nil {
		t.Fatal("source is not SELECT")
	}
	if len(root.GetSortClause()) == 0 {
		if root.GetLimitCount() != nil || root.GetLimitOffset() != nil {
			t.Fatal("unordered outer pagination requires explicit reviewed tie-break")
		}
		return sqlText, false
	}
	var ordinals []string
	for i, target := range root.GetTargetList() {
		if target.GetResTarget().GetVal().GetColumnRef() != nil {
			for _, field := range target.GetResTarget().GetVal().GetColumnRef().GetFields() {
				if field.GetAStar() != nil {
					t.Fatal("ordered wildcard requires reviewed expanded projection")
				}
			}
		}
		ordinals = append(ordinals, fmt.Sprint(i+1))
	}
	extra, err := pgquery.Parse("SELECT 1 ORDER BY " + strings.Join(ordinals, ","))
	if err != nil {
		t.Fatal(err)
	}
	root.SortClause = append(root.SortClause, extra.GetStmts()[0].GetStmt().GetSelectStmt().GetSortClause()...)
	adapted, err := pgquery.Deparse(tree)
	if err != nil {
		t.Fatal(err)
	}
	return adapted, true
}

func TestNativeScenarioSQLAdapters(t *testing.T) {
	total, engineSpecific := 0, 0
	for _, group := range []string{"indexes", "rules"} {
		source, err := workload.ReadMySQLLiveScenarios("../mysql/testdata/scenarios/live/" + group + ".json")
		if err != nil {
			t.Fatal(err)
		}
		for _, scenario := range source {
			if strings.Contains(scenario.Input.SQL, "FORCE INDEX") {
				engineSpecific++
				continue
			}
			t.Run(scenario.ID, func(t *testing.T) {
				sqlText := strings.ReplaceAll(scenario.Input.SQL, "STRAIGHT_JOIN", "JOIN")
				sqlText = strings.ReplaceAll(sqlText, "YEAR(o.created_at)", "EXTRACT(YEAR FROM o.created_at)")
				if scenario.ID == "dynamic.live.p3-rule-subquery-materialize-negative" {
					sqlText = strings.TrimSuffix(sqlText, ")")
				}
				adapted, ordered := migrationDeterministicSQL(t, sqlText)
				statement, err := pgparser.Parse(adapted)
				if err != nil || statement.Kind != pgparser.StatementSelect || len(statement.DMLScopes) != 0 {
					t.Fatalf("unsafe adapted source: %v", err)
				}
				rootTerms := 0
				for _, term := range statement.OrderByTerms {
					if term.QueryBlockID == 0 {
						rootTerms++
					}
				}
				if ordered && rootTerms == 0 {
					t.Fatal("ordered comparison lost outer ORDER BY")
				}
				again, err := pgparser.Parse(adapted)
				if err != nil || !reflect.DeepEqual(statement, again) {
					t.Fatal("SQL adapter is not deterministic")
				}
			})
			total++
		}
	}
	if total != 138 || engineSpecific != 4 {
		t.Fatalf("native source inventory drift: adapted=%d engine-specific=%d", total, engineSpecific)
	}
}
