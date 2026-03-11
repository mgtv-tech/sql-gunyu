package parser

// TemporaryKeyword is used for create/drop table statements.
type TemporaryKeyword int

// Temporary table keywords.
const (
	TemporaryNone TemporaryKeyword = iota
	TemporaryGlobal
	TemporaryLocal
)

// ColumnOptionType is the type for column option type.
type ColumnOptionType int

// Column option types.
const (
	ColumnOptionNoOption ColumnOptionType = iota
	ColumnOptionPrimaryKey
	ColumnOptionNotNull
	ColumnOptionAutoIncrement
	ColumnOptionDefaultValue
	ColumnOptionUniqKey
	ColumnOptionKey
	ColumnOptionNull
	ColumnOptionOnUpdate
	ColumnOptionFulltext
	ColumnOptionComment
	ColumnOptionGenerated
	ColumnOptionReference
	ColumnOptionCollate
	ColumnOptionCheck
	ColumnOptionColumnFormat
	ColumnOptionStorage
	ColumnOptionAutoRandom
)

// ColumnOption is used for column option.
type ColumnOption struct {
	node
	Tp ColumnOptionType
	// Expr is used for ColumnOptionDefaultValue/ColumnOptionOnUpdate/ColumnOptionGenerated.
	Expr ExprNode
	// Stored is only for ColumnOptionGenerated, default is false.
	Stored bool
	// Refer is used for foreign key.
	Refer *ReferenceDef
	// StrValue is string value for comment, collate, etc.
	StrValue string
	// Enforced is only for Check, default is true.
	Enforced bool
	// ConstraintName is only used for Check Constraint name.
	ConstraintName string
}

// Accept implements Node Accept interface.
func (n *ColumnOption) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*ColumnOption)
	if n.Expr != nil {
		node, ok := n.Expr.Accept(v)
		if !ok {
			return n, false
		}
		n.Expr = node.(ExprNode)
	}
	return v.Leave(n)
}

// ColumnDef is column definition.
type ColumnDef struct {
	node
	Name    *ColumnName
	Tp      *FieldType
	Options []*ColumnOption
}

// Accept implements Node Accept interface.
func (n *ColumnDef) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*ColumnDef)
	if n.Name != nil {
		node, ok := n.Name.Accept(v)
		if !ok {
			return n, false
		}
		n.Name = node.(*ColumnName)
	}
	for i, opt := range n.Options {
		node, ok := opt.Accept(v)
		if !ok {
			return n, false
		}
		n.Options[i] = node.(*ColumnOption)
	}
	return v.Leave(n)
}

// ConstraintType is the type for constraint.
type ConstraintType int

// Constraint types.
const (
	ConstraintNoConstraint ConstraintType = iota
	ConstraintPrimaryKey
	ConstraintKey
	ConstraintIndex
	ConstraintUniq
	ConstraintUniqKey
	ConstraintUniqIndex
	ConstraintForeignKey
	ConstraintFulltext
	ConstraintCheck
	ConstraintVector
	ConstraintColumnar
)

// IndexPartSpecification is the specification for index column.
type IndexPartSpecification struct {
	node
	Column *ColumnName
	Length int
	Desc   bool
	Expr   ExprNode
}

// Accept implements Node Accept interface.
func (n *IndexPartSpecification) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*IndexPartSpecification)
	if n.Column != nil {
		node, ok := n.Column.Accept(v)
		if !ok {
			return n, false
		}
		n.Column = node.(*ColumnName)
	}
	if n.Expr != nil {
		node, ok := n.Expr.Accept(v)
		if !ok {
			return n, false
		}
		n.Expr = node.(ExprNode)
	}
	return v.Leave(n)
}

// IndexOption is the index options.
type IndexOption struct {
	node
	KeyBlockSize uint64
	Tp           IndexType
	Comment      string
	ParserName   CIStr
	Visibility   IndexVisibility
}

// IndexType is the type of index.
type IndexType int

// Index types.
const (
	IndexTypeInvalid IndexType = iota
	IndexTypeBtree
	IndexTypeHash
	IndexTypeRtree
)

// IndexVisibility is the type for index visibility.
type IndexVisibility int

// Index visibility types.
const (
	IndexVisibilityDefault IndexVisibility = iota
	IndexVisibilityVisible
	IndexVisibilityInvisible
)

// Accept implements Node Accept interface.
func (n *IndexOption) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	return v.Leave(n)
}

// ReferOptionType is the type for referential actions.
type ReferOptionType int

// Referential actions.
const (
	ReferOptionNoOption ReferOptionType = iota
	ReferOptionRestrict
	ReferOptionCascade
	ReferOptionSetNull
	ReferOptionNoAction
	ReferOptionSetDefault
)

// MatchType is the type for match type in foreign key.
type MatchType int

// Match types.
const (
	MatchNone MatchType = iota
	MatchFull
	MatchPartial
	MatchSimple
)

// ReferenceDef is the reference definition for foreign key.
type ReferenceDef struct {
	node
	Table         *TableName
	IndexPartSpec []*IndexPartSpecification
	OnDelete      *OnDeleteOpt
	OnUpdate      *OnUpdateOpt
	Match         MatchType
}

// OnDeleteOpt is ON DELETE option.
type OnDeleteOpt struct {
	node
	ReferOpt ReferOptionType
}

// OnUpdateOpt is ON UPDATE option.
type OnUpdateOpt struct {
	node
	ReferOpt ReferOptionType
}

// Accept implements Node Accept interface.
func (n *ReferenceDef) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*ReferenceDef)
	if n.Table != nil {
		node, ok := n.Table.Accept(v)
		if !ok {
			return n, false
		}
		n.Table = node.(*TableName)
	}
	for i, spec := range n.IndexPartSpec {
		node, ok := spec.Accept(v)
		if !ok {
			return n, false
		}
		n.IndexPartSpec[i] = node.(*IndexPartSpecification)
	}
	return v.Leave(n)
}

// Constraint is constraint for table definition.
type Constraint struct {
	node
	// IfNotExists indicates IF NOT EXISTS clause.
	IfNotExists bool

	Tp   ConstraintType
	Name string

	Keys []*IndexPartSpecification // Used for PRIMARY KEY, UNIQUE, ......

	Refer *ReferenceDef // Used for foreign key.

	Option *IndexOption // Index Options

	Expr ExprNode // Used for Check

	Enforced bool // Used for Check

	InColumn bool // Used for Check

	InColumnName string // Used for Check
	IsEmptyIndex bool   // Used for Check
}

// Accept implements Node Accept interface.
func (n *Constraint) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*Constraint)
	for i, key := range n.Keys {
		node, ok := key.Accept(v)
		if !ok {
			return n, false
		}
		n.Keys[i] = node.(*IndexPartSpecification)
	}
	if n.Refer != nil {
		node, ok := n.Refer.Accept(v)
		if !ok {
			return n, false
		}
		n.Refer = node.(*ReferenceDef)
	}
	if n.Expr != nil {
		node, ok := n.Expr.Accept(v)
		if !ok {
			return n, false
		}
		n.Expr = node.(ExprNode)
	}
	return v.Leave(n)
}

// TableOptionType is the type for table option.
type TableOptionType int

// Table option types.
const (
	TableOptionNone TableOptionType = iota
	TableOptionEngine
	TableOptionCharset
	TableOptionCollate
	TableOptionAutoIncrement
	TableOptionAutoIdCache
	TableOptionAutoRandomBase
	TableOptionComment
	TableOptionAvgRowLength
	TableOptionCheckSum
	TableOptionCompression
	TableOptionConnection
	TableOptionPassword
	TableOptionKeyBlockSize
	TableOptionMaxRows
	TableOptionMinRows
	TableOptionDelayKeyWrite
	TableOptionRowFormat
	TableOptionStatsPersistent
	TableOptionStatsAutoRecalc
	TableOptionShardRowID
	TableOptionPreSplitRegion
	TableOptionPackKeys
	TableOptionTablespace
	TableOptionNodegroup
	TableOptionDataDirectory
	TableOptionIndexDirectory
	TableOptionStorageMedia
	TableOptionStatsSamplePages
	TableOptionSecondaryEngine
	TableOptionSecondaryEngineNull
	TableOptionInsertMethod
	TableOptionTableCheckSum
	TableOptionUnion
	TableOptionEncryption
	TableOptionTTL
	TableOptionTTLEnable
	TableOptionTTLJobInterval
	TableOptionPlacementPolicy
	TableOptionStatsBuckets
	TableOptionStatsTopN
	TableOptionStatsConcurrency
)

// RowFormat is the table row format type.
type RowFormat int

// Row format types.
const (
	RowFormatDefault RowFormat = iota
	RowFormatDynamic
	RowFormatFixed
	RowFormatCompressed
	RowFormatRedundant
	RowFormatCompact
	TokuDBRowFormatDefault
	TokuDBRowFormatFast
	TokuDBRowFormatSmall
	TokuDBRowFormatZlib
	TokuDBRowFormatQuickLZ
	TokuDBRowFormatLzma
	TokuDBRowFormatSnappy
	TokuDBRowFormatUncompressed
)

// TableOption is table option.
type TableOption struct {
	node
	Tp        TableOptionType
	Default   bool
	StrValue  string
	UintValue uint64
	BoolValue bool
}

// Accept implements Node Accept interface.
func (n *TableOption) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	return v.Leave(n)
}

// OnDuplicateKeyHandlingType is the type for handling on duplicate key.
type OnDuplicateKeyHandlingType int

// OnDuplicateKeyHandling types.
const (
	OnDuplicateKeyHandlingError OnDuplicateKeyHandlingType = iota
	OnDuplicateKeyHandlingIgnore
	OnDuplicateKeyHandlingReplace
)

// PartitionOptions represents partition options.
type PartitionOptions struct {
	node
	Tp          PartitionType
	Num         uint64
	Expr        ExprNode
	ColumnNames []*ColumnName
	Definitions []*PartitionDefinition
	Sub         *PartitionOptions
	Linear      bool
}

// PartitionType is partition type.
type PartitionType int

// Partition types.
const (
	PartitionTypeRange PartitionType = iota
	PartitionTypeHash
	PartitionTypeList
	PartitionTypeKey
	PartitionTypeSystemTime
	PartitionTypeNone
)

// Accept implements Node Accept interface.
func (n *PartitionOptions) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*PartitionOptions)
	if n.Expr != nil {
		node, ok := n.Expr.Accept(v)
		if !ok {
			return n, false
		}
		n.Expr = node.(ExprNode)
	}
	for i, col := range n.ColumnNames {
		node, ok := col.Accept(v)
		if !ok {
			return n, false
		}
		n.ColumnNames[i] = node.(*ColumnName)
	}
	for i, def := range n.Definitions {
		node, ok := def.Accept(v)
		if !ok {
			return n, false
		}
		n.Definitions[i] = node.(*PartitionDefinition)
	}
	return v.Leave(n)
}

// PartitionDefinition represents a single partition definition.
type PartitionDefinition struct {
	node
	Name     CIStr
	LessThan []ExprNode
	InValues [][]ExprNode
	MaxValue bool
	Comment  string
	Options  []*TableOption
}

// Accept implements Node Accept interface.
func (n *PartitionDefinition) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*PartitionDefinition)
	for i, expr := range n.LessThan {
		node, ok := expr.Accept(v)
		if !ok {
			return n, false
		}
		n.LessThan[i] = node.(ExprNode)
	}
	return v.Leave(n)
}

// CreateTableStmt is a statement to create a table.
type CreateTableStmt struct {
	ddlNode
	IfNotExists      bool
	TemporaryKeyword TemporaryKeyword
	// OnCommitDelete is only for global temp table.
	OnCommitDelete bool
	Table          *TableName
	ReferTable     *TableName
	Cols           []*ColumnDef
	Constraints    []*Constraint
	Options        []*TableOption
	Partition      *PartitionOptions
	OnDuplicate    OnDuplicateKeyHandlingType
	Select         ResultSetNode
}

// Accept implements Node Accept interface.
func (n *CreateTableStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*CreateTableStmt)
	if n.Table != nil {
		node, ok := n.Table.Accept(v)
		if !ok {
			return n, false
		}
		n.Table = node.(*TableName)
	}
	if n.ReferTable != nil {
		node, ok := n.ReferTable.Accept(v)
		if !ok {
			return n, false
		}
		n.ReferTable = node.(*TableName)
	}
	for i, col := range n.Cols {
		node, ok := col.Accept(v)
		if !ok {
			return n, false
		}
		n.Cols[i] = node.(*ColumnDef)
	}
	for i, cons := range n.Constraints {
		node, ok := cons.Accept(v)
		if !ok {
			return n, false
		}
		n.Constraints[i] = node.(*Constraint)
	}
	if n.Partition != nil {
		node, ok := n.Partition.Accept(v)
		if !ok {
			return n, false
		}
		n.Partition = node.(*PartitionOptions)
	}
	if n.Select != nil {
		node, ok := n.Select.Accept(v)
		if !ok {
			return n, false
		}
		n.Select = node.(ResultSetNode)
	}
	return v.Leave(n)
}

// DropTableStmt is a statement to drop a table.
type DropTableStmt struct {
	ddlNode
	IfExists         bool
	Tables           []*TableName
	IsView           bool
	TemporaryKeyword TemporaryKeyword
}

// Accept implements Node Accept interface.
func (n *DropTableStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*DropTableStmt)
	for i, table := range n.Tables {
		node, ok := table.Accept(v)
		if !ok {
			return n, false
		}
		n.Tables[i] = node.(*TableName)
	}
	return v.Leave(n)
}

// AlterTableType is the type for alter table specification.
type AlterTableType int

// Alter table specification types.
const (
	AlterTableOption AlterTableType = iota + 1
	AlterTableAddColumns
	AlterTableAddConstraint
	AlterTableDropColumn
	AlterTableDropPrimaryKey
	AlterTableDropIndex
	AlterTableDropForeignKey
	AlterTableModifyColumn
	AlterTableChangeColumn
	AlterTableRenameColumn
	AlterTableRenameTable
	AlterTableAlterColumn
	AlterTableLock
	AlterTableWriteable
	AlterTableAlgorithm
	AlterTableRenameIndex
	AlterTableForce
	AlterTableAddPartitions
	AlterTableCoalescePartitions
	AlterTableDropPartition
	AlterTableTruncatePartition
	AlterTablePartition
	AlterTableEnableKeys
	AlterTableDisableKeys
	AlterTableRemovePartitioning
	AlterTableWithValidation
	AlterTableWithoutValidation
	AlterTableSecondaryLoad
	AlterTableSecondaryUnload
	AlterTableRebuildPartition
	AlterTableReorganizePartition
	AlterTableCheckPartitions
	AlterTableExchangePartition
	AlterTableOptimizePartition
	AlterTableRepairPartition
	AlterTableImportPartitionTablespace
	AlterTableDiscardPartitionTablespace
	AlterTableAlterCheck
	AlterTableDropCheck
	AlterTableImportTablespace
	AlterTableDiscardTablespace
	AlterTableIndexInvisible
	AlterTableOrderByColumns
	AlterTableSetTiFlashReplica
	AlterTableAddStatistics
	AlterTableDropStatistics
	AlterTableAttributes
	AlterTablePartitionAttributes
	AlterTablePartitionOptions
	AlterTableCache
	AlterTableNoCache
	AlterTableStatsOptions
	AlterTableDropFirstPartition
	AlterTableAddLastPartition
	AlterTableReorganizeFirstPartition
	AlterTableReorganizeLastPartition
	AlterTableRemoveTTL
	AlterTablePlacement
)

// ColumnPosition is the position of a column in a table.
type ColumnPosition struct {
	node
	// Tp is either ColumnPositionFirst or ColumnPositionAfter.
	Tp ColumnPositionType
	// RelativeColumn is the column the newly added column is positioned relative to.
	RelativeColumn *ColumnName
}

// ColumnPositionType is the type for column position.
type ColumnPositionType int

// Column position types.
const (
	ColumnPositionNone ColumnPositionType = iota
	ColumnPositionFirst
	ColumnPositionAfter
)

// Accept implements Node Accept interface.
func (n *ColumnPosition) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*ColumnPosition)
	if n.RelativeColumn != nil {
		node, ok := n.RelativeColumn.Accept(v)
		if !ok {
			return n, false
		}
		n.RelativeColumn = node.(*ColumnName)
	}
	return v.Leave(n)
}

// AlterOrderItem represents an item in "ORDER BY" for AlterTableSpec.
type AlterOrderItem struct {
	node
	Column *ColumnName
	Desc   bool
}

// Accept implements Node Accept interface.
func (n *AlterOrderItem) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*AlterOrderItem)
	if n.Column != nil {
		node, ok := n.Column.Accept(v)
		if !ok {
			return n, false
		}
		n.Column = node.(*ColumnName)
	}
	return v.Leave(n)
}

// AlterTableSpec represents a single specification of an ALTER TABLE statement.
type AlterTableSpec struct {
	node
	// IfExists indicates IF EXISTS clause.
	IfExists bool
	// IfNotExists indicates IF NOT EXISTS clause.
	IfNotExists bool

	NoWriteToBinlog bool
	OnAllPartitions bool

	Tp             AlterTableType
	Name           string
	IndexName      CIStr
	Constraint     *Constraint
	Options        []*TableOption
	OrderByList    []*AlterOrderItem
	NewTable       *TableName
	NewColumns     []*ColumnDef
	NewConstraints []*Constraint
	OldColumnName  *ColumnName
	NewColumnName  *ColumnName
	Position       *ColumnPosition
	LockType       LockType
	Algorithm      AlgorithmType
	Partition      *PartitionOptions
	PartitionNames []CIStr
	Visibility     IndexVisibility
}

// LockType is the type for lock type.
type LockType byte

// Lock types.
const (
	LockTypeNone LockType = iota + 1
	LockTypeDefault
	LockTypeShared
	LockTypeExclusive
)

// AlgorithmType is the algorithm type for alter table.
type AlgorithmType byte

// Algorithm types.
const (
	AlgorithmTypeDefault AlgorithmType = iota
	AlgorithmTypeCopy
	AlgorithmTypeInplace
	AlgorithmTypeInstant
)

// Accept implements Node Accept interface.
func (n *AlterTableSpec) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*AlterTableSpec)
	if n.Constraint != nil {
		node, ok := n.Constraint.Accept(v)
		if !ok {
			return n, false
		}
		n.Constraint = node.(*Constraint)
	}
	if n.NewTable != nil {
		node, ok := n.NewTable.Accept(v)
		if !ok {
			return n, false
		}
		n.NewTable = node.(*TableName)
	}
	for i, col := range n.NewColumns {
		node, ok := col.Accept(v)
		if !ok {
			return n, false
		}
		n.NewColumns[i] = node.(*ColumnDef)
	}
	for i, cons := range n.NewConstraints {
		node, ok := cons.Accept(v)
		if !ok {
			return n, false
		}
		n.NewConstraints[i] = node.(*Constraint)
	}
	if n.OldColumnName != nil {
		node, ok := n.OldColumnName.Accept(v)
		if !ok {
			return n, false
		}
		n.OldColumnName = node.(*ColumnName)
	}
	if n.NewColumnName != nil {
		node, ok := n.NewColumnName.Accept(v)
		if !ok {
			return n, false
		}
		n.NewColumnName = node.(*ColumnName)
	}
	if n.Position != nil {
		node, ok := n.Position.Accept(v)
		if !ok {
			return n, false
		}
		n.Position = node.(*ColumnPosition)
	}
	if n.Partition != nil {
		node, ok := n.Partition.Accept(v)
		if !ok {
			return n, false
		}
		n.Partition = node.(*PartitionOptions)
	}
	return v.Leave(n)
}

// AlterTableStmt is a statement to alter the table definition.
type AlterTableStmt struct {
	ddlNode
	Table *TableName
	Specs []*AlterTableSpec
}

// Accept implements Node Accept interface.
func (n *AlterTableStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*AlterTableStmt)
	if n.Table != nil {
		node, ok := n.Table.Accept(v)
		if !ok {
			return n, false
		}
		n.Table = node.(*TableName)
	}
	for i, spec := range n.Specs {
		node, ok := spec.Accept(v)
		if !ok {
			return n, false
		}
		n.Specs[i] = node.(*AlterTableSpec)
	}
	return v.Leave(n)
}

// TruncateTableStmt is a statement to truncate a table.
type TruncateTableStmt struct {
	ddlNode
	Table *TableName
}

// Accept implements Node Accept interface.
func (n *TruncateTableStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*TruncateTableStmt)
	if n.Table != nil {
		node, ok := n.Table.Accept(v)
		if !ok {
			return n, false
		}
		n.Table = node.(*TableName)
	}
	return v.Leave(n)
}

// RenameTableStmt is a statement to rename a table.
type RenameTableStmt struct {
	ddlNode
	TableToTables []*TableToTable
}

// TableToTable represents table to table in rename statement.
type TableToTable struct {
	node
	OldTable *TableName
	NewTable *TableName
}

// Accept implements Node Accept interface.
func (n *TableToTable) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*TableToTable)
	if n.OldTable != nil {
		node, ok := n.OldTable.Accept(v)
		if !ok {
			return n, false
		}
		n.OldTable = node.(*TableName)
	}
	if n.NewTable != nil {
		node, ok := n.NewTable.Accept(v)
		if !ok {
			return n, false
		}
		n.NewTable = node.(*TableName)
	}
	return v.Leave(n)
}

// Accept implements Node Accept interface.
func (n *RenameTableStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*RenameTableStmt)
	for i, t2t := range n.TableToTables {
		node, ok := t2t.Accept(v)
		if !ok {
			return n, false
		}
		n.TableToTables[i] = node.(*TableToTable)
	}
	return v.Leave(n)
}

// CreateIndexStmt is a statement to create an index.
type CreateIndexStmt struct {
	ddlNode
	IndexName         string
	Table             *TableName
	IndexPartSpecList []*IndexPartSpecification
	IndexOption       *IndexOption
	KeyType           IndexKeyType
	LockAlg           *IndexLockAndAlgorithm
	IfNotExists       bool
}

// IndexKeyType is the type for index key.
type IndexKeyType int

// Index key types.
const (
	IndexKeyTypeNone IndexKeyType = iota
	IndexKeyTypeUnique
	IndexKeyTypeSpatial
	IndexKeyTypeFullText
)

// IndexLockAndAlgorithm stores lock type and algorithm type.
type IndexLockAndAlgorithm struct {
	node
	LockTp      LockType
	AlgorithmTp AlgorithmType
}

// Accept implements Node Accept interface.
func (n *IndexLockAndAlgorithm) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	return v.Leave(n)
}

// Accept implements Node Accept interface.
func (n *CreateIndexStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*CreateIndexStmt)
	if n.Table != nil {
		node, ok := n.Table.Accept(v)
		if !ok {
			return n, false
		}
		n.Table = node.(*TableName)
	}
	for i, spec := range n.IndexPartSpecList {
		node, ok := spec.Accept(v)
		if !ok {
			return n, false
		}
		n.IndexPartSpecList[i] = node.(*IndexPartSpecification)
	}
	if n.IndexOption != nil {
		node, ok := n.IndexOption.Accept(v)
		if !ok {
			return n, false
		}
		n.IndexOption = node.(*IndexOption)
	}
	if n.LockAlg != nil {
		node, ok := n.LockAlg.Accept(v)
		if !ok {
			return n, false
		}
		n.LockAlg = node.(*IndexLockAndAlgorithm)
	}
	return v.Leave(n)
}

// DropIndexStmt is a statement to drop an index.
type DropIndexStmt struct {
	ddlNode
	IfExists  bool
	IndexName string
	Table     *TableName
	LockAlg   *IndexLockAndAlgorithm
}

// Accept implements Node Accept interface.
func (n *DropIndexStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*DropIndexStmt)
	if n.Table != nil {
		node, ok := n.Table.Accept(v)
		if !ok {
			return n, false
		}
		n.Table = node.(*TableName)
	}
	if n.LockAlg != nil {
		node, ok := n.LockAlg.Accept(v)
		if !ok {
			return n, false
		}
		n.LockAlg = node.(*IndexLockAndAlgorithm)
	}
	return v.Leave(n)
}

// CreateDatabaseStmt is a statement to create a database.
type CreateDatabaseStmt struct {
	ddlNode
	IfNotExists bool
	Name        string
	Options     []*DatabaseOption
}

// DatabaseOptionType is the type for database option.
type DatabaseOptionType int

// Database option types.
const (
	DatabaseOptionNone DatabaseOptionType = iota
	DatabaseOptionCharset
	DatabaseOptionCollate
	DatabaseOptionEncryption
	DatabaseOptionPlacementPolicy
)

// DatabaseOption represents database option.
type DatabaseOption struct {
	Tp    DatabaseOptionType
	Value string
}

// Accept implements Node Accept interface.
func (n *CreateDatabaseStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	return v.Leave(n)
}

// DropDatabaseStmt is a statement to drop a database.
type DropDatabaseStmt struct {
	ddlNode
	IfExists bool
	Name     string
}

// Accept implements Node Accept interface.
func (n *DropDatabaseStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	return v.Leave(n)
}

// AlterDatabaseStmt is a statement to change the database.
type AlterDatabaseStmt struct {
	ddlNode
	Name                 string
	AlterDefaultDatabase bool
	Options              []*DatabaseOption
}

// Accept implements Node Accept interface.
func (n *AlterDatabaseStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	return v.Leave(n)
}

// CreateViewStmt is a statement to create a view.
type CreateViewStmt struct {
	ddlNode
	OrReplace   bool
	ViewName    *TableName
	Cols        []CIStr
	Select      StmtNode
	SchemaCols  []CIStr
	Algorithm   ViewAlgorithm
	Definer     *UserSpec
	Security    ViewSecurity
	CheckOption ViewCheckOption
}

// ViewAlgorithm is VIEW algorithms.
type ViewAlgorithm int

// View algorithms.
const (
	AlgorithmUndefined ViewAlgorithm = iota
	AlgorithmMerge
	AlgorithmTemptable
)

// ViewSecurity is VIEW security types.
type ViewSecurity int

// View security types.
const (
	SecurityDefiner ViewSecurity = iota
	SecurityInvoker
)

// ViewCheckOption is VIEW CHECK OPTION.
type ViewCheckOption int

// View check options.
const (
	CheckOptionLocal ViewCheckOption = iota
	CheckOptionCascaded
)

// UserSpec represents a user specification.
type UserSpec struct {
	User    string
	Host    string
	AuthOpt *AuthOption
}

// AuthOption is used for auth option.
type AuthOption struct {
	ByAuthString bool
	AuthString   string
	HashString   string
}

// Accept implements Node Accept interface.
func (n *CreateViewStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*CreateViewStmt)
	if n.ViewName != nil {
		node, ok := n.ViewName.Accept(v)
		if !ok {
			return n, false
		}
		n.ViewName = node.(*TableName)
	}
	if n.Select != nil {
		node, ok := n.Select.Accept(v)
		if !ok {
			return n, false
		}
		n.Select = node.(StmtNode)
	}
	return v.Leave(n)
}
