// Package facts defines dialect-neutral SQL facts for static analysis.
package facts

// StatementKind identifies the top-level SQL statement family.
type StatementKind string

const (
	StmtUnknown StatementKind = ""
	StmtSelect  StatementKind = "select"
	StmtInsert  StatementKind = "insert"
	StmtUpdate  StatementKind = "update"
	StmtDelete  StatementKind = "delete"
)

// JoinType identifies a dialect-neutral SQL join family.
type JoinType string

const (
	JoinUnknown JoinType = ""
	JoinInner   JoinType = "inner"
	JoinLeft    JoinType = "left"
	JoinRight   JoinType = "right"
	JoinFull    JoinType = "full"
	JoinCross   JoinType = "cross"
)

// StatementFacts contains the SQL facts needed by cross-dialect static rules.
type StatementFacts struct {
	Kind               StatementKind           `json:"kind,omitempty"`
	Tables             []TableRef              `json:"tables,omitempty"`
	SelectStars        []SelectStarRef         `json:"select_stars,omitempty"`
	SelectCols         []ColumnRef             `json:"select_cols,omitempty"`
	HasWhere           bool                    `json:"has_where,omitempty"`
	TopLevelHasWhere   bool                    `json:"top_level_has_where,omitempty"`
	TopLevelWhereKnown bool                    `json:"top_level_where_known,omitempty"`
	WhereCols          []ColumnRef             `json:"where_cols,omitempty"`
	InPredicates       []InPredicateFact       `json:"in_predicates,omitempty"`
	LikePredicates     []LikePredicateFact     `json:"like_predicates,omitempty"`
	NullComparisons    []NullComparisonFact    `json:"null_comparisons,omitempty"`
	OrPredicates       []OrPredicateFact       `json:"or_predicates,omitempty"`
	ColumnOps          []ColumnOpFact          `json:"column_ops,omitempty"`
	NegativePredicates []NegativePredicateFact `json:"negative_predicates,omitempty"`
	Comparisons        []ComparisonFact        `json:"comparisons,omitempty"`
	FunctionCalls      []FunctionCallFact      `json:"function_calls,omitempty"`
	StringLiterals     []StringLiteralFact     `json:"string_literals,omitempty"`
	Insert             *InsertFact             `json:"insert,omitempty"`
	Mutations          []MutationFact          `json:"mutations,omitempty"`
	Locks              []LockFact              `json:"locks,omitempty"`
	Joins              []JoinFact              `json:"joins,omitempty"`
	OrderBy            []ColumnRef             `json:"order_by,omitempty"`
	OrderByItems       []SortGroupItemFact     `json:"order_by_items,omitempty"`
	GroupBy            []ColumnRef             `json:"group_by,omitempty"`
	GroupByItems       []SortGroupItemFact     `json:"group_by_items,omitempty"`
	Limit              *LimitFact              `json:"limit,omitempty"`
	CTEs               []CTEFact               `json:"ctes,omitempty"`
	Subqueries         []SubqueryFact          `json:"subqueries,omitempty"`
}

// TableRef identifies a SQL table reference and its optional alias.
type TableRef struct {
	Schema string `json:"schema,omitempty"`
	Name   string `json:"name,omitempty"`
	Alias  string `json:"alias,omitempty"`
}

// EffectiveName returns the alias when present, otherwise the table name.
func (t TableRef) EffectiveName() string {
	if t.Alias != "" {
		return t.Alias
	}
	return t.Name
}

// ColumnRef identifies a SQL column reference.
type ColumnRef struct {
	Schema string `json:"schema,omitempty"`
	Table  string `json:"table,omitempty"`
	Name   string `json:"name,omitempty"`
}

// ExpressionKind describes a sort/group item shape without depending on a
// dialect-specific parser AST.
type ExpressionKind string

const (
	ExprUnknown  ExpressionKind = ""
	ExprColumn   ExpressionKind = "column"
	ExprConstant ExpressionKind = "constant"
	ExprOrdinal  ExpressionKind = "ordinal"
	ExprFunction ExpressionKind = "function"
	ExprOperator ExpressionKind = "operator"
	ExprCast     ExpressionKind = "cast"
	ExprSubquery ExpressionKind = "subquery"
	ExprOther    ExpressionKind = "other"
)

// SubqueryKind identifies common subquery shapes.
type SubqueryKind string

const (
	SubqueryUnknown    SubqueryKind = ""
	SubqueryExists     SubqueryKind = "exists"
	SubqueryIn         SubqueryKind = "in"
	SubqueryAny        SubqueryKind = "any"
	SubqueryAll        SubqueryKind = "all"
	SubqueryScalar     SubqueryKind = "scalar"
	SubqueryRowCompare SubqueryKind = "row_compare"
	SubqueryArray      SubqueryKind = "array"
	SubqueryDerived    SubqueryKind = "derived"
)

// SubqueryLocation identifies where a subquery appears in the statement.
type SubqueryLocation string

const (
	SubqueryLocationUnknown SubqueryLocation = ""
	SubqueryLocationSelect  SubqueryLocation = "select"
	SubqueryLocationWhere   SubqueryLocation = "where"
	SubqueryLocationFrom    SubqueryLocation = "from"
	SubqueryLocationOther   SubqueryLocation = "other"
)

// SubqueryFact records one subquery occurrence for static subquery rules.
type SubqueryFact struct {
	Kind             SubqueryKind     `json:"kind,omitempty"`
	Location         SubqueryLocation `json:"location,omitempty"`
	Depth            int              `json:"depth,omitempty"`
	Negated          bool             `json:"negated,omitempty"`
	TestColumn       ColumnRef        `json:"test_column,omitempty"`
	OutputColumn     ColumnRef        `json:"output_column,omitempty"`
	SubqueryHasWhere bool             `json:"subquery_has_where,omitempty"`
}

// SortGroupItemFact records one ORDER BY or GROUP BY item.
type SortGroupItemFact struct {
	Expression string         `json:"expression,omitempty"`
	Kind       ExpressionKind `json:"kind,omitempty"`
	Column     ColumnRef      `json:"column,omitempty"`
	Tables     []string       `json:"tables,omitempty"`
	Ordinal    int            `json:"ordinal,omitempty"`
}

// SelectStarRef records a SELECT * expression.
type SelectStarRef struct {
	Table string `json:"table,omitempty"`
}

// LimitFact records LIMIT/OFFSET facts while preserving presence separately
// from zero values such as LIMIT 0 or OFFSET 0.
type LimitFact struct {
	Limit     int64 `json:"limit,omitempty"`
	Offset    int64 `json:"offset,omitempty"`
	HasLimit  bool  `json:"has_limit,omitempty"`
	HasOffset bool  `json:"has_offset,omitempty"`
}

// InPredicateFact records a WHERE IN predicate for list-size checks.
type InPredicateFact struct {
	Column           ColumnRef `json:"column,omitempty"`
	ValueCount       int       `json:"value_count,omitempty"`
	Negated          bool      `json:"negated,omitempty"`
	Subquery         bool      `json:"subquery,omitempty"`
	SubqueryHasWhere bool      `json:"subquery_has_where,omitempty"`
}

// LikePredicateFact records a LIKE/ILIKE predicate used by WHERE audit rules.
type LikePredicateFact struct {
	Column          ColumnRef `json:"column,omitempty"`
	Pattern         string    `json:"pattern,omitempty"`
	CaseInsensitive bool      `json:"case_insensitive,omitempty"`
	Negated         bool      `json:"negated,omitempty"`
	HasWildcard     bool      `json:"has_wildcard,omitempty"`
	LeadingWildcard bool      `json:"leading_wildcard,omitempty"`
}

// NullComparisonFact records comparisons such as column = NULL.
type NullComparisonFact struct {
	Column   ColumnRef `json:"column,omitempty"`
	Operator string    `json:"operator,omitempty"`
}

// OrPredicateFact records table usage on each side of an OR expression.
type OrPredicateFact struct {
	LeftTables  []string `json:"left_tables,omitempty"`
	RightTables []string `json:"right_tables,omitempty"`
}

// ColumnOpFact records a WHERE expression that applies a function, cast, or
// non-comparison operator to a column.
type ColumnOpFact struct {
	Column    ColumnRef      `json:"column,omitempty"`
	Kind      ExpressionKind `json:"kind,omitempty"`
	Operation string         `json:"operation,omitempty"`
}

// NegativePredicateFact records predicates that often have poor index
// selectivity, such as NOT LIKE, NOT IN, and NOT BETWEEN.
type NegativePredicateFact struct {
	Column   ColumnRef `json:"column,omitempty"`
	Operator string    `json:"operator,omitempty"`
}

// ValueKind describes a comparison literal without binding to a dialect AST.
type ValueKind string

const (
	ValueUnknown   ValueKind = ""
	ValueString    ValueKind = "string"
	ValueInteger   ValueKind = "integer"
	ValueFloat     ValueKind = "float"
	ValueBoolean   ValueKind = "boolean"
	ValueNull      ValueKind = "null"
	ValueParameter ValueKind = "parameter"
	ValueOther     ValueKind = "other"
)

// ComparisonFact records a column-to-value comparison for metadata checks.
type ComparisonFact struct {
	Column       ColumnRef `json:"column,omitempty"`
	Operator     string    `json:"operator,omitempty"`
	ValueKind    ValueKind `json:"value_kind,omitempty"`
	ValueType    string    `json:"value_type,omitempty"`
	ExplicitCast bool      `json:"explicit_cast,omitempty"`
	Parameter    bool      `json:"parameter,omitempty"`
}

// FunctionCallFact records a SQL function call for style and policy checks.
type FunctionCallFact struct {
	Schema string `json:"schema,omitempty"`
	Name   string `json:"name,omitempty"`
}

// QualifiedName returns schema-qualified function name when a schema is known.
func (f FunctionCallFact) QualifiedName() string {
	if f.Schema != "" {
		return f.Schema + "." + f.Name
	}
	return f.Name
}

// StringLiteralFact records a string literal value in the SQL text.
type StringLiteralFact struct {
	Value string `json:"value,omitempty"`
}

// InsertFact records INSERT target-column facts.
type InsertFact struct {
	Table            TableRef    `json:"table,omitempty"`
	TargetColumns    []ColumnRef `json:"target_columns,omitempty"`
	HasTargetColumns bool        `json:"has_target_columns,omitempty"`
	DefaultValues    bool        `json:"default_values,omitempty"`
}

// MutationKind identifies the statement family that writes a column.
type MutationKind string

const (
	MutationInsert MutationKind = "insert"
	MutationUpdate MutationKind = "update"
)

// MutationFact records columns explicitly or implicitly written by DML.
type MutationFact struct {
	Kind               MutationKind `json:"kind,omitempty"`
	Table              TableRef     `json:"table,omitempty"`
	Columns            []ColumnRef  `json:"columns,omitempty"`
	ImplicitAllColumns bool         `json:"implicit_all_columns,omitempty"`
	DefaultValues      bool         `json:"default_values,omitempty"`
}

// LockStrength identifies row-locking clauses in SELECT statements.
type LockStrength string

const (
	LockUnknown        LockStrength = ""
	LockForUpdate      LockStrength = "for_update"
	LockForNoKeyUpdate LockStrength = "for_no_key_update"
	LockForShare       LockStrength = "for_share"
	LockForKeyShare    LockStrength = "for_key_share"
)

// LockFact records row-locking clauses such as SELECT ... FOR UPDATE.
type LockFact struct {
	Strength LockStrength `json:"strength,omitempty"`
	Tables   []string     `json:"tables,omitempty"`
}

// JoinFact records the table relationship facts needed by static join rules.
type JoinFact struct {
	Type       JoinType         `json:"type,omitempty"`
	LeftTable  string           `json:"left_table,omitempty"`
	RightTable string           `json:"right_table,omitempty"`
	Columns    []JoinColumnPair `json:"columns,omitempty"`
	UsingCols  []ColumnRef      `json:"using_cols,omitempty"`
	HasOn      bool             `json:"has_on,omitempty"`
	HasOnOpCol bool             `json:"has_on_op_col,omitempty"`
	Natural    bool             `json:"natural,omitempty"`
}

// HasCondition reports whether the join has an ON, USING, NATURAL, or extracted
// column equality condition.
func (j JoinFact) HasCondition() bool {
	return j.HasOn || j.Natural || len(j.Columns) > 0 || len(j.UsingCols) > 0
}

// JoinColumnPair records one equality condition between join columns.
type JoinColumnPair struct {
	Left  ColumnRef `json:"left,omitempty"`
	Right ColumnRef `json:"right,omitempty"`
}

// CTEFact records a common table expression.
type CTEFact struct {
	Name                   string `json:"name,omitempty"`
	Recursive              bool   `json:"recursive,omitempty"`
	Materialized           bool   `json:"materialized,omitempty"`
	NotMaterialized        bool   `json:"not_materialized,omitempty"`
	ReferenceCount         int    `json:"reference_count,omitempty"`
	HasLimit               bool   `json:"has_limit,omitempty"`
	HasRecursiveTerminator bool   `json:"has_recursive_terminator,omitempty"`
}
