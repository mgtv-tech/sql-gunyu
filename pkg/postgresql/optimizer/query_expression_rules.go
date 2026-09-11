package optimizer

import (
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser"
)

// QueryExpressionRules returns query-expression review rules in stable factory order.
func QueryExpressionRules() []Rule {
	return []Rule{
		orToScalarArrayCandidateRule{},
		mixedJoinSyntaxRule{},
		duplicateOutputAliasRule{},
		dateLiteralImplicitCastRule{},
		countNullableColumnRule{},
		nullableSumResultRule{},
	}
}

type orToScalarArrayCandidateRule struct{}

func (orToScalarArrayCandidateRule) Name() string { return "PG.OR_TO_SCALAR_ARRAY_CANDIDATE" }
func (orToScalarArrayCandidateRule) SubRules() []string {
	return queryExpressionSubRules("OR_TO_SCALAR_ARRAY_CANDIDATE")
}
func (orToScalarArrayCandidateRule) Requirements() Requirement { return RequiresAST }
func (rule orToScalarArrayCandidateRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeCatalogQueryExpression(ctx, rule.Name(), parser.QueryExpressionORScalarArray, "SQL_STYLE", analysis.SeverityInfo, func(fact parser.QueryExpressionFact, column queryExpressionCatalogColumn) bool {
		return queryExpressionBuiltinOperator(ctx, fact) && scalarArrayOperandsMatch(ctx, column.column.TypeOID, fact.OperandTypes)
	})
}

type mixedJoinSyntaxRule struct{}

func (mixedJoinSyntaxRule) Name() string { return "PG.MIXED_JOIN_SYNTAX" }
func (mixedJoinSyntaxRule) SubRules() []string {
	return queryExpressionSubRules("MIXED_JOIN_SYNTAX")
}
func (mixedJoinSyntaxRule) Requirements() Requirement { return RequiresAST }
func (rule mixedJoinSyntaxRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeASTQueryExpression(ctx, rule.Name(), parser.QueryExpressionMixedJoin, "MAINTAINABILITY")
}

type duplicateOutputAliasRule struct{}

func (duplicateOutputAliasRule) Name() string { return "PG.DUPLICATE_OUTPUT_ALIAS" }
func (duplicateOutputAliasRule) SubRules() []string {
	return queryExpressionSubRules("DUPLICATE_OUTPUT_ALIAS")
}
func (duplicateOutputAliasRule) Requirements() Requirement { return RequiresAST }
func (rule duplicateOutputAliasRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeASTQueryExpression(ctx, rule.Name(), parser.QueryExpressionDuplicateAlias, "MAINTAINABILITY")
}

type dateLiteralImplicitCastRule struct{}

func (dateLiteralImplicitCastRule) Name() string { return "PG.DATE_LITERAL_IMPLICIT_CAST" }
func (dateLiteralImplicitCastRule) SubRules() []string {
	return queryExpressionSubRules("DATE_LITERAL_IMPLICIT_CAST")
}
func (dateLiteralImplicitCastRule) Requirements() Requirement { return RequiresAST }
func (rule dateLiteralImplicitCastRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeCatalogQueryExpression(ctx, rule.Name(), parser.QueryExpressionDateLiteral, "CORRECTNESS", analysis.SeverityWarning, func(fact parser.QueryExpressionFact, column queryExpressionCatalogColumn) bool {
		if !queryExpressionBuiltinOperator(ctx, fact) {
			return false
		}
		switch column.column.TypeOID {
		case 1082, 1114, 1184:
			return true
		}
		return false
	})
}

type countNullableColumnRule struct{}

func (countNullableColumnRule) Name() string { return "PG.COUNT_NULLABLE_COLUMN" }
func (countNullableColumnRule) SubRules() []string {
	return queryExpressionSubRules("COUNT_NULLABLE_COLUMN")
}
func (countNullableColumnRule) Requirements() Requirement { return RequiresAST }
func (rule countNullableColumnRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeCatalogQueryExpression(ctx, rule.Name(), parser.QueryExpressionCountColumn, "CORRECTNESS", analysis.SeverityInfo, func(fact parser.QueryExpressionFact, column queryExpressionCatalogColumn) bool {
		return fact.FunctionSchema == "pg_catalog" && fact.FunctionName == "count" &&
			(column.column.Nullable || queryExpressionNullExtended(ctx, fact.QueryBlockID, column.binding))
	})
}

type nullableSumResultRule struct{}

func (nullableSumResultRule) Name() string { return "PG.NULLABLE_SUM_RESULT" }
func (nullableSumResultRule) SubRules() []string {
	return queryExpressionSubRules("NULLABLE_SUM_RESULT")
}
func (nullableSumResultRule) Requirements() Requirement { return RequiresAST }
func (rule nullableSumResultRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return analyzeCatalogQueryExpression(ctx, rule.Name(), parser.QueryExpressionSumResult, "CORRECTNESS", analysis.SeverityInfo, func(fact parser.QueryExpressionFact, column queryExpressionCatalogColumn) bool {
		if fact.FunctionSchema != "pg_catalog" || fact.FunctionName != "sum" || !builtinSumInput(column.column.TypeOID) {
			return false
		}
		return fact.EmptyInputPossible || fact.AggregateFilter || column.column.Nullable ||
			queryExpressionNullExtended(ctx, fact.QueryBlockID, column.binding)
	})
}

func queryExpressionSubRules(kind string) []string { return []string{"PG." + kind + ".REVIEW"} }

func analyzeASTQueryExpression(ctx *AnalyzeContext, ruleName string, kind parser.QueryExpressionFactKind, category string) []*analysis.Issue {
	if ctx == nil || ctx.Statement == nil {
		return nil
	}
	messages := queryExpressionMessages[strings.TrimPrefix(ruleName, "PG.")]
	var issues []*analysis.Issue
	for _, fact := range ctx.Statement.QueryExpressionFacts {
		if fact.Kind != kind {
			continue
		}
		data := map[string]any{"Alias": fact.Alias.Value}
		issues = append(issues, &analysis.Issue{
			Rule: ruleName, Source: analysis.IssueSourceAST, Category: category,
			Type: strings.TrimPrefix(ruleName, "PG."), Severity: analysis.SeverityWarning,
			Clause: fact.Clause, Location: analysisLocation(fact.Location),
			Description: localize(ctx.Catalog, ctx.Language, messages[0], data),
			Suggestions: []*analysis.Suggestion{{
				ID: queryExpressionSubRules(strings.TrimPrefix(ruleName, "PG."))[0], Type: analysis.SuggestionRewrite,
				Summary: localize(ctx.Catalog, ctx.Language, messages[1], data),
				Reason:  localize(ctx.Catalog, ctx.Language, messages[2], data),
			}},
		})
	}
	return issues
}

type queryExpressionCatalogColumn struct {
	relation *pgdb.Relation
	column   *pgdb.Column
	binding  *parser.RelationBinding
}

func analyzeCatalogQueryExpression(ctx *AnalyzeContext, ruleName string, kind parser.QueryExpressionFactKind, category string, severity analysis.Severity, admit func(parser.QueryExpressionFact, queryExpressionCatalogColumn) bool) []*analysis.Issue {
	if ctx == nil || ctx.Statement == nil {
		return nil
	}
	messages := queryExpressionMessages[strings.TrimPrefix(ruleName, "PG.")]
	var issues []*analysis.Issue
	for _, fact := range ctx.Statement.QueryExpressionFacts {
		if fact.Kind != kind {
			continue
		}
		column, ok := resolveQueryExpressionColumn(ctx, fact.Column)
		if !ok {
			continue
		}
		if kind == parser.QueryExpressionCountColumn || kind == parser.QueryExpressionSumResult {
			fact, ok = queryExpressionEffectiveAggregate(ctx, fact, column)
			if !ok {
				continue
			}
		}
		if !admit(fact, column) {
			continue
		}
		data := map[string]any{"Column": column.column.Name, "Type": temporalTypeName(column.column.TypeOID)}
		issues = append(issues, &analysis.Issue{
			Rule: ruleName, Source: analysis.IssueSourceCombined, Category: category,
			Type: strings.TrimPrefix(ruleName, "PG."), Severity: severity,
			Clause: fact.Clause, Schema: column.relation.Schema, Table: column.relation.Name,
			Column: column.column.Name, Location: analysisLocation(fact.Location),
			Description: localize(ctx.Catalog, ctx.Language, messages[0], data),
			Suggestions: []*analysis.Suggestion{{
				ID: queryExpressionSubRules(strings.TrimPrefix(ruleName, "PG."))[0], Type: analysis.SuggestionRewrite,
				Summary: localize(ctx.Catalog, ctx.Language, messages[1], data),
				Reason:  localize(ctx.Catalog, ctx.Language, messages[2], data),
			}},
		})
	}
	return issues
}

// A direct-column aggregate with no local FILTER/ORDER references belongs to
// the query level of its argument, even when its source call is in a subquery.
// More complex correlated aggregate dependencies require a full expression binder.
func queryExpressionEffectiveAggregate(ctx *AnalyzeContext, fact parser.QueryExpressionFact, column queryExpressionCatalogColumn) (parser.QueryExpressionFact, bool) {
	block := column.binding.Reference.QueryBlockID
	if block == fact.QueryBlockID {
		return fact, true
	}
	if fact.AggregateFilter || fact.AggregateOrder {
		return fact, false
	}
	for _, scope := range ctx.Statement.QueryExpressionFacts {
		if scope.Kind == parser.QueryExpressionAggregateScope && scope.QueryBlockID == block {
			fact.QueryBlockID = block
			fact.EmptyInputPossible = scope.EmptyInputPossible
			return fact, true
		}
	}
	return fact, false
}

func resolveQueryExpressionColumn(ctx *AnalyzeContext, ref parser.ColumnReference) (queryExpressionCatalogColumn, bool) {
	if ctx == nil || ctx.Statement == nil || ctx.Bound == nil || ctx.Bound.Statement != ctx.Statement || ref.Column.Value == "" || len(ctx.Relations) == 0 {
		return queryExpressionCatalogColumn{}, false
	}
	parents := make(map[int]int, len(ctx.Statement.QueryBlocks)+1)
	parents[0] = -1
	for _, block := range ctx.Statement.QueryBlocks {
		parents[block.ID] = block.ParentID
	}
	for block, visited := ref.QueryBlockID, map[int]bool{}; block >= 0 && !visited[block]; {
		visited[block] = true
		result, found, uncertain := queryExpressionColumnInBlock(ctx, ref, block)
		if uncertain || found {
			return result, found && !uncertain
		}
		parent, exists := parents[block]
		if !exists {
			break
		}
		block = parent
	}
	return queryExpressionCatalogColumn{}, false
}

func queryExpressionColumnInBlock(ctx *AnalyzeContext, ref parser.ColumnReference, block int) (queryExpressionCatalogColumn, bool, bool) {
	for _, scope := range ctx.Statement.QueryExpressionFacts {
		if scope.Kind == parser.QueryExpressionAggregateScope && scope.QueryBlockID == block &&
			(!scope.NamespaceComplete || scope.MergedColumns && ref.Relation.Value == "") {
			return queryExpressionCatalogColumn{}, false, true
		}
	}
	var result queryExpressionCatalogColumn
	matches := 0
	qualifierMatched := false
	for index := range ctx.Bound.Relations {
		binding := &ctx.Bound.Relations[index]
		if binding.Reference.QueryBlockID != block {
			continue
		}
		qualifier := binding.Reference.Alias.Value
		if qualifier == "" {
			qualifier = binding.Reference.Name.Value
		}
		if ref.Relation.Value != "" && ref.Relation.Value != qualifier {
			continue
		}
		if ref.Schema.Value != "" && (binding.Reference.Alias.Value != "" || binding.Reference.Schema.Value != ref.Schema.Value) {
			continue
		}
		if ref.Relation.Value != "" {
			qualifierMatched = true
		}
		if binding.Reference.HasColumnAliases {
			return queryExpressionCatalogColumn{}, false, true
		}
		if binding.IsCTE || binding.OID == 0 {
			return queryExpressionCatalogColumn{}, false, true
		}
		relation, ok := queryExpressionRelation(ctx.Relations, binding)
		if !ok || len(relation.Columns) == 0 {
			return queryExpressionCatalogColumn{}, false, true
		}
		for columnIndex := range relation.Columns {
			column := &relation.Columns[columnIndex]
			if column.AttributeNumber <= 0 || column.Name != ref.Column.Value {
				continue
			}
			matches++
			result = queryExpressionCatalogColumn{relation: relation, column: column, binding: binding}
		}
	}
	if matches > 1 {
		return queryExpressionCatalogColumn{}, false, true
	}
	if matches == 1 {
		return result, true, false
	}
	if qualifierMatched || ref.Relation.Value == "" {
		return queryExpressionCatalogColumn{}, false, true
	}
	return queryExpressionCatalogColumn{}, false, false
}

func queryExpressionRelation(relations []*pgdb.Relation, binding *parser.RelationBinding) (*pgdb.Relation, bool) {
	var result *pgdb.Relation
	for _, relation := range relations {
		if relation == nil || relation.OID != binding.OID {
			continue
		}
		if binding.NamespaceOID != 0 && relation.NamespaceOID != 0 && relation.NamespaceOID != binding.NamespaceOID {
			continue
		}
		if (binding.Reference.Schema.Value != "" && relation.Schema != binding.Reference.Schema.Value) ||
			relation.Name != binding.Reference.Name.Value {
			continue
		}
		if result != nil {
			return nil, false
		}
		result = relation
	}
	return result, result != nil
}

func queryExpressionBuiltinOperator(ctx *AnalyzeContext, fact parser.QueryExpressionFact) bool {
	return fact.OperatorSchema == "pg_catalog" || fact.OperatorSchema == "" && ctx.BuiltinOperatorsVisible
}

func queryExpressionNullExtended(ctx *AnalyzeContext, block int, binding *parser.RelationBinding) bool {
	if ctx == nil || ctx.Statement == nil || binding == nil {
		return false
	}
	for _, fact := range ctx.Statement.QueryJoinFacts {
		if fact.Kind != parser.QueryJoinOuter || fact.QueryBlockID != block {
			continue
		}
		nullable := false
		for _, relation := range fact.NullableRelations {
			if queryJoinReferenceMatchesBinding(relation, binding) {
				nullable = true
				break
			}
		}
		if !nullable {
			continue
		}
		rejected := false
		for _, predicate := range fact.NullRejecting {
			column, ok := queryJoinResolveColumn(ctx, predicate.Column)
			if ok && column.binding == binding && queryJoinNullRejectionProven(ctx, predicate, column.column) {
				rejected = true
				break
			}
		}
		if !rejected {
			return true
		}
	}
	return false
}

func scalarArrayOperandsMatch(ctx *AnalyzeContext, typeOID uint32, operands []string) bool {
	if len(operands) < 2 {
		return false
	}
	for _, operand := range operands {
		if !scalarArrayOperandMatches(ctx, typeOID, operand) {
			return false
		}
	}
	return true
}

func scalarArrayOperandMatches(ctx *AnalyzeContext, typeOID uint32, operand string) bool {
	if operand == "unknown" {
		switch typeOID {
		case 16, 18, 19, 20, 21, 23, 25, 700, 701, 790, 1042, 1043, 1082, 1083, 1114, 1184, 1266, 1700, 2950:
			return true
		}
		return false
	}
	if strings.HasPrefix(operand, "cast:") {
		operand = strings.TrimPrefix(operand, "cast:")
		if strings.HasPrefix(operand, "pg_catalog.") {
			operand = strings.TrimPrefix(operand, "pg_catalog.")
		} else if ctx == nil || !ctx.BuiltinOperatorsVisible {
			return false
		}
	}
	operandOID := scalarArrayOperandOID(operand)
	if operandOID == typeOID {
		return true
	}
	return integerTypeOID(typeOID) && integerTypeOID(operandOID)
}

func scalarArrayOperandOID(operand string) uint32 {
	switch operand {
	case "boolean", "bool":
		return 16
	case "smallint", "int2":
		return 21
	case "integer", "int4":
		return 23
	case "bigint", "int8":
		return 20
	case "real", "float4":
		return 700
	case "double precision", "float8":
		return 701
	case "numeric", "decimal":
		return 1700
	case "text":
		return 25
	case "varchar", "character varying":
		return 1043
	case "bpchar", "character":
		return 1042
	case "date":
		return 1082
	case "timestamp":
		return 1114
	case "timestamptz":
		return 1184
	case "uuid":
		return 2950
	}
	return 0
}

func integerTypeOID(oid uint32) bool {
	return oid == 20 || oid == 21 || oid == 23
}

func builtinSumInput(typeOID uint32) bool {
	switch typeOID {
	case 20, 21, 23, 700, 701, 790, 1186, 1700:
		return true
	}
	return false
}

func temporalTypeName(typeOID uint32) string {
	switch typeOID {
	case 1082:
		return "date"
	case 1114:
		return "timestamp"
	case 1184:
		return "timestamptz"
	}
	return "temporal value"
}
