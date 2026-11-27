package optimizer

import (
	"strconv"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

// The operand location disambiguates both sides of abs(a.id)=abs(b.id),
// without losing either operand to physical-table or column-name deduplication.
func predicateOperandTargets(statement *parser.Statement, clauses []parser.PredicateClause, fact parser.Condition) []analysis.SQLTarget {
	// Keep legacy hand-built evidence conservative.
	if len(statement.NativeNodeTypes) == 0 {
		return nil
	}
	return []analysis.SQLTarget{{Alias: fact.Column.Relation.Value, QueryBlockID: "qb:" + strconv.Itoa(fact.QueryBlockID), Clause: fact.Clause, Columns: []string{fact.Column.Column.Value}, Location: analysisLocation(fact.Column.Location), BindingStatus: analysis.BindingUnresolved,
		PredicateSources: predicateSources(clauses, fact.Column)}}
}

func predicateSources(clauses []parser.PredicateClause, column parser.ColumnReference) []analysis.PredicateSource {
	var sources []analysis.PredicateSource
	for ci, clause := range clauses {
		if !clause.Complete || clause.QueryBlockID != column.QueryBlockID {
			continue
		}
		for bi, branch := range clause.Branches {
			found := false
			for _, atom := range branch {
				for _, ref := range atom.Columns {
					if ref == column {
						found = true
					}
				}
			}
			if found {
				sources = append(sources, analysis.PredicateSource{QueryBlockID: "qb:" + strconv.Itoa(column.QueryBlockID), Clause: clause.Clause, ClauseOrdinal: ci, BranchOrdinal: bi, Location: *analysisLocation(column.Location)})
			}
		}
	}
	return sources
}

// Textual equality cannot establish scope. Every operand must resolve to a
// unique SQL occurrence and a unique access in the native condition's subtree.
func predicateNativeScopeMatches(ctx *AnalyzeContext, atom parser.PredicateAtom, owner *explain.PlanNode) bool {
	if len(atom.Columns) == 0 {
		return false
	}
	for _, ref := range atom.Columns {
		column, ok := resolveCatalogColumn(ctx, ref)
		if !ok || column.binding.Reference.QueryBlockID != ref.QueryBlockID {
			return false
		}
		matches := 0
		walkPlan(owner, func(node *explain.PlanNode) {
			if catalogPlanMatches(ctx, node, column) {
				matches++
			}
		})
		if matches != 1 {
			return false
		}
	}
	return true
}
