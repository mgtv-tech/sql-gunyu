package cost

// AccessMethod represents different ways to access table data
type AccessMethod string

const (
	AccessMethodTableScan      AccessMethod = "TABLE_SCAN"
	AccessMethodIndexRangeScan AccessMethod = "INDEX_RANGE_SCAN"
	AccessMethodIndexLookup    AccessMethod = "INDEX_LOOKUP"
	AccessMethodConstRow       AccessMethod = "CONST_ROW"
)

// JoinMethod represents different ways to perform joins
type JoinMethod string

const (
	JoinMethodNestedLoopJoin JoinMethod = "NESTED_LOOP"
	JoinMethodHashJoin       JoinMethod = "HASH_JOIN"
	JoinMethodMergeJoin      JoinMethod = "MERGE_JOIN"
)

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
	SubqueryTypeScalar     SubqueryType = "SCALAR"      // 标量子查询，返回单一值
	SubqueryTypeIn         SubqueryType = "IN"          // IN子查询
	SubqueryTypeExists     SubqueryType = "EXISTS"      // EXISTS子查询
	SubqueryTypeNotExists  SubqueryType = "NOT_EXISTS"  // NOT EXISTS子查询
	SubqueryTypeCorrelated SubqueryType = "CORRELATED"  // 相关子查询
	SubqueryTypeDerived    SubqueryType = "DERIVED"     // 派生表（FROM子句中的子查询）
	SubqueryTypeCompare    SubqueryType = "COMPARE"     // 比较子查询（如 col > ANY/ALL (subquery)）
)

// SubqueryStrategy represents the execution strategy for a subquery
type SubqueryStrategy string

const (
	SubqueryStrategyMaterialization SubqueryStrategy = "MATERIALIZATION" // 物化：子查询结果被缓存
	SubqueryStrategySemiJoin        SubqueryStrategy = "SEMI_JOIN"       // 半连接优化
	SubqueryStrategyRowByRow        SubqueryStrategy = "ROW_BY_ROW"      // 逐行执行（相关子查询）
	SubqueryStrategyLooseScan       SubqueryStrategy = "LOOSE_SCAN"      // 松散扫描
	SubqueryStrategyFirstMatch      SubqueryStrategy = "FIRST_MATCH"     // 首次匹配
	SubqueryStrategyDuplicateWeedout SubqueryStrategy = "DUPLICATE_WEEDOUT" // 去重优化
)

// SubqueryCost represents the cost of a subquery execution
type SubqueryCost struct {
	SubqueryType     SubqueryType     // 子查询类型
	Strategy         SubqueryStrategy // 执行策略
	IsCorrelated     bool             // 是否为相关子查询
	OuterRows        int64            // 外层查询的行数（用于计算相关子查询成本）
	SubqueryRows     int64            // 子查询结果行数
	ExecutionCount   int64            // 预计执行次数
	MaterializeCost  float64          // 物化成本
	LookupCost       float64          // 查找成本（对于物化的子查询）
	IOCost           float64          // IO成本
	CPUCost          float64          // CPU成本
	TotalCost        float64          // 总成本
	InnerQueryCost   *QueryCost       // 内层查询的成本
	Details          string           // 详细说明
}

// QueryCost represents the estimated cost for executing a query
type QueryCost struct {
	TotalCost          float64
	IOCost             float64
	CPUCost            float64
	EstimatedRows      int64
	AccessMethod       AccessMethod
	IndexUsed          string
	NeedsSorting       bool
	NeedsGrouping      bool
	SortCost           float64
	GroupCost          float64
	TempTableCost      float64    // Cost of creating and using temporary tables
	WindowFunctionCost float64    // Cost of window function evaluation
	JoinCosts          []JoinCost // Costs for each join operation
	Details            string
	TableInMemEstimate float64 // Fraction of table in memory (0.0-1.0), from MySQL WL#7168
	IndexInMemEstimate float64 // Fraction of index in memory (0.0-1.0), from MySQL WL#7168

	// Subquery costs
	SubqueryCosts    []SubqueryCost // 子查询成本列表
	TotalSubqueryCost float64        // 所有子查询的总成本

	// MySQL EXPLAIN FORMAT=JSON compatible fields
	QueryCost           float64 // query_cost: Total query cost (same as TotalCost)
	ReadCost            float64 // read_cost: Cost to read data (usually same as IOCost)
	EvalCost            float64 // eval_cost: Cost to evaluate (same as CPUCost)
	Filtered            float64 // filtered: Percentage of rows filtered by WHERE (0-100)
	RowsExaminedPerScan int64   // rows_examined_per_scan: Number of rows examined
	RowsProducedPerJoin int64   // rows_produced_per_join: Number of rows produced after filtering
}
