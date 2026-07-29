package parser

import "sort"

// StatementKind identifies a supported PostgreSQL root statement.
type StatementKind string

const (
	// StatementSelect is a SELECT, including a set-operation root.
	StatementSelect StatementKind = "SELECT"
	// StatementInsert is INSERT.
	StatementInsert StatementKind = "INSERT"
	// StatementUpdate is UPDATE.
	StatementUpdate StatementKind = "UPDATE"
	// StatementDelete is DELETE.
	StatementDelete StatementKind = "DELETE"
	// StatementMerge is MERGE.
	StatementMerge StatementKind = "MERGE"
)

// Feature identifies PostgreSQL syntax retained by the semantic skeleton.
type Feature string

const (
	// FeatureCTE identifies a WITH clause.
	FeatureCTE Feature = "CTE"
	// FeatureSubquery identifies a CTE, SubLink, or range subquery.
	FeatureSubquery Feature = "SUBQUERY"
	// FeatureSetOperation identifies UNION, INTERSECT, or EXCEPT.
	FeatureSetOperation Feature = "SET_OPERATION"
	// FeatureDistinctOn identifies PostgreSQL DISTINCT ON.
	FeatureDistinctOn Feature = "DISTINCT_ON"
	// FeatureLateral identifies a LATERAL relation.
	FeatureLateral Feature = "LATERAL"
	// FeatureReturning identifies a DML RETURNING clause.
	FeatureReturning Feature = "RETURNING"
	// FeatureOnConflict identifies INSERT ON CONFLICT.
	FeatureOnConflict Feature = "ON_CONFLICT"
	// FeatureUpdateFrom identifies UPDATE FROM.
	FeatureUpdateFrom Feature = "UPDATE_FROM"
	// FeatureDeleteUsing identifies DELETE USING.
	FeatureDeleteUsing Feature = "DELETE_USING"
	// FeatureMerge identifies MERGE.
	FeatureMerge Feature = "MERGE"
	// FeatureRowLocking identifies SELECT FOR UPDATE/SHARE variants.
	FeatureRowLocking Feature = "ROW_LOCKING"
)

// Location identifies a UTF-8 byte range and one-based display coordinates.
type Location struct {
	StartOffset int
	EndOffset   int
	Line        int
	Column      int
}

// Identifier retains PostgreSQL's normalized value and original quoting.
type Identifier struct {
	Value    string
	Original string
	Quoted   bool
}

// RelationRef is an unbound PostgreSQL relation reference. OIDs are populated
// later by the connected binder.
type RelationRef struct {
	Catalog      Identifier
	Schema       Identifier
	Name         Identifier
	Alias        Identifier
	QueryBlockID int
	Location     Location
}

// ExpressionKind is the small expression subset needed by initial static
// rules. Unmodeled expressions are retained as ExpressionOther rather than
// converted to another engine's AST.
type ExpressionKind string

const (
	// ExpressionOther is a retained but not semantically inferred expression.
	ExpressionOther ExpressionKind = "OTHER"
	// ExpressionStar is a direct * or qualifier.* projection.
	ExpressionStar ExpressionKind = "STAR"
)

// Expression is a source-preserving projection or RETURNING expression.
type Expression struct {
	Kind      ExpressionKind
	Clause    string
	Location  Location
	Qualifier []Identifier
}

// ColumnReference retains a simple PostgreSQL column reference for binding and
// value-independent index design.
type ColumnReference struct {
	Schema       Identifier
	Relation     Identifier
	Column       Identifier
	QueryBlockID int
	Location     Location
}

// QueryBlockOrigin identifies why a nested PostgreSQL SELECT owns a query
// block. Set-operation branches remain distinct for binding but are not
// counted as subqueries by static rules.
type QueryBlockOrigin string

const (
	QueryBlockRoot         QueryBlockOrigin = "ROOT"
	QueryBlockCTE          QueryBlockOrigin = "CTE"
	QueryBlockDerived      QueryBlockOrigin = "DERIVED"
	QueryBlockSubLink      QueryBlockOrigin = "SUBLINK"
	QueryBlockSetBranch    QueryBlockOrigin = "SET_BRANCH"
	QueryBlockInsertSource QueryBlockOrigin = "INSERT_SOURCE"
	QueryBlockOther        QueryBlockOrigin = "OTHER"
)

// QueryBlock identifies one SELECT/DML namespace, its lexical parent, and its
// structural origin. The root is always block 0 with ParentID -1.
type QueryBlock struct {
	ID       int
	ParentID int
	Origin   QueryBlockOrigin
}

// CTEDefinition records the query block in which a CTE name is visible.
type CTEDefinition struct {
	Name         Identifier
	QueryBlockID int
}

// PredicateKind is the access-path-relevant shape of a predicate.
type PredicateKind string

const (
	// PredicateEquality is an equality or scalar-array equality shape.
	PredicateEquality PredicateKind = "EQUALITY"
	// PredicateRange is a one-sided range shape.
	PredicateRange PredicateKind = "RANGE"
	// PredicateOther is retained without index-order inference.
	PredicateOther PredicateKind = "OTHER"
)

// Predicate retains column/operator structure but deliberately omits literal
// values from persistent index-design input.
type Predicate struct {
	Column           ColumnReference
	RightColumn      ColumnReference
	Operator         string
	Kind             PredicateKind
	ColumnComparison bool
	NullComparison   bool
	Location         Location
}

// ConditionKind identifies clause-scoped facts used by static auditing. These
// facts are collected only from predicate-bearing clauses, never projections.
type ConditionKind string

const (
	// ConditionINList identifies an IN/NOT IN literal-expression list.
	ConditionINList ConditionKind = "IN_LIST"
	// ConditionSubqueryWithoutWhere identifies an IN/NOT IN subquery with a
	// table source and no query-block WHERE clause.
	ConditionSubqueryWithoutWhere ConditionKind = "SUBQUERY_WITHOUT_WHERE"
	// ConditionLikePattern identifies a LIKE or ILIKE pattern literal.
	ConditionLikePattern ConditionKind = "LIKE_PATTERN"
	// ConditionStringPadding identifies a comparison string literal with
	// leading or trailing Unicode whitespace.
	ConditionStringPadding ConditionKind = "STRING_PADDING"
	// ConditionConstantComparison identifies a provably constant boolean or
	// integer comparison.
	ConditionConstantComparison ConditionKind = "CONSTANT_COMPARISON"
	// ConditionNullComparison identifies =, <>, or != against NULL.
	ConditionNullComparison ConditionKind = "NULL_COMPARISON"
	// ConditionScalarSubquery identifies a scalar subquery in a predicate
	// clause, not a projection.
	ConditionScalarSubquery ConditionKind = "SCALAR_SUBQUERY"
	// ConditionNotInSubquery identifies NOT IN or equivalent <> ALL subquery
	// semantics that are sensitive to NULL output.
	ConditionNotInSubquery ConditionKind = "NOT_IN_SUBQUERY"
	// ConditionPredicateExpression identifies a predicate comparison whose
	// column-bearing operand is not a direct ColumnRef.
	ConditionPredicateExpression ConditionKind = "PREDICATE_EXPRESSION"
	// ConditionORDifferentRelations identifies an OR expression whose branches
	// contain qualified column references to more than one relation.
	ConditionORDifferentRelations ConditionKind = "OR_DIFFERENT_RELATIONS"
	// ConditionSameColumnComparison identifies a comparison whose direct left
	// and right ColumnRef spell the same normalized reference.
	ConditionSameColumnComparison ConditionKind = "SAME_COLUMN_COMPARISON"
)

// Condition is one source-located predicate fact. Pattern stores an exact
// decoded string literal for pattern/padding checks; it is never logged by the
// library or used for persistent index design.
type Condition struct {
	Kind          ConditionKind
	QueryBlockID  int
	Clause        string
	Column        ColumnReference
	Relations     []string
	Operator      string
	ValueCount    int
	Pattern       string
	Negated       bool
	ContainsNull  bool
	ConstantKnown bool
	ConstantValue bool
	Location      Location
}

// OrderTerm retains PostgreSQL direction and explicit/default NULL ordering.
type OrderTerm struct {
	Column       ColumnReference
	Direction    string
	Nulls        string
	QueryBlockID int
}

// ClauseTermKind classifies one GROUP BY or ORDER BY source expression.
type ClauseTermKind string

const (
	// ClauseTermColumn is a direct column reference.
	ClauseTermColumn ClauseTermKind = "COLUMN"
	// ClauseTermFunction is a function call.
	ClauseTermFunction ClauseTermKind = "FUNCTION"
	// ClauseTermConstant is a literal or positional ordinal.
	ClauseTermConstant ClauseTermKind = "CONSTANT"
	// ClauseTermExpression is any other retained expression shape.
	ClauseTermExpression ClauseTermKind = "EXPRESSION"
)

// ClauseTerm retains source facts for grouping and ordering audits. Direction
// is populated only for ORDER BY; Function is normalized like PostgreSQL
// unquoted identifiers and may contain a qualified name.
type ClauseTerm struct {
	Kind         ClauseTermKind
	QueryBlockID int
	Clause       string
	Column       ColumnReference
	Function     string
	Positional   bool
	Direction    string
	Location     Location
}

// JoinClause retains source facts that are specific to an explicit JOIN node.
// Cross is false for NATURAL and USING joins; UnqualifiedColumns includes only
// ColumnRef nodes in the JOIN qualification itself.
type JoinClause struct {
	QueryBlockID       int
	Cross              bool
	Natural            bool
	HasUsing           bool
	Lateral            bool
	UnqualifiedColumns []ColumnReference
	Location           Location
}

// SelectClause retains query-block-level DISTINCT and ordering facts.
type SelectClause struct {
	QueryBlockID int
	Distinct     bool
	DistinctOn   bool
	HasOrderBy   bool
}

// LimitClause retains one PostgreSQL LIMIT/OFFSET or FETCH clause without
// evaluating non-literal expressions. All is true for LIMIT NULL/LIMIT ALL,
// which PostgreSQL treats as no limit.
type LimitClause struct {
	QueryBlockID  int
	CountPresent  bool
	CountKnown    bool
	Count         int64
	OffsetPresent bool
	OffsetKnown   bool
	Offset        int64
	All           bool
	HasOrderBy    bool
	Location      Location
}

// RowLockClause retains one SELECT row-locking clause. PostgreSQL exposes no
// source location for this raw AST node, so diagnostics use statement scope.
type RowLockClause struct {
	QueryBlockID int
	Strength     string
	WaitPolicy   string
}

// OnConflictAction identifies the PostgreSQL INSERT conflict action retained
// for static DML auditing.
type OnConflictAction string

const (
	OnConflictNone    OnConflictAction = ""
	OnConflictNothing OnConflictAction = "NOTHING"
	OnConflictUpdate  OnConflictAction = "UPDATE"
)

// SetOperationTerm retains a UNION, INTERSECT, or EXCEPT node and whether ALL
// preserves duplicates at that node.
type SetOperationTerm struct {
	QueryBlockID int
	Operation    string
	All          bool
}

// Statement is the PostgreSQL-owned semantic skeleton. It deliberately does
// not expose pg_query protobuf nodes or any MySQL AST type.
type Statement struct {
	SQL               string
	Kind              StatementKind
	Location          Location
	Features          []Feature
	CTEs              []Identifier
	CTEDefinitions    []CTEDefinition
	QueryBlocks       []QueryBlock
	Relations         []RelationRef
	Projection        []Expression
	ProjectionColumns []ColumnReference
	Predicates        []Predicate
	Conditions        []Condition
	OrderBy           []OrderTerm
	GroupByTerms      []ClauseTerm
	OrderByTerms      []ClauseTerm
	JoinClauses       []JoinClause
	SelectClauses     []SelectClause
	Limits            []LimitClause
	RowLocks          []RowLockClause
	WherePresent      bool
	// InsertColumnsSpecified is true when a root INSERT has an explicit target
	// column list. InsertSourcePresent excludes INSERT DEFAULT VALUES.
	InsertColumnsSpecified  bool
	InsertSourcePresent     bool
	InsertSelectSource      bool
	InsertTargetColumnCount int
	InsertRowValueCounts    []int
	OnConflictAction        OnConflictAction
	OnConflictLocation      Location
	SetOperations           []SetOperationTerm
	NativeNodeTypes         []string
}

// HasFeature reports whether a feature was retained during conversion.
func (statement *Statement) HasFeature(feature Feature) bool {
	if statement == nil {
		return false
	}
	i := sort.Search(len(statement.Features), func(i int) bool {
		return statement.Features[i] >= feature
	})
	return i < len(statement.Features) && statement.Features[i] == feature
}
