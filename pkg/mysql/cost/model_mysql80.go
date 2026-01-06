package cost

import (
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
)

// 估算查询成本
// index是虚拟索引，表示即将创建的索引，用于估算索引提升查询成本
// tableStats中Indexes表示已存在索引
// table中的Ast表示表的抽象语法树
func EstimateCost80(table *explain.SQLAbstractTable, tableStats *db.TableStats,
	index *db.VirtualIndex) *QueryCost {
	cost := &QueryCost{}

	return cost
}
