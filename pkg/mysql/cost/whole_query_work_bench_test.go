package cost

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func BenchmarkWholeQueryWorkAccounting(b *testing.B) {
	stmt, err := parser.ParseOneStmt("SELECT COUNT(*) FROM (SELECT id FROM employees WHERE score>20 UNION SELECT id FROM employees WHERE department='x') u")
	if err != nil {
		b.Fatal(err)
	}
	custom := parser.ConvertTiDBStmtToCustom(stmt)
	root, err := explain.NewVirtualTableBuilder().WithColumnProvider(correlatedSubqueryTestColumns{}).BuildVirtualTable(custom)
	if err != nil {
		b.Fatal(err)
	}
	query, err := BuildLogicalQuery(custom, root)
	if err != nil {
		b.Fatal(err)
	}
	infos := keyedTableInfos(map[string]*db.TableInfo{"employees": createTestTableInfo("employees", 100000)})
	design := NewPhysicalDesign(infos)
	for _, mode := range []struct {
		name    string
		options OptimizeOptions
	}{{"legacy", DefaultGlobalOptimizeOptions()}, {"whole_work", RecommendationOptimizeOptions()}} {
		for _, cold := range []bool{true, false} {
			name := mode.name + "/warm"
			if cold {
				name = mode.name + "/cold"
			}
			b.Run(name, func(b *testing.B) {
				backend := NewInternalWhatIfBackend(nil, infos)
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					if cold {
						backend = NewInternalWhatIfBackend(nil, infos)
					}
					plan, err := backend.Optimize(context.Background(), query, design, mode.options)
					if err != nil || !plan.Valid {
						b.Fatalf("optimization failed: %v", err)
					}
				}
			})
		}
	}
}
