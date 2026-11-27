package optimizer

import (
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

const (
	defaultIndexCountMaximum     = 16
	defaultIndexKeyMaximum       = 8
	defaultIndexIncludeMaximum   = 16
	defaultPartitionCountMaximum = 64
	defaultIdentityInt2Rows      = 20000
	defaultIdentityInt4Rows      = 1500000000
	defaultDefaultPartitionShare = 0.5
	defaultIdentifierByteMaximum = 63
)

func catalogWarningRules(thresholds analysis.DiagnosticThresholds, policy RulePolicy) []Rule {
	return []Rule{
		duplicateIndexRule{},
		indexCountExceedsRule{maximum: policy.IndexCountMaximum},
		indexKeyCountExceedsRule{maximumKeys: policy.IndexKeyMaximum, maximumInclude: policy.IndexIncludeMaximum},
		nullableUniqueSemanticsRule{},
		replicaIdentityFullCostRule{minimumRows: float64(thresholds.LargeTableRows)},
		partitionCountExceedsRule{maximum: policy.PartitionCountMaximum},
		defaultPartitionGrowthRule{minimumRows: float64(thresholds.LargeTableRows), minimumShare: policy.DefaultPartitionMinimumShare},
		identityRangeTooSmallRule{int2Rows: policy.IdentityInt2Rows, int4Rows: policy.IdentityInt4Rows},
	}
}

func identifierWarningRules(policy RulePolicy) []Rule {
	return []Rule{
		quotedMixedCaseIdentifierRule{},
		identifierTooLongRule{maximumBytes: policy.IdentifierMaximumBytes},
		timeWithTimeZoneRule{},
		moneyTypeRule{},
	}
}

func catalogWarningIssue(ctx *AnalyzeContext, name, category, clause, schema, table, column string, location parser.Location, source analysis.IssueSource, data map[string]any) *analysis.Issue {
	messages := catalogWarningMessages[strings.TrimPrefix(name, "PG.")]
	if _, ok := identifierWarningMessages[strings.TrimPrefix(name, "PG.")]; ok {
		messages = identifierWarningMessages[strings.TrimPrefix(name, "PG.")]
	}
	issue := describe(&analysis.Issue{
		Rule: name, Source: source, Category: category, Type: strings.TrimPrefix(name, "PG."),
		Severity: analysis.SeverityWarning, Clause: clause, Schema: schema, Table: table, Column: column,
		Suggestions: []*analysis.Suggestion{localizedSuggestion(
			name+".REVIEW", analysis.SuggestionConfiguration, ctx.Catalog, ctx.Language,
			messages[1], data, messages[2], data,
		)},
	}, ctx.Catalog, ctx.Language, messages[0], data)
	if location.EndOffset > location.StartOffset {
		issue.Location = analysisLocation(location)
	}
	return issue
}

type duplicateIndexRule struct{}

func (duplicateIndexRule) Name() string              { return "PG.DUPLICATE_INDEX" }
func (duplicateIndexRule) SubRules() []string        { return []string{"PG.DUPLICATE_INDEX.REVIEW"} }
func (duplicateIndexRule) Requirements() Requirement { return RequiresMetadata }
func (duplicateIndexRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	var issues []*analysis.Issue
	for _, relation := range catalogWarningRelations(ctx) {
		for i := 0; i < len(relation.Indexes); i++ {
			left := relation.Indexes[i]
			if !left.Live || !left.Valid {
				continue
			}
			for j := i + 1; j < len(relation.Indexes); j++ {
				right := relation.Indexes[j]
				if !right.Live || !right.Valid || !duplicateIndexes(left, right) {
					continue
				}
				issues = append(issues, catalogWarningIssue(ctx, "PG.DUPLICATE_INDEX", "SCHEMA", "INDEX", relation.Schema, relation.Name, "", parser.Location{}, analysis.IssueSourceCombined, map[string]any{
					"Table": relation.Schema + "." + relation.Name, "Left": left.Name, "Right": right.Name,
				}))
			}
		}
	}
	return issues
}

type indexCountExceedsRule struct{ maximum int }

func (indexCountExceedsRule) Name() string              { return "PG.INDEX_COUNT_EXCEEDS" }
func (indexCountExceedsRule) SubRules() []string        { return []string{"PG.INDEX_COUNT_EXCEEDS.REVIEW"} }
func (indexCountExceedsRule) Requirements() Requirement { return RequiresMetadata }
func (rule indexCountExceedsRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if rule.maximum <= 0 {
		return nil
	}
	var issues []*analysis.Issue
	for _, relation := range catalogWarningRelations(ctx) {
		count := 0
		for _, index := range relation.Indexes {
			if index.Live {
				count++
			}
		}
		if count <= rule.maximum {
			continue
		}
		issues = append(issues, catalogWarningIssue(ctx, "PG.INDEX_COUNT_EXCEEDS", "SCHEMA", "INDEX", relation.Schema, relation.Name, "", parser.Location{}, analysis.IssueSourceCombined, map[string]any{
			"Table": relation.Schema + "." + relation.Name, "Count": count, "Maximum": rule.maximum,
		}))
	}
	return issues
}

type indexKeyCountExceedsRule struct {
	maximumKeys    int
	maximumInclude int
}

func (indexKeyCountExceedsRule) Name() string {
	return "PG.INDEX_KEY_COUNT_EXCEEDS"
}
func (indexKeyCountExceedsRule) SubRules() []string {
	return []string{"PG.INDEX_KEY_COUNT_EXCEEDS.REVIEW"}
}
func (indexKeyCountExceedsRule) Requirements() Requirement { return RequiresMetadata }
func (rule indexKeyCountExceedsRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if rule.maximumKeys <= 0 {
		return nil
	}
	var issues []*analysis.Issue
	for _, relation := range catalogWarningRelations(ctx) {
		for _, index := range relation.Indexes {
			if !index.Live {
				continue
			}
			if len(index.KeyColumns) <= rule.maximumKeys && len(index.IncludeColumns) <= rule.maximumInclude {
				continue
			}
			issues = append(issues, catalogWarningIssue(ctx, "PG.INDEX_KEY_COUNT_EXCEEDS", "SCHEMA", "INDEX", relation.Schema, relation.Name, "", parser.Location{}, analysis.IssueSourceCombined, map[string]any{
				"Table": relation.Schema + "." + relation.Name, "Index": index.Name,
				"Keys": len(index.KeyColumns), "Includes": len(index.IncludeColumns),
			}))
		}
	}
	return issues
}

type nullableUniqueSemanticsRule struct{}

func (nullableUniqueSemanticsRule) Name() string {
	return "PG.NULLABLE_UNIQUE_SEMANTICS"
}
func (nullableUniqueSemanticsRule) SubRules() []string {
	return []string{"PG.NULLABLE_UNIQUE_SEMANTICS.REVIEW"}
}
func (nullableUniqueSemanticsRule) Requirements() Requirement { return RequiresMetadata }
func (nullableUniqueSemanticsRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	var issues []*analysis.Issue
	for _, relation := range catalogWarningRelations(ctx) {
		nullable := map[string]bool{}
		for _, column := range relation.Columns {
			nullable[column.Name] = column.Nullable
		}
		for _, index := range relation.Indexes {
			if !index.Live || !index.Unique || index.Primary || index.NullsNotDistinct || index.Expression != "" {
				continue
			}
			for _, key := range index.KeyColumns {
				if !nullable[key] {
					continue
				}
				issues = append(issues, catalogWarningIssue(ctx, "PG.NULLABLE_UNIQUE_SEMANTICS", "SCHEMA", "INDEX", relation.Schema, relation.Name, key, parser.Location{}, analysis.IssueSourceCombined, map[string]any{
					"Table": relation.Schema + "." + relation.Name, "Index": index.Name, "Column": key,
				}))
				break
			}
		}
	}
	return issues
}

type replicaIdentityFullCostRule struct{ minimumRows float64 }

func (replicaIdentityFullCostRule) Name() string {
	return "PG.REPLICA_IDENTITY_FULL_COST"
}
func (replicaIdentityFullCostRule) SubRules() []string {
	return []string{"PG.REPLICA_IDENTITY_FULL_COST.REVIEW"}
}
func (replicaIdentityFullCostRule) Requirements() Requirement { return RequiresMetadata }
func (rule replicaIdentityFullCostRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	var issues []*analysis.Issue
	for _, relation := range catalogWarningRelations(ctx) {
		if relation.ReplicaIdentity != "f" || relation.Tuples < rule.minimumRows {
			continue
		}
		issues = append(issues, catalogWarningIssue(ctx, "PG.REPLICA_IDENTITY_FULL_COST", "REPLICATION", "REPLICA IDENTITY", relation.Schema, relation.Name, "", parser.Location{}, analysis.IssueSourceCombined, map[string]any{
			"Table": relation.Schema + "." + relation.Name, "Rows": relation.Tuples,
		}))
	}
	return issues
}

type partitionCountExceedsRule struct{ maximum int }

func (partitionCountExceedsRule) Name() string {
	return "PG.PARTITION_COUNT_EXCEEDS"
}
func (partitionCountExceedsRule) SubRules() []string {
	return []string{"PG.PARTITION_COUNT_EXCEEDS.REVIEW"}
}
func (partitionCountExceedsRule) Requirements() Requirement { return RequiresMetadata }
func (rule partitionCountExceedsRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if rule.maximum <= 0 {
		return nil
	}
	var issues []*analysis.Issue
	for _, relation := range catalogWarningRelations(ctx) {
		count := len(relation.PartitionInventory)
		if count == 0 {
			count = len(relation.Partitions)
		}
		if count <= rule.maximum {
			continue
		}
		issues = append(issues, catalogWarningIssue(ctx, "PG.PARTITION_COUNT_EXCEEDS", "SCHEMA", "PARTITION", relation.Schema, relation.Name, "", parser.Location{}, analysis.IssueSourceCombined, map[string]any{
			"Table": relation.Schema + "." + relation.Name, "Count": count, "Maximum": rule.maximum,
		}))
	}
	return issues
}

type defaultPartitionGrowthRule struct {
	minimumRows  float64
	minimumShare float64
}

func (defaultPartitionGrowthRule) Name() string {
	return "PG.DEFAULT_PARTITION_GROWTH"
}
func (defaultPartitionGrowthRule) SubRules() []string {
	return []string{"PG.DEFAULT_PARTITION_GROWTH.REVIEW"}
}
func (defaultPartitionGrowthRule) Requirements() Requirement { return RequiresMetadata }
func (rule defaultPartitionGrowthRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	var issues []*analysis.Issue
	for _, relation := range catalogWarningRelations(ctx) {
		inventory := relation.PartitionInventory
		if len(inventory) == 0 {
			inventory = relation.Partitions
		}
		if relation.Tuples < rule.minimumRows {
			continue
		}
		for _, partition := range inventory {
			if partition.Bound != "DEFAULT" && !strings.Contains(strings.ToUpper(partition.Bound), "DEFAULT") {
				continue
			}
			issues = append(issues, catalogWarningIssue(ctx, "PG.DEFAULT_PARTITION_GROWTH", "SCHEMA", "PARTITION", relation.Schema, relation.Name, "", parser.Location{}, analysis.IssueSourceCombined, map[string]any{
				"Table": relation.Schema + "." + relation.Name, "Partition": partition.Name, "Rows": relation.Tuples,
			}))
		}
	}
	return issues
}

type identityRangeTooSmallRule struct {
	int2Rows float64
	int4Rows float64
}

func (identityRangeTooSmallRule) Name() string {
	return "PG.IDENTITY_RANGE_TOO_SMALL"
}
func (identityRangeTooSmallRule) SubRules() []string {
	return []string{"PG.IDENTITY_RANGE_TOO_SMALL.REVIEW"}
}
func (identityRangeTooSmallRule) Requirements() Requirement { return RequiresMetadata }
func (rule identityRangeTooSmallRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	var issues []*analysis.Issue
	for _, relation := range catalogWarningRelations(ctx) {
		for _, column := range relation.Columns {
			if column.Identity == "" && !column.SequenceBacked {
				continue
			}
			limit := 0.0
			typeName := column.TypeName
			switch column.TypeOID {
			case 21:
				limit, typeName = rule.int2Rows, "smallint"
			case 23:
				limit, typeName = rule.int4Rows, "integer"
			default:
				continue
			}
			if relation.Tuples < limit {
				continue
			}
			issues = append(issues, catalogWarningIssue(ctx, "PG.IDENTITY_RANGE_TOO_SMALL", "SCHEMA", "COLUMN", relation.Schema, relation.Name, column.Name, parser.Location{}, analysis.IssueSourceCombined, map[string]any{
				"Table": relation.Schema + "." + relation.Name, "Column": column.Name, "Type": typeName, "Rows": relation.Tuples,
			}))
		}
	}
	return issues
}

type quotedMixedCaseIdentifierRule struct{}

func (quotedMixedCaseIdentifierRule) Name() string {
	return "PG.QUOTED_MIXED_CASE_IDENTIFIER"
}
func (quotedMixedCaseIdentifierRule) SubRules() []string {
	return []string{"PG.QUOTED_MIXED_CASE_IDENTIFIER.REVIEW"}
}
func (quotedMixedCaseIdentifierRule) Requirements() Requirement { return RequiresAST }
func (quotedMixedCaseIdentifierRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || ctx.Statement == nil {
		return nil
	}
	var issues []*analysis.Issue
	seen := map[string]struct{}{}
	visitIdentifier(ctx.Statement, func(identifier parser.Identifier, location parser.Location) {
		if !identifier.Quoted || identifier.Value == strings.ToLower(identifier.Value) || identifier.Value == strings.ToUpper(identifier.Value) {
			return
		}
		if _, dup := seen[identifier.Value]; dup {
			return
		}
		seen[identifier.Value] = struct{}{}
		issues = append(issues, catalogWarningIssue(ctx, "PG.QUOTED_MIXED_CASE_IDENTIFIER", "MAINTAINABILITY", "IDENTIFIER", "", "", "", location, analysis.IssueSourceAST, map[string]any{
			"Name": identifier.Original,
		}))
	})
	return issues
}

type identifierTooLongRule struct{ maximumBytes int }

func (identifierTooLongRule) Name() string              { return "PG.IDENTIFIER_TOO_LONG" }
func (identifierTooLongRule) SubRules() []string        { return []string{"PG.IDENTIFIER_TOO_LONG.REVIEW"} }
func (identifierTooLongRule) Requirements() Requirement { return RequiresAST }
func (rule identifierTooLongRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || ctx.Statement == nil || rule.maximumBytes <= 0 {
		return nil
	}
	var issues []*analysis.Issue
	seen := map[string]struct{}{}
	visitIdentifier(ctx.Statement, func(identifier parser.Identifier, location parser.Location) {
		name := identifier.Value
		if identifier.Original != "" {
			name = identifier.Original
		}
		bytes := len(name)
		if identifier.Quoted {
			bytes = len(identifier.Value)
		}
		if bytes <= rule.maximumBytes {
			return
		}
		if _, dup := seen[identifier.Value]; dup {
			return
		}
		seen[identifier.Value] = struct{}{}
		issues = append(issues, catalogWarningIssue(ctx, "PG.IDENTIFIER_TOO_LONG", "MAINTAINABILITY", "IDENTIFIER", "", "", "", location, analysis.IssueSourceAST, map[string]any{
			"Name": name, "Bytes": bytes, "Maximum": rule.maximumBytes,
		}))
	})
	return issues
}

type timeWithTimeZoneRule struct{}

func (timeWithTimeZoneRule) Name() string              { return "PG.TIME_WITH_TIME_ZONE" }
func (timeWithTimeZoneRule) SubRules() []string        { return []string{"PG.TIME_WITH_TIME_ZONE.REVIEW"} }
func (timeWithTimeZoneRule) Requirements() Requirement { return RequiresAST }
func (timeWithTimeZoneRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return typeNameIssues(ctx, parser.QueryDMLTimeTZ, "PG.TIME_WITH_TIME_ZONE")
}

type moneyTypeRule struct{}

func (moneyTypeRule) Name() string              { return "PG.MONEY_TYPE" }
func (moneyTypeRule) SubRules() []string        { return []string{"PG.MONEY_TYPE.REVIEW"} }
func (moneyTypeRule) Requirements() Requirement { return RequiresAST }
func (moneyTypeRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return typeNameIssues(ctx, parser.QueryDMLMoney, "PG.MONEY_TYPE")
}

func typeNameIssues(ctx *AnalyzeContext, kind parser.QueryDMLFactKind, rule string) []*analysis.Issue {
	if ctx == nil || ctx.Statement == nil {
		return nil
	}
	var issues []*analysis.Issue
	for _, fact := range ctx.Statement.QueryDMLFacts {
		if fact.Kind != kind {
			continue
		}
		issues = append(issues, catalogWarningIssue(ctx, rule, "SCHEMA", fact.Clause, "", "", "", fact.Location, analysis.IssueSourceAST, nil))
	}
	return issues
}

func catalogWarningRelations(ctx *AnalyzeContext) []*pgdb.Relation {
	if ctx == nil {
		return nil
	}
	var relations []*pgdb.Relation
	for _, relation := range ctx.Relations {
		if relation != nil {
			relations = append(relations, relation)
		}
	}
	return relations
}

func duplicateIndexes(left, right pgdb.Index) bool {
	return left.AccessMethod == right.AccessMethod && left.Unique == right.Unique &&
		left.NullsNotDistinct == right.NullsNotDistinct && left.Expression == right.Expression &&
		left.Predicate == right.Predicate && equalStringSlice(left.KeyColumns, right.KeyColumns) &&
		equalStringSlice(left.IncludeColumns, right.IncludeColumns) &&
		equalStringSlice(left.Directions, right.Directions) &&
		equalStringSlice(left.OperatorClasses, right.OperatorClasses)
}

func equalStringSlice(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func visitIdentifier(statement *parser.Statement, visit func(parser.Identifier, parser.Location)) {
	if statement == nil {
		return
	}
	for _, relation := range statement.Relations {
		visit(relation.Name, relation.Location)
		visit(relation.Alias, relation.Location)
		visit(relation.Schema, relation.Location)
	}
	for _, definition := range statement.CTEDefinitions {
		visit(definition.Name, definition.Location)
	}
	for _, column := range statement.InsertTargetColumns {
		visit(column, statement.Location)
	}
	for _, assignment := range statement.UpdateAssignments {
		visit(assignment.Column, assignment.Location)
	}
	for _, call := range statement.FunctionCalls {
		for _, part := range call.Parts {
			visit(part, call.Location)
		}
	}
}
