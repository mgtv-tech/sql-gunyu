package optimizer

import (
	"strings"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser"
)

// QueryGroupingRules returns the catalog-gated GROUP BY and HAVING rules.
func QueryGroupingRules() []Rule {
	return []Rule{redundantGroupByEqualityRule{}, havingRowFilterCandidateRule{}}
}

type redundantGroupByEqualityRule struct{}

func (redundantGroupByEqualityRule) Name() string              { return "PG.REDUNDANT_GROUP_BY_EQUALITY" }
func (redundantGroupByEqualityRule) SubRules() []string        { return nil }
func (redundantGroupByEqualityRule) Requirements() Requirement { return RequiresAST }
func (rule redundantGroupByEqualityRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if !queryGroupingCatalogAvailable(ctx) {
		return nil
	}
	var issues []*analysis.Issue
	for _, fact := range ctx.Statement.QueryGroupingFacts {
		if fact.Kind != parser.QueryGroupingRedundantEquality || fact.QueryBlockID != 0 || fact.Operator != "=" ||
			!queryGroupingOperatorProven(ctx, fact.OperatorSchema) {
			continue
		}
		grouped, groupedOK := resolveCatalogColumn(ctx, fact.Column)
		predicate, predicateOK := resolveCatalogColumn(ctx, fact.PredicateColumn)
		if !groupedOK || !predicateOK || !sameCatalogGroupingColumn(grouped, predicate) ||
			!catalogGroupingScalarCompatible(ctx, grouped, fact.ValueType, fact.ValueExplicit) {
			continue
		}
		issues = append(issues, queryGroupingIssue(ctx, rule.Name(), "GROUP_BY", grouped, fact.Location,
			redundantGroupByEqualityDescriptionMessage, redundantGroupByEqualitySummaryMessage,
			redundantGroupByEqualityReasonMessage, "REVIEW_KEY"))
	}
	return issues
}

type havingRowFilterCandidateRule struct{}

func (havingRowFilterCandidateRule) Name() string              { return "PG.HAVING_ROW_FILTER_CANDIDATE" }
func (havingRowFilterCandidateRule) SubRules() []string        { return nil }
func (havingRowFilterCandidateRule) Requirements() Requirement { return RequiresAST }
func (rule havingRowFilterCandidateRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if !queryGroupingCatalogAvailable(ctx) {
		return nil
	}
	var issues []*analysis.Issue
	for _, fact := range ctx.Statement.QueryGroupingFacts {
		if fact.Kind != parser.QueryGroupingHavingRowFilter || fact.QueryBlockID != 0 ||
			!groupingCatalogOperator(fact.Operator) || !queryGroupingOperatorProven(ctx, fact.OperatorSchema) {
			continue
		}
		column, ok := resolveCatalogColumn(ctx, fact.Column)
		if !ok || !builtinGroupingType(column.column.TypeOID) {
			continue
		}
		if fact.PeerColumn.Column.Value != "" {
			peer, peerOK := resolveCatalogColumn(ctx, fact.PeerColumn)
			if !peerOK || !builtinGroupingSignature(column.column.TypeOID, peer.column.TypeOID) ||
				column.column.CollationOID != peer.column.CollationOID {
				continue
			}
		} else if !catalogGroupingScalarCompatible(ctx, column, fact.ValueType, fact.ValueExplicit) {
			continue
		}
		issues = append(issues, queryGroupingIssue(ctx, rule.Name(), "HAVING", column, fact.Location,
			havingRowFilterCandidateDescriptionMessage, havingRowFilterCandidateSummaryMessage,
			havingRowFilterCandidateReasonMessage, "REVIEW_PUSHDOWN"))
	}
	return issues
}

func queryGroupingCatalogAvailable(ctx *AnalyzeContext) bool {
	if !catalogContextAvailable(ctx) {
		return false
	}
	for _, binding := range ctx.Bound.Relations {
		if binding.Reference.HasColumnAliases {
			return false
		}
	}
	return true
}

func sameCatalogGroupingColumn(left, right catalogColumn) bool {
	return left.binding == right.binding && left.column.AttributeNumber == right.column.AttributeNumber &&
		left.column.AttributeNumber > 0
}

func queryGroupingOperatorProven(ctx *AnalyzeContext, schema string) bool {
	if schema == "pg_catalog" {
		return true
	}
	return schema == "" && ctx.BuiltinOperatorsVisible
}

func catalogGroupingScalarCompatible(ctx *AnalyzeContext, column catalogColumn, valueType string, explicit bool) bool {
	if !builtinGroupingType(column.column.TypeOID) || valueType == "" {
		return false
	}
	if valueType == "unknown" {
		return !explicit
	}
	valueOID, ok := builtinGroupingValueOID(valueType, explicit, ctx.BuiltinOperatorsVisible)
	return ok && builtinGroupingSignature(column.column.TypeOID, valueOID)
}

func builtinGroupingValueOID(valueType string, explicit, builtinNamesVisible bool) (uint32, bool) {
	if !explicit {
		switch valueType {
		case "integer":
			return 23, true
		case "numeric":
			return 1700, true
		case "boolean":
			return 16, true
		default:
			return 0, false
		}
	}
	name := valueType
	if strings.HasPrefix(name, "pg_catalog.") {
		name = strings.TrimPrefix(name, "pg_catalog.")
	} else if !builtinNamesVisible {
		return 0, false
	}
	switch name {
	case "bool", "boolean":
		return 16, true
	case "bytea":
		return 17, true
	case "char":
		return 18, true
	case "name":
		return 19, true
	case "int8", "bigint":
		return 20, true
	case "int2", "smallint":
		return 21, true
	case "int4", "int", "integer":
		return 23, true
	case "text":
		return 25, true
	case "float4", "real":
		return 700, true
	case "float8", "double precision":
		return 701, true
	case "bpchar", "character":
		return 1042, true
	case "date":
		return 1082, true
	case "time", "time without time zone":
		return 1083, true
	case "timestamp", "timestamp without time zone":
		return 1114, true
	case "timestamptz", "timestamp with time zone":
		return 1184, true
	case "timetz", "time with time zone":
		return 1266, true
	case "numeric", "decimal":
		return 1700, true
	case "uuid":
		return 2950, true
	case "jsonb":
		return 3802, true
	default:
		return 0, false
	}
}

func builtinGroupingType(oid uint32) bool {
	switch oid {
	case 16, 17, 18, 19, 20, 21, 23, 25, 700, 701, 1042, 1082, 1083, 1114, 1184, 1266, 1700, 2950, 3802:
		return true
	default:
		return false
	}
}

func builtinGroupingSignature(left, right uint32) bool {
	if left == right {
		return builtinGroupingType(left)
	}
	return builtinIntegerGroupingType(left) && builtinIntegerGroupingType(right)
}

func builtinIntegerGroupingType(oid uint32) bool {
	return oid == 20 || oid == 21 || oid == 23
}

func groupingCatalogOperator(operator string) bool {
	switch operator {
	case "=", "<>", "!=", "<", "<=", ">", ">=":
		return true
	default:
		return false
	}
}

func queryGroupingIssue(ctx *AnalyzeContext, ruleName, clause string, column catalogColumn, location parser.Location,
	description, summary, reason *goi18n.Message, suggestionSuffix string) *analysis.Issue {
	return &analysis.Issue{
		Rule: ruleName, Source: analysis.IssueSourceCombined, Category: "PERFORMANCE",
		Type: strings.TrimPrefix(ruleName, "PG."), Severity: analysis.SeverityInfo, Clause: clause,
		Schema: column.relation.Schema, Table: column.relation.Name, Column: column.column.Name,
		Location:    analysisLocation(location),
		Description: localize(ctx.Catalog, ctx.Language, description, map[string]any{"Column": column.column.Name}),
		Suggestions: []*analysis.Suggestion{{
			ID: ruleName + "." + suggestionSuffix, Type: analysis.SuggestionRewrite,
			Summary: localize(ctx.Catalog, ctx.Language, summary, nil),
			Reason:  localize(ctx.Catalog, ctx.Language, reason, nil),
		}},
	}
}
