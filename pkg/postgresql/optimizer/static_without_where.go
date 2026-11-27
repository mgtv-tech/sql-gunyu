package optimizer

import (
	"math"
	"strconv"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
)

var selectWithoutWhereSyntaxMessage = &goi18n.Message{ID: "PGSelectWithoutWhereSyntaxDescription", Other: "This SELECT has a FROM clause and no WHERE clause. Confirm that reading all qualifying input rows is intended; SQL syntax alone does not establish scan cost."}
var selectWithoutWhereCatalogMessage = &goi18n.Message{ID: "PGSelectWithoutWhereCatalogDescription", Other: "This SELECT has no WHERE clause and its source table {{.Table}} has {{.Rows}} estimated rows. Review whether the unfiltered input is intended; this is catalog cardinality, not measured scan work."}

type selectWithoutWhereRule struct{}

func (selectWithoutWhereRule) Name() string              { return "PG.SELECT_WITHOUT_WHERE" }
func (selectWithoutWhereRule) SubRules() []string        { return nil }
func (selectWithoutWhereRule) Requirements() Requirement { return RequiresAST }
func (rule selectWithoutWhereRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	var issues []*analysis.Issue
	for _, clause := range ctx.Statement.SelectClauses {
		if !clause.HasFrom || clause.WherePresent {
			continue
		}
		location := ctx.Statement.Location
		schema, table := "", ""
		for _, relation := range ctx.Statement.Relations {
			if relation.QueryBlockID == clause.QueryBlockID {
				location = relation.Location
				schema = relation.Schema.Value
				table = relation.Name.Value
				break
			}
		}
		issue := describe(&analysis.Issue{Rule: rule.Name(), Type: "SELECT_WITHOUT_WHERE", Category: "SQL_REVIEW", Source: analysis.IssueSourceAST, Severity: analysis.SeverityWarning, Clause: "WHERE", Schema: schema, Table: table, Location: analysisLocation(location), Targets: []analysis.SQLTarget{{QueryBlockID: "qb" + strconv.Itoa(clause.QueryBlockID), Clause: "WHERE", Location: analysisLocation(location), BindingStatus: analysis.BindingUnresolved}}}, ctx.Catalog, ctx.Language, selectWithoutWhereSyntaxMessage, nil)
		issues = append(issues, issue)
	}
	return rule.EnrichStatic(ctx, issues)
}
func (selectWithoutWhereRule) EnrichStatic(ctx *AnalyzeContext, issues []*analysis.Issue) []*analysis.Issue {
	if !catalogScopedContextAvailable(ctx) {
		return issues
	}
	result := append([]*analysis.Issue(nil), issues...)
	for i, issue := range issues {
		if issue == nil || len(issue.Targets) != 1 {
			continue
		}
		if !strings.HasPrefix(issue.Targets[0].QueryBlockID, "qb") {
			continue
		}
		block, err := strconv.Atoi(strings.TrimPrefix(issue.Targets[0].QueryBlockID, "qb"))
		if err != nil {
			continue
		}
		limited := false
		for _, limit := range ctx.Statement.Limits {
			if limit.QueryBlockID == block && limit.CountPresent && !limit.All {
				limited = true
			}
		}
		if limited {
			continue
		}
		var binding *parser.RelationBinding
		for n := range ctx.Bound.Relations {
			candidate := &ctx.Bound.Relations[n]
			if candidate.Reference.QueryBlockID != block {
				continue
			}
			if binding != nil {
				binding = nil
				break
			}
			binding = candidate
		}
		relation := catalogRelation(ctx, binding)
		if relation == nil || math.IsNaN(relation.Tuples) || math.IsInf(relation.Tuples, 0) || relation.Tuples < 0 {
			continue
		}
		if relation.Tuples < float64(contextDiagnosticPolicy(ctx).Thresholds.LargeTableRows) {
			continue
		}
		copy := *issue
		copy.Source = analysis.IssueSourceCombined
		copy.Severity = analysis.SeverityError
		copy.Schema = relation.Schema
		copy.Table = relation.Name
		describe(&copy, ctx.Catalog, ctx.Language, selectWithoutWhereCatalogMessage, map[string]any{"Table": relation.Schema + "." + relation.Name, "Rows": relation.Tuples})
		result[i] = &copy
	}
	return result
}
