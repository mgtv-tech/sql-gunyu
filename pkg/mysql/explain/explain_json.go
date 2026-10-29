package explain

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// ==============================================================================
// EXPLAIN FORMAT=JSON 结构体定义
// ==============================================================================

// ExplainJsonResult represents the root structure of EXPLAIN FORMAT=JSON output
type ExplainJsonResult struct {
	QueryBlock *ExplainJsonQueryBlock `json:"query_block"`
}

// ExplainJsonQueryBlock represents a query block in the execution plan
// ExplainJsonQueryBlock 表示一个查询块，对应 MySQL EXPLAIN FORMAT=JSON 输出中的一个查询层级
// 查询块是查询执行计划的基本单元，可以是主查询、子查询或 UNION 的某个部分
type ExplainJsonQueryBlock struct {
	// SelectID 查询块的唯一标识符，对应 EXPLAIN 输出中的 select_id
	// 用于区分不同的查询层级：1 表示最外层查询，2+ 表示子查询或派生表
	SelectID int `json:"select_id"`

	// CostInfo 该查询块的成本信息
	// 包含 MySQL 优化器估算的查询执行成本，如：
	// - query_cost: 总查询成本
	// - read_cost: 读取数据的成本
	// - eval_cost: 评估条件的成本
	// - prefix_cost: 前缀成本
	CostInfo *ExplainJsonCostInfo `json:"cost_info,omitempty"`

	// Table 单表访问信息
	// 当查询只涉及一个表时使用此字段
	// 包含表名、访问类型（全表扫描/索引扫描）、使用的索引、过滤条件等
	// Table 和 NestedLoop 字段是互斥的
	Table *ExplainJsonTableAccess `json:"table,omitempty"`

	// NestedLoop 嵌套循环连接中的表列表
	// 当查询涉及多表 JOIN 时使用此字段
	// 数组中的每个元素代表一个参与连接的表，按照连接顺序排列
	// 第一个表通常是驱动表，后续表是被驱动表
	// Table 和 NestedLoop 字段是互斥的
	NestedLoop []*ExplainJsonNestedLoopItem `json:"nested_loop,omitempty"`

	// ExplainJsonOrderingOperation 排序操作信息
	// 对应 SQL 中的 ORDER BY 子句
	// 包含排序使用的列、排序方式（ASC/DESC）、是否使用临时表、成本信息等
	ExplainJsonOrderingOperation *ExplainJsonOrderingOperation `json:"ordering_operation,omitempty"`

	// ExplainJsonGroupingOperation 分组操作信息
	// 对应 SQL 中的 GROUP BY 子句
	// 包含分组键、聚合函数（SUM/COUNT/AVG等）、是否使用临时表等
	ExplainJsonGroupingOperation *ExplainJsonGroupingOperation `json:"grouping_operation,omitempty"`

	// ExplainJsonWindowingOperation 窗口操作信息
	// 对应 SQL 中的窗口函数（如 ROW_NUMBER() OVER(...)）
	// MySQL 8.0+ 的 EXPLAIN FORMAT=JSON 会在此节点包裹内部的 grouping/ordering/nested_loop
	ExplainJsonWindowingOperation *ExplainJsonWindowingOperation `json:"windowing,omitempty"`

	// ExplainJsonDuplicatesRemoval 去重操作信息
	// 对应 SQL 中的 DISTINCT 关键字
	// 或某些场景下 MySQL 自动添加的去重操作（如子查询优化）
	ExplainJsonDuplicatesRemoval *ExplainJsonDuplicatesRemoval `json:"duplicates_removal,omitempty"`

	// ExplainJsonBufferResult 缓冲结果操作信息
	// 当使用 SQL_BUFFER_RESULT 提示或优化器选择缓冲结果时出现
	// 将查询结果存入临时表后再返回，内部包裹 table/nested_loop 等节点
	ExplainJsonBufferResult *ExplainJsonBufferResult `json:"buffer_result,omitempty"`

	// SelectListSubqueries SELECT 列表中的子查询
	// 对应 EXPLAIN JSON 中的 select_list_subqueries 字段
	// 用于描述出现在 SELECT 列表达式中的标量子查询执行计划
	SelectListSubqueries []*ExplainJsonAttachedSubquery `json:"select_list_subqueries,omitempty"`

	// Subqueries 已被优化掉的子查询列表
	// 这些子查询在优化阶段被完全处理，不需要在运行时执行
	// 典型场景：
	// - 常量子查询：SELECT * FROM t WHERE id = (SELECT 1)
	// - 可以预先计算的子查询
	Subqueries []*ExplainJsonSubquery `json:"optimized_away_subqueries,omitempty"`

	// AttachedSubqueries 附加的子查询列表
	// 这些子查询未被优化掉，需要在运行时执行
	// 典型场景：
	// - 相关子查询：SELECT * FROM t1 WHERE EXISTS (SELECT 1 FROM t2 WHERE t2.id = t1.id)
	// - 依赖外部查询结果的子查询
	AttachedSubqueries []*ExplainJsonAttachedSubquery `json:"attached_subqueries,omitempty"`

	// ExplainJsonUnionResult UNION 结果集信息
	// 对应 SQL 中的 UNION/UNION ALL 操作
	// 包含如何合并多个查询结果集的信息（临时表、去重等）
	ExplainJsonUnionResult *ExplainJsonUnionResult `json:"union_result,omitempty"`

	// Message 优化器产生的额外描述信息
	// 常见消息：
	// - "No tables used": 查询不涉及任何表（如 SELECT 1）
	// - "Impossible WHERE": WHERE 条件永远为假
	// - "Select tables optimized away": 查询被优化为直接返回结果
	Message string `json:"message,omitempty"`
}

// CostInfo 查询成本信息
// 表示 MySQL 优化器估算的查询或表访问的各项成本
// 所有成本值均为字符串格式的浮点数
type ExplainJsonCostInfo struct {
	// QueryCost 总查询成本
	// 表示执行整个查询操作的总成本估算值
	// 包含读取成本、评估成本等所有成本的总和
	// 不是每个CostInfo都有此值，取决于优化器的估算结果
	// 一般情况下，QueryCost 总是存在的，因为它表示整个查询的总成本
	// ExplainJsonTableAccess 中的 CostInfo 可能没有 QueryCost 值
	QueryCost string `json:"query_cost,omitempty"`

	// ReadCost 读取数据的成本
	// 表示从磁盘或缓存读取数据页所需的 I/O 成本
	ReadCost string `json:"read_cost,omitempty"`

	// EvalCost 评估成本
	// 表示评估 WHERE 条件、计算表达式等 CPU 操作的成本
	EvalCost string `json:"eval_cost,omitempty"`

	// PrefixCost 前缀成本
	// 表示到当前操作之前累积的所有成本
	// 用于多表连接时计算每一步的累积成本
	PrefixCost string `json:"prefix_cost,omitempty"`

	// DataReadPerJoin 每次连接读取的数据量
	// 表示在连接操作中，每次迭代平均读取的数据量（字节）
	DataReadPerJoin string `json:"data_read_per_join,omitempty"`

	// SortCost 排序成本
	// 表示执行排序操作所需的成本
	// 仅在涉及排序操作时出现
	SortCost string `json:"sort_cost,omitempty"`
}

// ExplainJsonTableAccess 表访问信息
// 描述查询执行计划中如何访问一张表的详细信息
// 包括访问方式、使用的索引、估算的行数等
type ExplainJsonTableAccess struct {
	// TableName 表名
	// 被访问的表的名称，可能是实体表、临时表或子查询结果
	TableName string `json:"table_name"`

	// Partitions lists the exact partition/subpartition names selected by the
	// native optimizer. Partition pruning is independent of hypothetical
	// secondary indexes, so whole-query what-if evaluation can safely reuse this set.
	Partitions []string `json:"partitions,omitempty"`

	// AccessType 访问类型
	// 表示访问表的方式，常见值：
	// - ALL: 全表扫描
	// - index: 全索引扫描
	// - range: 范围扫描
	// - ref: 使用非唯一索引
	// - eq_ref: 使用唯一索引或主键
	// - const: 常量查找
	// - system: 系统表，只有一行
	AccessType string `json:"access_type"`

	// PossibleKeys 可能使用的索引列表
	// MySQL 优化器认为可以用于此查询的所有索引
	PossibleKeys []string `json:"possible_keys,omitempty"`

	// Key 实际使用的索引
	// 优化器最终选择使用的索引名称
	Key string `json:"key,omitempty"`

	// UsedKeyParts 使用的索引列
	// 索引中被实际使用的列名列表
	// 对于复合索引，可能只使用前几列（最左前缀原则）
	UsedKeyParts []string `json:"used_key_parts,omitempty"`

	// KeyLength 索引长度
	// 使用的索引的字节长度
	// 可用于判断使用了复合索引的哪几列
	KeyLength string `json:"key_length,omitempty"`

	// Ref 索引比较的列或常量
	// 表示与索引列进行比较的列名或常量值
	// 例如：["const"] 表示与常量比较，["db.table.column"] 表示与其他表的列比较
	Ref []string `json:"ref,omitempty"`

	// RowsExaminedPerScan 每次扫描检查的行数
	// 优化器估算的每次表扫描需要检查的行数
	RowsExaminedPerScan int64 `json:"rows_examined_per_scan,omitempty"`

	// RowsProducedPerJoin 每次连接产生的行数
	// 优化器估算的在连接操作后产生的行数
	// 考虑了 WHERE 条件的过滤效果
	RowsProducedPerJoin int64 `json:"rows_produced_per_join,omitempty"`

	// Filtered 过滤百分比
	// 表示 WHERE 条件过滤后剩余的行数百分比
	// 例如 "10.00" 表示过滤后剩余 10% 的行
	Filtered string `json:"filtered,omitempty"`

	// CostInfo 该表访问的成本信息
	CostInfo *ExplainJsonCostInfo `json:"cost_info,omitempty"`

	// UsedColumns 使用的列列表
	// 查询中实际使用到的表的列名
	UsedColumns []string `json:"used_columns,omitempty"`

	// AttachedCondition 附加条件
	// 在访问表时应用的 WHERE 条件表达式
	AttachedCondition string `json:"attached_condition,omitempty"`

	// AttachedSubqueries contains correlated subqueries that MySQL nests under
	// the table access owning the attached condition.
	AttachedSubqueries []*ExplainJsonAttachedSubquery `json:"attached_subqueries,omitempty"`

	// UsingIndex 是否使用覆盖索引
	// true 表示使用了索引覆盖，不需要回表查询
	// 这是一种性能优化，所有需要的列都在索引中
	UsingIndex bool `json:"using_index,omitempty"`

	// UsingIndexCondition 索引条件下推
	// 表示使用了 ICP (Index Condition Pushdown) 优化
	// 在存储引擎层就过滤掉部分行，减少回表次数
	UsingIndexCondition string `json:"using_index_condition,omitempty"`

	// UsingMRR 是否使用 MRR 优化
	// MRR (Multi-Range Read) 优化可以减少随机 I/O
	// 通过排序后批量读取来提高性能
	UsingMRR bool `json:"using_MRR,omitempty"`

	// UsingJoinBuffer 连接缓冲区类型
	// 在连接操作中使用的缓冲区类型
	// 例如："Block Nested Loop", "Batched Key Access"
	UsingJoinBuffer string `json:"using_join_buffer,omitempty"`

	// UsingFilesort 是否使用文件排序
	// true 表示需要额外的排序步骤，无法使用索引排序
	// 这通常是性能瓶颈，应该优化
	UsingFilesort bool `json:"using_filesort,omitempty"`

	// UsingTemporaryTable 是否使用临时表
	// true 表示需要创建临时表来存储中间结果
	// 常见于 DISTINCT、GROUP BY、UNION 等操作
	UsingTemporaryTable bool `json:"using_temporary_table,omitempty"`

	// InsertMethod 插入方法
	// 用于 INSERT 语句的插入方法
	InsertMethod string `json:"insert_method,omitempty"`

	// FirstMatch 半连接首次匹配优化
	// Semi-join 的 FirstMatch 优化策略
	// 用于 EXISTS 子查询的优化
	FirstMatch FlexibleString `json:"first_match,omitempty"`

	// MaterializedFromSubquery 物化的子查询
	// 表示该表是从子查询物化而来的临时表
	// 子查询结果被存储在临时表中以提高性能
	MaterializedFromSubquery *ExplainJsonMaterializedSubquery `json:"materialized_from_subquery,omitempty"`

	// MySQL 5.6 uses rows instead of rows_examined_per_scan and does not
	// provide rows_produced_per_join. Keep that wire-format detail private so
	// callers only see the normalized table-access contract.
	legacyRows                 int64
	legacyRowsPresent          bool
	rowsExaminedPerScanPresent bool
	rowsProducedPerJoinPresent bool
	filteredPresent            bool
}

// UnmarshalJSON accepts both quoted and numeric filtered percentages while
// preserving the public string representation used by existing callers.
// It also accepts the MySQL 5.6 string form of using_temporary_table while
// keeping the public field a bool.
func (table *ExplainJsonTableAccess) UnmarshalJSON(data []byte) error {
	type tableAccessAlias ExplainJsonTableAccess
	decoded := tableAccessAlias{}
	payload := struct {
		*tableAccessAlias
		Filtered            json.RawMessage `json:"filtered"`
		UsingTemporaryTable json.RawMessage `json:"using_temporary_table"`
		LegacyRows          *int64          `json:"rows"`
		RowsExaminedPerScan *int64          `json:"rows_examined_per_scan"`
		RowsProducedPerJoin *int64          `json:"rows_produced_per_join"`
	}{
		tableAccessAlias: &decoded,
	}

	if err := json.Unmarshal(data, &payload); err != nil {
		return err
	}
	*table = ExplainJsonTableAccess(decoded)
	if payload.LegacyRows != nil {
		table.legacyRows = *payload.LegacyRows
		table.legacyRowsPresent = true
	}
	if payload.RowsExaminedPerScan != nil {
		table.RowsExaminedPerScan = *payload.RowsExaminedPerScan
		table.rowsExaminedPerScanPresent = true
	}
	if payload.RowsProducedPerJoin != nil {
		table.RowsProducedPerJoin = *payload.RowsProducedPerJoin
		table.rowsProducedPerJoinPresent = true
	}
	usingTemporaryTable, err := decodeUsingTemporaryTable(payload.UsingTemporaryTable)
	if err != nil {
		return err
	}
	table.UsingTemporaryTable = usingTemporaryTable
	if len(payload.Filtered) == 0 {
		return nil
	}

	filtered, present, err := decodeJSONNumberString(payload.Filtered)
	if err != nil {
		return fmt.Errorf("decode filtered: %w", err)
	}
	if present {
		table.Filtered = filtered
		table.filteredPresent = true
	}
	return nil
}

// decodeUsingTemporaryTable normalizes MySQL JSON EXPLAIN's temporary-table
// flag. Current versions emit a boolean. MySQL 5.6 emits the string
// "for update" on a table node when a single-table UPDATE modifies the used
// key and therefore materializes a temporary table. Null and absence mean the
// flag is off. Other strings and JSON types are rejected.
func decodeUsingTemporaryTable(data []byte) (bool, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		return false, nil
	}
	if data[0] == '"' {
		var value string
		if err := json.Unmarshal(data, &value); err != nil {
			return false, fmt.Errorf("decode using_temporary_table: %w", err)
		}
		if value == "for update" {
			return true, nil
		}
		return false, fmt.Errorf("decode using_temporary_table: unsupported string %q", value)
	}

	var value bool
	if err := json.Unmarshal(data, &value); err != nil {
		return false, fmt.Errorf("decode using_temporary_table: expected a JSON boolean or string: %w", err)
	}
	return value, nil
}

func decodeJSONNumberString(data []byte) (string, bool, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		return "", false, nil
	}
	if data[0] == '"' {
		var value string
		if err := json.Unmarshal(data, &value); err != nil {
			return "", false, err
		}
		return value, true, nil
	}

	var value json.Number
	if err := json.Unmarshal(data, &value); err != nil {
		return "", false, fmt.Errorf("expected a JSON string or number: %w", err)
	}
	return value.String(), true, nil
}

// NestedLoopItem 嵌套循环连接项
// 表示嵌套循环连接（Nested Loop Join）中的一个表
// 嵌套循环是 MySQL 最基本的连接算法
type ExplainJsonNestedLoopItem struct {
	// Table 表访问信息
	// 该连接项访问的表的详细信息
	ExplainTable *ExplainJsonTableAccess `json:"table,omitempty"`

	// ExplainJsonDuplicatesRemoval 嵌套的去重操作
	// 当 nested_loop 中包含 duplicates_removal（如 semi-join 优化的子查询）时使用
	DuplicatesRemoval *ExplainJsonDuplicatesRemoval `json:"duplicates_removal,omitempty"`
}

// ExplainJsonOrderingOperation 排序操作
// 表示 SQL 中的 ORDER BY 子句的执行信息
// 描述了如何对查询结果进行排序
type ExplainJsonOrderingOperation struct {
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
	Table *ExplainJsonTableAccess `json:"table,omitempty"`

	// NestedLoop 排序涉及的多表连接
	// 当排序涉及多表连接结果时使用
	NestedLoop []*ExplainJsonNestedLoopItem `json:"nested_loop,omitempty"`

	// SelectListSubqueries SELECT 列表中的子查询
	// 出现在 ORDER BY 所在查询块的 SELECT 列表中的标量子查询
	SelectListSubqueries []*ExplainJsonAttachedSubquery `json:"select_list_subqueries,omitempty"`

	// ExplainJsonWindowingOperation 嵌套的窗口操作
	// 当 ORDER BY 和窗口函数同时存在时，windowing 嵌套在 ordering_operation 内部
	WindowingOperation *ExplainJsonWindowingOperation `json:"windowing,omitempty"`

	// ExplainJsonGroupingOperation 嵌套的分组操作
	// 当 ORDER BY 和 GROUP BY 同时存在时，可能出现嵌套
	GroupingOperation *ExplainJsonGroupingOperation `json:"grouping_operation,omitempty"`

	// ExplainJsonDuplicatesRemoval 嵌套的去重操作
	// 当 ORDER BY 和 DISTINCT 同时存在时，可能出现嵌套
	DuplicatesRemoval *ExplainJsonDuplicatesRemoval `json:"duplicates_removal,omitempty"`
}

// ExplainJsonGroupingOperation 分组操作
// 表示 SQL 中的 GROUP BY 子句的执行信息
// 描述了如何对查询结果进行分组和聚合
type ExplainJsonGroupingOperation struct {
	// UsingTemporaryTable 是否使用临时表
	// true 表示需要创建临时表来存储分组结果
	// 当无法使用索引进行分组时会出现
	UsingTemporaryTable bool `json:"using_temporary_table,omitempty"`

	// UsingFilesort 是否使用文件排序
	// true 表示需要对分组键进行排序
	// 通常在使用临时表时需要排序
	UsingFilesort bool `json:"using_filesort,omitempty"`

	// CostInfo 分组操作的成本信息
	CostInfo *ExplainJsonCostInfo `json:"cost_info,omitempty"`

	// Table 分组涉及的单表信息
	// 当分组只涉及一个表时使用
	Table *ExplainJsonTableAccess `json:"table,omitempty"`

	// NestedLoop 分组涉及的多表连接
	// 当分组涉及多表连接结果时使用
	NestedLoop []*ExplainJsonNestedLoopItem `json:"nested_loop,omitempty"`

	// GroupingColumns 分组列列表
	// GROUP BY 子句中使用的列名
	GroupingColumns []string `json:"grouping_columns,omitempty"`

	// SelectListSubqueries SELECT 列表中的子查询
	// 出现在该分组操作所属查询块的 SELECT 列表中的标量子查询
	SelectListSubqueries []*ExplainJsonAttachedSubquery `json:"select_list_subqueries,omitempty"`

	// OrderingOperation 嵌套的排序操作
	// 当 GROUP BY 内部包含 ORDER BY 时可能出现嵌套
	OrderingOperation *ExplainJsonOrderingOperation `json:"ordering_operation,omitempty"`

	// WindowingOperation 嵌套的窗口操作
	// 当 GROUP BY 和窗口函数同时存在时可能出现嵌套
	WindowingOperation *ExplainJsonWindowingOperation `json:"windowing,omitempty"`

	// DuplicatesRemoval 嵌套的去重操作
	// 当 GROUP BY 和 COUNT(DISTINCT ...) 或 DISTINCT 同时存在时可能出现嵌套
	DuplicatesRemoval *ExplainJsonDuplicatesRemoval `json:"duplicates_removal,omitempty"`
}

// ExplainJsonWindowingOperation 窗口操作
// 表示 MySQL 8.0+ 中窗口函数（ROW_NUMBER、RANK、SUM OVER 等）的执行信息
// windowing 节点包裹内部的 table/nested_loop/ordering/grouping 等操作
type ExplainJsonWindowingOperation struct {
	// Windows 窗口定义列表
	// 包含窗口函数的名称、排序键、是否使用临时表等信息
	Windows []ExplainJsonWindowDef `json:"windows,omitempty"`

	// CostInfo 窗口操作的成本信息
	CostInfo *ExplainJsonCostInfo `json:"cost_info,omitempty"`

	// Table 窗口操作涉及的单表信息
	Table *ExplainJsonTableAccess `json:"table,omitempty"`

	// NestedLoop 窗口操作涉及的多表连接
	NestedLoop []*ExplainJsonNestedLoopItem `json:"nested_loop,omitempty"`

	// OrderingOperation 嵌套的排序操作
	OrderingOperation *ExplainJsonOrderingOperation `json:"ordering_operation,omitempty"`

	// GroupingOperation 嵌套的分组操作
	GroupingOperation *ExplainJsonGroupingOperation `json:"grouping_operation,omitempty"`

	// DuplicatesRemoval 嵌套的去重操作
	DuplicatesRemoval *ExplainJsonDuplicatesRemoval `json:"duplicates_removal,omitempty"`

	// BufferResult 嵌套的缓冲结果操作
	// 当窗口函数需要缓冲结果时，buffer_result 嵌套在 windowing 内部
	BufferResult *ExplainJsonBufferResult `json:"buffer_result,omitempty"`
}

// ExplainJsonWindowDef 窗口定义
type ExplainJsonWindowDef struct {
	// Name 窗口名称
	Name string `json:"name,omitempty"`

	// UsingTemporaryTable 是否使用临时表
	UsingTemporaryTable bool `json:"using_temporary_table,omitempty"`

	// UsingFilesort 是否使用文件排序
	UsingFilesort bool `json:"using_filesort,omitempty"`

	// FilesortKey 排序键列表
	FilesortKey []string `json:"filesort_key,omitempty"`

	// Functions 窗口函数名称列表
	Functions []string `json:"functions,omitempty"`
}

// ExplainJsonDuplicatesRemoval 去重操作
// 表示 SQL 中的 DISTINCT 关键字的执行信息
// 或者 MySQL 自动添加的去重操作
type ExplainJsonDuplicatesRemoval struct {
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
	Table *ExplainJsonTableAccess `json:"table,omitempty"`

	// NestedLoop 去重涉及的多表连接
	// 当去重涉及多表连接结果时使用
	NestedLoop []*ExplainJsonNestedLoopItem `json:"nested_loop,omitempty"`

	// SelectListSubqueries SELECT 列表中的子查询
	// 出现在 DISTINCT 所在查询块的 SELECT 列表中的标量子查询
	SelectListSubqueries []*ExplainJsonAttachedSubquery `json:"select_list_subqueries,omitempty"`

	// OrderingOperation 嵌套的排序操作
	// 当 DISTINCT 和 ORDER BY 同时存在时可能出现嵌套
	OrderingOperation *ExplainJsonOrderingOperation `json:"ordering_operation,omitempty"`

	// GroupingOperation 嵌套的分组操作
	// 当 DISTINCT 和 GROUP BY 同时存在时可能出现嵌套
	GroupingOperation *ExplainJsonGroupingOperation `json:"grouping_operation,omitempty"`

	// WindowingOperation 嵌套的窗口操作
	// 当 DISTINCT 和窗口函数同时存在时可能出现嵌套
	WindowingOperation *ExplainJsonWindowingOperation `json:"windowing,omitempty"`
}

// ExplainJsonBufferResult 缓冲结果操作
// 当使用 SQL_BUFFER_RESULT 提示或优化器选择缓冲结果时出现
// 将查询结果存入临时表后再返回
type ExplainJsonBufferResult struct {
	// UsingTemporaryTable 是否使用临时表
	UsingTemporaryTable bool `json:"using_temporary_table,omitempty"`

	// Table 缓冲结果涉及的单表信息
	Table *ExplainJsonTableAccess `json:"table,omitempty"`

	// NestedLoop 缓冲结果涉及的多表连接
	NestedLoop []*ExplainJsonNestedLoopItem `json:"nested_loop,omitempty"`

	// OrderingOperation 嵌套的排序操作
	OrderingOperation *ExplainJsonOrderingOperation `json:"ordering_operation,omitempty"`

	// GroupingOperation 嵌套的分组操作
	GroupingOperation *ExplainJsonGroupingOperation `json:"grouping_operation,omitempty"`

	// WindowingOperation 嵌套的窗口操作
	WindowingOperation *ExplainJsonWindowingOperation `json:"windowing,omitempty"`

	// DuplicatesRemoval 嵌套的去重操作
	DuplicatesRemoval *ExplainJsonDuplicatesRemoval `json:"duplicates_removal,omitempty"`
}

// ExplainJsonSubquery 子查询
// 表示已被优化掉的子查询（optimized_away_subqueries）
// 这些子查询在优化阶段被处理，不需要在运行时执行
type ExplainJsonSubquery struct {
	// Dependent 是否依赖外部查询
	// true 表示这是一个相关子查询，依赖外部查询的列值
	// false 表示这是一个独立子查询，可以单独执行
	Dependent bool `json:"dependent,omitempty"`

	// Cacheable 是否可缓存
	// true 表示子查询的结果可以被缓存
	// 独立子查询通常可缓存，相关子查询通常不可缓存
	Cacheable bool `json:"cacheable,omitempty"`

	// ExplainJsonQueryBlock 子查询的查询块
	// 包含子查询的完整执行计划
	Explain *ExplainJsonQueryBlock `json:"query_block,omitempty"`
}

// ExplainJsonAttachedSubquery 附加子查询
// 表示未被优化掉的子查询，需要在运行时执行
// 通常是相关子查询或依赖外部查询的子查询
type ExplainJsonAttachedSubquery struct {
	// Dependent 是否依赖外部查询
	// true 表示这是一个相关子查询，每次外部查询迭代都需要重新执行
	Dependent bool `json:"dependent,omitempty"`

	// Cacheable 是否可缓存
	// true 表示子查询的结果可以被缓存
	// 相关子查询通常不可缓存，因为结果依赖外部查询的当前行
	Cacheable bool `json:"cacheable,omitempty"`

	// ExplainJsonQueryBlock 子查询的查询块
	// 包含子查询的完整执行计划
	Explain *ExplainJsonQueryBlock `json:"query_block,omitempty"`
}

// MaterializedSubquery 物化子查询
// 表示被物化（materialized）的子查询
// MySQL 将子查询结果存储在临时表中，以提高性能
type ExplainJsonMaterializedSubquery struct {
	// UsingTemporaryTable 是否使用临时表
	// 物化子查询总是使用临时表来存储结果
	UsingTemporaryTable bool `json:"using_temporary_table,omitempty"`

	// Dependent 是否依赖外部查询
	// true 表示子查询依赖外部查询，需要为每个外部行重新物化
	Dependent bool `json:"dependent,omitempty"`

	// Cacheable 是否可缓存
	// true 表示物化结果可以被重用
	Cacheable bool `json:"cacheable,omitempty"`

	// ExplainJsonQueryBlock 子查询的查询块
	// 包含生成物化表的子查询的完整执行计划
	Explain *ExplainJsonQueryBlock `json:"query_block,omitempty"`
}

// ExplainJsonUnionResult UNION 结果
// 表示 UNION、UNION ALL、INTERSECT、EXCEPT 等集合操作的结果
// 描述如何合并多个查询的结果集
type ExplainJsonUnionResult struct {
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
	QuerySpecifications []*ExplainJsonUnionQuerySpecification `json:"query_specifications,omitempty"`
}

// UnionQuerySpecification UNION 查询规格
// 表示 UNION 操作中的一个独立查询
// 每个 UNION 操作由多个 QuerySpecification 组成
type ExplainJsonUnionQuerySpecification struct {
	// Dependent 是否依赖其他查询
	// 通常为 false，因为 UNION 的各部分是独立的
	Dependent bool `json:"dependent,omitempty"`

	// Cacheable 是否可缓存
	// true 表示该查询的结果可以被缓存
	Cacheable bool `json:"cacheable,omitempty"`

	// ExplainJsonQueryBlock 该查询的查询块
	// 包含 UNION 中某个 SELECT 语句的完整执行计划
	ExplainJsonQueryBlock *ExplainJsonQueryBlock `json:"query_block,omitempty"`
}

// FlexibleString 兼容 MySQL EXPLAIN JSON 中既可能为 string 又可能为 bool 的字段
type FlexibleString string

func (s *FlexibleString) UnmarshalJSON(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	if data[0] == '"' {
		var str string
		if err := json.Unmarshal(data, &str); err != nil {
			return err
		}
		*s = FlexibleString(str)
		return nil
	}
	var b bool
	if err := json.Unmarshal(data, &b); err == nil {
		if b {
			*s = "true"
		} else {
			*s = ""
		}
		return nil
	}
	*s = FlexibleString(string(data))
	return nil
}
