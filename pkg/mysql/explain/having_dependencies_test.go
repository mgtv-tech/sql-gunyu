package explain

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	tidbparser "github.com/pingcap/tidb/pkg/parser"
	"github.com/stretchr/testify/require"
)

func TestHavingAliasesKeepPhysicalDependencies(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		want      []string
		absent    []string
	}{
		{"aggregate_alias", "SELECT sku, SUM(qty * price) AS item_total FROM order_items GROUP BY sku HAVING item_total > 10", []string{"sku", "qty", "price"}, []string{"item_total"}},
		{"count_alias", "SELECT sku, COUNT(*) AS cnt FROM order_items GROUP BY sku HAVING cnt >= 2", []string{"sku"}, []string{"cnt"}},
		{"simple_alias", "SELECT sku AS item_sku FROM order_items HAVING item_sku <> ''", []string{"sku"}, []string{"item_sku"}},
		{"nested_alias_expression", "SELECT sku, SUM(qty) AS total_qty FROM order_items GROUP BY sku HAVING ABS(total_qty) > 10 AND MAX(price) > 2", []string{"sku", "qty", "price"}, []string{"total_qty"}},
		{"qualified_physical_column", "SELECT i.sku, SUM(i.qty) AS price FROM order_items i GROUP BY i.sku, i.price HAVING i.price > 2", []string{"sku", "qty", "price"}, nil},
		{"literal_alias", "SELECT sku, 1 AS marker FROM order_items GROUP BY sku HAVING marker = 1", []string{"sku"}, []string{"marker"}},
		{"mixed_case_alias", "SELECT sku, SUM(qty) AS TotalQty FROM order_items GROUP BY sku HAVING TOTALQTY > 10", []string{"sku", "qty"}, []string{"totalqty"}},
		{"unaliased_dependency", "SELECT sku FROM order_items GROUP BY sku HAVING MAX(price) > 10", []string{"sku", "price"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, err := NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(parseSQLForTest(t, tc.sql))
			require.NoError(t, err)
			for _, name := range tc.want {
				require.True(t, root.AllColumns.Contains(name), "missing physical dependency %s", name)
			}
			for _, name := range tc.absent {
				require.False(t, root.AllColumns.Contains(name), "output alias %s is not a physical column", name)
			}
		})
	}
}

func TestHavingDependenciesDoNotCrossQueryBlocks(t *testing.T) {
	root, err := NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(parseSQLForTest(t,
		"SELECT sku, SUM(qty) AS amount FROM order_items GROUP BY sku HAVING amount > (SELECT MAX(amount) FROM orders)"))
	require.NoError(t, err)
	// Only outer-block dependencies belong to this helper. The inner amount
	// column must neither leak out nor resolve through the outer SELECT alias.
	columns := havingDependencyColumns(root)
	require.Len(t, columns, 1)
	require.Equal(t, "qty", columns[0].GetColumnNameL())
}

func BenchmarkHavingAliasDependencies(b *testing.B) {
	p := tidbparser.New()
	statements, _, err := p.Parse("SELECT sku, SUM(qty * price) AS item_total FROM order_items GROUP BY sku HAVING item_total > 10", "", "")
	if err != nil {
		b.Fatal(err)
	}
	provider := newMockColumnProvider()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		stmt := parser.ConvertTiDBStmtToCustom(statements[0])
		if _, err := NewVirtualTableBuilder().WithColumnProvider(provider).BuildVirtualTable(stmt); err != nil {
			b.Fatal(err)
		}
	}
}

func TestHavingAliasDependenciesStayInTheirRelation(t *testing.T) {
	root, err := NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(parseSQLForTest(t,
		"SELECT u.city, SUM(o.amount) AS total_amount FROM users u JOIN orders o ON o.user_id = u.id GROUP BY u.city HAVING total_amount > 10"))
	require.NoError(t, err)
	for _, table := range root.AllPhysicalTables() {
		require.False(t, table.AllColumns.Contains("total_amount"))
		require.Equal(t, table.GetAsNameL() == "o", table.AllColumns.Contains("amount"))
	}
}
