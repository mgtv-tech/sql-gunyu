package optimizer

import (
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
)

type largeAggregationRule struct{ minimumInputRows int64 }

func (largeAggregationRule) Name() string              { return "PG.LARGE_AGGREGATION" }
func (largeAggregationRule) SubRules() []string        { return nil }
func (largeAggregationRule) Requirements() Requirement { return RequiresExplain }
func (rule largeAggregationRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
		if node.NodeType != "Aggregate" && node.NodeType != "Group" {
			return
		}
		inputRows := maximumChildRows(node)
		if inputRows < rule.minimumInputRows {
			return
		}
		issues = append(issues, &analysis.Issue{
			Rule: "PG.LARGE_AGGREGATION", Source: analysis.IssueSourceExplain, Category: "PERFORMANCE",
			Type: "LARGE_AGGREGATION", Severity: analysis.SeverityWarning, Clause: "PLAN",
			Description: localize(ctx.Catalog, ctx.Language, largeAggregationDescriptionMessage, map[string]any{"Rows": inputRows}),
		})
	})
	return issues
}

func maximumChildRows(node *explain.PlanNode) int64 {
	if node == nil {
		return 0
	}
	maximum := int64(0)
	for _, child := range node.Children {
		if child != nil && child.PlanRows > maximum {
			maximum = child.PlanRows
		}
	}
	return maximum
}

type largeMaterializationRule struct{ minimumRows int64 }

func (largeMaterializationRule) Name() string              { return "PG.LARGE_MATERIALIZATION" }
func (largeMaterializationRule) SubRules() []string        { return nil }
func (largeMaterializationRule) Requirements() Requirement { return RequiresExplain }
func (rule largeMaterializationRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
		if node.NodeType != "Materialize" || node.PlanRows < rule.minimumRows {
			return
		}
		issues = append(issues, &analysis.Issue{
			Rule: "PG.LARGE_MATERIALIZATION", Source: analysis.IssueSourceExplain, Category: "PERFORMANCE",
			Type: "LARGE_MATERIALIZATION", Severity: analysis.SeverityWarning, Clause: "PLAN",
			Description: localize(ctx.Catalog, ctx.Language, largeMaterializationDescriptionMessage, map[string]any{"Rows": node.PlanRows}),
		})
	})
	return issues
}

type highCostSubplanRule struct{ minimumCost float64 }

func (highCostSubplanRule) Name() string              { return "PG.HIGH_COST_SUBPLAN" }
func (highCostSubplanRule) SubRules() []string        { return nil }
func (highCostSubplanRule) Requirements() Requirement { return RequiresExplain }
func (rule highCostSubplanRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
		if (node.ParentRelationship != "SubPlan" && node.ParentRelationship != "InitPlan") || node.TotalCost <= rule.minimumCost {
			return
		}
		issues = append(issues, &analysis.Issue{
			Rule: "PG.HIGH_COST_SUBPLAN", Source: analysis.IssueSourceExplain, Category: "PERFORMANCE",
			Type: "HIGH_COST_SUBPLAN", Severity: analysis.SeverityWarning, Clause: "PLAN",
			Schema: node.Schema, Table: node.Relation,
			Description: localize(ctx.Catalog, ctx.Language, highCostSubplanDescriptionMessage, map[string]any{"Cost": node.TotalCost}),
		})
	})
	return issues
}

type largeCTEScanRule struct{ minimumRows int64 }

func (largeCTEScanRule) Name() string              { return "PG.LARGE_CTE_SCAN" }
func (largeCTEScanRule) SubRules() []string        { return nil }
func (largeCTEScanRule) Requirements() Requirement { return RequiresExplain }
func (rule largeCTEScanRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
		if node.NodeType != "CTE Scan" || node.PlanRows < rule.minimumRows {
			return
		}
		issues = append(issues, &analysis.Issue{
			Rule: "PG.LARGE_CTE_SCAN", Source: analysis.IssueSourceExplain, Category: "PERFORMANCE",
			Type: "LARGE_CTE_SCAN", Severity: analysis.SeverityWarning, Clause: "PLAN",
			Description: localize(ctx.Catalog, ctx.Language, largeCTEScanDescriptionMessage, map[string]any{"Rows": node.PlanRows}),
		})
	})
	return issues
}
