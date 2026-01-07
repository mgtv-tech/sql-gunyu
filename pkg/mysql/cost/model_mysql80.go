package cost

import (
	"fmt"
	"math"

	"github.com/pingcap/tidb/pkg/parser/ast"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/util"
)

// MySQL 8.0 cost constants (can be configured via mysql.server_cost and mysql.engine_cost)
const (
	// Memory operation costs (8.0)
	MemoryBlockReadCost80 = 0.25
	MemoryTempTableCost80 = 1.0 // Lower than 5.7

	// Disk operation costs (8.0)
	DiskBlockReadCost80 = 1.0
	IOBlockReadCost80   = 1.0

	// CPU operation costs (8.0) - LOWER than 5.7 for better performance
	RowEvaluateCost80 = 0.1  // 0.1 in 8.0 vs 0.2 in 5.7
	KeyCompareCost80  = 0.05 // 0.05 in 8.0 vs 0.1 in 5.7

	// Table scan costs (8.0)
	TableScanSetupCost80 = 10.0

	// Index costs (8.0)
	IndexLookupCost80    = 0.2
	IndexRangeScanCost80 = 1.0

	// Sort and temp table costs (8.0)
	SortBlockCost80       = 1.0
	TempTableCreateCost80 = 20.0 // Lower than 5.7
	TempTableRowCost80    = 0.5  // Lower than 5.7
)

// IndexMergeCost80 cost constant for Index Merge operation
const IndexMergeCost80 = 2.0 // Base cost for merging index results

// ExprCostResult represents the cost estimation result for an expression subtree
// This is used for bottom-up cost estimation through the expression tree
type ExprCostResult struct {
	// Access method for this subtree
	AccessMethod AccessMethod

	// Indexes that can be used (may be multiple for Index Merge)
	Indexes []*IndexCandidate

	// Cost estimation
	Cost        *QueryCost
	Selectivity float64

	// Whether this subtree can use index access
	CanUseIndex bool

	// For Index Merge
	IsIndexMerge bool
	MergeType    string // "union" for OR, "intersection" for AND
}

// IndexCandidate represents an index that can be used for a condition branch
type IndexCandidate struct {
	Index       *db.VirtualIndex
	IsVirtual   bool    // true if this is the virtual index being evaluated
	Selectivity float64 // selectivity of this index for the condition
	Condition   ast.ExprNode
}

// EstimateCost80 estimates query cost using MySQL 8.0 cost model
// index is a virtual index representing an index to be created, used to estimate cost improvement
// tableStats.Indexes represents existing indexes
// table.Ast contains the abstract syntax tree of the query
//
// This function handles:
// 1. Simple queries with single index access
// 2. OR conditions at any level that may benefit from Index Merge
// 3. Full table scan when no suitable index is available
//
// The estimation uses bottom-up traversal of the expression tree:
// - Leaf nodes: determine which index can be used
// - OR nodes: if both children can use indexes, consider Index Merge Union
// - AND nodes: if both children can use indexes, consider Index Merge Intersection
func EstimateCost80(table *explain.SQLAbstractTable, tableStats *db.TableStats,
	index *db.VirtualIndex) *QueryCost {

	cost := &QueryCost{
		JoinCosts: make([]JoinCost, 0),
	}

	if table == nil || tableStats == nil {
		return cost
	}

	// Get WHERE expression from SQLAbstractTable
	whereExpr := table.GetWhereExpr()

	if whereExpr == nil {
		// No WHERE clause - full table scan
		return estimateTableScanCost80(tableStats, 1.0, tableStats.TotalRows)
	}

	// Bottom-up estimation through the expression tree
	result := estimateExprCost80(whereExpr, index, tableStats)

	if result.Cost != nil {
		cost = result.Cost
	} else {
		// Fallback to table scan
		selectivity := EstimateExprTreeSelectivity80(whereExpr, tableStats)
		estimatedRows := int64(float64(tableStats.TotalRows) * selectivity)
		if estimatedRows < 1 {
			estimatedRows = 1
		}
		cost = estimateTableScanCost80(tableStats, selectivity, estimatedRows)
	}

	// Handle ORDER BY
	if table.GetOrds() != nil {
		cost.NeedsSorting = true
		cost.SortCost = estimateSortCost80(cost.EstimatedRows)
	}

	// Handle GROUP BY
	if table.GetGroup() != nil {
		cost.NeedsGrouping = true
		cost.GroupCost = estimateGroupCost80(cost.EstimatedRows)
	}

	return cost
}

// estimateExprCost80 performs bottom-up cost estimation through the expression tree
// Returns ExprCostResult containing index usage info and cost for this subtree
func estimateExprCost80(expr ast.ExprNode, virtualIndex *db.VirtualIndex,
	tableStats *db.TableStats) *ExprCostResult {

	if expr == nil {
		return &ExprCostResult{CanUseIndex: false, Selectivity: 1.0}
	}

	// Unwrap parentheses
	if paren, ok := expr.(*ast.ParenthesesExpr); ok {
		return estimateExprCost80(paren.Expr, virtualIndex, tableStats)
	}

	// Handle binary operations (AND, OR, comparisons)
	if binOp, ok := expr.(*ast.BinaryOperationExpr); ok {
		return estimateBinaryExprCost80(binOp, virtualIndex, tableStats)
	}

	// Handle other expression types (leaf conditions)
	return estimateLeafExprCost80(expr, virtualIndex, tableStats)
}

// estimateBinaryExprCost80 handles binary operations (AND, OR, comparisons)
func estimateBinaryExprCost80(binOp *ast.BinaryOperationExpr, virtualIndex *db.VirtualIndex,
	tableStats *db.TableStats) *ExprCostResult {

	opStr := binOp.Op.String()

	// Handle OR - potential Index Merge Union
	if opStr == "or" || opStr == "OR" || opStr == "LogicOr" {
		return estimateOrExprCost80(binOp, virtualIndex, tableStats)
	}

	// Handle AND - potential Index Merge Intersection or combined conditions
	if opStr == "and" || opStr == "AND" || opStr == "LogicAnd" {
		return estimateAndExprCost80(binOp, virtualIndex, tableStats)
	}

	// Handle comparison operators (=, <, >, <=, >=, <>, LIKE, etc.)
	return estimateComparisonExprCost80(binOp, virtualIndex, tableStats)
}

// estimateOrExprCost80 handles OR expressions - may use Index Merge Union
func estimateOrExprCost80(binOp *ast.BinaryOperationExpr, virtualIndex *db.VirtualIndex,
	tableStats *db.TableStats) *ExprCostResult {

	// Recursively estimate left and right subtrees
	leftResult := estimateExprCost80(binOp.L, virtualIndex, tableStats)
	rightResult := estimateExprCost80(binOp.R, virtualIndex, tableStats)

	// Calculate combined selectivity for OR: P(A OR B) = P(A) + P(B) - P(A)*P(B)
	combinedSelectivity := leftResult.Selectivity + rightResult.Selectivity -
		leftResult.Selectivity*rightResult.Selectivity
	if combinedSelectivity > 1.0 {
		combinedSelectivity = 1.0
	}

	estimatedRows := int64(float64(tableStats.TotalRows) * combinedSelectivity)
	if estimatedRows < 1 {
		estimatedRows = 1
	}

	// If both sides can use indexes, try Index Merge Union
	if leftResult.CanUseIndex && rightResult.CanUseIndex {
		// Collect all index candidates from both sides
		var allCandidates []*IndexCandidate
		allCandidates = append(allCandidates, leftResult.Indexes...)
		allCandidates = append(allCandidates, rightResult.Indexes...)

		if len(allCandidates) >= 2 {
			mergeCost := estimateIndexMergeUnionCost80(allCandidates, tableStats,
				combinedSelectivity, estimatedRows)

			if mergeCost != nil {
				return &ExprCostResult{
					AccessMethod: AccessMethodIndexRangeScan,
					Indexes:      allCandidates,
					Cost:         mergeCost,
					Selectivity:  combinedSelectivity,
					CanUseIndex:  true,
					IsIndexMerge: true,
					MergeType:    "union",
				}
			}
		}
	}

	// If Index Merge is not beneficial, return table scan
	tableScanCost := estimateTableScanCost80(tableStats, combinedSelectivity, estimatedRows)
	return &ExprCostResult{
		AccessMethod: AccessMethodTableScan,
		Cost:         tableScanCost,
		Selectivity:  combinedSelectivity,
		CanUseIndex:  false,
	}
}

// estimateAndExprCost80 handles AND expressions
// For AND, we can use either:
// 1. Single best index that covers multiple conditions
// 2. Index Merge Intersection (rare, but possible)
func estimateAndExprCost80(binOp *ast.BinaryOperationExpr, virtualIndex *db.VirtualIndex,
	tableStats *db.TableStats) *ExprCostResult {

	// Recursively estimate left and right subtrees
	leftResult := estimateExprCost80(binOp.L, virtualIndex, tableStats)
	rightResult := estimateExprCost80(binOp.R, virtualIndex, tableStats)

	// Calculate combined selectivity for AND: P(A AND B) = P(A) * P(B)
	// Note: This assumes independence, which may not be accurate
	combinedSelectivity := leftResult.Selectivity * rightResult.Selectivity
	if combinedSelectivity < 1.0/float64(tableStats.TotalRows) {
		combinedSelectivity = 1.0 / float64(tableStats.TotalRows)
	}

	estimatedRows := int64(float64(tableStats.TotalRows) * combinedSelectivity)
	if estimatedRows < 1 {
		estimatedRows = 1
	}

	// For AND, prefer the index with better selectivity
	var bestResult *ExprCostResult
	if leftResult.CanUseIndex && rightResult.CanUseIndex {
		// Both can use index - pick the better one
		bestResult = util.Ternary(leftResult.Selectivity <= rightResult.Selectivity,
			leftResult, rightResult)
	} else if leftResult.CanUseIndex {
		bestResult = leftResult
	} else if rightResult.CanUseIndex {
		bestResult = rightResult
	}

	if bestResult != nil && bestResult.Cost != nil {
		// Recalculate cost with combined selectivity
		if len(bestResult.Indexes) > 0 {
			idx := bestResult.Indexes[0]
			newCost := estimateSingleIndexCost80(idx.Index, tableStats, combinedSelectivity, estimatedRows)
			return &ExprCostResult{
				AccessMethod: bestResult.AccessMethod,
				Indexes:      bestResult.Indexes,
				Cost:         newCost,
				Selectivity:  combinedSelectivity,
				CanUseIndex:  true,
				IsIndexMerge: false,
			}
		}
	}

	// Fall back to table scan
	tableScanCost := estimateTableScanCost80(tableStats, combinedSelectivity, estimatedRows)

	// Compare with best index if available
	if bestResult != nil && bestResult.Cost != nil && bestResult.Cost.TotalCost < tableScanCost.TotalCost {
		bestResult.Selectivity = combinedSelectivity
		return bestResult
	}

	return &ExprCostResult{
		AccessMethod: AccessMethodTableScan,
		Cost:         tableScanCost,
		Selectivity:  combinedSelectivity,
		CanUseIndex:  false,
	}
}

// estimateComparisonExprCost80 handles comparison expressions (=, <, >, etc.)
// MySQL logic: First check if index can be used, then calculate selectivity
// If index is available, use index statistics for selectivity
func estimateComparisonExprCost80(binOp *ast.BinaryOperationExpr, virtualIndex *db.VirtualIndex,
	tableStats *db.TableStats) *ExprCostResult {

	// 1. First, find if any index can be used (including virtual index)
	candidate := findBestIndexForExpr(binOp, virtualIndex, tableStats)

	if candidate != nil {
		// 2. Index available: use index statistics for selectivity
		// The candidate.Selectivity is already calculated from index statistics
		selectivity := candidate.Selectivity
		estimatedRows := int64(float64(tableStats.TotalRows) * selectivity)
		if estimatedRows < 1 {
			estimatedRows = 1
		}

		cost := estimateSingleIndexCost80(candidate.Index, tableStats, selectivity, estimatedRows)
		return &ExprCostResult{
			AccessMethod: cost.AccessMethod,
			Indexes:      []*IndexCandidate{candidate},
			Cost:         cost,
			Selectivity:  selectivity,
			CanUseIndex:  true,
		}
	}

	// 3. No index available: calculate selectivity without index
	selectivity := EstimateExprTreeSelectivity80(binOp, tableStats)
	estimatedRows := int64(float64(tableStats.TotalRows) * selectivity)
	if estimatedRows < 1 {
		estimatedRows = 1
	}

	tableScanCost := estimateTableScanCost80(tableStats, selectivity, estimatedRows)
	return &ExprCostResult{
		AccessMethod: AccessMethodTableScan,
		Cost:         tableScanCost,
		Selectivity:  selectivity,
		CanUseIndex:  false,
	}
}

// estimateLeafExprCost80 handles non-binary expressions (IN, BETWEEN, IS NULL, etc.)
// MySQL logic: First check if index can be used, then calculate selectivity
func estimateLeafExprCost80(expr ast.ExprNode, virtualIndex *db.VirtualIndex,
	tableStats *db.TableStats) *ExprCostResult {

	// 1. First, find if any index can be used (including virtual index)
	candidate := findBestIndexForExpr(expr, virtualIndex, tableStats)

	if candidate != nil {
		// 2. Index available: use index statistics for selectivity
		selectivity := candidate.Selectivity
		estimatedRows := int64(float64(tableStats.TotalRows) * selectivity)
		if estimatedRows < 1 {
			estimatedRows = 1
		}

		cost := estimateSingleIndexCost80(candidate.Index, tableStats, selectivity, estimatedRows)
		return &ExprCostResult{
			AccessMethod: cost.AccessMethod,
			Indexes:      []*IndexCandidate{candidate},
			Cost:         cost,
			Selectivity:  selectivity,
			CanUseIndex:  true,
		}
	}

	// 3. No index available: calculate selectivity without index
	selectivity := EstimateExprTreeSelectivity80(expr, tableStats)
	estimatedRows := int64(float64(tableStats.TotalRows) * selectivity)
	if estimatedRows < 1 {
		estimatedRows = 1
	}

	tableScanCost := estimateTableScanCost80(tableStats, selectivity, estimatedRows)
	return &ExprCostResult{
		AccessMethod: AccessMethodTableScan,
		Cost:         tableScanCost,
		Selectivity:  selectivity,
		CanUseIndex:  false,
	}
}

// findBestIndexForExpr finds the best index for a single expression
// Considers both virtual index and existing indexes
// Returns nil if no suitable index found
func findBestIndexForExpr(expr ast.ExprNode, virtualIndex *db.VirtualIndex,
	tableStats *db.TableStats) *IndexCandidate {

	// Extract columns from expression
	exprCols := make(map[string]bool)
	extractAllColumns80(expr, exprCols)

	if len(exprCols) == 0 {
		return nil
	}

	var bestCandidate *IndexCandidate

	// Check virtual index first - this is the index we're evaluating
	if virtualIndex != nil && len(virtualIndex.Columns) > 0 {
		leadingCol := virtualIndex.Columns[0]
		if exprCols[leadingCol] {
			idxSelectivity := calculateIndexSelectivity(expr, virtualIndex, tableStats)
			bestCandidate = &IndexCandidate{
				Index:       virtualIndex,
				IsVirtual:   true,
				Selectivity: idxSelectivity,
				Condition:   expr,
			}
		}
	}

	// Check existing indexes
	for i := range tableStats.Indexes {
		idx := tableStats.Indexes[i]
		if len(idx.Columns) == 0 {
			continue
		}

		leadingCol := idx.Columns[0].Name
		if exprCols[leadingCol] {
			vIndex := indexStatsToVirtualIndex(idx, tableStats)
			idxSelectivity := calculateIndexSelectivity(expr, vIndex, tableStats)

			// Use this index if it's better than current best
			if bestCandidate == nil || idxSelectivity < bestCandidate.Selectivity {
				bestCandidate = &IndexCandidate{
					Index:       vIndex,
					IsVirtual:   false,
					Selectivity: idxSelectivity,
					Condition:   expr,
				}
			}
		}
	}

	// Don't use index if selectivity is too high (more than 40% of rows)
	// Threshold: 0.4 (40%)
	// Rationale: MySQL's optimizer typically prefers full table scan when selectivity > 30-40%.
	// This is because random I/O from index lookups becomes more expensive than sequential
	// table scan when reading a large portion of the table. The exact threshold depends on
	// factors like row size, index coverage, and storage characteristics.
	// Reference: MySQL source code sql/opt_range.cc, "records_in_range" calculations.
	if bestCandidate != nil && bestCandidate.Selectivity > 0.4 {
		return nil
	}

	return bestCandidate
}

// calculateIndexSelectivity calculates selectivity using index statistics and histogram
// This is the MySQL 8.0 approach:
// 1. First try histogram if available (most accurate)
// 2. Fall back to index NDV statistics
// 3. Last resort: general selectivity estimation
func calculateIndexSelectivity(expr ast.ExprNode, index *db.VirtualIndex,
	tableStats *db.TableStats) float64 {

	if index == nil || len(index.Columns) == 0 || tableStats.TotalRows == 0 {
		return 1.0
	}

	leadingCol := index.Columns[0]

	// Check for equality condition on leading column: col = value
	if val, ok := getEqualityValue(expr, leadingCol); ok {
		// 1. Try histogram first
		if selectivity := getHistogramEqualitySelectivity(leadingCol, val, tableStats); selectivity >= 0 {
			return selectivity
		}

		// 2. Fall back to index NDV
		if len(index.Statistics.PrefixCardinalities) > 0 && index.Statistics.PrefixCardinalities[0] > 0 {
			ndv := index.Statistics.PrefixCardinalities[0]
			selectivity := 1.0 / float64(ndv)

			// Apply skew adjustment for low-cardinality columns
			// Skew factors: 2.0 for NDV <= 5, 1.5 for NDV <= 10
			// Rationale: Low-cardinality columns often have skewed value distributions.
			// For example, a "status" column with 3 values might have 80% "active", 15% "pending", 5% "closed".
			// Using uniform 1/NDV assumption (33%) would underestimate selectivity for common values.
			// The multipliers compensate for this skew:
			//   - NDV <= 5: typical skew ratio ~2x (e.g., most common value is ~2x the average)
			//   - NDV <= 10: moderate skew ratio ~1.5x
			// These values are empirically derived from common real-world data distributions.
			if ndv <= 5 {
				selectivity *= 2.0
			} else if ndv <= 10 {
				selectivity *= 1.5
			}

			if selectivity > 1.0 {
				selectivity = 1.0
			}
			return selectivity
		}
	}

	// Check for range condition: col > value, col < value, col BETWEEN, etc.
	if hasRangeOnColumn80(expr, leadingCol) {
		return estimateRangeSelectivity(expr, leadingCol, index, tableStats)
	}

	// Check for IN condition
	if inValues := getInListValues(expr, leadingCol); len(inValues) > 0 {
		// Try histogram for IN list
		if selectivity := getHistogramInSelectivity(leadingCol, inValues, tableStats); selectivity >= 0 {
			return selectivity
		}

		// Fall back to index NDV
		if len(index.Statistics.PrefixCardinalities) > 0 && index.Statistics.PrefixCardinalities[0] > 0 {
			ndv := index.Statistics.PrefixCardinalities[0]
			selectivity := float64(len(inValues)) / float64(ndv)
			if selectivity > 1.0 {
				selectivity = 1.0
			}
			return selectivity
		}
	}

	// Fallback: use general selectivity estimation
	return EstimateExprTreeSelectivity80(expr, tableStats)
}

// getEqualityValue extracts the value from equality condition (col = value)
// Returns (value, true) if found, (nil, false) otherwise
func getEqualityValue(expr ast.ExprNode, column string) (interface{}, bool) {
	if expr == nil {
		return nil, false
	}

	switch e := expr.(type) {
	case *ast.BinaryOperationExpr:
		opStr := e.Op.String()
		if opStr == "eq" || opStr == "EQ" {
			colName := extractColumnName(e.L)
			if colName == column {
				return extractLiteralValue(e.R), true
			}
			colName = extractColumnName(e.R)
			if colName == column {
				return extractLiteralValue(e.L), true
			}
		}
		// Recurse for AND
		if opStr == "and" || opStr == "AND" || opStr == "LogicAnd" {
			if val, ok := getEqualityValue(e.L, column); ok {
				return val, true
			}
			return getEqualityValue(e.R, column)
		}

	case *ast.ParenthesesExpr:
		return getEqualityValue(e.Expr, column)
	}

	return nil, false
}

// extractLiteralValue extracts literal value from expression
func extractLiteralValue(expr ast.ExprNode) interface{} {
	if expr == nil {
		return nil
	}

	switch e := expr.(type) {
	case ast.ValueExpr:
		return e.GetValue()
	case *ast.ParenthesesExpr:
		return extractLiteralValue(e.Expr)
	}

	return nil
}

// getInListValues extracts values from IN expression
func getInListValues(expr ast.ExprNode, column string) []interface{} {
	if expr == nil {
		return nil
	}

	switch e := expr.(type) {
	case *ast.PatternInExpr:
		if extractColumnName(e.Expr) == column && !e.Not {
			var values []interface{}
			for _, item := range e.List {
				if val := extractLiteralValue(item); val != nil {
					values = append(values, val)
				}
			}
			return values
		}

	case *ast.ParenthesesExpr:
		return getInListValues(e.Expr, column)

	case *ast.BinaryOperationExpr:
		opStr := e.Op.String()
		if opStr == "and" || opStr == "AND" || opStr == "LogicAnd" {
			if vals := getInListValues(e.L, column); len(vals) > 0 {
				return vals
			}
			return getInListValues(e.R, column)
		}
	}

	return nil
}

// getHistogramEqualitySelectivity calculates selectivity for equality using histogram
// Returns -1 if histogram is not available
func getHistogramEqualitySelectivity(column string, value interface{}, tableStats *db.TableStats) float64 {
	if tableStats.Histograms == nil {
		return -1
	}

	hist, ok := tableStats.Histograms[column]
	if !ok || hist == nil || len(hist.Buckets) == 0 {
		return -1
	}

	switch hist.HistogramType {
	case "singleton":
		// Singleton histogram: each bucket contains exactly one value
		// Find the bucket containing this value
		for i, bucket := range hist.Buckets {
			if compareValues(bucket.LowerBound, value) == 0 {
				// Found exact match
				var prevFreq float64
				if i > 0 {
					prevFreq = hist.Buckets[i-1].Frequency
				}
				return bucket.Frequency - prevFreq
			}
		}
		// Value not found in histogram - use minimum selectivity
		// Formula: 1 / (2 * num_buckets)
		// Rationale: MySQL uses this heuristic for values not present in histogram.
		// The factor of 2 assumes that unseen values are rarer than the average bucket frequency.
		// With 100 buckets (MySQL default), this gives ~0.5% selectivity for unknown values.
		// Reference: MySQL source code sql/histograms/histogram.cc, "get_equal_to_selectivity_default"
		return 1.0 / (2.0 * float64(len(hist.Buckets)))

	case "equi-height":
		// Equi-height histogram: each bucket contains a range of values
		for i, bucket := range hist.Buckets {
			if compareValues(value, bucket.LowerBound) >= 0 &&
				compareValues(value, bucket.UpperBound) <= 0 {
				// Value falls within this bucket
				var prevFreq float64
				if i > 0 {
					prevFreq = hist.Buckets[i-1].Frequency
				}
				bucketFreq := bucket.Frequency - prevFreq

				// Estimate within bucket using distinct count
				if bucket.DistinctCount > 0 {
					return bucketFreq / float64(bucket.DistinctCount)
				}
				return bucketFreq
			}
		}
		// Value outside histogram range
		// Same heuristic as singleton case: 1 / (2 * num_buckets)
		// See comment above for rationale.
		return 1.0 / (2.0 * float64(len(hist.Buckets)))
	}

	return -1
}

// getHistogramInSelectivity calculates selectivity for IN list using histogram
// Returns -1 if histogram is not available
func getHistogramInSelectivity(column string, values []interface{}, tableStats *db.TableStats) float64 {
	if tableStats.Histograms == nil || len(values) == 0 {
		return -1
	}

	hist, ok := tableStats.Histograms[column]
	if !ok || hist == nil || len(hist.Buckets) == 0 {
		return -1
	}

	// Sum selectivity for each value in the IN list
	var totalSelectivity float64
	for _, val := range values {
		sel := getHistogramEqualitySelectivity(column, val, tableStats)
		if sel < 0 {
			return -1 // Histogram lookup failed
		}
		totalSelectivity += sel
	}

	if totalSelectivity > 1.0 {
		totalSelectivity = 1.0
	}

	return totalSelectivity
}

// getHistogramRangeSelectivity calculates selectivity for range using histogram
// Returns -1 if histogram is not available
func getHistogramRangeSelectivity(column string, lowerBound, upperBound interface{},
	includeLower, includeUpper bool, tableStats *db.TableStats) float64 {

	if tableStats.Histograms == nil {
		return -1
	}

	hist, ok := tableStats.Histograms[column]
	if !ok || hist == nil || len(hist.Buckets) == 0 {
		return -1
	}

	var lowerFreq, upperFreq float64

	// Find lower bound frequency
	if lowerBound != nil {
		for i, bucket := range hist.Buckets {
			if compareValues(lowerBound, bucket.UpperBound) <= 0 {
				var prevFreq float64
				if i > 0 {
					prevFreq = hist.Buckets[i-1].Frequency
				}

				// Interpolate within bucket
				if compareValues(lowerBound, bucket.LowerBound) <= 0 {
					lowerFreq = prevFreq
				} else {
					bucketFreq := bucket.Frequency - prevFreq
					fraction := estimateFractionInBucket(lowerBound, bucket.LowerBound, bucket.UpperBound)
					lowerFreq = prevFreq + bucketFreq*fraction
				}
				break
			}
		}
	}

	// Find upper bound frequency
	if upperBound != nil {
		for i, bucket := range hist.Buckets {
			if compareValues(upperBound, bucket.UpperBound) <= 0 {
				var prevFreq float64
				if i > 0 {
					prevFreq = hist.Buckets[i-1].Frequency
				}

				if compareValues(upperBound, bucket.LowerBound) < 0 {
					upperFreq = prevFreq
				} else {
					bucketFreq := bucket.Frequency - prevFreq
					fraction := estimateFractionInBucket(upperBound, bucket.LowerBound, bucket.UpperBound)
					upperFreq = prevFreq + bucketFreq*fraction
				}
				break
			}
		}
		if upperFreq == 0 && len(hist.Buckets) > 0 {
			// Upper bound beyond histogram range
			upperFreq = hist.Buckets[len(hist.Buckets)-1].Frequency
		}
	} else {
		// No upper bound - use max frequency
		upperFreq = hist.Buckets[len(hist.Buckets)-1].Frequency
	}

	selectivity := upperFreq - lowerFreq
	if selectivity < 0 {
		selectivity = 0
	}
	if selectivity > 1.0 {
		selectivity = 1.0
	}

	return selectivity
}

// estimateFractionInBucket estimates what fraction of a bucket the value represents
func estimateFractionInBucket(value, lower, upper interface{}) float64 {
	// Try numeric comparison
	valFloat, valOk := tryToFloat64(value)
	lowerFloat, lowerOk := tryToFloat64(lower)
	upperFloat, upperOk := tryToFloat64(upper)

	if valOk && lowerOk && upperOk && upperFloat > lowerFloat {
		fraction := (valFloat - lowerFloat) / (upperFloat - lowerFloat)
		if fraction < 0 {
			return 0
		}
		if fraction > 1 {
			return 1
		}
		return fraction
	}

	// Default: assume uniform distribution, return 0.5 (50%)
	// Rationale: When we cannot determine the exact position of a value within
	// a histogram bucket (e.g., for non-numeric types or incomparable values),
	// we assume the value is at the midpoint of the bucket.
	// This is MySQL's standard approach for handling unknown distributions.
	return 0.5
}

// tryToFloat64 converts a value to float64 if possible
func tryToFloat64(v interface{}) (float64, bool) {
	if v == nil {
		return 0, false
	}

	switch val := v.(type) {
	case int:
		return float64(val), true
	case int8:
		return float64(val), true
	case int16:
		return float64(val), true
	case int32:
		return float64(val), true
	case int64:
		return float64(val), true
	case uint:
		return float64(val), true
	case uint8:
		return float64(val), true
	case uint16:
		return float64(val), true
	case uint32:
		return float64(val), true
	case uint64:
		return float64(val), true
	case float32:
		return float64(val), true
	case float64:
		return val, true
	}

	return 0, false
}

// compareValues compares two values
// Returns -1 if a < b, 0 if a == b, 1 if a > b
func compareValues(a, b interface{}) int {
	if a == nil && b == nil {
		return 0
	}
	if a == nil {
		return -1
	}
	if b == nil {
		return 1
	}

	// Try numeric comparison
	aFloat, aOk := tryToFloat64(a)
	bFloat, bOk := tryToFloat64(b)
	if aOk && bOk {
		if aFloat < bFloat {
			return -1
		}
		if aFloat > bFloat {
			return 1
		}
		return 0
	}

	// Try string comparison
	aStr, aStrOk := a.(string)
	bStr, bStrOk := b.(string)
	if aStrOk && bStrOk {
		if aStr < bStr {
			return -1
		}
		if aStr > bStr {
			return 1
		}
		return 0
	}

	// Fallback: compare as strings
	aStr = fmt.Sprintf("%v", a)
	bStr = fmt.Sprintf("%v", b)
	if aStr < bStr {
		return -1
	}
	if aStr > bStr {
		return 1
	}
	return 0
}

// hasRangeOnColumn80 checks if expression contains range condition on the specified column
func hasRangeOnColumn80(expr ast.ExprNode, column string) bool {
	if expr == nil {
		return false
	}

	switch e := expr.(type) {
	case *ast.BinaryOperationExpr:
		opStr := e.Op.String()
		// Range operators: <, >, <=, >=
		if opStr == "lt" || opStr == "LT" || opStr == "gt" || opStr == "GT" ||
			opStr == "le" || opStr == "LE" || opStr == "ge" || opStr == "GE" {
			if extractColumnName(e.L) == column || extractColumnName(e.R) == column {
				return true
			}
		}
		// Recurse for AND
		if opStr == "and" || opStr == "AND" || opStr == "LogicAnd" {
			return hasRangeOnColumn80(e.L, column) || hasRangeOnColumn80(e.R, column)
		}

	case *ast.BetweenExpr:
		if extractColumnName(e.Expr) == column {
			return true
		}

	case *ast.ParenthesesExpr:
		return hasRangeOnColumn80(e.Expr, column)
	}

	return false
}

// getRangeBounds extracts range bounds from expression
// Returns (lowerBound, upperBound, includeLower, includeUpper)
func getRangeBounds(expr ast.ExprNode, column string) (interface{}, interface{}, bool, bool) {
	if expr == nil {
		return nil, nil, false, false
	}

	switch e := expr.(type) {
	case *ast.BinaryOperationExpr:
		opStr := e.Op.String()

		colName := extractColumnName(e.L)
		if colName == column {
			val := extractLiteralValue(e.R)
			switch opStr {
			case "gt", "GT":
				return val, nil, false, false // col > val
			case "ge", "GE":
				return val, nil, true, false // col >= val
			case "lt", "LT":
				return nil, val, false, false // col < val
			case "le", "LE":
				return nil, val, false, true // col <= val
			}
		}

		colName = extractColumnName(e.R)
		if colName == column {
			val := extractLiteralValue(e.L)
			switch opStr {
			case "gt", "GT":
				return nil, val, false, false // val > col => col < val
			case "ge", "GE":
				return nil, val, false, true // val >= col => col <= val
			case "lt", "LT":
				return val, nil, false, false // val < col => col > val
			case "le", "LE":
				return val, nil, true, false // val <= col => col >= val
			}
		}

		// For AND, merge bounds
		if opStr == "and" || opStr == "AND" || opStr == "LogicAnd" {
			l1, u1, il1, iu1 := getRangeBounds(e.L, column)
			l2, u2, il2, iu2 := getRangeBounds(e.R, column)

			// Merge lower bounds (take the higher one)
			lower, includeLower := l1, il1
			if l2 != nil {
				if lower == nil || compareValues(l2, lower) > 0 {
					lower, includeLower = l2, il2
				} else if compareValues(l2, lower) == 0 {
					includeLower = il1 && il2
				}
			}

			// Merge upper bounds (take the lower one)
			upper, includeUpper := u1, iu1
			if u2 != nil {
				if upper == nil || compareValues(u2, upper) < 0 {
					upper, includeUpper = u2, iu2
				} else if compareValues(u2, upper) == 0 {
					includeUpper = iu1 && iu2
				}
			}

			return lower, upper, includeLower, includeUpper
		}

	case *ast.BetweenExpr:
		if extractColumnName(e.Expr) == column && !e.Not {
			return extractLiteralValue(e.Left), extractLiteralValue(e.Right), true, true
		}

	case *ast.ParenthesesExpr:
		return getRangeBounds(e.Expr, column)
	}

	return nil, nil, false, false
}

// estimateRangeSelectivity estimates selectivity for range conditions
// Uses histogram if available, falls back to heuristics
func estimateRangeSelectivity(expr ast.ExprNode, column string, index *db.VirtualIndex,
	tableStats *db.TableStats) float64 {

	// Extract range bounds
	lower, upper, includeLower, includeUpper := getRangeBounds(expr, column)

	// 1. Try histogram-based estimation
	if selectivity := getHistogramRangeSelectivity(column, lower, upper, includeLower, includeUpper, tableStats); selectivity >= 0 {
		return selectivity
	}

	// 2. Try column min/max based estimation
	colStats := tableStats.GetColumnStats(column)
	if colStats != nil && colStats.MinValue != nil && colStats.MaxValue != nil {
		selectivity := estimateRangeWithMinMax(lower, upper, colStats.MinValue, colStats.MaxValue)
		if selectivity >= 0 {
			return selectivity
		}
	}

	// 3. Fallback heuristics based on operator type
	// These are MySQL's default selectivity estimates when no statistics are available.
	// Reference: MySQL source code sql/opt_range.cc, COND_FILTER_* constants.
	if lower != nil && upper != nil {
		// BETWEEN or combined range (e.g., col BETWEEN a AND b, or a < col AND col < b)
		// Default selectivity: 0.15 (15%)
		// Rationale: Two-sided ranges are typically more selective than single-sided.
		// MySQL uses ~11% for BETWEEN in some contexts; 15% is a conservative estimate.
		return 0.15
	} else if lower != nil || upper != nil {
		// Single-sided range (e.g., col > value, col < value)
		// Default selectivity: 0.33 (33%)
		// Rationale: MySQL uses 1/3 as the default for range predicates.
		// This assumes roughly uniform distribution where a range condition
		// matches about one-third of the data.
		// Reference: MySQL COND_FILTER_RANGE = 0.33
		return 0.33
	}

	// Default
	return 0.33
}

// estimateRangeWithMinMax estimates range selectivity using column min/max values
func estimateRangeWithMinMax(lower, upper, minVal, maxVal interface{}) float64 {
	minFloat, minOk := tryToFloat64(minVal)
	maxFloat, maxOk := tryToFloat64(maxVal)

	if !minOk || !maxOk || maxFloat <= minFloat {
		return -1
	}

	totalRange := maxFloat - minFloat
	var lowerFloat, upperFloat float64

	if lower != nil {
		if lf, ok := tryToFloat64(lower); ok {
			lowerFloat = lf
		} else {
			return -1
		}
	} else {
		lowerFloat = minFloat
	}

	if upper != nil {
		if uf, ok := tryToFloat64(upper); ok {
			upperFloat = uf
		} else {
			return -1
		}
	} else {
		upperFloat = maxFloat
	}

	// Clamp to min/max
	if lowerFloat < minFloat {
		lowerFloat = minFloat
	}
	if upperFloat > maxFloat {
		upperFloat = maxFloat
	}

	if upperFloat <= lowerFloat {
		// Minimum selectivity: 0.001 (0.1%)
		// Rationale: Even for degenerate ranges (upper <= lower), we return a small
		// positive selectivity to avoid division by zero and to represent the possibility
		// of a single row match. This is similar to MySQL's approach of never returning
		// exactly 0 for range estimates.
		return 0.001
	}

	selectivity := (upperFloat - lowerFloat) / totalRange
	if selectivity > 1.0 {
		selectivity = 1.0
	}

	return selectivity
}

// estimateSingleIndexCost80 calculates cost for using a single index
func estimateSingleIndexCost80(index *db.VirtualIndex, tableStats *db.TableStats,
	selectivity float64, estimatedRows int64) *QueryCost {

	cost := &QueryCost{
		AccessMethod:  AccessMethodIndexRangeScan,
		IndexUsed:     index.Name,
		EstimatedRows: estimatedRows,
		JoinCosts:     make([]JoinCost, 0),
	}

	// Check for const access
	// Threshold: selectivity < 0.001 (0.1%)
	// Rationale: For unique/primary key lookups with very low selectivity,
	// MySQL uses "const" access type which reads exactly one row.
	// The 0.001 threshold ensures this optimization applies only when
	// the lookup is expected to return at most 1 row (1/1000 or less).
	// This matches MySQL's "eq_ref" or "const" access method behavior.
	if (index.IsUnique || index.IsPrimary) && selectivity < 0.001 {
		cost.AccessMethod = AccessMethodConstRow
		indexTraversalCost := float64(index.Statistics.TreeHeight) * MemoryBlockReadCost80
		dataPageReadCost := 1.0 * MemoryBlockReadCost80
		cost.IOCost = indexTraversalCost + dataPageReadCost
		cost.CPUCost = RowEvaluateCost80
		cost.TotalCost = cost.IOCost + cost.CPUCost
		cost.Details = fmt.Sprintf("Const access (MySQL 8.0) on %s", index.Name)
	} else {
		// Index range scan
		indexTreeTraversalCost := float64(index.Statistics.TreeHeight) * MemoryBlockReadCost80

		// Per-row I/O cost for index range scan: 0.0077
		// Derivation: This approximates the random I/O cost per row when reading through an index.
		// In MySQL 8.0, with typical buffer pool hit rates (~97%), the effective per-row I/O cost is:
		//   MemoryBlockReadCost80 (0.25) * buffer_miss_rate (~0.03) ≈ 0.0077
		// This accounts for the fact that most index leaf pages are cached in the buffer pool,
		// so only a small fraction of row accesses require actual disk I/O.
		rowBasedIOCost := float64(estimatedRows) * 0.0077

		cost.IOCost = indexTreeTraversalCost + rowBasedIOCost
		cost.CPUCost = float64(estimatedRows) * RowEvaluateCost80
		cost.TotalCost = IndexRangeScanCost80 + cost.IOCost + cost.CPUCost
		cost.Details = fmt.Sprintf("Index range scan (MySQL 8.0) on %s: %d rows", index.Name, estimatedRows)
	}

	// Fill MySQL EXPLAIN compatible fields
	cost.QueryCost = cost.TotalCost
	cost.ReadCost = cost.IOCost
	cost.EvalCost = cost.CPUCost
	cost.Filtered = selectivity * 100.0
	cost.RowsExaminedPerScan = estimatedRows
	cost.RowsProducedPerJoin = estimatedRows

	// Compare with table scan
	tableScanCost := estimateTableScanCost80(tableStats, selectivity, estimatedRows)
	if tableScanCost.TotalCost < cost.TotalCost {
		return tableScanCost
	}

	return cost
}

// estimateIndexMergeUnionCost80 calculates cost for Index Merge Union
func estimateIndexMergeUnionCost80(candidates []*IndexCandidate, tableStats *db.TableStats,
	totalSelectivity float64, estimatedRows int64) *QueryCost {

	if len(candidates) < 2 {
		return nil
	}

	cost := &QueryCost{
		AccessMethod:  AccessMethodIndexRangeScan,
		EstimatedRows: estimatedRows,
		JoinCosts:     make([]JoinCost, 0),
	}

	var indexNames []string
	var virtualUsed, existingUsed bool
	var totalIOCost, totalCPUCost float64
	var totalRowsFromIndexes int64

	for _, candidate := range candidates {
		indexNames = append(indexNames, candidate.Index.Name)
		if candidate.IsVirtual {
			virtualUsed = true
		} else {
			existingUsed = true
		}

		branchRows := int64(float64(tableStats.TotalRows) * candidate.Selectivity)
		if branchRows < 1 {
			branchRows = 1
		}
		totalRowsFromIndexes += branchRows

		indexTreeCost := float64(candidate.Index.Statistics.TreeHeight) * MemoryBlockReadCost80

		// Per-row I/O cost: 0.0077
		// Same derivation as estimateSingleIndexCost80:
		//   MemoryBlockReadCost80 (0.25) * buffer_miss_rate (~0.03) ≈ 0.0077
		// Represents the random I/O cost per row during index scan, accounting for buffer pool caching.
		rowIOCost := float64(branchRows) * 0.0077

		totalIOCost += indexTreeCost + rowIOCost
		totalCPUCost += float64(branchRows) * RowEvaluateCost80
	}

	// Merge cost: O(n log n) comparisons to merge sorted row ID lists
	// This models the CPU cost of the Sort-Union or Sort-Intersection operation.
	mergeCost := float64(totalRowsFromIndexes) * KeyCompareCost80 * math.Log2(float64(max80(totalRowsFromIndexes, 2)))

	// Data page access cost for fetching actual rows after index merge
	// Default rows per page: 100
	// Derivation: InnoDB page size is 16KB, average row size ~160 bytes.
	// This is a conservative estimate; actual value depends on table schema.
	// If tableStats provides a more accurate value, use it instead.
	rowsPerPage := float64(100.0)
	if tableStats.RowsPerPage > 0 {
		rowsPerPage = float64(tableStats.RowsPerPage)
	}
	dataPages := int64(math.Ceil(float64(estimatedRows) / rowsPerPage))
	dataAccessCost := float64(dataPages) * MemoryBlockReadCost80

	evalCost := float64(estimatedRows) * RowEvaluateCost80

	cost.IOCost = totalIOCost + dataAccessCost
	cost.CPUCost = totalCPUCost + mergeCost + evalCost
	cost.TotalCost = cost.IOCost + cost.CPUCost + IndexMergeCost80

	mergeType := "Index Merge Union"
	if virtualUsed && existingUsed {
		mergeType = "Index Merge Union (virtual + existing)"
	} else if virtualUsed {
		mergeType = "Index Merge Union (virtual indexes)"
	}

	cost.IndexUsed = fmt.Sprintf("%v", indexNames)
	cost.Details = fmt.Sprintf("%s (MySQL 8.0): %d indexes, %d rows from indexes, %d final rows",
		mergeType, len(candidates), totalRowsFromIndexes, estimatedRows)

	cost.QueryCost = cost.TotalCost
	cost.ReadCost = cost.IOCost
	cost.EvalCost = cost.CPUCost
	cost.Filtered = totalSelectivity * 100.0
	cost.RowsExaminedPerScan = totalRowsFromIndexes
	cost.RowsProducedPerJoin = estimatedRows

	// Compare with table scan
	tableScanCost := estimateTableScanCost80(tableStats, totalSelectivity, estimatedRows)
	if tableScanCost.TotalCost < cost.TotalCost {
		return nil
	}

	return cost
}

// estimateTableScanCost80 calculates cost for full table scan (MySQL 8.0)
// MySQL's actual cost formula (from source code analysis):
// - read_cost = I/O cost to read data pages
// - eval_cost = CPU cost to evaluate rows
// - total_cost = read_cost + eval_cost
func estimateTableScanCost80(tableStats *db.TableStats, selectivity float64, estimatedRows int64) *QueryCost {
	cost := &QueryCost{
		AccessMethod:  AccessMethodTableScan,
		EstimatedRows: estimatedRows,
	}

	// MySQL 8.0 read_cost for table scan:
	// Per-row sequential read cost: 0.051
	// Derivation: This is derived from MySQL 8.0 EXPLAIN FORMAT=JSON output analysis.
	// For a full table scan, MySQL computes read_cost as approximately:
	//   read_cost = rows * per_row_cost + pages * io_block_read_cost
	// The per_row_cost of 0.051 includes:
	//   - Cost of fetching each row from the clustered index leaf pages
	//   - Cost of row parsing and tuple construction
	//   - Buffer pool access overhead per row
	// This is higher than the index scan cost (0.0077) because:
	//   1. Full rows are larger than index entries
	//   2. Sequential scan reads all rows, not just matching ones
	//   3. Includes row materialization overhead
	// Note: 0.051 ≈ MemoryBlockReadCost80 (0.25) * 0.2, where 0.2 represents the
	// amortized per-row fraction of page I/O cost in sequential access patterns.
	readCost := float64(tableStats.TotalRows)*0.051 + float64(tableStats.TotalPages)*MemoryBlockReadCost80

	// eval_cost: CPU cost to evaluate FILTERED rows (not all rows)
	evalCost := float64(estimatedRows) * RowEvaluateCost80

	cost.IOCost = readCost
	cost.CPUCost = evalCost
	cost.TotalCost = readCost + evalCost

	cost.Details = fmt.Sprintf("Full table scan (MySQL 8.0): %d pages, %d rows examined, %d rows after filter (%.2f%% selectivity)",
		tableStats.TotalPages, tableStats.TotalRows, estimatedRows, selectivity*100)

	// Fill MySQL EXPLAIN FORMAT=JSON compatible fields
	cost.QueryCost = cost.TotalCost
	cost.ReadCost = readCost
	cost.EvalCost = evalCost
	cost.Filtered = selectivity * 100.0
	cost.RowsExaminedPerScan = tableStats.TotalRows
	cost.RowsProducedPerJoin = estimatedRows

	return cost
}

// estimateSortCost80 calculates sort cost (MySQL 8.0)
// Uses merge-sort algorithm cost model with consideration for sort buffer limits.
func estimateSortCost80(rows int64) float64 {
	if rows == 0 {
		return 0
	}

	// CPU cost: O(n log n) comparisons for merge sort
	comparisons := float64(rows) * math.Log2(float64(rows))
	cpuCost := comparisons * KeyCompareCost80

	// Sort buffer size: 100,000 rows
	// This approximates MySQL's sort_buffer_size default (~256KB / ~2.5 bytes per pointer).
	// In practice, the actual number of rows that fit depends on row size.
	// When rows exceed this limit, MySQL uses external merge sort with temp files.
	sortBufferRows := int64(100000)

	ioCost := 0.0
	if rows > sortBufferRows {
		chunks := int64(math.Ceil(float64(rows) / float64(sortBufferRows)))
		// External sort I/O cost:
		// - Factor 2.0: each row is written once to temp file and read back once
		// - Divisor 100.0: rows are grouped into blocks (~100 rows per I/O block)
		// This models the overhead of spilling to disk and merging sorted runs.
		ioCost = float64(rows) * 2.0 * IOBlockReadCost80 / 100.0
		// Multi-way merge cost: merging k chunks requires O(k log k) additional I/O
		ioCost += float64(chunks) * SortBlockCost80 * math.Log2(float64(chunks))
	}

	return cpuCost + ioCost
}

// estimateGroupCost80 calculates group cost (MySQL 8.0)
func estimateGroupCost80(rows int64) float64 {
	if rows == 0 {
		return 0
	}

	hashCost := float64(rows) * RowEvaluateCost80
	sortCost := estimateSortCost80(rows)

	if hashCost < sortCost {
		return hashCost
	}
	return sortCost
}

// extractAllColumns80 extracts all column names from WHERE expression
func extractAllColumns80(expr ast.ExprNode, cols map[string]bool) {
	if expr == nil {
		return
	}

	switch e := expr.(type) {
	case *ast.ColumnNameExpr:
		cols[e.Name.Name.L] = true

	case *ast.BinaryOperationExpr:
		extractAllColumns80(e.L, cols)
		extractAllColumns80(e.R, cols)

	case *ast.UnaryOperationExpr:
		extractAllColumns80(e.V, cols)

	case *ast.ParenthesesExpr:
		extractAllColumns80(e.Expr, cols)

	case *ast.PatternInExpr:
		extractAllColumns80(e.Expr, cols)
		for _, item := range e.List {
			extractAllColumns80(item, cols)
		}

	case *ast.BetweenExpr:
		extractAllColumns80(e.Expr, cols)

	case *ast.IsNullExpr:
		extractAllColumns80(e.Expr, cols)

	case *ast.PatternLikeOrIlikeExpr:
		extractAllColumns80(e.Expr, cols)
	}
}

// hasEqualityOnColumn80 checks for equality condition on a specific column
func hasEqualityOnColumn80(expr ast.ExprNode, column string) bool {
	if expr == nil {
		return false
	}

	switch e := expr.(type) {
	case *ast.BinaryOperationExpr:
		// Skip OR conditions
		if e.Op.String() == "or" || e.Op.String() == "OR" {
			return false
		}

		// Check equality
		if e.Op.String() == "eq" || e.Op.String() == "EQ" {
			if extractColumnName(e.L) == column || extractColumnName(e.R) == column {
				return true
			}
		}

		// Recurse for AND
		if e.Op.String() == "and" || e.Op.String() == "AND" || e.Op.String() == "LogicAnd" {
			return hasEqualityOnColumn80(e.L, column) || hasEqualityOnColumn80(e.R, column)
		}

	case *ast.ParenthesesExpr:
		return hasEqualityOnColumn80(e.Expr, column)
	}

	return false
}

// indexStatsToVirtualIndex converts IndexStats to VirtualIndex for cost calculation
func indexStatsToVirtualIndex(idx *db.IndexStats, tableStats *db.TableStats) *db.VirtualIndex {
	if idx == nil {
		return nil
	}

	columns := make([]string, len(idx.Columns))
	for i, col := range idx.Columns {
		columns[i] = col.Name
	}

	var selectivity float64 = 1.0
	if idx.Cardinality > 0 && tableStats.TotalRows > 0 {
		selectivity = float64(idx.Cardinality) / float64(tableStats.TotalRows)
	}

	return &db.VirtualIndex{
		Name:      idx.Name,
		Columns:   columns,
		IsUnique:  idx.IsUnique,
		IsPrimary: idx.IsPrimary,
		Statistics: db.IndexStatistics{
			Cardinality:         idx.Cardinality,
			PrefixCardinalities: idx.PrefixCardinalities,
			AvgRowsPerKey:       float64(tableStats.TotalRows) / float64(max80(idx.Cardinality, 1)),
			TreeHeight:          estimateTreeHeight80(tableStats.TotalRows),
			LeafPages:           estimateLeafPages80(tableStats.TotalRows),
			IndexPages:          estimateIndexPages80(tableStats.TotalRows),
			Selectivity:         selectivity,
		},
	}
}

// estimateTreeHeight80 estimates B-tree height based on row count
// Uses the formula: height = ceil(log_fanout(rows))
func estimateTreeHeight80(rows int64) int {
	if rows <= 0 {
		return 1
	}
	// Fanout: 150 entries per internal node
	// Derivation: InnoDB page size is 16KB, internal node entries are ~100 bytes each
	// (8-byte key + 6-byte page pointer + overhead), giving ~150 entries per page.
	// This determines how quickly tree height grows with row count:
	//   - 150 rows: height 1
	//   - 22,500 rows: height 2
	//   - 3.4M rows: height 3
	//   - 500M rows: height 4
	fanout := 150.0
	height := int(math.Ceil(math.Log(float64(rows)) / math.Log(fanout)))
	if height < 1 {
		height = 1
	}
	return height
}

// estimateLeafPages80 estimates number of leaf pages in a B-tree index
func estimateLeafPages80(rows int64) int64 {
	if rows <= 0 {
		return 1
	}
	// Entries per leaf page: 300
	// Derivation: InnoDB leaf pages store full index entries (key + row pointer).
	// With 16KB page size and ~50 bytes per entry (varies by key size),
	// approximately 300 entries fit per leaf page.
	// This is higher than internal node fanout (150) because leaf entries
	// don't need child page pointers.
	entriesPerPage := int64(300)
	pages := (rows + entriesPerPage - 1) / entriesPerPage
	if pages < 1 {
		pages = 1
	}
	return pages
}

// estimateIndexPages80 estimates total index pages (leaf + internal nodes)
func estimateIndexPages80(rows int64) int64 {
	leafPages := estimateLeafPages80(rows)
	// Non-leaf pages ratio: 1 internal page per 100 leaf pages
	// Derivation: With fanout of 150, each internal node points to ~150 children.
	// Using 100 as a conservative estimate accounts for page splits and fill factor.
	// Total internal nodes ≈ leafPages / 100 (approximation of geometric series sum).
	nonLeafPages := (leafPages + 99) / 100
	return leafPages + nonLeafPages
}

// max80 returns the maximum of two int64 values
func max80(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
