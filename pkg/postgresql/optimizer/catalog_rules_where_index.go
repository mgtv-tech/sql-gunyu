package optimizer

import (
	"sort"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser"
)

type whereColumnWithoutIndexRule struct{}

func (whereColumnWithoutIndexRule) Name() string              { return "PG.WHERE_COLUMN_WITHOUT_INDEX" }
func (whereColumnWithoutIndexRule) SubRules() []string        { return nil }
func (whereColumnWithoutIndexRule) Requirements() Requirement { return RequiresAST }
func (rule whereColumnWithoutIndexRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if !catalogContextAvailable(ctx) {
		return nil
	}
	var issues []*analysis.Issue
	seen := make(map[whereIndexKey]bool)
	for _, fact := range ctx.Statement.Conditions {
		if fact.Kind != parser.ConditionIndexPredicate || fact.Clause != "WHERE" {
			continue
		}
		column, ok := resolveCatalogColumn(ctx, fact.Column)
		if !ok || seen[whereIndexIdentity(column)] {
			continue
		}
		seen[whereIndexIdentity(column)] = true
		// Any live search key (including a non-leading B-tree key) prevents a
		// missing-key assertion. This is not a proof that its operator class or
		// partial predicate can service this query. INCLUDE is not a search key.
		if catalogPossibleSearchKey(column, false) || catalogIndexPath(ctx, column) {
			continue
		}
		issue := catalogIssue(ctx, rule.Name(), "WHERE", "PERFORMANCE", column, fact.Location, whereColumnWithoutIndexMessage, map[string]any{"Column": column.column.Name})
		issue.Severity = analysis.SeverityInfo
		issues = append(issues, issue)
	}
	return issues
}

type compositeIndexLeadingColumnRule struct{}

func (compositeIndexLeadingColumnRule) Name() string              { return "PG.COMPOSITE_INDEX_LEADING_COLUMN" }
func (compositeIndexLeadingColumnRule) SubRules() []string        { return nil }
func (compositeIndexLeadingColumnRule) Requirements() Requirement { return RequiresAST }
func (rule compositeIndexLeadingColumnRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if !catalogContextAvailable(ctx) {
		return nil
	}
	// Resolve each fact once. Binding identity keeps self-join aliases separate.
	constrained := make(map[whereIndexKey]bool)
	type target struct {
		column catalogColumn
		fact   parser.Condition
	}
	var targets []target
	seen := make(map[whereIndexKey]bool)
	for _, fact := range ctx.Statement.Conditions {
		if fact.Kind != parser.ConditionIndexPredicate || (fact.Clause != "WHERE" && fact.Clause != "JOIN_ON") {
			continue
		}
		column, ok := resolveCatalogColumn(ctx, fact.Column)
		if !ok {
			continue
		}
		key := whereIndexIdentity(column)
		constrained[key] = true
		if fact.Clause == "WHERE" && !seen[key] {
			targets = append(targets, target{column, fact})
			seen[key] = true
		}
	}
	var issues []*analysis.Issue
	for _, target := range targets {
		column := target.column
		if catalogPossibleSearchKey(column, true) || catalogIndexPath(ctx, column) {
			continue
		}
		leading := make(map[string]bool)
		for _, index := range column.relation.Indexes {
			if !ordinaryCatalogBTree(index, column.relation) || len(index.KeyColumns) < 2 {
				continue
			}
			if constrained[whereIndexKey{column.binding, index.KeyColumns[0]}] {
				continue
			}
			for _, key := range index.KeyColumns[1:] {
				if key == column.column.Name {
					leading[index.KeyColumns[0]] = true
				}
			}
		}
		if len(leading) == 0 {
			continue
		}
		names := make([]string, 0, len(leading))
		for name := range leading {
			names = append(names, quotePGIdentifier(name))
		}
		sort.Strings(names)
		issue := catalogIssue(ctx, rule.Name(), "WHERE", "PERFORMANCE", column, target.fact.Location, compositeIndexLeadingColumnMessage, map[string]any{"Column": column.column.Name, "Leading": strings.Join(names, ", ")})
		issue.Severity = analysis.SeverityInfo
		issues = append(issues, issue)
	}
	return issues
}

type whereIndexKey struct {
	binding *parser.RelationBinding
	column  string
}

func whereIndexIdentity(column catalogColumn) whereIndexKey {
	return whereIndexKey{column.binding, column.column.Name}
}
func liveCatalogIndex(index pgdb.Index) bool { return index.Valid && index.Ready && index.Live }

func catalogPossibleSearchKey(column catalogColumn, requireLeading bool) bool {
	for _, index := range column.relation.Indexes {
		if !liveCatalogIndex(index) {
			continue
		}
		// Expression identity/partial implication are not proved by this model.
		if index.Expression != "" || len(index.KeyColumns) == 0 {
			return true
		}
		for position, key := range index.KeyColumns {
			if key == "" {
				return true
			}
			if key == column.column.Name && (!requireLeading || position == 0 || index.AccessMethod != "btree" || index.Predicate != "") {
				return true
			}
		}
	}
	return false
}

func ordinaryCatalogBTree(index pgdb.Index, relation *pgdb.Relation) bool {
	if !liveCatalogIndex(index) || index.AccessMethod != "btree" || index.Predicate != "" || index.Expression != "" || len(index.KeyColumns) == 0 {
		return false
	}
	for position, key := range index.KeyColumns {
		if key == "" {
			return false
		}
		var column *pgdb.Column
		for i := range relation.Columns {
			if relation.Columns[i].Name == key && relation.Columns[i].AttributeNumber > 0 {
				column = &relation.Columns[i]
				break
			}
		}
		if column == nil {
			return false
		}
		if position < len(index.OperatorClasses) && index.OperatorClasses[position] != "" {
			expected := defaultBTreeOperatorClass(column.TypeName)
			if expected == "" || index.OperatorClasses[position] != expected {
				return false
			}
		}
		if position < len(index.Collations) && index.Collations[position] != "" && index.Collations[position] != column.CollationName {
			return false
		}
	}
	return true
}

func catalogIndexPath(ctx *AnalyzeContext, column catalogColumn) bool {
	if ctx.Plan == nil {
		return false
	}
	found := false
	walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
		switch node.NodeType {
		case "Index Scan", "Index Only Scan", "Bitmap Heap Scan", "Parallel Index Scan", "Parallel Index Only Scan", "Parallel Bitmap Heap Scan":
			found = found || catalogPlanMatches(ctx, node, column)
		}
	})
	return found
}

// Enrich the existing static issue instead of reporting the same expression
// twice. Without positive evidence the original AST diagnostic stays intact.
func enrichPredicateIndexIssue(ctx *AnalyzeContext, fact parser.Condition, issue *analysis.Issue) {
	column, ok := resolveCatalogColumn(ctx, fact.Column)
	if !ok || catalogIndexPath(ctx, column) {
		return
	}
	for _, index := range column.relation.Indexes {
		if liveCatalogIndex(index) && (index.Expression != "" || len(index.KeyColumns) == 0) {
			return
		}
		if liveCatalogIndex(index) {
			for _, key := range index.KeyColumns {
				if key == "" {
					return
				}
			}
		}
	}
	for _, index := range column.relation.Indexes {
		if !ordinaryCatalogBTree(index, column.relation) {
			continue
		}
		for _, key := range index.KeyColumns {
			if key != column.column.Name {
				continue
			}
			issue.Source = analysis.IssueSourceCombined
			issue.Schema, issue.Table = column.relation.Schema, column.relation.Name
			issue.Description = localize(ctx.Catalog, ctx.Language, predicateExistingBTreeMessage, map[string]any{"Column": column.column.Name})
			return
		}
	}
}
