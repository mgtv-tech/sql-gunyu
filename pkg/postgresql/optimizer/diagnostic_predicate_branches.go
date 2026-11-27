package optimizer

import (
	"sort"
	"strconv"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisinput"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

// coordinatePredicateBranches combines a native observation with an existing
// syntactic finding only after matching its AST leaf, occurrence and ordinary
// key. OR siblings and every unrelated diagnostic remain independent.
func coordinatePredicateBranches(ctx *AnalyzeContext, issues []*analysis.Issue, clauses []parser.PredicateClause) []*analysis.Issue {
	if !catalogScopedContextAvailable(ctx) || ctx.Plan == nil || ctx.Plan.Root == nil || len(ctx.Statement.NativeNodeTypes) == 0 {
		return issues
	}
	result := append([]*analysis.Issue(nil), issues...)
	removed := map[int]bool{}
	type nativeAtom struct {
		parser.PredicateAtom
		qualified, unqualified string
	}
	nativeAtoms := map[string][]nativeAtom{}
	parseNative := func(expression string) []nativeAtom {
		if atoms, ok := nativeAtoms[expression]; ok {
			return atoms
		}
		var atoms []nativeAtom
		if statement, err := parser.Parse("SELECT 1 WHERE " + expression); err == nil {
			for _, clause := range statement.PredicateClauses() {
				if clause.QueryBlockID == 0 && clause.Complete {
					for _, branch := range clause.Branches {
						for _, atom := range branch {
							atoms = append(atoms, nativeAtom{atom, atom.Identity(false), atom.Identity(true)})
						}
					}
				}
			}
		}
		nativeAtoms[expression] = atoms
		return atoms
	}
	for i, issue := range issues {
		if issue == nil || issue.Severity > analysis.SeverityWarning || issue.Location == nil || (issue.Rule != "PG.PREDICATE_EXPRESSION" && issue.Rule != "PG.LEADING_WILDCARD_LIKE") {
			continue
		}
		fact, atom, index, column, ok := blockedPredicateLeaf(ctx, issue, clauses)
		if !ok {
			continue
		}
		qualified, unqualified := atom.Identity(false), atom.Identity(true)
		var observed *explain.PlanNode
		walkPlan(ctx.Plan.Root, func(node *explain.PlanNode) {
			if !catalogSeqScan(node) || node.Path == "" || !catalogPlanMatches(ctx, node, column) {
				return
			}
			matches := false
			check := func(owner *explain.PlanNode) {
				for _, condition := range owner.Conditions {
					if fact.Clause == "WHERE" && condition.Kind != "Filter" {
						continue
					}
					if fact.Clause == "JOIN_ON" && condition.Kind != "Join Filter" && condition.Kind != "Hash Cond" && condition.Kind != "Merge Cond" {
						continue
					}
					for _, native := range parseNative(condition.Expression) {
						if qualified != "" && qualified == native.qualified && predicateNativeScopeMatches(ctx, atom, owner) {
							matches = true
							continue
						}
						if fact.Clause == "WHERE" && unqualified != "" && unqualified == native.unqualified && predicateColumnsBelongTo(ctx, atom, column) && nativeColumnsBelongTo(native.PredicateAtom, column) {
							matches = true
						}
					}
				}
			}
			if fact.Clause == "WHERE" {
				check(node)
			} else {
				walkPlan(ctx.Plan.Root, func(join *explain.PlanNode) {
					if (join.NodeType != "Nested Loop" && join.NodeType != "Hash Join" && join.NodeType != "Merge Join") || !catalogSubtreeMatches(ctx, join, column) {
						return
					}
					// An ON condition cannot explain scanning the preserved side.
					if join.JoinType == "Full" {
						return
					}
					for pos, child := range join.Children {
						if catalogSubtreeMatches(ctx, child, column) && (((join.JoinType == "Left" || join.JoinType == "Semi" || join.JoinType == "Anti") && pos == 0) || (join.JoinType == "Right" && pos == 1)) {
							return
						}
					}
					check(join)
				})
			}
			if matches {
				if observed != nil {
					observed = &explain.PlanNode{}
				} else {
					observed = node
				}
			}
		})
		if observed == nil || observed.Path == "" {
			continue
		}
		scanIndex := -1
		for n, scan := range issues {
			if scan != nil && scan.Rule == "PG.SEQUENTIAL_SCAN" && len(scan.Targets) == 1 && scan.Targets[0].PlanPath == observed.Path {
				scanIndex = n
				break
			}
		}
		if scanIndex < 0 {
			continue
		}
		cause := *issue
		scan := issues[scanIndex]
		cause.Source = analysis.IssueSourceCombined
		cause.Schema = column.relation.Schema
		cause.Table = column.relation.Name
		cause.Targets = analysisinput.CopyIssueTargets(scan.Targets)
		cause.Targets[0].Clause = cause.Clause
		cause.Targets[0].Location = cause.Location
		cause.Targets[0].QueryBlockID = "qb:" + strconv.Itoa(fact.QueryBlockID)
		cause.Targets[0].Columns = []string{fact.Column.Column.Value}
		cause.Targets[0].PredicateSources = predicateSources(clauses, fact.Column)
		cause.Evidence = append(append([]analysis.EvidenceRef(nil), cause.Evidence...), scan.Evidence...)
		cause.Suggestions = append(append([]*analysis.Suggestion(nil), cause.Suggestions...), scan.Suggestions...)
		allBranches := predicateInEveryBranch(fact, clauses)
		if allBranches && scan.Severity > cause.Severity {
			cause.Severity = scan.Severity
		}
		alias := observed.Alias
		if alias == "" {
			alias = observed.Relation
		}
		describe(&cause, ctx.Catalog, ctx.Language, predicateObservedScanMessage, map[string]any{"Column": column.column.Name, "Alias": alias, "Rows": observed.PlanRows, "Index": index, "Expression": atom.ExpressionSQL(), "AccessMethod": observed.NodeType})
		result[i] = &cause
		// An OR branch may explain only part of a scan. Keep the aggregate
		// observation unless every branch has this same blocked predicate.
		if allBranches {
			removed[scanIndex] = true
		}
	}
	filtered := make([]*analysis.Issue, 0, len(result))
	for i, issue := range result {
		if !removed[i] {
			filtered = append(filtered, issue)
		}
	}
	return filtered
}

func blockedPredicateLeaf(ctx *AnalyzeContext, issue *analysis.Issue, clauses []parser.PredicateClause) (parser.Condition, parser.PredicateAtom, string, catalogColumn, bool) {
	for _, clause := range clauses {
		if !clause.Complete || clause.Clause != issue.Clause {
			continue
		}
		for _, branch := range clause.Branches {
			for _, atom := range branch {
				for _, fact := range atom.Conditions {
					if fact.Location.StartOffset != issue.Location.StartOffset || fact.Location.EndOffset != issue.Location.EndOffset || fact.Column.Column.Value != issue.Column || (issue.Rule == "PG.PREDICATE_EXPRESSION" && fact.Kind != parser.ConditionPredicateExpression) || (issue.Rule == "PG.LEADING_WILDCARD_LIKE" && fact.Kind != parser.ConditionLikePattern) {
						continue
					}
					if len(issue.Targets) == 1 {
						target := issue.Targets[0]
						if target.QueryBlockID != "" && target.QueryBlockID != "qb:"+strconv.Itoa(fact.QueryBlockID) {
							continue
						}
						if target.Alias != "" && target.Alias != fact.Column.Relation.Value {
							continue
						}
					}
					column, ok := resolveCatalogColumn(ctx, fact.Column)
					if !ok || fact.QueryBlockID != column.binding.Reference.QueryBlockID || !relationSupportsIndexAdvice(column.relation) {
						continue
					}
					var indexes []string
					for _, index := range column.relation.Indexes {
						if !liveCatalogIndex(index) {
							continue
						}
						if index.Expression != "" || index.Predicate != "" || len(index.KeyColumns) == 0 {
							return parser.Condition{}, parser.PredicateAtom{}, "", catalogColumn{}, false
						}
						for _, key := range index.KeyColumns {
							if key == "" {
								return parser.Condition{}, parser.PredicateAtom{}, "", catalogColumn{}, false
							}
						}
						if ordinaryCatalogBTree(index, column.relation) && index.KeyColumns[0] == column.column.Name {
							indexes = append(indexes, index.Name)
						}
					}
					if len(indexes) == 0 {
						continue
					}
					// A directly served sibling prevents attributing the entire OR to
					// this blocked key. Within AND, the same-key constraint makes the
					// wrapped occurrence residual, without discarding other diagnostics.
					for _, candidateBranch := range clause.Branches {
						for _, sibling := range candidateBranch {
							for _, condition := range sibling.Conditions {
								if condition.Kind != parser.ConditionIndexPredicate || condition.Negated {
									continue
								}
								if served, ok := resolveCatalogColumn(ctx, condition.Column); ok && served.binding == column.binding && (served.column.Name == column.column.Name || (len(clause.Branches) > 1 && catalogPossibleSearchKey(served, true))) {
									return parser.Condition{}, parser.PredicateAtom{}, "", catalogColumn{}, false
								}
							}
						}
					}
					sort.Strings(indexes)
					return fact, atom, strings.Join(indexes, ", "), column, true
				}
			}
		}
	}
	return parser.Condition{}, parser.PredicateAtom{}, "", catalogColumn{}, false
}

func branchContainsFact(branch []parser.PredicateAtom, fact parser.Condition) bool {
	for _, atom := range branch {
		for _, other := range atom.Conditions {
			if other.Kind == fact.Kind && other.Location == fact.Location && other.QueryBlockID == fact.QueryBlockID {
				return true
			}
		}
	}
	return false
}
func predicateInEveryBranch(fact parser.Condition, clauses []parser.PredicateClause) bool {
	for _, clause := range clauses {
		if clause.QueryBlockID != fact.QueryBlockID || clause.Clause != fact.Clause || !clause.Complete {
			continue
		}
		found := false
		all := true
		for _, branch := range clause.Branches {
			has := branchContainsFact(branch, fact)
			found = found || has
			all = all && has
		}
		if found {
			return all
		}
	}
	return false
}
func predicateColumnsBelongTo(ctx *AnalyzeContext, atom parser.PredicateAtom, column catalogColumn) bool {
	for _, ref := range atom.Columns {
		resolved, ok := resolveCatalogColumn(ctx, ref)
		if !ok || resolved.binding != column.binding {
			return false
		}
	}
	return len(atom.Columns) > 0
}
func nativeColumnsBelongTo(atom parser.PredicateAtom, column catalogColumn) bool {
	alias := column.binding.Reference.Alias.Value
	if alias == "" {
		alias = column.binding.Reference.Name.Value
	}
	for _, ref := range atom.Columns {
		if ref.Relation.Value != "" && ref.Relation.Value != alias {
			return false
		}
		if ref.Schema.Value != "" && ref.Schema.Value != column.relation.Schema {
			return false
		}
	}
	return len(atom.Columns) > 0
}
