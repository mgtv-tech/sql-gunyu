package optimizer

import (
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
)

type largeWindowSortRule struct {
	minimumInputRows int64
}

func (largeWindowSortRule) Name() string              { return "PG.LARGE_WINDOW_SORT" }
func (largeWindowSortRule) SubRules() []string        { return nil }
func (largeWindowSortRule) Requirements() Requirement { return RequiresExplain }
func (rule largeWindowSortRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	var issues []*analysis.Issue
	walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
		if node.NodeType != "WindowAgg" {
			return
		}
		sortNode := windowInputSort(node)
		if sortNode == nil || sortNode.PlanRows < rule.minimumInputRows {
			return
		}
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.LARGE_WINDOW_SORT", Source: analysis.IssueSourceExplain,
			Category: "PERFORMANCE", Type: "LARGE_WINDOW_SORT",
			Severity: windowSortSeverity(ctx, sortNode.PlanRows), Clause: "WINDOW", Targets: nativeIssueTarget(sortNode, "WINDOW"),
		}, ctx.Catalog, ctx.Language, largeWindowSortDescriptionMessage, map[string]any{"Rows": sortNode.PlanRows}))
	})
	return issues
}

func windowInputSort(node *explain.PlanNode) *explain.PlanNode {
	if node == nil || len(node.Children) == 0 || node.Children[0] == nil {
		return nil
	}
	child := node.Children[0]
	if child.NodeType == "Sort" || child.NodeType == "Incremental Sort" {
		return child
	}
	return nil
}

type hashJoinBuildSideLargeRule struct {
	minimumRows  int64
	minimumBytes int64
}

func (hashJoinBuildSideLargeRule) Name() string              { return "PG.HASH_JOIN_BUILD_SIDE_LARGE" }
func (hashJoinBuildSideLargeRule) SubRules() []string        { return nil }
func (hashJoinBuildSideLargeRule) Requirements() Requirement { return RequiresExplain }
func (rule hashJoinBuildSideLargeRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	var issues []*analysis.Issue
	walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
		if node.NodeType != "Hash Join" {
			return
		}
		build := hashBuildNode(node)
		if build == nil {
			return
		}
		rows, width := build.PlanRows, build.PlanWidth
		bytes := saturatedProduct(rows, width)
		if rows < rule.minimumRows && bytes < rule.minimumBytes {
			return
		}
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.HASH_JOIN_BUILD_SIDE_LARGE", Source: analysis.IssueSourceExplain,
			Category: "PERFORMANCE", Type: "HASH_JOIN_BUILD_SIDE_LARGE",
			Severity: analysis.SeverityWarning, Clause: "JOIN", Targets: nativeIssueTarget(build, "JOIN"),
			Schema: build.Schema, Table: build.Relation,
		}, ctx.Catalog, ctx.Language, hashJoinBuildSideLargeDescriptionMessage, map[string]any{
			"Rows": rows, "Bytes": bytes,
		}))
	})
	return issues
}

func hashBuildNode(join *explain.PlanNode) *explain.PlanNode {
	if join == nil {
		return nil
	}
	for _, child := range join.Children {
		if child == nil {
			continue
		}
		if child.NodeType == "Hash" {
			if len(child.Children) > 0 && child.Children[0] != nil {
				return child.Children[0]
			}
			return child
		}
	}
	return nil
}

func saturatedProduct(left, right int64) int64 {
	if left <= 0 || right <= 0 {
		return 0
	}
	const maxInt64 = int64(^uint64(0) >> 1)
	if left > maxInt64/right {
		return maxInt64
	}
	return left * right
}
