package optimizer

import (
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser"
)

const defaultDMLAffectedRowsMaximum int64 = 1000

type dmlAffectedRowsExceedsRule struct{ maximumRows int64 }

type dmlAffectedRowsScope struct {
	operation    string
	queryBlockID int
}

func (dmlAffectedRowsExceedsRule) Name() string { return "PG.DML_AFFECTED_ROWS_EXCEEDS" }
func (dmlAffectedRowsExceedsRule) SubRules() []string {
	return []string{"PG.DML_AFFECTED_ROWS_EXCEEDS.REVIEW_TARGET_SCOPE"}
}
func (dmlAffectedRowsExceedsRule) Requirements() Requirement { return RequiresBoth }
func (rule dmlAffectedRowsExceedsRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if rule.maximumRows <= 0 || ctx == nil || ctx.Statement == nil || ctx.Plan == nil || ctx.Plan.Root == nil {
		return nil
	}
	var issues []*analysis.Issue
	for _, scope := range dmlAffectedRowsScopes(ctx.Statement) {
		target, binding := dmlAffectedRowsTarget(ctx, scope.queryBlockID)
		if target == nil || binding == nil {
			continue
		}
		modifyTable := dmlAffectedRowsModifyTable(ctx.Plan.Root, scope.operation, target, binding)
		rows, ok := dmlModifyTableInputRows(modifyTable)
		if !ok || rows <= rule.maximumRows {
			continue
		}
		issues = append(issues, &analysis.Issue{
			Rule: "PG.DML_AFFECTED_ROWS_EXCEEDS", Source: analysis.IssueSourceCombined,
			Category: "SAFETY", Type: "DML_AFFECTED_ROWS_EXCEEDS", Severity: analysis.SeverityCritical,
			Clause: scope.operation, Schema: target.Schema, Table: target.Name,
			Location: analysisLocation(binding.Reference.Location),
			Description: localize(ctx.Catalog, ctx.Language, dmlAffectedRowsExceedsDescriptionMessage, map[string]any{
				"Operation": scope.operation, "Rows": rows, "Maximum": rule.maximumRows,
			}),
			Suggestions: []*analysis.Suggestion{{
				ID: "PG.DML_AFFECTED_ROWS_EXCEEDS.REVIEW_TARGET_SCOPE", Type: analysis.SuggestionConfiguration,
				Summary: localize(ctx.Catalog, ctx.Language, dmlAffectedRowsExceedsSummaryMessage, nil),
				Reason:  localize(ctx.Catalog, ctx.Language, dmlAffectedRowsExceedsReasonMessage, nil),
			}},
		})
	}
	return issues
}

func dmlAffectedRowsScopes(statement *parser.Statement) []dmlAffectedRowsScope {
	if statement == nil {
		return nil
	}
	scopes := make([]dmlAffectedRowsScope, 0, len(statement.DMLScopes))
	for _, scope := range statement.DMLScopes {
		if scope.HasAdditionalSource {
			continue
		}
		operation := ""
		switch scope.Kind {
		case parser.StatementUpdate:
			operation = "UPDATE"
		case parser.StatementDelete:
			operation = "DELETE"
		}
		if operation != "" {
			scopes = append(scopes, dmlAffectedRowsScope{operation: operation, queryBlockID: scope.QueryBlockID})
		}
	}
	return scopes
}

func dmlAffectedRowsTarget(ctx *AnalyzeContext, queryBlockID int) (*pgdb.Relation, *parser.RelationBinding) {
	if ctx == nil || ctx.Statement == nil || ctx.Bound == nil || ctx.Bound.Statement != ctx.Statement {
		return nil, nil
	}
	var binding *parser.RelationBinding
	for index := range ctx.Bound.Relations {
		candidate := &ctx.Bound.Relations[index]
		if candidate.IsCTE || candidate.OID == 0 || candidate.Reference.QueryBlockID != queryBlockID {
			continue
		}
		if !candidate.Reference.WriteTarget {
			// A readable relation in this DML block is multi-source evidence.
			return nil, nil
		}
		if binding != nil {
			return nil, nil
		}
		binding = candidate
	}
	if binding == nil {
		return nil, nil
	}
	var target *pgdb.Relation
	for _, relation := range ctx.Relations {
		if relation == nil || relation.OID != binding.OID {
			continue
		}
		if target != nil {
			return nil, nil
		}
		target = relation
	}
	return target, binding
}

func dmlAffectedRowsModifyTable(root *explain.PlanNode, operation string, target *pgdb.Relation, binding *parser.RelationBinding) *explain.PlanNode {
	var result *explain.PlanNode
	ambiguous := false
	walkPlan(root, func(node *explain.PlanNode) {
		if !dmlModifyTableMatches(node, operation, target, binding) {
			return
		}
		if result != nil {
			ambiguous = true
			return
		}
		result = node
	})
	if ambiguous {
		return nil
	}
	return result
}

func dmlModifyTableMatches(node *explain.PlanNode, operation string, target *pgdb.Relation, binding *parser.RelationBinding) bool {
	if node == nil || target == nil || binding == nil || node.NodeType != "ModifyTable" || !strings.EqualFold(node.Operation, operation) {
		return false
	}
	if node.RelationOID != 0 {
		if node.RelationOID != target.OID || (node.Relation != "" && node.Relation != target.Name) || (node.Schema != "" && node.Schema != target.Schema) {
			return false
		}
	} else if node.Relation != target.Name || node.Schema != target.Schema {
		return false
	}
	if node.Alias != "" {
		expected := binding.Reference.Alias.Value
		if expected == "" {
			expected = binding.Reference.Name.Value
		}
		if node.Alias != expected {
			return false
		}
	}
	return true
}

func dmlModifyTableInputRows(node *explain.PlanNode) (int64, bool) {
	if node == nil || node.NodeType != "ModifyTable" {
		return 0, false
	}
	var input *explain.PlanNode
	for _, child := range node.Children {
		if child == nil {
			return 0, false
		}
		relationship := strings.ToLower(strings.TrimSpace(child.ParentRelationship))
		if relationship == "initplan" || relationship == "subplan" {
			continue
		}
		if relationship != "outer" {
			return 0, false
		}
		if input != nil {
			// Multiple write inputs do not prove a distinct affected-target estimate.
			return 0, false
		}
		input = child
	}
	if input == nil || input.PlanRows <= 0 {
		return 0, false
	}
	// A partition Append already contains the planner's combined input estimate;
	// recursively summing its scans would double count the same candidate rows.
	return input.PlanRows, true
}
