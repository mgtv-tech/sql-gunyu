package explain

import (
	"fmt"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

// VirtualTableBuilder 虚拟表构建器
type VirtualTableBuilder struct {
	// ColumnProvider 提供表的列信息，用于展开 SELECT *
	ColumnProvider parser.TableInfoProvider

	// RequestDefaultDatabase is applied only to unqualified physical tables.
	RequestDefaultDatabase string

	// Canonicalizer is the request-frozen identifier canonicalizer.
	Canonicalizer    relation.Canonicalizer
	canonicalizerErr error
	relationErr      error

	// LowerCase 是否小写表名。保留用于兼容旧调用；新代码应配置 Canonicalizer。
	LowerCase bool

	// currentQueryBlockID tracks the SELECT containing newly built relations.
	currentQueryBlockID int
	nextQueryBlockID    int
	usedQueryBlockIDs   map[int]bool

	// 内部计数器，用于生成唯一名称
	counter int

	// joinIDSeq JOIN 子句计数器，为每个 JOIN 分配唯一 ID
	joinIDSeq int

	// cteScope CTE 名称作用域，用于在 FROM 中识别 CTE 引用
	// key: CTE 名称（小写），value: CTE 定义体的 VirtualTable
	cteScope map[string]*VirtualTable

	// resolvedSelects tracks SELECT statements that have already gone through
	// fix_fields-style name resolution to avoid duplicate resolver runs.
	resolvedSelects map[*parser.SelectStmt]struct{}
}

func AnalyzeExplainToVirtualTable(node parser.StmtNode, explainJson ExplainResult, tableInfo parser.TableInfoProvider) (*VirtualTable, error) {
	virtualTable, err := NewVirtualTableBuilder().WithColumnProvider(tableInfo).BuildVirtualTable(node)
	if err != nil {
		return nil, err
	}
	virtualTable.MapToExplain(explainJson)
	return virtualTable, nil
}

// ==============================================================================
// tableAccessEntry 表访问条目，用于按顺序匹配同名表
// ==============================================================================

// tableAccessEntry 表访问条目
// 使用切片存储而非 map，支持同名表的按顺序匹配
type tableAccessEntry struct {
	tableName string              // 表名（EXPLAIN 中的 table_name，通常是别名）
	access    *ExplainTableAccess // 表访问信息
	used      bool                // 标记是否已被匹配使用，避免重复分配
}

// tableAccessList 表访问列表
type tableAccessList struct {
	entries []*tableAccessEntry
}

// newTableAccessList 创建新的表访问列表
func newTableAccessList() *tableAccessList {
	return &tableAccessList{
		entries: make([]*tableAccessEntry, 0),
	}
}

// add 添加表访问条目
func (l *tableAccessList) add(tableName string, access *ExplainTableAccess) {
	if tableName == "" || access == nil {
		return
	}
	l.entries = append(l.entries, &tableAccessEntry{
		tableName: tableName,
		access:    access,
		used:      false,
	})
}

// findAndMark 查找并标记表访问条目
// 按顺序查找第一个未使用且名称匹配的条目
// 找到后标记为已使用，返回对应的 ExplainTableAccess
func (l *tableAccessList) findAndMark(name string) *ExplainTableAccess {
	if name == "" {
		return nil
	}
	for _, entry := range l.entries {
		if !entry.used && entry.tableName == name {
			entry.used = true
			return entry.access
		}
	}
	return nil
}

func (l *tableAccessList) findAndMarkByName(nameL string, realNameL string) *ExplainTableAccess {
	table := l.findAndMark(nameL)
	if table != nil {
		return table
	}
	table = l.findAndMark(realNameL)
	return table
}

// find 查找表访问条目（不标记为已使用）
// 用于只读查询场景，如 tryBindCostFromTableAccessList
func (l *tableAccessList) find(name string) *ExplainTableAccess {
	if name == "" {
		return nil
	}
	for _, entry := range l.entries {
		if entry.tableName == name {
			return entry.access
		}
	}
	return nil
}

// clone 克隆表访问列表（重置 used 标记）
// 用于子查询需要独立匹配状态的场景
func (l *tableAccessList) clone() *tableAccessList {
	newList := newTableAccessList()
	for _, entry := range l.entries {
		newList.entries = append(newList.entries, &tableAccessEntry{
			tableName: entry.tableName,
			access:    entry.access,
			used:      false, // 重置为未使用
		})
	}
	return newList
}

// merge 合并另一个列表的条目（不覆盖已存在的表名）
// 用于子查询继承父查询的表访问信息
func (l *tableAccessList) merge(other *tableAccessList) {
	if other == nil {
		return
	}
	// 构建已存在的表名集合
	existing := make(map[string]bool)
	for _, entry := range l.entries {
		existing[entry.tableName] = true
	}
	// 添加不存在的条目
	for _, entry := range other.entries {
		if !existing[entry.tableName] {
			l.entries = append(l.entries, &tableAccessEntry{
				tableName: entry.tableName,
				access:    entry.access,
				used:      false,
			})
		}
	}
}

// collectTableAccessListFromQB 从 ExplainQueryBlock 收集表访问信息到列表
// 按 EXPLAIN 中出现的顺序收集，支持同名表的按顺序匹配
// 如果 Table 的 CostInfo 中的 QueryCost 为空，则使用 QueryBlock 的 CostInfo 的 QueryCost 填充
func collectTableAccessListFromQB(qb *ExplainQueryBlock) *tableAccessList {
	list := newTableAccessList()
	if qb == nil {
		return list
	}

	// 获取 QueryBlock 级别的 QueryCost，用于填充 Table 级别的空 QueryCost
	var qbQueryCost float64
	if qb.CostInfo != nil {
		qbQueryCost = qb.CostInfo.QueryCost
	}

	// 1. 直接的 table 访问
	if qb.Table != nil && qb.Table.TableName != "" {
		fillTableAccessQueryCost(qb.Table, qbQueryCost)
		list.add(qb.Table.TableName, qb.Table)
	}

	// 2. nested_loop 中的表（按顺序）
	for _, item := range qb.NestedLoop {
		if item.Table != nil && item.Table.TableName != "" {
			fillTableAccessQueryCost(item.Table, qbQueryCost)
			list.add(item.Table.TableName, item.Table)
		}
		if item.DuplicatesRemoval != nil {
			collectFromDuplicatesRemovalToList(item.DuplicatesRemoval, list, qbQueryCost)
		}
	}

	// 3. ordering_operation 中的表
	if qb.OrderingOperation != nil {
		collectFromOrderingOperationToList(qb.OrderingOperation, list, qbQueryCost)
	}

	// 4. grouping_operation 中的表
	if qb.GroupingOperation != nil {
		collectFromGroupingOperationToList(qb.GroupingOperation, list, qbQueryCost)
	}

	// 5. windowing 中的表
	if qb.WindowingOperation != nil {
		collectFromWindowingOperationToList(qb.WindowingOperation, list, qbQueryCost)
	}

	// 6. duplicates_removal 中的表
	if qb.DuplicatesRemoval != nil {
		collectFromDuplicatesRemovalToList(qb.DuplicatesRemoval, list, qbQueryCost)
	}

	// 7. buffer_result 中的表
	if qb.BufferResult != nil {
		collectFromBufferResultToList(qb.BufferResult, list, qbQueryCost)
	}

	return list
}

// fillTableAccessQueryCost 如果 Table 的 CostInfo 为空或 QueryCost 为 0，则用 fallback 值填充
func fillTableAccessQueryCost(ta *ExplainTableAccess, fallbackQueryCost float64) {
	if ta == nil || fallbackQueryCost == 0 {
		return
	}
	if ta.CostInfo == nil {
		ta.CostInfo = &ExplainCostInfo{QueryCost: fallbackQueryCost}
	} else if ta.CostInfo.QueryCost == 0 {
		ta.CostInfo.QueryCost = fallbackQueryCost
	}
}

// collectFromOrderingOperationToList 从 OrderingOperation 收集表访问信息到列表
func collectFromOrderingOperationToList(op *ExplainOrderingOperation, list *tableAccessList, qbQueryCost float64) {
	if op == nil {
		return
	}
	if op.Table != nil && op.Table.TableName != "" {
		fillTableAccessQueryCost(op.Table, qbQueryCost)
		list.add(op.Table.TableName, op.Table)
	}
	for _, item := range op.NestedLoop {
		if item.Table != nil && item.Table.TableName != "" {
			fillTableAccessQueryCost(item.Table, qbQueryCost)
			list.add(item.Table.TableName, item.Table)
		}
		if item.DuplicatesRemoval != nil {
			collectFromDuplicatesRemovalToList(item.DuplicatesRemoval, list, qbQueryCost)
		}
	}
	if op.WindowingOperation != nil {
		collectFromWindowingOperationToList(op.WindowingOperation, list, qbQueryCost)
	}
	if op.GroupingOperation != nil {
		collectFromGroupingOperationToList(op.GroupingOperation, list, qbQueryCost)
	}
	if op.DuplicatesRemoval != nil {
		collectFromDuplicatesRemovalToList(op.DuplicatesRemoval, list, qbQueryCost)
	}
}

// collectFromWindowingOperationToList 从 WindowingOperation 收集表访问信息到列表
func collectFromWindowingOperationToList(op *ExplainWindowingOperation, list *tableAccessList, qbQueryCost float64) {
	if op == nil {
		return
	}
	if op.Table != nil && op.Table.TableName != "" {
		fillTableAccessQueryCost(op.Table, qbQueryCost)
		list.add(op.Table.TableName, op.Table)
	}
	for _, item := range op.NestedLoop {
		if item.Table != nil && item.Table.TableName != "" {
			fillTableAccessQueryCost(item.Table, qbQueryCost)
			list.add(item.Table.TableName, item.Table)
		}
		if item.DuplicatesRemoval != nil {
			collectFromDuplicatesRemovalToList(item.DuplicatesRemoval, list, qbQueryCost)
		}
	}
	if op.OrderingOperation != nil {
		collectFromOrderingOperationToList(op.OrderingOperation, list, qbQueryCost)
	}
	if op.GroupingOperation != nil {
		collectFromGroupingOperationToList(op.GroupingOperation, list, qbQueryCost)
	}
	if op.DuplicatesRemoval != nil {
		collectFromDuplicatesRemovalToList(op.DuplicatesRemoval, list, qbQueryCost)
	}
	if op.BufferResult != nil {
		collectFromBufferResultToList(op.BufferResult, list, qbQueryCost)
	}
}

// collectFromGroupingOperationToList 从 GroupingOperation 收集表访问信息到列表
func collectFromGroupingOperationToList(op *ExplainGroupingOperation, list *tableAccessList, qbQueryCost float64) {
	if op == nil {
		return
	}
	if op.Table != nil && op.Table.TableName != "" {
		fillTableAccessQueryCost(op.Table, qbQueryCost)
		list.add(op.Table.TableName, op.Table)
	}
	for _, item := range op.NestedLoop {
		if item.Table != nil && item.Table.TableName != "" {
			fillTableAccessQueryCost(item.Table, qbQueryCost)
			list.add(item.Table.TableName, item.Table)
		}
		if item.DuplicatesRemoval != nil {
			collectFromDuplicatesRemovalToList(item.DuplicatesRemoval, list, qbQueryCost)
		}
	}
	if op.OrderingOperation != nil {
		collectFromOrderingOperationToList(op.OrderingOperation, list, qbQueryCost)
	}
	if op.WindowingOperation != nil {
		collectFromWindowingOperationToList(op.WindowingOperation, list, qbQueryCost)
	}
	if op.DuplicatesRemoval != nil {
		collectFromDuplicatesRemovalToList(op.DuplicatesRemoval, list, qbQueryCost)
	}
}

// collectFromDuplicatesRemovalToList 从 DuplicatesRemoval 收集表访问信息到列表
func collectFromDuplicatesRemovalToList(dr *ExplainDuplicatesRemoval, list *tableAccessList, qbQueryCost float64) {
	if dr == nil {
		return
	}
	if dr.Table != nil && dr.Table.TableName != "" {
		fillTableAccessQueryCost(dr.Table, qbQueryCost)
		list.add(dr.Table.TableName, dr.Table)
	}
	for _, item := range dr.NestedLoop {
		if item.Table != nil && item.Table.TableName != "" {
			fillTableAccessQueryCost(item.Table, qbQueryCost)
			list.add(item.Table.TableName, item.Table)
			if item.Table.MaterializedFromSubquery != nil {
				// 如果派生表有 MaterializedFromSubquery，需要从中获取内部表的访问信息
				if item.Table.MaterializedFromSubquery != nil && item.Table.MaterializedFromSubquery.Explain != nil {
					// 为派生表内部的表创建新的 accessList
					subAccessList := collectTableAccessListFromQB(item.Table.MaterializedFromSubquery.Explain)
					if subAccessList != nil && subAccessList.entries != nil {
						for _, subEntry := range subAccessList.entries {
							list.add(subEntry.tableName, subEntry.access)
						}
					}
				}
			}
		}
		if item.DuplicatesRemoval != nil {
			collectFromDuplicatesRemovalToList(item.DuplicatesRemoval, list, qbQueryCost)
		}
	}
	if dr.OrderingOperation != nil {
		collectFromOrderingOperationToList(dr.OrderingOperation, list, qbQueryCost)
	}
	if dr.GroupingOperation != nil {
		collectFromGroupingOperationToList(dr.GroupingOperation, list, qbQueryCost)
	}
	if dr.WindowingOperation != nil {
		collectFromWindowingOperationToList(dr.WindowingOperation, list, qbQueryCost)
	}
}

// collectFromBufferResultToList 从 BufferResult 收集表访问信息到列表
func collectFromBufferResultToList(br *ExplainBufferResult, list *tableAccessList, qbQueryCost float64) {
	if br == nil {
		return
	}
	if br.Table != nil && br.Table.TableName != "" {
		fillTableAccessQueryCost(br.Table, qbQueryCost)
		list.add(br.Table.TableName, br.Table)
	}
	for _, item := range br.NestedLoop {
		if item.Table != nil && item.Table.TableName != "" {
			fillTableAccessQueryCost(item.Table, qbQueryCost)
			list.add(item.Table.TableName, item.Table)
		}
		if item.DuplicatesRemoval != nil {
			collectFromDuplicatesRemovalToList(item.DuplicatesRemoval, list, qbQueryCost)
		}
	}
	if br.OrderingOperation != nil {
		collectFromOrderingOperationToList(br.OrderingOperation, list, qbQueryCost)
	}
	if br.GroupingOperation != nil {
		collectFromGroupingOperationToList(br.GroupingOperation, list, qbQueryCost)
	}
	if br.WindowingOperation != nil {
		collectFromWindowingOperationToList(br.WindowingOperation, list, qbQueryCost)
	}
	if br.DuplicatesRemoval != nil {
		collectFromDuplicatesRemovalToList(br.DuplicatesRemoval, list, qbQueryCost)
	}
}

// virtualTableMappingExplain first preserves the established cost propagation
// for non-physical nodes, then replaces every physical-table assignment with
// query-block-local unique relation bindings.
func virtualTableMappingExplain(vt *VirtualTable, explainJson ExplainResult) []ExplainRelationBinding {
	if vt == nil {
		return nil
	}
	if explainJson.QueryBlock == nil {
		return bindUniqueExplainRelations(vt, &explainJson)
	}

	// The legacy traversal also attaches query-level costs to derived/JOIN nodes.
	// Physical assignments from it are cleared and rebuilt by
	// bindUniqueExplainRelations below.
	accessList := collectTableAccessListWithFallback(&explainJson)
	if accessList == nil {
		accessList = newTableAccessList()
	}
	bindExplainToVirtualTableWithList(vt, explainJson.QueryBlock, accessList)
	return bindUniqueExplainRelations(vt, &explainJson)
}

// bindExplainToVirtualTableWithList 递归地将 explain 信息绑定到 VirtualTable
// vt: 当前要绑定的虚拟表
// qb: 对应的 ExplainQueryBlock（可能为 nil）
// accessList: 表访问列表，支持同名表的按顺序匹配
func bindExplainToVirtualTableWithList(vt *VirtualTable, qb *ExplainQueryBlock, accessList *tableAccessList) {
	if vt == nil {
		return
	}

	// 1. 根据虚拟表类型进行绑定
	switch vt.Type {
	case VTablePhysical:
		// Physical relations are bound only by bindUniqueExplainRelations.

	case VTableJoin:
		// JOIN 表：处理 nested_loop 中的多表连接
		bindJoinTableWithList(vt, qb, accessList)

	case VTableSubquery:
		// 子查询：处理派生表和普通子查询
		bindSubqueryTableWithList(vt, qb, accessList)

	case VTableUnion:
		// UNION 表：处理 UnionResult 中的各个查询分支
		bindUnionTableWithList(vt, qb, accessList)

	case VTableCTE:
		// CTE 定义体：递归绑定 CTE 内部的子表
		bindCTEDefinitionWithList(vt, qb, accessList)

	case VTableCTERef:
		// CTE 引用：按名称匹配 accessList，并将物化信息绑定到 CTE 定义体
		bindCTERefWithList(vt, qb, accessList)
	}

	// 2.5 递归处理 CTE 定义体
	for _, cteDef := range vt.CTEDefs {
		bindExplainToVirtualTableWithList(cteDef, qb, accessList)
	}

	// 3. 递归处理 WHERE 子查询
	if len(vt.WhereSubs) > 0 && qb != nil {
		bindWhereSubqueriesWithList(vt, qb, accessList)
	}

	// 4. 递归处理 SELECT 子查询
	if len(vt.SelectSubs) > 0 && qb != nil {
		bindSelectSubqueriesWithList(vt, qb)
	}

	// 5. 如果绑定完成后仍然没有 TableAccess，且 qb 有 CostInfo，创建虚拟 TableAccess
	if !vt.IsPhysical() && vt.TableAccess == nil && qb != nil && qb.CostInfo != nil {
		vt.TableAccess = &ExplainTableAccess{
			CostInfo: qb.CostInfo,
		}
	}
}

// bindJoinTableWithList 绑定 JOIN 表的 explain 信息
// 递归处理 JOIN 的各个子表
func bindJoinTableWithList(vt *VirtualTable, qb *ExplainQueryBlock, accessList *tableAccessList) {
	table := accessList.findAndMarkByName(vt.GetNameL(), vt.GetRealNameL())
	if table != nil {
		vt.TableAccess = table
	}

	// 递归处理 JOIN 的子表
	for _, child := range vt.Children {
		bindExplainToVirtualTableWithList(child, qb, accessList)
	}
}

// bindSubqueryTableWithList 绑定子查询（派生表）的 explain 信息
// 处理派生表和普通子查询，包括物化子查询的情况
func bindSubqueryTableWithList(vt *VirtualTable, qb *ExplainQueryBlock, accessList *tableAccessList) {

	access := accessList.findAndMarkByName(vt.GetNameL(), vt.GetRealNameL())
	if access != nil {
		vt.TableAccess = access
		// 如果派生表有 MaterializedFromSubquery，需要从中获取内部表的访问信息
		if access.MaterializedFromSubquery != nil && access.MaterializedFromSubquery.Explain != nil {
			// 为派生表内部的表创建新的 accessList
			subAccessList := collectTableAccessListFromQB(access.MaterializedFromSubquery.Explain)
			if subAccessList != nil {
				// 递归处理派生表的子表
				for _, child := range vt.Children {
					bindExplainToVirtualTableWithList(child, access.MaterializedFromSubquery.Explain, subAccessList)
				}
			}
			return
		}
	}

	// 如果派生表被优化器消除（derived table merging），继承外层的 accessList
	// 递归处理子表
	for _, child := range vt.Children {
		bindExplainToVirtualTableWithList(child, qb, accessList)
	}
}

// bindUnionTableWithList 绑定 UNION 表的 explain 信息
// 处理 UnionResult 中的各个 SELECT 分支
// 当 UNION 作为派生表时（有名称），也绑定其 TableAccess
func bindUnionTableWithList(vt *VirtualTable, qb *ExplainQueryBlock, accessList *tableAccessList) {
	// 如果 UNION 作为派生表（有别名），先绑定其 TableAccess
	if vt.GetNameL() != "" {
		if access := accessList.findAndMark(vt.GetNameL()); access != nil {
			vt.TableAccess = access

			// 如果派生表有 MaterializedFromSubquery，需要从中获取 UNION 的查询块
			if access.MaterializedFromSubquery != nil && access.MaterializedFromSubquery.Explain != nil {
				qb = access.MaterializedFromSubquery.Explain
			}
		}
	}

	if qb == nil || qb.UnionResult == nil {
		return
	}

	// 获取 UNION 中各个 SELECT 的 QueryBlock
	querySpecs := qb.UnionResult.QuerySpecifications

	// 遍历 UNION 的子表（各个 SELECT 分支）
	for i, child := range vt.Children {
		var subQB *ExplainQueryBlock
		if i < len(querySpecs) && querySpecs[i].Explain != nil {
			subQB = querySpecs[i].Explain
		}

		// 为每个 SELECT 分支创建新的 accessList
		var subAccessList *tableAccessList
		if subQB != nil {
			subAccessList = collectTableAccessListFromQB(subQB)
		} else {
			subAccessList = newTableAccessList()
		}

		if subAccessList != nil {
			bindExplainToVirtualTableWithList(child, subQB, subAccessList)
		}
	}
}

// bindCTEDefinitionWithList 绑定 CTE 定义体的 explain 信息
// CTE 定义体的子表（CTE 内部的查询）需要递归绑定
func bindCTEDefinitionWithList(vt *VirtualTable, qb *ExplainQueryBlock, accessList *tableAccessList) {
	// CTE 定义体本身不直接出现在 EXPLAIN 中，但其子表需要绑定
	for _, child := range vt.Children {
		bindExplainToVirtualTableWithList(child, qb, accessList)
	}
}

// bindCTERefWithList 绑定 CTE 引用的 explain 信息
// MySQL 对 CTE 引用的 EXPLAIN 输出有两种模式：
// 1. 物化 CTE：出现在 materialized_from_subquery 中，CTE 体被物化为临时表
// 2. 合并 CTE（MySQL 8.0.16+）：CTE 体被内联展开，与普通派生表类似
func bindCTERefWithList(vt *VirtualTable, qb *ExplainQueryBlock, accessList *tableAccessList) {
	// 按名称或别名匹配 accessList
	access := accessList.findAndMarkByName(vt.GetNameL(), vt.GetRealNameL())
	if access != nil {
		vt.TableAccess = access

		// 如果有 MaterializedFromSubquery，递归绑定到 CTE 定义体
		if access.MaterializedFromSubquery != nil && access.MaterializedFromSubquery.Explain != nil && vt.CTERef != nil {
			subAccessList := collectTableAccessListFromQB(access.MaterializedFromSubquery.Explain)
			if subAccessList != nil {
				for _, child := range vt.CTERef.Children {
					bindExplainToVirtualTableWithList(child, access.MaterializedFromSubquery.Explain, subAccessList)
				}
			}
		}
	}
}

// bindWhereSubqueriesWithList 绑定 WHERE 子查询的 explain 信息
// 处理 attached_subqueries、semi-join 优化的表（first_match）、物化子查询等
func bindWhereSubqueriesWithList(vt *VirtualTable, qb *ExplainQueryBlock, accessList *tableAccessList) {
	// 收集 WHERE 子查询的 QueryBlock
	subQueryBlocks := collectWhereSubqueryBlocks(qb)

	// 记录已使用的 QueryBlock 索引，避免重复分配
	usedIndices := make(map[int]bool)

	for i, subVt := range vt.WhereSubs {
		// 优先通过表名匹配查找对应的 QueryBlock
		subQB := findQueryBlockByVirtualTableWithList(subVt, subQueryBlocks, accessList, usedIndices)

		// 如果表名匹配失败，回退到索引匹配
		if subQB == nil && i < len(subQueryBlocks) && !usedIndices[i] {
			subQB = subQueryBlocks[i]
			usedIndices[i] = true
		}

		// 为子查询创建新的 accessList
		var subAccessList *tableAccessList
		if subQB != nil {
			subAccessList = collectTableAccessListFromQB(subQB)
		} else {
			subAccessList = newTableAccessList()
		}
		// 合并父查询的 accessList（用于 semi-join 优化的子查询）
		// 克隆父列表以避免影响父查询的匹配状态
		subAccessList.merge(accessList.clone())

		// 递归绑定
		bindExplainToVirtualTableWithList(subVt, subQB, subAccessList)

		// 如果找到了对应的 QueryBlock 且它有 Table 信息，绑定到子查询的 TableAccess
		// 这处理物化子查询的情况，其中 subQB.Table 包含子查询内部表的访问信息
		if !subVt.IsPhysical() && subVt.TableAccess == nil && subQB != nil && subQB.Table != nil {
			subVt.TableAccess = subQB.Table
		}

		// 尝试从 accessList 中查找 WHERE 子查询表的 cost
		// EXISTS/IN 子查询经过 semi-join 优化后，表会出现在祖先查询的 nested_loop 中
		tryBindCostFromTableAccessList(subVt, accessList)
	}
}

// bindSelectSubqueriesWithList 绑定 SELECT 列表中子查询的 explain 信息
// 处理 select_list_subqueries
func bindSelectSubqueriesWithList(vt *VirtualTable, qb *ExplainQueryBlock) {
	// 收集 SELECT 列表子查询的 QueryBlock
	var selectSubQBs []*ExplainQueryBlock

	// 从 select_list_subqueries 获取
	for _, sub := range qb.SelectListSubqueries {
		if sub.Explain != nil {
			selectSubQBs = append(selectSubQBs, sub.Explain)
		}
	}

	// 从 ordering_operation 中的 select_list_subqueries 获取
	if qb.OrderingOperation != nil {
		for _, sub := range qb.OrderingOperation.SelectListSubqueries {
			if sub.Explain != nil {
				selectSubQBs = append(selectSubQBs, sub.Explain)
			}
		}
	}

	// 从 grouping_operation 中的 select_list_subqueries 获取
	if qb.GroupingOperation != nil {
		for _, sub := range qb.GroupingOperation.SelectListSubqueries {
			if sub.Explain != nil {
				selectSubQBs = append(selectSubQBs, sub.Explain)
			}
		}
	}

	// 绑定 SELECT 子查询
	for i, subVt := range vt.SelectSubs {
		var subQB *ExplainQueryBlock
		if i < len(selectSubQBs) {
			subQB = selectSubQBs[i]
		}

		// 为子查询创建新的 accessList
		var subAccessList *tableAccessList
		if subQB != nil {
			subAccessList = collectTableAccessListFromQB(subQB)
		} else {
			subAccessList = newTableAccessList()
		}

		// 递归绑定
		bindExplainToVirtualTableWithList(subVt, subQB, subAccessList)
	}
}

// findQueryBlockByVirtualTableWithList 根据 VirtualTable 查找对应的 ExplainQueryBlock
// 通过子查询中第一个物理表的表名来匹配
func findQueryBlockByVirtualTableWithList(vt *VirtualTable, subQueryBlocks []*ExplainQueryBlock,
	accessList *tableAccessList, usedIndices map[int]bool) *ExplainQueryBlock {

	// 获取子查询中第一个物理表的表名
	tableName, asName := getFirstPhysicalTableName(vt)
	if tableName == "" && asName == "" {
		return nil
	}

	// 优先使用别名匹配
	lookupName := asName
	if lookupName == "" {
		lookupName = tableName
	}

	// 首先检查 subQueryBlocks 中是否有匹配的表（跳过已使用的索引）
	for i, qb := range subQueryBlocks {
		if usedIndices[i] {
			continue
		}
		if qb != nil && qb.Table != nil && qb.Table.TableName == lookupName {
			usedIndices[i] = true
			return qb
		}
	}

	// 然后从 accessList 中查找（只读，不标记）
	if access := accessList.find(lookupName); access != nil {
		// 创建一个虚拟的 QueryBlock，只包含表的 cost 信息
		virtualQB := &ExplainQueryBlock{
			Table: access,
		}
		if access.CostInfo != nil {
			virtualQB.CostInfo = access.CostInfo
		}
		return virtualQB
	}

	return nil
}

// getFirstPhysicalTableName 获取 VirtualTable 中第一个物理表的表名和别名
func getFirstPhysicalTableName(vt *VirtualTable) (tableName string, asName string) {
	if vt == nil {
		return "", ""
	}

	// 如果当前节点是物理表，直接返回
	if vt.Type == VTablePhysical {
		return vt.GetRealNameL(), vt.GetNameL()
	}

	// 递归查找第一个物理表
	for _, child := range vt.Children {
		tableName, asName = getFirstPhysicalTableName(child)
		if tableName != "" || asName != "" {
			return tableName, asName
		}
	}

	return "", ""
}

// tryBindCostFromTableAccessList 尝试从 accessList 中绑定 TableAccess 信息
// 用于处理 semi-join 优化后表出现在祖先查询中的情况
// 注意：这里使用 find 而非 findAndMark，因为这是只读操作
func tryBindCostFromTableAccessList(vt *VirtualTable, accessList *tableAccessList) {
	if vt == nil {
		return
	}

	// 获取查找名称
	lookupName := vt.GetNameL()

	// Physical relations are handled exclusively by the unique binder.
	if !vt.IsPhysical() && vt.TableAccess == nil && lookupName != "" {
		if access := accessList.find(lookupName); access != nil {
			vt.TableAccess = access
		}
	}

	// 递归处理子表
	for _, child := range vt.Children {
		tryBindCostFromTableAccessList(child, accessList)
	}
}

// NewVirtualTableBuilder 创建虚拟表构建器
func NewVirtualTableBuilder() *VirtualTableBuilder {
	return &VirtualTableBuilder{
		ColumnProvider:      &parser.NoOpTableProvider{},
		Canonicalizer:       relation.MustCanonicalizer(1),
		LowerCase:           true,
		currentQueryBlockID: 1,
	}
}

// ensureSelectResolved resolves column references for one SELECT statement.
// It is safe to call multiple times for the same statement.
func (b *VirtualTableBuilder) ensureSelectResolved(stmt *parser.SelectStmt) {
	if stmt == nil {
		return
	}

	if b.resolvedSelects == nil {
		b.resolvedSelects = make(map[*parser.SelectStmt]struct{})
	}
	if _, ok := b.resolvedSelects[stmt]; ok {
		return
	}

	ctx := parser.NewNameResolutionContext(nil)
	resolver := parser.NewFieldResolverWithProvider(ctx, b.ColumnProvider)
	resolver.ResolveStmt(stmt)
	b.resolvedSelects[stmt] = struct{}{}
}

// ensureSetOprResolved resolves every SELECT branch inside a set operation.
func (b *VirtualTableBuilder) ensureSetOprResolved(stmt *parser.SetOprStmt) {
	if stmt == nil || stmt.SelectList == nil {
		return
	}
	for _, sel := range stmt.SelectList.Selects {
		if selectStmt := extractSelectStmtFromNode(sel); selectStmt != nil {
			b.ensureSelectResolved(selectStmt)
		}
	}
}

// WithColumnProvider 设置列提供器
func (b *VirtualTableBuilder) WithColumnProvider(provider parser.TableInfoProvider) *VirtualTableBuilder {
	b.ColumnProvider = provider
	return b
}

// WithLowerCase 设置是否小写表名
func (b *VirtualTableBuilder) WithLowerCase(lower bool) *VirtualTableBuilder {
	b.LowerCase = lower
	b.canonicalizerErr = nil
	if lower {
		b.Canonicalizer = relation.MustCanonicalizer(1)
	} else {
		b.Canonicalizer = relation.MustCanonicalizer(0)
	}
	return b
}

// WithDefaultDatabase configures the request default used by unqualified
// physical relations. It is never applied to CTE or derived/set outputs.
func (b *VirtualTableBuilder) WithDefaultDatabase(database string) *VirtualTableBuilder {
	b.RequestDefaultDatabase = database
	return b
}

// WithRequestDefaultDatabase is an explicit alias for WithDefaultDatabase.
func (b *VirtualTableBuilder) WithRequestDefaultDatabase(database string) *VirtualTableBuilder {
	return b.WithDefaultDatabase(database)
}

// WithCanonicalizer configures request-frozen MySQL identifier semantics. The
// optional error permits direct use of constructors returning (value, error).
func (b *VirtualTableBuilder) WithCanonicalizer(canonicalizer relation.Canonicalizer, errs ...error) *VirtualTableBuilder {
	b.canonicalizerErr = nil
	if len(errs) > 0 && errs[0] != nil {
		b.canonicalizerErr = fmt.Errorf("configure relation canonicalizer: %w", errs[0])
		return b
	}
	b.Canonicalizer = canonicalizer
	b.LowerCase = canonicalizer.Mode() != relation.CaseSensitive
	return b
}

// BuildVirtualTable 从语句构建虚拟表
// 这是主入口函数
func (b *VirtualTableBuilder) BuildVirtualTable(stmt parser.StmtNode) (*VirtualTable, error) {
	if stmt == nil {
		return nil, fmt.Errorf("statement is nil")
	}
	if b.canonicalizerErr != nil {
		return nil, b.canonicalizerErr
	}
	if b.RequestDefaultDatabase != "" {
		if err := relation.ValidateIdentifier(b.RequestDefaultDatabase); err != nil {
			return nil, fmt.Errorf("invalid request default database %q: %w", b.RequestDefaultDatabase, err)
		}
	}
	b.currentQueryBlockID = 1
	b.nextQueryBlockID = 1
	b.usedQueryBlockIDs = make(map[int]bool)
	b.relationErr = nil
	b.cteScope = nil

	var vt *VirtualTable

	switch s := stmt.(type) {
	case *parser.SelectStmt:
		vt = b.buildFromSelect(s)
	case *parser.DeleteStmt:
		vt = b.buildFromDelete(s)
	case *parser.UpdateStmt:
		vt = b.buildFromUpdate(s)
	case *parser.InsertStmt:
		vt = b.buildFromInsert(s)
	case *parser.SetOprStmt:
		vt = b.buildFromSetOpr(s)
	default:
		return nil, fmt.Errorf("unsupported statement type: %T", stmt)
	}
	if b.relationErr != nil {
		return nil, b.relationErr
	}

	// 后处理：展开 SELECT *，检测阻止标志，计算下推
	b.postProcess(vt)
	markPositiveExistsScope(vt, false, 0)

	return vt, nil
}

func markPositiveExistsScope(node *VirtualTable, inExists bool, activeQueryBlockID int) {
	if node == nil {
		return
	}
	node.inPositiveExists = inExists
	if node.QueryBlockID != 0 {
		activeQueryBlockID = node.QueryBlockID
	}
	for _, cte := range node.CTEDefs {
		markPositiveExistsScope(cte, false, 0)
	}
	for _, child := range node.Children {
		childExists := inExists
		childBlockID := activeQueryBlockID
		if child != nil && entersDistinctQueryBlock(child, activeQueryBlockID) {
			childExists = false
			childBlockID = child.QueryBlockID
		}
		markPositiveExistsScope(child, childExists, childBlockID)
	}
	for _, sub := range node.SelectSubs {
		markPositiveExistsScope(sub, false, 0)
	}
	whereExpr := node.WhereExpr
	if whereExpr == nil {
		if sel, ok := node.StmtNode.(*parser.SelectStmt); ok {
			whereExpr = sel.Where
		}
	}
	for _, sub := range node.WhereSubs {
		subExists := sub != nil && isPositiveExistsInWhereExpr(whereExpr, sub.StmtNode)
		subBlockID := 0
		if sub != nil {
			subBlockID = sub.QueryBlockID
		}
		markPositiveExistsScope(sub, subExists, subBlockID)
	}
}

func entersDistinctQueryBlock(child *VirtualTable, activeQueryBlockID int) bool {
	if child == nil {
		return false
	}
	if child.QueryBlockID != 0 && activeQueryBlockID != 0 && child.QueryBlockID != activeQueryBlockID {
		return true
	}
	switch child.Type {
	case VTableSubquery, VTableUnion, VTableCTE:
		return true
	default:
		return false
	}
}

func isPositiveExistsInWhereExpr(where parser.ExprNode, subStmt parser.StmtNode) bool {
	if where == nil || subStmt == nil {
		return false
	}
	switch e := where.(type) {
	case *parser.ParenthesesExpr:
		return isPositiveExistsInWhereExpr(e.Expr, subStmt)
	case *parser.BinaryOperationExpr:
		if e.Op == parser.OpLogicAnd {
			return isPositiveExistsInWhereExpr(e.L, subStmt) || isPositiveExistsInWhereExpr(e.R, subStmt)
		}
	case *parser.ExistsSubqueryExpr:
		if e.Not {
			return false
		}
		if sub, ok := e.Sel.(*parser.SubqueryExpr); ok {
			if queryStmt, ok := sub.Query.(parser.StmtNode); ok {
				return queryStmt == subStmt
			}
		}
	}
	return false
}

// generateName 生成唯一名称
func (b *VirtualTableBuilder) generateName(prefix string) string {
	b.counter++
	return fmt.Sprintf("%s_%d", prefix, b.counter)
}

func (b *VirtualTableBuilder) allocateQueryBlockID(preferred int) int {
	if b.usedQueryBlockIDs == nil {
		b.usedQueryBlockIDs = make(map[int]bool)
	}
	if preferred > 0 && !b.usedQueryBlockIDs[preferred] {
		b.usedQueryBlockIDs[preferred] = true
		if preferred >= b.nextQueryBlockID {
			b.nextQueryBlockID = preferred + 1
		}
		return preferred
	}
	if b.nextQueryBlockID <= 0 {
		b.nextQueryBlockID = 1
	}
	for b.usedQueryBlockIDs[b.nextQueryBlockID] {
		b.nextQueryBlockID++
	}
	allocated := b.nextQueryBlockID
	b.usedQueryBlockIDs[allocated] = true
	b.nextQueryBlockID++
	return allocated
}

// buildFromSelect 从 SELECT 语句构建虚拟表
func (b *VirtualTableBuilder) buildFromSelect(stmt *parser.SelectStmt) *VirtualTable {
	previousQueryBlockID := b.currentQueryBlockID
	previousCTEScope := b.cteScope
	b.currentQueryBlockID = b.allocateQueryBlockID(stmt.QueryBlockOffset + 1)
	b.cteScope = cloneCTEScope(previousCTEScope)
	defer func() {
		b.currentQueryBlockID = previousQueryBlockID
		b.cteScope = previousCTEScope
	}()

	// Ensure names are resolved before extracting VirtualField metadata.
	b.ensureSelectResolved(stmt)

	vt := NewVirtualTable(parser.CIStr{}, VTableSubquery, stmt)
	vt.QueryBlockID = b.currentQueryBlockID
	vt.canonicalizer = b.Canonicalizer
	vt.StmtNode = stmt
	vt.Distinct = stmt.Distinct
	vt.Limit = stmt.Limit

	// 处理 WITH 子句（在 FROM 之前，CTE 定义需要先注册到作用域）
	if stmt.With != nil {
		b.buildCTEDefinitions(stmt.With, vt)
	}

	// 处理 FROM 子句
	if stmt.From != nil && stmt.From.TableRefs != nil {
		b.buildFromResultSetNode(stmt.From.TableRefs, vt)
	}

	// 提取 SELECT 字段
	if stmt.Fields != nil {
		b.extractSelectFields(stmt.Fields, vt)
		// 提取 SELECT 字段中的子查询
		b.extractSelectSubqueries(stmt.Fields, vt)
	}

	// 提取 WHERE 字段和 DNF
	if stmt.Where != nil {
		b.extractWhereFields(stmt.Where, vt)
		vt.WhereDNF = ConvertToDNF(stmt.Where)
		resolveWhereDNFRealTable(vt)
		vt.WhereExpr = stmt.Where

		// 提取 WHERE 子查询
		b.extractWhereSubqueries(stmt.Where, vt)
	}

	// 提取 ORDER BY 字段
	if stmt.OrderBy != nil {
		b.extractOrderFields(stmt.OrderBy, vt)
	}

	// 提取 GROUP BY 字段
	if stmt.GroupBy != nil {
		b.extractGroupFields(stmt.GroupBy, vt)
	}

	// 解析 ORDER BY/GROUP BY 列的别名为真实表名
	resolveOrderGroupFieldsRealTable(vt)
	// 统一解析字段集合中的表别名（含 CTE 引用）
	resolveAllFieldSetsRealTable(vt)

	// 提取 HAVING
	if stmt.Having != nil {
		vt.Having = stmt.Having.Expr
	}

	return vt
}

// buildCTEDefinitions 处理 WITH 子句，构建 CTE 定义并注册到作用域
func (b *VirtualTableBuilder) buildCTEDefinitions(with *parser.WithClause, parent *VirtualTable) {
	if with == nil || len(with.CTEs) == 0 {
		return
	}

	if b.cteScope == nil {
		b.cteScope = make(map[string]*VirtualTable)
	}

	for _, cte := range with.CTEs {
		cteName := strings.ToLower(cte.Name.O)

		// 构建 CTE 体的 VirtualTable
		cteVt := NewVirtualTable(cte.Name, VTableCTE, cte)
		cteVt.IsRecursiveCTE = cte.IsRecursive || with.IsRecursive
		cteVt.RealName = cte.Name

		// Register before building the body so a recursive member can resolve a
		// reference to the CTE currently being defined.
		b.cteScope[cteName] = cteVt

		// 递归构建 CTE 内部的查询
		if cte.Query != nil && cte.Query.Query != nil {
			switch q := cte.Query.Query.(type) {
			case *parser.SelectStmt:
				innerVt := b.buildFromSelect(q)
				cteVt.AddChild(innerVt)
				// CTE 的输出列 = 内部 SELECT 的 SelectFields
				cteVt.SelectFields.MergeCloned(innerVt.SelectFields)
				cteVt.AvailableColumns.MergeCloned(innerVt.SelectFields)
			case *parser.SetOprStmt:
				innerVt := b.buildFromSetOpr(q)
				cteVt.AddChild(innerVt)
				cteVt.SelectFields.MergeCloned(innerVt.SelectFields)
				cteVt.AvailableColumns.MergeCloned(innerVt.SelectFields)
			}
		}

		// 处理显式列名列表: WITH cte(col1, col2) AS (...)
		if len(cte.ColNameList) > 0 {
			b.renameCTEColumns(cteVt, cte.ColNameList)
		}

		// 挂载到父节点
		parent.CTEDefs = append(parent.CTEDefs, cteVt)
	}
}

func cloneCTEScope(scope map[string]*VirtualTable) map[string]*VirtualTable {
	cloned := make(map[string]*VirtualTable, len(scope))
	for name, definition := range scope {
		cloned[name] = definition
	}
	return cloned
}

// lookupCTE 在 CTE 作用域中查找指定名称的 CTE 定义
func (b *VirtualTableBuilder) lookupCTE(nameL string) (*VirtualTable, bool) {
	if b.cteScope == nil {
		return nil, false
	}
	cteDef, ok := b.cteScope[nameL]
	return cteDef, ok
}

// renameCTEColumns 用显式列名列表重命名 CTE 的 SelectFields 和 AvailableColumns
func (b *VirtualTableBuilder) renameCTEColumns(cteVt *VirtualTable, colNames []parser.CIStr) {
	fields := cteVt.SelectFields.All()
	for i, colName := range colNames {
		if i >= len(fields) {
			break
		}
		if fields[i].Column != nil {
			fields[i].Column.Name = colName
			fields[i].Column.ResolvedName = colName
		}
		fields[i].SelectAlias = colName.O
	}
	// 同步更新 AvailableColumns
	avails := cteVt.AvailableColumns.All()
	for i, colName := range colNames {
		if i >= len(avails) {
			break
		}
		if avails[i].Column != nil {
			avails[i].Column.Name = colName
			avails[i].Column.ResolvedName = colName
		}
	}
}

func (b *VirtualTableBuilder) bindSingleDMLTarget(node parser.ResultSetNode, target *VirtualTable) bool {
	switch value := node.(type) {
	case *parser.Join:
		if value.Right == nil {
			return b.bindSingleDMLTarget(value.Left, target)
		}
	case *parser.TableSource:
		if table, ok := value.Source.(*parser.TableName); ok {
			b.bindPhysicalRelation(target, table, value.AsName)
			b.populatePhysicalColumns(target)
			return true
		}
	}
	return false
}

// buildFromDelete 从 DELETE 语句构建虚拟表
func (b *VirtualTableBuilder) buildFromDelete(stmt *parser.DeleteStmt) *VirtualTable {
	vt := NewVirtualTable(parser.CIStr{}, VTableSubquery, stmt)
	vt.StmtNode = stmt
	vt.Limit = stmt.Limit
	if stmt.With != nil {
		b.buildCTEDefinitions(stmt.With, vt)
	}

	// 处理 FROM 子句。单表 DML target 始终是物理表，不参与 CTE 名称解析。
	if stmt.TableRefs != nil && stmt.TableRefs.TableRefs != nil {
		if stmt.IsMultiTable || !b.bindSingleDMLTarget(stmt.TableRefs.TableRefs, vt) {
			b.buildFromResultSetNode(stmt.TableRefs.TableRefs, vt)
		}
	}

	// 提取 WHERE 字段和 DNF
	if stmt.Where != nil {
		b.extractWhereFields(stmt.Where, vt)
		vt.WhereDNF = ConvertToDNF(stmt.Where)
		resolveWhereDNFRealTable(vt)
		vt.WhereExpr = stmt.Where
		b.extractWhereSubqueries(stmt.Where, vt)
	}

	// 提取 ORDER BY 字段
	if stmt.Order != nil {
		b.extractOrderFields(stmt.Order, vt)
	}

	// 解析 ORDER BY 列的别名为真实表名
	resolveOrderGroupFieldsRealTable(vt)
	resolveAllFieldSetsRealTable(vt)

	return vt
}

// buildFromUpdate 从 UPDATE 语句构建虚拟表
func (b *VirtualTableBuilder) buildFromUpdate(stmt *parser.UpdateStmt) *VirtualTable {
	vt := NewVirtualTable(parser.CIStr{}, VTableSubquery, stmt)
	vt.StmtNode = stmt
	vt.Limit = stmt.Limit
	if stmt.With != nil {
		b.buildCTEDefinitions(stmt.With, vt)
	}

	// 处理 FROM 子句。单表 DML target 始终是物理表，不参与 CTE 名称解析。
	if stmt.TableRefs != nil && stmt.TableRefs.TableRefs != nil {
		if stmt.MultipleTable || !b.bindSingleDMLTarget(stmt.TableRefs.TableRefs, vt) {
			b.buildFromResultSetNode(stmt.TableRefs.TableRefs, vt)
		}
	}

	// 提取 WHERE 字段和 DNF
	if stmt.Where != nil {
		b.extractWhereFields(stmt.Where, vt)
		vt.WhereDNF = ConvertToDNF(stmt.Where)
		resolveWhereDNFRealTable(vt)
		vt.WhereExpr = stmt.Where
		b.extractWhereSubqueries(stmt.Where, vt)
	}

	// 提取 ORDER BY 字段
	if stmt.Order != nil {
		b.extractOrderFields(stmt.Order, vt)
	}

	// 解析 ORDER BY 列的别名为真实表名
	resolveOrderGroupFieldsRealTable(vt)
	resolveAllFieldSetsRealTable(vt)

	return vt
}

// buildFromInsert 从 INSERT 语句构建虚拟表
func (b *VirtualTableBuilder) buildFromInsert(stmt *parser.InsertStmt) *VirtualTable {
	vt := NewVirtualTable(parser.CIStr{}, VTableSubquery, stmt)
	vt.StmtNode = stmt

	// 处理目标表
	if stmt.Table != nil && stmt.Table.TableRefs != nil {
		if ts, ok := stmt.Table.TableRefs.Left.(*parser.TableSource); ok {
			if tn, ok := ts.Source.(*parser.TableName); ok {
				vt.StmtNode = stmt
				b.bindPhysicalRelation(vt, tn, ts.AsName)
			}
		}
	}

	// 处理 INSERT ... SELECT
	if stmt.Select != nil {
		if selectStmt, ok := stmt.Select.(*parser.SelectStmt); ok {
			subVt := b.buildFromSelect(selectStmt)
			vt.AddChild(subVt)
		}
	}

	return vt
}

// buildFromSetOpr 从 UNION/INTERSECT/EXCEPT 语句构建虚拟表
func (b *VirtualTableBuilder) buildFromSetOpr(stmt *parser.SetOprStmt) *VirtualTable {
	previousCTEScope := b.cteScope
	b.cteScope = cloneCTEScope(previousCTEScope)
	defer func() { b.cteScope = previousCTEScope }()

	// Resolve each SELECT branch first so downstream field extraction can use
	// resolved names consistently.
	b.ensureSetOprResolved(stmt)

	vt := NewVirtualTable(parser.CIStr{}, VTableUnion, stmt)
	vt.StmtNode = stmt
	vt.Limit = stmt.Limit
	with := stmt.With
	if with == nil && stmt.SelectList != nil {
		with = stmt.SelectList.With
	}
	if with != nil {
		b.buildCTEDefinitions(with, vt)
	}

	// 处理各个 SELECT 分支
	if stmt.SelectList != nil {
		for _, sel := range stmt.SelectList.Selects {
			selectStmt := extractSelectStmtFromNode(sel)
			if selectStmt != nil {
				subVt := b.buildFromSelect(selectStmt)
				vt.AddChild(subVt)
			}
		}
	}

	// 提取 ORDER BY
	if stmt.OrderBy != nil {
		b.extractOrderFields(stmt.OrderBy, vt)
	}

	// 解析 ORDER BY 列的别名为真实表名
	resolveOrderGroupFieldsRealTable(vt)

	// UNION 的 SELECT 字段来自第一个分支
	if len(vt.Children) > 0 {
		firstChild := vt.Children[0]
		// 克隆第一个子表的 SelectFields
		vt.SelectFields.MergeCloned(firstChild.SelectFields)
	}
	resolveAllFieldSetsRealTable(vt)

	return vt
}

// resolveWhereDNFRealTable 解析 WhereDNF 中 OpCondition 的 RealTableL
// 遍历所有 OpCondition，利用 vt 的子表别名信息将 TableL（可能是别名）解析为真实表名
func resolveWhereDNFRealTable(vt *VirtualTable) {
	if vt == nil || vt.WhereDNF == nil {
		return
	}
	for _, conj := range vt.WhereDNF.Conjuncts {
		for _, cond := range conj.OpConditions.Data() {
			if cond == nil {
				continue
			}
			realName := resolveRealTableName(vt, cond.TableL)
			if realName == "" {
				realName = resolveRealTableNameByColumn(vt, cond.ColumnL)
			}
			if realName != "" {
				cond.RealTableL = realName
			}
		}
	}
}

// resolveRealTableName 在 VirtualTable 树中查找别名对应的真实表名
func resolveRealTableName(vt *VirtualTable, aliasL string) string {
	if vt == nil || aliasL == "" {
		return ""
	}

	var result string
	vt.Walk(func(t *VirtualTable) bool {
		if result != "" {
			return false
		}
		if !strings.EqualFold(t.GetNameL(), aliasL) &&
			!strings.EqualFold(t.GetAsNameL(), aliasL) &&
			!strings.EqualFold(t.GetRealNameL(), aliasL) {
			return true
		}

		result = resolveRealTableNameFromVTable(t)
		if result != "" {
			return false
		}
		return true
	})
	return result
}

// resolveRealTableNameByColumn 按列名推断真实表名。
// 仅在可唯一确定归属时返回结果，避免多表同名列带来的误判。
func resolveRealTableNameByColumn(vt *VirtualTable, columnL string) string {
	if vt == nil || columnL == "" {
		return ""
	}

	// 优先使用 WHERE 字段里的解析结果（fix_fields 后最准确）。
	if realName := uniqueRealTableFromFieldSet(vt.WhereFields, columnL); realName != "" {
		return realName
	}

	candidates := make(map[string]struct{})
	vt.Walk(func(t *VirtualTable) bool {
		if !virtualTableContainsColumn(t, columnL) {
			return true
		}
		realName := resolveRealTableNameFromVTable(t)
		if realName == "" {
			return true
		}
		candidates[realName] = struct{}{}
		return len(candidates) <= 1
	})

	if len(candidates) != 1 {
		return ""
	}
	for realName := range candidates {
		return realName
	}
	return ""
}

func uniqueRealTableFromFieldSet(fields *VirtualFieldSet, columnL string) string {
	if fields == nil || columnL == "" {
		return ""
	}

	var result string
	for _, field := range fields.All() {
		if field == nil || field.Column == nil || !strings.EqualFold(field.Name(), columnL) {
			continue
		}
		realName := field.Column.ResolvedTable.L
		if realName == "" {
			realName = field.Table()
		}
		if realName == "" {
			continue
		}
		if result == "" {
			result = realName
			continue
		}
		if !strings.EqualFold(result, realName) {
			return ""
		}
	}

	return result
}

func virtualTableContainsColumn(vt *VirtualTable, columnL string) bool {
	if vt == nil || columnL == "" {
		return false
	}

	switch vt.Type {
	case VTablePhysical:
		return vt.AvailableColumns.ContainsColumn(columnL) ||
			vt.SelectFields.ContainsColumn(columnL) ||
			vt.WhereFields.ContainsColumn(columnL) ||
			vt.JoinFields.ContainsColumn(columnL) ||
			vt.OrderFields.ContainsColumn(columnL) ||
			vt.GroupFields.ContainsColumn(columnL)
	case VTableCTERef, VTableCTE:
		return vt.AvailableColumns.ContainsColumn(columnL) ||
			vt.SelectFields.ContainsColumn(columnL)
	default:
		return false
	}
}

func resolveRealTableNameFromVTable(vt *VirtualTable) string {
	if vt == nil {
		return ""
	}

	switch vt.Type {
	case VTablePhysical:
		return vt.GetRealNameL()
	case VTableCTERef:
		if vt.CTERef != nil && vt.CTERef.GetRealNameL() != "" {
			return vt.CTERef.GetRealNameL()
		}
		return vt.GetRealNameL()
	case VTableCTE:
		return vt.GetRealNameL()
	default:
		return ""
	}
}

// resolveOrderGroupFieldsRealTable 解析 OrderFields 和 GroupFields 中列的 ResolvedTable
// 类似 resolveWhereDNFRealTable，将别名解析为真实表名
func resolveOrderGroupFieldsRealTable(vt *VirtualTable) {
	resolveFieldSetRealTable(vt, vt.OrderFields)
	resolveFieldSetRealTable(vt, vt.GroupFields)
}

// resolveAllFieldSetsRealTable 统一解析所有字段集合中的 ResolvedTable。
func resolveAllFieldSetsRealTable(vt *VirtualTable) {
	resolveFieldSetRealTable(vt, vt.SelectFields)
	resolveFieldSetRealTable(vt, vt.WhereFields)
	resolveFieldSetRealTable(vt, vt.JoinFields)
	resolveFieldSetRealTable(vt, vt.OrderFields)
	resolveFieldSetRealTable(vt, vt.GroupFields)
}

// resolveFieldSetRealTable 解析 VirtualFieldSet 中列的别名为真实表名
func resolveFieldSetRealTable(vt *VirtualTable, fields *VirtualFieldSet) {
	if fields == nil {
		return
	}

	resolveColumnRealTable := func(col *parser.ColumnName) {
		if col == nil || col.ResolvedTable.L != "" || col.Table.L == "" {
			return
		}
		realName := resolveRealTableName(vt, col.Table.L)
		if realName != "" {
			col.ResolvedTable = parser.NewCIStr(realName)
		}
	}

	for _, f := range fields.All() {
		resolveColumnRealTable(f.Column)
		for _, col := range f.Columns {
			resolveColumnRealTable(col)
		}
	}
}

// buildFromResultSetNode 从 ResultSetNode 构建虚拟表
func (b *VirtualTableBuilder) buildFromResultSetNode(node parser.ResultSetNode, parent *VirtualTable) {
	if node == nil {
		return
	}

	switch n := node.(type) {
	case *parser.Join:
		b.buildFromJoin(n, parent)

	case *parser.TableSource:
		b.buildFromTableSource(n, parent)
	}
}

// buildFromJoin 从 JOIN 构建虚拟表
func (b *VirtualTableBuilder) buildFromJoin(join *parser.Join, parent *VirtualTable) {
	if join.Right == nil {
		// 没有右边，只处理左边
		b.buildFromResultSetNode(join.Left, parent)
		return
	}

	// 创建 JOIN 虚拟表
	joinVt := NewVirtualTable(parser.NewCIStr(b.generateName("join")), VTableJoin, join)
	joinVt.QueryBlockID = b.currentQueryBlockID
	joinVt.JoinLookupFields = NewVirtualFieldSet()
	joinVt.JoinInfo = &VirtualJoinInfo{
		JoinType:    join.Tp,
		OnCondition: join.On,
		IsNatural:   join.NaturalJoin,
		IsStraight:  join.StraightJoin,
	}

	// 为当前 JOIN 子句分配唯一 ID
	b.joinIDSeq++
	joinID := b.joinIDSeq

	// 处理 USING
	if join.Using != nil {
		joinVt.JoinInfo.UsingColumns = join.Using
		for _, col := range join.Using {
			vf := NewVirtualField(col, VFieldUsing)
			vf.JoinID = joinID
			joinVt.JoinFields.Add(vf)
			joinVt.JoinLookupFields.Add(vf.Clone())
		}
	}

	// 处理左表
	leftVt := NewVirtualTable(parser.CIStr{}, VTableSubquery, join)
	b.buildFromResultSetNode(join.Left, leftVt)
	// 如果左表只有一个子表，直接提升
	if len(leftVt.Children) == 1 && leftVt.SelectFields.IsEmpty() {
		joinVt.AddChild(leftVt.Children[0])
	} else if leftVt.Type == VTablePhysical || !leftVt.SelectFields.IsEmpty() || len(leftVt.Children) > 1 {
		joinVt.AddChild(leftVt)
	} else if len(leftVt.Children) == 0 && leftVt.GetRealNameL() != "" {
		joinVt.AddChild(leftVt)
	}

	// 处理右表
	rightVt := NewVirtualTable(parser.CIStr{}, VTableSubquery, join)
	b.buildFromResultSetNode(join.Right, rightVt)
	// 如果右表只有一个子表，直接提升
	if len(rightVt.Children) == 1 && rightVt.SelectFields.IsEmpty() {
		joinVt.AddChild(rightVt.Children[0])
	} else if rightVt.Type == VTablePhysical || !rightVt.SelectFields.IsEmpty() || len(rightVt.Children) > 1 {
		joinVt.AddChild(rightVt)
	} else if len(rightVt.Children) == 0 && rightVt.GetRealNameL() != "" {
		joinVt.AddChild(rightVt)
	}

	// Keep every ON reference for diagnostics, but classify only cross-relation
	// equality predicates as lookup keys for JOIN_NO_INDEX.
	if join.On != nil {
		cols := extractColumnsFromExprCustom(join.On.Expr)
		join.OnCols = cols
		for _, col := range cols {
			vf := NewVirtualField(col, VFieldJoinOn)
			vf.JoinID = joinID
			joinVt.JoinFields.Add(vf)
		}
		for _, col := range extractJoinLookupColumns(join.On.Expr, leftVt, rightVt) {
			vf := NewVirtualField(col, VFieldJoinOn)
			vf.JoinID = joinID
			joinVt.JoinLookupFields.Add(vf)
		}
	}

	// 合并子表的 AvailableColumns 到 JOIN 表（用于 SELECT * 展开）
	for _, child := range joinVt.Children {
		if !child.AvailableColumns.IsEmpty() {
			joinVt.AvailableColumns.MergeCloned(child.AvailableColumns)
		} else {
			joinVt.AvailableColumns.MergeCloned(child.SelectFields)
		}
	}

	// 解析 JoinFields 中列的别名为真实表名（设置 ResolvedTable）
	resolveFieldSetRealTable(joinVt, joinVt.JoinFields)
	resolveFieldSetRealTable(joinVt, joinVt.JoinLookupFields)

	// 如果父表是空的，直接使用 JOIN 表
	if parent.Type == VTableSubquery && parent.GetRealNameL() == "" &&
		parent.SelectFields.IsEmpty() && len(parent.Children) == 0 {
		parent.Type = joinVt.Type
		parent.Name = joinVt.Name
		if parent.QueryBlockID == 0 {
			parent.QueryBlockID = joinVt.QueryBlockID
		}
		parent.JoinInfo = joinVt.JoinInfo
		parent.Children = joinVt.Children
		parent.JoinFields = joinVt.JoinFields
		parent.JoinLookupFields = joinVt.JoinLookupFields
		parent.SelectFields = joinVt.SelectFields
	} else {
		parent.AddChild(joinVt)
	}
}

func extractJoinLookupColumns(expr parser.ExprNode, left, right *VirtualTable) []*parser.ColumnName {
	if expr == nil {
		return nil
	}
	if parentheses, ok := expr.(*parser.ParenthesesExpr); ok {
		return extractJoinLookupColumns(parentheses.Expr, left, right)
	}
	binary, ok := expr.(*parser.BinaryOperationExpr)
	if !ok {
		return nil
	}
	if binary.Op == parser.OpLogicAnd {
		cols := extractJoinLookupColumns(binary.L, left, right)
		return append(cols, extractJoinLookupColumns(binary.R, left, right)...)
	}
	if binary.Op != parser.OpEQ && binary.Op != parser.OpNullEQ {
		return nil
	}

	leftCols := extractColumnsFromExprCustom(binary.L)
	rightCols := extractColumnsFromExprCustom(binary.R)
	if expressionColumnsBelongToSide(leftCols, left, right) && expressionColumnsBelongToSide(rightCols, right, left) ||
		expressionColumnsBelongToSide(leftCols, right, left) && expressionColumnsBelongToSide(rightCols, left, right) {
		return append(leftCols, rightCols...)
	}
	return nil
}

func expressionColumnsBelongToSide(cols []*parser.ColumnName, own, opposite *VirtualTable) bool {
	if len(cols) == 0 {
		return false
	}
	for _, col := range cols {
		if !fieldBelongsToVirtualTable(col, own) || fieldBelongsToVirtualTable(col, opposite) {
			return false
		}
	}
	return true
}

// bindPhysicalRelation applies explicit database > request default exactly once
// when a parser table becomes a physical VirtualTable.
func (b *VirtualTableBuilder) bindPhysicalRelation(vt *VirtualTable, table *parser.TableName, alias parser.CIStr) {
	if vt == nil || table == nil {
		return
	}
	database := table.Schema.O
	if database == "" {
		database = b.RequestDefaultDatabase
	}
	if database != "" {
		if err := relation.ValidateIdentifier(database); err != nil && b.relationErr == nil {
			b.relationErr = fmt.Errorf("invalid physical relation database %q: %w", database, err)
		}
	}
	if err := relation.ValidateIdentifier(table.Name.O); err != nil && b.relationErr == nil {
		b.relationErr = fmt.Errorf("invalid physical relation table %q: %w", table.Name.O, err)
	}
	identity := b.Canonicalizer.Identity(database, table.Name.O)

	vt.Type = VTablePhysical
	vt.TableName = table
	vt.RealName = table.Name
	vt.Schema = parser.NewCIStr(identity.DisplayDatabase)
	vt.relationKey = identity.Key
	vt.relationIdentity = identity
	vt.QueryBlockID = b.currentQueryBlockID
	vt.IndexHints = table.IndexHints
	vt.Alias = alias
	vt.canonicalizer = b.Canonicalizer
	if alias.O != "" {
		vt.Name = alias
	} else {
		vt.Name = table.Name
	}
}

func (b *VirtualTableBuilder) populatePhysicalColumns(table *VirtualTable) {
	if table == nil || !table.IsPhysical() {
		return
	}
	cols := b.ColumnProvider.GetTableColumns(table.RelationKey().Database, table.RelationKey().Table)
	for _, colName := range cols {
		col := &parser.ColumnName{
			Name: parser.NewCIStr(colName), Table: parser.NewCIStr(table.GetNameO()), ResolvedName: parser.NewCIStr(colName),
		}
		if table.GetRealNameL() != "" {
			col.ResolvedTable = parser.NewCIStr(table.GetRealNameO())
		}
		table.AvailableColumns.Add(NewVirtualField(col, VFieldSelect))
	}
	for _, pkCol := range b.ColumnProvider.GetPrimaryKeyColumns(table.RelationKey().Database, table.RelationKey().Table) {
		table.PKColumns.Add(strings.ToLower(pkCol))
	}
}

// buildFromTableSource 从 TableSource 构建虚拟表
func (b *VirtualTableBuilder) buildFromTableSource(ts *parser.TableSource, parent *VirtualTable) {
	switch source := ts.Source.(type) {
	case *parser.TableName:
		parent.tableSource = ts
		tableName := strings.ToLower(source.Name.O)

		// A qualified name is always physical, even if its table component
		// matches a CTE visible in this scope.
		if source.Schema.O == "" {
			if cteDef, ok := b.lookupCTE(tableName); ok {
				parent.Type = VTableCTERef
				parent.CTERef = cteDef
				parent.RealName = source.Name
				if ts.AsName.L != "" {
					parent.Name = ts.AsName
					parent.Alias = ts.AsName
				} else {
					parent.Name = source.Name
				}
				// 继承 CTE 定义的输出列作为 AvailableColumns（深拷贝 ColumnName，用别名重映射表名）
				for _, f := range cteDef.SelectFields.All() {
					cloned := f.Clone()
					if cloned.Column != nil {
						// 深拷贝 ColumnName 以避免修改 CTE 定义体的字段
						newCol := *cloned.Column
						newCol.Table = parser.NewCIStr(parent.GetNameO())
						if newCol.ResolvedTable.L == "" && cteDef.RealName.L != "" {
							newCol.ResolvedTable = cteDef.RealName
						}
						cloned.Column = &newCol
					}
					parent.AvailableColumns.Add(cloned)
				}
				return
			}
		}

		// 物理表
		b.bindPhysicalRelation(parent, source, ts.AsName)
		b.populatePhysicalColumns(parent)

	case *parser.SelectStmt:
		// 子查询（派生表）
		selVt := b.buildFromSelect(source)
		if ts.AsName.L != "" {
			parent.RealName = ts.AsName
			parent.AddChild(selVt)
		}
	case *parser.SetOprStmt:
		// UNION 子查询
		selVt := b.buildFromSetOpr(source)
		if ts.AsName.L != "" {
			selVt.Name = ts.AsName
		}
		parent.AddChild(selVt)
	}
}

// extractSelectFields 提取 SELECT 字段
func (b *VirtualTableBuilder) extractSelectFields(fields *parser.FieldList, vt *VirtualTable) {
	if fields == nil {
		return
	}

	for _, field := range fields.Fields {
		if field.WildCard != nil {
			// SELECT * 或 table.*，先添加占位符，后续展开
			vf := &VirtualField{
				FieldType: VFieldSelect,
				IsExpr:    true,
			}
			// 标记这是一个通配符
			if field.WildCard.Table.L != "" {
				// table.*
				vf.SelectAlias = field.WildCard.Table.L + ".*"
			} else {
				// *
				vf.SelectAlias = "*"
			}
			vt.selectWildcards = append(vt.selectWildcards, vf.SelectAlias)
			vt.SelectFields.Add(vf)
		} else {
			// 普通字段，没有处理表达式
			vf := NewVirtualFieldFromSelectField(field)
			if vf != nil {
				vt.SelectFields.Add(vf)
			}
		}
	}
}

// extractWhereFields 提取 WHERE 条件中引用的字段
func (b *VirtualTableBuilder) extractWhereFields(expr parser.ExprNode, vt *VirtualTable) {
	cols := extractColumnsFromExprCustom(expr)
	for _, col := range cols {
		vf := NewVirtualField(col, VFieldWhere)
		vt.WhereFields.Add(vf)
	}
}

// extractSelectSubqueries 提取 SELECT 字段中的子查询
func (b *VirtualTableBuilder) extractSelectSubqueries(fields *parser.FieldList, vt *VirtualTable) {
	if fields == nil {
		return
	}
	for _, field := range fields.Fields {
		if field.WildCard != nil || field.Expr == nil {
			continue
		}
		subStmts := extractSubqueryStmtsFromExpr(field.Expr)
		for _, subStmt := range subStmts {
			subVt := b.buildFromSelect(subStmt)
			vt.AddSelectSub(subVt)
		}
	}
}

// extractWhereSubqueries 提取 WHERE 子句中的子查询
func (b *VirtualTableBuilder) extractWhereSubqueries(expr parser.ExprNode, vt *VirtualTable) {
	subqueryStmts := extractSubqueryStmtsFromExpr(expr)
	for _, subStmt := range subqueryStmts {
		subVt := b.buildFromSelect(subStmt)
		vt.AddWhereSub(subVt)
	}
}

// extractOrderFields 提取 ORDER BY 字段
func (b *VirtualTableBuilder) extractOrderFields(orderBy *parser.OrderByClause, vt *VirtualTable) {
	if orderBy == nil {
		return
	}

	for _, item := range orderBy.Items {
		fieldType := VFieldOrder
		if item.Desc {
			fieldType = VFieldOrderDesc
		}
		if vf := virtualFieldFromOrderGroupExpr(item.Expr, fieldType, vt); vf != nil {
			vt.OrderFields.Add(vf)
		}
	}
}

// extractGroupFields 提取 GROUP BY 字段
func (b *VirtualTableBuilder) extractGroupFields(groupBy *parser.GroupByClause, vt *VirtualTable) {
	if groupBy == nil {
		return
	}

	for _, item := range groupBy.Items {
		if vf := virtualFieldFromOrderGroupExpr(item.Expr, VFieldGroup, vt); vf != nil {
			vt.GroupFields.Add(vf)
		}
	}
}

// virtualFieldFromOrderGroupExpr resolves SELECT aliases without turning an
// expression alias into a physical column. Computed aliases retain only their
// base-column dependencies for coverage analysis.
func virtualFieldFromOrderGroupExpr(expr parser.ExprNode, fieldType VirtualFieldType, vt *VirtualTable) *VirtualField {
	col := parser.ExtractColumn(expr)
	if col == nil {
		return NewVirtualFieldFromExpr(expr, fieldType)
	}
	if vt != nil && col.Table.L == "" && vt.SelectFields != nil {
		if selected := vt.SelectFields.FindByAlias(col.Name.L); selected != nil {
			return selected.CloneWithType(fieldType)
		}
	}
	return NewVirtualField(col, fieldType)
}

// distributeJoinFieldsToChildren 将 VTableJoin 的 JoinFields 分发到直接子表的 JoinFields
// 根据字段归属分发到子表：每个字段只在当前 JOIN 节点分发一次。
func distributeJoinFieldsToChildren(vt *VirtualTable) {
	if vt == nil || vt.JoinInfo == nil || vt.JoinFields.IsEmpty() || len(vt.Children) == 0 {
		return
	}

	// 按归属分发到对应 child（包括 JOIN ON 与 USING，以及上层传播下来的字段）
	vt.JoinFields.ForEach(func(field *VirtualField) bool {
		if field == nil || field.Column == nil {
			return true
		}
		for _, child := range vt.Children {
			if fieldBelongsToVirtualTable(field.Column, child) {
				cloned := field.Clone()
				child.JoinFields.Add(cloned)
			}
		}
		return true
	})
}

// distributeJoinLookupFieldsToChildren propagates the classified lookup-key
// subset independently from the complete JOIN evidence. An initialized empty
// set is meaningful: it prevents residual predicates from falling back to the
// legacy JoinFields behavior on builder-created tables.
func distributeJoinLookupFieldsToChildren(vt *VirtualTable) {
	if vt == nil || vt.JoinInfo == nil || vt.JoinLookupFields == nil || len(vt.Children) == 0 {
		return
	}

	for _, child := range vt.Children {
		if child.JoinLookupFields == nil {
			child.JoinLookupFields = NewVirtualFieldSet()
		}
	}
	vt.JoinLookupFields.ForEach(func(field *VirtualField) bool {
		if field == nil || field.Column == nil {
			return true
		}
		for _, child := range vt.Children {
			if fieldBelongsToVirtualTable(field.Column, child) {
				child.JoinLookupFields.Add(field.Clone())
			}
		}
		return true
	})
}

// fieldBelongsToVirtualTable 判断列是否属于指定虚拟表（递归检查子表）
func fieldBelongsToVirtualTable(col *parser.ColumnName, vt *VirtualTable) bool {
	if col == nil || vt == nil {
		return false
	}

	if ref := col.CachedTableRef; ref != nil && vt.tableSource != nil {
		return vt.tableSource == ref
	}
	if qualifier := col.Table.L; qualifier != "" {
		// A FROM alias hides its physical name. In a self join both sides
		// can have the same ResolvedTable while only one owns this qualifier.
		if qualifier == vt.GetNameL() && (col.Schema.O == "" || vt.canonicalizer.Identifier(col.Schema.O) == vt.GetSchemaL()) {
			return true
		}
	} else if tableL := col.ResolvedTable.L; tableL == "" {
		// USING columns can belong to both inputs.
		return vt.AvailableColumns.ContainsColumn(col.GetColumnNameL())
	} else if vt.IsTable(tableL) {
		return true
	}

	// 递归检查子表
	for _, child := range vt.Children {
		if fieldBelongsToVirtualTable(col, child) {
			return true
		}
	}
	return false
}

// propagateJoinFields distributes each query block's join keys exactly once,
// including joins inside expression subqueries and CTE definitions.
func propagateJoinFields(vt *VirtualTable) {
	if vt == nil {
		return
	}

	if vt.Type == VTableJoin && len(vt.Children) > 0 && !vt.JoinFields.IsEmpty() {
		distributeJoinFieldsToChildren(vt)
	}
	if vt.Type == VTableJoin && len(vt.Children) > 0 && vt.JoinLookupFields != nil {
		distributeJoinLookupFieldsToChildren(vt)
	}

	// 递归处理 CTE 定义体（确保 CTE 内部 JOIN 字段也被传播）
	for _, cteDef := range vt.CTEDefs {
		propagateJoinFields(cteDef)
	}

	for _, child := range vt.Children {
		propagateJoinFields(child)
	}
	for _, subquery := range vt.SelectSubs {
		propagateJoinFields(subquery)
	}
	for _, subquery := range vt.WhereSubs {
		propagateJoinFields(subquery)
	}
}

// postProcess 后处理：展开 SELECT *，检测阻止标志，计算下推
func (b *VirtualTableBuilder) postProcess(vt *VirtualTable) {
	if vt == nil {
		return
	}

	b.postProcessSelectFields(vt)
	b.collectProjectedColumns(vt)

	// 递归传播 JoinInfo.Columns（处理多层 JOIN 嵌套）
	propagateJoinFields(vt)

	// 检测阻止下推标志
	detectBlockFlags(vt)

	// 计算下推
	checker := NewPushdownChecker()
	checker.ComputePushdown(vt)

	// 再检查where中存在 select中不存在的列，将其加到select fields中
	if vt.WhereFields.Len() > 0 {
		vt.addToSelectFields(vt.WhereFields)
	}
	if vt.OrderFields.Len() > 0 {
		vt.addToSelectFields(vt.OrderFields)
	}
	if vt.GroupFields.Len() > 0 {
		vt.addToSelectFields(vt.GroupFields)
	}
	resolveAllFieldSetsRealTable(vt)
	resolveWhereDNFRealTable(vt)

	// 收集所有列名到 AllColumns
	b.collectAllColumns(vt)
	b.distributeRequiredColumns(vt)
}

// distributeRequiredColumns preserves dependencies even when a predicate cannot
// be pushed to a scan. Binding and query-block identity, not DNF consumption,
// determine which physical occurrence must supply each column.
func (b *VirtualTableBuilder) distributeRequiredColumns(root *VirtualTable) {
	tablesByBlock := make(map[int][]*VirtualTable)
	root.Walk(func(node *VirtualTable) bool {
		if node.IsPhysical() {
			tablesByBlock[node.QueryBlockID] = append(tablesByBlock[node.QueryBlockID], node)
		}
		return true
	})
	root.Walk(func(node *VirtualTable) bool {
		tables := tablesByBlock[node.QueryBlockID]
		add := func(column *parser.ColumnName) {
			if column == nil {
				return
			}
			if column.CachedTableRef != nil {
				if source, ok := column.CachedTableRef.Source.(*parser.TableName); ok {
					for _, table := range tables {
						if table.TableName == source {
							table.AllColumns.Add(column.GetColumnNameL())
							return
						}
					}
					return
				}
			}
			if table := projectedColumnTable(column, tables); table != nil {
				table.AllColumns.Add(column.GetColumnNameL())
			}
		}
		for _, fields := range []*VirtualFieldSet{node.SelectFields, node.WhereFields, node.JoinFields, node.OrderFields, node.GroupFields} {
			if fields == nil {
				continue
			}
			for _, field := range fields.All() {
				add(field.Column)
				for _, column := range field.Columns {
					add(column)
				}
			}
		}
		for _, column := range havingDependencyColumns(node) {
			add(column)
		}
		return true
	})
}

// collectProjectedColumns preserves the physical dependencies of each
// query block's original SELECT list before predicate/order/group fields are
// appended to SelectFields for optimizer pushdown.
func (b *VirtualTableBuilder) collectProjectedColumns(vt *VirtualTable) {
	if vt == nil {
		return
	}

	if _, ok := vt.StmtNode.(*parser.SelectStmt); ok {
		b.distributeProjectedColumns(vt)
	}

	for _, cteDef := range vt.CTEDefs {
		b.collectProjectedColumns(cteDef)
	}
	for _, child := range vt.Children {
		b.collectProjectedColumns(child)
	}
	for _, sub := range vt.SelectSubs {
		b.collectProjectedColumns(sub)
	}
	for _, sub := range vt.WhereSubs {
		b.collectProjectedColumns(sub)
	}
}

func (b *VirtualTableBuilder) distributeProjectedColumns(query *VirtualTable) {
	physical := query.AllPhysicalTables()
	tables := make([]*VirtualTable, 0, len(physical))
	for _, table := range physical {
		if table.QueryBlockID == query.QueryBlockID {
			table.CoveringIndexEligible = true
			tables = append(tables, table)
		}
	}
	if len(tables) == 0 {
		return
	}

	for _, wildcard := range query.selectWildcards {
		if wildcard == "*" {
			for _, table := range tables {
				table.HasWildcardProjection = true
			}
			continue
		}
		tableName := strings.TrimSuffix(wildcard, ".*")
		for _, table := range tables {
			if table.IsTable(tableName) {
				table.HasWildcardProjection = true
			}
		}
	}

	for _, field := range query.SelectFields.All() {
		b.addProjectedColumn(field.Column, tables)
		for _, col := range field.Columns {
			b.addProjectedColumn(col, tables)
		}
	}
}

func (b *VirtualTableBuilder) addProjectedColumn(col *parser.ColumnName, tables []*VirtualTable) {
	if col == nil || col.GetColumnNameL() == "" {
		return
	}
	if table := projectedColumnTable(col, tables); table != nil {
		table.ProjectedColumns.Add(col.GetColumnNameL())
	}
}

func projectedColumnTable(col *parser.ColumnName, tables []*VirtualTable) *VirtualTable {
	if col == nil {
		return nil
	}

	if col.CachedTableRef != nil {
		if source, ok := col.CachedTableRef.Source.(*parser.TableName); ok {
			for _, table := range tables {
				if table.TableName == source {
					return table
				}
			}
		}
	}

	if originalTable := col.GetOriginalTableNameL(); originalTable != "" {
		if table := uniqueProjectedTable(tables, func(table *VirtualTable) bool {
			return table.IsTable(originalTable)
		}); table != nil {
			return table
		}
	}

	if resolvedTable := col.GetResolvedPhysicalTableNameL(); resolvedTable != "" {
		resolvedSchema := col.GetSchemaNameL()
		if table := uniqueProjectedTable(tables, func(table *VirtualTable) bool {
			if !strings.EqualFold(table.GetRealNameL(), resolvedTable) {
				return false
			}
			return resolvedSchema == "" || strings.EqualFold(table.Schema.L, resolvedSchema)
		}); table != nil {
			return table
		}
	}

	column := col.GetColumnNameL()
	return uniqueProjectedTable(tables, func(table *VirtualTable) bool {
		return table.AvailableColumns.ContainsColumn(column)
	})
}

func uniqueProjectedTable(tables []*VirtualTable, match func(*VirtualTable) bool) *VirtualTable {
	var result *VirtualTable
	for _, table := range tables {
		if !match(table) {
			continue
		}
		if result != nil {
			return nil
		}
		result = table
	}
	return result
}

func (b *VirtualTableBuilder) collectAllColumns(vt *VirtualTable) {
	if vt == nil {
		return
	}

	// 从已解析的字段集合提取（SELECT * 已在 expandSelectStar 中展开）
	addFieldSetToAllColumns(vt.SelectFields, vt.AllColumns)
	addFieldSetToAllColumns(vt.WhereFields, vt.AllColumns)
	addFieldSetToAllColumns(vt.OrderFields, vt.AllColumns)
	addFieldSetToAllColumns(vt.GroupFields, vt.AllColumns)
	addFieldSetToAllColumns(vt.JoinFields, vt.AllColumns)

	// HAVING aliases contribute their SELECT expression's physical inputs.
	if vt.Having != nil {
		addColumnsToSet(havingDependencyColumns(vt), vt.AllColumns)
	}

	// UPDATE SET 子句中的列
	if s, ok := vt.StmtNode.(*parser.UpdateStmt); ok {
		for _, assign := range s.List {
			if assign.Column != nil && assign.Column.GetColumnNameL() != "" {
				vt.AllColumns.Add(assign.Column.GetColumnNameL())
			}
			if assign.Expr != nil {
				addColumnsToSet(extractColumnsFromExprCustom(assign.Expr), vt.AllColumns)
			}
		}
	}
}

// havingDependencyColumns resolves aliases within their owning query block
// without rewriting the predicate or crossing into nested subqueries.
func havingDependencyColumns(vt *VirtualTable) []*parser.ColumnName {
	if vt == nil || vt.Having == nil {
		return nil
	}
	var columns []*parser.ColumnName
	for _, column := range extractColumnsFromExprCustom(vt.Having) {
		if column.Table.L == "" && column.Schema.L == "" && vt.SelectFields != nil {
			if selected := vt.SelectFields.FindByAlias(column.Name.L); selected != nil {
				if selected.Column != nil {
					columns = append(columns, selected.Column)
				}
				columns = append(columns, selected.Columns...)
				continue
			}
		}
		columns = append(columns, column)
	}
	return columns
}

// addFieldSetToAllColumns 从字段集合提取列名添加到 AllColumns
func addFieldSetToAllColumns(fields *VirtualFieldSet, allCols *collections.SortedSet[string]) {
	if fields == nil || fields.IsEmpty() {
		return
	}
	for _, f := range fields.All() {
		if f.Column != nil && f.Column.GetColumnNameL() != "" {
			allCols.Add(f.Column.GetColumnNameL())
		}
		for _, col := range f.Columns {
			if col != nil && col.GetColumnNameL() != "" {
				allCols.Add(col.GetColumnNameL())
			}
		}
	}
}

// addColumnsToSet 将列名添加到集合中
func addColumnsToSet(cols []*parser.ColumnName, set *collections.SortedSet[string]) {
	for _, col := range cols {
		if col != nil && col.GetColumnNameL() != "" {
			set.Add(col.GetColumnNameL())
		}
	}
}

func (b *VirtualTableBuilder) postProcessSelectFields(vt *VirtualTable) {

	// 先递归处理子表
	for _, child := range vt.Children {
		b.postProcessSelectFields(child)
	}
	for _, sub := range vt.SelectSubs {
		b.postProcessSelectFields(sub)
	}
	for _, sub := range vt.WhereSubs {
		b.postProcessSelectFields(sub)
	}

	// 展开 SELECT *（从内到外）
	b.expandSelectStar(vt)
}

// expandSelectStar 展开 SELECT *
func (b *VirtualTableBuilder) expandSelectStar(vt *VirtualTable) {
	if vt.SelectFields.IsEmpty() {
		return
	}

	expanded := NewVirtualFieldSet()
	for _, field := range vt.SelectFields.All() {
		if field.SelectAlias == "*" {
			// SELECT *：从所有子表获取可用列
			if len(vt.Children) > 0 {
				for _, child := range vt.Children {
					// 优先使用 AvailableColumns（物理表），否则使用 SelectFields（子查询）
					if !child.AvailableColumns.IsEmpty() {
						expanded.MergeCloned(child.AvailableColumns)
					} else {
						expanded.MergeCloned(child.SelectFields)
					}
				}
			} else {
				// 没有子表时，使用当前表的 AvailableColumns（物理表的情况）
				expanded.MergeCloned(vt.AvailableColumns)
			}
		} else if len(field.SelectAlias) > 2 && field.SelectAlias[len(field.SelectAlias)-2:] == ".*" {
			// table.*：从指定子表获取列
			tableName := field.SelectAlias[:len(field.SelectAlias)-2]
			found := false
			for _, child := range vt.Children {
				if child.IsTable(tableName) {
					if !child.AvailableColumns.IsEmpty() {
						expanded.MergeCloned(child.AvailableColumns)
					} else {
						expanded.MergeCloned(child.SelectFields)
					}
					found = true
					break
				}
			}
			// 如果没找到子表，检查当前表是否匹配
			if !found && vt.IsTable(tableName) {
				expanded.MergeCloned(vt.AvailableColumns)
			}
		} else {
			// 普通字段
			expanded.Add(field)
		}
	}

	vt.SelectFields = expanded
}

// extractSelectStmtFromNode 从 AST 节点中提取 SelectStmt
// 处理两种情况：
// 1. 直接是 *parser.SelectStmt（不带括号的 UNION）
// 2. 是 *parser.SetOprSelectList（带括号的 UNION，如 (SELECT ...) UNION (SELECT ...)）
func extractSelectStmtFromNode(node parser.Node) *parser.SelectStmt {
	switch n := node.(type) {
	case *parser.SelectStmt:
		return n
	case *parser.SetOprSelectList:
		// 带括号时，SelectStmt 在 Selects[0] 中
		if len(n.Selects) > 0 {
			if selectStmt, ok := n.Selects[0].(*parser.SelectStmt); ok {
				return selectStmt
			}
		}
	}
	return nil
}

// collectWhereSubqueryBlocks 收集 WHERE 子查询相关的 ExplainQueryBlock
// 只包括：
// 1. attached_subqueries（WHERE 子查询的标准位置）
// 2. first_match 表（semi-join 优化的 EXISTS/IN 子查询）
// 3. <subqueryN> 形式的 materialized_from_subquery（IN 子查询被物化）
// 不包括：
// - select_list_subqueries（SELECT 列表中的标量子查询）
// - 普通别名的 materialized_from_subquery（派生表的物化）
func collectWhereSubqueryBlocks(qb *ExplainQueryBlock) []*ExplainQueryBlock {
	var result []*ExplainQueryBlock
	if qb == nil {
		return result
	}

	// 1. 从 attached_subqueries 中获取（这些是 WHERE 子查询）
	for _, sub := range qb.AttachedSubqueries {
		if sub.Explain != nil {
			result = append(result, sub.Explain)
		}
	}

	// 2. 从 nested_loop 中获取
	for _, item := range qb.NestedLoop {
		if item.Table != nil {
			// a) semi-join优化：当表有first_match字段时，说明这是一个被优化的EXISTS子查询
			if item.Table.FirstMatch != "" {
				virtualQB := &ExplainQueryBlock{
					Table: item.Table,
				}
				if item.Table.CostInfo != nil {
					virtualQB.CostInfo = item.Table.CostInfo
				}
				result = append(result, virtualQB)
			}
			// b) IN 子查询被物化：表名以 <subquery 开头（如 <subquery2>）
			if strings.HasPrefix(item.Table.TableName, "<subquery") && item.Table.MaterializedFromSubquery != nil {
				if item.Table.MaterializedFromSubquery.Explain != nil {
					result = append(result, item.Table.MaterializedFromSubquery.Explain)
				}
			}
		}
	}

	// 3. 从 ordering_operation 中获取
	if qb.OrderingOperation != nil {
		result = append(result, collectWhereSubqueryBlocksFromOrdering(qb.OrderingOperation)...)
	}

	// 4. 从 grouping_operation 中获取
	if qb.GroupingOperation != nil {
		result = append(result, collectWhereSubqueryBlocksFromGrouping(qb.GroupingOperation)...)
	}

	// 5. 从 duplicates_removal 中获取
	if qb.DuplicatesRemoval != nil {
		result = append(result, collectWhereSubqueryBlocksFromDuplicates(qb.DuplicatesRemoval)...)
	}

	return result
}

// collectWhereSubqueryBlocksFromOrdering 从 OrderingOperation 收集 WHERE 子查询 ExplainQueryBlock
// 收集 first_match 表和 <subqueryN> 形式的物化子查询
func collectWhereSubqueryBlocksFromOrdering(op *ExplainOrderingOperation) []*ExplainQueryBlock {
	var result []*ExplainQueryBlock
	if op == nil {
		return result
	}

	for _, item := range op.NestedLoop {
		if item.Table != nil {
			// first_match 表
			if item.Table.FirstMatch != "" {
				virtualQB := &ExplainQueryBlock{
					Table: item.Table,
				}
				if item.Table.CostInfo != nil {
					virtualQB.CostInfo = item.Table.CostInfo
				}
				result = append(result, virtualQB)
			}
			// <subqueryN> 形式的物化子查询
			if strings.HasPrefix(item.Table.TableName, "<subquery") && item.Table.MaterializedFromSubquery != nil {
				if item.Table.MaterializedFromSubquery.Explain != nil {
					result = append(result, item.Table.MaterializedFromSubquery.Explain)
				}
			}
		}
		// 递归处理嵌套在 NestedLoopItem 中的 DuplicatesRemoval
		if item.DuplicatesRemoval != nil {
			result = append(result, collectWhereSubqueryBlocksFromDuplicates(item.DuplicatesRemoval)...)
		}
	}

	return result
}

// collectWhereSubqueryBlocksFromGrouping 从 GroupingOperation 收集 WHERE 子查询 ExplainQueryBlock
// 收集 first_match 表和 <subqueryN> 形式的物化子查询
func collectWhereSubqueryBlocksFromGrouping(op *ExplainGroupingOperation) []*ExplainQueryBlock {
	var result []*ExplainQueryBlock
	if op == nil {
		return result
	}

	for _, item := range op.NestedLoop {
		if item.Table != nil {
			// first_match 表
			if item.Table.FirstMatch != "" {
				virtualQB := &ExplainQueryBlock{
					Table: item.Table,
				}
				if item.Table.CostInfo != nil {
					virtualQB.CostInfo = item.Table.CostInfo
				}
				result = append(result, virtualQB)
			}
			// <subqueryN> 形式的物化子查询
			if strings.HasPrefix(item.Table.TableName, "<subquery") && item.Table.MaterializedFromSubquery != nil {
				if item.Table.MaterializedFromSubquery.Explain != nil {
					result = append(result, item.Table.MaterializedFromSubquery.Explain)
				}
			}
		}
		// 递归处理嵌套在 NestedLoopItem 中的 DuplicatesRemoval
		if item.DuplicatesRemoval != nil {
			result = append(result, collectWhereSubqueryBlocksFromDuplicates(item.DuplicatesRemoval)...)
		}
	}

	return result
}

// collectWhereSubqueryBlocksFromDuplicates 从 DuplicatesRemoval 收集 WHERE 子查询 ExplainQueryBlock
// 收集 first_match 表和 <subqueryN> 形式的物化子查询
func collectWhereSubqueryBlocksFromDuplicates(dr *ExplainDuplicatesRemoval) []*ExplainQueryBlock {
	var result []*ExplainQueryBlock
	if dr == nil {
		return result
	}

	for _, item := range dr.NestedLoop {
		if item.Table != nil {
			// first_match 表
			if item.Table.FirstMatch != "" {
				virtualQB := &ExplainQueryBlock{
					Table: item.Table,
				}
				if item.Table.CostInfo != nil {
					virtualQB.CostInfo = item.Table.CostInfo
				}
				result = append(result, virtualQB)
			}
			// <subqueryN> 形式的物化子查询
			if strings.HasPrefix(item.Table.TableName, "<subquery") && item.Table.MaterializedFromSubquery != nil {
				if item.Table.MaterializedFromSubquery.Explain != nil {
					result = append(result, item.Table.MaterializedFromSubquery.Explain)
				}
			}
		}
		// 递归处理嵌套在 NestedLoopItem 中的 DuplicatesRemoval
		if item.DuplicatesRemoval != nil {
			result = append(result, collectWhereSubqueryBlocksFromDuplicates(item.DuplicatesRemoval)...)
		}
	}

	return result
}

// extractSubqueryStmtsFromExpr 从表达式中提取子查询语句
func extractSubqueryStmtsFromExpr(expr parser.ExprNode) []*parser.SelectStmt {
	var result []*parser.SelectStmt
	if expr == nil {
		return result
	}

	switch e := expr.(type) {
	case *parser.SubqueryExpr:
		if selectStmt, ok := e.Query.(*parser.SelectStmt); ok {
			result = append(result, selectStmt)
		}
	case *parser.BinaryOperationExpr:
		result = append(result, extractSubqueryStmtsFromExpr(e.L)...)
		result = append(result, extractSubqueryStmtsFromExpr(e.R)...)
	case *parser.UnaryOperationExpr:
		result = append(result, extractSubqueryStmtsFromExpr(e.V)...)
	case *parser.PatternInExpr:
		if e.Sel != nil {
			result = append(result, extractSubqueryStmtsFromExpr(e.Sel)...)
		}
		for _, item := range e.List {
			result = append(result, extractSubqueryStmtsFromExpr(item)...)
		}
	case *parser.ExistsSubqueryExpr:
		if e.Sel != nil {
			result = append(result, extractSubqueryStmtsFromExpr(e.Sel)...)
		}
	case *parser.CompareSubqueryExpr:
		result = append(result, extractSubqueryStmtsFromExpr(e.L)...)
		if e.R != nil {
			result = append(result, extractSubqueryStmtsFromExpr(e.R)...)
		}
	case *parser.ParenthesesExpr:
		result = append(result, extractSubqueryStmtsFromExpr(e.Expr)...)
	}

	return result
}

// extractColumnsFromExprCustom 从表达式中提取所有列名
func extractColumnsFromExprCustom(expr parser.ExprNode) []*parser.ColumnName {
	if expr == nil {
		return nil
	}

	var cols []*parser.ColumnName

	switch e := expr.(type) {
	case *parser.ColumnNameExpr:
		if e.Name != nil {
			cols = append(cols, e.Name)
		}
	case *parser.BinaryOperationExpr:
		cols = append(cols, extractColumnsFromExprCustom(e.L)...)
		cols = append(cols, extractColumnsFromExprCustom(e.R)...)
	case *parser.UnaryOperationExpr:
		cols = append(cols, extractColumnsFromExprCustom(e.V)...)
	case *parser.ParenthesesExpr:
		cols = append(cols, extractColumnsFromExprCustom(e.Expr)...)
	case *parser.PatternInExpr:
		cols = append(cols, extractColumnsFromExprCustom(e.Expr)...)
		for _, item := range e.List {
			cols = append(cols, extractColumnsFromExprCustom(item)...)
		}
	case *parser.BetweenExpr:
		cols = append(cols, extractColumnsFromExprCustom(e.Expr)...)
		cols = append(cols, extractColumnsFromExprCustom(e.Left)...)
		cols = append(cols, extractColumnsFromExprCustom(e.Right)...)
	case *parser.IsNullExpr:
		cols = append(cols, extractColumnsFromExprCustom(e.Expr)...)
	case *parser.FuncCallExpr:
		for _, arg := range e.Args {
			cols = append(cols, extractColumnsFromExprCustom(arg)...)
		}
	case *parser.AggregateFuncExpr:
		for _, arg := range e.Args {
			cols = append(cols, extractColumnsFromExprCustom(arg)...)
		}
	case *parser.WindowFuncExpr:
		for _, arg := range e.Args {
			cols = append(cols, extractColumnsFromExprCustom(arg)...)
		}
	case *parser.FuncCastExpr:
		cols = append(cols, extractColumnsFromExprCustom(e.Expr)...)
	case *parser.CaseExpr:
		cols = append(cols, extractColumnsFromExprCustom(e.Value)...)
		for _, wc := range e.WhenClauses {
			cols = append(cols, extractColumnsFromExprCustom(wc.Expr)...)
			cols = append(cols, extractColumnsFromExprCustom(wc.Result)...)
		}
		cols = append(cols, extractColumnsFromExprCustom(e.ElseClause)...)
	case *parser.PatternLikeOrIlikeExpr:
		cols = append(cols, extractColumnsFromExprCustom(e.Expr)...)
		cols = append(cols, extractColumnsFromExprCustom(e.Pattern)...)
	case *parser.PatternRegexpExpr:
		cols = append(cols, extractColumnsFromExprCustom(e.Expr)...)
		cols = append(cols, extractColumnsFromExprCustom(e.Pattern)...)
	case *parser.IsTruthExpr:
		cols = append(cols, extractColumnsFromExprCustom(e.Expr)...)
	case *parser.RowExpr:
		for _, val := range e.Values {
			cols = append(cols, extractColumnsFromExprCustom(val)...)
		}
	case *parser.SetCollationExpr:
		cols = append(cols, extractColumnsFromExprCustom(e.Expr)...)
	case *parser.ExistsSubqueryExpr, *parser.SubqueryExpr, *parser.CompareSubqueryExpr:
		// 跳过子查询（可能不是本表）
	}

	return cols
}

// hasWindowFunctionCustom 检查表达式中是否包含窗口函数
func hasWindowFunctionCustom(expr parser.ExprNode) bool {
	if expr == nil {
		return false
	}

	switch e := expr.(type) {
	case *parser.WindowFuncExpr:
		return true
	case *parser.BinaryOperationExpr:
		return hasWindowFunctionCustom(e.L) || hasWindowFunctionCustom(e.R)
	case *parser.UnaryOperationExpr:
		return hasWindowFunctionCustom(e.V)
	case *parser.ParenthesesExpr:
		return hasWindowFunctionCustom(e.Expr)
	case *parser.FuncCallExpr:
		for _, arg := range e.Args {
			if hasWindowFunctionCustom(arg) {
				return true
			}
		}
	case *parser.AggregateFuncExpr:
		for _, arg := range e.Args {
			if hasWindowFunctionCustom(arg) {
				return true
			}
		}
	}
	return false
}
