package cost

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
)

func TestEnumerateAccessPathsKeepsTableAndIndexCandidates(t *testing.T) {
	table := buildAccessPathTestTable(t, "SELECT id FROM users WHERE age = 25")
	info := createTestTableInfo("users", 10000)
	index := db.NewVirtualIndex("users", "idx_age", []string{"age"}, &db.IndexStats{
		Name: "idx_age", Cardinality: 100, PrefixCardinalities: []int64{100}, TreeHeight: 2,
	})

	paths := EnumerateAccessPaths(nil, []*db.VirtualIndex{index}, table,
		TableInfoMap{TableInfos: keyedTableInfos(map[string]*db.TableInfo{"users": info})}, nil)
	require.NotEmpty(t, paths)

	methods := make(map[AccessMethod]bool)
	for _, path := range paths {
		methods[path.AccessMethod] = true
	}
	assert.True(t, methods[AccessMethodTableScan], "baseline table scan must remain legal")
	assert.True(t, methods[AccessMethodIndexRef] || methods[AccessMethodIndexRangeScan] || methods[AccessMethodConstRow],
		"predicate index path should be enumerated independently")
}

func TestEnumerateAccessPathsDNFOverflowIsConservative(t *testing.T) {
	table := buildAccessPathTestTable(t, "SELECT id FROM users WHERE age = 25")
	require.NotNil(t, table.WhereDNF)
	table.WhereDNF.Overflow = true
	info := createTestTableInfo("users", 10000)
	index := db.NewVirtualIndex("users", "idx_age", []string{"age"}, &db.IndexStats{
		Name: "idx_age", Cardinality: 100, PrefixCardinalities: []int64{100}, TreeHeight: 2,
	})

	paths := EnumerateAccessPaths(nil, []*db.VirtualIndex{index}, table,
		TableInfoMap{TableInfos: keyedTableInfos(map[string]*db.TableInfo{"users": info})}, nil)
	require.Len(t, paths, 1)
	assert.Equal(t, AccessMethodTableScan, paths[0].AccessMethod)
	assert.NotEmpty(t, paths[0].Warnings)
}

func buildAccessPathTestTable(t *testing.T, sql string) *explain.VirtualTable {
	t.Helper()
	stmt := testParseSQLToNode(t, sql)
	explainResult := parseExplainJSON(t, `{
  "query_block": {
    "select_id": 1,
    "cost_info": {"query_cost": "100.00"},
    "table": {
      "table_name": "users",
      "access_type": "ALL",
      "rows_examined_per_scan": 10000,
      "rows_produced_per_join": 1000,
      "filtered": "10.00",
      "cost_info": {"read_cost": "90.00", "eval_cost": "10.00", "prefix_cost": "100.00"}
    }
  }
}`)
	table, err := explain.AnalyzeExplainToVirtualTable(stmt, explainResult, newMockColumnProvider())
	require.NoError(t, err)
	return table
}
