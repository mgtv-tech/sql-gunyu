package optimizer

import (
	"math"
	"strings"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
)

const (
	runtimeMinimumRemovedRows      = 1000
	runtimeMinimumFilterFraction   = 0.9
	runtimeMinimumCardinalityRatio = 10
	runtimeMinimumCardinalityGap   = 1000
	runtimeMinimumScanLoops        = 10
	runtimeMinimumScanRowsPerLoop  = 1000
	runtimeMinimumSubplanLoops     = 100
	runtimeMinimumSubplanTimeMS    = 1000
)

type runtimePlanContext struct {
	partialConsumption bool
	nestedLoopInner    bool
}

type runtimePlanRule struct {
	name    string
	message *goi18n.Message
	matches func(*explain.PlanNode, explain.RuntimeStats, runtimePlanContext) bool
}

func (rule runtimePlanRule) Name() string         { return rule.name }
func (runtimePlanRule) SubRules() []string        { return nil }
func (runtimePlanRule) Requirements() Requirement { return RequiresExplain }
func (rule runtimePlanRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || ctx.Plan == nil {
		return nil
	}
	var issues []*analysis.Issue
	walkRuntimePlan(ctx.Plan.Root, runtimePlanContext{}, func(node *explain.PlanNode, stats explain.RuntimeStats, planContext runtimePlanContext) {
		if !stats.Executed() || !rule.matches(node, stats, planContext) {
			return
		}
		removed, _ := runtimeTotal(stats.RowsRemovedByFilter.Value, stats.ActualLoops.Value)
		rechecked, _ := runtimeTotal(stats.RowsRemovedByIndexRecheck.Value, stats.ActualLoops.Value)
		duration, _ := runtimeTotal(stats.ActualTotalTime.Value, stats.ActualLoops.Value)
		issues = append(issues, describe(&analysis.Issue{
			Rule: rule.name, Source: analysis.IssueSourceExplain, Category: "PERFORMANCE",
			Type: strings.TrimPrefix(rule.name, "PG."), Severity: runtimeIssueSeverity(ctx, rule.name, node, stats), Clause: "PLAN:" + node.Path,
			Schema: node.Schema, Table: node.Relation, Targets: nativeIssueTarget(node, "PLAN:"+node.Path),
		}, ctx.Catalog, ctx.Language, rule.message, map[string]any{
			"Node": node.NodeType, "Path": node.Path, "Loops": stats.ActualLoops.Value,
			"Rows": stats.ActualRows.Value, "EstimatedRows": stats.PlanRows.Value,
			"Removed": removed, "Rechecked": rechecked, "TimeMS": duration,
		}))
	})
	return issues
}

// NewInefficientIndexFilterRule reports index scans discarding at least 90% of
// observed rows and at least 1,000 rows across loops. This proves residual-filter
// work, not poor table-relative index selectivity, which requires catalog data.
func NewInefficientIndexFilterRule() Rule {
	return runtimePlanRule{"PG.INEFFICIENT_INDEX_FILTER", inefficientIndexFilterRuntimeMessage, inefficientIndexFilter}
}

func inefficientIndexFilter(node *explain.PlanNode, stats explain.RuntimeStats, _ runtimePlanContext) bool {
	switch node.NodeType {
	case "Index Scan", "Index Only Scan", "Parallel Index Scan", "Parallel Index Only Scan":
	default:
		return false
	}
	if !stats.ActualRows.Valid || !stats.RowsRemovedByFilter.Valid {
		return false
	}
	removed := stats.RowsRemovedByFilter.Value
	total, valid := runtimeTotal(removed, stats.ActualLoops.Value)
	examined := stats.ActualRows.Value + removed
	return valid && total >= runtimeMinimumRemovedRows && finiteRuntime(examined) && examined > 0 && removed/examined >= runtimeMinimumFilterFraction
}

// NewLossyBitmapRecheckRule reports bitmap heap scans with positive lossy blocks
// and at least 1,000 rows removed by index recheck across execution loops.
func NewLossyBitmapRecheckRule() Rule {
	return runtimePlanRule{"PG.LOSSY_BITMAP_RECHECK", lossyBitmapRecheckRuntimeMessage, lossyBitmapRecheck}
}

func lossyBitmapRecheck(node *explain.PlanNode, stats explain.RuntimeStats, _ runtimePlanContext) bool {
	if node.NodeType != "Bitmap Heap Scan" && node.NodeType != "Parallel Bitmap Heap Scan" {
		return false
	}
	if !stats.LossyHeapBlocks.Valid || stats.LossyHeapBlocks.Value == 0 || !stats.RowsRemovedByIndexRecheck.Valid {
		return false
	}
	total, valid := runtimeTotal(stats.RowsRemovedByIndexRecheck.Value, stats.ActualLoops.Value)
	return valid && total >= runtimeMinimumRemovedRows
}

// NewSortDiskSpillRule reports executed Sort nodes with an external sort method
// or positive disk sort space. Inclusive temp I/O alone is not spill evidence.
// Worker-only and Incremental Sort group statistics are deliberately excluded.
func NewSortDiskSpillRule() Rule {
	return runtimePlanRule{"PG.SORT_DISK_SPILL", sortDiskSpillRuntimeMessage, sortDiskSpill}
}

func sortDiskSpill(node *explain.PlanNode, stats explain.RuntimeStats, _ runtimePlanContext) bool {
	if node.NodeType != "Sort" {
		return false
	}
	external := stats.SortMethod.Valid && (stats.SortMethod.Value == "external merge" || stats.SortMethod.Value == "external sort")
	disk := stats.SortSpaceType.Valid && stats.SortSpaceType.Value == "Disk" && stats.SortSpaceUsed.Valid && stats.SortSpaceUsed.Value > 0
	return external || disk
}

// NewHashBatchSpillRule reports executed Hash nodes with more than one runtime
// batch, or hashed/mixed Aggregate nodes with multiple HashAgg batches or
// positive Disk Usage. Original Hash Batches and inclusive temp I/O are ignored.
func NewHashBatchSpillRule() Rule {
	return runtimePlanRule{"PG.HASH_BATCH_SPILL", hashBatchSpillRuntimeMessage, hashBatchSpill}
}

func hashBatchSpill(node *explain.PlanNode, stats explain.RuntimeStats, _ runtimePlanContext) bool {
	if node.NodeType == "Hash" {
		return stats.HashBatches.Valid && stats.HashBatches.Value > 1
	}
	if node.NodeType != "Aggregate" || !stats.Strategy.Valid || (stats.Strategy.Value != "Hashed" && stats.Strategy.Value != "Mixed") {
		return false
	}
	return (stats.HashAggBatches.Valid && stats.HashAggBatches.Value > 1) || (stats.DiskUsage.Valid && stats.DiskUsage.Value > 0)
}

// NewCardinalityMisestimateRule compares estimated and actual rows per loop,
// requiring at least a 10x ratio and a 1,000-row absolute gap. A denominator
// floor of one avoids overstating ratios for zero or rounded row averages.
// Known early-stop contexts, subplans, and non-tuple bitmap nodes are excluded.
func NewCardinalityMisestimateRule() Rule {
	return runtimePlanRule{"PG.CARDINALITY_MISESTIMATE", cardinalityMisestimateRuntimeMessage, cardinalityMisestimate}
}

func cardinalityMisestimate(node *explain.PlanNode, stats explain.RuntimeStats, planContext runtimePlanContext) bool {
	if planContext.partialConsumption || !node.Known || !stats.PlanRows.Valid || !stats.ActualRows.Valid {
		return false
	}
	switch node.NodeType {
	case "Limit", "Bitmap Index Scan", "BitmapAnd", "BitmapOr", "ModifyTable":
		return false
	}
	large := math.Max(stats.PlanRows.Value, stats.ActualRows.Value)
	small := math.Min(stats.PlanRows.Value, stats.ActualRows.Value)
	return large-small >= runtimeMinimumCardinalityGap && large/math.Max(small, 1) >= runtimeMinimumCardinalityRatio
}

// NewNestedLoopRepeatedScanRule reports scans beneath a Nested Loop inner branch
// with at least 10 actual loops and at least 1,000 observed rows examined per
// loop. Materialize/Memoize loop counts are never assigned to their children.
func NewNestedLoopRepeatedScanRule() Rule {
	return runtimePlanRule{"PG.NESTED_LOOP_REPEATED_SCAN", nestedLoopRepeatedScanRuntimeMessage, nestedLoopRepeatedScan}
}

func nestedLoopRepeatedScan(node *explain.PlanNode, stats explain.RuntimeStats, planContext runtimePlanContext) bool {
	if !planContext.nestedLoopInner || stats.ActualLoops.Value < runtimeMinimumScanLoops || !stats.ActualRows.Valid {
		return false
	}
	switch node.NodeType {
	case "Seq Scan", "Parallel Seq Scan", "Index Scan", "Index Only Scan", "Parallel Index Scan", "Parallel Index Only Scan", "Bitmap Heap Scan", "Parallel Bitmap Heap Scan":
	default:
		return false
	}
	examined := stats.ActualRows.Value
	for _, field := range []explain.NativeValue[float64]{stats.RowsRemovedByFilter, stats.RowsRemovedByIndexRecheck} {
		if field.Present && !field.Valid {
			return false
		}
		if field.Valid {
			examined += field.Value
		}
	}
	_, valid := runtimeTotal(examined, stats.ActualLoops.Value)
	return valid && examined >= runtimeMinimumScanRowsPerLoop
}

// NewSubplanHighLoopsRule reports SubPlan/InitPlan roots with at least 100 actual
// loops and at least 1,000 ms cumulative node time (per-loop time times loops).
// Timing-disabled plans are skipped. Repetition does not establish correlation,
// and cumulative inclusive node time is not whole-query wall-clock duration.
func NewSubplanHighLoopsRule() Rule {
	return runtimePlanRule{"PG.SUBPLAN_HIGH_LOOPS", subplanHighLoopsRuntimeMessage, subplanHighLoops}
}

func subplanHighLoops(node *explain.PlanNode, stats explain.RuntimeStats, _ runtimePlanContext) bool {
	if node.ParentRelationship != "SubPlan" && node.ParentRelationship != "InitPlan" {
		return false
	}
	if stats.ActualLoops.Value < runtimeMinimumSubplanLoops || !stats.ActualTotalTime.Valid {
		return false
	}
	total, valid := runtimeTotal(stats.ActualTotalTime.Value, stats.ActualLoops.Value)
	return valid && total >= runtimeMinimumSubplanTimeMS
}

func finiteRuntime(value float64) bool {
	return value >= 0 && !math.IsNaN(value) && !math.IsInf(value, 0)
}

func runtimeTotal(perLoop float64, loops uint64) (float64, bool) {
	total := perLoop * float64(loops)
	if !finiteRuntime(total) {
		return 0, false
	}
	return total, true
}

func walkRuntimePlan(node *explain.PlanNode, planContext runtimePlanContext, visit func(*explain.PlanNode, explain.RuntimeStats, runtimePlanContext)) {
	if node == nil {
		return
	}
	stats := node.Runtime()
	if node.ParentRelationship == "SubPlan" || node.ParentRelationship == "InitPlan" {
		// EXPLAIN alone does not identify EXISTS or other short-circuit consumers.
		planContext.partialConsumption = true
		planContext.nestedLoopInner = false
	}
	visit(node, stats, planContext)
	childContext := planContext
	if node.NodeType == "Limit" || node.NodeType == "Merge Join" || node.JoinType == "Semi" || node.JoinType == "Anti" || (stats.InnerUnique.Valid && stats.InnerUnique.Value) || (stats.InnerUnique.Present && !stats.InnerUnique.Valid) || !node.Known {
		childContext.partialConsumption = true
	}
	// An empty hash build can stop the outer input before it is exhausted.
	// A zero-output hash join is conservatively excluded even when the build
	// statistics needed to distinguish that case are missing.
	if node.NodeType == "Hash Join" && (!stats.ActualRows.Valid || stats.ActualRows.Value == 0) {
		childContext.partialConsumption = true
	}
	for _, child := range node.Children {
		if child == nil {
			continue
		}
		next := childContext
		if node.NodeType == "Nested Loop" && child.ParentRelationship == "Inner" {
			next.nestedLoopInner = true
		}
		walkRuntimePlan(child, next, visit)
	}
}
