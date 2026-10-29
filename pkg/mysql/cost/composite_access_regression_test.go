package cost

import (
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	"github.com/stretchr/testify/require"
)

func TestCompositeAccessBoundaries(t *testing.T) {
	info := createTestTableInfo("users", 10000)
	for _, tc := range []struct {
		name, predicate string
		prefix, usable  int
		rangeColumn     string
	}{
		{"equality_then_combined_range", "age = 25 AND city >= 'a' AND city < 'z' AND name = 'x'", 1, 2, "city"},
		{"gap_keeps_suffix_residual", "age = 25 AND name = 'x'", 1, 1, ""},
		{"range_stops_prefix", "age > 25 AND city = 'x'", 0, 1, "age"},
		{"function_is_not_raw_key", "ABS(age) = 25", 0, 0, ""},
		{"cast_is_not_raw_key", "CAST(age AS CHAR) = '25'", 0, 0, ""},
		{"collation_is_not_raw_key", "city COLLATE utf8mb4_bin = 'x'", 0, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stmt := testParseSQLToNode(t, "SELECT age FROM users WHERE "+tc.predicate).(*parser.SelectStmt)
			conjunct := explain.ConvertToDNF(stmt.Where).Conjuncts[0]
			for _, existing := range []bool{false, true} {
				index := db.NewVirtualIndex("users", "idx_access", []string{"age", "city", "name"}, &db.IndexStats{})
				index.Exist = existing
				match := matchCompositeIndexForConjunct(conjunct, index, info)
				require.Equal(t, tc.prefix, match.MatchedPrefixLen)
				require.Equal(t, tc.usable, match.TotalUsableColumns)
				require.Equal(t, tc.rangeColumn, match.RangeColumn)
			}
		})
	}
}
func TestRangeEndpointOrder(t *testing.T) {
	info := createTestTableInfo("users", 10000)
	info.Stats.Columns = []*db.ColumnStats{{Name: "age", DataType: "int", DistinctCount: 100, MinValue: int64(1), MaxValue: int64(100)}}
	info.Stats.InitColumnsMap()
	for _, existing := range []bool{false, true} {
		index := db.NewVirtualIndex("users", "idx_age", []string{"age"}, &db.IndexStats{})
		index.Exist = existing
		estimate := func(predicate string) float64 {
			stmt := testParseSQLToNode(t, "SELECT age FROM users WHERE "+predicate).(*parser.SelectStmt)
			dnf := explain.ConvertToDNF(stmt.Where)
			return estimateRangeSelectivityForIndexConjunct(dnf.Conjuncts[0], "age", info, index)
		}
		expected := estimate("age > 20 AND age < 30")
		for _, predicate := range []string{
			"age >= 20 AND age > 20 AND age <= 30 AND age < 30",
			"age < 30 AND age <= 30 AND age > 20 AND age >= 20",
			"age BETWEEN 20 AND 30 AND age > 20 AND age < 30",
			"20 < age AND 30 > age",
		} {
			require.InDelta(t, expected, estimate(predicate), 1e-12, "existing=%v predicate=%s", existing, predicate)
		}
	}
}
