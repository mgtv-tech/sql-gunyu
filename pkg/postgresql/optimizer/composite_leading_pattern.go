package optimizer

import (
	"strconv"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
)

var compositeIndexLeadingPatternMessage = &goi18n.Message{ID: "PGCompositeIndexLeadingPatternDescription", Other: "The leading key {{.Column}} of an existing multi-column B-tree has a leading-wildcard LIKE predicate in this Boolean branch. It supplies no fixed prefix for a direct range lookup. Other predicates and index-only, bitmap or sequential paths still require native EXPLAIN review; do not change results or index order automatically."}

func compositeLeadingPatternIssues(ctx *AnalyzeContext, clauses []parser.PredicateClause) []*analysis.Issue {
	var result []*analysis.Issue
	seen := map[string]bool{}
	for _, clause := range clauses {
		if clause.Clause != "WHERE" || !clause.Complete {
			continue
		}
		for _, branch := range clause.Branches {
			for _, atom := range branch {
				for _, fact := range atom.Conditions {
					if fact.Kind != parser.ConditionLikePattern || fact.Negated || !(strings.HasPrefix(fact.Pattern, "%") || strings.HasPrefix(fact.Pattern, "_")) {
						continue
					}
					column, ok := resolveCatalogColumn(ctx, fact.Column)
					if !ok || !relationSupportsIndexAdvice(column.relation) || catalogIndexPath(ctx, column) {
						continue
					}
					served := false
					for _, sibling := range branch {
						for _, condition := range sibling.Conditions {
							if condition.Kind == parser.ConditionIndexPredicate {
								if other, ok := resolveCatalogColumn(ctx, condition.Column); ok && whereIndexIdentity(other) == whereIndexIdentity(column) {
									served = true
								}
							}
						}
					}
					if served {
						continue
					}
					blocked := false
					for _, index := range column.relation.Indexes {
						if liveCatalogIndex(index) && (index.Expression != "" || index.Predicate != "" || len(index.KeyColumns) == 0) {
							blocked = false
							break
						}
						if ordinaryCatalogBTree(index, column.relation) && len(index.KeyColumns) > 1 && index.KeyColumns[0] == column.column.Name {
							blocked = true
						}
					}
					key := strconv.Itoa(fact.QueryBlockID) + "/" + strconv.Itoa(column.binding.Reference.Location.StartOffset) + "/" + column.column.Name
					if !blocked || seen[key] {
						continue
					}
					seen[key] = true
					issue := catalogIssue(ctx, "PG.COMPOSITE_INDEX_LEADING_COLUMN", "WHERE", "PERFORMANCE", column, fact.Location, compositeIndexLeadingPatternMessage, map[string]any{"Column": column.column.Name})
					issue.Severity = analysis.SeverityInfo
					result = append(result, issue)
				}
			}
		}
	}
	return result
}
