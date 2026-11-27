package cost

import (
	"math"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/stretchr/testify/require"
)

func TestGroupPredicateBoundsRespectSQLComparisonDomains(t *testing.T) {
	for _, tc := range []struct {
		name, column, typ, where string
		bound                    int64
	}{
		{"unsigned high end", "customer_id", "bigint unsigned", "customer_id BETWEEN 18446744073709551613 AND 18446744073709551615", 3},
		{"signed low end", "customer_id", "bigint", "customer_id BETWEEN -9223372036854775808 AND -9223372036854775806", 3},
		{"signed range width cannot overflow", "customer_id", "bigint", "customer_id BETWEEN -9223372036854775808 AND 9223372036854775807", math.MaxInt64},
		{"strict unsigned upper end", "customer_id", "bigint unsigned", "customer_id>18446744073709551615", 0},
		{"floating equality may collapse exact decimals", "amount", "decimal(40,6)", "amount=1e18", math.MaxInt64},
		{"integer equals exact decimal", "customer_id", "bigint", "customer_id=101.0", 1},
		{"fractional comparison is not an integer interval", "customer_id", "bigint", "customer_id BETWEEN 1 AND '1e20'", math.MaxInt64},
		{"same string under case insensitive collation", "status", "varchar(32)", "status IN ('paid') AND status IN ('PAID')", 1},
		{"two IN sets exclude all integer values", "customer_id", "bigint", "customer_id IN (1,3) AND customer_id IN (2,4)", 0},
		{"NULL is a distinct grouping key", "customer_id", "bigint", "customer_id IS NULL OR customer_id IN (10,11,NULL)", 3},
		{"a parameter is not SQL NULL", "customer_id", "bigint", "customer_id <=> ?", math.MaxInt64},
		{"outer expression is not grouped by its input", "customer_id", "bigint", "ABS(customer_id)=1", math.MaxInt64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := indexmatrix.Infos(indexmatrix.ReviewCasesByPrefix("G01-A")[0])[0]
			meta := info.GetColumn(tc.column)
			meta.ColumnType = tc.typ
			if tc.column == "customer_id" {
				meta.DataType = "bigint"
			}
			meta.IsNullable = true
			info.Stats.Histograms = nil
			tables := map[string]*db.TableInfo{"orders": info}
			sql := "SELECT " + tc.column + ",COUNT(*) FROM orders WHERE " + tc.where + " GROUP BY " + tc.column
			stmt := testParseSQLToNode(t, sql)
			root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
			require.NoError(t, err)
			q, err := BuildLogicalQuery(stmt, root)
			require.NoError(t, err)
			require.Equal(t, tc.bound, groupedCardinality(q.Table, info).limit)
		})
	}
}
