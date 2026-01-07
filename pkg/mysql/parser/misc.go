package parser

// stmtNode is the base struct for statement nodes.
type stmtNode struct {
	node
}

func (sn *stmtNode) statement() {}

// Accept implements Node interface.
func (sn *stmtNode) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(sn)
	if skipChildren {
		return v.Leave(newNode)
	}
	return v.Leave(newNode)
}

// ShowStmtType is the type for SHOW statement.
type ShowStmtType int

// Show statement types.
const (
	ShowNone ShowStmtType = iota
	ShowEngines
	ShowDatabases
	ShowTables
	ShowTableStatus
	ShowColumns
	ShowWarnings
	ShowCharset
	ShowVariables
	ShowStatus
	ShowCollation
	ShowCreateTable
	ShowCreateView
	ShowCreateUser
	ShowCreateSequence
	ShowCreatePlacementPolicy
	ShowGrants
	ShowTriggers
	ShowProcedureStatus
	ShowFunctionStatus
	ShowIndex
	ShowProcessList
	ShowCreateDatabase
	ShowConfig
	ShowEvents
	ShowStatsMeta
	ShowStatsHistograms
	ShowStatsBuckets
	ShowStatsHealthy
	ShowStatsTopN
	ShowStatsLocked
	ShowHistogramsInFlight
	ShowColumnStatsUsage
	ShowPlugins
	ShowProfile
	ShowProfiles
	ShowMasterStatus
	ShowPrivileges
	ShowErrors
	ShowBindings
	ShowBindingCacheStatus
	ShowPumpStatus
	ShowDrainerStatus
	ShowOpenTables
	ShowAnalyzeStatus
	ShowRegions
	ShowBuiltins
	ShowTableNextRowId
	ShowBackups
	ShowRestores
	ShowPlacement
	ShowPlacementForDatabase
	ShowPlacementForTable
	ShowPlacementForPartition
	ShowPlacementLabels
	ShowSessionStates
	ShowCreateResourceGroup
	ShowImports
	ShowCreateProcedure
)

// ShowStmt is a statement to provide information about databases, tables, columns and so on.
type ShowStmt struct {
	dmlNode
	Tp     ShowStmtType // Databases/Tables/Columns/....
	DBName string
	Table  *TableName // Used for showing columns.
	// Procedure's naming method is consistent with the table name
	Procedure         *TableName
	Partition         CIStr       // Used for showing partition.
	Column            *ColumnName // Used for `desc table column`.
	IndexName         CIStr
	ResourceGroupName string // used for showing resource group
	Flag              int    // Some flag parsed from sql, such as FULL.
	Full              bool
	IfNotExists       bool // Used for `show create database if not exists`
	Extended          bool // Used for `show extended columns from ...`
	Limit             *Limit

	CountWarningsOrErrors bool // Used for showing count(*) warnings | errors

	// GlobalScope is used by `show variables` and `show bindings`
	GlobalScope bool
	Pattern     *PatternLikeOrIlikeExpr
	Where       ExprNode

	ShowProfileTypes []int  // Used for `SHOW PROFILE` syntax
	ShowProfileArgs  *int64 // Used for `SHOW PROFILE` syntax
	ShowProfileLimit *Limit // Used for `SHOW PROFILE` syntax
}

// Accept implements Node Accept interface.
func (n *ShowStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*ShowStmt)
	if n.Table != nil {
		node, ok := n.Table.Accept(v)
		if !ok {
			return n, false
		}
		n.Table = node.(*TableName)
	}
	if n.Column != nil {
		node, ok := n.Column.Accept(v)
		if !ok {
			return n, false
		}
		n.Column = node.(*ColumnName)
	}
	if n.Pattern != nil {
		node, ok := n.Pattern.Accept(v)
		if !ok {
			return n, false
		}
		n.Pattern = node.(*PatternLikeOrIlikeExpr)
	}
	if n.Where != nil {
		node, ok := n.Where.Accept(v)
		if !ok {
			return n, false
		}
		n.Where = node.(ExprNode)
	}
	if n.Limit != nil {
		node, ok := n.Limit.Accept(v)
		if !ok {
			return n, false
		}
		n.Limit = node.(*Limit)
	}
	return v.Leave(n)
}

// UseStmt is a statement to use database.
type UseStmt struct {
	stmtNode
	DBName string
}

// Accept implements Node Accept interface.
func (n *UseStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*UseStmt)
	return v.Leave(n)
}

// SetNames is the const for set names stmt.
const SetNames = "SetNAMES"

// SetCharset is the const for set charset stmt.
const SetCharsetVar = "SetCharset"

// VariableAssignment is variable assignment.
type VariableAssignment struct {
	node
	Name       string
	Value      ExprNode
	IsInstance bool
	IsGlobal   bool
	IsSystem   bool
	// ExtendValue is a way to store extended info.
	ExtendValue ExprNode
}

// Accept implements Node Accept interface.
func (n *VariableAssignment) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*VariableAssignment)
	if n.Value != nil {
		node, ok := n.Value.Accept(v)
		if !ok {
			return n, false
		}
		n.Value = node.(ExprNode)
	}
	if n.ExtendValue != nil {
		node, ok := n.ExtendValue.Accept(v)
		if !ok {
			return n, false
		}
		n.ExtendValue = node.(ExprNode)
	}
	return v.Leave(n)
}

// SetStmt is a statement to set variable.
type SetStmt struct {
	stmtNode
	// Variables is the list of variable assignment.
	Variables []*VariableAssignment
}

// Accept implements Node Accept interface.
func (n *SetStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*SetStmt)
	for i, val := range n.Variables {
		node, ok := val.Accept(v)
		if !ok {
			return n, false
		}
		n.Variables[i] = node.(*VariableAssignment)
	}
	return v.Leave(n)
}

// ExplainFormatType is the type for explain format.
type ExplainFormatType int

// Explain format types.
const (
	ExplainFormatDefault ExplainFormatType = iota
	ExplainFormatTraditional
	ExplainFormatJSON
	ExplainFormatTree
	ExplainFormatROW
	ExplainFormatBrief
	ExplainFormatDOT
	ExplainFormatTiDBJSON
	ExplainFormatCostTrace
	ExplainFormatPlanCache
	ExplainFormatBinary
	ExplainFormatVerbose
	ExplainFormatTrueCardCost
)

// ExplainStmt is a statement to explain.
type ExplainStmt struct {
	stmtNode
	Stmt    StmtNode
	Format  ExplainFormatType
	Analyze bool
}

// Accept implements Node Accept interface.
func (n *ExplainStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*ExplainStmt)
	if n.Stmt != nil {
		node, ok := n.Stmt.Accept(v)
		if !ok {
			return n, false
		}
		n.Stmt = node.(StmtNode)
	}
	return v.Leave(n)
}

// BeginStmt is a statement to start a new transaction.
type BeginStmt struct {
	stmtNode
	// Mode is the transaction mode.
	Mode string
	// ReadOnly is true if "START TRANSACTION READ ONLY" is used.
	ReadOnly bool
	// AsOf is used in "START TRANSACTION ... AS OF TIMESTAMP".
	AsOf *AsOfClause
	// CausalConsistencyOnly is true if "START TRANSACTION WITH CAUSAL CONSISTENCY ONLY" is used.
	CausalConsistencyOnly bool
}

// AsOfClause represents the AS OF TIMESTAMP clause.
type AsOfClause struct {
	node
	TsExpr ExprNode
}

// Accept implements Node Accept interface.
func (n *AsOfClause) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*AsOfClause)
	if n.TsExpr != nil {
		node, ok := n.TsExpr.Accept(v)
		if !ok {
			return n, false
		}
		n.TsExpr = node.(ExprNode)
	}
	return v.Leave(n)
}

// Accept implements Node Accept interface.
func (n *BeginStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*BeginStmt)
	if n.AsOf != nil {
		node, ok := n.AsOf.Accept(v)
		if !ok {
			return n, false
		}
		n.AsOf = node.(*AsOfClause)
	}
	return v.Leave(n)
}

// CommitStmt is a statement to commit the current transaction.
type CommitStmt struct {
	stmtNode
	// CompletionType indicates the completion type.
	CompletionType CompletionType
}

// CompletionType is the type for completion type.
type CompletionType int

// Completion types.
const (
	CompletionTypeDefault CompletionType = iota
	CompletionTypeChain
	CompletionTypeRelease
)

// Accept implements Node Accept interface.
func (n *CommitStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	return v.Leave(n)
}

// RollbackStmt is a statement to roll back the current transaction.
type RollbackStmt struct {
	stmtNode
	// SavepointName is the savepoint name.
	SavepointName string
	// CompletionType indicates the completion type.
	CompletionType CompletionType
}

// Accept implements Node Accept interface.
func (n *RollbackStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	return v.Leave(n)
}

// SavepointStmt is a statement to save the current state of the transaction.
type SavepointStmt struct {
	stmtNode
	Name string
}

// Accept implements Node Accept interface.
func (n *SavepointStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	return v.Leave(n)
}

// ReleaseSavepointStmt is a statement to release the savepoint.
type ReleaseSavepointStmt struct {
	stmtNode
	Name string
}

// Accept implements Node Accept interface.
func (n *ReleaseSavepointStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	return v.Leave(n)
}

// AdminStmtType is the type for admin statement.
type AdminStmtType int

// Admin statement types.
const (
	AdminShowDDL AdminStmtType = iota + 1
	AdminCheckTable
	AdminShowDDLJobs
	AdminCancelDDLJobs
	AdminCheckIndex
	AdminRecoverIndex
	AdminCleanupIndex
	AdminCheckIndexRange
	AdminShowDDLJobQueries
	AdminShowDDLJobQueriesWithRange
	AdminChecksumTable
	AdminShowSlow
	AdminShowNextRowID
	AdminReloadExprPushdownBlacklist
	AdminReloadOptRuleBlacklist
	AdminPluginDisable
	AdminPluginEnable
	AdminFlushBindings
	AdminCaptureBindings
	AdminEvolveBindings
	AdminReloadBindings
	AdminShowTelemetry
	AdminResetTelemetryID
	AdminReloadStatistics
	AdminFlushPlanCache
	AdminSetBDRRole
	AdminUnsetBDRRole
	AdminShowBDRRole
	AdminPauseDDLJobs
	AdminResumeDDLJobs
)

// AdminStmt is the struct for Admin statement.
type AdminStmt struct {
	stmtNode
	Tp        AdminStmtType
	Index     string
	Tables    []*TableName
	JobIDs    []int64
	JobNumber int64

	HandleRanges  []HandleRange
	ShowSlow      *ShowSlow
	Plugins       []string
	Where         ExprNode
	StatementScope StatementScope
}

// HandleRange represents a handle range.
type HandleRange struct {
	Begin int64
	End   int64
}

// ShowSlow is used for the ADMIN SHOW SLOW statement.
type ShowSlow struct {
	Tp    ShowSlowType
	Count uint64
	Kind  ShowSlowKind
}

// ShowSlowType defines the type for SHOW SLOW.
type ShowSlowType int

// ShowSlowType values.
const (
	ShowSlowTop ShowSlowType = iota
	ShowSlowRecent
)

// ShowSlowKind defines the kind for SHOW SLOW.
type ShowSlowKind int

// ShowSlowKind values.
const (
	ShowSlowKindDefault ShowSlowKind = iota
	ShowSlowKindInternal
	ShowSlowKindAll
)

// StatementScope is the scope of statement.
type StatementScope int

// StatementScope values.
const (
	StatementScopeNone StatementScope = iota
	StatementScopeSession
	StatementScopeInstance
	StatementScopeGlobal
)

// Accept implements Node Accept interface.
func (n *AdminStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*AdminStmt)
	for i, table := range n.Tables {
		node, ok := table.Accept(v)
		if !ok {
			return n, false
		}
		n.Tables[i] = node.(*TableName)
	}
	if n.Where != nil {
		node, ok := n.Where.Accept(v)
		if !ok {
			return n, false
		}
		n.Where = node.(ExprNode)
	}
	return v.Leave(n)
}

// AnalyzeTableStmt is used to create table statistics.
type AnalyzeTableStmt struct {
	stmtNode
	TableNames     []*TableName
	PartitionNames []CIStr
	IndexNames     []CIStr
	MaxNumBuckets  uint64
	// IndexFlag is true when we only analyze indices for a table.
	IndexFlag bool
	// Incremental is true when we want to add index statistics based on the prevision statistics.
	Incremental bool
	// HistogramOperation is the operation of histogram statistics.
	HistogramOperation HistogramOperation
	// ColumnNames indicates the columns to analyze.
	ColumnNames []*ColumnName
	// ColumnChoice indicates the columns to analyze, can be all/predicate/list.
	ColumnChoice ColumnChoice
}

// HistogramOperation represents the operation of histogram statistics.
type HistogramOperation int

// HistogramOperation types.
const (
	HistogramOperationNop HistogramOperation = iota
	HistogramOperationDrop
)

// ColumnChoice is used in ANALYZE TABLE statement.
type ColumnChoice int

// ColumnChoice types.
const (
	DefaultChoice ColumnChoice = iota
	AllColumns
	PredicateColumns
	ColumnList
)

// Accept implements Node Accept interface.
func (n *AnalyzeTableStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*AnalyzeTableStmt)
	for i, table := range n.TableNames {
		node, ok := table.Accept(v)
		if !ok {
			return n, false
		}
		n.TableNames[i] = node.(*TableName)
	}
	for i, col := range n.ColumnNames {
		node, ok := col.Accept(v)
		if !ok {
			return n, false
		}
		n.ColumnNames[i] = node.(*ColumnName)
	}
	return v.Leave(n)
}

// FlushStmtType is the type for flush statement.
type FlushStmtType int

// Flush statement types.
const (
	FlushNone FlushStmtType = iota
	FlushTables
	FlushPrivileges
	FlushStatus
	FlushLogs
	FlushTableWithReadLock
	FlushHosts
	FlushClientErrorsSummary
)

// FlushStmt is a statement to flush tables/privileges/status.
type FlushStmt struct {
	stmtNode
	Tp              FlushStmtType
	NoWriteToBinLog bool
	LogType         LogType
	Tables          []*TableName
	ReadLock        bool
}

// LogType is the type for log type.
type LogType int

// Log types.
const (
	LogTypeDefault LogType = iota
	LogTypeBinary
	LogTypeEngine
	LogTypeError
	LogTypeGeneral
	LogTypeSlow
)

// Accept implements Node Accept interface.
func (n *FlushStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*FlushStmt)
	for i, table := range n.Tables {
		node, ok := table.Accept(v)
		if !ok {
			return n, false
		}
		n.Tables[i] = node.(*TableName)
	}
	return v.Leave(n)
}

// KillStmt is a statement to kill a connection.
type KillStmt struct {
	stmtNode
	// ConnectionID is the connection ID to kill.
	ConnectionID uint64
	// Query indicates whether to kill query or connection.
	Query bool
	// TiDBExtension is true if "TIDB" extension is used.
	TiDBExtension bool
}

// Accept implements Node Accept interface.
func (n *KillStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	return v.Leave(n)
}

// LockType is the type for lock type.
type TableLockType byte

// Lock types.
const (
	TableReadLock TableLockType = iota + 1
	TableWriteLock
	TableReadLocalLock
	TableLowPriorityWriteLock
)

// TableLock contains table name and lock type.
type TableLock struct {
	Table *TableName
	Type  TableLockType
}

// LockTablesStmt is a statement to lock tables.
type LockTablesStmt struct {
	stmtNode
	TableLocks []TableLock
}

// Accept implements Node Accept interface.
func (n *LockTablesStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*LockTablesStmt)
	for i, lock := range n.TableLocks {
		node, ok := lock.Table.Accept(v)
		if !ok {
			return n, false
		}
		n.TableLocks[i].Table = node.(*TableName)
	}
	return v.Leave(n)
}

// UnlockTablesStmt is a statement to unlock tables.
type UnlockTablesStmt struct {
	stmtNode
}

// Accept implements Node Accept interface.
func (n *UnlockTablesStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	return v.Leave(n)
}

// DoStmt is the struct for DO statement.
type DoStmt struct {
	stmtNode
	Exprs []ExprNode
}

// Accept implements Node Accept interface.
func (n *DoStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*DoStmt)
	for i, expr := range n.Exprs {
		node, ok := expr.Accept(v)
		if !ok {
			return n, false
		}
		n.Exprs[i] = node.(ExprNode)
	}
	return v.Leave(n)
}

// CallStmt represents a CALL statement.
type CallStmt struct {
	stmtNode
	Procedure *TableName
	Args      []ExprNode
}

// Accept implements Node Accept interface.
func (n *CallStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*CallStmt)
	if n.Procedure != nil {
		node, ok := n.Procedure.Accept(v)
		if !ok {
			return n, false
		}
		n.Procedure = node.(*TableName)
	}
	for i, arg := range n.Args {
		node, ok := arg.Accept(v)
		if !ok {
			return n, false
		}
		n.Args[i] = node.(ExprNode)
	}
	return v.Leave(n)
}
