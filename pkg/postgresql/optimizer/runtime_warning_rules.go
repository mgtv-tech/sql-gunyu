package optimizer

import (
	"encoding/json"
	"math"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
)

const (
	runtimeWarningRemovedRows     = 1000
	runtimeWarningRemovedFraction = 0.5
	runtimeWarningCTELoops        = 10
	runtimeWarningCTERows         = 1000
	runtimeWarningPartitionFanout = 32
	runtimeWarningGatherRows      = 10000
	runtimeWarningTempBlocks      = 1024
	runtimeWarningBufferAccess    = 10000
	runtimeWarningBufferPerRow    = 100
	runtimeWarningTriggerTimeMS   = 1000
	runtimeWarningTriggerCalls    = 10000
)

func extraRuntimeWarningRules() []Rule {
	return []Rule{
		NewRowsRemovedByFilterRule(),
		NewJoinFilterDiscardsManyRule(),
		NewCTEScanHighLoopsRule(),
		partitionFanoutRule{minimumChildren: runtimeWarningPartitionFanout},
		NewGatherSingleNodeBottleneckRule(),
		NewHighTempIORule(),
		NewHighSharedBufferReadsRule(),
		NewTriggerExecutionOverheadRule(),
	}
}

func extraRuntimeIssue(ctx *AnalyzeContext, name string, node *explain.PlanNode, data map[string]any) *analysis.Issue {
	messages := extraRuntimeMessages[strings.TrimPrefix(name, "PG.")]
	schema, table := "", ""
	path := ""
	if node != nil {
		schema, table, path = node.Schema, node.Relation, node.Path
	}
	return &analysis.Issue{
		Rule: name, Source: analysis.IssueSourceExplain, Category: "PERFORMANCE",
		Type: strings.TrimPrefix(name, "PG."), Severity: analysis.SeverityWarning, Clause: "PLAN:" + path,
		Schema: schema, Table: table,
		Description: localize(ctx.Catalog, ctx.Language, messages[0], data),
		Suggestions: []*analysis.Suggestion{{
			ID: name + ".REVIEW", Type: analysis.SuggestionConfiguration,
			Summary: localize(ctx.Catalog, ctx.Language, messages[1], data),
			Reason:  localize(ctx.Catalog, ctx.Language, messages[2], data),
		}},
	}
}

func NewRowsRemovedByFilterRule() Rule {
	return runtimeWarningRule{"PG.ROWS_REMOVED_BY_FILTER", rowsRemovedByFilterWarning}
}

func NewJoinFilterDiscardsManyRule() Rule {
	return runtimeWarningRule{"PG.JOIN_FILTER_DISCARDS_MANY", joinFilterDiscardsManyWarning}
}

func NewCTEScanHighLoopsRule() Rule {
	return runtimeWarningRule{"PG.CTE_SCAN_HIGH_LOOPS", cteScanHighLoopsWarning}
}

func NewGatherSingleNodeBottleneckRule() Rule {
	return runtimeWarningRule{"PG.GATHER_SINGLE_NODE_BOTTLENECK", gatherSingleNodeBottleneckWarning}
}

func NewHighTempIORule() Rule {
	return runtimeWarningRule{"PG.HIGH_TEMP_IO", highTempIOWarning}
}

func NewHighSharedBufferReadsRule() Rule {
	return runtimeWarningRule{"PG.HIGH_SHARED_BUFFER_READS", highSharedBufferReadsWarning}
}

type runtimeWarningRule struct {
	name    string
	collect func(*AnalyzeContext, *explain.PlanNode, explain.RuntimeStats, runtimePlanContext) *analysis.Issue
}

func (rule runtimeWarningRule) Name() string         { return rule.name }
func (runtimeWarningRule) SubRules() []string        { return nil }
func (runtimeWarningRule) Requirements() Requirement { return RequiresExplain }
func (rule runtimeWarningRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || ctx.Plan == nil || ctx.Plan.Root == nil {
		return nil
	}
	var issues []*analysis.Issue
	walkRuntimePlan(ctx.Plan.Root, runtimePlanContext{}, func(node *explain.PlanNode, stats explain.RuntimeStats, planContext runtimePlanContext) {
		if issue := rule.collect(ctx, node, stats, planContext); issue != nil {
			issues = append(issues, issue)
		}
	})
	return issues
}

func rowsRemovedByFilterWarning(ctx *AnalyzeContext, node *explain.PlanNode, stats explain.RuntimeStats, _ runtimePlanContext) *analysis.Issue {
	switch node.NodeType {
	case "Seq Scan", "Parallel Seq Scan", "Foreign Scan", "Function Scan", "Table Function Scan":
	default:
		return nil
	}
	if !stats.Executed() || !stats.RowsRemovedByFilter.Valid || !stats.ActualRows.Valid {
		return nil
	}
	removed, ok := runtimeTotal(stats.RowsRemovedByFilter.Value, stats.ActualLoops.Value)
	examined := stats.ActualRows.Value + stats.RowsRemovedByFilter.Value
	if !ok || removed < runtimeWarningRemovedRows || !finiteRuntime(examined) || examined <= 0 || stats.RowsRemovedByFilter.Value/examined < runtimeWarningRemovedFraction {
		return nil
	}
	if stats.PlanRows.Valid && stats.PlanRows.Value < 1000 && stats.ActualRows.Value < 1000 {
		return nil
	}
	return extraRuntimeIssue(ctx, "PG.ROWS_REMOVED_BY_FILTER", node, map[string]any{
		"Node": node.NodeType, "Path": node.Path, "Removed": removed, "Loops": stats.ActualLoops.Value,
	})
}

func joinFilterDiscardsManyWarning(ctx *AnalyzeContext, node *explain.PlanNode, stats explain.RuntimeStats, _ runtimePlanContext) *analysis.Issue {
	if !stats.Executed() || !stats.RowsRemovedByJoinFilter.Valid {
		return nil
	}
	hasJoinFilter := false
	for _, condition := range node.Conditions {
		if condition.Kind == "Join Filter" {
			hasJoinFilter = true
			break
		}
	}
	if !hasJoinFilter {
		return nil
	}
	removed, ok := runtimeTotal(stats.RowsRemovedByJoinFilter.Value, stats.ActualLoops.Value)
	if !ok || removed < runtimeWarningRemovedRows {
		return nil
	}
	return extraRuntimeIssue(ctx, "PG.JOIN_FILTER_DISCARDS_MANY", node, map[string]any{
		"Node": node.NodeType, "Path": node.Path, "Removed": removed, "Loops": stats.ActualLoops.Value,
	})
}

func cteScanHighLoopsWarning(ctx *AnalyzeContext, node *explain.PlanNode, stats explain.RuntimeStats, _ runtimePlanContext) *analysis.Issue {
	if node.NodeType != "CTE Scan" && node.NodeType != "Materialize" {
		return nil
	}
	if !stats.Executed() || stats.ActualLoops.Value < runtimeWarningCTELoops || !stats.ActualRows.Valid || stats.ActualRows.Value < runtimeWarningCTERows {
		return nil
	}
	return extraRuntimeIssue(ctx, "PG.CTE_SCAN_HIGH_LOOPS", node, map[string]any{
		"Node": node.NodeType, "Path": node.Path, "Loops": stats.ActualLoops.Value, "Rows": stats.ActualRows.Value,
	})
}

func gatherSingleNodeBottleneckWarning(ctx *AnalyzeContext, node *explain.PlanNode, stats explain.RuntimeStats, _ runtimePlanContext) *analysis.Issue {
	if node.NodeType != "Gather" && node.NodeType != "Gather Merge" {
		return nil
	}
	if !stats.Executed() {
		return nil
	}
	for _, child := range node.Children {
		if child == nil {
			continue
		}
		switch child.NodeType {
		case "Sort", "Incremental Sort", "Aggregate", "Group":
		default:
			continue
		}
		childStats := child.Runtime()
		rows := child.PlanRows
		if childStats.ActualRows.Valid {
			rows = int64(childStats.ActualRows.Value)
		}
		if rows < runtimeWarningGatherRows {
			continue
		}
		return extraRuntimeIssue(ctx, "PG.GATHER_SINGLE_NODE_BOTTLENECK", child, map[string]any{
			"Node": child.NodeType, "Path": child.Path, "Rows": rows,
		})
	}
	return nil
}

func highTempIOWarning(ctx *AnalyzeContext, node *explain.PlanNode, stats explain.RuntimeStats, _ runtimePlanContext) *analysis.Issue {
	if !stats.Executed() {
		return nil
	}
	var blocks uint64
	if stats.TempReadBlocks.Valid {
		blocks += stats.TempReadBlocks.Value
	}
	if stats.TempWrittenBlocks.Valid {
		blocks += stats.TempWrittenBlocks.Value
	}
	if blocks < runtimeWarningTempBlocks {
		return nil
	}
	switch node.NodeType {
	case "Sort", "Hash", "Aggregate", "Materialize", "WindowAgg":
	default:
		return nil
	}
	return extraRuntimeIssue(ctx, "PG.HIGH_TEMP_IO", node, map[string]any{
		"Node": node.NodeType, "Path": node.Path, "Blocks": blocks,
	})
}

func highSharedBufferReadsWarning(ctx *AnalyzeContext, node *explain.PlanNode, stats explain.RuntimeStats, _ runtimePlanContext) *analysis.Issue {
	if !stats.Executed() || !stats.ActualRows.Valid {
		return nil
	}
	var access uint64
	for _, field := range []explain.NativeValue[uint64]{stats.SharedHitBlocks, stats.SharedReadBlocks, stats.LocalHitBlocks, stats.LocalReadBlocks} {
		if field.Valid {
			access += field.Value
		}
	}
	if access < runtimeWarningBufferAccess {
		return nil
	}
	rows := math.Max(stats.ActualRows.Value, 1)
	if float64(access)/rows < runtimeWarningBufferPerRow {
		return nil
	}
	return extraRuntimeIssue(ctx, "PG.HIGH_SHARED_BUFFER_READS", node, map[string]any{
		"Node": node.NodeType, "Path": node.Path, "Blocks": access, "Rows": stats.ActualRows.Value,
	})
}

type partitionFanoutRule struct{ minimumChildren int }

func (partitionFanoutRule) Name() string              { return "PG.PARTITION_FANOUT" }
func (partitionFanoutRule) SubRules() []string        { return nil }
func (partitionFanoutRule) Requirements() Requirement { return RequiresExplain }
func (rule partitionFanoutRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if rule.minimumChildren <= 0 || ctx == nil || ctx.Plan == nil || ctx.Plan.Root == nil {
		return nil
	}
	var issues []*analysis.Issue
	walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
		if node.NodeType != "Append" && node.NodeType != "MergeAppend" {
			return
		}
		children := 0
		for _, child := range node.Children {
			if child != nil && child.ParentRelationship != "InitPlan" && child.ParentRelationship != "SubPlan" {
				children++
			}
		}
		if children < rule.minimumChildren {
			return
		}
		issues = append(issues, extraRuntimeIssue(ctx, "PG.PARTITION_FANOUT", node, map[string]any{
			"Node": node.NodeType, "Path": node.Path, "Children": children,
		}))
	})
	return issues
}

type triggerExecutionOverheadRule struct{}

func NewTriggerExecutionOverheadRule() Rule { return triggerExecutionOverheadRule{} }

func (triggerExecutionOverheadRule) Name() string              { return "PG.TRIGGER_EXECUTION_OVERHEAD" }
func (triggerExecutionOverheadRule) SubRules() []string        { return nil }
func (triggerExecutionOverheadRule) Requirements() Requirement { return RequiresExplain }
func (triggerExecutionOverheadRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || ctx.Plan == nil {
		return nil
	}
	var documents []struct {
		Triggers []struct {
			Name     string  `json:"Trigger Name"`
			Time     float64 `json:"Time"`
			Calls    float64 `json:"Calls"`
			Relation string  `json:"Relation"`
		} `json:"Triggers"`
	}
	if json.Unmarshal(ctx.Plan.RawJSON, &documents) != nil || len(documents) == 0 {
		return nil
	}
	var issues []*analysis.Issue
	for _, trigger := range documents[0].Triggers {
		if trigger.Time < runtimeWarningTriggerTimeMS && trigger.Calls < runtimeWarningTriggerCalls {
			continue
		}
		issues = append(issues, extraRuntimeIssue(ctx, "PG.TRIGGER_EXECUTION_OVERHEAD", ctx.Plan.Root, map[string]any{
			"Node": trigger.Name, "Path": "triggers", "TimeMS": trigger.Time, "Calls": trigger.Calls,
		}))
	}
	return issues
}
