package optimizer

import (
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
)

func candidateMaxColumns(config *OptimizationConfig) int {
	if config != nil && config.MaxIndexColumns > 0 {
		return config.MaxIndexColumns
	}
	return 10
}

// indexPatternForTable adapts already-bound column roles. Physical shape
// enumeration belongs to cost; this adapter never inspects predicate values.
func indexPatternForTable(pt *explain.VirtualTable, info *db.TableInfo, cc *classifiedColumns) cost.IndexPattern {
	pattern := cost.IndexPattern{}
	eligible := func(col string) bool {
		return indexColumnsExist(info, []string{col}) && !isUnsupportedIndexColumnType(getColumnDataType(info, col))
	}
	for _, c := range cc.eqCols {
		if eligible(c.name) {
			pattern.Equality = append(pattern.Equality, c.name)
		}
	}
	for _, c := range cc.inCols {
		if eligible(c.name) {
			pattern.In = append(pattern.In, c.name)
		}
	}
	if len(pattern.In) > 0 &&
		pt.CoveringIndexEligible && pt.Limit != nil && len(cc.sortCols) > 0 &&
		pt.WhereDNF != nil && !pt.WhereDNF.Overflow && len(pt.WhereDNF.Conjuncts) == 1 &&
		pt.BlockPushdown&(explain.VBlockDistinct|explain.VBlockGroupBy|explain.VBlockHaving|explain.VBlockAggregate|explain.VBlockWindow) == 0 &&
		len(pt.SelectSubs) == 0 && len(pt.WhereSubs) == 0 && len(cc.sortCols) == pt.OrderFields.Len() {
		for i, field := range pt.OrderFields.All() {
			column := cc.sortCols[i]
			if field.IsExpr || column.colType != cc.sortCols[0].colType || !eligible(column.name) {
				pattern.TopNOrder = nil
				break
			}
			pattern.TopNOrder = append(pattern.TopNOrder, column.name)
		}
	}
	for _, c := range cc.rangeCols {
		if eligible(c.name) {
			pattern.Range = append(pattern.Range, c.name)
		}
	}
	if pt.JoinLookupFields != nil {
		for _, f := range pt.JoinLookupFields.All() {
			if f.Column != nil && joinFieldBelongsToVirtualTable(pt, f.Column) && eligible(f.Name()) {
				pattern.Join = append(pattern.Join, f.Name())
			}
		}
	}
	required := []string{}
	if pt.CoveringIndexEligible && !pt.HasWildcardProjection && pt.ProjectedColumns != nil {
		required = append(required, pt.ProjectedColumns.Items()...)
	}
	for _, cols := range [][]indexColumn{cc.eqCols, cc.inCols, cc.rangeCols, cc.sortCols, cc.groupCols} {
		for _, column := range cols {
			required = append(required, column.name)
		}
	}
	required = append(required, pattern.Join...)
	// Avoid promoting sibling OR predicates into every branch's shape.
	// Complete covering is independently checked against AllColumns by cost.
	if pt.CoveringIndexEligible && !pt.HasWildcardProjection && (pt.WhereDNF == nil || len(pt.WhereDNF.Conjuncts) <= 1) {
		if pt.AllColumns != nil {
			required = append(required, pt.AllColumns.Items()...)
		}
	}
	for _, col := range required {
		if !isPKColumn(pt, col) && eligible(col) {
			pattern.Required = append(pattern.Required, col)
		}
	}
	return pattern
}

// joinPatternSuggestions also covers lookup-only queries that never enter the
// missing-filter path. Existing diagnostics and their narrow lookup stay intact.
func joinPatternSuggestions(ctx *AnalyzeContext, pt *explain.VirtualTable, issue *Issue, existing []*Suggestion) []*Suggestion {
	info := ctx.TableInfoOf(pt)
	if info == nil {
		return nil
	}
	seen := map[string]bool{}
	for _, suggestion := range existing {
		seen[joinColsToString(suggestion.IndexColumns)] = true
	}
	conjuncts := []*explain.Conjunct{nil}
	if pt.WhereDNF != nil && len(pt.WhereDNF.Conjuncts) > 0 {
		conjuncts = pt.WhereDNF.Conjuncts
	}
	var suggestions []*Suggestion
	for _, conjunct := range conjuncts {
		cc := &classifiedColumns{}
		if conjunct != nil {
			cc, _ = classifyColumnsFromConjunct(conjunct, pt, info, pt.GetRealNameL(), ctx.Language, ctx.Catalog, ctx.OptimizationConfig)
		}
		pattern := indexPatternForTable(pt, info, cc)
		for _, columns := range cost.PatternIndexAlternatives(pattern, candidateMaxColumns(ctx.OptimizationConfig)) {
			key := joinColsToString(columns)
			if seen[key] || existingCoveringIndex(info.GetVirtualIndexes(), columns) != "" {
				continue
			}
			seen[key] = true
			candidate := &candidateIndex{columnNames: columns, candidateType: "PATTERN"}
			if suggestion := buildIndexSuggestion(&AdvisorContext{AnalyzeContext: ctx}, issue.Table, candidate, issue.ID, info); suggestion != nil {
				suggestions = append(suggestions, suggestion)
			}
		}
	}
	return suggestions
}
