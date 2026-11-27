package cost

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/stretchr/testify/require"
)

func TestEqualityAccessWithMissingInteriorPrefix(t *testing.T) {
	// In the missing-pair case, a has 100 values, b is determined by a,
	// and each (a,b) occurs with ten different c values.
	info := &db.TableInfo{Stats: &db.TableStats{TotalRows: 10000}}
	for _, tc := range []struct {
		name, predicate string
		prefixes        []int64
		width           int
		selectivity     float64
	}{
		{"missing pair", "a = 7 AND b = 7", []int64{100, 0, 1000}, 2, 1.0 / 100},
		{"same pair and a different residual column", "a = 7 AND b = 7 AND d = 3", []int64{100, 0, 1000}, 2, 1.0 / 100},
		{"complete key", "a = 7 AND b = 7 AND c = 3", []int64{100, 0, 1000}, 3, 1.0 / 1000},
		{"known pair", "a = 7 AND b = 7", []int64{100, 300, 1000}, 2, 1.0 / 300},
		{"no shorter evidence", "a = 7 AND b = 7", []int64{0, 0, 1000}, 2, COND_FILTER_EQUALITY},
		{"full-width fallback", "a = 7 AND b = 7 AND c = 3", []int64{100}, 3, 1.0 / 1000},
		{"legacy short vector", "a = 7 AND b = 7", []int64{100}, 2, 1.0 / 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			index := db.NewVirtualIndex("t", "idx", []string{"a", "b", "c"}, &db.IndexStats{
				Cardinality: 1000, PrefixCardinalities: tc.prefixes,
			})
			stmt := testParseSQLToNode(t, "SELECT a FROM t WHERE "+tc.predicate).(*parser.SelectStmt)
			conjunct := explain.ConvertToDNF(stmt.Where).Conjuncts[0]
			for _, existing := range []bool{true, false} {
				index.Exist = existing
				match := matchCompositeIndexForConjunct(conjunct, index, info)
				require.Equal(t, tc.width, match.MatchedPrefixLen)
				require.Equal(t, tc.selectivity, workIndexSelectivity(conjunct, match, info))
				require.Equal(t, tc.selectivity, calculateIndexSelectivityForConjunct(conjunct, match, info))
				require.Equal(t, tc.selectivity, calculateCompositeIndexSelectivity(match, stmt.Where, info))
			}
		})
	}
}

func TestSingleColumnEqualityWithRecoveredCompositePrefix(t *testing.T) {
	info := &db.TableInfo{Stats: &db.TableStats{Indexes: []*db.IndexStats{{
		Columns:     []*db.IndexColumn{{NameL: "a"}, {NameL: "b"}},
		Cardinality: 1000, PrefixCardinalities: []int64{0, 1000},
	}}}}
	_, known := estimateSelectivityFromIndexStats("a", info)
	require.False(t, known)
}
