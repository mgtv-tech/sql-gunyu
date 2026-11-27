package optimizer

import (
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

type predicateTypeMismatchRule struct{}

func (predicateTypeMismatchRule) Name() string              { return "PG.PREDICATE_TYPE_MISMATCH" }
func (predicateTypeMismatchRule) SubRules() []string        { return nil }
func (predicateTypeMismatchRule) Requirements() Requirement { return RequiresMetadata }
func (rule predicateTypeMismatchRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if !catalogScopedContextAvailable(ctx) {
		return nil
	}
	var issues []*analysis.Issue
	for _, condition := range ctx.Statement.Conditions {
		if condition.Kind != parser.ConditionTypedValueComparison || !catalogComparison(condition.Operator) {
			continue
		}
		column, ok := resolveCatalogColumn(ctx, condition.Column)
		if !ok {
			continue
		}
		columnFamily := catalogTypeFamily(column.column.TypeOID)
		valueFamily := catalogValueTypeFamily(condition.ValueType)
		if columnFamily == "" || valueFamily == "" || columnFamily == valueFamily {
			continue
		}
		issues = append(issues, catalogIssue(ctx, rule.Name(), condition.Clause, "CORRECTNESS", column, condition.Location, predicateTypeMismatchDescriptionMessage, map[string]any{
			"ColumnType": columnFamily, "ValueType": valueFamily,
		}))
	}

	// Column comparisons retain clause ownership through the direct predicate
	// facts. Projection expressions, JOIN predicates and unknown/domain types
	// are not evidence for a WHERE value-type diagnosis.
	for _, predicate := range ctx.Statement.Predicates {
		if !predicate.ColumnComparison || !catalogComparison(predicate.Operator) {
			continue
		}
		clause := ""
		for _, fact := range ctx.Statement.Conditions {
			if fact.Kind == parser.ConditionIndexPredicate && fact.Clause == "WHERE" && fact.Column == predicate.Column {
				clause = fact.Clause
				break
			}
		}
		if clause == "" {
			continue
		}
		left, lok := resolveCatalogColumn(ctx, predicate.Column)
		right, rok := resolveCatalogColumn(ctx, predicate.RightColumn)
		if !lok || !rok {
			continue
		}
		lf, rf := catalogTypeFamily(left.column.TypeOID), catalogTypeFamily(right.column.TypeOID)
		if lf == "" || rf == "" || lf == rf {
			continue
		}
		issues = append(issues, catalogIssue(ctx, rule.Name(), clause, "CORRECTNESS", left, predicate.Location, predicateTypeMismatchDescriptionMessage, map[string]any{"ColumnType": lf, "ValueType": rf}))
	}
	return issues
}

func catalogValueTypeFamily(value string) string {
	parts := strings.Split(value, ".")
	if len(parts) > 2 || (len(parts) == 2 && parts[0] != "pg_catalog") {
		return ""
	}
	// Parser identifiers are already normalized. Lowercasing here would turn
	// quoted or schema-local type names into unrelated built-in identities.
	name := parts[len(parts)-1]
	switch name {
	case "integer", "int", "int2", "int4", "int8", "smallint", "bigint", "numeric", "decimal", "real", "float4", "float8", "double precision":
		return "numeric"
	case "text", "varchar", "character varying", "bpchar", "character", "char", "name":
		return "text-like"
	case "date", "timestamp", "timestamptz", "timestamp without time zone", "timestamp with time zone":
		return "date/time"
	case "time", "timetz", "time without time zone", "time with time zone":
		return "time"
	case "bool", "boolean":
		return "boolean"
	case "bytea":
		return "bytea"
	case "uuid":
		return "uuid"
	case "jsonb":
		return "jsonb"
	case "unknown":
		return ""
	default:
		return ""
	}
}
