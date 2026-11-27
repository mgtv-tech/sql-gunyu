package cost

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/stretchr/testify/require"
)

func TestWorkCacheIsolatedFromDisplayCost(t *testing.T) {
	info := workAccessSkewInfo()
	infos := keyedTableInfos(map[string]*db.TableInfo{"users": info})
	backend := NewInternalWhatIfBackend(nil, infos)
	design := NewPhysicalDesign(infos)
	design.Tables[tableKey("users")].AddedIndexes = []*db.VirtualIndex{db.NewVirtualIndex("users", "idx_age", []string{"age"}, &db.IndexStats{Cardinality: 2, PrefixCardinalities: []int64{2}, KeyLength: 4})}
	table := &LogicalTable{Alias: "users", RealName: "users", Relation: tableKey("users"), Node: buildAccessPathTestTable(t, "SELECT age FROM users WHERE age=1")}
	for i := 0; i < 3; i++ {
		for _, work := range []bool{false, true} {
			options := DefaultGlobalOptimizeOptions()
			options.WholeQueryCost = work
			entry, err := backend.estimateJoinBaseTable(context.Background(), table, design, nil, options)
			require.NoError(t, err)
			want := int64(1500)
			if work {
				want = 100
			}
			require.Equal(t, want, entry.plan.RowsExamined)
		}
	}
}
func TestWorkCoveringUsesStoredLeafWidth(t *testing.T) {
	info := workAccessSkewInfo()
	index := db.NewVirtualIndex("users", "idx_age", []string{"age"}, &db.IndexStats{Cardinality: 2, PrefixCardinalities: []int64{2}, LeafPages: 3, KeyLength: 1000})
	table := buildAccessPathTestTable(t, "SELECT age FROM users WHERE age=0")
	paths := EnumerateAccessPaths(nil, []*db.VirtualIndex{index}, table, TableInfoMap{TableInfos: keyedTableInfos(map[string]*db.TableInfo{"users": info})}, &AccessPathOptions{WholeQueryCost: true})
	require.Equal(t, "idx_age", BestAccessPath(paths).IndexUsed)
	require.Equal(t, int64(1000), index.Statistics.KeyLength, "shared index statistics must not be modified")
	work := NewCostContext(nil)
	work.wholeQueryCost = true
	require.Less(t, workIndexReadCost(work, index, info, 1900), indexOnlyReadCost80(work, index, 1900))
}
func TestWorkIntersectsBoundsWithoutDroppingResiduals(t *testing.T) {
	info := createTestTableInfo("users", 10000)
	info.Stats.Columns = []*db.ColumnStats{{Name: "age", DataType: "int", DistinctCount: 100, MinValue: 0, MaxValue: 99}, {Name: "city", DataType: "int", DistinctCount: 2}}
	info.Stats.InitColumnsMap()
	page := &db.PageSample{}
	for i := 0; i < 1000; i++ {
		page.Rows = append(page.Rows, map[string]any{"age": i % 100, "city": i % 2})
	}
	info.Stats.PageSamples = []*db.PageSample{page}
	for _, predicate := range []string{"age>=10 AND age<22 AND city=1", "city=1 AND age<22 AND age>=10"} {
		table := buildAccessPathTestTable(t, "SELECT age FROM users WHERE "+predicate)
		paths := EnumerateAccessPaths(nil, nil, table, TableInfoMap{TableInfos: keyedTableInfos(map[string]*db.TableInfo{"users": info})}, &AccessPathOptions{WholeQueryCost: true})
		require.InDelta(t, 600, paths[0].OutputRows, 1, "range intersection must retain the independent residual")
		require.Equal(t, paths[0].OutputRows, paths[0].CostRows)
	}
}
func workAccessSkewInfo() *db.TableInfo {
	info := createTestTableInfo("users", 2000)
	info.Stats.Columns = []*db.ColumnStats{{Name: "age", DataType: "int", DistinctCount: 2, MinValue: 0, MaxValue: 1}}
	info.Stats.InitColumnsMap()
	page := &db.PageSample{}
	for i := 0; i < 2000; i++ {
		age := 0
		if i%20 == 0 {
			age = 1
		}
		page.Rows = append(page.Rows, map[string]any{"age": age})
	}
	info.Stats.PageSamples = []*db.PageSample{page}
	return info
}
func TestWorkAccessUsesSkewAndRetainsBroadPaths(t *testing.T) {
	for _, tc := range []struct {
		predicate string
		rows      int64
	}{{"age=1", 100}, {"age=0", 1900}} {
		t.Run(tc.predicate, func(t *testing.T) {
			info := workAccessSkewInfo()
			index := db.NewVirtualIndex("users", "idx_age", []string{"age"}, &db.IndexStats{Cardinality: 2, PrefixCardinalities: []int64{2}, KeyLength: 4})
			table := buildAccessPathTestTable(t, "SELECT age FROM users WHERE "+tc.predicate)
			for _, existing := range []bool{false, true} {
				index.Exist = existing
				paths := EnumerateAccessPaths(nil, []*db.VirtualIndex{index}, table, TableInfoMap{TableInfos: keyedTableInfos(map[string]*db.TableInfo{"users": info})}, &AccessPathOptions{WholeQueryCost: true})
				found := false
				for _, path := range paths {
					require.Equal(t, path.OutputRows, path.CostRows, "downstream work must use filtered output for every design")
					if path.IndexUsed == index.Name && path.AccessMethod == AccessMethodIndexRef {
						found = true
						require.Equal(t, tc.rows, path.RowsExamined)
					}
				}
				require.True(t, found, "legal broad access must reach cost comparison")
			}
		})
	}
}
func TestLogicalRowsStayWithinBase(t *testing.T) {
	info := createTestTableInfo("users", 2000)
	info.Stats.Columns = []*db.ColumnStats{{Name: "age", DataType: "int", DistinctCount: 2000, MinValue: 1, MaxValue: 2000}}
	info.Stats.InitColumnsMap()
	for _, predicate := range []string{"age>=1", "age<=2000"} {
		table := buildAccessPathTestTable(t, "SELECT age FROM users WHERE "+predicate)
		require.Equal(t, int64(2000), estimateVirtualTableOutputRows(table, info), predicate)
	}
}
