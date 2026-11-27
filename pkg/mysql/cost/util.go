package cost

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

// 工具函数（列提取、值提取、类型转换、比较）

// extractColumnNameL extracts column name from expression
// return lower case column name
func extractColumnNameL(expr parser.ExprNode) string {
	return parser.ExtractColumnNameL(expr)
}

// extractColumnAndValue extracts column name and comparison value from binary expression
func extractColumnAndValue(expr *parser.BinaryOperationExpr) (columnNameL string, value any, ok bool) {
	return parser.ExtractColumnAndValue(expr)
}

// ==============================================================================
// Value Extraction
// ==============================================================================

// extractValueFromExpr extracts value from expression
func extractValueFromExpr(expr parser.ExprNode) any {
	return parser.ExtractValueFromExpr(expr)
}

// isNullValue checks if an expression is a NULL literal
func isNullValue(expr parser.ExprNode) bool {
	return parser.IsNullValue(expr)
}

// extractAllColumnsWithTable extracts all columns with their base table names
func extractAllColumnsWithTable(expr parser.ExprNode) map[string]*tableColumn {
	cols := make(map[string]*tableColumn)
	extractAllColumnsWithTableInternal(expr, cols)
	return cols
}

func extractAllColumnsWithTableInternal(expr parser.ExprNode, cols map[string]*tableColumn) {
	if expr == nil {
		return
	}

	switch e := expr.(type) {
	case *parser.ColumnNameExpr:
		_, baseTable, baseColumn := e.Name.GetBaseTableInfo()
		if baseColumn.L != "" {
			cols[baseColumn.L] = &tableColumn{
				TableO:  baseTable.O,
				TableL:  baseTable.L,
				ColumnL: baseColumn.L,
				ColumnO: baseColumn.O,
			}
		}

	case *parser.BinaryOperationExpr:
		extractAllColumnsWithTableInternal(e.L, cols)
		extractAllColumnsWithTableInternal(e.R, cols)

	case *parser.UnaryOperationExpr:
		extractAllColumnsWithTableInternal(e.V, cols)

	case *parser.ParenthesesExpr:
		extractAllColumnsWithTableInternal(e.Expr, cols)

	case *parser.PatternInExpr:
		extractAllColumnsWithTableInternal(e.Expr, cols)
		for _, item := range e.List {
			extractAllColumnsWithTableInternal(item, cols)
		}

	case *parser.BetweenExpr:
		extractAllColumnsWithTableInternal(e.Expr, cols)

	case *parser.IsNullExpr:
		extractAllColumnsWithTableInternal(e.Expr, cols)

	case *parser.PatternLikeOrIlikeExpr:
		extractAllColumnsWithTableInternal(e.Expr, cols)
	}
}

// getEqualityValue extracts the value from equality condition (col = value)
// @TODO Considers value is a expression, e.g. : col = 1+2
func getEqualityValue(expr parser.ExprNode, columnL string) (any, bool) {
	if expr == nil {
		return nil, false
	}

	switch e := expr.(type) {
	case *parser.BinaryOperationExpr:
		if e.Op == parser.OpEQ {
			colNameL := extractColumnNameL(e.L)
			if colNameL == columnL {
				return extractValueFromExpr(e.R), true
			}
			colNameL = extractColumnNameL(e.R)
			if colNameL == columnL {
				return extractValueFromExpr(e.L), true
			}
		}
		if e.Op == parser.OpLogicAnd {
			if val, ok := getEqualityValue(e.L, columnL); ok {
				return val, true
			}
			return getEqualityValue(e.R, columnL)
		}

	case *parser.ParenthesesExpr:
		return getEqualityValue(e.Expr, columnL)
	}

	return nil, false
}

// indexMatched represents how an index matches an expression
type indexMatched struct {
	Index              *db.VirtualIndex
	MatchedPrefixLen   int    // Number of consecutive prefix columns matched with equality/IN conditions
	RangeColumn        string // The column name that has range condition (if any)
	TotalUsableColumns int    // Total columns that can be used (prefix + optional range)

	// IN 条件信息（用于模拟 MySQL Index Dive 展开行为）
	InConditionColumns []string // 包含 IN 条件的列（按索引列顺序）
	InConditionRanges  int      // IN 展开后的总范围数（各 IN 值数量的乘积）

	// PrefixTruncatedColumn records a known prefix-indexed column (SUB_PART)
	// where matching stopped because the key segment does not cover the full value.
	PrefixTruncatedColumn string

	// MatchedOtherExprs records OtherConditions expressions (such as IS NULL or <=>)
	// consumed by index matching so residual filtering and ICP do not double-count them.
	MatchedOtherExprs map[parser.ExprNode]bool

	// NullMatchedColumns records matched prefix columns bound to SQL NULL via IS NULL or <=> NULL.
	NullMatchedColumns map[string]bool

	// NullSafeEqValues records matched prefix columns bound to a non-NULL literal via <=>.
	NullSafeEqValues map[string]any
}

func (im *indexMatched) GetmatchedEqualityColumns() []string {
	return im.Index.ColumnsL[:im.MatchedPrefixLen]
}

func (im *indexMatched) GetUsableColumns() []string {
	return im.Index.ColumnsL[:im.TotalUsableColumns]
}

func (im *indexMatched) HashRange() bool {
	return len(im.RangeColumn) > 0
}

// matchCompositeIndex determines how well an expression matches a composite index
//
// For a composite index (a, b, c, d):
// - Expression "a = 1 AND b = 2" matches with prefix length 2
// - Expression "a = 1 AND c = 3" matches with prefix length 1 (b is missing, can't use c)
// - Expression "a = 1 AND b = 2 AND c > 10" matches with prefix length 2 + range on c
//
// MySQL's index usage rules:
// 1. Equality conditions must match consecutive prefix columns
// 2. A range condition can be used on the column immediately after the equality prefix
// 3. Columns after a range condition cannot use the index
//
// 复合索引使用规则：
// 1. 等值条件必须匹配连续的前缀列
// 2. 范围条件可以用在等值前缀之后的下一列
// 3. 范围条件之后的列无法使用索引
func matchCompositeIndex(expr parser.ExprNode, index *db.VirtualIndex, tableInfo *db.TableInfo) *indexMatched {
	if index == nil || len(index.ColumnsL) == 0 {
		return nil
	}

	// Get all equality conditions from the expression
	eqConditions := explain.GetAllEqualityConditions(expr)

	match := &indexMatched{
		Index:            index,
		MatchedPrefixLen: 0,
	}

	// Check consecutive prefix columns for equality conditions
	for i, colL := range index.ColumnsL {
		cond, exists := eqConditions[colL]
		if !exists {
			// No equality condition on this column, check for range condition
			if hasRangeOnColumn(expr, colL) {
				match.RangeColumn = colL
				match.TotalUsableColumns = match.MatchedPrefixLen + 1
			} else {
				match.TotalUsableColumns = match.MatchedPrefixLen
			}
			break
		}

		// Verify table matches (for multi-table queries)
		if index.TableL != "" && cond.RealTableL != "" && cond.RealTableL != index.TableL {
			// Table mismatch, stop here
			match.TotalUsableColumns = match.MatchedPrefixLen
			break
		}

		match.MatchedPrefixLen = i + 1

		// If this is the last column in the index
		if i == len(index.ColumnsL)-1 {
			match.TotalUsableColumns = match.MatchedPrefixLen
		}
	}

	// If we matched all columns with equality, no range column
	if match.TotalUsableColumns == 0 {
		match.TotalUsableColumns = match.MatchedPrefixLen
	}

	return match
}

// fallbackEqualityPrefixNDV estimates an equality prefix when no value-specific
// evidence is available. At a gap followed by a known wider prefix, a shorter
// prefix gives a conservative average fanout. The wider prefix includes key
// parts that the access does not constrain.
func fallbackEqualityPrefixNDV(stats *db.IndexStats, prefix int) int64 {
	if stats == nil || prefix <= 0 {
		return 0
	}
	cards := stats.PrefixCardinalities
	if prefix <= len(cards) {
		if card := cards[prefix-1]; card > 0 {
			return card
		}
		if slices.ContainsFunc(cards[prefix:], func(card int64) bool { return card > 0 }) {
			for pos := prefix - 2; pos >= 0; pos-- {
				if cards[pos] > 0 {
					return cards[pos]
				}
			}
			return 0
		}
	}
	// Full-key estimate or historical fallback for partial statistics.
	return stats.Cardinality
}

// calculateCompositeIndexSelectivity calculates selectivity for composite index usage
//
// For a composite index (a, b, c) with prefix cardinalities:
// - PrefixCardinalities[0] = cardinality of (a)
// - PrefixCardinalities[1] = cardinality of (a, b)
// - PrefixCardinalities[2] = cardinality of (a, b, c)
//
// If we match n prefix columns with equality, selectivity = 1 / PrefixCardinalities[n-1]
// If there's also a range condition on the next column, we multiply by range selectivity
//
// 如果匹配了 n 个前缀列的等值条件，选择性 = 1 / PrefixCardinalities[n-1]
// 如果下一列还有范围条件，再乘以范围条件的选择性
func calculateCompositeIndexSelectivity(match *indexMatched, expr parser.ExprNode, tableInfo *db.TableInfo) float64 {
	if match == nil || match.MatchedPrefixLen == 0 {
		return 1.0
	}

	idx := match.Index
	stats := idx.Statistics
	if stats == nil {
		return 1.0
	}

	card := fallbackEqualityPrefixNDV(stats, match.MatchedPrefixLen)
	if card <= 0 {
		return COND_FILTER_EQUALITY
	}
	selectivity := 1.0 / float64(card)

	// If there's a range condition on the next column, multiply by range selectivity
	if match.HashRange() {
		rangeSel := estimateRangeSelectivityForColumn(expr, match.RangeColumn, tableInfo)
		selectivity *= rangeSel
	}

	if selectivity > 1.0 {
		selectivity = 1.0
	}

	return selectivity
}

// estimateRangeSelectivityForColumn estimates range selectivity for a specific column
func estimateRangeSelectivityForColumn(expr parser.ExprNode, columnL string, tableInfo *db.TableInfo) float64 {
	lower, upper, _, _ := getRangeBounds(expr, columnL)

	// Try histogram first
	if selectivity := getHistogramRangeSelectivity(columnL, lower, upper, true, true, tableInfo); selectivity >= 0 {
		return selectivity
	}

	// Try min/max estimation
	colStats := tableInfo.GetColumnStats(columnL)
	if colStats != nil && colStats.MinValue != nil && colStats.MaxValue != nil {
		if selectivity := estimateRangeWithMinMax(lower, upper, colStats.MinValue, colStats.MaxValue); selectivity >= 0 {
			return selectivity
		}
	}

	// Default range selectivity
	if lower != nil && upper != nil {
		return COND_FILTER_BETWEEN
	}
	return COND_FILTER_INEQUALITY
}

// getInListValues extracts values from IN expression
func getInListValues(expr parser.ExprNode, columnL string) []any {
	if expr == nil {
		return nil
	}

	switch e := expr.(type) {
	case *parser.PatternInExpr:
		if extractColumnNameL(e.Expr) == columnL && !e.Not {
			return inLiteralValues(e.List)
		}

	case *parser.ParenthesesExpr:
		return getInListValues(e.Expr, columnL)

	case *parser.BinaryOperationExpr:
		//       AND
		//      /   \
		//    AND    c = 5
		//   /   \
		// a=1   b IN (1,2,3)
		if e.Op == parser.OpLogicAnd {
			if vals := getInListValues(e.L, columnL); len(vals) > 0 {
				return vals
			}
			return getInListValues(e.R, columnL)
		}
	}

	return nil
}

// inLiteralValues extracts non-NULL literals. The cost model assumes unique IN values.
func inLiteralValues(list []parser.ExprNode) []any {
	values := make([]any, 0, len(list))
	for _, item := range list {
		value := extractValueFromExpr(item)
		if value != nil {
			values = append(values, value)
		}
	}
	return values
}

// getRangeBounds extracts range bounds from expression
// returns lower and upper bounds, and whether they are inclusive
func getRangeBounds(expr parser.ExprNode, columnL string) (any, any, bool, bool) {
	if expr == nil {
		return nil, nil, false, false
	}

	switch e := expr.(type) {
	case *parser.BinaryOperationExpr:
		colName := extractColumnNameL(e.L)
		if colName == columnL {
			val := extractValueFromExpr(e.R)
			switch e.Op {
			case parser.OpGT:
				return val, nil, false, false
			case parser.OpGE:
				return val, nil, true, false
			case parser.OpLT:
				return nil, val, false, false
			case parser.OpLE:
				return nil, val, false, true
			}
		}

		colName = extractColumnNameL(e.R)
		if colName == columnL {
			val := extractValueFromExpr(e.L)
			switch e.Op {
			case parser.OpGT:
				return nil, val, false, false
			case parser.OpGE:
				return nil, val, false, true
			case parser.OpLT:
				return val, nil, false, false
			case parser.OpLE:
				return val, nil, true, false
			}
		}

		if e.Op == parser.OpLogicAnd {
			l1, u1, il1, iu1 := getRangeBounds(e.L, columnL)
			l2, u2, il2, iu2 := getRangeBounds(e.R, columnL)

			lower, includeLower := l1, il1
			if l2 != nil {
				if lower == nil || compareValues(l2, lower) > 0 {
					lower, includeLower = l2, il2
				} else if compareValues(l2, lower) == 0 {
					includeLower = il1 && il2
				}
			}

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

	case *parser.BetweenExpr:
		if extractColumnNameL(e.Expr) == columnL && !e.Not {
			return extractValueFromExpr(e.Left), extractValueFromExpr(e.Right), true, true
		}

	case *parser.ParenthesesExpr:
		return getRangeBounds(e.Expr, columnL)
	}

	return nil, nil, false, false
}

// hasRangeOnColumn checks if expression contains range condition on the specified column
func hasRangeOnColumn(expr parser.ExprNode, columnL string) bool {
	if expr == nil {
		return false
	}

	switch e := expr.(type) {
	case *parser.BinaryOperationExpr:
		if e.Op == parser.OpLT || e.Op == parser.OpLE || e.Op == parser.OpGT || e.Op == parser.OpGE {
			if extractColumnNameL(e.L) == columnL || extractColumnNameL(e.R) == columnL {
				return true
			}
		}
		if e.Op == parser.OpLogicAnd {
			return hasRangeOnColumn(e.L, columnL) || hasRangeOnColumn(e.R, columnL)
		}

	case *parser.BetweenExpr:
		if extractColumnNameL(e.Expr) == columnL {
			return true
		}

	case *parser.ParenthesesExpr:
		return hasRangeOnColumn(e.Expr, columnL)
	}

	return false
}

// extractLikePrefix extracts the prefix from a LIKE pattern (before % or _)
func extractLikePrefix(pattern string, escape byte) string {
	var prefix strings.Builder
	for i := 0; i < len(pattern); i++ {
		if pattern[i] == '%' || pattern[i] == '_' {
			break
		}
		// 处理转义字符
		if pattern[i] == escape && i+1 < len(pattern) {
			prefix.Write([]byte{pattern[i+1]})
			i++
		} else {
			prefix.Write([]byte{pattern[i]})
		}
	}
	return prefix.String()
}

// likePrefixToUpperBound converts a LIKE prefix to the upper bound for range scan
//
// MySQL 将 LIKE 'abc%' 转换为范围查询：col >= 'abc' AND col < 'abd'
// 这个函数计算上界（'abd'），即前缀的 "下一个字符串"
//
// 算法：将前缀最后一个字符的 byte 值 +1
// 例如：'abc' -> 'abd', 'test' -> 'tesu', 'z' -> '{'
//
// 特殊情况：
//   - 如果最后一个字符是 0xFF，则无法生成有效上界，返回 nil 表示无上界
//   - 空字符串返回 nil
//
// 参考：MySQL 源码 sql/range_optimizer/range_scan_plan.cc make_max_key()
func likePrefixToUpperBound(prefix string) any {
	if len(prefix) == 0 {
		return nil
	}

	// 将字符串转换为字节数组以便修改
	bytes := []byte(prefix)
	lastIdx := len(bytes) - 1

	// 如果最后一个字节是 0xFF，无法简单地 +1 生成上界
	// 需要向前找一个可以 +1 的字节
	for lastIdx >= 0 && bytes[lastIdx] == 0xFF {
		lastIdx--
	}

	// 所有字节都是 0xFF，无法生成上界
	if lastIdx < 0 {
		return nil
	}

	// 将该字节 +1，并截断后面的部分
	result := make([]byte, lastIdx+1)
	copy(result, bytes[:lastIdx+1])
	result[lastIdx]++

	return string(result)
}

// ==============================================================================
// Type Conversion
// ==============================================================================

// toFloat64 converts various numeric types to float64
// For string values, it tries to parse as a number first.
// If parsing fails, it uses a normalized representation based on the string's
// lexicographic order to enable approximate range comparisons.
func toFloat64(val any) float64 {
	switch v := val.(type) {
	case int:
		return float64(v)
	case int8:
		return float64(v)
	case int16:
		return float64(v)
	case int32:
		return float64(v)
	case int64:
		return float64(v)
	case uint:
		return float64(v)
	case uint8:
		return float64(v)
	case uint16:
		return float64(v)
	case uint32:
		return float64(v)
	case uint64:
		return float64(v)
	case float32:
		return float64(v)
	case float64:
		return v
	case string:
		// Try to parse as a number first
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return f
		}
		// For non-numeric strings, compute a normalized value based on
		// the first few characters for approximate range comparison.
		// This allows rough selectivity estimation for string columns.
		return stringToFloat64(v)
	case []byte:
		// Handle []byte the same as string
		s := util.BytesToString(v)
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f
		}
		return stringToFloat64(s)
	default:
		return 0.0
	}
}

// toFloat64WithType converts a value to float64 and indicates if it was originally numeric.
// Returns (isNumeric, float64Value) where isNumeric is true for numeric types
// or strings that can be parsed as numbers.
func toFloat64WithType(val any) (isNumeric bool, result float64) {
	switch v := val.(type) {
	case time.Time:
		return true, costTimeSeconds(v)
	case *time.Time:
		if v != nil {
			return true, costTimeSeconds(*v)
		}
		return false, 0
	case int:
		return true, float64(v)
	case int8:
		return true, float64(v)
	case int16:
		return true, float64(v)
	case int32:
		return true, float64(v)
	case int64:
		return true, float64(v)
	case uint:
		return true, float64(v)
	case uint8:
		return true, float64(v)
	case uint16:
		return true, float64(v)
	case uint32:
		return true, float64(v)
	case uint64:
		return true, float64(v)
	case float32:
		return true, float64(v)
	case float64:
		return true, v
	case string:
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return true, f
		}
		if parsed, ok := parseCostTime(v); ok {
			return true, costTimeSeconds(parsed)
		}
		return false, stringToFloat64(v)
	case []byte:
		s := util.BytesToString(v)
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return true, f
		}
		if parsed, ok := parseCostTime(s); ok {
			return true, costTimeSeconds(parsed)
		}
		return false, stringToFloat64(s)
	default:
		return false, 0.0
	}
}

// tryToFloat64 converts a value to float64 if possible
func tryToFloat64(v any) (float64, bool) {
	if v == nil {
		return 0, false
	}

	switch val := v.(type) {
	case time.Time:
		return costTimeSeconds(val), true
	case *time.Time:
		if val != nil {
			return costTimeSeconds(*val), true
		}
		return 0, false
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
	case string:
		if parsed, ok := parseCostTime(val); ok {
			return costTimeSeconds(parsed), true
		}
		if parsed, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err == nil {
			return parsed, true
		}
	case []byte:
		text := util.BytesToString(val)
		if parsed, ok := parseCostTime(text); ok {
			return costTimeSeconds(parsed), true
		}
		if parsed, err := strconv.ParseFloat(strings.TrimSpace(text), 64); err == nil {
			return parsed, true
		}
	}

	return 0, false
}

func costTimeSeconds(t time.Time) float64 {
	// Project temporal values onto a timezone-independent wall-clock axis so
	// bare SQL DATE/DATETIME literals and offset-tagged snapshot bounds
	// interpolate identically regardless of the host timezone.
	wall := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
	return float64(wall.UnixNano()) / float64(time.Second)
}

func parseCostTime(value string) (time.Time, bool) {
	value = strings.TrimSpace(value)
	for _, layout := range []string{
		"2006-01-02 15:04:05.999999",
		"2006-01-02 15:04:05",
		time.RFC3339Nano,
		"2006-01-02",
	} {
		if parsed, err := time.ParseInLocation(layout, value, time.UTC); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

// stringToFloat64 converts a string to a float64 value for comparison purposes.
// It uses the first few bytes of the string to compute a normalized value
// that preserves lexicographic ordering.
func stringToFloat64(s string) float64 {
	if len(s) == 0 {
		return 0.0
	}

	// Use first 8 bytes to compute a normalized value
	// This preserves lexicographic ordering for comparison purposes
	var result float64
	multiplier := 1.0
	for i := 0; i < len(s) && i < 8; i++ {
		multiplier /= 256.0
		result += float64(s[i]) * multiplier
	}
	return result
}

// stringToComparableValue converts a string to a comparable float64 value
//
// 将字符串转换为可比较的数值，用于估算字符串范围的选择性
// 使用前几个字符的 byte 值加权求和
//
// 将字符串视为 256 进制数的标准方法：value = s[0] × 256⁷ + s[1] × 256⁶ + ... + s[7] × 256⁰
// 潜在问题：截断 - 只取前 8 字符，前缀相同的长字符串会被视为相等。
func stringToComparableValue(s string) uint64 {
	var value uint64
	maxChars := 8
	if len(s) < maxChars {
		maxChars = len(s)
	}

	for i := 0; i < maxChars; i++ {
		// 将字符左移到对应的字节位置
		// 第 0 个字符移到最高位 (56位)，第 7 个字符在 0 位
		value |= uint64(s[i]) << (8 * (7 - i))
	}
	return value
}

// ==============================================================================
// Comparison Functions
// ==============================================================================

// compareValues compares two values
// Returns -1 if a < b, 0 if a == b, 1 if a > b
func compareValues(a, b any) int {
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

// valueInRange checks if a value is within a range [lower, upper]
func valueInRange(value, lower, upper any) bool {
	val := toFloat64(value)
	lowerVal := toFloat64(lower)
	upperVal := toFloat64(upper)

	return val >= lowerVal && val <= upperVal
}

// ==============================================================================
// Index Conversion
// ==============================================================================

// indexStatsToVirtualIndex converts IndexStats to VirtualIndex for cost calculation
func indexStatsToVirtualIndex(tableO string, idx *db.IndexStats) *db.VirtualIndex {
	if idx == nil {
		return nil
	}

	columnO := make([]string, len(idx.Columns))
	for i, col := range idx.Columns {
		columnO[i] = col.Name
	}

	return db.NewVirtualIndex(tableO, idx.Name, columnO, idx)
}
