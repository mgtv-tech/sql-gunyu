package optimizer

import (
	"math"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
)

type poorIndexScanSelectivityRule struct {
	minimumTableRows  int64
	minimumOutputRows int64
	minimumFraction   float64
}

func (poorIndexScanSelectivityRule) Name() string              { return "PG.POOR_INDEX_SCAN_SELECTIVITY" }
func (poorIndexScanSelectivityRule) SubRules() []string        { return nil }
func (poorIndexScanSelectivityRule) Requirements() Requirement { return RequiresBoth }
func (rule poorIndexScanSelectivityRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || ctx.Plan == nil || rule.minimumTableRows <= 0 || rule.minimumOutputRows <= 0 || rule.minimumFraction <= 0 || rule.minimumFraction > 1 {
		return nil
	}
	var issues []*analysis.Issue
	walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
		if node.NodeType != "Index Scan" && node.NodeType != "Bitmap Heap Scan" && node.NodeType != "Parallel Index Scan" && node.NodeType != "Parallel Bitmap Heap Scan" {
			return
		}
		if node.PlanRows < rule.minimumOutputRows || !hasPlanCondition(node, "Index Cond") && !hasPlanCondition(node, "Recheck Cond") {
			return
		}
		relation := uniquePlanRelation(ctx.Relations, node)
		if relation == nil || relation.Tuples < float64(rule.minimumTableRows) || math.IsNaN(relation.Tuples) || math.IsInf(relation.Tuples, 0) {
			return
		}
		fraction := float64(node.PlanRows) / relation.Tuples
		if fraction < rule.minimumFraction {
			return
		}
		issues = append(issues, &analysis.Issue{
			Rule: rule.Name(), Source: analysis.IssueSourceCombined,
			Category: "PERFORMANCE", Type: "POOR_INDEX_SCAN_SELECTIVITY",
			Severity: analysis.SeverityWarning, Clause: "PLAN",
			Schema: relation.Schema, Table: relation.Name,
			Description: localize(ctx.Catalog, ctx.Language, poorIndexScanSelectivityDescriptionMessage, map[string]any{
				"Rows": node.PlanRows, "TableRows": int64(relation.Tuples), "Percent": int64(fraction * 100),
			}),
		})
	})
	return issues
}

func hasPlanCondition(node *explain.PlanNode, kind string) bool {
	for _, condition := range node.Conditions {
		if condition.Kind == kind && condition.Expression != "" {
			return true
		}
	}
	return false
}

func uniquePlanRelation(relations []*pgdb.Relation, node *explain.PlanNode) *pgdb.Relation {
	var result *pgdb.Relation
	for _, relation := range relations {
		if relation == nil || (node.RelationOID != 0 && relation.OID != node.RelationOID) ||
			(node.Schema != "" && relation.Schema != node.Schema) || relation.Name != node.Relation {
			continue
		}
		if result != nil {
			return nil
		}
		result = relation
	}
	return result
}
