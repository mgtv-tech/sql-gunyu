//go:build postgresql_integration

package postgresql_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"reflect"
	"sort"
	"testing"
	"time"

	pgtestenv "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestenv"
	workloads "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestworkload"
	pgexplain "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	pgparser "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

// TestSQLDiversityNativeSemantics plans and executes only the reviewed SELECT
// corpus against synthetic rows in an owned, rolled-back schema. The explicit
// row oracle checks NULLs, duplicates, aggregates and ordering independently of
// the analyzer and of native cost estimates.
func TestSQLDiversityNativeSemantics(t *testing.T) {
	const schema = "sql_gunyu_sql_diversity"
	dsn, _ := pgtestenv.IntegrationDSN()
	if dsn == "" {
		t.Skipf("set %s to run the PostgreSQL SQL diversity matrix", pgtestenv.IntegrationDSNEnv)
	}
	if err := pgtestenv.ValidateMutationTarget(dsn, schema, pgtestenv.AllowRemoteDDL()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	database, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open SQL diversity database failed")
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error("close SQL diversity database failed")
		}
	})
	connection, err := database.Conn(ctx)
	if err != nil {
		t.Fatal("connect SQL diversity database failed")
	}
	t.Cleanup(func() {
		if err := connection.Close(); err != nil {
			t.Error("close SQL diversity connection failed")
		}
	})
	var version string
	var versionNum int
	if err := connection.QueryRowContext(ctx, `SELECT current_setting('server_version'), current_setting('server_version_num')::int`).Scan(&version, &versionNum); err != nil {
		t.Fatal("read SQL diversity server version failed")
	}
	if err := pgtestenv.ValidateServerMajor(versionNum / 10000); err != nil {
		t.Fatal(err)
	}
	t.Logf("SQL diversity native server: PostgreSQL %s", version)
	var existing int
	if err := connection.QueryRowContext(ctx, `SELECT count(*) FROM pg_catalog.pg_namespace WHERE nspname=$1`, schema).Scan(&existing); err != nil || existing != 0 {
		t.Fatal("SQL diversity schema must be absent before setup; existing objects were not removed")
	}
	if _, err := connection.ExecContext(ctx, `BEGIN`); err != nil {
		t.Fatal("begin SQL diversity transaction failed")
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		if _, err := connection.ExecContext(cleanupCtx, `ROLLBACK`); err != nil {
			t.Error("rollback SQL diversity transaction failed")
		}
		// Audit through another connection, outside the rolled-back transaction.
		var remaining int
		if err := database.QueryRowContext(cleanupCtx, `SELECT count(*) FROM pg_catalog.pg_namespace WHERE nspname=$1`, schema).Scan(&remaining); err != nil {
			t.Error("audit SQL diversity schema failed")
		} else if remaining != 0 {
			t.Error("SQL diversity schema survived rollback")
		}
	})
	setup := []string{
		`CREATE SCHEMA "sql_gunyu_sql_diversity"`,
		`SET LOCAL search_path = "sql_gunyu_sql_diversity", pg_catalog`,
		`SET LOCAL statement_timeout = '5s'`,
		`SET LOCAL lock_timeout = '2s'`,
	}
	setup = append(setup, workloads.DiversitySetupSQL()...)
	setup = append(setup, workloads.CanonicalMigrationSetupSQL()...)
	for i, statement := range setup {
		if _, err := connection.ExecContext(ctx, statement); err != nil {
			t.Fatalf("SQL diversity setup statement %d failed: %v", i, err)
		}
	}
	// Exact counts prevent a green EXPLAIN-only run against empty tables.
	for _, table := range []struct {
		name string
		rows int
	}{
		{"pg_div_accounts", 5}, {"pg_div_orders", 11}, {"pg_div_logs", 7},
		{"pg_div_employees", 3}, {"pg_div_contractors", 2}, {"pg_div_nodes", 7},
		{"pg_mig_users", 6}, {"pg_mig_orders", 11}, {"pg_mig_logs", 7}, {"pg_mig_events", 7},
	} {
		var rows int
		if err := connection.QueryRowContext(ctx, `SELECT count(*) FROM `+table.name).Scan(&rows); err != nil || rows != table.rows {
			t.Fatalf("seed %s rows=%d want=%d, error=%v", table.name, rows, table.rows, err)
		}
		if _, err := connection.ExecContext(ctx, `ANALYZE `+table.name); err != nil {
			t.Fatalf("analyze controlled table %s: %v", table.name, err)
		}
	}
	t.Run("migration_fixture_catalog", func(t *testing.T) {
		var partitions int
		var rows float64
		if err := connection.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM pg_catalog.pg_inherits WHERE inhparent=c.oid), c.reltuples FROM pg_catalog.pg_class c WHERE c.oid='pg_mig_events'::regclass`).Scan(&partitions, &rows); err != nil || partitions != 3 || rows != 7 {
			t.Fatalf("events partition/statistics contract: partitions=%d rows=%g error=%v", partitions, rows, err)
		}
		var nullable, jsonRequired, generated bool
		if err := connection.QueryRowContext(ctx, `SELECT
		 EXISTS(SELECT 1 FROM pg_catalog.pg_attribute WHERE attrelid='pg_mig_events'::regclass AND attname='user_id' AND NOT attnotnull AND atttypid='integer'::regtype),
		 EXISTS(SELECT 1 FROM pg_catalog.pg_attribute WHERE attrelid='pg_mig_events'::regclass AND attname='payload' AND attnotnull AND atttypid='jsonb'::regtype),
		 EXISTS(SELECT 1 FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_attrdef d ON a.attrelid=d.adrelid AND a.attnum=d.adnum WHERE a.attrelid='pg_mig_events'::regclass AND a.attname='priority' AND a.attgenerated='s' AND pg_catalog.pg_get_expr(d.adbin,d.adrelid) LIKE '%payload%priority%')`).Scan(&nullable, &jsonRequired, &generated); err != nil || !nullable || !jsonRequired || !generated {
			t.Fatalf("events nullable/json/generated contract: %v/%v/%v error=%v", nullable, jsonRequired, generated, err)
		}
		var mismatches, nullUsers int
		if err := connection.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE priority IS DISTINCT FROM payload->>'priority'),count(*) FILTER(WHERE user_id IS NULL) FROM pg_mig_events`).Scan(&mismatches, &nullUsers); err != nil || mismatches != 0 || nullUsers != 1 {
			t.Fatalf("generated values/NULL seed contract: mismatches=%d nullUsers=%d error=%v", mismatches, nullUsers, err)
		}
	})
	cases := append(workloads.DiversityCases(), workloads.CanonicalMigrationCases()...)
	for _, definition := range cases {
		t.Run(definition.ID, func(t *testing.T) {
			statement, err := pgparser.Parse(definition.SQL)
			if err != nil || statement.Kind != pgparser.StatementSelect || len(statement.DMLScopes) != 0 {
				t.Fatalf("SQL diversity corpus must contain SELECT only: %v", err)
			}
			for _, cte := range statement.CTEDefinitions {
				if cte.Kind != pgparser.StatementSelect {
					t.Fatal("SQL diversity corpus contains a modifying CTE")
				}
			}
			// A savepoint prevents one native SQL error from hiding later cases.
			if _, err := connection.ExecContext(ctx, `SAVEPOINT sql_diversity_case`); err != nil {
				t.Fatal("create SQL diversity case savepoint failed")
			}
			t.Cleanup(func() {
				cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cleanupCancel()
				if _, err := connection.ExecContext(cleanupCtx, `ROLLBACK TO SAVEPOINT sql_diversity_case; RELEASE SAVEPOINT sql_diversity_case`); err != nil {
					t.Error("rollback/release SQL diversity case failed")
				}
			})
			plan, err := pgexplain.Execute(ctx, connection, definition.SQL, version)
			if err != nil {
				t.Fatalf("native EXPLAIN rejected %s: %v", definition.Source, err)
			}
			assertDiversityNativePlan(t, definition.ID, schema, plan)
			rows, err := connection.QueryContext(ctx, definition.SQL)
			if err != nil {
				t.Fatalf("execute controlled SELECT: %v", err)
			}
			got := readDiversityRows(t, rows)
			want := definition.ExpectedRows
			if !definition.Ordered {
				got, want = sortedDiversityRows(got), sortedDiversityRows(want)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("native result differs from independent oracle (%s)\ngot  %v\nwant %v", definition.Source, got, want)
			}
		})
	}
}

func assertDiversityNativePlan(t *testing.T, id, schema string, plan *pgexplain.NativePlan) {
	t.Helper()
	if plan == nil || plan.Root == nil {
		t.Fatal("native EXPLAIN returned no root")
	}
	types := map[string]bool{}
	relations := map[string]bool{}
	var walk func(*pgexplain.PlanNode)
	walk = func(node *pgexplain.PlanNode) {
		if node == nil {
			t.Fatal("native plan contains a nil child")
		}
		types[node.NodeType] = true
		if node.Relation != "" {
			relations[node.Relation] = true
		}
		if node.TotalCost < node.StartupCost || node.StartupCost < 0 || math.IsNaN(node.TotalCost) || math.IsInf(node.TotalCost, 0) || node.PlanRows < 0 {
			t.Fatalf("invalid native cost/rows at %s", node.Path)
		}
		if node.Relation != "" && node.Schema != schema {
			t.Fatalf("native relation escaped the owned schema at %s", node.Path)
		}
		for _, child := range node.Children {
			walk(child)
		}
	}
	walk(plan.Root)
	var required string
	switch id {
	case "PG-DIV-SLIDING-WINDOW", "PG-DIV-PER-GROUP-TOPN", "PG-DIV-CTE-WINDOW-UNION":
		required = "WindowAgg"
	case "PG-DIV-RECURSIVE-TREE":
		required = "Recursive Union"
	case "PG-DIV-MULTI-DISTINCT", "PG-DIV-DERIVED-HAVING", "PG-DIV-UNION-ALL-AGG":
		required = "Aggregate"
	}
	if required != "" && !types[required] {
		t.Fatalf("native plan lost required %s for %s: %v", required, id, types)
	}
	for _, contract := range workloads.CanonicalMigrationContracts() {
		if contract.ID != id {
			continue
		}
		for _, node := range contract.NativeNodes {
			if !types[node] {
				t.Errorf("native plan lost required %s for %s: %v", node, id, types)
			}
		}
	}
	if id == "PG-MIG-GCX-PART-01" && relations["pg_mig_events_late"] {
		t.Fatal("range pruning retained the out-of-range late partition")
	}
	if id == "PG-MIG-GCX-JSON-01" && (relations["pg_mig_events_early"] || relations["pg_mig_events_late"] || !relations["pg_mig_events_recent"]) {
		t.Fatalf("JSON/date predicate selected the wrong partitions: %v", relations)
	}
}

func readDiversityRows(t *testing.T, rows *sql.Rows) [][]string {
	t.Helper()
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	result := make([][]string, 0)
	for rows.Next() {
		values := make([]sql.NullString, len(columns))
		destinations := make([]any, len(columns))
		for i := range values {
			destinations[i] = &values[i]
		}
		if err := rows.Scan(destinations...); err != nil {
			t.Fatal(err)
		}
		row := make([]string, len(columns))
		for i, value := range values {
			row[i] = workloads.DiversityNull
			if value.Valid {
				row[i] = value.String
			}
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	return result
}

func sortedDiversityRows(rows [][]string) [][]string {
	result := append([][]string{}, rows...)
	sort.Slice(result, func(i, j int) bool {
		left, _ := json.Marshal(result[i])
		right, _ := json.Marshal(result[j])
		return string(left) < string(right)
	})
	return result
}
