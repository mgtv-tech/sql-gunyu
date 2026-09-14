package optimizer

import (
	"sort"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser"
)

// QueryJoinRules returns the catalog-backed query/join review rules.
func QueryJoinRules() []Rule {
	return []Rule{
		outerJoinFilterRejectsNullsRule{},
		naturalJoinSchemaCouplingRule{},
		unusedOuterJoinRule{},
		limitOrderNotUniqueRule{},
		redundantDistinctRule{},
	}
}

type queryJoinCatalogColumn struct {
	relation *pgdb.Relation
	column   *pgdb.Column
	binding  *parser.RelationBinding
}

func queryJoinCatalogRelation(ctx *AnalyzeContext, ref parser.RelationRef) (*pgdb.Relation, *parser.RelationBinding, bool) {
	if ctx == nil || ctx.Statement == nil || ctx.Bound == nil || ctx.Bound.Statement != ctx.Statement || ref.QueryBlockID < 0 || ref.HasColumnAliases {
		return nil, nil, false
	}
	var binding *parser.RelationBinding
	for i := range ctx.Bound.Relations {
		candidate := &ctx.Bound.Relations[i]
		if candidate.IsCTE || candidate.OID == 0 || !queryJoinSameReference(candidate.Reference, ref) {
			continue
		}
		if binding != nil {
			return nil, nil, false
		}
		binding = candidate
	}
	if binding == nil || binding.Reference.HasColumnAliases {
		return nil, nil, false
	}
	var relation *pgdb.Relation
	for _, candidate := range ctx.Relations {
		if candidate == nil || candidate.OID != binding.OID {
			continue
		}
		if relation != nil && relation != candidate {
			return nil, nil, false
		}
		relation = candidate
	}
	if relation == nil || relation.Name != binding.Reference.Name.Value || len(relation.Columns) == 0 {
		return nil, nil, false
	}
	seen := make(map[string]bool, len(relation.Columns))
	for i := range relation.Columns {
		column := &relation.Columns[i]
		if column.AttributeNumber <= 0 || column.Name == "" || seen[column.Name] {
			return nil, nil, false
		}
		seen[column.Name] = true
	}
	return relation, binding, true
}

func queryJoinSameReference(left, right parser.RelationRef) bool {
	return left.QueryBlockID == right.QueryBlockID && left.Location.StartOffset == right.Location.StartOffset &&
		left.Name.Value == right.Name.Value && left.Schema.Value == right.Schema.Value && left.Alias.Value == right.Alias.Value
}

func queryJoinCatalogComplete(ctx *AnalyzeContext, refs ...[]parser.RelationRef) bool {
	for _, group := range refs {
		for _, ref := range group {
			if _, _, ok := queryJoinCatalogRelation(ctx, ref); !ok {
				return false
			}
		}
	}
	return true
}

func queryJoinResolveColumn(ctx *AnalyzeContext, ref parser.ColumnReference) (queryJoinCatalogColumn, bool) {
	if ctx == nil || ctx.Bound == nil || ref.Column.Value == "" {
		return queryJoinCatalogColumn{}, false
	}
	var found queryJoinCatalogColumn
	for i := range ctx.Bound.Relations {
		binding := &ctx.Bound.Relations[i]
		if binding.Reference.QueryBlockID != ref.QueryBlockID || binding.IsCTE || binding.OID == 0 {
			continue
		}
		qualifier := binding.Reference.Alias.Value
		if qualifier == "" {
			qualifier = binding.Reference.Name.Value
		}
		if ref.Relation.Value != "" && ref.Relation.Value != qualifier {
			continue
		}
		relation, _, ok := queryJoinCatalogRelation(ctx, binding.Reference)
		if !ok || (ref.Schema.Value != "" && (binding.Reference.Alias.Value != "" || ref.Schema.Value != relation.Schema)) {
			continue
		}
		for j := range relation.Columns {
			column := &relation.Columns[j]
			if column.Name != ref.Column.Value {
				continue
			}
			if found.column != nil {
				return queryJoinCatalogColumn{}, false
			}
			found = queryJoinCatalogColumn{relation: relation, column: column, binding: binding}
		}
	}
	return found, found.column != nil
}

func queryJoinReferenceMatchesBinding(ref parser.RelationRef, binding *parser.RelationBinding) bool {
	return binding != nil && queryJoinSameReference(ref, binding.Reference)
}

func queryJoinFactIssue(ctx *AnalyzeContext, fact parser.QueryJoinFact, ruleName, category string, severity analysis.Severity, relation *pgdb.Relation, column string, description string, summary, reason string) *analysis.Issue {
	issue := &analysis.Issue{
		Rule: ruleName, Source: analysis.IssueSourceCombined, Category: category,
		Type: strings.TrimPrefix(ruleName, "PG."), Severity: severity, Clause: fact.Clause,
		Column: column, Location: analysisLocation(fact.Location), Description: description,
		Suggestions: []*analysis.Suggestion{{
			ID: ruleName + ".REVIEW", Type: analysis.SuggestionRewrite,
			Summary: summary, Reason: reason,
		}},
	}
	if relation != nil {
		issue.Schema, issue.Table = relation.Schema, relation.Name
	}
	return issue
}

type outerJoinFilterRejectsNullsRule struct{}

func (outerJoinFilterRejectsNullsRule) Name() string { return "PG.OUTER_JOIN_FILTER_REJECTS_NULLS" }
func (outerJoinFilterRejectsNullsRule) SubRules() []string {
	return []string{"PG.OUTER_JOIN_FILTER_REJECTS_NULLS.REVIEW"}
}
func (outerJoinFilterRejectsNullsRule) Requirements() Requirement { return RequiresAST }
func (rule outerJoinFilterRejectsNullsRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || ctx.Statement == nil {
		return nil
	}
	var issues []*analysis.Issue
	for _, fact := range ctx.Statement.QueryJoinFacts {
		if fact.Kind != parser.QueryJoinOuter || !fact.RelationsComplete || len(fact.NullRejecting) == 0 ||
			!queryJoinCatalogComplete(ctx, fact.LeftRelations, fact.RightRelations) {
			continue
		}
		for _, predicate := range fact.NullRejecting {
			column, ok := queryJoinResolveColumn(ctx, predicate.Column)
			if !ok || !queryJoinColumnInRelations(column, fact.NullableRelations) || !queryJoinNullRejectionProven(ctx, predicate, column.column) {
				continue
			}
			issueFact := fact
			issueFact.Location = predicate.Location
			description := localize(ctx.Catalog, ctx.Language, outerJoinFilterRejectsNullsDescriptionMessage, map[string]any{
				"Column": column.column.Name, "JoinType": fact.JoinType,
			})
			issues = append(issues, queryJoinFactIssue(ctx, issueFact, rule.Name(), "CORRECTNESS", analysis.SeverityWarning, column.relation, column.column.Name, description,
				localize(ctx.Catalog, ctx.Language, outerJoinFilterRejectsNullsSummaryMessage, nil),
				localize(ctx.Catalog, ctx.Language, outerJoinFilterRejectsNullsReasonMessage, nil)))
		}
	}
	return issues
}

func queryJoinColumnInRelations(column queryJoinCatalogColumn, relations []parser.RelationRef) bool {
	for _, relation := range relations {
		if queryJoinReferenceMatchesBinding(relation, column.binding) {
			return true
		}
	}
	return false
}

func queryJoinNullRejectionProven(ctx *AnalyzeContext, predicate parser.QueryJoinNullPredicate, column *pgdb.Column) bool {
	if column == nil {
		return false
	}
	if predicate.Operator == "IS NOT NULL" {
		return true
	}
	explicitBuiltin := strings.HasPrefix(predicate.Operator, "pg_catalog.")
	if (!explicitBuiltin && (ctx == nil || !ctx.BuiltinOperatorsVisible)) || queryJoinBuiltinOpclass(column) == "" {
		return false
	}
	if column.TypeOID == 1043 {
		// varchar comparisons coerce to text; an exact extension overload can
		// take precedence over the builtin coercion even with pg_catalog first.
		return false
	}
	operator := strings.TrimPrefix(predicate.Operator, "pg_catalog.")
	if operator == "~~" || operator == "!~~" || operator == "~~*" || operator == "!~~*" {
		if column.TypeOID != 25 {
			return false
		}
	}
	if predicate.Peer.Column.Value != "" {
		peer, ok := queryJoinResolveColumn(ctx, predicate.Peer)
		if !ok || !queryJoinBuiltinType(peer.column.TypeOID) || peer.column.TypeOID != column.TypeOID || queryJoinBuiltinOpclass(peer.column) == "" {
			return false
		}
	} else if !queryJoinValueMatchesColumn(predicate.ValueType, predicate.ValueExplicit, column) {
		return false
	}
	switch operator {
	case "=", "<>", "!=", "<", "<=", ">", ">=", "~~", "!~~", "~~*", "!~~*":
		return true
	default:
		return false
	}
}

func queryJoinValueMatchesColumn(valueType string, explicit bool, column *pgdb.Column) bool {
	if column == nil || valueType == "" {
		return false
	}
	if explicit && !strings.HasPrefix(valueType, "pg_catalog.") {
		return false
	}
	if valueType == "unknown" && !explicit {
		return true
	}
	return queryJoinBuiltinValueTypeOID(valueType) == column.TypeOID
}

func queryJoinBuiltinValueTypeOID(valueType string) uint32 {
	valueType = strings.TrimPrefix(valueType, "pg_catalog.")
	switch valueType {
	case "bool", "boolean":
		return 16
	case "int8", "bigint":
		return 20
	case "int2", "smallint":
		return 21
	case "int", "int4", "integer":
		return 23
	case "text":
		return 25
	case "bpchar", "char", "character":
		return 1042
	case "varchar", "character varying":
		return 1043
	case "date":
		return 1082
	case "timestamp", "timestamp without time zone":
		return 1114
	case "timestamptz", "timestamp with time zone":
		return 1184
	case "numeric", "decimal":
		return 1700
	case "uuid":
		return 2950
	default:
		return 0
	}
}

// queryJoinBuiltinOpclass pairs immutable builtin type identities with the
// actual default B-tree equality semantics, including blank-padded bpchar.
func queryJoinBuiltinOpclass(column *pgdb.Column) string {
	if column == nil {
		return ""
	}
	types := map[uint32][2]string{
		16: {"bool", "bool_ops"}, 20: {"int8", "int8_ops"}, 21: {"int2", "int2_ops"},
		23: {"int4", "int4_ops"}, 25: {"text", "text_ops"}, 1042: {"bpchar", "bpchar_ops"},
		1043: {"varchar", "text_ops"}, 1082: {"date", "date_ops"}, 1114: {"timestamp", "timestamp_ops"},
		1184: {"timestamptz", "timestamptz_ops"}, 1700: {"numeric", "numeric_ops"}, 2950: {"uuid", "uuid_ops"},
	}
	entry, ok := types[column.TypeOID]
	if !ok || column.TypeName != entry[0] {
		return ""
	}
	return entry[1]
}

func queryJoinBuiltinType(oid uint32) bool {
	switch oid {
	case 16, 20, 21, 23, 25, 1042, 1043, 1082, 1114, 1184, 1700, 2950:
		return true
	default:
		return false
	}
}

type naturalJoinSchemaCouplingRule struct{}

func (naturalJoinSchemaCouplingRule) Name() string { return "PG.NATURAL_JOIN_SCHEMA_COUPLING" }
func (naturalJoinSchemaCouplingRule) SubRules() []string {
	return []string{"PG.NATURAL_JOIN_SCHEMA_COUPLING.REVIEW"}
}
func (naturalJoinSchemaCouplingRule) Requirements() Requirement { return RequiresAST }
func (rule naturalJoinSchemaCouplingRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || ctx.Statement == nil {
		return nil
	}
	var issues []*analysis.Issue
	for _, fact := range ctx.Statement.QueryJoinFacts {
		if fact.Kind != parser.QueryJoinNatural || !fact.RelationsComplete || len(fact.LeftRelations) != 1 || len(fact.RightRelations) != 1 {
			continue
		}
		left, _, leftOK := queryJoinCatalogRelation(ctx, fact.LeftRelations[0])
		right, _, rightOK := queryJoinCatalogRelation(ctx, fact.RightRelations[0])
		if !leftOK || !rightOK {
			continue
		}
		rightColumns := make(map[string]bool, len(right.Columns))
		for _, column := range right.Columns {
			rightColumns[column.Name] = true
		}
		var keys []string
		for _, column := range left.Columns {
			if rightColumns[column.Name] {
				keys = append(keys, column.Name)
			}
		}
		sort.Strings(keys)
		keyText := strings.Join(keys, ", ")
		if keyText == "" {
			keyText = "(none)"
		}
		description := localize(ctx.Catalog, ctx.Language, naturalJoinSchemaCouplingDescriptionMessage, map[string]any{"JoinType": fact.JoinType, "Keys": keyText})
		issues = append(issues, queryJoinFactIssue(ctx, fact, rule.Name(), "MAINTAINABILITY", analysis.SeverityWarning, right, strings.Join(keys, ", "), description,
			localize(ctx.Catalog, ctx.Language, naturalJoinSchemaCouplingSummaryMessage, nil),
			localize(ctx.Catalog, ctx.Language, naturalJoinSchemaCouplingReasonMessage, nil)))
	}
	return issues
}

type unusedOuterJoinRule struct{}

func (unusedOuterJoinRule) Name() string { return "PG.UNUSED_OUTER_JOIN" }
func (unusedOuterJoinRule) SubRules() []string {
	return []string{"PG.UNUSED_OUTER_JOIN.REVIEW"}
}
func (unusedOuterJoinRule) Requirements() Requirement { return RequiresAST }
func (rule unusedOuterJoinRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || ctx.Statement == nil {
		return nil
	}
	var issues []*analysis.Issue
	for _, fact := range ctx.Statement.QueryJoinFacts {
		if fact.Kind != parser.QueryJoinUnusedOuter || !fact.RelationsComplete || fact.RelationReferenced || fact.HasUnqualifiedStar ||
			!queryJoinCatalogComplete(ctx, fact.LeftRelations, fact.RightRelations) {
			continue
		}
		relation, binding, ok := queryJoinCatalogRelation(ctx, fact.Relation)
		if !ok || queryJoinUnqualifiedReferenceMayUse(ctx, fact.References, relation, binding) {
			continue
		}
		proven := queryJoinAtMostOneMatch(ctx, fact, relation, binding)
		message := unusedOuterJoinUnprovenDescriptionMessage
		if proven {
			message = unusedOuterJoinProvenDescriptionMessage
		}
		description := localize(ctx.Catalog, ctx.Language, message, map[string]any{"Table": relation.Name})
		issues = append(issues, queryJoinFactIssue(ctx, fact, rule.Name(), "MAINTAINABILITY", analysis.SeverityInfo, relation, "", description,
			localize(ctx.Catalog, ctx.Language, unusedOuterJoinSummaryMessage, nil),
			localize(ctx.Catalog, ctx.Language, unusedOuterJoinReasonMessage, nil)))
	}
	return issues
}

func queryJoinUnqualifiedReferenceMayUse(ctx *AnalyzeContext, refs []parser.ColumnReference, relation *pgdb.Relation, binding *parser.RelationBinding) bool {
	for _, ref := range refs {
		if ref.Relation.Value != "" {
			continue
		}
		for i := range relation.Columns {
			if relation.Columns[i].Name == ref.Column.Value {
				// Merged USING/NATURAL namespaces and ambiguous unqualified names are
				// deliberately treated as uses of the candidate relation.
				resolved, ok := queryJoinResolveColumn(ctx, ref)
				if !ok || queryJoinReferenceMatchesBinding(resolved.binding.Reference, binding) {
					return true
				}
				break
			}
		}
	}
	return false
}

func queryJoinAtMostOneMatch(ctx *AnalyzeContext, fact parser.QueryJoinFact, relation *pgdb.Relation, binding *parser.RelationBinding) bool {
	equalities := make(map[string]bool)
	for _, predicate := range fact.JoinPredicates {
		explicitBuiltin := strings.HasPrefix(predicate.Operator, "pg_catalog.")
		if strings.TrimPrefix(predicate.Operator, "pg_catalog.") != "=" || (!explicitBuiltin && (ctx == nil || !ctx.BuiltinOperatorsVisible)) {
			continue
		}
		left, leftOK := queryJoinResolveColumn(ctx, predicate.Left)
		right, rightOK := queryJoinResolveColumn(ctx, predicate.Right)
		if !leftOK || !rightOK {
			continue
		}
		candidate, peer := left, right
		if !queryJoinReferenceMatchesBinding(candidate.binding.Reference, binding) {
			candidate, peer = right, left
		}
		if !queryJoinReferenceMatchesBinding(candidate.binding.Reference, binding) || !queryJoinColumnInRelations(peer, queryJoinOppositeRelations(fact)) ||
			candidate.column.TypeOID == 0 || candidate.column.TypeOID == 1043 || candidate.column.TypeOID != peer.column.TypeOID || !queryJoinBuiltinType(candidate.column.TypeOID) ||
			queryJoinBuiltinOpclass(candidate.column) == "" || queryJoinBuiltinOpclass(peer.column) == "" || candidate.column.CollationOID != peer.column.CollationOID {
			continue
		}
		equalities[candidate.column.Name] = true
	}
	for _, key := range queryJoinUsableUniqueKeys(relation, false) {
		covered := true
		for _, name := range key {
			covered = covered && equalities[name]
		}
		if covered {
			return true
		}
	}
	return false
}

func queryJoinOppositeRelations(fact parser.QueryJoinFact) []parser.RelationRef {
	for _, relation := range fact.RightRelations {
		if queryJoinSameReference(relation, fact.Relation) {
			return fact.LeftRelations
		}
	}
	return fact.RightRelations
}

type limitOrderNotUniqueRule struct{}

func (limitOrderNotUniqueRule) Name() string { return "PG.LIMIT_ORDER_NOT_UNIQUE" }
func (limitOrderNotUniqueRule) SubRules() []string {
	return []string{"PG.LIMIT_ORDER_NOT_UNIQUE.REVIEW"}
}
func (limitOrderNotUniqueRule) Requirements() Requirement { return RequiresAST }
func (rule limitOrderNotUniqueRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || ctx.Statement == nil {
		return nil
	}
	var issues []*analysis.Issue
	for _, fact := range ctx.Statement.QueryJoinFacts {
		if fact.Kind != parser.QueryJoinLimitOrder || !fact.HasPagination || !fact.RelationsComplete || !fact.ExpressionsComplete || len(fact.Columns) == 0 ||
			!queryJoinCatalogComplete(ctx, fact.LeftRelations) {
			continue
		}
		if len(fact.LeftRelations) == 1 {
			unique, relation := queryJoinSingleRelationColumnsUnique(ctx, fact, true)
			if unique {
				continue
			}
			description := localize(ctx.Catalog, ctx.Language, limitOrderNotUniqueDescriptionMessage, nil)
			issues = append(issues, queryJoinFactIssue(ctx, fact, rule.Name(), "CORRECTNESS", analysis.SeverityWarning, relation, queryJoinColumnNames(fact.Columns), description,
				localize(ctx.Catalog, ctx.Language, limitOrderNotUniqueSummaryMessage, nil),
				localize(ctx.Catalog, ctx.Language, limitOrderNotUniqueReasonMessage, nil)))
			continue
		}
		if queryJoinMultiRelationColumnsUnique(ctx, fact) {
			continue
		}
		description := localize(ctx.Catalog, ctx.Language, limitOrderNotUniqueDescriptionMessage, nil)
		issues = append(issues, queryJoinFactIssue(ctx, fact, rule.Name(), "CORRECTNESS", analysis.SeverityWarning, nil, queryJoinColumnNames(fact.Columns), description,
			localize(ctx.Catalog, ctx.Language, limitOrderNotUniqueSummaryMessage, nil),
			localize(ctx.Catalog, ctx.Language, limitOrderNotUniqueReasonMessage, nil)))
	}
	return issues
}

type redundantDistinctRule struct{}

func (redundantDistinctRule) Name() string              { return "PG.REDUNDANT_DISTINCT" }
func (redundantDistinctRule) SubRules() []string        { return []string{"PG.REDUNDANT_DISTINCT.REVIEW"} }
func (redundantDistinctRule) Requirements() Requirement { return RequiresAST }
func (rule redundantDistinctRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if ctx == nil || ctx.Statement == nil {
		return nil
	}
	var issues []*analysis.Issue
	for _, fact := range ctx.Statement.QueryJoinFacts {
		if fact.Kind != parser.QueryJoinDistinct || !fact.RelationsComplete || !fact.ExpressionsComplete || len(fact.LeftRelations) != 1 ||
			!queryJoinCatalogComplete(ctx, fact.LeftRelations) {
			continue
		}
		unique, relation := queryJoinSingleRelationColumnsUnique(ctx, fact, true)
		if !unique || relation == nil {
			continue
		}
		keys := queryJoinProjectedUniqueKey(ctx, fact, relation)
		if len(keys) == 0 {
			continue
		}
		description := localize(ctx.Catalog, ctx.Language, redundantDistinctDescriptionMessage, map[string]any{"Keys": strings.Join(keys, ", "), "Table": relation.Name})
		issues = append(issues, queryJoinFactIssue(ctx, fact, rule.Name(), "PERFORMANCE", analysis.SeverityInfo, relation, strings.Join(keys, ", "), description,
			localize(ctx.Catalog, ctx.Language, redundantDistinctSummaryMessage, nil),
			localize(ctx.Catalog, ctx.Language, redundantDistinctReasonMessage, nil)))
	}
	return issues
}

func queryJoinMultiRelationColumnsUnique(ctx *AnalyzeContext, fact parser.QueryJoinFact) bool {
	if len(fact.LeftRelations) < 2 {
		return false
	}
	available := make(map[*parser.RelationBinding]map[string]bool)
	for _, ref := range fact.Columns {
		column, ok := queryJoinResolveColumn(ctx, ref)
		if !ok {
			return false
		}
		if available[column.binding] == nil {
			available[column.binding] = make(map[string]bool)
		}
		available[column.binding][column.column.Name] = true
	}
	for _, ref := range fact.LeftRelations {
		relation, binding, ok := queryJoinCatalogRelation(ctx, ref)
		if !ok {
			return false
		}
		covered := false
		for _, key := range queryJoinUsableUniqueKeys(relation, true) {
			keyCovered := true
			for _, name := range key {
				column := queryJoinRelationColumn(relation, name)
				keyCovered = keyCovered && column != nil && !column.Nullable && available[binding][name]
			}
			if keyCovered {
				covered = true
				break
			}
		}
		if !covered {
			return false
		}
	}
	return true
}

func queryJoinRelationColumn(relation *pgdb.Relation, name string) *pgdb.Column {
	if relation == nil {
		return nil
	}
	for i := range relation.Columns {
		if relation.Columns[i].Name == name {
			return &relation.Columns[i]
		}
	}
	return nil
}

func queryJoinSingleRelationColumnsUnique(ctx *AnalyzeContext, fact parser.QueryJoinFact, nullSafe bool) (bool, *pgdb.Relation) {
	if len(fact.LeftRelations) != 1 {
		return false, nil
	}
	relation, binding, ok := queryJoinCatalogRelation(ctx, fact.LeftRelations[0])
	if !ok {
		return false, nil
	}
	available := make(map[string]bool)
	if fact.ProjectionIncludesAll {
		for _, column := range relation.Columns {
			available[column.Name] = true
		}
	}
	for _, ref := range fact.Columns {
		column, resolved := queryJoinResolveColumn(ctx, ref)
		if !resolved || !queryJoinReferenceMatchesBinding(column.binding.Reference, binding) {
			continue
		}
		available[column.column.Name] = true
	}
	for _, key := range queryJoinUsableUniqueKeys(relation, nullSafe) {
		covered := true
		for _, name := range key {
			covered = covered && available[name]
		}
		if covered {
			return true, relation
		}
	}
	return false, relation
}

func queryJoinProjectedUniqueKey(ctx *AnalyzeContext, fact parser.QueryJoinFact, relation *pgdb.Relation) []string {
	available := make(map[string]bool)
	if fact.ProjectionIncludesAll {
		for _, column := range relation.Columns {
			available[column.Name] = true
		}
	}
	for _, ref := range fact.Columns {
		if column, ok := queryJoinResolveColumn(ctx, ref); ok && column.relation == relation {
			available[column.column.Name] = true
		}
	}
	for _, key := range queryJoinUsableUniqueKeys(relation, true) {
		covered := true
		for _, name := range key {
			covered = covered && available[name]
		}
		if covered {
			return key
		}
	}
	return nil
}

func queryJoinUsableUniqueKeys(relation *pgdb.Relation, nullSafe bool) [][]string {
	if relation == nil || relation.HasSubclasses || len(relation.Columns) == 0 {
		return nil
	}
	columns := make(map[string]*pgdb.Column, len(relation.Columns))
	for i := range relation.Columns {
		columns[relation.Columns[i].Name] = &relation.Columns[i]
	}
	var result [][]string
	for _, index := range relation.Indexes {
		if (!index.Unique && !index.Primary) || !index.UniqueImmediate || !index.Valid || !index.Ready || !index.Live || index.AccessMethod != "btree" ||
			index.Predicate != "" || index.Expression != "" || len(index.KeyColumns) == 0 ||
			len(index.OperatorClasses) != len(index.KeyColumns) || len(index.Collations) != len(index.KeyColumns) ||
			len(index.OperatorClassBuiltinDefault) != len(index.KeyColumns) || len(index.CollationOIDs) != len(index.KeyColumns) {
			continue
		}
		valid := true
		for position, name := range index.KeyColumns {
			column := columns[name]
			if column == nil || !queryJoinBuiltinType(column.TypeOID) || !index.OperatorClassBuiltinDefault[position] ||
				queryJoinBuiltinOpclass(column) == "" || index.OperatorClasses[position] != queryJoinBuiltinOpclass(column) {
				valid = false
				break
			}
			expectedCollation := ""
			if column.CollationOID != 0 {
				expectedCollation = column.CollationName
			}
			if expectedCollation == "" && column.CollationOID != 0 || index.Collations[position] != expectedCollation || index.CollationOIDs[position] != column.CollationOID {
				valid = false
				break
			}
			if nullSafe && column.Nullable && !index.NullsNotDistinct {
				valid = false
				break
			}
		}
		if valid {
			result = append(result, append([]string(nil), index.KeyColumns...))
		}
	}
	sort.SliceStable(result, func(i, j int) bool { return strings.Join(result[i], "\x00") < strings.Join(result[j], "\x00") })
	return result
}

func queryJoinColumnNames(columns []parser.ColumnReference) string {
	names := make([]string, 0, len(columns))
	seen := make(map[string]bool)
	for _, column := range columns {
		if column.Column.Value != "" && !seen[column.Column.Value] {
			seen[column.Column.Value] = true
			names = append(names, column.Column.Value)
		}
	}
	return strings.Join(names, ", ")
}
