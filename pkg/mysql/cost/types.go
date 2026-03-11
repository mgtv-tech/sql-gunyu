package cost

import (
	"strconv"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
)

// AccessMethod represents different ways to access table data
type AccessMethod string

const (
	AccessMethodTableScan      AccessMethod = "ALL"
	AccessMethodIndexRangeScan AccessMethod = "range"
	AccessMethodIndexEqRef     AccessMethod = "eq_ref"
	AccessMethodIndexRef       AccessMethod = "ref"
	AccessMethodConstRow       AccessMethod = "const"
	AccessMethodIndexScan      AccessMethod = "index"
)

// JoinMethod represents different ways to perform joins
type JoinMethod string

const (
	JoinMethodNestedLoopJoin JoinMethod = "NESTED_LOOP"
	JoinMethodHashJoin       JoinMethod = "HASH_JOIN"
	JoinMethodMergeJoin      JoinMethod = "MERGE_JOIN"
)

// TableAccessInfo represents the access method and cost for a single table in a JOIN
// This follows MySQL's EXPLAIN output structure
type TableAccessInfo struct {
	TableName     string       // Table name or alias
	RealTableName string       // Actual table name (without alias)
	AccessType    AccessMethod // Access type: const, eq_ref, ref, range, index, ALL
	PossibleKeys  []string     // Indexes that could potentially be used
	Key           string       // Index actually chosen
	KeyLen        int          // Length of the key used
	Ref           []string     // Columns or constants compared to the index
	Rows          int64        // Estimated rows to examine per lookup
	Filtered      float64      // Percentage of rows filtered by WHERE (0-100)

	// Cost components
	IOCost    float64 // I/O cost per lookup
	CPUCost   float64 // CPU cost per lookup
	TotalCost float64 // Total cost per lookup (IO + CPU)

	// For driver table in nested loop
	IsDriver bool // Is this the driving (outer) table?

	// Additional info
	UsingIndex bool   // Using covering index (no table access needed)
	Details    string // Additional details
}

// MultiTableJoinCost represents the cost estimation for a multi-table JOIN
// Following MySQL's optimizer model for Nested Loop Join
type MultiTableJoinCost struct {
	// Per-table access information, ordered by JOIN sequence
	Tables []*TableAccessInfo

	// Aggregated cost metrics
	TotalRows     int64   // Final output rows after all JOINs
	TotalIOCost   float64 // Total I/O cost
	TotalCPUCost  float64 // Total CPU cost
	TotalCost     float64 // Total cost
	JoinAlgorithm JoinMethod

	// Cost breakdown
	// For Nested Loop: cost = driver_cost + driver_rows × inner_cost
	DriverCost float64 // Cost to scan/access driver table
	InnerCost  float64 // Cost per lookup in inner tables

	Details string
}

// JoinCost represents the cost of a single join operation
type JoinCost struct {
	JoinMethod JoinMethod
	LeftRows   int64
	RightRows  int64
	OutputRows int64
	IOCost     float64
	CPUCost    float64
	TotalCost  float64
	Details    string
}

// SubqueryType represents different types of subqueries
type SubqueryType string

const (
	SubqueryTypeScalar     SubqueryType = "SCALAR"     // 标量子查询，返回单一值
	SubqueryTypeIn         SubqueryType = "IN"         // IN子查询
	SubqueryTypeExists     SubqueryType = "EXISTS"     // EXISTS子查询
	SubqueryTypeNotExists  SubqueryType = "NOT_EXISTS" // NOT EXISTS子查询
	SubqueryTypeCorrelated SubqueryType = "CORRELATED" // 相关子查询
	SubqueryTypeDerived    SubqueryType = "DERIVED"    // 派生表（FROM子句中的子查询）
	SubqueryTypeCompare    SubqueryType = "COMPARE"    // 比较子查询（如 col > ANY/ALL (subquery)）
)

// SubqueryStrategy represents the execution strategy for a subquery
type SubqueryStrategy string

const (
	SubqueryStrategyMaterialization  SubqueryStrategy = "MATERIALIZATION"   // 物化：子查询结果被缓存
	SubqueryStrategySemiJoin         SubqueryStrategy = "SEMI_JOIN"         // 半连接优化
	SubqueryStrategyRowByRow         SubqueryStrategy = "ROW_BY_ROW"        // 逐行执行（相关子查询）
	SubqueryStrategyLooseScan        SubqueryStrategy = "LOOSE_SCAN"        // 松散扫描
	SubqueryStrategyFirstMatch       SubqueryStrategy = "FIRST_MATCH"       // 首次匹配
	SubqueryStrategyDuplicateWeedout SubqueryStrategy = "DUPLICATE_WEEDOUT" // 去重优化
)

// SubqueryCost represents the cost of a subquery execution
type SubqueryCost struct {
	SubqueryType    SubqueryType     // 子查询类型
	Strategy        SubqueryStrategy // 执行策略
	IsCorrelated    bool             // 是否为相关子查询
	OuterRows       int64            // 外层查询的行数（用于计算相关子查询成本）
	SubqueryRows    int64            // 子查询结果行数
	ExecutionCount  int64            // 预计执行次数
	MaterializeCost float64          // 物化成本
	LookupCost      float64          // 查找成本（对于物化的子查询）
	IOCost          float64          // IO成本
	CPUCost         float64          // CPU成本
	TotalCost       float64          // 总成本
	InnerQueryCost  *QueryCost       // 内层查询的成本
	Details         string           // 详细说明
}

// QueryCost represents the estimated cost for executing a query
type QueryCost struct {
	TotalCost          float64
	IOCost             float64
	CPUCost            float64
	EstimatedRows      int64
	AccessMethod       AccessMethod
	IndexUsed          string
	indexesUsed        []string
	NeedsSorting       bool
	NeedsGrouping      bool
	SortCost           float64
	GroupCost          float64
	TempTableCost      float64    // Cost of creating and using temporary tables
	WindowFunctionCost float64    // Cost of window function evaluation
	JoinCosts          []JoinCost // Costs for each join operation
	Details            string

	// Subquery costs
	SubqueryCosts     []SubqueryCost // 子查询成本列表
	TotalSubqueryCost float64        // 所有子查询的总成本

	// MySQL EXPLAIN fields
	// @TODO 对于index没有覆盖所有条件的情况，应该是其他条件的过滤比例
	Filtered            float64 // filtered: Percentage of rows filtered by WHERE (0-100) ,
	RowsExaminedPerScan int64   // rows_examined_per_scan: Number of rows examined
	RowsProducedPerJoin int64   // rows_produced_per_join: Number of rows produced after filtering
}

func (c *QueryCost) MatchedIndexes() []string {
	return c.indexesUsed
}

func ExplainResultToQueryCost(ExplainJSON *explain.ExplainResult) *QueryCost {
	if ExplainJSON == nil || ExplainJSON.QueryBlock == nil {
		return &QueryCost{}
	}

	qb := ExplainJSON.QueryBlock
	qc := &QueryCost{}

	// 1. 总成本
	if qb.CostInfo != nil {
		qc.TotalCost = qb.CostInfo.QueryCost
	}

	// 2. 找到主表访问信息（可能在 Table、NestedLoop、OrderingOperation、GroupingOperation 等中）
	primaryTable := findPrimaryTable(qb)
	if primaryTable != nil {
		qc.AccessMethod = AccessMethod(primaryTable.AccessType)
		qc.Filtered = primaryTable.Filtered
		qc.RowsExaminedPerScan = primaryTable.RowsExaminedPerScan
		qc.RowsProducedPerJoin = primaryTable.RowsProducedPerJoin
		qc.EstimatedRows = primaryTable.RowsExaminedPerScan

		if len(primaryTable.Keys) > 0 {
			qc.IndexUsed = primaryTable.Keys[0]
			qc.indexesUsed = primaryTable.Keys
		}

		if primaryTable.CostInfo != nil {
			qc.IOCost = primaryTable.CostInfo.ReadCost
			qc.CPUCost = primaryTable.CostInfo.EvalCost
		}
	}

	// 3. 排序操作
	if qb.OrderingOperation != nil {
		qc.NeedsSorting = qb.OrderingOperation.UsingFilesort
		if qb.OrderingOperation.CostInfo != nil {
			sortCost, _ := parseSortCost(qb.OrderingOperation.CostInfo)
			qc.SortCost = sortCost
		}
	}

	// 4. 分组操作
	if qb.GroupingOperation != nil {
		qc.NeedsGrouping = true
		if qb.GroupingOperation.CostInfo != nil {
			qc.GroupCost = qb.GroupingOperation.CostInfo.SortCost
		}
	}

	// 5. 临时表成本
	if hasTempTable(qb) {
		// 临时表成本包含在总成本中，这里标记存在
		qc.TempTableCost = estimateTempTableCost(qb)
	}

	// 6. JOIN 成本（nested_loop）
	tables := collectAllTables(qb)
	if len(tables) > 1 {
		for i := 1; i < len(tables); i++ {
			t := tables[i]
			jc := JoinCost{
				JoinMethod: JoinMethodNestedLoopJoin,
				RightRows:  t.RowsExaminedPerScan,
				OutputRows: t.RowsProducedPerJoin,
			}
			if i > 0 {
				jc.LeftRows = tables[i-1].RowsExaminedPerScan
			}
			if t.CostInfo != nil {
				jc.IOCost = t.CostInfo.ReadCost
				jc.CPUCost = t.CostInfo.EvalCost
				jc.TotalCost = t.CostInfo.PrefixCost
			}
			qc.JoinCosts = append(qc.JoinCosts, jc)
		}
	}

	// 7. 子查询成本
	qc.SubqueryCosts, qc.TotalSubqueryCost = collectSubqueryCosts(qb)

	return qc
}

// findPrimaryTable 找到查询块中的主要表访问信息
// 优先级：直接 Table > NestedLoop 第一个 > OrderingOperation 中 > GroupingOperation 中 > DuplicatesRemoval 中
func findPrimaryTable(qb *explain.ExplainQueryBlock) *explain.ExplainTableAccess {
	if qb == nil {
		return nil
	}

	// 直接表访问
	if qb.Table != nil {
		return qb.Table
	}

	// NestedLoop 第一个表（驱动表）
	if len(qb.NestedLoop) > 0 && qb.NestedLoop[0].Table != nil {
		return qb.NestedLoop[0].Table
	}

	// OrderingOperation 中的表
	if qb.OrderingOperation != nil {
		if qb.OrderingOperation.Table != nil {
			return qb.OrderingOperation.Table
		}
		if len(qb.OrderingOperation.NestedLoop) > 0 && qb.OrderingOperation.NestedLoop[0].Table != nil {
			return qb.OrderingOperation.NestedLoop[0].Table
		}
		if qb.OrderingOperation.GroupingOperation != nil {
			return findPrimaryTableFromGrouping(qb.OrderingOperation.GroupingOperation)
		}
		if qb.OrderingOperation.DuplicatesRemoval != nil {
			return findPrimaryTableFromDuplicates(qb.OrderingOperation.DuplicatesRemoval)
		}
	}

	// GroupingOperation 中的表
	if qb.GroupingOperation != nil {
		return findPrimaryTableFromGrouping(qb.GroupingOperation)
	}

	// DuplicatesRemoval 中的表
	if qb.DuplicatesRemoval != nil {
		return findPrimaryTableFromDuplicates(qb.DuplicatesRemoval)
	}

	return nil
}

func findPrimaryTableFromGrouping(op *explain.ExplainGroupingOperation) *explain.ExplainTableAccess {
	if op == nil {
		return nil
	}
	if op.Table != nil {
		return op.Table
	}
	if len(op.NestedLoop) > 0 && op.NestedLoop[0].Table != nil {
		return op.NestedLoop[0].Table
	}
	return nil
}

func findPrimaryTableFromDuplicates(dr *explain.ExplainDuplicatesRemoval) *explain.ExplainTableAccess {
	if dr == nil {
		return nil
	}
	if dr.Table != nil {
		return dr.Table
	}
	if len(dr.NestedLoop) > 0 && dr.NestedLoop[0].Table != nil {
		return dr.NestedLoop[0].Table
	}
	return nil
}

// collectAllTables 收集查询块中所有表访问信息（按执行顺序）
func collectAllTables(qb *explain.ExplainQueryBlock) []*explain.ExplainTableAccess {
	if qb == nil {
		return nil
	}

	var tables []*explain.ExplainTableAccess

	// 直接表
	if qb.Table != nil {
		tables = append(tables, qb.Table)
	}

	// NestedLoop
	for _, item := range qb.NestedLoop {
		if item.Table != nil {
			tables = append(tables, item.Table)
		}
	}

	// OrderingOperation 中的表
	if qb.OrderingOperation != nil {
		tables = append(tables, collectTablesFromOrdering(qb.OrderingOperation)...)
	}

	// GroupingOperation 中的表
	if qb.GroupingOperation != nil {
		tables = append(tables, collectTablesFromGrouping(qb.GroupingOperation)...)
	}

	// DuplicatesRemoval 中的表
	if qb.DuplicatesRemoval != nil {
		tables = append(tables, collectTablesFromDuplicates(qb.DuplicatesRemoval)...)
	}

	return tables
}

func collectTablesFromOrdering(op *explain.ExplainOrderingOperation) []*explain.ExplainTableAccess {
	if op == nil {
		return nil
	}
	var tables []*explain.ExplainTableAccess
	if op.Table != nil {
		tables = append(tables, op.Table)
	}
	for _, item := range op.NestedLoop {
		if item.Table != nil {
			tables = append(tables, item.Table)
		}
	}
	if op.GroupingOperation != nil {
		tables = append(tables, collectTablesFromGrouping(op.GroupingOperation)...)
	}
	if op.DuplicatesRemoval != nil {
		tables = append(tables, collectTablesFromDuplicates(op.DuplicatesRemoval)...)
	}
	return tables
}

func collectTablesFromGrouping(op *explain.ExplainGroupingOperation) []*explain.ExplainTableAccess {
	if op == nil {
		return nil
	}
	var tables []*explain.ExplainTableAccess
	if op.Table != nil {
		tables = append(tables, op.Table)
	}
	for _, item := range op.NestedLoop {
		if item.Table != nil {
			tables = append(tables, item.Table)
		}
	}
	return tables
}

func collectTablesFromDuplicates(dr *explain.ExplainDuplicatesRemoval) []*explain.ExplainTableAccess {
	if dr == nil {
		return nil
	}
	var tables []*explain.ExplainTableAccess
	if dr.Table != nil {
		tables = append(tables, dr.Table)
	}
	for _, item := range dr.NestedLoop {
		if item.Table != nil {
			tables = append(tables, item.Table)
		}
	}
	return tables
}

// hasTempTable 检查查询块是否使用了临时表
func hasTempTable(qb *explain.ExplainQueryBlock) bool {
	if qb.OrderingOperation != nil && qb.OrderingOperation.UsingTemporaryTable {
		return true
	}
	if qb.GroupingOperation != nil && qb.GroupingOperation.UsingTemporaryTable {
		return true
	}
	if qb.DuplicatesRemoval != nil && qb.DuplicatesRemoval.UsingTemporaryTable {
		return true
	}
	// 检查表级别
	tables := collectAllTables(qb)
	for _, t := range tables {
		if t.UsingTemporaryTable {
			return true
		}
	}
	return false
}

// estimateTempTableCost 估算临时表成本
func estimateTempTableCost(qb *explain.ExplainQueryBlock) float64 {
	// MySQL 的临时表创建成本约为 20.0（基于默认 cost model）
	const tempTableCreateCost = 20.0
	var cost float64
	if qb.OrderingOperation != nil && qb.OrderingOperation.UsingTemporaryTable {
		cost += tempTableCreateCost
	}
	if qb.GroupingOperation != nil && qb.GroupingOperation.UsingTemporaryTable {
		cost += tempTableCreateCost
	}
	if qb.DuplicatesRemoval != nil && qb.DuplicatesRemoval.UsingTemporaryTable {
		cost += tempTableCreateCost
	}
	return cost
}

// parseSortCost 从 ExplainJsonCostInfo 中解析排序成本
func parseSortCost(costInfo *explain.ExplainJsonCostInfo) (float64, error) {
	if costInfo == nil {
		return 0, nil
	}
	if costInfo.SortCost != "" {
		return strconv.ParseFloat(costInfo.SortCost, 64)
	}
	return 0, nil
}

// collectSubqueryCosts 收集所有子查询的成本
func collectSubqueryCosts(qb *explain.ExplainQueryBlock) ([]SubqueryCost, float64) {
	if qb == nil {
		return nil, 0
	}

	var costs []SubqueryCost
	var totalCost float64

	// AttachedSubqueries (WHERE 子查询)
	for _, sub := range qb.AttachedSubqueries {
		if sub.Explain == nil {
			continue
		}
		sc := buildSubqueryCost(sub.Explain, sub.Dependent, sub.Cacheable)
		costs = append(costs, sc)
		totalCost += sc.TotalCost
	}

	// SelectListSubqueries (SELECT 列表中的标量子查询)
	for _, sub := range qb.SelectListSubqueries {
		if sub.Explain == nil {
			continue
		}
		sc := buildSubqueryCost(sub.Explain, sub.Dependent, sub.Cacheable)
		sc.SubqueryType = SubqueryTypeScalar
		costs = append(costs, sc)
		totalCost += sc.TotalCost
	}

	// OrderingOperation 中的子查询
	if qb.OrderingOperation != nil {
		for _, sub := range qb.OrderingOperation.SelectListSubqueries {
			if sub.Explain == nil {
				continue
			}
			sc := buildSubqueryCost(sub.Explain, sub.Dependent, sub.Cacheable)
			sc.SubqueryType = SubqueryTypeScalar
			costs = append(costs, sc)
			totalCost += sc.TotalCost
		}
	}

	// GroupingOperation 中的子查询
	if qb.GroupingOperation != nil {
		for _, sub := range qb.GroupingOperation.SelectListSubqueries {
			if sub.Explain == nil {
				continue
			}
			sc := buildSubqueryCost(sub.Explain, sub.Dependent, sub.Cacheable)
			sc.SubqueryType = SubqueryTypeScalar
			costs = append(costs, sc)
			totalCost += sc.TotalCost
		}
	}

	return costs, totalCost
}

// buildSubqueryCost 从子查询的 QueryBlock 构建 SubqueryCost
func buildSubqueryCost(subQB *explain.ExplainQueryBlock, dependent bool, cacheable bool) SubqueryCost {
	sc := SubqueryCost{
		IsCorrelated: dependent,
	}

	if dependent {
		sc.SubqueryType = SubqueryTypeCorrelated
	}

	// 递归计算内层查询成本
	innerResult := &explain.ExplainResult{QueryBlock: subQB}
	sc.InnerQueryCost = ExplainResultToQueryCost(innerResult)
	sc.TotalCost = sc.InnerQueryCost.TotalCost
	sc.IOCost = sc.InnerQueryCost.IOCost
	sc.CPUCost = sc.InnerQueryCost.CPUCost
	sc.SubqueryRows = sc.InnerQueryCost.EstimatedRows

	if !cacheable && dependent {
		sc.Strategy = SubqueryStrategyRowByRow
	} else if cacheable {
		sc.Strategy = SubqueryStrategyMaterialization
		sc.MaterializeCost = sc.TotalCost
	}

	return sc
}
