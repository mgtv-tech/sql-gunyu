package optimizer

import (
	"fmt"
	"reflect"
	"testing"

	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestCatalogQueryBlockIsolation(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		want      int
	}{
		{"inner physical filter", `SELECT * FROM (SELECT id FROM users WHERE age=10) q`, 1},
		{"outer direct projection", `SELECT q.id FROM (SELECT id,age FROM users) q WHERE q.age=10`, 1},
		{"projection rename", `SELECT q.id FROM (SELECT id,age AS years FROM users) q WHERE q.years=10`, 1},
		{"CTE projection", `WITH q AS (SELECT id,age FROM users) SELECT q.id FROM q WHERE q.age=10`, 1},
		{"same spelling different table", `SELECT u.id FROM users u WHERE u.age=10 AND EXISTS(SELECT 1 FROM orders u WHERE u.id=1)`, 1},
		{"expression barrier", `SELECT q.id FROM (SELECT id,age+1 AS years FROM users) q WHERE q.years=10`, 0},
		{"limit barrier", `SELECT q.id FROM (SELECT id,age FROM users LIMIT 1) q WHERE q.age=10`, 0},
		{"aggregate barrier", `SELECT q.id FROM (SELECT id,max(age) AS age FROM users GROUP BY id) q WHERE q.age=10`, 0},
		{"materialized barrier", `WITH q AS MATERIALIZED(SELECT id,age FROM users) SELECT q.id FROM q WHERE q.age=10`, 0},
		{"union barrier", `SELECT q.id FROM(SELECT id,age FROM users UNION ALL SELECT id,age FROM orders) q WHERE q.age=10`, 0},
		{"outer join null extension", `SELECT q.id FROM(SELECT u.id,o.age FROM users u LEFT JOIN orders o ON u.id=o.id) q WHERE q.age IS NULL`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := migrationDynamicContext(t, tc.sql)
			before := *ctx.Statement
			issues := NewRegistry(whereColumnWithoutIndexRule{}).Analyze(ctx)
			if len(issues) != tc.want {
				t.Fatalf("issues=%+v want=%d", issues, tc.want)
			}
			if !reflect.DeepEqual(before, *ctx.Statement) {
				t.Fatal("changed parser facts")
			}
			if tc.want == 1 && (issues[0].Table != "users" || issues[0].Column != "age") {
				t.Fatalf("wrong lineage=%+v", issues[0])
			}
		})
	}
}
func TestCatalogNativeAliasAmbiguity(t *testing.T) {
	ctx := migrationDynamicContext(t, `SELECT u.id FROM users u WHERE u.age=10 AND EXISTS(SELECT 1 FROM users u WHERE u.id=1)`)
	ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Index Scan", Schema: "public", Relation: "users", Alias: "u", PlanRows: 1}}
	issues := NewRegistry(whereColumnWithoutIndexRule{}).Analyze(ctx)
	if len(issues) != 1 || issues[0].Column != "age" {
		t.Fatalf("same native alias in another block suppressed missing-index evidence: %+v", issues)
	}
}
func TestCompositePrefixCannotBorrowSiblingScope(t *testing.T) {
	ctx := migrationDynamicContext(t, `SELECT q.id FROM(SELECT id,city FROM users WHERE city='A') q WHERE EXISTS(SELECT 1 FROM users WHERE name='B')`)
	ctx.Relations[0].Indexes = []pgdb.Index{catalogTestIndex("btree", "name", "city")}
	issues := NewRegistry(compositeIndexLeadingColumnRule{}).Analyze(ctx)
	if len(issues) != 1 || issues[0].Table != "users" || issues[0].Column != "city" {
		t.Fatalf("prefix crossed query blocks: %+v", issues)
	}
}
func TestColumnTypeComparisonBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		want      int
	}{
		{"projection excluded", `SELECT id=created_at FROM users`, 0},
		{"same family", `SELECT id FROM users WHERE id=age`, 0},
		{"date mismatch", `SELECT id FROM users WHERE id=created_at`, 1},
		{"qualified aliases", `SELECT u.id FROM users u WHERE u.id=u.name`, 1},
		{"ambiguous column", `SELECT u.id FROM users u,orders o WHERE id=created_at`, 0},
		{"function operand", `SELECT id FROM users WHERE id=length(name)`, 0},
		{"NULL operand", `SELECT id FROM users WHERE id=NULL`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := migrationDynamicContext(t, tc.sql)
			issues := NewRegistry(predicateTypeMismatchRule{}).Analyze(ctx)
			if len(issues) != tc.want {
				t.Fatalf("issues=%+v want=%d", issues, tc.want)
			}
		})
	}
}

func BenchmarkCatalogProjectionLineage(b *testing.B) {
	for _, depth := range []int{1, 20} {
		b.Run(fmt.Sprint(depth), func(b *testing.B) {
			sqlText := `SELECT id,age FROM users`
			for i := 0; i < depth; i++ {
				sqlText = `SELECT id,age FROM (` + sqlText + `) q`
			}
			sqlText = `SELECT q.id FROM (` + sqlText + `) q WHERE q.age=10`
			statement, err := parser.Parse(sqlText)
			if err != nil {
				b.Fatal(err)
			}
			bound, err := parser.Bind(statement, []parser.RelationMetadata{{OID: 200, Schema: "public", Name: "users"}}, []string{"public"})
			if err != nil {
				b.Fatal(err)
			}
			ctx := &AnalyzeContext{Statement: statement, Bound: bound, Relations: []*pgdb.Relation{{OID: 200, Schema: "public", Name: "users", Columns: []pgdb.Column{{Name: "id", AttributeNumber: 1, TypeOID: 20}, {Name: "age", AttributeNumber: 2, TypeOID: 20}}}}}
			rule := whereColumnWithoutIndexRule{}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if issues := rule.Analyze(ctx); len(issues) != 1 {
					b.Fatalf("lost nested ownership: %+v", issues)
				}
			}
		})
	}
}
