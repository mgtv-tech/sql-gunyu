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

	// MySQL EXPLAIN FORMAT=JSON compatible fields
	QueryCost           float64 // query_cost: Total query cost (same as TotalCost)
	ReadCost            float64 // read_cost: Cost to read data (usually same as IOCost)
	EvalCost            float64 // eval_cost: Cost to evaluate (same as CPUCost)
	Filtered            float64 // filtered: Percentage of rows filtered by WHERE (0-100)
	RowsExaminedPerScan int64   // rows_examined_per_scan: Number of rows examined
	RowsProducedPerJoin int64   // rows_produced_per_join: Number of rows produced after filtering
}
