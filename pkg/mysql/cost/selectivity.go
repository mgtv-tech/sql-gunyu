package cost

import (
	"math"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

// 选择性估算（表达式树、直方图、索引统计）

// estimateExprTreeSelectivity estimates selectivity for an expression tree
func estimateExprTreeSelectivity(exprTree parser.ExprNode, tableInfo *db.TableInfo) float64 {
	return estimateExprTreeSelectivityWithCache(exprTree, tableInfo, nil)
}

func estimateExprTreeSelectivityWithCache(exprTree parser.ExprNode, tableInfo *db.TableInfo, cache *db.SampleMatchCache) float64 {
	if exprTree == nil {
		return 1.0 // No conditions = all rows match
	}

	switch expr := exprTree.(type) {
	case *parser.BinaryOperationExpr:
		return estimateBinaryOpSelectivityWithCache(expr, tableInfo, cache)

	case *parser.ParenthesesExpr:
		return estimateExprTreeSelectivityWithCache(expr.Expr, tableInfo, cache)

	case *parser.PatternInExpr:
		return estimateInSelectivityWithCache(expr, tableInfo, cache)

	case *parser.BetweenExpr:
		return estimateBetweenSelectivity(expr, tableInfo)

	case *parser.PatternLikeOrIlikeExpr:
		return estimateLikeSelectivity(expr, tableInfo)

	case *parser.IsNullExpr:
		return estimateIsNullSelectivity(expr, tableInfo)

	case *parser.UnaryOperationExpr:
		return estimateUnaryOpSelectivityWithCache(expr, tableInfo, cache)

	case *parser.ColumnNameExpr:
		return COND_FILTER_ALLPASS

	case *parser.ValueExpr:
		return COND_FILTER_ALLPASS

	case *parser.FuncCallExpr:
		return COND_FILTER_ALLPASS

	default:
		return COND_FILTER_ALLPASS
	}
}

// ==============================================================================
// Binary Operation Selectivity
// ==============================================================================

// estimateBinaryOpSelectivity handles binary operations (=, <, >, AND, OR, XOR, etc.)
func estimateBinaryOpSelectivity(expr *parser.BinaryOperationExpr, tableInfo *db.TableInfo) float64 {
	return estimateBinaryOpSelectivityWithCache(expr, tableInfo, nil)
}

func estimateBinaryOpSelectivityWithCache(expr *parser.BinaryOperationExpr, tableInfo *db.TableInfo, cache *db.SampleMatchCache) float64 {
	switch expr.Op {
	// Logical operators
	case parser.OpLogicAnd:
		leftSel := estimateExprTreeSelectivityWithCache(expr.L, tableInfo, cache)
		rightSel := estimateExprTreeSelectivityWithCache(expr.R, tableInfo, cache)
		return estimateAndSelectivity(leftSel, rightSel)

	case parser.OpLogicOr:
		leftSel := estimateExprTreeSelectivityWithCache(expr.L, tableInfo, cache)
		rightSel := estimateExprTreeSelectivityWithCache(expr.R, tableInfo, cache)
		return estimateOrSelectivity(leftSel, rightSel, false)

	case parser.OpLogicXor:
		leftSel := estimateExprTreeSelectivityWithCache(expr.L, tableInfo, cache)
		rightSel := estimateExprTreeSelectivityWithCache(expr.R, tableInfo, cache)
		return estimateXorSelectivity(leftSel, rightSel)

	// Comparison operators
	case parser.OpEQ:
		if isNullValue(expr.L) || isNullValue(expr.R) {
			return 0.0
		}
		return estimateComparisonSelectivityWithCache(expr, parser.OpEQ, tableInfo, cache)

	case parser.OpNE:
		if isNullValue(expr.L) || isNullValue(expr.R) {
			return 0.0
		}
		columnName, value, ok := extractColumnAndValue(expr)
		if !ok {
			return 1.0 - COND_FILTER_EQUALITY
		}
		eqSel := estimateEqualitySelectivity80(columnName, value, tableInfo)
		if tableInfo != nil {
			if hist := tableInfo.GetColumnHistogram(columnName); hist != nil && len(hist.Buckets) > 0 {
				return math.Max(hist.NonNullMass()-eqSel, 0)
			}
		}
		return math.Max(1.0-eqSel, 0)

	case parser.OpLT:
		if isNullValue(expr.L) || isNullValue(expr.R) {
			return 0.0
		}
		return estimateComparisonSelectivityWithCache(expr, parser.OpLT, tableInfo, cache)

	case parser.OpLE:
		if isNullValue(expr.L) || isNullValue(expr.R) {
			return 0.0
		}
		return estimateComparisonSelectivityWithCache(expr, parser.OpLE, tableInfo, cache)

	case parser.OpGT:
		if isNullValue(expr.L) || isNullValue(expr.R) {
			return 0.0
		}
		return estimateComparisonSelectivityWithCache(expr, parser.OpGT, tableInfo, cache)

	case parser.OpGE:
		if isNullValue(expr.L) || isNullValue(expr.R) {
			return 0.0
		}
		return estimateComparisonSelectivityWithCache(expr, parser.OpGE, tableInfo, cache)

	case parser.OpNullEQ:
		return estimateNullSafeEqualSelectivityWithCache(expr, tableInfo, cache)

	default:
		return COND_FILTER_ALLPASS
	}
}

// estimateUnaryOpSelectivity handles unary operations (NOT, -, etc.)
func estimateUnaryOpSelectivity(expr *parser.UnaryOperationExpr, tableInfo *db.TableInfo) float64 {
	return estimateUnaryOpSelectivityWithCache(expr, tableInfo, nil)
}

func estimateUnaryOpSelectivityWithCache(expr *parser.UnaryOperationExpr, tableInfo *db.TableInfo, cache *db.SampleMatchCache) float64 {
	switch expr.Op {
	case parser.OpNot:
		childSel := estimateExprTreeSelectivityWithCache(expr.V, tableInfo, cache)
		return estimateNotSelectivity(childSel)

	default:
		return COND_FILTER_ALLPASS
	}
}

// estimateNullSafeEqualSelectivity estimates selectivity for NULL-safe equal operator <=>
func estimateNullSafeEqualSelectivity(expr *parser.BinaryOperationExpr, tableInfo *db.TableInfo) float64 {
	return estimateNullSafeEqualSelectivityWithCache(expr, tableInfo, nil)
}

func estimateNullSafeEqualSelectivityWithCache(expr *parser.BinaryOperationExpr, tableInfo *db.TableInfo, cache *db.SampleMatchCache) float64 {
	leftIsNull := isNullValue(expr.L)
	rightIsNull := isNullValue(expr.R)

	if leftIsNull && rightIsNull {
		return COND_FILTER_ALLPASS
	}

	if leftIsNull || rightIsNull {
		var columnExpr parser.ExprNode
		if leftIsNull {
			columnExpr = expr.R
		} else {
			columnExpr = expr.L
		}

		columnNameL := extractColumnNameL(columnExpr)
		return estimateColumnNullSelectivity(columnNameL, tableInfo)
	}

	return estimateComparisonSelectivityWithCache(expr, parser.OpEQ, tableInfo, cache)
}

// estimateComparisonSelectivity estimates selectivity for comparison operators
func estimateComparisonSelectivity(expr *parser.BinaryOperationExpr, op parser.Op, tableInfo *db.TableInfo) float64 {
	return estimateComparisonSelectivityWithCache(expr, op, tableInfo, nil)
}

func estimateComparisonSelectivityWithCache(expr *parser.BinaryOperationExpr, op parser.Op, tableInfo *db.TableInfo, cache *db.SampleMatchCache) float64 {
	columnNameL, value, ok := extractColumnAndValue(expr)
	if !ok {
		switch op {
		case parser.OpEQ:
			return COND_FILTER_EQUALITY
		case parser.OpGT, parser.OpLT:
			return COND_FILTER_INEQUALITY
		case parser.OpGE, parser.OpLE:
			return COND_FILTER_INEQUALITY + COND_FILTER_EQUALITY
		default:
			return COND_FILTER_EQUALITY
		}
	}

	switch op {
	case parser.OpEQ:
		return estimateEqualitySelectivityWithIndexWithCache(columnNameL, value, tableInfo, cache)

	case parser.OpGT, parser.OpLT, parser.OpGE, parser.OpLE:
		return estimateRangeSelectivity(columnNameL, op, value, tableInfo)

	default:
		return COND_FILTER_EQUALITY
	}
}

// ==============================================================================
// Equality Selectivity
// ==============================================================================

// estimateEqualitySelectivityWithIndex estimates equality selectivity
//
// Evidence order for equality selectivity estimation:
// 1. Positive page-sample frequency (when within the index dive limit)
// 2. Index statistics (records_per_key)
// 3. Histogram - MySQL 8.0+
// 4. Column NDV - distinct count based
// 5. Default heuristics
//
// 参考 MySQL 源码：
// - sql/handler.cc: handler::records_in_range()
// - sql/range_optimizer/range_scan_plan.cc
func estimateEqualitySelectivityWithIndex(columnNameL string, value any, tableInfo *db.TableInfo) float64 {
	return estimateEqualitySelectivityWithIndexWithCache(columnNameL, value, tableInfo, nil)
}

func estimateEqualitySelectivityWithIndexWithCache(columnNameL string, value any, tableInfo *db.TableInfo, cache *db.SampleMatchCache) float64 {
	if tableInfo == nil {
		return COND_FILTER_EQUALITY
	}

	// Page windows can miss values that exist outside the sampled ranges.
	// Use their frequency only after observing the requested value.
	estimator := db.NewIndexDiveEstimatorWithCache(tableInfo, cache)
	if estimator.ShouldUseIndexDive(1) {
		result := estimator.EstimateEqualityRows(columnNameL, value)
		if result.UsedIndexDive && result.SampledMatches > 0 {
			return result.Selectivity
		}
	}

	// 2. Try index statistics (records_per_key)
	if selectivity, found := estimateSelectivityFromIndexStats(columnNameL, tableInfo); found {
		return selectivity
	}

	// 3. Try histogram (MySQL 8.0)
	if histogram := tableInfo.GetColumnHistogram(columnNameL); histogram != nil {
		return estimateEqualitySelectivity80(columnNameL, value, tableInfo)
	}

	// 4. Fall back to column statistics (MySQL 5.7 method)
	return estimateEqualitySelectivity57(columnNameL, value, tableInfo)
}

// estimateSelectivityFromIndexStats estimates selectivity using index statistics (records_per_key)
func estimateSelectivityFromIndexStats(columnNameL string, tableInfo *db.TableInfo) (float64, bool) {
	indexes := tableInfo.GetIndexStats()
	if len(indexes) == 0 {
		return 0.0, false
	}

	var bestSelectivity float64 = -1.0
	var found bool

	for _, idx := range indexes {
		// Check if this column is used in the index
		colPosition := -1
		for i, col := range idx.Columns {
			if col.NameL == columnNameL {
				colPosition = i
				break
			}
		}

		if colPosition == -1 {
			continue
		}

		// For non-leading columns, we can only use them if all preceding columns
		// have equality conditions - but since this function only checks one column,
		// we can only use this index if the column is the leading column
		// For composite index usage with multiple columns, use matchCompositeIndex instead
		if colPosition > 0 {
			continue
		}

		var cardinality int64

		// Use prefix cardinality if available
		if len(idx.PrefixCardinalities) > 0 && idx.PrefixCardinalities[0] > 0 {
			cardinality = idx.PrefixCardinalities[0]
		} else if idx.Cardinality > 0 {
			// Fallback to full index cardinality
			cardinality = idx.Cardinality
		}

		if cardinality > 0 {
			selectivity := 1.0 / float64(cardinality)

			// Unique index: ensure selectivity doesn't exceed 1/cardinality
			// For unique index, exactly one row per value (or 0)
			// Keep the selectivity as is
			if selectivity > 1.0 {
				selectivity = 1.0
			}

			// Take the maximum selectivity among all candidate indexes
			// (MySQL uses conservative approach - takes the least selective)
			if !found || selectivity > bestSelectivity {
				bestSelectivity = selectivity
				found = true
			}
		}
	}

	if found {
		return bestSelectivity, true
	}

	return 0.0, false
}

// estimateEqualitySelectivity57 estimates selectivity for equality conditions (MySQL 5.7)
// Formula: selectivity = 1 / column_cardinality
// For low-cardinality columns, applies a skew factor to account for non-uniform distribution
func estimateEqualitySelectivity57(columnName string, value any, tableInfo *db.TableInfo) float64 {
	if tableInfo == nil {
		return COND_FILTER_EQUALITY
	}

	// Use column cardinality (distinct count)
	colStats := tableInfo.GetColumnStats(columnName)
	if colStats != nil && colStats.DistinctCount > 0 {
		// Base selectivity = 1 / NDV (number of distinct values)
		selectivity := 1.0 / float64(colStats.DistinctCount)

		// Apply data skew adjustment for low-cardinality columns
		// Empirical observation: columns with NDV < 10 often have skewed distributions
		// following Zipf's law - the most common values occur more frequently than
		// a uniform distribution would suggest.
		//
		// Adjustment factors based on typical data distributions:
		// - NDV 2-3: top value often has 40-60% of rows (factor ~1.5)
		// - NDV 4-5: top value often has 30-50% of rows (factor ~2.0)
		// - NDV 6-10: top value often has 20-40% of rows (factor ~1.5)
		// - NDV > 10: distribution tends toward uniform (factor ~1.0)
		if colStats.DistinctCount <= 3 {
			selectivity *= 1.5
		} else if colStats.DistinctCount <= 5 {
			selectivity *= 2.0 // This gives ~40% for NDV=5, matching observed MySQL behavior
		} else if colStats.DistinctCount <= 10 {
			selectivity *= 1.5
		}
		// For NDV > 10, keep the uniform assumption
		if selectivity > 1.0 {
			selectivity = 1.0
		}

		return selectivity
	}

	// Default equality selectivity
	return COND_FILTER_EQUALITY
}

// estimateEqualitySelectivity80 estimates equality selectivity using histogram (MySQL 8.0)
// Algorithm:
// 1. Find bucket containing the value
// 2. Calculate bucket height = bucket.frequency - prev_bucket.frequency
// 3. Selectivity = bucket_height / bucket.distinct_count
func estimateEqualitySelectivity80(columnNameL string, value any, tableInfo *db.TableInfo) float64 {
	var histogram *db.Histogram
	if tableInfo != nil {
		histogram = tableInfo.GetColumnHistogram(columnNameL)
	}

	// Try histogram first if available
	if histogram != nil && len(histogram.Buckets) > 0 && value != nil {
		// Find bucket containing the value
		var targetBucket *db.HistogramBucket
		var prevFrequency float64 = 0.0

		for i := range histogram.Buckets {
			bucket := &histogram.Buckets[i]
			if valueInRange(value, bucket.LowerBound, bucket.UpperBound) {
				targetBucket = bucket
				if i > 0 {
					prevFrequency = histogram.Buckets[i-1].Frequency
				}
				break
			}
		}

		// If we found the bucket in histogram, use it
		if targetBucket != nil {
			// Calculate bucket height
			bucketHeight := targetBucket.Frequency - prevFrequency

			// Assume uniform distribution within bucket
			if targetBucket.DistinctCount > 0 {
				return bucketHeight / float64(targetBucket.DistinctCount)
			}

			// Fallback to bucket height
			return bucketHeight
		}

		// Value not found in histogram, fall through to use column statistics
	}

	// Fall back to MySQL 5.7 method (uses column statistics)
	return estimateEqualitySelectivity57(columnNameL, value, tableInfo)
}

// ==============================================================================
// Range Selectivity
// ==============================================================================

// estimateRangeSelectivity estimates selectivity for range conditions
func estimateRangeSelectivity(columnNameL string, op parser.Op, value any, tableInfo *db.TableInfo) float64 {
	if value == nil {
		switch op {
		case parser.OpGT, parser.OpLT:
			return COND_FILTER_INEQUALITY
		case parser.OpGE, parser.OpLE:
			return COND_FILTER_INEQUALITY + COND_FILTER_EQUALITY
		default:
			return COND_FILTER_INEQUALITY
		}
	}

	if tableInfo == nil {
		return COND_FILTER_INEQUALITY
	}

	histogram := tableInfo.GetColumnHistogram(columnNameL)
	if histogram == nil || len(histogram.Buckets) == 0 {
		return estimateRangeSelectivity57(columnNameL, op, value, tableInfo)
	}

	switch op {
	case parser.OpGT:
		return estimateGreaterThan80(value, histogram)
	case parser.OpLT:
		return estimateLessThan80(value, histogram)
	case parser.OpGE:
		gtSel := estimateGreaterThan80(value, histogram)
		eqSel := estimateEqualitySelectivity80(columnNameL, value, tableInfo)
		return math.Min(gtSel+eqSel, 1.0)
	case parser.OpLE:
		ltSel := estimateLessThan80(value, histogram)
		eqSel := estimateEqualitySelectivity80(columnNameL, value, tableInfo)
		return math.Min(ltSel+eqSel, 1.0)
	default:
		return COND_FILTER_INEQUALITY
	}
}

// estimateRangeSelectivity57 estimates selectivity for range conditions (MySQL 5.7)
func estimateRangeSelectivity57(columnNameL string, op parser.Op, value any, tableInfo *db.TableInfo) float64 {
	if value == nil || tableInfo == nil {
		return COND_FILTER_INEQUALITY
	}

	colStats := tableInfo.GetColumnStats(columnNameL)
	if colStats == nil {
		return COND_FILTER_INEQUALITY
	}

	minNumeric, minVal := toFloat64WithType(colStats.MinValue)
	maxNumeric, maxVal := toFloat64WithType(colStats.MaxValue)
	valNumeric, val := toFloat64WithType(value)

	if minNumeric != maxNumeric || minNumeric != valNumeric {
		return COND_FILTER_INEQUALITY
	}

	if maxVal <= minVal {
		return COND_FILTER_INEQUALITY
	}

	switch op {
	case parser.OpGT:
		if val >= maxVal {
			return 0.0
		}
		if val <= minVal {
			return 1.0
		}
		return (maxVal - val) / (maxVal - minVal)

	case parser.OpLT:
		if val <= minVal {
			return 0.0
		}
		if val >= maxVal {
			return 1.0
		}
		return (val - minVal) / (maxVal - minVal)

	case parser.OpGE:
		gtSel := estimateRangeSelectivity57(columnNameL, parser.OpGT, value, tableInfo)
		eqSel := estimateEqualitySelectivity57(columnNameL, value, tableInfo)
		return gtSel + eqSel

	case parser.OpLE:
		ltSel := estimateRangeSelectivity57(columnNameL, parser.OpLT, value, tableInfo)
		eqSel := estimateEqualitySelectivity57(columnNameL, value, tableInfo)
		return ltSel + eqSel

	default:
		return COND_FILTER_INEQUALITY
	}
}

// estimateGreaterThan80 estimates selectivity for > operator using histogram
func estimateGreaterThan80(value any, histogram *db.Histogram) float64 {
	if value == nil || histogram == nil || len(histogram.Buckets) == 0 {
		return COND_FILTER_INEQUALITY
	}

	totalFreq := histogram.NonNullMass()
	comparator := NewHistogramComparator(histogram)
	bucketIndex := -1
	var prevFreq float64 = 0.0

	for i := range histogram.Buckets {
		// A gap has no mass, but later buckets still satisfy the predicate.
		if comparator.LT(value, histogram.Buckets[i].LowerBound) {
			if i == 0 {
				return totalFreq
			}
			return math.Max(totalFreq-histogram.Buckets[i-1].Frequency, 0)
		}
		if comparator.ValueInRange(value, histogram.Buckets[i].LowerBound, histogram.Buckets[i].UpperBound) {
			bucketIndex = i
			if i > 0 {
				prevFreq = histogram.Buckets[i-1].Frequency
			}
			break
		}
	}

	if bucketIndex == -1 {
		if comparator.LT(value, histogram.Buckets[0].LowerBound) {
			return totalFreq // All non-NULL values are greater
		}
		return 0.0 // All values are less
	}

	bucket := &histogram.Buckets[bucketIndex]

	// Estimate position within bucket using comparator
	// For greater than, we want the portion from value to upper bound
	// A point bucket contains only the boundary value, never a greater value.
	if comparator.Equal(bucket.LowerBound, bucket.UpperBound) {
		return math.Max(totalFreq-bucket.Frequency, 0)
	}
	position := comparator.EstimatePosition(value, bucket.LowerBound, bucket.UpperBound)
	intraBucketRatio := 1.0 - position

	bucketHeight := bucket.Frequency - prevFreq
	intraBucketSelectivity := intraBucketRatio * bucketHeight
	remainingSelectivity := math.Max(totalFreq-bucket.Frequency, 0)

	return intraBucketSelectivity + remainingSelectivity
}

// estimateLessThan80 estimates selectivity for < operator using histogram
func estimateLessThan80(value any, histogram *db.Histogram) float64 {
	if value == nil || histogram == nil || len(histogram.Buckets) == 0 {
		return COND_FILTER_INEQUALITY
	}

	totalFreq := histogram.NonNullMass()
	// Create comparator based on histogram type info
	comparator := NewHistogramComparator(histogram)

	bucketIndex := -1
	var prevFreq float64 = 0.0

	for i := range histogram.Buckets {
		// Preserve the cumulative mass preceding a gap between buckets.
		if comparator.LT(value, histogram.Buckets[i].LowerBound) {
			if i == 0 {
				return 0
			}
			return histogram.Buckets[i-1].Frequency
		}
		if comparator.ValueInRange(value, histogram.Buckets[i].LowerBound, histogram.Buckets[i].UpperBound) {
			bucketIndex = i
			if i > 0 {
				prevFreq = histogram.Buckets[i-1].Frequency
			}
			break
		}
	}

	if bucketIndex == -1 {
		if comparator.LT(value, histogram.Buckets[0].LowerBound) {
			return 0.0 // No values are less
		}
		return totalFreq // All non-NULL values are less
	}

	bucket := &histogram.Buckets[bucketIndex]

	// Estimate position within bucket using comparator
	// For less than, we want the portion from lower bound to value
	intraBucketRatio := comparator.EstimatePosition(value, bucket.LowerBound, bucket.UpperBound)

	bucketHeight := bucket.Frequency - prevFreq
	intraBucketSelectivity := intraBucketRatio * bucketHeight
	precedingSelectivity := prevFreq

	return precedingSelectivity + intraBucketSelectivity
}

func estimateBetween80(leftValue, rightValue any, histogram *db.Histogram, columnNameL string, tableInfo *db.TableInfo) float64 {
	// Over non-NULL rows, P(A ∪ B) = NonNullMass when leftValue <= rightValue,
	// so P(A ∩ B) = P(A) + P(B) - NonNullMass.
	totalFreq := histogram.NonNullMass()
	gteSel := estimateGreaterThan80(leftValue, histogram) + estimateEqualitySelectivity80(columnNameL, leftValue, tableInfo)
	lteSel := estimateLessThan80(rightValue, histogram) + estimateEqualitySelectivity80(columnNameL, rightValue, tableInfo)
	selectivity := lteSel + gteSel - totalFreq

	return math.Max(math.Min(selectivity, totalFreq), 0)
}

// ==============================================================================
// IN / BETWEEN / LIKE / IS NULL Selectivity
// ==============================================================================

// estimateInSelectivity estimates selectivity for IN clause
func estimateInSelectivity(expr *parser.PatternInExpr, tableInfo *db.TableInfo) float64 {
	return estimateInSelectivityWithCache(expr, tableInfo, nil)
}

func estimateInSelectivityWithCache(expr *parser.PatternInExpr, tableInfo *db.TableInfo, cache *db.SampleMatchCache) float64 {
	inSel := estimateInSelectivityInternalWithCache(expr, tableInfo, cache)
	if expr.Not {
		return 1.0 - inSel
	}
	return inSel
}

func estimateInSelectivityInternal(expr *parser.PatternInExpr, tableInfo *db.TableInfo) float64 {
	return estimateInSelectivityInternalWithCache(expr, tableInfo, nil)
}

func estimateInSelectivityInternalWithCache(expr *parser.PatternInExpr, tableInfo *db.TableInfo, cache *db.SampleMatchCache) float64 {
	columnNameL := extractColumnNameL(expr.Expr)
	if columnNameL == "" {
		numValues := len(expr.List)
		selectivity := float64(numValues) * COND_FILTER_EQUALITY
		return math.Min(selectivity, IN_MAX_FILTER)
	}

	values := inLiteralValues(expr.List)

	if tableInfo == nil {
		selectivity := float64(len(values)) * COND_FILTER_EQUALITY
		return math.Min(selectivity, IN_MAX_FILTER)
	}

	// 1. 首先尝试 index dive（模拟 MySQL 的行为）
	// MySQL 只有当 IN 列表元素数 < eq_range_index_dive_limit 时才使用 index dive
	estimator := db.NewIndexDiveEstimatorWithCache(tableInfo, cache)
	if estimator.ShouldUseIndexDive(len(values)) {
		result := estimator.EstimateInListRows(columnNameL, values)
		if result.UsedIndexDive && result.TotalSampled > 0 {
			selectivity := result.Selectivity
			if selectivity > 1.0 {
				selectivity = 1.0
			}
			return selectivity
		}
	}

	// 2. 使用 histogram
	histogram := tableInfo.GetColumnHistogram(columnNameL)
	if histogram != nil && len(histogram.Buckets) > 0 {
		totalSelectivity := 0.0
		for _, val := range values {
			selectivity := estimateEqualitySelectivity80(columnNameL, val, tableInfo)
			totalSelectivity += selectivity
		}
		if totalSelectivity > 1.0 {
			return 1.0
		}
		return totalSelectivity
	}

	// 3. 使用 column statistics
	colStats := tableInfo.GetColumnStats(columnNameL)
	if colStats != nil && colStats.DistinctCount > 0 {
		selectivity := float64(len(values)) / float64(colStats.DistinctCount)
		return math.Min(selectivity, IN_MAX_FILTER)
	}

	// 4. 默认启发式
	selectivity := float64(len(values)) * COND_FILTER_EQUALITY
	return math.Min(selectivity, IN_MAX_FILTER)
}

// estimateBetweenSelectivity estimates selectivity for BETWEEN clause
func estimateBetweenSelectivity(expr *parser.BetweenExpr, tableInfo *db.TableInfo) float64 {
	betweenSel := estimateBetweenSelectivityInternal(expr, tableInfo)
	if expr.Not {
		return 1.0 - betweenSel
	}
	return betweenSel
}

func estimateBetweenSelectivityInternal(expr *parser.BetweenExpr, tableInfo *db.TableInfo) float64 {
	columnNameL := extractColumnNameL(expr.Expr)
	if columnNameL == "" {
		return COND_FILTER_BETWEEN
	}

	leftValue := extractValueFromExpr(expr.Left)
	rightValue := extractValueFromExpr(expr.Right)

	if leftValue == nil || rightValue == nil || tableInfo == nil {
		return COND_FILTER_BETWEEN
	}

	histogram := tableInfo.GetColumnHistogram(columnNameL)
	if histogram != nil && len(histogram.Buckets) > 0 {
		return estimateBetween80(leftValue, rightValue, histogram, columnNameL, tableInfo)
	}

	colStats := tableInfo.GetColumnStats(columnNameL)
	if colStats != nil {
		dataType := string(InferHistogramDataType(colStats.DataType))
		comparator := NewHistogramComparatorFromType(dataType, "", "")

		if comparator.IsString() {
			return estimateBetweenSelectivityForStrings(comparator, leftValue, rightValue, colStats)
		}

		// For numeric types, use numeric comparison
		minNumeric, minVal := toFloat64WithType(colStats.MinValue)
		maxNumeric, maxVal := toFloat64WithType(colStats.MaxValue)
		leftNumeric, leftVal := toFloat64WithType(leftValue)
		rightNumeric, rightVal := toFloat64WithType(rightValue)

		if minNumeric != maxNumeric || minNumeric != leftNumeric || minNumeric != rightNumeric {
			return COND_FILTER_BETWEEN
		}

		if maxVal > minVal {
			rangeStart := math.Max(leftVal, minVal)
			rangeEnd := math.Min(rightVal, maxVal)

			if rangeEnd >= rangeStart {
				selectivity := (rangeEnd - rangeStart) / (maxVal - minVal)
				if colStats.DistinctCount > 0 {
					// BETWEEN 有两个端点（左边界和右边界）的选择性：1/100 + 1/100 = 2%
					selectivity += 2.0 / float64(colStats.DistinctCount)
				}
				if selectivity > 1.0 {
					selectivity = 1.0
				}
				return selectivity
			}
			return 0.0
		}
	}

	return COND_FILTER_BETWEEN
}

// estimateBetweenSelectivityForStrings estimates BETWEEN selectivity for string columns
func estimateBetweenSelectivityForStrings(comparator *HistogramComparator, leftValue, rightValue any, colStats *db.ColumnStats) float64 {
	// Check if range is valid (left <= right)
	if comparator.GT(leftValue, rightValue) {
		return 0.0
	}

	// Check if range is completely outside column range
	if colStats.MinValue != nil && comparator.LT(rightValue, colStats.MinValue) {
		return 0.0
	}
	if colStats.MaxValue != nil && comparator.GT(leftValue, colStats.MaxValue) {
		return 0.0
	}

	// Use position estimation for string ranges
	if colStats.MinValue != nil && colStats.MaxValue != nil {
		leftPos := comparator.EstimatePosition(leftValue, colStats.MinValue, colStats.MaxValue)
		rightPos := comparator.EstimatePosition(rightValue, colStats.MinValue, colStats.MaxValue)

		selectivity := rightPos - leftPos
		if selectivity < 0 {
			selectivity = 0
		}
		if colStats.DistinctCount > 0 {
			selectivity += 2.0 / float64(colStats.DistinctCount)
		}

		if selectivity > 1.0 {
			selectivity = 1.0
		}
		return selectivity
	}

	// Fallback to default
	return COND_FILTER_BETWEEN
}

// estimateLikeSelectivity estimates selectivity for LIKE clause
func estimateLikeSelectivity(expr *parser.PatternLikeOrIlikeExpr, tableInfo *db.TableInfo) float64 {
	likeSel := estimateLikeSelectivityInternal(expr, tableInfo)
	if expr.Not {
		return 1.0 - likeSel
	}
	return likeSel
}

func estimateLikeSelectivityInternal(expr *parser.PatternLikeOrIlikeExpr, tableInfo *db.TableInfo) float64 {
	columnNameL := extractColumnNameL(expr.Expr)
	if columnNameL == "" || tableInfo == nil {
		return COND_FILTER_BETWEEN
	}

	// 只处理 LIKE，ILIKE 使用默认选择性
	if !expr.IsLike {
		return getDefaultFilteringProbability(columnNameL, tableInfo, COND_FILTER_BETWEEN)
	}

	// 提取 pattern 值
	patternVal := extractValueFromExpr(expr.Pattern)
	if patternVal == nil {
		return COND_FILTER_BETWEEN
	}

	pattern, ok := patternVal.(string)
	if !ok || len(pattern) == 0 {
		return COND_FILTER_BETWEEN
	}

	// 检查是否是前缀匹配（不以 % 或 _ 开头）
	// MySQL 只有前缀匹配才能有效利用索引和直方图
	if pattern[0] == '%' || pattern[0] == '_' {
		// 非前缀匹配（如 '%abc%' 或 '_abc'），使用默认选择性
		// MySQL 对这类 LIKE 无法使用索引，选择性较差
		return COND_FILTER_BETWEEN
	}

	// 提取前缀（% 或 _ 之前的部分）
	prefix := extractLikePrefix(pattern, expr.Escape)
	if len(prefix) == 0 {
		return COND_FILTER_BETWEEN
	}

	// MySQL 风格：将 LIKE 'abc%' 转换为范围查询 col >= 'abc' AND col < 'abd'
	lowerBound := prefix
	upperBound := likePrefixToUpperBound(prefix)

	// 优先使用直方图估算范围选择性
	if selectivity := getHistogramRangeSelectivity(columnNameL, lowerBound, upperBound,
		true, false, tableInfo); selectivity >= 0 {
		return selectivity
	}

	// 没有直方图时，使用 min/max 统计信息估算
	colStats := tableInfo.GetColumnStats(columnNameL)
	if colStats != nil && colStats.MinValue != nil && colStats.MaxValue != nil {
		if selectivity := estimateLikePrefixWithMinMax(lowerBound, upperBound,
			colStats.MinValue, colStats.MaxValue); selectivity >= 0 {
			return selectivity
		}
	}

	// 最后回退到基于 NDV 的估算
	if colStats != nil && colStats.DistinctCount > 0 {
		ndv := colStats.DistinctCount
		prefixLen := len(prefix)
		// 前缀越长，匹配的值越少
		prefixFactor := math.Pow(2.0, float64(prefixLen-1))
		selectivity := 1.0 / (float64(ndv) * prefixFactor)
		if selectivity > 0.25 {
			selectivity = 0.25
		}
		tableRows := tableInfo.GetTableRows()
		if tableRows > 0 && selectivity < 1.0/float64(tableRows) {
			selectivity = 1.0 / float64(tableRows)
		}
		return selectivity
	}

	// 无统计信息时的默认值
	return COND_FILTER_BETWEEN
}

// estimateColumnNullSelectivity estimates the fraction of rows where columnNameL IS NULL.
func estimateColumnNullSelectivity(columnNameL string, tableInfo *db.TableInfo) float64 {
	if columnNameL == "" || tableInfo == nil {
		return 0.05
	}
	if colMeta := tableInfo.GetColumn(columnNameL); colMeta != nil && !colMeta.IsNullable {
		return 0.0
	}
	tableRows := tableInfo.GetTableRows()
	colStats := tableInfo.GetColumnStats(columnNameL)
	if colStats == nil || tableRows <= 0 {
		return 0.05
	}
	nullRatio := float64(colStats.NullCount) / float64(tableRows)
	if nullRatio < 0 {
		return 0.0
	}
	if nullRatio > 1.0 {
		return 1.0
	}
	return nullRatio
}

// estimateIsNullSelectivity estimates selectivity for IS NULL / IS NOT NULL
func estimateIsNullSelectivity(expr *parser.IsNullExpr, tableInfo *db.TableInfo) float64 {
	columnName := extractColumnNameL(expr.Expr)
	nullRatio := estimateColumnNullSelectivity(columnName, tableInfo)
	if expr.Not {
		return 1.0 - nullRatio
	}
	return nullRatio
}

// ==============================================================================
// Logic Operation Selectivity (AND, OR, NOT, XOR)
// ==============================================================================

// estimateAndSelectivity estimates selectivity for AND conditions
func estimateAndSelectivity(selectivityA, selectivityB float64) float64 {
	return selectivityA * selectivityB
}

// estimateOrSelectivity estimates selectivity for OR conditions
func estimateOrSelectivity(selectivityA, selectivityB float64, mutuallyExclusive bool) float64 {
	// If either condition is ALLPASS, the OR should also be ALLPASS
	if selectivityA >= COND_FILTER_ALLPASS || selectivityB >= COND_FILTER_ALLPASS {
		return COND_FILTER_ALLPASS
	}

	if mutuallyExclusive {
		result := selectivityA + selectivityB
		if result > 1.0 {
			return 1.0
		}
		return result
	}

	// General case: P(A OR B) = P(A) + P(B) - P(A AND B)
	selectivityAnd := selectivityA * selectivityB
	result := selectivityA + selectivityB - selectivityAnd

	if result > 1.0 {
		return 1.0
	}
	return result
}

// estimateNotSelectivity estimates selectivity for NOT conditions
func estimateNotSelectivity(selectivity float64) float64 {
	if selectivity >= COND_FILTER_ALLPASS {
		return COND_FILTER_ALLPASS
	}

	result := 1.0 - selectivity

	return math.Max(math.Min(result, 1.0), 0)
}

// estimateXorSelectivity estimates selectivity for XOR conditions
func estimateXorSelectivity(selectivityA, selectivityB float64) float64 {
	if selectivityA >= COND_FILTER_ALLPASS || selectivityB >= COND_FILTER_ALLPASS {
		return COND_FILTER_ALLPASS
	}

	// P(A XOR B) = P(A) + P(B) - 2 * P(A) * P(B)
	result := selectivityA + selectivityB - (2 * selectivityA * selectivityB)

	return math.Max(math.Min(result, 1.0), 0)
}

// ==============================================================================
// Index Selectivity Calculation
// ==============================================================================

// calculateIndexSelectivity 计算索引的谓词选择性
//
// 选择性(selectivity)表示满足条件的行占总行数的比例，范围 [0, 1]
// 选择性越小，说明索引过滤效果越好，能过滤掉更多不需要的行
//
// 计算优先级（按准确度从高到低）：
//  1. 复合索引前缀匹配 - 使用正确的前缀基数
//  2. 直方图 - 如果有列的直方图统计信息，使用直方图计算最准确
//  3. NDV（Number of Distinct Values）- 使用索引的基数信息估算
//  4. 启发式规则 - 根据条件类型使用经验值
//
// 复合索引处理（MySQL 规则）：
// - 等值条件必须匹配连续的前缀列
// - 范围条件可以用在等值前缀之后的下一列
// - 使用 PrefixCardinalities[n-1] 作为 n 列前缀的基数
//
// 参数：
//   - expr: WHERE 条件表达式
//   - index: 待评估的索引
//   - tableStats: 表的统计信息
//
// 返回值：选择性值 [0, 1]，1.0 表示无法使用索引或索引无效
func calculateIndexSelectivity(expr parser.ExprNode, index *db.VirtualIndex,
	tableInfo *db.TableInfo) float64 {

	// 参数校验：索引或统计信息无效时返回 1.0（最差选择性）
	if index == nil || len(index.ColumnsL) == 0 || tableInfo.GetTableRows() == 0 {
		return 1.0
	}

	// 首先尝试复合索引匹配
	match := matchCompositeIndex(expr, index, tableInfo)
	if match != nil && match.MatchedPrefixLen > 0 {
		// 使用复合索引的前缀基数计算选择性
		return calculateCompositeIndexSelectivity(match, expr, tableInfo)
	}

	// 获取索引的前导列（leading column）用于单列条件
	leadingCol := index.ColumnsL[0]

	// 等值条件 (col = value)
	if val, ok := getEqualityValue(expr, leadingCol); ok {
		// 优先使用直方图计算选择性（最准确）
		// 直方图记录了列值的分布情况，可以精确计算某个值的占比
		if selectivity := getHistogramEqualitySelectivity(leadingCol, val, tableInfo); selectivity >= 0 {
			return selectivity
		}

		// 没有直方图时，使用索引基数（cardinality）估算
		// NDV = Number of Distinct Values，列中不同值的数量
		// 选择性 ≈ 1/NDV（假设值均匀分布）
		if len(index.Statistics.PrefixCardinalities) > 0 && index.Statistics.PrefixCardinalities[0] > 0 {
			ndv := index.Statistics.PrefixCardinalities[0]
			selectivity := 1.0 / float64(ndv)

			// 确保选择性不超过 1.0
			if selectivity > 1.0 {
				selectivity = 1.0
			}
			return selectivity
		}
	}

	// 范围条件 (col > val, col < val, col BETWEEN a AND b)
	if hasRangeOnColumn(expr, leadingCol) {
		return estimateRangeSelectivityExpr(expr, leadingCol, index, tableInfo)
	}

	// IN 列表条件 (col IN (v1, v2, v3, ...))
	if inValues := getInListValues(expr, leadingCol); len(inValues) > 0 {
		// 优先使用直方图计算 IN 列表的选择性
		// 对 IN 列表中的每个值查询直方图并累加
		if selectivity := getHistogramInSelectivity(leadingCol, inValues, tableInfo); selectivity >= 0 {
			return selectivity
		}

		// 没有直方图时，使用 NDV 估算
		// 选择性 ≈ IN列表元素数 / NDV
		// 例如：IN 列表有 3 个值，NDV 为 100，选择性 ≈ 3/100 = 0.03
		if len(index.Statistics.PrefixCardinalities) > 0 && index.Statistics.PrefixCardinalities[0] > 0 {
			ndv := index.Statistics.PrefixCardinalities[0]
			selectivity := float64(len(inValues)) / float64(ndv)
			if selectivity > 1.0 {
				selectivity = 1.0
			}
			return selectivity
		}
	}

	// LIKE 前缀条件 (col LIKE 'prefix%')
	// 只有前缀匹配才能有效利用索引
	//
	// MySQL 的做法：将 LIKE 'abc%' 转换为范围查询 col >= 'abc' AND col < 'abd'
	// 然后复用范围查询的选择性估算逻辑（直方图或 min/max 统计）
	// 参考：MySQL 源码 sql/range_optimizer/range_scan_plan.cc
	if prefix, ok := explain.GetLikePrefixValue(expr, leadingCol); ok {
		return estimateLikePrefixSelectivityExpr(prefix, leadingCol, tableInfo, index)
	}

	// 如果走到这里，说明调用方没有先使用 canUseIndexForExprCustom 检查
	// 或者表达式不是可索引的条件类型，返回 1.0 表示索引无效
	return 1.0
}

// estimateRangeSelectivityExpr estimates selectivity for range conditions
func estimateRangeSelectivityExpr(expr parser.ExprNode, column string, index *db.VirtualIndex,
	tableInfo *db.TableInfo) float64 {

	lower, upper, includeLower, includeUpper := getRangeBounds(expr, column)

	if selectivity := getHistogramRangeSelectivity(column, lower, upper, includeLower, includeUpper, tableInfo); selectivity >= 0 {
		return selectivity
	}

	colStats := tableInfo.GetColumnStats(column)
	if colStats != nil && colStats.MinValue != nil && colStats.MaxValue != nil {
		selectivity := estimateRangeWithMinMax(lower, upper, colStats.MinValue, colStats.MaxValue)
		if selectivity >= 0 {
			return selectivity
		}
	}

	if lower != nil && upper != nil {
		return 0.15
	} else if lower != nil || upper != nil {
		return 0.33
	}

	return 0.33
}

// estimateLikePrefixSelectivityExpr estimates the selectivity of a LIKE prefix condition.
//
//	MySQL 的核心思想：
//	LIKE 'abc%' => col >= 'abc' AND col < 'abd'
//	这样就可以复用范围查询的选择性估算逻辑，利用直方图或索引统计信息来获得更准确的估算。
func estimateLikePrefixSelectivityExpr(prefix string, leadingCol string,
	tableInfo *db.TableInfo, index *db.VirtualIndex) float64 {
	// 将 LIKE 前缀转换为范围边界
	// 下界：prefix（包含）
	// 上界：prefix 的 "下一个字符串"（不包含）
	lowerBound := prefix
	upperBound := likePrefixToUpperBound(prefix)
	tableRows := tableInfo.GetTableRows()

	// 优先使用直方图估算范围选择性
	if selectivity := getHistogramRangeSelectivity(leadingCol, lowerBound, upperBound,
		true, false, tableInfo); selectivity >= 0 {
		return selectivity
	}

	// 没有直方图时，使用 min/max 统计信息估算
	colStats := tableInfo.GetColumnStats(leadingCol)
	if colStats != nil && colStats.MinValue != nil && colStats.MaxValue != nil {
		if selectivity := estimateLikePrefixWithMinMax(lowerBound, upperBound,
			colStats.MinValue, colStats.MaxValue); selectivity >= 0 {
			return selectivity
		}
	}

	// 最后回退到基于 NDV 的启发式估算
	if tableRows > 0 && len(index.Statistics.PrefixCardinalities) > 0 && index.Statistics.PrefixCardinalities[0] > 0 {
		ndv := index.Statistics.PrefixCardinalities[0]
		// MySQL 的启发式：假设前缀匹配的行数与前缀长度成反比
		// 选择性 ≈ 1 / ndv，但要考虑前缀长度的影响
		prefixLen := len(prefix)
		// 前缀越长，匹配的值越少
		// 使用对数衰减：每增加一个字符，选择性减半
		prefixFactor := math.Pow(2.0, float64(prefixLen-1))
		selectivity := 1.0 / (float64(ndv) * prefixFactor)
		if selectivity > 0.25 {
			selectivity = 0.25 // LIKE 前缀匹配的选择性上限
		}
		if selectivity < 1.0/float64(tableRows) {
			selectivity = 1.0 / float64(tableRows)
		}
		return selectivity
	}

	// 无统计信息时的默认值（MySQL 使用 COND_FILTER_BETWEEN = 0.1111）
	return 0.1111
}

// estimateLikePrefixWithMinMax estimates LIKE prefix selectivity using min/max statistics
//
// 使用列的 min/max 值来估算 LIKE 前缀的选择性
// 将 LIKE 前缀转换为范围查询后，使用线性插值估算
//
// 参数：
//   - lowerBound: 前缀本身（范围下界）
//   - upperBound: 前缀的上界（由 likePrefixToUpperBound 计算）
//   - minValue: 列的最小值
//   - maxValue: 列的最大值
//
// 返回：选择性 [0, 1]，如果无法估算则返回 -1
func estimateLikePrefixWithMinMax(lowerBound, upperBound, minValue, maxValue interface{}) float64 {
	if lowerBound == nil || minValue == nil || maxValue == nil {
		return -1
	}

	// 尝试字符串比较
	lowerStr, lowerOk := lowerBound.(string)
	upperStr, _ := upperBound.(string)
	minStr, minOk := minValue.(string)
	maxStr, maxOk := maxValue.(string)

	if lowerOk && minOk && maxOk {
		return estimateLikePrefixSelectivityString(lowerStr, upperStr, minStr, maxStr)
	}

	// 如果不是字符串类型，返回 -1 表示无法估算
	return -1
}

// estimateLikePrefixSelectivityString estimates selectivity for string LIKE prefix
//
// 对于字符串类型，使用字典序来估算选择性
// 基于前缀在 [min, max] 范围内的位置进行线性插值
func estimateLikePrefixSelectivityString(lower, upper, minVal, maxVal string) float64 {
	// 检查前缀是否完全超出范围
	if lower > maxVal {
		return 0.0 // 前缀大于最大值，没有匹配
	}
	if upper != "" && upper < minVal {
		return 0.0 // 上界小于最小值，没有匹配
	}

	// 计算有效范围
	effectiveLower := lower
	if effectiveLower < minVal {
		effectiveLower = minVal
	}

	effectiveUpper := upper
	if effectiveUpper == "" || effectiveUpper > maxVal {
		effectiveUpper = maxVal
	}

	// 如果有效范围无效，返回最小选择性
	if effectiveLower > effectiveUpper {
		return 0.0
	}

	// 使用字符串的数值化表示来估算范围占比
	// 将字符串转换为可比较的数值
	totalRange := stringToComparableValue(maxVal) - stringToComparableValue(minVal)
	if totalRange <= 0 {
		// min == max，检查是否前缀匹配
		if len(minVal) >= len(lower) && minVal[:len(lower)] == lower {
			return 1.0
		}
		return 0.0
	}

	prefixRange := stringToComparableValue(effectiveUpper) - stringToComparableValue(effectiveLower)
	selectivity := float64(prefixRange) / float64(totalRange)

	selectivity = math.Max(math.Min(selectivity, 1.0), 0)

	// 设置最小选择性，避免估算为 0
	minSelectivity := 0.0001
	if selectivity < minSelectivity {
		selectivity = minSelectivity
	}

	return selectivity
}

// ==============================================================================
// Histogram Selectivity
// ==============================================================================

// getHistogramEqualitySelectivity calculates selectivity for equality using histogram
// Returns -1 if histogram is not available
func getHistogramEqualitySelectivity(columnL string, value any, tableInfo *db.TableInfo) float64 {
	hist := tableInfo.GetColumnHistogram(columnL)
	if hist == nil || len(hist.Buckets) == 0 {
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
		// The factor of 2.0 assumes that unseen values are rarer than the average bucket frequency.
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
		return 1.0 / (2.0 * float64(len(hist.Buckets)))
	}

	return -1
}

// getHistogramInSelectivity calculates selectivity for IN list using histogram
// Returns -1 if histogram is not available
func getHistogramInSelectivity(columnL string, values []any, tableInfo *db.TableInfo) float64 {

	hist := tableInfo.GetColumnHistogram(columnL)
	if hist == nil || len(hist.Buckets) == 0 || len(values) == 0 {
		return -1
	}

	// Sum selectivity for each value in the IN list
	var totalSelectivity float64
	for _, val := range values {
		sel := getHistogramEqualitySelectivity(columnL, val, tableInfo)
		if sel < 0 {
			return -1 // Histogram lookup failed
		}
		totalSelectivity += sel
	}

	return math.Min(totalSelectivity, 1.0)
}

// getHistogramRangeSelectivity calculates selectivity for range using histogram
// Returns -1 if histogram is not available
func getHistogramRangeSelectivity(column string, lowerBound, upperBound any,
	includeLower, includeUpper bool, tableInfo *db.TableInfo) float64 {

	hist := tableInfo.GetColumnHistogram(column)
	if hist == nil || len(hist.Buckets) == 0 {
		return -1
	}

	var lowerFreq, upperFreq float64

	// Find lower bound frequency (cumulative fraction strictly excluded below the range)
	if lowerBound != nil {
		lowerFound := false
		for i, bucket := range hist.Buckets {
			cmpUpper := compareValues(lowerBound, bucket.UpperBound)
			if cmpUpper <= 0 {
				var prevFreq float64
				if i > 0 {
					prevFreq = hist.Buckets[i-1].Frequency
				}
				bucketFreq := math.Max(bucket.Frequency-prevFreq, 0)
				cmpLower := compareValues(lowerBound, bucket.LowerBound)
				isSingleton := compareValues(bucket.LowerBound, bucket.UpperBound) == 0

				switch {
				case cmpLower < 0:
					lowerFreq = prevFreq
				case isSingleton:
					if includeLower {
						lowerFreq = prevFreq
					} else {
						lowerFreq = bucket.Frequency
					}
				case cmpLower == 0:
					if includeLower {
						lowerFreq = prevFreq
					} else if bucket.DistinctCount > 0 {
						lowerFreq = prevFreq + bucketFreq/float64(bucket.DistinctCount)
					} else {
						lowerFreq = prevFreq
					}
				case cmpUpper == 0:
					if !includeLower {
						lowerFreq = bucket.Frequency
					} else if bucket.DistinctCount > 0 {
						lowerFreq = math.Max(prevFreq, bucket.Frequency-bucketFreq/float64(bucket.DistinctCount))
					} else {
						lowerFreq = bucket.Frequency
					}
				default:
					fraction := estimateFractionInBucket(lowerBound, bucket.LowerBound, bucket.UpperBound)
					lowerFreq = prevFreq + bucketFreq*fraction
				}
				lowerFound = true
				break
			}
		}
		if !lowerFound {
			// Lower bound is beyond the histogram maximum: no rows remain.
			lowerFreq = hist.Buckets[len(hist.Buckets)-1].Frequency
		}
	}

	// Find upper bound frequency (cumulative fraction up to the upper end of the range)
	if upperBound != nil {
		upperFound := false
		for i, bucket := range hist.Buckets {
			cmpUpper := compareValues(upperBound, bucket.UpperBound)
			if cmpUpper <= 0 {
				var prevFreq float64
				if i > 0 {
					prevFreq = hist.Buckets[i-1].Frequency
				}
				bucketFreq := math.Max(bucket.Frequency-prevFreq, 0)
				cmpLower := compareValues(upperBound, bucket.LowerBound)
				isSingleton := compareValues(bucket.LowerBound, bucket.UpperBound) == 0

				switch {
				case cmpLower < 0:
					upperFreq = prevFreq
				case isSingleton:
					if includeUpper {
						upperFreq = bucket.Frequency
					} else {
						upperFreq = prevFreq
					}
				case cmpUpper == 0:
					if includeUpper {
						upperFreq = bucket.Frequency
					} else if bucket.DistinctCount > 0 {
						upperFreq = math.Max(prevFreq, bucket.Frequency-bucketFreq/float64(bucket.DistinctCount))
					} else {
						upperFreq = bucket.Frequency
					}
				case cmpLower == 0:
					if !includeUpper {
						upperFreq = prevFreq
					} else if bucket.DistinctCount > 0 {
						upperFreq = prevFreq + bucketFreq/float64(bucket.DistinctCount)
					} else {
						upperFreq = prevFreq
					}
				default:
					fraction := estimateFractionInBucket(upperBound, bucket.LowerBound, bucket.UpperBound)
					upperFreq = prevFreq + bucketFreq*fraction
				}
				upperFound = true
				break
			}
		}
		if !upperFound && compareValues(upperBound, hist.Buckets[len(hist.Buckets)-1].UpperBound) > 0 {
			// Upper bound beyond histogram range
			upperFreq = hist.Buckets[len(hist.Buckets)-1].Frequency
		}
	} else {
		// No upper bound - use max frequency
		upperFreq = hist.Buckets[len(hist.Buckets)-1].Frequency
	}

	selectivity := upperFreq - lowerFreq

	return math.Max(math.Min(selectivity, 1.0), 0)
}

// estimateFractionInBucket estimates what fraction of a bucket the value represents
func estimateFractionInBucket(value, lower, upper any) float64 {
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

// ==============================================================================
// Min/Max Range Estimation
// ==============================================================================

// estimateRangeWithMinMax estimates range selectivity using column min/max values
func estimateRangeWithMinMax(lower, upper, minVal, maxVal any) float64 {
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
		// The requested range does not overlap the sampled min/max.
		// Callers clamp the resulting row estimate to one row, matching
		// MySQL's non-zero records_in_range floor without inventing 0.1%
		// of a large table.
		return 0
	}

	selectivity := (upperFloat - lowerFloat) / totalRange

	return math.Min(selectivity, 1.0)
}

// ==============================================================================
// Default Filtering Probability
// ==============================================================================

// getDefaultFilteringProbability returns the default filtering probability for a field type
// This mirrors MySQL's Item_field::get_cond_filter_default_probability()
func getDefaultFilteringProbability(columnNameL string, tableInfo *db.TableInfo, defaultFilter float64) float64 {
	if tableInfo == nil {
		return defaultFilter
	}

	colStats := tableInfo.GetColumnStats(columnNameL)
	if colStats == nil {
		return defaultFilter
	}

	// Calculate max distinct values based on column type and table rows
	maxDistinct := float64(tableInfo.GetTableRows())

	// Use the actual distinct count if available
	if colStats.DistinctCount > 0 {
		maxDistinct = math.Min(maxDistinct, float64(colStats.DistinctCount))
	}

	// Return max(1/distinct_count, default_filter)
	return math.Max(1.0/maxDistinct, defaultFilter)
}
