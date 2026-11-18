package cost

import (
	"math"
	"reflect"
	"sort"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

// workIndexSelectivity uses observed marginal evidence before the historical
// future-B-tree records-per-key approximation. Samples are not native dives.
func workIndexSelectivity(conjunct *explain.Conjunct, match *indexMatched, info *db.TableInfo) float64 {
	if match == nil {
		return 1
	}
	if match.MatchedPrefixLen == 0 {
		if match.HashRange() {
			return estimateRangeSelectivityForConjunct(conjunct, match.RangeColumn, info)
		}
		return 1
	}
	prefix := *match
	prefix.RangeColumn = ""
	selectivity := indexDiveEqualForConjunct(conjunct, &prefix, info)
	if selectivity <= 0 {
		if histogram, ok := histogramEqualityPrefixSelectivity(conjunct, &prefix, info); ok {
			selectivity = histogram
		} else {
			selectivity = calculateIndexSelectivityForConjunct(conjunct, &prefix, info)
		}
	}
	if match.HashRange() {
		selectivity *= estimateRangeSelectivityForConjunct(conjunct, match.RangeColumn, info)
	}
	return math.Min(math.Max(selectivity, 0), 1)
}

// workLogicalRows estimates logical output separately from the physical key
// traversed by a particular access path.
func workLogicalRows(expr parser.ExprNode, dnf *explain.DNFResult, info *db.TableInfo) int64 {
	selectivity := workExprSelectivity(expr, info)
	if expr == nil && dnf != nil {
		selectivity = estimateDNFLogicalSelectivity(dnf, info)
	}
	rows := float64(info.GetTableRows()) * clampSelectivity(selectivity)
	if dnf == nil || dnf.Overflow || len(dnf.Conjuncts) != 1 || dnf.Conjuncts[0] == nil {
		return workRoundedRows(rows, info.GetTableRows())
	}
	conjunct := dnf.Conjuncts[0]
	byColumn := map[string][]parser.ExprNode{}
	seen := map[parser.ExprNode]bool{}
	for _, condition := range conjunct.OpConditions.Data() {
		if condition == nil || condition.Expr == nil || seen[condition.Expr] {
			continue
		}
		seen[condition.Expr] = true
		switch condition.Code {
		case explain.OpConditionCodeRange:
			byColumn[condition.ColumnL] = append(byColumn[condition.ColumnL], condition.Expr)
		case explain.OpConditionCodeEq:
			if binary, ok := condition.Expr.(*parser.BinaryOperationExpr); ok && binary.Op == parser.OpEQ {
				if marginal, ok := workEqualityMarginal(condition, info); ok {
					if marginal == 0 {
						return 0
					}
					rows *= marginal / clampSelectivity(estimateExprTreeSelectivity(binary, info))
				}
			}
		}
	}
	columns := make([]string, 0, len(byColumn))
	for column := range byColumn {
		columns = append(columns, column)
	}
	sort.Strings(columns)
	for _, column := range columns {
		bounds := byColumn[column]
		if len(bounds) < 2 {
			continue
		}
		independent := 1.0
		for _, expr := range bounds {
			independent *= clampSelectivity(estimateExprTreeSelectivity(expr, info))
		}
		if independent > 0 {
			rows *= estimateRangeSelectivityForConjunct(conjunct, column, info) / independent
		}
	}
	return workRoundedRows(rows, info.GetTableRows())
}

func workRoundedRows(rows float64, tableRows int64) int64 {
	// Preserve the minimum estimate for possible matches and avoid losing an
	// integral row count to floating-point error during selectivity arithmetic.
	nearest := math.Round(rows)
	if math.Abs(rows-nearest) <= 1e-9 {
		rows = nearest
	}
	if rows >= float64(tableRows) {
		return tableRows
	}
	return int64(math.Max(rows, 1))
}

func workExprSelectivity(expr parser.ExprNode, info *db.TableInfo) float64 {
	switch e := expr.(type) {
	case *parser.ParenthesesExpr:
		return workExprSelectivity(e.Expr, info)
	case *parser.BinaryOperationExpr:
		switch e.Op {
		case parser.OpLogicAnd:
			return workExprSelectivity(e.L, info) * workExprSelectivity(e.R, info)
		case parser.OpLogicOr:
			if selectivity, ok := workBetweenUnion(e.L, e.R, info); ok {
				return selectivity
			}
			return estimateOrSelectivity(workExprSelectivity(e.L, info), workExprSelectivity(e.R, info), false)
		}
	}
	return estimateExprTreeSelectivity(expr, info)
}

// A singleton histogram can estimate a union of ranges on one numeric key
// by counting each bucket once.
func workBetweenUnion(left, right parser.ExprNode, info *db.TableInfo) (float64, bool) {
	a, aOK := left.(*parser.BetweenExpr)
	b, bOK := right.(*parser.BetweenExpr)
	if !aOK || !bOK || a.Not || b.Not {
		return 0, false
	}
	first, second := parser.ExtractColumn(a.Expr), parser.ExtractColumn(b.Expr)
	if first == nil || second == nil || first.CachedTableRef != second.CachedTableRef ||
		first.Schema.L != second.Schema.L || first.Table.L != second.Table.L || first.Name.L != second.Name.L {
		return 0, false
	}
	column := first.GetColumnNameL()
	aLower, aUpper, _, _ := getRangeBounds(a, column)
	bLower, bUpper, _, _ := getRangeBounds(b, column)
	if !fixedOrderKeyValue(info, column, aLower) || !fixedOrderKeyValue(info, column, aUpper) ||
		!fixedOrderKeyValue(info, column, bLower) || !fixedOrderKeyValue(info, column, bUpper) {
		return 0, false
	}
	hist := info.GetColumnHistogram(column)
	if hist == nil || hist.DataType != "numeric" || hist.HistogramType != "singleton" || len(hist.Buckets) == 0 {
		return 0, false
	}
	selectivity, previous := float64(0), float64(0)
	for _, bucket := range hist.Buckets {
		value := bucket.LowerBound
		if (compareValues(aLower, value) <= 0 && compareValues(value, aUpper) <= 0) ||
			(compareValues(bLower, value) <= 0 && compareValues(value, bUpper) <= 0) {
			selectivity += bucket.Frequency - previous
		}
		previous = bucket.Frequency
	}
	return selectivity, true
}

func workEqualityMarginal(condition *explain.OpCondition, info *db.TableInfo) (float64, bool) {
	column, value := condition.ColumnL, condition.Value
	if !fixedOrderKeyValue(info, column, value) {
		return 0, false
	}
	hist := info.GetColumnHistogram(column)
	if hist == nil || hist.HistogramType != "singleton" {
		return 0, false
	}
	_, stringKey := value.(string)
	compare := compareValues
	if stringKey {
		compare = NewHistogramComparatorFromType("string", hist.CollationName, hist.CharsetName).Compare
	}
	selectivity, previous := float64(0), float64(0)
	for _, bucket := range hist.Buckets {
		if compare(bucket.LowerBound, value) == 0 {
			selectivity += bucket.Frequency - previous
		}
		previous = bucket.Frequency
	}
	if selectivity > 0 {
		return selectivity, true
	}
	// An unseen value can occur outside a sample. Only a complete numeric
	// singleton histogram supplies absence evidence without collation rules.
	return 0, !stringKey && previous == 1 && hist.SamplingRate == 1
}

func workFilterImpossible(dnf *explain.DNFResult) bool {
	if dnf == nil || dnf.Overflow || len(dnf.Conjuncts) == 0 {
		return false
	}
	for _, conjunct := range dnf.Conjuncts {
		if conjunct == nil || !workConjunctImpossible(conjunct) {
			return false
		}
	}
	return true
}

func workConjunctImpossible(conjunct *explain.Conjunct) bool {
	for _, condition := range conjunct.Conditions {
		switch expr := condition.(type) {
		case *parser.BinaryOperationExpr:
			switch expr.Op {
			case parser.OpEQ, parser.OpNE, parser.OpLT, parser.OpLE, parser.OpGT, parser.OpGE:
				if isNullValue(expr.L) || isNullValue(expr.R) {
					return true
				}
			}
		case *parser.PatternInExpr:
			if expr.Not && expr.Sel == nil {
				for _, item := range expr.List {
					if isNullValue(item) {
						return true
					}
				}
			}
		}
	}
	// Identical literal endpoints establish an empty interval under the same
	// comparison semantics when either bound is exclusive.
	for _, lower := range conjunct.OpConditions.Data() {
		if lower == nil || lower.Code != explain.OpConditionCodeRange {
			continue
		}
		lo, _, inclusive, _ := rangeBoundsForOpCondition(lower, lower.ColumnL)
		if lo == nil {
			continue
		}
		for _, upper := range conjunct.OpConditions.Data() {
			if upper == nil || upper.Code != explain.OpConditionCodeRange ||
				lower.ColumnL != upper.ColumnL || lower.TableL != upper.TableL || lower.RealTableL != upper.RealTableL {
				continue
			}
			_, hi, _, includeUpper := rangeBoundsForOpCondition(upper, upper.ColumnL)
			if (!inclusive || !includeUpper) && reflect.DeepEqual(lo, hi) {
				return true
			}
		}
	}
	return false
}

// workIndexReadCost reuses collected or predicted leaf-page counts, which
// already account for average stored widths, rather than maximum VARCHAR width.
func workIndexReadCost(ctx *CostContext, index *db.VirtualIndex, info *db.TableInfo, rows int64) float64 {
	stats := index.GetStatistics()
	if stats == nil || stats.LeafPages <= 0 || info.GetTableRows() <= 0 {
		return indexOnlyReadCost80(ctx, index, rows)
	}
	pages := 1 + float64(stats.LeafPages)*math.Min(float64(rows)/float64(info.GetTableRows()), 1)
	return pageReadCost(ctx, pages, stats.LeafPages*info.GetPageConfig().GetPageSize(), info.GetBufferPoolSize())
}
