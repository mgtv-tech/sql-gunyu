package cost

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

// PlanOperator identifies a physical operator in an internal query plan.
type PlanOperator string

const (
	PlanTableScan           PlanOperator = "TABLE_SCAN"
	PlanIndexScan           PlanOperator = "INDEX_SCAN"
	PlanFilter              PlanOperator = "FILTER"
	PlanGroup               PlanOperator = "GROUP"
	PlanDistinct            PlanOperator = "DISTINCT"
	PlanSort                PlanOperator = "SORT"
	PlanLimit               PlanOperator = "LIMIT"
	PlanNestedLoopJoin                   = "NESTED_LOOP_JOIN"
	PlanBatchedKeyAccess                 = "BATCHED_KEY_ACCESS"
	PlanMultiRangeRead                   = "MULTI_RANGE_READ"
	PlanHashJoin                         = "HASH_JOIN"
	PlanParameterizedLookup              = "PARAMETERIZED_INDEX_LOOKUP"
	PlanScalarSubqueryOnce               = "SCALAR_SUBQUERY_ONCE"
	PlanSubqueryMaterialize              = "SUBQUERY_MATERIALIZE"
	PlanSemiJoin                         = "SEMI_JOIN"
	PlanCorrelatedSubquery               = "CORRELATED_SUBQUERY"
	PlanCTEInline                        = "CTE_INLINE"
	PlanCTEMaterialize                   = "CTE_MATERIALIZE"
	PlanDerivedScan                      = "DERIVED_MATERIALIZED_SCAN"
	PlanRecursiveCTE                     = "RECURSIVE_CTE_MATERIALIZE"
	PlanValues                           = "VALUES"
	PlanFirstMatch                       = "FIRST_MATCH"
	PlanDuplicateWeedout                 = "DUPLICATE_WEEDOUT"
	PlanLooseScan                        = "LOOSE_SCAN"
	PlanAppend                           = "APPEND"
	PlanUnionDistinct                    = "UNION_DISTINCT"
	PlanIntersect                        = "INTERSECT"
	PlanExcept                           = "EXCEPT"
	PlanWindow                           = "WINDOW"
	PlanLeftOuterJoin                    = "LEFT_OUTER_JOIN"
	PlanRightOuterJoin                   = "RIGHT_OUTER_JOIN"
	PlanUpdate                           = "UPDATE"
	PlanDelete                           = "DELETE"
	PlanInsert                           = "INSERT"
	PlanReplace                          = "REPLACE"
)

// OrderKey identifies one column and direction in a plan's physical ordering.
type OrderKey struct {
	// Table is the normalized relation name or alias that owns Column.
	Table string
	// Column is the normalized ordered column name.
	Column string
	// Direction is ASC or DESC.
	Direction string
}

// PhysicalProperties describes execution properties that affect whether an
// upper operator can reuse a child plan without sorting or materialization.
type PhysicalProperties struct {
	// Ordering is the ordered key prefix produced by the plan.
	Ordering []OrderKey
	// Partitioning identifies a future distribution or partitioning property.
	Partitioning string
	// ParameterizedBy lists outer columns required by a parameterized plan.
	ParameterizedBy []string
	// Materialized reports whether the plan produces a reusable intermediate.
	Materialized bool
}

// IndexRef identifies one physical or hypothetical index used by a plan.
type IndexRef struct {
	// Relation is the canonical physical relation owning the index.
	Relation relation.Key `json:"-"`
	// Table is the normalized physical table name retained for display compatibility.
	Table string `json:"table"`
	// Name is the index name used by the modeled access path.
	Name string `json:"name"`
}

// PlanNode is a cumulative-cost physical plan node. TotalCost includes all
// children, matching EXPLAIN's top-level total-cost semantics.
type PlanNode struct {
	// Operator identifies the physical operation performed at this node.
	Operator PlanOperator
	// Children contains the input plans whose cumulative work is included here.
	Children []*PlanNode

	// StartupCost is the cumulative modeled work required before this node can
	// emit its first row, or first batch for a batched operator, to its parent or
	// the executor's result sink. It excludes server protocol, network, driver,
	// and application receive time.
	StartupCost float64
	// RunCost is the remaining modeled work after startup through complete output.
	RunCost float64
	// TotalCost is StartupCost plus RunCost, including all child work.
	TotalCost float64

	// OutputRows is the cardinality emitted by this node.
	OutputRows int64
	// CostRows is the optimizer prefix cardinality used for MySQL-style cost
	// accounting when it differs from semantic OutputRows.
	CostRows int64
	// RowsExamined is cumulative modeled row-processing work below this node.
	RowsExamined int64
	// RowWidth is the estimated output row width in bytes when available.
	RowWidth int64

	// Properties captures ordering, parameterization, and materialization state.
	Properties PhysicalProperties
	// UsedIndexes is the deduplicated set of indexes used below this node.
	UsedIndexes []IndexRef
	// Details contains operator-specific, diagnostic plan attributes.
	Details map[string]any

	// Pipeline reports whether an upper LIMIT may stop RunCost early. Blocking
	// nodes are false because they must finish startup work before emitting rows.
	Pipeline bool
}

// CostForRows estimates the work to produce requiredRows, using the same
// output cardinality as the node's full run cost. A pipeline can save a
// fraction of its run cost after paying startup; a blocking node cannot.
func (p *PlanNode) CostForRows(requiredRows int64) float64 {
	if p == nil || p.TotalCost <= 0 || requiredRows <= 0 {
		return 0
	}
	costRows := planCostRows(p)
	if !p.Pipeline || costRows <= 0 || requiredRows >= costRows {
		return p.TotalCost
	}
	fraction := math.Min(float64(requiredRows)/float64(costRows), 1)
	return p.StartupCost + p.RunCost*fraction
}

func planCostRows(node *PlanNode) int64 {
	if node == nil {
		return 0
	}
	if node.CostRows > 0 {
		return node.CostRows
	}
	return node.OutputRows
}

// QueryPlanEstimate is the complete internal estimate returned by a what-if
// backend. Its costs are model units, not native optimizer costs or durations.
type QueryPlanEstimate struct {
	// UnsupportedScope distinguishes a known semantic/accounting boundary from
	// missing statistics. It is not a numerical estimate.
	UnsupportedScope bool `json:"-"`
	// SearchTruncated reports that an internal search budget cut off candidate
	// enumeration (for example, nested EXISTS probe depth).
	SearchTruncated bool `json:"-"`
	// Valid reports whether Root and its estimates can be used for comparison.
	Valid bool

	// StartupCost mirrors Root.StartupCost for compact consumers.
	StartupCost float64
	// TotalCost mirrors Root.TotalCost for complete-plan comparison.
	TotalCost float64

	// OutputRows mirrors the root output cardinality.
	OutputRows int64
	// RowsExamined mirrors cumulative modeled row-processing work.
	RowsExamined int64

	// Root is the complete internal physical plan tree.
	Root *PlanNode
	// PlanDigest deterministically identifies Root's modeled physical shape.
	PlanDigest string
	// UsedIndexes contains indexes used anywhere in Root.
	UsedIndexes []IndexRef

	// Confidence is a 0..1 model-quality indicator, not a success probability.
	Confidence float64
	// Warnings describes conditions that reduce confidence without invalidation.
	Warnings []string
	// Unsupported identifies plan features the backend could not model.
	Unsupported []string
}

func finalizePlanEstimate(estimate *QueryPlanEstimate) {
	if estimate == nil || estimate.Root == nil {
		return
	}
	estimate.StartupCost = estimate.Root.StartupCost
	estimate.TotalCost = estimate.Root.TotalCost
	estimate.OutputRows = estimate.Root.OutputRows
	estimate.RowsExamined = estimate.Root.RowsExamined
	estimate.UsedIndexes = append([]IndexRef(nil), estimate.Root.UsedIndexes...)
	digestText := planDigestText(estimate.Root)
	digest := sha256.Sum256([]byte(digestText))
	estimate.PlanDigest = hex.EncodeToString(digest[:8])
}

func planDigestText(node *PlanNode) string {
	if node == nil {
		return ""
	}
	parts := []string{string(node.Operator)}
	if direction, ok := node.Details["scan_direction"].(string); ok {
		parts = append(parts, "scan_direction="+direction)
	}
	if database, ok := node.Details["database"].(string); ok && database != "" {
		parts = append(parts, "database="+database)
	}
	if table, ok := node.Details["table"].(string); ok && table != "" {
		parts = append(parts, "table="+table)
	}
	if alias, ok := node.Details["alias"].(string); ok && alias != "" {
		parts = append(parts, "alias="+alias)
	}
	if partitions, ok := node.Details["partitions"].([]string); ok && len(partitions) > 0 {
		parts = append(parts, "partitions="+strings.Join(partitions, ","))
	}
	for _, index := range node.UsedIndexes {
		key := index.Relation
		if key.Table == "" {
			key.Table = index.Table
		}
		parts = append(parts, key.Encode()+"."+index.Name)
	}
	for _, child := range node.Children {
		parts = append(parts, "("+planDigestText(child)+")")
	}
	return strings.Join(parts, "|")
}

func (p *PlanNode) String() string {
	if p == nil {
		return "<nil>"
	}
	return fmt.Sprintf("%s cost=%.4f rows=%d examined=%d", p.Operator, p.TotalCost, p.OutputRows, p.RowsExamined)
}
