package optimizer

import (
	"math"
	"strings"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

// Catalog columns retain physical binding identity. Nested SELECT references
// require parser-proven projection lineage; native evidence additionally needs
// an unambiguous physical relation and alias across all query blocks.
type catalogColumn struct {
	relation *pgdb.Relation
	column   *pgdb.Column
	binding  *parser.RelationBinding
}

func catalogScopedContextAvailable(ctx *AnalyzeContext) bool {
	return ctx != nil && ctx.Statement != nil && ctx.Bound != nil && ctx.Bound.Statement == ctx.Statement && len(ctx.Relations) > 0
}

func catalogContextAvailable(ctx *AnalyzeContext) bool {
	if !catalogScopedContextAvailable(ctx) {
		return false
	}
	if len(ctx.Statement.QueryBlocks) > 1 || len(ctx.Statement.CTEs) > 0 || len(ctx.Statement.SetOperations) > 0 {
		return false
	}
	for _, feature := range ctx.Statement.Features {
		if feature == parser.FeatureSubquery || feature == parser.FeatureCTE || feature == parser.FeatureSetOperation {
			return false
		}
	}
	return true
}

func catalogRelation(ctx *AnalyzeContext, binding *parser.RelationBinding) *pgdb.Relation {
	if binding == nil || binding.IsCTE || binding.OID == 0 {
		return nil
	}
	var found *pgdb.Relation
	for _, relation := range ctx.Relations {
		if relation != nil && relation.OID == binding.OID {
			if found != nil || relation.Name != binding.Reference.Name.Value ||
				(binding.Reference.Schema.Value != "" && binding.Reference.Schema.Value != relation.Schema) {
				return nil
			}
			found = relation
		}
	}
	return found
}

func resolveCatalogColumn(ctx *AnalyzeContext, ref parser.ColumnReference) (catalogColumn, bool) {
	if !catalogScopedContextAvailable(ctx) || ref.Column.Value == "" {
		return catalogColumn{}, false
	}
	if len(ctx.Statement.QueryBlocks) > 1 {
		// A direct reference in a nested SELECT and a derived output both
		// require parser-owned scope proof. Hand-built/incomplete facts cannot
		// acquire lineage merely by adding a query block number.
		physical, ok := ctx.Statement.DirectColumnProvenance(ref)
		if !ok {
			return catalogColumn{}, false
		}
		ref = physical
	}
	if ref.Relation.Value == "" {
		for _, join := range ctx.Statement.JoinClauses {
			if join.QueryBlockID == ref.QueryBlockID && (join.Natural || join.HasUsing) {
				return catalogColumn{}, false
			}
		}
	}
	var result catalogColumn
	qualifiedMatches := 0
	for i := range ctx.Bound.Relations {
		binding := &ctx.Bound.Relations[i]
		if binding.Reference.QueryBlockID != ref.QueryBlockID {
			continue
		}
		alias := binding.Reference.Alias.Value
		if alias == "" {
			alias = binding.Reference.Name.Value
		}
		if ref.Relation.Value != "" && ref.Relation.Value != alias {
			continue
		}
		relation := catalogRelation(ctx, binding)
		if relation == nil || len(relation.Columns) == 0 {
			return catalogColumn{}, false
		}
		if ref.Schema.Value != "" && (binding.Reference.Alias.Value != "" || ref.Schema.Value != relation.Schema) {
			continue
		}
		if ref.Relation.Value != "" {
			qualifiedMatches++
			if qualifiedMatches > 1 {
				return catalogColumn{}, false
			}
		}
		for j := range relation.Columns {
			column := &relation.Columns[j]
			if column.Name != ref.Column.Value || column.AttributeNumber <= 0 {
				continue
			}
			if result.column != nil {
				return catalogColumn{}, false
			}
			result = catalogColumn{relation: relation, column: column, binding: binding}
		}
	}
	return result, result.column != nil
}

func catalogPlanMatches(ctx *AnalyzeContext, node *explain.PlanNode, column catalogColumn) bool {
	if node == nil || column.relation == nil || column.binding == nil || catalogPlannerAliasUncertain(node.Alias) ||
		(node.RelationOID != 0 && node.RelationOID != column.relation.OID) ||
		(node.Schema != "" && node.Schema != column.relation.Schema) || node.Relation != column.relation.Name {
		return false
	}
	alias := column.binding.Reference.Alias.Value
	if alias == "" {
		alias = column.binding.Reference.Name.Value
	}
	if node.Alias != "" && node.Alias != alias {
		return false
	}
	matches := 0
	for i := range ctx.Bound.Relations {
		binding := &ctx.Bound.Relations[i]
		relation := catalogRelation(ctx, binding)
		if relation == nil || relation.Name != node.Relation || (node.Schema != "" && relation.Schema != node.Schema) || (node.RelationOID != 0 && relation.OID != node.RelationOID) {
			continue
		}
		name := binding.Reference.Alias.Value
		if name == "" {
			name = binding.Reference.Name.Value
		}
		if node.Alias == "" || node.Alias == name {
			matches++
		}
	}
	return matches == 1
}

func catalogColumnSpellings(column catalogColumn, unqualified bool) []string {
	qualifier := column.binding.Reference.Alias.Value
	if qualifier == "" {
		qualifier = column.binding.Reference.Name.Value
	}
	qualifiers := []string{quotePGIdentifier(qualifier)}
	if simpleCatalogIdentifier(qualifier) {
		qualifiers = append(qualifiers, qualifier)
	}
	names := []string{quotePGIdentifier(column.column.Name)}
	if simpleCatalogIdentifier(column.column.Name) {
		names = append(names, column.column.Name)
	}
	var spellings []string
	for _, qualifier := range qualifiers {
		for _, name := range names {
			spellings = append(spellings, qualifier+"."+name)
		}
	}
	if unqualified {
		spellings = append(spellings, names...)
	}
	return spellings
}

func simpleCatalogIdentifier(value string) bool {
	if value == "" {
		return false
	}
	for i, ch := range value {
		if ch != '_' && (ch < 'a' || ch > 'z') && (i == 0 || ch < '0' || ch > '9') {
			return false
		}
	}
	return true
}

func catalogComparison(operator string) bool {
	switch operator {
	case "=", "<>", "!=", "<", "<=", ">", ">=":
		return true
	}
	return false
}

func catalogJoinPredicates(statement *parser.Statement) []parser.Predicate {
	using := statement.DirectUsingComparisons()
	if len(using) == 0 {
		return statement.Predicates
	}
	predicates := make([]parser.Predicate, 0, len(statement.Predicates)+len(using))
	predicates = append(predicates, statement.Predicates...)
	return append(predicates, using...)
}

func catalogJoinComparison(ctx *AnalyzeContext, predicate parser.Predicate, left, right catalogColumn) bool {
	if !predicate.ColumnComparison || !catalogComparison(predicate.Operator) || left.binding == right.binding {
		return false
	}
	for _, using := range ctx.Statement.DirectUsingComparisons() {
		if predicate == using {
			return true
		}
	}
	// Unqualified ON references retain exact source locations. Qualified ones
	// require an exact native join condition, not merely any A_Expr in the AST.
	for _, join := range ctx.Statement.JoinClauses {
		for _, ref := range join.UnqualifiedColumns {
			if join.QueryBlockID == predicate.Column.QueryBlockID && ref.Location.EndOffset > ref.Location.StartOffset &&
				(ref == predicate.Column || ref == predicate.RightColumn) {
				return true
			}
		}
	}
	if ctx.Plan == nil {
		return false
	}
	found := false
	walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
		if node.NodeType != "Nested Loop" && node.NodeType != "Hash Join" && node.NodeType != "Merge Join" {
			return
		}
		if !catalogSubtreeMatches(ctx, node, left) || !catalogSubtreeMatches(ctx, node, right) {
			return
		}
		for _, condition := range node.Conditions {
			if condition.Kind != "Join Filter" && condition.Kind != "Hash Cond" && condition.Kind != "Merge Cond" {
				continue
			}
			if catalogDirectComparison(condition.Expression, predicate.Operator, left, right) {
				found = true
			}
		}
	})
	return found
}

func catalogDirectComparison(expression, operator string, left, right catalogColumn) bool {
	for _, l := range catalogColumnSpellings(left, false) {
		for _, r := range catalogColumnSpellings(right, false) {
			comparison := l + " " + operator + " " + r
			if expression == comparison || expression == "("+comparison+")" {
				return true
			}
			if operator == "=" || operator == "<>" || operator == "!=" {
				comparison = r + " " + operator + " " + l
				if expression == comparison || expression == "("+comparison+")" {
					return true
				}
			}
		}
	}
	return false
}

func catalogSubtreeMatches(ctx *AnalyzeContext, node *explain.PlanNode, column catalogColumn) bool {
	found := false
	walkPlan(node, func(child *explain.PlanNode) { found = found || catalogPlanMatches(ctx, child, column) })
	return found
}

func catalogIssue(ctx *AnalyzeContext, ruleName, clause, category string, column catalogColumn, location parser.Location, message *goi18n.Message, data map[string]any) *analysis.Issue {
	return describe(&analysis.Issue{
		Rule: ruleName, Source: analysis.IssueSourceCombined, Category: category,
		Type: strings.TrimPrefix(ruleName, "PG."), Severity: analysis.SeverityWarning, Clause: clause,
		Schema: column.relation.Schema, Table: column.relation.Name, Column: column.column.Name,
		Location: analysisLocation(location),
	}, ctx.Catalog, ctx.Language, message, data)
}

type orderByWideValueRule struct {
	minimumRows  int64
	minimumWidth int32
}

func (orderByWideValueRule) Name() string              { return "PG.ORDER_BY_WIDE_VALUE" }
func (orderByWideValueRule) SubRules() []string        { return nil }
func (orderByWideValueRule) Requirements() Requirement { return RequiresBoth }
func (rule orderByWideValueRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if !catalogScopedContextAvailable(ctx) || ctx.Plan == nil || rule.minimumRows <= 0 || rule.minimumWidth <= 0 {
		return nil
	}
	var issues []*analysis.Issue
	for _, term := range ctx.Statement.OrderByTerms {
		if term.Kind != parser.ClauseTermColumn {
			continue
		}
		column, ok := resolveCatalogColumn(ctx, term.Column)
		if !ok {
			continue
		}
		width := int32(0)
		for _, stat := range column.relation.Statistics {
			if stat.Column == column.column.Name && !stat.Inherited {
				width = stat.AverageWidth
				break
			}
		}
		if width < rule.minimumWidth {
			continue
		}
		var rows int64
		walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
			if (node.NodeType != "Sort" && node.NodeType != "Incremental Sort") || node.PlanRows < rule.minimumRows || !catalogSubtreeMatches(ctx, node, column) {
				return
			}
			for _, key := range node.SortKeys {
				for _, spelling := range catalogColumnSpellings(column, len(ctx.Bound.Relations) == 1) {
					for _, suffix := range []string{"", " DESC", " ASC", " NULLS FIRST", " NULLS LAST", " DESC NULLS FIRST", " DESC NULLS LAST", " ASC NULLS FIRST", " ASC NULLS LAST"} {
						if key.Expression == spelling+suffix && node.PlanRows > rows {
							rows = node.PlanRows
						}
					}
				}
			}
		})
		if rows > 0 {
			issues = append(issues, catalogIssue(ctx, rule.Name(), "ORDER_BY", "PERFORMANCE", column, term.Location, orderByWideValueDescriptionMessage, map[string]any{"Rows": rows, "Width": width, "Column": column.column.Name}))
		}
	}
	return issues
}

type joinColumnTypeMismatchRule struct{}

func (joinColumnTypeMismatchRule) Name() string              { return "PG.JOIN_COLUMN_TYPE_MISMATCH" }
func (joinColumnTypeMismatchRule) SubRules() []string        { return nil }
func (joinColumnTypeMismatchRule) Requirements() Requirement { return RequiresMetadata }
func (rule joinColumnTypeMismatchRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if !catalogScopedContextAvailable(ctx) {
		return nil
	}
	var issues []*analysis.Issue
	for _, predicate := range catalogJoinPredicates(ctx.Statement) {
		left, lok := resolveCatalogColumn(ctx, predicate.Column)
		right, rok := resolveCatalogColumn(ctx, predicate.RightColumn)
		if !lok || !rok || !catalogJoinComparison(ctx, predicate, left, right) {
			continue
		}
		lf, rf := catalogTypeFamily(left.column.TypeOID), catalogTypeFamily(right.column.TypeOID)
		if lf == "" || rf == "" || lf == rf {
			continue
		}
		issues = append(issues, catalogIssue(ctx, rule.Name(), "JOIN", "CORRECTNESS", left, predicate.Location, joinColumnTypeMismatchDescriptionMessage, map[string]any{"LeftType": lf, "RightType": rf}))
	}
	return issues
}

func catalogTypeFamily(oid uint32) string {
	switch oid {
	case 20, 21, 23, 700, 701, 1700:
		return "numeric"
	case 18, 19, 25, 1042, 1043:
		return "text-like"
	case 1082, 1114, 1184:
		return "date/time"
	case 1083, 1266:
		return "time"
	case 16:
		return "boolean"
	case 17:
		return "bytea"
	case 2950:
		return "uuid"
	case 3802:
		return "jsonb"
	}
	return ""
}

type selectWithoutFilterRule struct {
	minimumTableRows int64
	minimumScanRows  int64
}

func (selectWithoutFilterRule) Name() string              { return "PG.SELECT_WITHOUT_FILTER" }
func (selectWithoutFilterRule) SubRules() []string        { return nil }
func (selectWithoutFilterRule) Requirements() Requirement { return RequiresBoth }
func (rule selectWithoutFilterRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if !catalogContextAvailable(ctx) || ctx.Plan == nil || rule.minimumTableRows <= 0 || rule.minimumScanRows <= 0 || ctx.Statement.Kind != parser.StatementSelect || ctx.Statement.WherePresent {
		return nil
	}
	var issues []*analysis.Issue
	for i := range ctx.Bound.Relations {
		binding := &ctx.Bound.Relations[i]
		relation := catalogRelation(ctx, binding)
		if relation == nil || !catalogLargeRelation(relation, rule.minimumTableRows) {
			continue
		}
		column := catalogColumn{relation: relation, binding: binding, column: &pgdb.Column{}}
		var rows int64
		walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
			if catalogSeqScan(node) && catalogPlanMatches(ctx, node, column) && node.PlanRows >= rule.minimumScanRows && node.PlanRows > rows {
				rows = node.PlanRows
			}
		})
		if rows > 0 {
			issues = append(issues, catalogIssue(ctx, rule.Name(), "WHERE", "PERFORMANCE", column, ctx.Statement.Location, selectWithoutFilterDescriptionMessage, map[string]any{"Rows": rows, "Table": relation.Schema + "." + relation.Name}))
		}
	}
	return issues
}

func catalogLargeRelation(relation *pgdb.Relation, minimum int64) bool {
	return !math.IsNaN(relation.Tuples) && !math.IsInf(relation.Tuples, 0) && relation.Tuples >= float64(minimum)
}
func catalogSeqScan(node *explain.PlanNode) bool {
	return node != nil && (node.NodeType == "Seq Scan" || node.NodeType == "Parallel Seq Scan")
}

type joinColumnWithoutIndexRule struct {
	minimumRows int64
	minimumWork int64
}

func (joinColumnWithoutIndexRule) Name() string              { return "PG.JOIN_COLUMN_WITHOUT_INDEX" }
func (joinColumnWithoutIndexRule) SubRules() []string        { return nil }
func (joinColumnWithoutIndexRule) Requirements() Requirement { return RequiresBoth }
func (rule joinColumnWithoutIndexRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if !catalogScopedContextAvailable(ctx) || ctx.Plan == nil || rule.minimumRows <= 0 || rule.minimumWork <= 0 {
		return nil
	}
	var issues []*analysis.Issue
	for _, predicate := range catalogJoinPredicates(ctx.Statement) {
		if predicate.Operator != "=" || !predicate.ColumnComparison {
			continue
		}
		left, lok := resolveCatalogColumn(ctx, predicate.Column)
		right, rok := resolveCatalogColumn(ctx, predicate.RightColumn)
		if !lok || !rok || !catalogJoinComparison(ctx, predicate, left, right) {
			continue
		}
		walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
			if node.NodeType != "Nested Loop" || len(node.Children) != 2 {
				return
			}
			var outer, inner *explain.PlanNode
			for _, child := range node.Children {
				if child.ParentRelationship == "Outer" {
					outer = child
				}
				if child.ParentRelationship == "Inner" {
					inner = child
				}
			}
			// Materialize/Memoize and multi-relation inner subtrees do not prove
			// repeated physical scans, so only a direct sequential inner qualifies.
			if outer == nil || !catalogSeqScan(inner) || outer.PlanRows <= 1 || inner.PlanRows < rule.minimumRows {
				return
			}
			work := float64(outer.PlanRows) * float64(inner.PlanRows)
			if work < float64(rule.minimumWork) {
				return
			}
			for _, pair := range [][2]catalogColumn{{left, right}, {right, left}} {
				column, other := pair[0], pair[1]
				if !relationSupportsIndexAdvice(column.relation) || !catalogPlanMatches(ctx, inner, column) || !catalogSubtreeMatches(ctx, outer, other) || !catalogLargeRelation(column.relation, rule.minimumRows) || catalogBTreeMayCover(column) {
					continue
				}
				issues = append(issues, catalogIssue(ctx, rule.Name(), "JOIN", "PERFORMANCE", column, predicate.Location, joinColumnWithoutIndexDescriptionMessage, map[string]any{"Table": column.relation.Schema + "." + column.relation.Name, "Column": column.column.Name, "Work": work}))
			}
		})
	}
	return issues
}

func catalogBTreeMayCover(column catalogColumn) bool {
	for _, index := range column.relation.Indexes {
		if index.AccessMethod != "btree" || !index.Valid || !index.Ready || !index.Live {
			continue
		}
		// Partial/expression implication and custom operator classes are not
		// modeled here. A potentially matching prefix suppresses the warning.
		if len(index.KeyColumns) == 0 || index.KeyColumns[0] == "" || index.KeyColumns[0] == column.column.Name {
			return true
		}
	}
	return false
}

type jsonbGINCandidateRule struct{ minimumRows int64 }

func (jsonbGINCandidateRule) Name() string              { return "PG.JSONB_GIN_CANDIDATE" }
func (jsonbGINCandidateRule) SubRules() []string        { return nil }
func (jsonbGINCandidateRule) Requirements() Requirement { return RequiresBoth }
func (rule jsonbGINCandidateRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if !catalogContextAvailable(ctx) || ctx.Plan == nil || rule.minimumRows <= 0 {
		return nil
	}
	var issues []*analysis.Issue
	for _, predicate := range ctx.Statement.Predicates {
		if predicate.ColumnComparison || !catalogJSONBOperator(predicate.Operator) {
			continue
		}
		column, ok := resolveCatalogColumn(ctx, predicate.Column)
		if !ok || column.column.TypeOID != 3802 || !catalogLargeRelation(column.relation, rule.minimumRows) || catalogGINMayCover(column, predicate.Operator) {
			continue
		}
		found := false
		walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
			if !catalogSeqScan(node) || node.PlanRows < rule.minimumRows || !catalogPlanMatches(ctx, node, column) {
				return
			}
			for _, condition := range node.Conditions {
				if condition.Kind != "Filter" {
					continue
				}
				// EXPLAIN prints these direct operands at the start of a filter.
				// Exact identifier boundaries avoid treating JSON extraction,
				// casts, or right-hand operands as direct indexed columns.
				for _, spelling := range catalogColumnSpellings(column, true) {
					prefix := spelling + " " + predicate.Operator + " "
					if strings.HasPrefix(condition.Expression, prefix) || strings.HasPrefix(condition.Expression, "("+prefix) {
						found = true
					}
				}
			}
		})
		if found {
			issues = append(issues, catalogIssue(ctx, rule.Name(), "FILTER", "PERFORMANCE", column, predicate.Location, jsonbGINCandidateDescriptionMessage, map[string]any{"Column": column.column.Name, "Operator": predicate.Operator}))
		}
	}
	return issues
}

func catalogJSONBOperator(operator string) bool {
	switch operator {
	case "@>", "?", "?|", "?&":
		return true
	}
	return false
}
func catalogGINMayCover(column catalogColumn, operator string) bool {
	for _, index := range column.relation.Indexes {
		if index.AccessMethod != "gin" || !index.Valid || !index.Ready || !index.Live {
			continue
		}
		if len(index.KeyColumns) == 0 {
			return true
		}
		for i, key := range index.KeyColumns {
			if key == "" {
				return true
			}
			if key != column.column.Name {
				continue
			}
			if i >= len(index.OperatorClasses) {
				return true
			}
			opclass := index.OperatorClasses[i]
			if opclass == "jsonb_path_ops" || opclass == "pg_catalog.jsonb_path_ops" {
				if operator == "@>" {
					return true
				}
				continue
			}
			// jsonb_ops supports every admitted operator. Unknown opclasses,
			// expressions, and partial predicates cannot prove noncoverage.
			return true
		}
	}
	return false
}

type collationMismatchRule struct{}

func (collationMismatchRule) Name() string              { return "PG.COLLATION_MISMATCH" }
func (collationMismatchRule) SubRules() []string        { return nil }
func (collationMismatchRule) Requirements() Requirement { return RequiresMetadata }
func (rule collationMismatchRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if !catalogContextAvailable(ctx) {
		return nil
	}
	var issues []*analysis.Issue
	for _, predicate := range ctx.Statement.Predicates {
		if !predicate.ColumnComparison || !catalogComparison(predicate.Operator) {
			continue
		}
		left, lok := resolveCatalogColumn(ctx, predicate.Column)
		right, rok := resolveCatalogColumn(ctx, predicate.RightColumn)
		if !lok || !rok || left.column.CollationOID == 0 || right.column.CollationOID == 0 || left.column.CollationOID == right.column.CollationOID {
			continue
		}
		issues = append(issues, catalogIssue(ctx, rule.Name(), "EXPRESSION", "CORRECTNESS", left, predicate.Location, collationMismatchDescriptionMessage, nil))
	}
	return issues
}

// PostgreSQL may suffix duplicate aliases. A textual collision with a SQL
// alias ending in digits cannot prove which occurrence produced this node.
func catalogPlannerAliasUncertain(alias string) bool {
	at := strings.LastIndexByte(alias, '_')
	if at < 0 || at == len(alias)-1 {
		return false
	}
	for _, ch := range alias[at+1:] {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}
