package optimizer

import (
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

type invalidIndexRule struct{}

func (invalidIndexRule) Name() string              { return "PG.INVALID_INDEX" }
func (invalidIndexRule) SubRules() []string        { return []string{"PG.INVALID_INDEX.REVIEW"} }
func (invalidIndexRule) Requirements() Requirement { return RequiresMetadata }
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
			issues = append(issues, describe(&analysis.Issue{
				Rule: "PG.INVALID_INDEX", Source: analysis.IssueSourceCombined, Category: "SAFETY",
				Type: "INVALID_INDEX", Severity: analysis.SeverityCritical, Clause: "INDEX",
				Schema: relation.Schema, Table: relation.Name, Column: index.Name,
				Location: analysisLocation(location),

				Suggestions: []*analysis.Suggestion{localizedSuggestion(
					"PG.INVALID_INDEX.REVIEW", analysis.SuggestionConfiguration, ctx.Catalog, ctx.Language,
					invalidIndexSummaryMessage, nil, invalidIndexReasonMessage, nil,
				)},
			},
				ctx.Catalog, ctx.Language, invalidIndexDescriptionMessage, map[string]any{"Index": quotePGIdentifier(index.Name), "Table": quotePGIdentifier(relation.Name)}))
		}
	}
	return issues
}
