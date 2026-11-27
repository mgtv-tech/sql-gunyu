package postgresql_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	workloads "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestworkload"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	pgexplain "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	pgoptimizer "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
	pgparser "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

// Preserve mysqlplanbench's outer ORDER BY contract. Window, CTE, and derived
// input order do not make the result stream ordered.
func TestSQLDiversityPlanbenchOutermostResultOrder(t *testing.T) {
	for _, tc := range []struct {
		sql  string
		want bool
	}{
		{`SELECT id FROM users`, false},
		{`SELECT id FROM users ORDER BY id`, true},
		{`SELECT ROW_NUMBER() OVER (ORDER BY id) FROM users`, false},
		{`SELECT id FROM users UNION ALL SELECT id FROM users ORDER BY id`, true},
		{`SELECT id FROM (SELECT id FROM users ORDER BY id) u`, false},
		{`WITH u AS (SELECT id FROM users ORDER BY id) SELECT id FROM u`, false},
	} {
		t.Run(tc.sql, func(t *testing.T) {
			statement, err := pgparser.Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			root := -1
			for _, block := range statement.QueryBlocks {
				if block.Origin == pgparser.QueryBlockRoot {
					root = block.ID
				}
			}
			if root < 0 {
				t.Fatal("parsed SELECT lost its root query block")
			}
			ordered := false
			for _, term := range statement.OrderByTerms {
				ordered = ordered || term.QueryBlockID == root
			}
			if ordered != tc.want {
				t.Fatalf("outer result order=%t want=%t", ordered, tc.want)
			}
		})
	}
}

// The exact representation used by the real-statistics calibration harness
// retains NULL, duplicates, column boundaries and explicit result order. Unlike
// a checksum, it permits exact comparisons without a hash-collision assumption.
func TestSQLDiversityPlanbenchResultIdentity(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})
	read := func(name string, values ...any) [][]string {
		t.Helper()
		fixture := sqlmock.NewRows([]string{"v"})
		for _, value := range values {
			switch value := value.(type) {
			case nil:
				fixture.AddRow(nil)
			case string:
				fixture.AddRow(value)
			default:
				t.Fatalf("unsupported fixture value %T", value)
			}
		}
		mock.ExpectQuery(name).WillReturnRows(fixture)
		rows, err := database.QueryContext(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		result, err := realStatsCostReadRows(rows)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	null, empty := read("null_value", nil), read("empty_value", "")
	forward, reverse := read("ordered_a", "a", "b"), read("ordered_b", "b", "a")
	duplicate := read("duplicates", "a", "a", "b")
	if reflect.DeepEqual(realStatsCostCanonicalRows(null, false), realStatsCostCanonicalRows(empty, false)) {
		t.Fatal("NULL and empty string have the same result identity")
	}
	if reflect.DeepEqual(realStatsCostCanonicalRows(forward, true), realStatsCostCanonicalRows(reverse, true)) {
		t.Fatal("ordered result identity ignored row order")
	}
	if !reflect.DeepEqual(realStatsCostCanonicalRows(forward, false), realStatsCostCanonicalRows(reverse, false)) {
		t.Fatal("unordered result identity changed with row order")
	}
	if reflect.DeepEqual(realStatsCostCanonicalRows(forward, false), realStatsCostCanonicalRows(duplicate, false)) {
		t.Fatal("result identity lost duplicate multiplicity")
	}
	if reflect.DeepEqual(realStatsCostCanonicalRows([][]string{{"a\x00b", "c"}}, false), realStatsCostCanonicalRows([][]string{{"a", "b\x00c"}}, false)) {
		t.Fatal("result identity lost column boundaries")
	}
	if !reflect.DeepEqual(forward, [][]string{{"a"}, {"b"}}) || !reflect.DeepEqual(reverse, [][]string{{"b"}, {"a"}}) {
		t.Fatal("canonicalization mutated the query results")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	mock.ExpectClose()
}

func TestSQLDiversityPlanbenchCleanupFailureIsNotSuccess(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		dropError, auditError bool
		remaining             int
	}{
		{name: "clean"},
		{name: "drop_failed", dropError: true},
		{name: "leftovers", remaining: 1},
		{name: "audit_failed", auditError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer database.Close()
			drop := mock.ExpectExec(`DROP SCHEMA "fixture" CASCADE`)
			if tc.dropError {
				drop.WillReturnError(errors.New("injected drop failure"))
			} else {
				drop.WillReturnResult(sqlmock.NewResult(0, 0))
			}
			audit := mock.ExpectQuery(`SELECT count`).WithArgs("fixture")
			if tc.auditError {
				audit.WillReturnError(errors.New("injected audit failure"))
			} else {
				audit.WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(tc.remaining))
			}
			err = realStatsCostCleanup(context.Background(), database, database, "fixture")
			if (err != nil) != (tc.dropError || tc.auditError || tc.remaining != 0) {
				t.Fatalf("cleanup failure=%v", err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSQLDiversityPlanbenchDDLQualifiesDisposableSchema(t *testing.T) {
	database, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	const schema = `odd"schema`
	mock.ExpectExec(`ANALYZE "odd""schema"."cost_test_users"`).WillReturnResult(sqlmock.NewResult(0, 0))
	if err := realStatsCostAnalyze(context.Background(), database, schema); err != nil {
		t.Fatal(err)
	}
	design := pgoptimizer.CandidateDesign{Name: "idx_city", Schema: schema, Table: "cost_test_users", AccessMethod: pgoptimizer.AccessMethodBTree, Keys: []pgoptimizer.IndexColumn{{Name: "city"}}}
	ddl, err := pgoptimizer.RenderCreateIndex(design)
	if err != nil {
		t.Fatal(err)
	}
	mock.ExpectExec(`CREATE INDEX "idx_city" ON "odd""schema"."cost_test_users" USING btree ("city" ASC NULLS LAST)`).WillReturnResult(sqlmock.NewResult(0, 0))
	if _, err := database.ExecContext(context.Background(), ddl); err != nil {
		t.Fatal(err)
	}
	mock.ExpectQuery(realStatsCostIndexCountSQL).WithArgs(schema, "idx_city").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	count, err := realStatsCostIndexCount(context.Background(), database, schema, "idx_city")
	if err != nil || count != 0 {
		t.Fatalf("schema-scoped candidate inventory=%d error=%v", count, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestSQLDiversityPlanbenchBaselineRestoreShapeAndTolerance(t *testing.T) {
	before := &pgexplain.NativePlan{Root: &pgexplain.PlanNode{NodeType: "Nested Loop", TotalCost: 100, Children: []*pgexplain.PlanNode{
		{NodeType: "Seq Scan", Schema: "fixture", Relation: "users", Alias: "u"},
		{NodeType: "Index Scan", Schema: "fixture", Relation: "orders", Alias: "o", IndexName: "orders_pkey"},
	}}}
	for _, tc := range []struct {
		name string
		cost float64
		want bool
	}{
		{"same", 100, true}, {"within_source_10_percent", 109, true}, {"outside_source_10_percent", 111, false},
		{"changed_access", 100, false}, {"changed_index", 100, false}, {"changed_schema", 100, false}, {"non_finite", math.NaN(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restored := &pgexplain.NativePlan{Root: &pgexplain.PlanNode{NodeType: before.Root.NodeType, TotalCost: tc.cost}}
			for _, child := range before.Root.Children {
				copy := *child
				restored.Root.Children = append(restored.Root.Children, &copy)
			}
			switch tc.name {
			case "changed_access":
				restored.Root.Children[1].NodeType = "Seq Scan"
			case "changed_index":
				restored.Root.Children[1].IndexName = "idx_other"
			case "changed_schema":
				restored.Root.Children[1].Schema = "other"
			}
			if got := realStatsCostBaselineRestored(before, restored); got != tc.want {
				t.Fatalf("restored=%t want=%t", got, tc.want)
			}
		})
	}
}

func TestSQLDiversityPlanbenchExistingSupportingIndexPreflight(t *testing.T) {
	design := pgoptimizer.CandidateDesign{Name: "idx_city", Schema: "fixture", Table: "users", AccessMethod: pgoptimizer.AccessMethodBTree, Keys: []pgoptimizer.IndexColumn{{Name: "city"}}}
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"different_name_same_prefix", true}, {"different_first_key", false}, {"primary", false},
		{"partial", false}, {"invalid", false}, {"other_relation", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			relation := &pgdb.Relation{Schema: "fixture", Name: "users", Indexes: []pgdb.Index{{Name: "legacy_city_status", AccessMethod: "btree", Valid: true, Ready: true, Live: true, KeyColumns: []string{"city", "status"}}}}
			switch tc.name {
			case "different_first_key":
				relation.Indexes[0].KeyColumns[0] = "status"
			case "primary":
				relation.Indexes[0].Primary = true
			case "partial":
				relation.Indexes[0].Predicate = "status = 1"
			case "invalid":
				relation.Indexes[0].Valid = false
			case "other_relation":
				relation.Schema = "other"
			}
			got := realStatsCostSupportingIndexNames(relation, design)
			if tc.want {
				if !reflect.DeepEqual(got, []string{"fixture.users.legacy_city_status"}) {
					t.Fatalf("equivalent baseline supporting index was not detected: %v", got)
				}
			} else if len(got) != 0 {
				t.Fatalf("unrelated or unproven support contaminated preflight: %v", got)
			}
		})
	}
}

// A reviewed calibration fixture must not already contain a differently named
// supporting secondary index. Prefix matching is case-sensitive for PG names;
// partial/invalid/non-B-tree indexes do not supply universal support evidence.
func realStatsCostSupportingIndexNames(relation *pgdb.Relation, design pgoptimizer.CandidateDesign) []string {
	if relation == nil || relation.Schema != design.Schema || relation.Name != design.Table || len(design.Keys) == 0 {
		return nil
	}
	var result []string
	for _, index := range relation.Indexes {
		if index.Primary || !index.Valid || !index.Ready || !index.Live || index.AccessMethod != "btree" || index.Predicate != "" || index.Expression != "" || len(index.KeyColumns) < len(design.Keys) {
			continue
		}
		matches := true
		for i, key := range design.Keys {
			matches = matches && key.Name == index.KeyColumns[i]
		}
		if matches {
			result = append(result, relation.Schema+"."+relation.Name+"."+index.Name)
		}
	}
	sort.Strings(result)
	return result
}

// This guard runs after dropping each real candidate. The source tolerance
// concerns restoration of the original plan; it is independent of either
// candidate prediction calibration (0.1..10) or the PG17 30% model gate.
func realStatsCostBaselineRestored(before, restored *pgexplain.NativePlan) bool {
	if before == nil || restored == nil || before.Root == nil || restored.Root == nil || before.Root.TotalCost <= 0 || restored.Root.TotalCost <= 0 || math.IsNaN(before.Root.TotalCost) || math.IsNaN(restored.Root.TotalCost) || math.IsInf(before.Root.TotalCost, 0) || math.IsInf(restored.Root.TotalCost, 0) || math.Abs(restored.Root.TotalCost-before.Root.TotalCost)/before.Root.TotalCost > .1 {
		return false
	}
	type shape struct {
		NodeType, Schema, Relation, Alias, Index, Direction string
		Children                                            []shape
	}
	var physicalShape func(*pgexplain.PlanNode) shape
	physicalShape = func(node *pgexplain.PlanNode) shape {
		if node == nil {
			return shape{}
		}
		result := shape{NodeType: node.NodeType, Schema: node.Schema, Relation: node.Relation, Alias: node.Alias, Index: node.IndexName, Direction: node.ScanDirection}
		for _, child := range node.Children {
			result.Children = append(result.Children, physicalShape(child))
		}
		return result
	}
	return reflect.DeepEqual(physicalShape(before.Root), physicalShape(restored.Root))
}

type realStatsCostQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type realStatsCostExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

const realStatsCostIndexCountSQL = `SELECT count(*) FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname=$2 AND c.relkind='i'`

func realStatsCostIndexCount(ctx context.Context, queryer realStatsCostQueryer, schema, name string) (int, error) {
	var count int
	err := queryer.QueryRowContext(ctx, realStatsCostIndexCountSQL, schema, name).Scan(&count)
	return count, err
}

func realStatsCostAnalyze(ctx context.Context, executor realStatsCostExecer, schema string) error {
	_, err := executor.ExecContext(ctx, `ANALYZE "`+strings.ReplaceAll(schema, `"`, `""`)+`"."cost_test_users"`)
	return err
}

func realStatsCostCleanup(ctx context.Context, executor realStatsCostExecer, audit realStatsCostQueryer, schema string) error {
	_, dropErr := executor.ExecContext(ctx, `DROP SCHEMA "`+strings.ReplaceAll(schema, `"`, `""`)+`" CASCADE`)
	var remaining int
	auditErr := audit.QueryRowContext(ctx, `SELECT count(*) FROM pg_catalog.pg_namespace WHERE nspname=$1`, schema).Scan(&remaining)
	var leftoverErr error
	if remaining != 0 {
		leftoverErr = fmt.Errorf("owned calibration schema remains after cleanup")
	}
	return errors.Join(dropErr, auditErr, leftoverErr)
}

// realStatsCostReadRows is shared with the opted-in native SQL test.
// The workload reserves DiversityNull and never seeds that literal text.
func realStatsCostReadRows(rows *sql.Rows) (result [][]string, err error) {
	defer func() {
		if closeErr := rows.Close(); err == nil && closeErr != nil {
			err = fmt.Errorf("close calibration results: %w", closeErr)
		}
	}()
	columns, err := rows.Columns()
	if err != nil {
		return nil, fmt.Errorf("read calibration columns: %w", err)
	}
	result = make([][]string, 0)
	for rows.Next() {
		values := make([]sql.NullString, len(columns))
		destinations := make([]any, len(columns))
		for i := range values {
			destinations[i] = &values[i]
		}
		if err := rows.Scan(destinations...); err != nil {
			return nil, fmt.Errorf("scan calibration result: %w", err)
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
		return nil, fmt.Errorf("read calibration rows: %w", err)
	}
	return result, nil
}

func realStatsCostCanonicalRows(input [][]string, ordered bool) []string {
	result := make([]string, len(input))
	for i, values := range input {
		copy := append([]string(nil), values...)
		for j, value := range copy {
			if number, ok := new(big.Rat).SetString(value); ok {
				copy[j] = number.RatString()
			}
		}
		encoded, _ := json.Marshal(copy) // []string is always JSON-serializable.
		result[i] = string(encoded)
	}
	if !ordered {
		sort.Strings(result)
	}
	return result
}
