package cost

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func BenchmarkPositiveInCost(b *testing.B) {
	for _, listSize := range []int{4, 128} {
		b.Run(strconv.Itoa(listSize), func(b *testing.B) {
			values := make([]string, listSize)
			for i := range values {
				values[i] = strconv.Itoa(i + 1)
			}
			sql := "SELECT age FROM users WHERE age IN (" + strings.Join(values, ",") + ",NULL) AND city >= 'c'"
			stmt, err := parser.ParseOneStmt(sql)
			if err != nil {
				b.Fatal(err)
			}
			where := parser.ConvertTiDBStmtToCustom(stmt).(*parser.SelectStmt).Where
			conjunct := explain.ConvertToDNF(where).Conjuncts[0]
			info := createTestTableInfo("users", 10000)
			index := db.NewVirtualIndex("users", "idx_access", []string{"age", "city"}, &db.IndexStats{})
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if estimateExprTreeSelectivity(where, info) <= 0 ||
					matchCompositeIndexForConjunct(conjunct, index, info).TotalUsableColumns == 0 {
					b.Fatal("missing estimate")
				}
			}
		})
	}
}

func BenchmarkAccessEvidence(b *testing.B) {
	for _, terms := range []int{2, 32, 128} {
		b.Run(fmt.Sprintf("terms_%d", terms), func(b *testing.B) {
			sql := "SELECT u.age FROM users u JOIN orders o ON o.user_id = u.id WHERE u.age > 10"
			for i := 1; i < terms; i++ {
				sql += fmt.Sprintf(" AND u.age < %d", 100+i)
			}
			build := func() *explain.VirtualTable {
				stmt, err := parser.ParseOneStmt(sql)
				if err != nil {
					b.Fatal(err)
				}
				node, err := explain.NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(parser.ConvertTiDBStmtToCustom(stmt))
				if err != nil {
					b.Fatal(err)
				}
				return node
			}
			b.Run("build", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					build()
				}
			})
			node := build().AllPhysicalTables()[0]
			table := &LogicalTable{Alias: "u", RealName: "users", Node: node}
			backend := NewInternalWhatIfBackend(nil, nil)
			design := NewPhysicalDesign(nil)
			b.Run("cache_identity", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					backend.joinAccessPathCacheKey(table, design, nil)
				}
			})
		})
	}
}
func BenchmarkJoinAccessAlternatives(b *testing.B) {
	stmt, err := parser.ParseOneStmt("SELECT u.city FROM users u JOIN orders o ON u.id = o.user_id WHERE u.age > 95 AND u.age < 100")
	if err != nil {
		b.Fatal(err)
	}
	custom := parser.ConvertTiDBStmtToCustom(stmt)
	root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase("test").WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(custom)
	if err != nil {
		b.Fatal(err)
	}
	query, err := BuildLogicalQuery(custom, root)
	if err != nil {
		b.Fatal(err)
	}
	users := createTestTableInfo("users", 100000)
	users.Stats.Columns = []*db.ColumnStats{
		{Name: "age", DataType: "int", DistinctCount: 100, MinValue: int64(1), MaxValue: int64(100)},
		{Name: "id", DataType: "int", DistinctCount: 100000},
	}
	users.Stats.InitColumnsMap()
	orders := createTestTableInfo("orders", 10000)
	orders.Stats.Columns = []*db.ColumnStats{{Name: "user_id", DataType: "int", DistinctCount: 1000}}
	orders.Stats.InitColumnsMap()
	infos := keyedTableInfos(map[string]*db.TableInfo{"users": users, "orders": orders})
	for _, candidate := range []bool{false, true} {
		b.Run(fmt.Sprintf("candidate_%t", candidate), func(b *testing.B) {
			design := NewPhysicalDesign(infos)
			if candidate {
				design.Tables[tableKey("users")].AddedIndexes = []*db.VirtualIndex{db.NewVirtualIndex("users", "idx_age", []string{"age"},
					&db.IndexStats{Cardinality: 100, PrefixCardinalities: []int64{100}})}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				plan, err := NewInternalWhatIfBackend(nil, infos).Optimize(context.Background(), query, design, DefaultGlobalOptimizeOptions())
				if err != nil || plan == nil || !plan.Valid {
					b.Fatalf("invalid benchmark plan: %v", err)
				}
			}
		})
	}
}
