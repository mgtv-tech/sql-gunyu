package cost

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/stretchr/testify/require"
)

func predicateCardinalityInfo() *db.TableInfo {
	info := createTestTableInfo("users", 10000)
	age := &db.Histogram{ColumnName: "age", HistogramType: "singleton", DataType: "numeric"}
	for value := 0; value < 100; value++ {
		age.Buckets = append(age.Buckets, db.HistogramBucket{LowerBound: value, UpperBound: value, Frequency: float64(value+1) / 100, DistinctCount: 1})
	}
	info.Stats.Histograms = map[string]*db.Histogram{
		"age": age,
		"city": {ColumnName: "city", HistogramType: "equi-height", DataType: "string", Buckets: []db.HistogramBucket{
			{LowerBound: "alpha-001", UpperBound: "alpha-999", Frequency: 0.7, DistinctCount: 700},
			{LowerBound: "prefix-b-001", UpperBound: "prefix-b-999", Frequency: 1, DistinctCount: 300},
		}},
	}
	return info
}

func TestPredicateCardinalityDNFMatchesExpression(t *testing.T) {
	info := predicateCardinalityInfo()
	for _, predicate := range []string{
		"age BETWEEN 40 AND 90",
		"city LIKE 'prefix-b%'",
		"city LIKE 'prefix-b%' AND age BETWEEN 40 AND 90",
		"age BETWEEN 40 AND 90 OR city LIKE 'prefix-b%'",
		"age NOT BETWEEN 40 AND 90",
		"city NOT LIKE 'prefix-b%'",
	} {
		t.Run(predicate, func(t *testing.T) {
			stmt := testParseSQLToNode(t, "SELECT age FROM users WHERE "+predicate).(*parser.SelectStmt)
			dnf := explain.ConvertToDNF(stmt.Where)
			want := estimateExprTreeSelectivity(stmt.Where, info)
			require.InDelta(t, want, estimateDNFLogicalSelectivity(dnf, info), 1e-12)
			require.InDelta(t, want, estimateDNFLogicalSelectivity(dnf.Clone(), info), 1e-12, "cloning must preserve predicate identity")
		})
	}
}

func TestPredicateCardinalitySingletonEndpoints(t *testing.T) {
	info := predicateCardinalityInfo()
	for _, tc := range []struct {
		predicate string
		want      float64
	}{
		{"age > 40", .59}, {"age >= 40", .60},
		{"age < 40", .40}, {"age <= 40", .41},
		{"age > 99", 0}, {"age < 0", 0},
		{"age BETWEEN 40 AND 90", .51},
		{"age BETWEEN 40 AND 40", .01},
		{"age BETWEEN 99 AND 99", .01},
		{"age BETWEEN 0 AND 99", 1},
		{"age BETWEEN 90 AND 40", 0},
		{"age NOT BETWEEN 40 AND 90", .49},
	} {
		t.Run(tc.predicate, func(t *testing.T) {
			stmt := testParseSQLToNode(t, "SELECT age FROM users WHERE "+tc.predicate).(*parser.SelectStmt)
			require.InDelta(t, tc.want, estimateExprTreeSelectivity(stmt.Where, info), 1e-12)
		})
	}
}

func TestPredicateCardinalityPushedJoinAccess(t *testing.T) {
	stmt := testParseSQLToNode(t, "SELECT u.id FROM users u JOIN orders o ON o.user_id=u.id WHERE u.city LIKE 'prefix-b%' AND u.age BETWEEN 40 AND 90")
	root, err := explain.NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
	require.NoError(t, err)
	info := predicateCardinalityInfo()
	infos := TableInfoMap{TableInfos: keyedTableInfos(map[string]*db.TableInfo{"users": info})}
	index := db.NewVirtualIndex("users", "candidate_age", []string{"age"}, &db.IndexStats{Cardinality: 100, PrefixCardinalities: []int64{100}})
	found := false
	for _, table := range root.AllPhysicalTables() {
		if table.GetAsNameL() != "u" {
			continue
		}
		found = true
		require.Nil(t, table.WhereExpr, "exercise the DNF-only pushdown path")
		for _, indexes := range [][]*db.VirtualIndex{nil, {index}} {
			paths := EnumerateAccessPaths(nil, indexes, table, infos, &AccessPathOptions{WholeQueryCost: true})
			require.NotEmpty(t, paths)
			for _, path := range paths {
				require.InDelta(t, 1530, path.OutputRows, 1, "physical design must not change logical filtering")
				require.Equal(t, path.OutputRows, path.CostRows)
			}
		}
	}
	require.True(t, found)
}
