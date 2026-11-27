package explain

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func TestExpressionSubqueryPredicateAndJoinPropagation(t *testing.T) {
	inner := "SELECT i.sku_id FROM order_items i JOIN orders x ON x.user_id = i.sku_id WHERE i.price BETWEEN 18 AND 33 AND x.amount > 50"
	for _, tc := range []struct{ name, sql string }{
		{"membership", "SELECT o.id FROM orders o WHERE o.amount > 25 AND o.user_id IN (" + inner + ")"},
		{"not_membership", "SELECT o.id FROM orders o WHERE o.user_id NOT IN (" + inner + ")"},
		{"exists", "SELECT o.id FROM orders o WHERE EXISTS (" + inner + ")"},
		{"scalar", "SELECT (" + inner + " LIMIT 1) FROM orders o WHERE o.amount > 25"},
		{"cte", "WITH c AS (" + inner + ") SELECT sku_id FROM c"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := newMockColumnProvider()
			provider.tables["order_items"] = []string{"id", "sku_id", "price"}
			vt, err := NewVirtualTableBuilder().WithColumnProvider(provider).WithDefaultDatabase("fixture").BuildVirtualTable(parseSQLForTest(t, tc.sql))
			if err != nil {
				t.Fatal(err)
			}
			seen := map[string]bool{}
			for _, pt := range vt.AllPhysicalTables() {
				alias := pt.GetAsNameL()
				if alias != "i" && alias != "x" {
					continue
				}
				seen[alias] = true
				if pt.WhereDNF == nil || len(pt.WhereDNF.Conjuncts) != 1 {
					t.Fatalf("%s lost its local predicates", alias)
				}
				want := "price"
				count := 2
				if alias == "x" {
					want, count = "amount", 1
				}
				conditions := pt.WhereDNF.Conjuncts[0].OpConditions.Data()
				if len(conditions) != count {
					t.Fatalf("%s conditions = %d, want %d without outer-block leakage or duplication", alias, len(conditions), count)
				}
				for _, op := range conditions {
					if op.ColumnL != want {
						t.Fatalf("%s received foreign predicate %s", alias, op.ColumnL)
					}
				}
				if pt.JoinLookupFields == nil || pt.JoinLookupFields.Len() != 1 {
					t.Fatalf("%s lost its join lookup key", alias)
				}
			}
			if !seen["i"] || !seen["x"] {
				t.Fatalf("missing nested relations: %v", seen)
			}
		})
	}
}

func BenchmarkExpressionSubqueryPropagation(b *testing.B) {
	const sql = "SELECT o.id FROM orders o WHERE o.amount > 25 AND o.user_id IN (SELECT i.sku FROM order_items i JOIN orders x ON x.user_id = i.sku WHERE i.price BETWEEN 18 AND 33 AND x.amount > 50)"
	provider := newMockColumnProvider()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		stmt, err := parser.ParseOneStmt(sql)
		if err != nil {
			b.Fatal(err)
		}
		_, err = NewVirtualTableBuilder().WithColumnProvider(provider).WithDefaultDatabase("fixture").BuildVirtualTable(parser.ConvertTiDBStmtToCustom(stmt))
		if err != nil {
			b.Fatal(err)
		}
	}
}

func TestExpressionSubqueryPreservesLimitBarrier(t *testing.T) {
	sql := "SELECT id FROM users WHERE id IN (SELECT d.user_id FROM (SELECT user_id, amount FROM orders LIMIT 3) d WHERE d.amount > 50)"
	vt, err := NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).WithDefaultDatabase("fixture").BuildVirtualTable(parseSQLForTest(t, sql))
	if err != nil {
		t.Fatal(err)
	}
	for _, pt := range vt.AllPhysicalTables() {
		if pt.GetRealNameL() == "orders" && pt.WhereDNF != nil && len(pt.WhereDNF.Conjuncts) != 0 {
			t.Fatal("predicate crossed the derived-table LIMIT barrier")
		}
	}
}
