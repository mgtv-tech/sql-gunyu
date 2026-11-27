//go:build postgresql_integration

package postgresql_test

import (
	"context"
	"database/sql"
	"fmt"
	"math/big"
	"reflect"
	"strings"
	"testing"
	"time"

	pgtestenv "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestenv"
	workloads "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestworkload"
	pgexplain "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	pgparser "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

// TestRealStatsNativeSemantics migrates all 43 source SELECTs. Each side of
// a reviewed real-index comparison must match the independent Go row oracle.
func TestRealStatsNativeSemantics(t *testing.T) {
	const schema = "sql_gunyu_mysql_realstats"
	ctx, connection, version := realStatsMigrationDatabase(t, schema)
	for _, definition := range workloads.RealStatsMigrationCases() {
		t.Run(definition.ID, func(t *testing.T) {
			statement, err := pgparser.Parse(definition.SQL)
			if err != nil || statement.Kind != pgparser.StatementSelect || len(statement.DMLScopes) != 0 || len(statement.CTEDefinitions) != 0 {
				t.Fatalf("reviewed real-statistics corpus must contain plain SELECT only: %v", err)
			}
			if len(definition.ExpectedRows) == 0 {
				t.Fatal("real-statistics fixture must exercise every positive source query")
			}
			if _, err := connection.ExecContext(ctx, `SAVEPOINT realstats_case`); err != nil {
				t.Fatal("create real-statistics savepoint failed")
			}
			t.Cleanup(func() {
				cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if _, err := connection.ExecContext(cleanupCtx, `ROLLBACK TO SAVEPOINT realstats_case; RELEASE SAVEPOINT realstats_case`); err != nil {
					t.Error("rollback/release real-statistics case failed")
				}
			})
			var baseline *pgexplain.NativePlan
			const indexName = "sql_gunyu_realstats_candidate"
			for _, phase := range []string{"baseline", "candidate"} {
				if phase == "candidate" {
					columns := make([]string, len(definition.IndexColumns))
					if len(columns) == 0 {
						t.Fatal("source real-statistics index is missing")
					}
					for i, column := range definition.IndexColumns {
						switch column {
						case "id", "age", "city", "status", "created_at":
							columns[i] = `"` + column + `"`
						default:
							t.Fatalf("unreviewed fixture index column %q", column)
						}
					}
					if _, err := connection.ExecContext(ctx, `CREATE INDEX `+indexName+` ON cost_test_users (`+strings.Join(columns, ",")+`)`); err != nil {
						t.Fatalf("create reviewed source index: %v", err)
					}
					var ready, valid bool
					if err := connection.QueryRowContext(ctx, `SELECT indisready,indisvalid FROM pg_catalog.pg_index WHERE indexrelid=$1::regclass`, schema+"."+indexName).Scan(&ready, &valid); err != nil || !ready || !valid {
						t.Fatalf("reviewed source index not usable: ready=%t valid=%t error=%v", ready, valid, err)
					}
				}
				plan, err := pgexplain.Execute(ctx, connection, definition.SQL, version)
				if err != nil {
					t.Fatalf("%s native EXPLAIN: %v", phase, err)
				}
				migrationAssertNativePlan(t, plan, schema)
				nodes, used := map[string]bool{}, false
				migrationWalkPlan(plan.Root, func(node *pgexplain.PlanNode) {
					nodes[node.NodeType] = true
					if node.Relation != "" && node.Relation != "cost_test_users" {
						t.Fatalf("native plan escaped reviewed table: %s", node.Relation)
					}
					used = used || node.IndexName == indexName
				})
				for _, required := range definition.NativeNodes {
					if !nodes[required] {
						t.Fatalf("%s native plan lost required %s", phase, required)
					}
				}
				rows, err := connection.QueryContext(ctx, definition.SQL)
				if err != nil {
					t.Fatalf("%s reviewed SELECT: %v", phase, err)
				}
				got, want := realStatsNormalizeRows(readDiversityRows(t, rows)), realStatsNormalizeRows(definition.ExpectedRows)
				if !definition.Ordered {
					got, want = sortedDiversityRows(got), sortedDiversityRows(want)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("%s result differs from independent oracle: %s", phase, realStatsRowDifference(got, want))
				}
				if phase == "baseline" {
					baseline = plan
					continue
				}
				if plan.Root.TotalCost > baseline.Root.TotalCost || !used && plan.Root.TotalCost != baseline.Root.TotalCost {
					t.Fatalf("native candidate cost regressed or unused index changed cost: baseline=%g candidate=%g used=%t", baseline.Root.TotalCost, plan.Root.TotalCost, used)
				}
				t.Logf("rows=%d native baseline=%g candidate=%g candidate_used=%t", len(got), baseline.Root.TotalCost, plan.Root.TotalCost, used)
			}
		})
	}
}

// PostgreSQL numeric output scale can differ without changing the exact value.
// Normalize finite decimal strings as rationals; NULL, city and timestamp values
// remain distinct. This is exact equality, not a floating-point tolerance.
func realStatsNormalizeRows(rows [][]string) [][]string {
	result := make([][]string, len(rows))
	for i, row := range rows {
		result[i] = append([]string(nil), row...)
		for j, value := range row {
			if number, ok := new(big.Rat).SetString(value); ok {
				result[i][j] = number.RatString()
			}
		}
	}
	return result
}

func realStatsRowDifference(got, want [][]string) string {
	if len(got) != len(want) {
		return fmt.Sprintf("row count got=%d want=%d", len(got), len(want))
	}
	for i := range got {
		if !reflect.DeepEqual(got[i], want[i]) {
			return fmt.Sprintf("row %d got=%v want=%v", i, got[i], want[i])
		}
	}
	return "row container mismatch"
}

func realStatsMigrationDatabase(t *testing.T, schema string) (context.Context, *sql.Conn, string) {
	t.Helper()
	dsn, _ := pgtestenv.IntegrationDSN()
	if dsn == "" {
		t.Skipf("set %s for the real-statistics SQL migration", pgtestenv.IntegrationDSNEnv)
	}
	if err := pgtestenv.ValidateMutationTarget(dsn, schema, pgtestenv.AllowRemoteDDL()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	database, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open real-statistics database failed")
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error("close real-statistics database failed")
		}
	})
	connection, err := database.Conn(ctx)
	if err != nil {
		t.Fatal("connect real-statistics database failed")
	}
	t.Cleanup(func() {
		if err := connection.Close(); err != nil {
			t.Error("close real-statistics connection failed")
		}
	})
	var version string
	var number, existing int
	if err := connection.QueryRowContext(ctx, `SELECT current_setting('server_version'), current_setting('server_version_num')::int`).Scan(&version, &number); err != nil {
		t.Fatal("read real-statistics server version failed")
	}
	if err := pgtestenv.ValidateServerMajor(number / 10000); err != nil {
		t.Fatal(err)
	}
	if err := connection.QueryRowContext(ctx, `SELECT count(*) FROM pg_catalog.pg_namespace WHERE nspname=$1`, schema).Scan(&existing); err != nil || existing != 0 {
		t.Fatal("real-statistics schema must be absent before setup")
	}
	if _, err := connection.ExecContext(ctx, `BEGIN`); err != nil {
		t.Fatal("begin real-statistics transaction failed")
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := migrationRollbackAndAudit(cleanupCtx, connection, database, schema); err != nil {
			t.Error("real-statistics rollback or independent leftover audit failed")
		}
	})
	setup := []string{`CREATE SCHEMA ` + schema, `SET LOCAL search_path=` + schema + `,pg_catalog`, `SET LOCAL timezone='UTC'`, `SET LOCAL statement_timeout='10s'`, `SET LOCAL lock_timeout='2s'`}
	setup = append(setup, workloads.RealStatsMigrationSetupSQL()...)
	setup = append(setup, `ANALYZE cost_test_users`)
	for i, query := range setup {
		if _, err := connection.ExecContext(ctx, query); err != nil {
			t.Fatalf("real-statistics setup statement %d: %v", i, err)
		}
	}
	var count int
	var estimated float64
	if err := connection.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM cost_test_users),reltuples FROM pg_catalog.pg_class WHERE oid='cost_test_users'::regclass`).Scan(&count, &estimated); err != nil || count != workloads.RealStatsMigrationSeedCount() || estimated != float64(count) {
		t.Fatalf("real-statistics seed/ANALYZE: count=%d estimated=%g error=%v", count, estimated, err)
	}
	t.Logf("PostgreSQL %s seeded_rows=%d", version, count)
	return ctx, connection, version
}
