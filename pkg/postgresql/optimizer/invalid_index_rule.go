package optimizer

import (
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser"
)

type invalidIndexRule struct{}

func (invalidIndexRule) Name() string              { return "PG.INVALID_INDEX" }
func (invalidIndexRule) SubRules() []string        { return []string{"PG.INVALID_INDEX.REVIEW"} }
func (invalidIndexRule) Requirements() Requirement { return RequiresAST }
func (invalidIndexRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || len(ctx.Relations) == 0 {
		return nil
	}
	issues := make([]*analysis.Issue, 0)
	var location parser.Location
	if ctx.Statement != nil {
		location = ctx.Statement.Location
	}
	for _, relation := range ctx.Relations {
		if relation == nil {
			continue
		}
		for _, index := range relation.Indexes {
			if index.Valid {
				continue
			}
			issues = append(issues, &analysis.Issue{
				Rule: "PG.INVALID_INDEX", Source: analysis.IssueSourceCombined, Category: "SAFETY",
				Type: "INVALID_INDEX", Severity: analysis.SeverityCritical, Clause: "INDEX",
				Schema: relation.Schema, Table: relation.Name, Column: index.Name,
				Location:    analysisLocation(location),
				Description: localize(ctx.Catalog, ctx.Language, invalidIndexDescriptionMessage, map[string]any{"Index": quotePGIdentifier(index.Name), "Table": quotePGIdentifier(relation.Name)}),
				Suggestions: []*analysis.Suggestion{{
					ID: "PG.INVALID_INDEX.REVIEW", Type: analysis.SuggestionConfiguration,
					Summary: localize(ctx.Catalog, ctx.Language, invalidIndexSummaryMessage, nil),
					Reason:  localize(ctx.Catalog, ctx.Language, invalidIndexReasonMessage, nil),
				}},
			})
		}
	}
	return issues
}
