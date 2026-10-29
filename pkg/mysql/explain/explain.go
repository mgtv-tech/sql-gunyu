package explain

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

type ExplainResult struct {
	QueryBlock *ExplainQueryBlock `json:"query_block"`
	// RawJSON 原始 EXPLAIN FORMAT=JSON 输出
	// 用于在结构化解析无法提取表信息时进行 fallback 遍历
	RawJSON []byte `json:"-"`
}

// ConvertToQueryBlock converts ExplainJsonQueryBlock to ExplainQueryBlock
func ConvertToQueryBlock(block *ExplainJsonQueryBlock) *ExplainQueryBlock {
	return convertToQueryBlock(block)
}

func convertToQueryBlock(block *ExplainJsonQueryBlock) *ExplainQueryBlock {
	if block == nil {
		return nil
	}

	qb := &ExplainQueryBlock{
		SelectID: block.SelectID,
		CostInfo: convertCostInfo(block.CostInfo),
		Table:    convertTableAccess(block.Table),
		Message:  block.Message,
	}

	// 转换嵌套循环连接
	if len(block.NestedLoop) > 0 {
		qb.NestedLoop = make([]*ExplainNestedLoopItem, 0, len(block.NestedLoop))
		for _, item := range block.NestedLoop {
			if item == nil {
				continue
			}
			nlItem := &ExplainNestedLoopItem{
				Table:             convertTableAccess(item.ExplainTable),
				DuplicatesRemoval: convertDuplicatesRemoval(item.DuplicatesRemoval),
			}
			qb.NestedLoop = append(qb.NestedLoop, nlItem)
		}
	}

	// 转换排序操作
	qb.OrderingOperation = convertOrderingOperation(block.ExplainJsonOrderingOperation)

	// 转换分组操作
	qb.GroupingOperation = convertGroupingOperation(block.ExplainJsonGroupingOperation)

	// 转换窗口操作
	qb.WindowingOperation = convertWindowingOperation(block.ExplainJsonWindowingOperation)

	// 转换去重操作
	qb.DuplicatesRemoval = convertDuplicatesRemoval(block.ExplainJsonDuplicatesRemoval)

	// 转换缓冲结果操作
	qb.BufferResult = convertBufferResult(block.ExplainJsonBufferResult)

	// 转换 SELECT 列表子查询
	if len(block.SelectListSubqueries) > 0 {
		qb.SelectListSubqueries = make([]*ExplainAttachedSubquery, 0, len(block.SelectListSubqueries))
		for _, subquery := range block.SelectListSubqueries {
			qb.SelectListSubqueries = append(qb.SelectListSubqueries, convertAttachedSubquery(subquery))
		}
	}

	// 转换优化掉的子查询
	if len(block.Subqueries) > 0 {
		qb.Subqueries = make([]*ExplainSubquery, 0, len(block.Subqueries))
		for _, subquery := range block.Subqueries {
			qb.Subqueries = append(qb.Subqueries, convertSubquery(subquery))
		}
	}

	// 转换附加子查询
	if len(block.AttachedSubqueries) > 0 {
		qb.AttachedSubqueries = make([]*ExplainAttachedSubquery, 0, len(block.AttachedSubqueries))
		for _, subquery := range block.AttachedSubqueries {
			qb.AttachedSubqueries = append(qb.AttachedSubqueries, convertAttachedSubquery(subquery))
		}
	}

	// 转换 UNION 结果
	if block.ExplainJsonUnionResult != nil {
		qb.UnionResult = convertUnionResult(block.ExplainJsonUnionResult)
	}

	promoteTableAttachedSubqueries(qb)

	return qb
}

// promoteTableAttachedSubqueries normalizes MySQL plans that place correlated
// subqueries below the table owning attached_condition instead of directly on
// the query block. Downstream binding and cost code consume the query-block
// representation, so keep both views while avoiding duplicate entries.
func promoteTableAttachedSubqueries(qb *ExplainQueryBlock) {
	if qb == nil {
		return
	}
	seen := make(map[*ExplainAttachedSubquery]bool)
	for _, subquery := range qb.AttachedSubqueries {
		if subquery != nil {
			seen[subquery] = true
		}
	}
	for _, entry := range collectTableAccessListFromQB(qb).entries {
		if entry == nil || entry.access == nil {
			continue
		}
		for _, subquery := range entry.access.attachedSubqueries {
			if subquery == nil || seen[subquery] {
				continue
			}
			seen[subquery] = true
			qb.AttachedSubqueries = append(qb.AttachedSubqueries, subquery)
		}
	}
}

type ExplainQueryBlock struct {
	SelectID             int                        `json:"select_id"`
	CostInfo             *ExplainCostInfo           `json:"cost_info"`
	Table                *ExplainTableAccess        `json:"table"`
	NestedLoop           []*ExplainNestedLoopItem   `json:"nested_loop"`
	OrderingOperation    *ExplainOrderingOperation  `json:"ordering_operation"`
	GroupingOperation    *ExplainGroupingOperation  `json:"grouping_operation"`
	WindowingOperation   *ExplainWindowingOperation `json:"windowing"`
	DuplicatesRemoval    *ExplainDuplicatesRemoval  `json:"duplicates_removal"`
	BufferResult         *ExplainBufferResult       `json:"buffer_result"`
	SelectListSubqueries []*ExplainAttachedSubquery `json:"select_list_subqueries"`
	Subqueries           []*ExplainSubquery         `json:"subqueries"`
	AttachedSubqueries   []*ExplainAttachedSubquery `json:"attached_subqueries"`
	UnionResult          *ExplainUnionResult        `json:"union_result"`
	Message              string                     `json:"message"`
}
type ExplainTableAccess struct {
	TableName                string           `json:"table_name"`
	Partitions               []string         `json:"partitions,omitempty"`
	AccessType               string           `json:"access_type"`
	PossibleKeys             []string         `json:"possible_keys"`
	RawKey                   string           `json:"raw_key"`
	Keys                     []string         `json:"keys"`
	UsedKeyParts             []string         `json:"used_key_parts"`
	KeyLength                int              `json:"key_length"`
	Ref                      []string         `json:"ref"`
	RowsExaminedPerScan      int64            `json:"rows_examined_per_scan"`
	RowsProducedPerJoin      int64            `json:"rows_produced_per_join"`
	Filtered                 float64          `json:"filtered"`
	CostInfo                 *ExplainCostInfo `json:"cost_info"`
	UsedColumns              []string         `json:"used_columns"`
	AttachedCondition        string           `json:"attached_condition"`
	attachedSubqueries       []*ExplainAttachedSubquery
	UsingIndex               bool                         `json:"using_index"`
	UsingMRR                 bool                         `json:"using_mrr"`
	UsingJoinBuffer          string                       `json:"using_join_buffer"`
	UsingFilesort            bool                         `json:"using_filesort"`
	UsingTemporaryTable      bool                         `json:"using_temporary_table"`
	InsertMethod             string                       `json:"insert_method"`
	FirstMatch               string                       `json:"first_match"`
	MaterializedFromSubquery *ExplainMaterializedSubquery `json:"materialized_from_subquery,omitempty"`
}

// GetExplainJoinOrder 返回 EXPLAIN 执行顺序中的表名列表
// 对于 nested loop join，第一个表是驱动表，后续表是被驱动表
// 当结构化解析无法提取表信息时，使用 RawJSON 进行 fallback 遍历
func GetExplainJoinOrder(result *ExplainResult) []string {
	if result == nil {
		return nil
	}
	list := collectTableAccessListWithFallback(result)
	if list == nil {
		return nil
	}
	names := make([]string, 0, len(list.entries))
	for _, entry := range list.entries {
		names = append(names, entry.tableName)
	}
	return names
}

// GetExplainTableAccesses returns main-query table accesses in execution order.
// Subquery tables are intentionally excluded so callers can compare one query
// block against a physical plan without flattening unrelated query blocks.
func GetExplainTableAccesses(result *ExplainResult) []*ExplainTableAccess {
	list := collectTableAccessListWithFallback(result)
	if list == nil {
		return nil
	}
	accesses := make([]*ExplainTableAccess, 0, len(list.entries))
	for _, entry := range list.entries {
		if entry.access != nil {
			accesses = append(accesses, entry.access)
		}
	}
	return accesses
}

// GetAllExplainTableAccesses returns table accesses from the main query block,
// materialized producers, scalar/attached subqueries, and set-operation
// branches. It is intended for whole-plan structural validation rather than
// main-query JOIN-order comparison.
func GetAllExplainTableAccesses(result *ExplainResult) []*ExplainTableAccess {
	if result == nil || result.QueryBlock == nil {
		return nil
	}
	var accesses []*ExplainTableAccess
	seen := make(map[*ExplainTableAccess]bool)
	seenBlocks := make(map[*ExplainQueryBlock]bool)
	var visitQueryBlock func(*ExplainQueryBlock)
	var visitOrdering func(*ExplainOrderingOperation)
	var visitGrouping func(*ExplainGroupingOperation)
	var visitWindow func(*ExplainWindowingOperation)
	var visitDuplicates func(*ExplainDuplicatesRemoval)
	var visitBuffer func(*ExplainBufferResult)
	visitAccess := func(access *ExplainTableAccess) {
		if access == nil {
			return
		}
		if seen[access] {
			return
		}
		seen[access] = true
		accesses = append(accesses, access)
		if access.MaterializedFromSubquery != nil {
			visitQueryBlock(access.MaterializedFromSubquery.Explain)
		}
	}
	visitQueryBlock = func(qb *ExplainQueryBlock) {
		if qb == nil || seenBlocks[qb] {
			return
		}
		seenBlocks[qb] = true
		list := collectTableAccessListFromQB(qb)
		if list != nil {
			for _, entry := range list.entries {
				visitAccess(entry.access)
			}
		}
		for _, subquery := range qb.SelectListSubqueries {
			if subquery != nil {
				visitQueryBlock(subquery.Explain)
			}
		}
		for _, subquery := range qb.AttachedSubqueries {
			if subquery != nil {
				visitQueryBlock(subquery.Explain)
			}
		}
		for _, subquery := range qb.Subqueries {
			if subquery != nil {
				visitQueryBlock(subquery.Explain)
			}
		}
		if qb.UnionResult != nil {
			for _, specification := range qb.UnionResult.QuerySpecifications {
				if specification != nil {
					visitQueryBlock(specification.Explain)
				}
			}
		}
		visitOrdering(qb.OrderingOperation)
		visitGrouping(qb.GroupingOperation)
		visitWindow(qb.WindowingOperation)
		visitDuplicates(qb.DuplicatesRemoval)
		visitBuffer(qb.BufferResult)
	}
	visitOrdering = func(operation *ExplainOrderingOperation) {
		if operation == nil {
			return
		}
		for _, subquery := range operation.SelectListSubqueries {
			if subquery != nil {
				visitQueryBlock(subquery.Explain)
			}
		}
		visitGrouping(operation.GroupingOperation)
		visitWindow(operation.WindowingOperation)
		visitDuplicates(operation.DuplicatesRemoval)
	}
	visitGrouping = func(operation *ExplainGroupingOperation) {
		if operation == nil {
			return
		}
		for _, subquery := range operation.SelectListSubqueries {
			if subquery != nil {
				visitQueryBlock(subquery.Explain)
			}
		}
		visitOrdering(operation.OrderingOperation)
		visitWindow(operation.WindowingOperation)
		visitDuplicates(operation.DuplicatesRemoval)
	}
	visitWindow = func(operation *ExplainWindowingOperation) {
		if operation == nil {
			return
		}
		visitOrdering(operation.OrderingOperation)
		visitGrouping(operation.GroupingOperation)
		visitDuplicates(operation.DuplicatesRemoval)
		visitBuffer(operation.BufferResult)
	}
	visitDuplicates = func(operation *ExplainDuplicatesRemoval) {
		if operation == nil {
			return
		}
		for _, subquery := range operation.SelectListSubqueries {
			if subquery != nil {
				visitQueryBlock(subquery.Explain)
			}
		}
		visitOrdering(operation.OrderingOperation)
		visitGrouping(operation.GroupingOperation)
		visitWindow(operation.WindowingOperation)
	}
	visitBuffer = func(operation *ExplainBufferResult) {
		if operation == nil {
			return
		}
		visitOrdering(operation.OrderingOperation)
		visitGrouping(operation.GroupingOperation)
		visitWindow(operation.WindowingOperation)
		visitDuplicates(operation.DuplicatesRemoval)
	}
	visitQueryBlock(result.QueryBlock)
	return accesses
}

// collectTableAccessListWithFallback 先用结构化方式收集，失败则 fallback 到原始 JSON
func collectTableAccessListWithFallback(result *ExplainResult) *tableAccessList {
	if result == nil {
		return nil
	}
	list := collectTableAccessListFromQB(result.QueryBlock)
	if list != nil && len(list.entries) > 0 {
		return list
	}

	// fallback: 从原始 JSON 中递归提取完整的 TableAccess 信息
	if len(result.RawJSON) > 0 {
		return collectTableAccessListFromRawJSON(result.RawJSON)
	}
	return list
}

// collectTableAccessListFromRawJSON 从原始 EXPLAIN JSON 中递归提取主查询块的表访问信息
// 作为结构化解析的兜底方案，当结构体字段未覆盖某些 MySQL 嵌套结构时使用
// 返回包含完整 ExplainTableAccess 的 tableAccessList
func collectTableAccessListFromRawJSON(rawJSON []byte) *tableAccessList {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(rawJSON, &root); err != nil {
		return nil
	}

	qbRaw, ok := root["query_block"]
	if !ok {
		return nil
	}

	list := newTableAccessList()
	seen := make(map[string]bool)
	collectTableAccessFromRawJSONRecursive(qbRaw, list, seen, false)
	return list
}

// collectTableAccessFromRawJSONRecursive 递归遍历 JSON 节点，收集完整的表访问信息
// inSubquery 标记是否在子查询内部，避免将子查询中的表误收集到主查询的 joinOrder 中
func collectTableAccessFromRawJSONRecursive(raw json.RawMessage, list *tableAccessList, seen map[string]bool, inSubquery bool) {
	if len(raw) == 0 {
		return
	}

	// 尝试解析为对象
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err == nil {
		// 如果当前节点有 table_name，说明这是一个 table 访问节点
		if _, hasTableName := obj["table_name"]; hasTableName && !inSubquery {
			// 将整个节点反序列化为 ExplainJsonTableAccess
			var jsonTA ExplainJsonTableAccess
			if err := json.Unmarshal(raw, &jsonTA); err == nil && jsonTA.TableName != "" {
				if !seen[jsonTA.TableName] {
					seen[jsonTA.TableName] = true
					ta := convertTableAccess(&jsonTA)
					if ta != nil {
						list.add(ta.TableName, ta)
					}
				}
			}
		}

		// 子查询标记的 key：进入这些节点后不再收集表信息到主查询的 joinOrder 中
		subqueryKeys := map[string]bool{
			"query_block":               true,
			"select_list_subqueries":    true,
			"attached_subqueries":       true,
			"optimized_away_subqueries": true,
		}

		// 递归遍历所有子节点
		for key, val := range obj {
			if key == "table_name" {
				continue
			}
			childInSubquery := inSubquery || subqueryKeys[key]
			// materialized_from_subquery 内部的 query_block 也视为子查询
			if key == "materialized_from_subquery" {
				childInSubquery = true
			}
			collectTableAccessFromRawJSONRecursive(val, list, seen, childInSubquery)
		}
		return
	}

	// 尝试解析为数组
	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err == nil {
		for _, item := range arr {
			collectTableAccessFromRawJSONRecursive(item, list, seen, inSubquery)
		}
	}
}

func (ta *ExplainTableAccess) AccessIsAll() bool {
	return ta.AccessType == "ALL"
}

func (ta *ExplainTableAccess) AccessIsIndex() bool {
	return ta.AccessType == "index"
}

// index merge
func (ta *ExplainTableAccess) AccessIsIndexMerge() bool {
	return ta.AccessType == "index_merge"
}

func (ta *ExplainTableAccess) NoPossibleIndex() bool {
	return len(ta.PossibleKeys) == 0
}

func convertTableAccess(table *ExplainJsonTableAccess) *ExplainTableAccess {
	if table == nil {
		return nil
	}
	ta := &ExplainTableAccess{
		TableName:           table.TableName,
		Partitions:          append([]string(nil), table.Partitions...),
		AccessType:          table.AccessType,
		PossibleKeys:        table.PossibleKeys,
		RawKey:              table.Key,
		UsedKeyParts:        table.UsedKeyParts,
		Ref:                 table.Ref,
		RowsExaminedPerScan: table.RowsExaminedPerScan,
		RowsProducedPerJoin: table.RowsProducedPerJoin,
		UsedColumns:         table.UsedColumns,
		AttachedCondition:   table.AttachedCondition,
		UsingIndex:          table.UsingIndex,
		UsingMRR:            table.UsingMRR,
		UsingJoinBuffer:     table.UsingJoinBuffer,
		UsingFilesort:       table.UsingFilesort,
		UsingTemporaryTable: table.UsingTemporaryTable,
		InsertMethod:        table.InsertMethod,
		FirstMatch:          string(table.FirstMatch),
	}
	if !table.rowsExaminedPerScanPresent && table.legacyRowsPresent {
		ta.RowsExaminedPerScan = table.legacyRows
	}
	if len(table.AttachedSubqueries) > 0 {
		ta.attachedSubqueries = make([]*ExplainAttachedSubquery, 0, len(table.AttachedSubqueries))
		for _, subquery := range table.AttachedSubqueries {
			ta.attachedSubqueries = append(ta.attachedSubqueries, convertAttachedSubquery(subquery))
		}
	}

	// Key
	// "union(idx_age,idx_city)" or "idx_age" or "PRIMARY"
	if table.Key != "" {
		ta.Keys = extractIndexNames(table.Key)
	}

	// 转换 KeyLength 字段，从 string 转为 int
	if table.KeyLength != "" {
		if keyLen, err := strconv.Atoi(table.KeyLength); err == nil {
			ta.KeyLength = keyLen
		}
	}

	// Filtered is a percentage in every supported MySQL JSON format. Guard
	// malformed values before they reach cost and API models.
	if table.Filtered != "" {
		if filtered, err := strconv.ParseFloat(table.Filtered, 64); err == nil {
			if !math.IsNaN(filtered) && !math.IsInf(filtered, 0) {
				ta.Filtered = math.Max(0, math.Min(100, filtered))
			}
		}
	}
	if table.legacyRowsPresent && !table.rowsExaminedPerScanPresent &&
		!table.rowsProducedPerJoinPresent && table.filteredPresent {
		produced := math.Round(float64(ta.RowsExaminedPerScan) * ta.Filtered / 100)
		if produced > math.MaxInt64 {
			produced = math.MaxInt64
		}
		ta.RowsProducedPerJoin = int64(produced)
	}

	// 转换 CostInfo 字段
	if table.CostInfo != nil {
		ta.CostInfo = convertCostInfo(table.CostInfo)
	}

	// 转换 MaterializedFromSubquery 字段
	if table.MaterializedFromSubquery != nil {
		ta.MaterializedFromSubquery = convertMaterializedSubquery(table.MaterializedFromSubquery)
	}

	return ta
}

// convertMaterializedSubquery 将 ExplainJsonMaterializedSubquery 转换为 ExplainMaterializedSubquery
func convertMaterializedSubquery(ms *ExplainJsonMaterializedSubquery) *ExplainMaterializedSubquery {
	if ms == nil {
		return nil
	}
	return &ExplainMaterializedSubquery{
		UsingTemporaryTable: ms.UsingTemporaryTable,
		Dependent:           ms.Dependent,
		Cacheable:           ms.Cacheable,
		Explain:             convertToQueryBlock(ms.Explain),
	}
}

// extractIndexNames extracts index names from strings like:
// "idx_age" or "union(idx_age,idx_city)" or sort_union(idx_age,idx_city_age)
func extractIndexNames(key string) []string {
	if key == "" {
		return nil
	}

	left := strings.Index(key, "(")
	right := strings.Index(key, ")")
	if left != -1 && right != -1 {
		key = key[left+1 : right]
	}
	parts := strings.Split(key, ",")
	indexes := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			indexes = append(indexes, p)
		}
	}
	return indexes
}

// convertCostInfo 将 ExplainJsonCostInfo 转换为 ExplainCostInfo
func convertCostInfo(qbCost *ExplainJsonCostInfo) *ExplainCostInfo {
	if qbCost == nil {
		return nil
	}

	cost := &ExplainCostInfo{
		DataReadPerJoin: qbCost.DataReadPerJoin,
	}

	// 转换 QueryCost
	if qbCost.QueryCost != "" {
		if val, err := strconv.ParseFloat(qbCost.QueryCost, 64); err == nil {
			cost.QueryCost = val
		}
	}

	// 转换 ReadCost
	if qbCost.ReadCost != "" {
		if val, err := strconv.ParseFloat(qbCost.ReadCost, 64); err == nil {
			cost.ReadCost = val
		}
	}

	// 转换 EvalCost
	if qbCost.EvalCost != "" {
		if val, err := strconv.ParseFloat(qbCost.EvalCost, 64); err == nil {
			cost.EvalCost = val
		}
	}

	// 转换 PrefixCost
	if qbCost.PrefixCost != "" {
		if val, err := strconv.ParseFloat(qbCost.PrefixCost, 64); err == nil {
			cost.PrefixCost = val
		}
	}

	// 转换 SortCost
	if qbCost.SortCost != "" {
		if val, err := strconv.ParseFloat(qbCost.SortCost, 64); err == nil {
			cost.SortCost = val
		}
	}

	return cost
}

type ExplainCostInfo struct {
	QueryCost       float64 `json:"query_cost"`
	ReadCost        float64 `json:"read_cost"`
	EvalCost        float64 `json:"eval_cost"`
	PrefixCost      float64 `json:"prefix_cost"`
	DataReadPerJoin string  `json:"data_read_per_join"`
	SortCost        float64 `json:"sort_cost"`
}

type ExplainNestedLoopItem struct {
	// Table 表访问信息
	// 该连接项访问的表的详细信息
	Table *ExplainTableAccess `json:"table,omitempty"`

	// ExplainJsonDuplicatesRemoval 嵌套的去重操作
	// 当 nested_loop 中包含 duplicates_removal（如 semi-join 优化的子查询）时使用
	DuplicatesRemoval *ExplainDuplicatesRemoval `json:"duplicates_removal,omitempty"`
}

type ExplainMaterializedSubquery struct {
	// UsingTemporaryTable 是否使用临时表
	// 物化子查询总是使用临时表来存储结果
	UsingTemporaryTable bool `json:"using_temporary_table,omitempty"`

	// Dependent 是否依赖外部查询
	// true 表示子查询依赖外部查询，需要为每个外部行重新物化
	Dependent bool `json:"dependent,omitempty"`

	// Cacheable 是否可缓存
	// true 表示物化结果可以被重用
	Cacheable bool `json:"cacheable,omitempty"`

	// ExplainJson 子查询的查询块
	// 包含生成物化表的子查询的完整执行计划
	Explain *ExplainQueryBlock `json:"query_block,omitempty"`
}

type ExplainOrderingOperation struct {
	// UsingFilesort 是否使用文件排序
	// true 表示无法使用索引进行排序，需要额外的排序操作
	// 这通常意味着需要将数据读入内存或临时文件进行排序
	UsingFilesort bool `json:"using_filesort,omitempty"`

	// UsingTemporaryTable 是否使用临时表
	// true 表示需要创建临时表来存储排序前的数据
	UsingTemporaryTable bool `json:"using_temporary_table,omitempty"`

	// CostInfo 排序操作的成本信息
	CostInfo *ExplainJsonCostInfo `json:"cost_info,omitempty"`

	// Table 排序涉及的单表信息
	// 当排序只涉及一个表时使用
	Table *ExplainTableAccess `json:"table,omitempty"`

	// NestedLoop 排序涉及的多表连接
	// 当排序涉及多表连接结果时使用
	NestedLoop []*ExplainNestedLoopItem `json:"nested_loop,omitempty"`

	// SelectListSubqueries SELECT 列表中的子查询
	// 出现在 ORDER BY 所在查询块的 SELECT 列表中的标量子查询
	SelectListSubqueries []*ExplainAttachedSubquery `json:"select_list_subqueries,omitempty"`

	// ExplainWindowingOperation 嵌套的窗口操作
	// 当 ORDER BY 和窗口函数同时存在时，windowing 嵌套在 ordering_operation 内部
	WindowingOperation *ExplainWindowingOperation `json:"windowing,omitempty"`

	// ExplainJsonGroupingOperation 嵌套的分组操作
	// 当 ORDER BY 和 GROUP BY 同时存在时，可能出现嵌套
	GroupingOperation *ExplainGroupingOperation `json:"grouping_operation,omitempty"`

	// ExplainJsonDuplicatesRemoval 嵌套的去重操作
	// 当 ORDER BY 和 DISTINCT 同时存在时，可能出现嵌套
	DuplicatesRemoval *ExplainDuplicatesRemoval `json:"duplicates_removal,omitempty"`
}

type ExplainWindowingOperation struct {
	// Windows 窗口定义列表
	Windows []ExplainWindowDef `json:"windows,omitempty"`

	// CostInfo 窗口操作的成本信息
	CostInfo *ExplainCostInfo `json:"cost_info,omitempty"`

	// Table 窗口操作涉及的单表信息
	Table *ExplainTableAccess `json:"table,omitempty"`

	// NestedLoop 窗口操作涉及的多表连接
	NestedLoop []*ExplainNestedLoopItem `json:"nested_loop,omitempty"`

	// OrderingOperation 嵌套的排序操作
	OrderingOperation *ExplainOrderingOperation `json:"ordering_operation,omitempty"`

	// GroupingOperation 嵌套的分组操作
	GroupingOperation *ExplainGroupingOperation `json:"grouping_operation,omitempty"`

	// DuplicatesRemoval 嵌套的去重操作
	DuplicatesRemoval *ExplainDuplicatesRemoval `json:"duplicates_removal,omitempty"`

	// BufferResult 嵌套的缓冲结果操作
	// 当窗口函数需要缓冲结果时，buffer_result 嵌套在 windowing 内部
	BufferResult *ExplainBufferResult `json:"buffer_result,omitempty"`
}

// ExplainWindowDef 窗口定义
type ExplainWindowDef struct {
	Name                string   `json:"name,omitempty"`
	UsingTemporaryTable bool     `json:"using_temporary_table,omitempty"`
	UsingFilesort       bool     `json:"using_filesort,omitempty"`
	FilesortKey         []string `json:"filesort_key,omitempty"`
	Functions           []string `json:"functions,omitempty"`
}

type ExplainGroupingOperation struct {
	// UsingTemporaryTable 是否使用临时表
	// true 表示需要创建临时表来存储分组结果
	// 当无法使用索引进行分组时会出现
	UsingTemporaryTable bool `json:"using_temporary_table,omitempty"`

	// UsingFilesort 是否使用文件排序
	// true 表示需要对分组键进行排序
	// 通常在使用临时表时需要排序
	UsingFilesort bool `json:"using_filesort,omitempty"`

	// CostInfo 分组操作的成本信息
	CostInfo *ExplainCostInfo `json:"cost_info,omitempty"`

	// Table 分组涉及的单表信息
	// 当分组只涉及一个表时使用
	Table *ExplainTableAccess `json:"table,omitempty"`

	// NestedLoop 分组涉及的多表连接
	// 当分组涉及多表连接结果时使用
	NestedLoop []*ExplainNestedLoopItem `json:"nested_loop,omitempty"`

	// GroupingColumns 分组列列表
	// GROUP BY 子句中使用的列名
	GroupingColumns []string `json:"grouping_columns,omitempty"`

	// SelectListSubqueries SELECT 列表中的子查询
	// 出现在该分组操作所属查询块的 SELECT 列表中的标量子查询
	SelectListSubqueries []*ExplainAttachedSubquery `json:"select_list_subqueries,omitempty"`

	// OrderingOperation 嵌套的排序操作
	// 当 GROUP BY 内部包含 ORDER BY 时可能出现嵌套
	OrderingOperation *ExplainOrderingOperation `json:"ordering_operation,omitempty"`

	// WindowingOperation 嵌套的窗口操作
	// 当 GROUP BY 和窗口函数同时存在时可能出现嵌套
	WindowingOperation *ExplainWindowingOperation `json:"windowing,omitempty"`

	// DuplicatesRemoval 嵌套的去重操作
	// 当 GROUP BY 和 COUNT(DISTINCT ...) 或 DISTINCT 同时存在时可能出现嵌套
	DuplicatesRemoval *ExplainDuplicatesRemoval `json:"duplicates_removal,omitempty"`
}

type ExplainBufferResult struct {
	// UsingTemporaryTable 是否使用临时表
	UsingTemporaryTable bool `json:"using_temporary_table,omitempty"`

	// Table 缓冲结果涉及的单表信息
	Table *ExplainTableAccess `json:"table,omitempty"`

	// NestedLoop 缓冲结果涉及的多表连接
	NestedLoop []*ExplainNestedLoopItem `json:"nested_loop,omitempty"`

	// OrderingOperation 嵌套的排序操作
	OrderingOperation *ExplainOrderingOperation `json:"ordering_operation,omitempty"`

	// GroupingOperation 嵌套的分组操作
	GroupingOperation *ExplainGroupingOperation `json:"grouping_operation,omitempty"`

	// WindowingOperation 嵌套的窗口操作
	WindowingOperation *ExplainWindowingOperation `json:"windowing,omitempty"`

	// DuplicatesRemoval 嵌套的去重操作
	DuplicatesRemoval *ExplainDuplicatesRemoval `json:"duplicates_removal,omitempty"`
}

type ExplainDuplicatesRemoval struct {
	// UsingTemporaryTable 是否使用临时表
	// true 表示需要创建临时表来进行去重
	// 临时表会存储唯一的行
	UsingTemporaryTable bool `json:"using_temporary_table,omitempty"`

	// UsingFilesort 是否使用文件排序
	// true 表示需要对数据排序后再去重
	// 排序可以让相同的行相邻，便于去重
	UsingFilesort bool `json:"using_filesort,omitempty"`

	// Table 去重涉及的单表信息
	// 当去重只涉及一个表时使用
	Table *ExplainTableAccess `json:"table,omitempty"`

	// NestedLoop 去重涉及的多表连接
	// 当去重涉及多表连接结果时使用
	NestedLoop []*ExplainNestedLoopItem `json:"nested_loop,omitempty"`

	// SelectListSubqueries SELECT 列表中的子查询
	// 出现在 DISTINCT 所在查询块的 SELECT 列表中的标量子查询
	SelectListSubqueries []*ExplainAttachedSubquery `json:"select_list_subqueries,omitempty"`

	// OrderingOperation 嵌套的排序操作
	// 当 DISTINCT 和 ORDER BY 同时存在时可能出现嵌套
	OrderingOperation *ExplainOrderingOperation `json:"ordering_operation,omitempty"`

	// GroupingOperation 嵌套的分组操作
	// 当 DISTINCT 和 GROUP BY 同时存在时可能出现嵌套
	GroupingOperation *ExplainGroupingOperation `json:"grouping_operation,omitempty"`

	// WindowingOperation 嵌套的窗口操作
	// 当 DISTINCT 和窗口函数同时存在时可能出现嵌套
	WindowingOperation *ExplainWindowingOperation `json:"windowing,omitempty"`
}

type ExplainSubquery struct {
	// Dependent 是否依赖外部查询
	// true 表示这是一个相关子查询，依赖外部查询的列值
	// false 表示这是一个独立子查询，可以单独执行
	Dependent bool `json:"dependent,omitempty"`

	// Cacheable 是否可缓存
	// true 表示子查询的结果可以被缓存
	// 独立子查询通常可缓存，相关子查询通常不可缓存
	Cacheable bool `json:"cacheable,omitempty"`

	// ExplainJson 子查询的查询块
	// 包含子查询的完整执行计划
	Explain *ExplainQueryBlock `json:"query_block,omitempty"`
}

type ExplainAttachedSubquery struct {
	// Dependent 是否依赖外部查询
	// true 表示这是一个相关子查询，每次外部查询迭代都需要重新执行
	Dependent bool `json:"dependent,omitempty"`

	// Cacheable 是否可缓存
	// true 表示子查询的结果可以被缓存
	// 相关子查询通常不可缓存，因为结果依赖外部查询的当前行
	Cacheable bool `json:"cacheable,omitempty"`

	// ExplainJson 子查询的查询块
	// 包含子查询的完整执行计划
	Explain *ExplainQueryBlock `json:"query_block,omitempty"`
}

type ExplainUnionResult struct {
	// UsingTemporaryTable 是否使用临时表
	// UNION（非 ALL）需要临时表来去重
	// UNION ALL 通常不需要临时表
	UsingTemporaryTable bool `json:"using_temporary_table,omitempty"`

	// SelectID UNION 结果的查询 ID
	// 在 EXPLAIN 输出中标识该 UNION 操作
	SelectID int `json:"select_id,omitempty"`

	// TableName UNION 结果的表名
	// 通常是类似 <union1,2> 的格式
	TableName string `json:"table_name,omitempty"`

	// AccessType 访问类型
	// UNION 结果的访问方式，通常是 "ALL"
	AccessType string `json:"access_type,omitempty"`

	// QuerySpecifications UNION 中的各个查询
	// 包含参与 UNION 操作的所有 SELECT 语句
	QuerySpecifications []*ExplainUnionQuerySpecification `json:"query_specifications,omitempty"`
}

type ExplainUnionQuerySpecification struct {
	// Dependent 是否依赖其他查询
	// 通常为 false，因为 UNION 的各部分是独立的
	Dependent bool `json:"dependent,omitempty"`

	// Cacheable 是否可缓存
	// true 表示该查询的结果可以被缓存
	Cacheable bool `json:"cacheable,omitempty"`

	// ExplainJson 该查询的查询块
	// 包含 UNION 中某个 SELECT 语句的完整执行计划
	Explain *ExplainQueryBlock `json:"query_block,omitempty"`
}

// convertOrderingOperation 将 ExplainJsonOrderingOperation 转换为 ExplainOrderingOperation
func convertOrderingOperation(op *ExplainJsonOrderingOperation) *ExplainOrderingOperation {
	if op == nil {
		return nil
	}

	result := &ExplainOrderingOperation{
		UsingFilesort:       op.UsingFilesort,
		UsingTemporaryTable: op.UsingTemporaryTable,
	}

	if op.CostInfo != nil {
		result.CostInfo = op.CostInfo
	}

	if op.Table != nil {
		result.Table = convertTableAccess(op.Table)
	}

	if len(op.NestedLoop) > 0 {
		result.NestedLoop = make([]*ExplainNestedLoopItem, 0, len(op.NestedLoop))
		for _, item := range op.NestedLoop {
			if item == nil {
				continue
			}
			nlItem := &ExplainNestedLoopItem{}
			if item.ExplainTable != nil {
				nlItem.Table = convertTableAccess(item.ExplainTable)
			}
			if item.DuplicatesRemoval != nil {
				nlItem.DuplicatesRemoval = convertDuplicatesRemoval(item.DuplicatesRemoval)
			}
			result.NestedLoop = append(result.NestedLoop, nlItem)
		}
	}

	if len(op.SelectListSubqueries) > 0 {
		result.SelectListSubqueries = make([]*ExplainAttachedSubquery, 0, len(op.SelectListSubqueries))
		for _, subquery := range op.SelectListSubqueries {
			result.SelectListSubqueries = append(result.SelectListSubqueries, convertAttachedSubquery(subquery))
		}
	}

	if op.WindowingOperation != nil {
		result.WindowingOperation = convertWindowingOperation(op.WindowingOperation)
	}

	if op.GroupingOperation != nil {
		result.GroupingOperation = convertGroupingOperation(op.GroupingOperation)
	}

	if op.DuplicatesRemoval != nil {
		result.DuplicatesRemoval = convertDuplicatesRemoval(op.DuplicatesRemoval)
	}

	return result
}

// convertWindowingOperation 将 ExplainJsonWindowingOperation 转换为 ExplainWindowingOperation
func convertWindowingOperation(op *ExplainJsonWindowingOperation) *ExplainWindowingOperation {
	if op == nil {
		return nil
	}

	result := &ExplainWindowingOperation{}

	// 转换 Windows
	if len(op.Windows) > 0 {
		result.Windows = make([]ExplainWindowDef, 0, len(op.Windows))
		for _, w := range op.Windows {
			result.Windows = append(result.Windows, ExplainWindowDef{
				Name:                w.Name,
				UsingTemporaryTable: w.UsingTemporaryTable,
				UsingFilesort:       w.UsingFilesort,
				FilesortKey:         w.FilesortKey,
				Functions:           w.Functions,
			})
		}
	}

	if op.CostInfo != nil {
		result.CostInfo = convertCostInfo(op.CostInfo)
	}

	if op.Table != nil {
		result.Table = convertTableAccess(op.Table)
	}

	if len(op.NestedLoop) > 0 {
		result.NestedLoop = make([]*ExplainNestedLoopItem, 0, len(op.NestedLoop))
		for _, item := range op.NestedLoop {
			if item == nil {
				continue
			}
			nlItem := &ExplainNestedLoopItem{}
			if item.ExplainTable != nil {
				nlItem.Table = convertTableAccess(item.ExplainTable)
			}
			if item.DuplicatesRemoval != nil {
				nlItem.DuplicatesRemoval = convertDuplicatesRemoval(item.DuplicatesRemoval)
			}
			result.NestedLoop = append(result.NestedLoop, nlItem)
		}
	}

	if op.OrderingOperation != nil {
		result.OrderingOperation = convertOrderingOperation(op.OrderingOperation)
	}

	if op.GroupingOperation != nil {
		result.GroupingOperation = convertGroupingOperation(op.GroupingOperation)
	}

	if op.DuplicatesRemoval != nil {
		result.DuplicatesRemoval = convertDuplicatesRemoval(op.DuplicatesRemoval)
	}

	if op.BufferResult != nil {
		result.BufferResult = convertBufferResult(op.BufferResult)
	}

	return result
}

// convertGroupingOperation 将 ExplainJsonGroupingOperation 转换为 ExplainGroupingOperation
func convertGroupingOperation(op *ExplainJsonGroupingOperation) *ExplainGroupingOperation {
	if op == nil {
		return nil
	}

	result := &ExplainGroupingOperation{
		UsingTemporaryTable: op.UsingTemporaryTable,
		UsingFilesort:       op.UsingFilesort,
		GroupingColumns:     op.GroupingColumns,
	}

	if op.CostInfo != nil {
		result.CostInfo = convertCostInfo(op.CostInfo)
	}

	if op.Table != nil {
		result.Table = convertTableAccess(op.Table)
	}

	if len(op.NestedLoop) > 0 {
		result.NestedLoop = make([]*ExplainNestedLoopItem, 0, len(op.NestedLoop))
		for _, item := range op.NestedLoop {
			if item == nil {
				continue
			}
			nlItem := &ExplainNestedLoopItem{}
			if item.ExplainTable != nil {
				nlItem.Table = convertTableAccess(item.ExplainTable)
			}
			if item.DuplicatesRemoval != nil {
				nlItem.DuplicatesRemoval = convertDuplicatesRemoval(item.DuplicatesRemoval)
			}
			result.NestedLoop = append(result.NestedLoop, nlItem)
		}
	}

	if len(op.SelectListSubqueries) > 0 {
		result.SelectListSubqueries = make([]*ExplainAttachedSubquery, 0, len(op.SelectListSubqueries))
		for _, subquery := range op.SelectListSubqueries {
			result.SelectListSubqueries = append(result.SelectListSubqueries, convertAttachedSubquery(subquery))
		}
	}

	if op.OrderingOperation != nil {
		result.OrderingOperation = convertOrderingOperation(op.OrderingOperation)
	}

	if op.WindowingOperation != nil {
		result.WindowingOperation = convertWindowingOperation(op.WindowingOperation)
	}

	if op.DuplicatesRemoval != nil {
		result.DuplicatesRemoval = convertDuplicatesRemoval(op.DuplicatesRemoval)
	}

	return result
}

// convertDuplicatesRemoval 将 ExplainJsonDuplicatesRemoval 转换为 ExplainDuplicatesRemoval
func convertDuplicatesRemoval(dr *ExplainJsonDuplicatesRemoval) *ExplainDuplicatesRemoval {
	if dr == nil {
		return nil
	}

	result := &ExplainDuplicatesRemoval{
		UsingTemporaryTable: dr.UsingTemporaryTable,
		UsingFilesort:       dr.UsingFilesort,
	}

	if dr.Table != nil {
		result.Table = convertTableAccess(dr.Table)
	}

	if len(dr.NestedLoop) > 0 {
		result.NestedLoop = make([]*ExplainNestedLoopItem, 0, len(dr.NestedLoop))
		for _, item := range dr.NestedLoop {
			if item == nil {
				continue
			}
			nlItem := &ExplainNestedLoopItem{}
			if item.ExplainTable != nil {
				nlItem.Table = convertTableAccess(item.ExplainTable)
			}
			if item.DuplicatesRemoval != nil {
				nlItem.DuplicatesRemoval = convertDuplicatesRemoval(item.DuplicatesRemoval)
			}
			result.NestedLoop = append(result.NestedLoop, nlItem)
		}
	}

	if len(dr.SelectListSubqueries) > 0 {
		result.SelectListSubqueries = make([]*ExplainAttachedSubquery, 0, len(dr.SelectListSubqueries))
		for _, subquery := range dr.SelectListSubqueries {
			result.SelectListSubqueries = append(result.SelectListSubqueries, convertAttachedSubquery(subquery))
		}
	}

	if dr.OrderingOperation != nil {
		result.OrderingOperation = convertOrderingOperation(dr.OrderingOperation)
	}

	if dr.GroupingOperation != nil {
		result.GroupingOperation = convertGroupingOperation(dr.GroupingOperation)
	}

	if dr.WindowingOperation != nil {
		result.WindowingOperation = convertWindowingOperation(dr.WindowingOperation)
	}

	return result
}

// convertBufferResult 将 ExplainJsonBufferResult 转换为 ExplainBufferResult
func convertBufferResult(br *ExplainJsonBufferResult) *ExplainBufferResult {
	if br == nil {
		return nil
	}

	result := &ExplainBufferResult{
		UsingTemporaryTable: br.UsingTemporaryTable,
	}

	if br.Table != nil {
		result.Table = convertTableAccess(br.Table)
	}

	if len(br.NestedLoop) > 0 {
		result.NestedLoop = make([]*ExplainNestedLoopItem, 0, len(br.NestedLoop))
		for _, item := range br.NestedLoop {
			if item == nil {
				continue
			}
			nlItem := &ExplainNestedLoopItem{}
			if item.ExplainTable != nil {
				nlItem.Table = convertTableAccess(item.ExplainTable)
			}
			if item.DuplicatesRemoval != nil {
				nlItem.DuplicatesRemoval = convertDuplicatesRemoval(item.DuplicatesRemoval)
			}
			result.NestedLoop = append(result.NestedLoop, nlItem)
		}
	}

	if br.OrderingOperation != nil {
		result.OrderingOperation = convertOrderingOperation(br.OrderingOperation)
	}

	if br.GroupingOperation != nil {
		result.GroupingOperation = convertGroupingOperation(br.GroupingOperation)
	}

	if br.WindowingOperation != nil {
		result.WindowingOperation = convertWindowingOperation(br.WindowingOperation)
	}

	if br.DuplicatesRemoval != nil {
		result.DuplicatesRemoval = convertDuplicatesRemoval(br.DuplicatesRemoval)
	}

	return result
}

// convertSubquery 将 ExplainJsonSubquery 转换为 ExplainSubquery
func convertSubquery(sq *ExplainJsonSubquery) *ExplainSubquery {
	if sq == nil {
		return nil
	}

	result := &ExplainSubquery{
		Dependent: sq.Dependent,
		Cacheable: sq.Cacheable,
	}

	if sq.Explain != nil {
		result.Explain = convertToQueryBlock(sq.Explain)
	}

	return result
}

// convertAttachedSubquery 将 ExplainJsonAttachedSubquery 转换为 ExplainAttachedSubquery
func convertAttachedSubquery(sq *ExplainJsonAttachedSubquery) *ExplainAttachedSubquery {
	if sq == nil {
		return nil
	}

	result := &ExplainAttachedSubquery{
		Dependent: sq.Dependent,
		Cacheable: sq.Cacheable,
	}

	if sq.Explain != nil {
		result.Explain = convertToQueryBlock(sq.Explain)
	}

	return result
}

// convertUnionResult 将 ExplainJsonUnionResult 转换为 ExplainUnionResult
func convertUnionResult(ur *ExplainJsonUnionResult) *ExplainUnionResult {
	if ur == nil {
		return nil
	}

	result := &ExplainUnionResult{
		UsingTemporaryTable: ur.UsingTemporaryTable,
		SelectID:            ur.SelectID,
		TableName:           ur.TableName,
		AccessType:          ur.AccessType,
	}

	if len(ur.QuerySpecifications) > 0 {
		result.QuerySpecifications = make([]*ExplainUnionQuerySpecification, 0, len(ur.QuerySpecifications))
		for _, spec := range ur.QuerySpecifications {
			if spec == nil {
				continue
			}
			item := &ExplainUnionQuerySpecification{
				Dependent: spec.Dependent,
				Cacheable: spec.Cacheable,
			}
			if spec.ExplainJsonQueryBlock != nil {
				item.Explain = convertToQueryBlock(spec.ExplainJsonQueryBlock)
			}
			result.QuerySpecifications = append(result.QuerySpecifications, item)
		}
	}

	return result
}
