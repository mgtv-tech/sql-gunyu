package db

import (
	"fmt"
	"strconv"
	"strings"
)

// MySQL eq_range_index_dive_limit 默认值
// 当 IN 列表或等值条件数量 < 此阈值时，使用 index dive
// 当数量 >= 此阈值时，使用 index statistics 估算
//
// MySQL 版本默认值：
// - MySQL 5.6: 10
// - MySQL 5.7+: 200
// - MySQL 8.0+: 200
const (
	EqRangeIndexDiveLimit56 = 10
	EqRangeIndexDiveLimit   = 200 // MySQL 5.7+ / 8.0+ 默认值
)

// IndexDiveResult 表示 index dive 的结果
type IndexDiveResult struct {
	// EstimatedRows 是估算的匹配行数
	EstimatedRows int64
	// Selectivity 是选择性 (0-1)
	Selectivity float64
	// UsedIndexDive 表示是否使用了 index dive（vs 使用统计信息）
	UsedIndexDive bool
	// SampledMatches 是在样本中找到的匹配数
	SampledMatches int64
	// TotalSampled 是样本中的总行数
	TotalSampled int64
}

// IndexDiveEstimator 使用 PageSamples 模拟 MySQL index dive 算法
//
// MySQL index dive 工作原理：
// 1. 对于等值条件 (col = value)，MySQL 会实际探测 B+tree 索引
// 2. 调用 handler::records_in_range() 来估算范围内的行数
// 3. 这比使用统计信息更准确，但有 I/O 开销
//
// 模拟实现：
// 1. 已收集的 PageSamples 数据（来自 sampleTablePages80WithMethod）
// 2. 在样本中统计匹配特定值的行数
// 3. 外推到全表：matchedCount * totalRows / sampledRows
//
// 参考 MySQL 源码：
// - sql/handler.cc: handler::records_in_range()
// - sql/range_optimizer/range_scan_plan.cc: get_ranges_eclasses()
// - storage/innobase/handler/ha_innodb.cc: records_in_range()
type IndexDiveEstimator struct {
	tableInfo *TableInfo
	// diveLimit 控制何时使用 index dive vs 统计信息
	diveLimit int
	// cache optionally reuses per-request sample match counts across baseline
	// and candidate evaluations.
	cache *SampleMatchCache
}

// IndexDiveLimit returns the eq_range_index_dive_limit that gates index dives
// for tableInfo. A positive TableStats.EqRangeIndexDiveLimit wins. Otherwise
// MySQL 5.6 statistics use 10 and every other version uses 200. Index dives
// apply only when the number of equality ranges is strictly below this limit.
func IndexDiveLimit(tableInfo *TableInfo) int {
	if tableInfo != nil && tableInfo.Stats != nil {
		if tableInfo.Stats.EqRangeIndexDiveLimit > 0 {
			return tableInfo.Stats.EqRangeIndexDiveLimit
		}
		if tableInfo.Stats.MySQLVersion.BeforeMySQL57() {
			return EqRangeIndexDiveLimit56
		}
	}
	return EqRangeIndexDiveLimit
}

// NewIndexDiveEstimator 创建一个新的 IndexDiveEstimator
func NewIndexDiveEstimator(tableInfo *TableInfo) *IndexDiveEstimator {
	return NewIndexDiveEstimatorWithLimitAndCache(tableInfo, IndexDiveLimit(tableInfo), nil)
}

// NewIndexDiveEstimatorWithCache creates an IndexDiveEstimator backed by a
// request-scoped SampleMatchCache.
func NewIndexDiveEstimatorWithCache(tableInfo *TableInfo, cache *SampleMatchCache) *IndexDiveEstimator {
	return NewIndexDiveEstimatorWithLimitAndCache(tableInfo, IndexDiveLimit(tableInfo), cache)
}

// NewIndexDiveEstimatorWithLimit 创建带有自定义阈值的 IndexDiveEstimator
func NewIndexDiveEstimatorWithLimit(tableInfo *TableInfo, limit int) *IndexDiveEstimator {
	return NewIndexDiveEstimatorWithLimitAndCache(tableInfo, limit, nil)
}

// NewIndexDiveEstimatorWithLimitAndCache creates an IndexDiveEstimator with
// both a custom dive limit and an optional request-scoped SampleMatchCache.
func NewIndexDiveEstimatorWithLimitAndCache(tableInfo *TableInfo, limit int, cache *SampleMatchCache) *IndexDiveEstimator {
	return &IndexDiveEstimator{
		tableInfo: tableInfo,
		diveLimit: limit,
		cache:     cache,
	}
}

// EstimateEqualityRows 估算等值条件 (col = value) 的匹配行数
//
// MySQL 行为：
// - 单个等值条件总是使用 index dive（1 < eq_range_index_dive_limit）
// - 通过实际探测索引来获取更准确的估算
//
// 我们的实现：
// - 在 PageSamples 中统计匹配值的行数
// - 外推到全表
func (e *IndexDiveEstimator) EstimateEqualityRows(columnL string, value any) *IndexDiveResult {
	if e.tableInfo == nil || e.tableInfo.Stats == nil {
		return &IndexDiveResult{
			UsedIndexDive: false,
			Selectivity:   0.1, // 默认选择性
		}
	}

	pageSamples := e.tableInfo.GetStats().GetPageSamples()
	if len(pageSamples) == 0 {
		return &IndexDiveResult{
			UsedIndexDive: false,
			Selectivity:   0.1,
		}
	}

	var matchedCount, totalSampled int64
	if e.cache != nil {
		key := sampleMatchKey{
			pop:    e.cache.populationKey(e.tableInfo, pageSamples),
			op:     sampleOpEq,
			column: columnL,
			v1:     makeEqValueKey(value),
		}
		if cached, ok := e.cache.get(key); ok {
			matchedCount, totalSampled = cached.matched, cached.total
		} else {
			target := compileEqTarget(value)
			var rowsVisited int64
			matchedCount, totalSampled, rowsVisited = countSampleMatchesTracked(columnL, pageSamples, target.matches)
			e.cache.recordScan(rowsVisited)
			e.cache.put(key, sampleMatchValue{matched: matchedCount, total: totalSampled})
		}
	} else {
		target := compileEqTarget(value)
		matchedCount, totalSampled = countSampleMatches(columnL, pageSamples, target.matches)
	}

	if totalSampled == 0 {
		return &IndexDiveResult{
			UsedIndexDive: false,
			Selectivity:   0.1,
		}
	}

	// 计算选择性
	selectivity := float64(matchedCount) / float64(totalSampled)

	// 外推到全表
	tableRows := e.tableInfo.GetTableRows()
	estimatedRows := int64(float64(tableRows) * selectivity)
	if estimatedRows < 1 && matchedCount > 0 {
		estimatedRows = 1
	}

	return &IndexDiveResult{
		EstimatedRows:  estimatedRows,
		Selectivity:    selectivity,
		UsedIndexDive:  true,
		SampledMatches: matchedCount,
		TotalSampled:   totalSampled,
	}
}

// EstimateInListRows 估算 IN 条件 (col IN (v1, v2, ...)) 的匹配行数
//
// MySQL 行为：
// - 如果 IN 列表元素数 < eq_range_index_dive_limit，使用 index dive
// - 如果 >= eq_range_index_dive_limit，使用 index statistics
//
// 参考：MySQL 源码 sql/range_optimizer/range_scan_plan.cc
func (e *IndexDiveEstimator) EstimateInListRows(columnL string, values []any) *IndexDiveResult {
	if e.tableInfo == nil || e.tableInfo.Stats == nil {
		return &IndexDiveResult{
			UsedIndexDive: false,
			Selectivity:   float64(len(values)) * 0.1,
		}
	}

	// 检查是否超过阈值
	if len(values) >= e.diveLimit {
		// 超过阈值，不使用 index dive，返回 nil 让调用者使用统计信息
		return &IndexDiveResult{
			UsedIndexDive: false,
		}
	}

	pageSamples := e.tableInfo.Stats.PageSamples
	if len(pageSamples) == 0 {
		return &IndexDiveResult{
			UsedIndexDive: false,
		}
	}

	matcher := compileInMatcher(values)
	var totalMatched, totalSampled int64
	if e.cache != nil {
		key := sampleMatchKey{
			pop:      e.cache.populationKey(e.tableInfo, pageSamples),
			op:       sampleOpIn,
			column:   columnL,
			inDigest: matcher.digest,
		}
		if cached, ok := e.cache.get(key); ok {
			totalMatched, totalSampled = cached.matched, cached.total
		} else {
			var rowsVisited int64
			totalMatched, totalSampled, rowsVisited = countSampleMatchesTracked(columnL, pageSamples, matcher.matches)
			e.cache.recordScan(rowsVisited)
			e.cache.put(key, sampleMatchValue{matched: totalMatched, total: totalSampled})
		}
	} else {
		totalMatched, totalSampled = countSampleMatches(columnL, pageSamples, matcher.matches)
	}

	if totalSampled == 0 {
		return &IndexDiveResult{
			UsedIndexDive: false,
		}
	}

	selectivity := float64(totalMatched) / float64(totalSampled)
	tableRows := e.tableInfo.GetTableRows()
	estimatedRows := int64(float64(tableRows) * selectivity)

	return &IndexDiveResult{
		EstimatedRows:  estimatedRows,
		Selectivity:    selectivity,
		UsedIndexDive:  true,
		SampledMatches: totalMatched,
		TotalSampled:   totalSampled,
	}
}

// EstimateRangeRows 估算范围条件的匹配行数
//
// 支持的条件类型：
// - col > value, col >= value
// - col < value, col <= value
// - col BETWEEN lower AND upper
func (e *IndexDiveEstimator) EstimateRangeRows(columnL string, lower, upper any, includeLower, includeUpper bool) *IndexDiveResult {
	if e.tableInfo == nil || e.tableInfo.Stats == nil {
		return &IndexDiveResult{
			UsedIndexDive: false,
			Selectivity:   0.33, // 默认范围选择性
		}
	}

	pageSamples := e.tableInfo.Stats.PageSamples
	if len(pageSamples) == 0 {
		return &IndexDiveResult{
			UsedIndexDive: false,
			Selectivity:   0.33,
		}
	}

	var matchedCount, totalSampled int64
	scanRange := func() (int64, int64, int64) {
		lo := compileRangeBound(lower)
		hi := compileRangeBound(upper)
		return countSampleMatchesTracked(columnL, pageSamples, func(v any) bool {
			if v == nil {
				return false
			}
			if lo.present {
				cmp := lo.compareSample(v)
				if includeLower {
					if cmp < 0 {
						return false
					}
				} else if cmp <= 0 {
					return false
				}
			}
			if hi.present {
				cmp := hi.compareSample(v)
				if includeUpper {
					if cmp > 0 {
						return false
					}
				} else if cmp >= 0 {
					return false
				}
			}
			return true
		})
	}

	if e.cache != nil {
		var flags uint8
		if includeLower {
			flags |= 1
		}
		if includeUpper {
			flags |= 2
		}
		key := sampleMatchKey{
			pop:    e.cache.populationKey(e.tableInfo, pageSamples),
			op:     sampleOpRange,
			column: columnL,
			v1:     makeRangeValueKey(lower),
			v2:     makeRangeValueKey(upper),
			flags:  flags,
		}
		if cached, ok := e.cache.get(key); ok {
			matchedCount, totalSampled = cached.matched, cached.total
		} else {
			var rowsVisited int64
			matchedCount, totalSampled, rowsVisited = scanRange()
			e.cache.recordScan(rowsVisited)
			e.cache.put(key, sampleMatchValue{matched: matchedCount, total: totalSampled})
		}
	} else {
		matchedCount, totalSampled, _ = scanRange()
	}

	if totalSampled == 0 {
		return &IndexDiveResult{
			UsedIndexDive: false,
			Selectivity:   0.33,
		}
	}

	selectivity := float64(matchedCount) / float64(totalSampled)
	tableRows := e.tableInfo.GetTableRows()
	estimatedRows := int64(float64(tableRows) * selectivity)

	return &IndexDiveResult{
		EstimatedRows:  estimatedRows,
		Selectivity:    selectivity,
		UsedIndexDive:  true,
		SampledMatches: matchedCount,
		TotalSampled:   totalSampled,
	}
}

// ShouldUseIndexDive 判断是否应该使用 index dive
// numConditions 是等值条件的数量（对于 IN 列表，是列表元素数）
func (e *IndexDiveEstimator) ShouldUseIndexDive(numConditions int) bool {
	return numConditions < e.diveLimit && e.hasPageSamples()
}

// hasPageSamples 检查是否有可用的 PageSamples
func (e *IndexDiveEstimator) hasPageSamples() bool {
	return e.tableInfo != nil &&
		e.tableInfo.Stats != nil &&
		len(e.tableInfo.Stats.PageSamples) > 0
}

// sampledColumnValue distinguishes a missing projection from an observed SQL NULL.
func sampledColumnValue(row map[string]any, column string) (any, bool) {
	if v, ok := row[column]; ok {
		return v, true
	}
	for k, v := range row {
		if strings.EqualFold(k, column) {
			return v, true
		}
	}
	return nil, false
}

func countSampleMatches(column string, pages []*PageSample, matches func(any) bool) (matched, total int64) {
	matched, total, _ = countSampleMatchesTracked(column, pages, matches)
	return matched, total
}

func countSampleMatchesTracked(column string, pages []*PageSample, matches func(any) bool) (matched, total, rowsVisited int64) {
	// Remember a case-folded alias key once found so subsequent rows avoid
	// iterating every column in the row map when casing differs from column.
	resolvedKey := ""
	for _, page := range pages {
		if page == nil {
			continue
		}
		for _, row := range page.Rows {
			rowsVisited++
			v, ok := row[column]
			if !ok {
				if resolvedKey != "" {
					v, ok = row[resolvedKey]
				}
				if !ok {
					for k, rv := range row {
						if strings.EqualFold(k, column) {
							resolvedKey = k
							v, ok = rv, true
							break
						}
					}
				}
			}
			if ok {
				total++
				if matches(v) {
					matched++
				}
			}
		}
	}
	return matched, total, rowsVisited
}

// valueInRange 检查值是否在指定范围内
func (e *IndexDiveEstimator) valueInRange(value, lower, upper any, includeLower, includeUpper bool) bool {
	// 下界检查
	if lower != nil {
		cmp := compareAny(value, lower)
		if includeLower {
			if cmp < 0 {
				return false
			}
		} else {
			if cmp <= 0 {
				return false
			}
		}
	}

	// 上界检查
	if upper != nil {
		cmp := compareAny(value, upper)
		if includeUpper {
			if cmp > 0 {
				return false
			}
		} else {
			if cmp >= 0 {
				return false
			}
		}
	}

	return true
}

// valuesEqual 比较两个值是否相等
func ValuesEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}

	// 字符串比较
	aStr, aIsStr := ToStringUnsafe(a)
	bStr, bIsStr := ToStringUnsafe(b)
	if aIsStr && bIsStr {
		return aStr == bStr
	}

	// 数值比较
	aNum, aIsNum := ToNumber(a)
	bNum, bIsNum := ToNumber(b)
	if aIsNum && bIsNum {
		return aNum == bNum
	}

	// 回退到字符串比较
	return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
}

// compareAny 比较两个值
// 返回: -1 if a < b, 0 if a == b, 1 if a > b
func compareAny(a, b any) int {
	if a == nil && b == nil {
		return 0
	}
	if a == nil {
		return -1
	}
	if b == nil {
		return 1
	}

	// 尝试数值比较
	aNum, aIsNum := ToNumber(a)
	bNum, bIsNum := ToNumber(b)
	if aIsNum && bIsNum {
		if aNum < bNum {
			return -1
		}
		if aNum > bNum {
			return 1
		}
		return 0
	}

	// 字符串比较
	aStr := fmt.Sprintf("%v", a)
	bStr := fmt.Sprintf("%v", b)
	if aStr < bStr {
		return -1
	}
	if aStr > bStr {
		return 1
	}
	return 0
}

// toNumber 将值转换为 float64
func ToNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int8:
		return float64(n), true
	case int16:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint:
		return float64(n), true
	case uint8:
		return float64(n), true
	case uint16:
		return float64(n), true
	case uint32:
		return float64(n), true
	case uint64:
		return float64(n), true
	case float32:
		return float64(n), true
	case float64:
		return n, true
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return parsed, err == nil
	case []byte:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(string(n)), 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}
