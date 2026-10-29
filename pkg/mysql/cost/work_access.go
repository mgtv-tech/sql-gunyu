package cost

import (
	"math"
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

// workLogicalRows corrects repeated bounds on one column without discarding
// other predicate forms or changing the existing OR/unknown-expression fallback.
func workLogicalRows(dnf *explain.DNFResult, info *db.TableInfo, fallback int64) int64 {
	if len(dnf.Conjuncts) != 1 || dnf.Conjuncts[0] == nil {
		return fallback
	}
	conjunct := dnf.Conjuncts[0]
	byColumn := map[string][]parser.ExprNode{}
	seen := map[parser.ExprNode]bool{}
	for _, condition := range conjunct.OpConditions.Data() {
		if condition != nil && condition.Code == explain.OpConditionCodeRange && condition.Expr != nil && !seen[condition.Expr] {
			byColumn[condition.ColumnL] = append(byColumn[condition.ColumnL], condition.Expr)
			seen[condition.Expr] = true
		}
	}
	rows := float64(fallback)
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
	return minInt64(info.GetTableRows(), clampRows(math.Round(rows)))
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
