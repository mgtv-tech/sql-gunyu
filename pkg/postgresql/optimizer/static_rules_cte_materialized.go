package optimizer

import (
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

type cteMaterializedSingleRefRule struct{}

func (cteMaterializedSingleRefRule) Name() string { return "PG.CTE_MATERIALIZED_SINGLE_REF" }
func (cteMaterializedSingleRefRule) SubRules() []string {
	return []string{"PG.CTE_MATERIALIZED_SINGLE_REF.REVIEW"}
}
func (cteMaterializedSingleRefRule) Requirements() Requirement { return RequiresAST }
func (cteMaterializedSingleRefRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || ctx.Statement == nil {
		return nil
	}
	parents := make(map[int]int, len(ctx.Statement.QueryBlocks))
	for _, block := range ctx.Statement.QueryBlocks {
		parents[block.ID] = block.ParentID
	}
	counts := make([]int, len(ctx.Statement.CTEDefinitions))
	selfReferences := make([]bool, len(counts))
	for relationIndex, definitionIndex := range parser.ResolveCTEReferences(ctx.Statement) {
		if definitionIndex < 0 {
			continue
		}
		definition := ctx.Statement.CTEDefinitions[definitionIndex]
		relation := ctx.Statement.Relations[relationIndex]
		counts[definitionIndex]++
		if auditBlockWithin(parents, relation.QueryBlockID, definition.DefinitionQueryBlockID) {
			selfReferences[definitionIndex] = true
		}
	}
	var issues []*analysis.Issue
	for index, definition := range ctx.Statement.CTEDefinitions {
		if definition.Kind != parser.StatementSelect || definition.Materialization != "MATERIALIZED" || selfReferences[index] || counts[index] != 1 {
			continue
		}
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.CTE_MATERIALIZED_SINGLE_REF", Source: analysis.IssueSourceAST,
			Category: "PERFORMANCE", Type: "CTE_MATERIALIZED_SINGLE_REF",
			Severity: analysis.SeverityInfo, Clause: "WITH",
			Location: analysisLocation(definition.Location),

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				"PG.CTE_MATERIALIZED_SINGLE_REF.REVIEW", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
				cteMaterializedSingleRefSummaryMessage, nil, cteMaterializedSingleRefReasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, cteMaterializedSingleRefDescriptionMessage, nil))
	}
	return issues
}

func auditBlockWithin(parents map[int]int, block, ancestor int) bool {
	if ancestor < 0 {
		return false
	}
	for remaining := len(parents) + 1; block >= 0 && remaining > 0; remaining-- {
		if block == ancestor {
			return true
		}
		parent, exists := parents[block]
		if !exists {
			return false
		}
		block = parent
	}
	return false
}
