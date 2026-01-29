package cost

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
