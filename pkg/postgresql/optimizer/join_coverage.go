package optimizer

import (
	"sort"
	"strconv"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
)

var joinIndexCoverageMessage = &goi18n.Message{ID: "PGJoinIndexCoverageDescription", Other: "Table {{.Table}} JOIN columns ({{.Columns}}) lack a complete ordinary B-tree leading prefix. The benefit of an index depends on the join algorithm, selectivity and cost; this does not identify a driving side or prove repeated scans."}

type joinIndexCoverageRule struct{}

func (joinIndexCoverageRule) Name() string              { return "PG.JOIN_INDEX_COVERAGE" }
func (joinIndexCoverageRule) SubRules() []string        { return nil }
func (joinIndexCoverageRule) Requirements() Requirement { return RequiresMetadata }

type joinCoverageSet struct {
	column   catalogColumn
	columns  map[string]bool
	location parser.Location
}

func (rule joinIndexCoverageRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if !catalogScopedContextAvailable(ctx) {
		return nil
	}
	var sets []joinCoverageSet
	add := func(predicates []parser.Predicate) {
		groups := map[*parser.RelationBinding]*joinCoverageSet{}
		var order []*parser.RelationBinding
		for _, predicate := range predicates {
			if predicate.Operator != "=" || !predicate.ColumnComparison {
				continue
			}
			left, lok := resolveCatalogColumn(ctx, predicate.Column)
			right, rok := resolveCatalogColumn(ctx, predicate.RightColumn)
			if !lok || !rok || left.binding == right.binding {
				continue
			}
			for _, column := range []catalogColumn{left, right} {
				if !relationSupportsIndexAdvice(column.relation) {
					continue
				}
				group := groups[column.binding]
				if group == nil {
					group = &joinCoverageSet{column: column, columns: map[string]bool{}, location: predicate.Location}
					groups[column.binding] = group
					order = append(order, column.binding)
				}
				group.columns[column.column.Name] = true
			}
		}
		for _, binding := range order {
			sets = append(sets, *groups[binding])
		}
	}
	for _, clause := range ctx.Statement.PredicateClauses() {
		if clause.Clause != "JOIN_ON" || !clause.Complete {
			continue
		}
		for _, branch := range clause.Branches {
			var predicates []parser.Predicate
			for _, atom := range branch {
				predicates = append(predicates, atom.Comparisons...)
			}
			add(predicates)
		}
	}
	// USING evidence is already scoped to each pair by the parser. Group the
	// same pair together, without combining unrelated nested join operands.
	usingGroups := map[string][]parser.Predicate{}
	var usingOrder []string
	for _, predicate := range ctx.Statement.DirectUsingComparisons() {
		key := strconv.Itoa(predicate.Column.QueryBlockID) + "/" + predicate.Column.Relation.Value + "/" + predicate.RightColumn.Relation.Value
		if _, exists := usingGroups[key]; !exists {
			usingOrder = append(usingOrder, key)
		}
		usingGroups[key] = append(usingGroups[key], predicate)
	}
	for _, key := range usingOrder {
		add(usingGroups[key])
	}
	var issues []*analysis.Issue
	for i, set := range sets {
		redundant := false
		for j, other := range sets {
			if i == j || set.column.binding != other.column.binding || len(other.columns) < len(set.columns) {
				continue
			}
			if joinColumnSubset(set.columns, other.columns) && (len(other.columns) > len(set.columns) || j < i) {
				redundant = true
				break
			}
		}
		if redundant || joinColumnsMayHavePrefix(set.column.relation, set.columns) {
			continue
		}
		names := make([]string, 0, len(set.columns))
		for name := range set.columns {
			names = append(names, name)
		}
		sort.Strings(names)
		issue := catalogIssue(ctx, rule.Name(), "JOIN_ON", "PERFORMANCE", set.column, set.location, joinIndexCoverageMessage, map[string]any{"Table": set.column.relation.Schema + "." + set.column.relation.Name, "Columns": strings.Join(names, ", ")})
		issue.Column = strings.Join(names, ", ")
		alias := set.column.binding.Reference.Alias.Value
		if alias == "" {
			alias = set.column.binding.Reference.Name.Value
		}
		issue.Targets = []analysis.SQLTarget{{Columns: names, Alias: alias, QueryBlockID: "qb" + strconv.Itoa(set.column.binding.Reference.QueryBlockID), Clause: issue.Clause, Location: issue.Location, BindingStatus: analysis.BindingUnresolved}}
		if ctx.Plan != nil {
			var matches []*explain.PlanNode
			walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
				if catalogPlanMatches(ctx, node, set.column) {
					matches = append(matches, node)
				}
			})
			if len(matches) == 1 && matches[0].Path != "" {
				issue.Targets[0].PlanPath = matches[0].Path
			}
		}
		issues = append(issues, issue)
	}
	return issues
}

func joinColumnSubset(left, right map[string]bool) bool {
	for key := range left {
		if !right[key] {
			return false
		}
	}
	return true
}

func joinColumnsMayHavePrefix(relation *pgdb.Relation, columns map[string]bool) bool {
	for _, index := range relation.Indexes {
		if !liveCatalogIndex(index) {
			continue
		}
		// An unmodeled expression/partial/opclass path is not evidence of absence.
		if index.Expression != "" || index.Predicate != "" || len(index.KeyColumns) == 0 {
			return true
		}
		if index.AccessMethod != "btree" {
			continue
		}
		if len(index.KeyColumns) < len(columns) {
			continue
		}
		prefix := map[string]bool{}
		for _, name := range index.KeyColumns[:len(columns)] {
			if name == "" {
				return true
			}
			prefix[name] = true
		}
		if len(prefix) == len(columns) && joinColumnSubset(columns, prefix) {
			return true
		}
	}
	return false
}
