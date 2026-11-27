package cost

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/stretchr/testify/require"
)

// BenchmarkSQ09Planner compares uncached planner work with identical bound
// SQL, statistics and designs. It includes subtree planning and cache-key work.
func BenchmarkSQ09Planner(b *testing.B) {
	scenarios := indexmatrix.ReviewCasesByPrefix("SQ09")
	require.Len(b, scenarios, 2)
	for _, s := range scenarios {
		tables := make(map[string]*db.TableInfo)
		for _, info := range indexmatrix.Infos(s) {
			tables[info.Meta.Name] = info
		}
		infos := keyedTableInfos(tables)
		parsed, err := parser.ParseOneStmt(s.SQL)
		require.NoError(b, err)
		stmt := parser.ConvertTiDBStmtToCustom(parsed)
		stmt.SetText(s.SQL)
		root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).
			WithCanonicalizer(relation.MustCanonicalizer(1)).
			WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
		require.NoError(b, err)
		query, err := BuildLogicalQuery(stmt, root)
		require.NoError(b, err)
		options := RecommendationOptimizeOptions()
		options.PlanConstraints = BuildPlanConstraints(root)
		baseline := NewPhysicalDesign(infos)
		for _, trial := range []struct {
			name  string
			width int
		}{{"baseline", 0}, {"orders-only", 1}, {"complete-keys", len(s.Keys)}} {
			if trial.name == "complete-keys" && s.ID == "SQ09-B" {
				continue
			}
			design := baseline.Clone()
			for _, k := range s.Keys[:trial.width] {
				info := tables[k.Table]
				index, err := info.BuildVirtualIndex(k.Table, k.Columns, false)
				require.NoError(b, err)
				design.Tables[relation.Key{Database: indexmatrix.Database, Table: k.Table}].AddedIndexes = []*db.VirtualIndex{index}
			}
			b.Run(s.ID+"/"+trial.name, func(b *testing.B) {
				ctx := context.Background()
				b.ReportAllocs()
				b.ResetTimer()
				var result *QueryPlanEstimate
				for i := 0; i < b.N; i++ {
					backend := NewInternalWhatIfBackend(nil, infos)
					result, err = backend.Optimize(ctx, query, design, options)
					if err != nil || result == nil || !result.Valid {
						b.Fatalf("cannot optimize %s: %+v %v", s.ID, result, err)
					}
				}
				b.StopTimer()
				require.EqualValues(b, 50, result.OutputRows)
			})
		}
	}
}
