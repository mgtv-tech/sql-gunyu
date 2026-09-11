package optimizer

import (
	"sort"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
)

type forbiddenFunctionRule struct {
	names map[string]struct{}
}

func (forbiddenFunctionRule) Name() string              { return "PG.FORBIDDEN_FUNCTION" }
func (forbiddenFunctionRule) SubRules() []string        { return []string{"PG.FORBIDDEN_FUNCTION.REVIEW"} }
func (forbiddenFunctionRule) Requirements() Requirement { return RequiresAST }
func (rule forbiddenFunctionRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if len(rule.names) == 0 {
		return nil
	}
	var issues []*analysis.Issue
	for _, call := range ctx.Statement.FunctionCalls {
		if _, forbidden := rule.names[call.CanonicalName()]; !forbidden {
			continue
		}
		issues = append(issues, &analysis.Issue{
			Rule: "PG.FORBIDDEN_FUNCTION", Source: analysis.IssueSourceAST,
			Category: "GOVERNANCE", Type: "FORBIDDEN_FUNCTION",
			Severity: analysis.SeverityWarning, Clause: "EXPRESSION",
			Location:    analysisLocation(call.Location),
			Description: localize(ctx.Catalog, ctx.Language, forbiddenFunctionDescriptionMessage, map[string]any{"Function": call.Name}),
			Suggestions: []*analysis.Suggestion{{
				ID: "PG.FORBIDDEN_FUNCTION.REVIEW", Type: analysis.SuggestionRewrite,
				Summary: localize(ctx.Catalog, ctx.Language, forbiddenFunctionSummaryMessage, nil),
				Reason:  localize(ctx.Catalog, ctx.Language, forbiddenFunctionReasonMessage, nil),
			}},
		})
	}
	return issues
}

func configuredFunctionSet(names []string) map[string]struct{} {
	copyOfNames := append([]string(nil), names...)
	sort.Strings(copyOfNames)
	result := make(map[string]struct{}, len(copyOfNames))
	for _, name := range copyOfNames {
		if name != "" {
			result[name] = struct{}{}
		}
	}
	return result
}
