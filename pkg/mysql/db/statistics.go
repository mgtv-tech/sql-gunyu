package db

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"strings"
	"unsafe"

	"gorm.io/gorm"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	"git.imgo.tv/ft/sql-gunyu/pkg/util"
)

// CollectTableStatsWithVersion collects statistics with specific MySQL version algorithm
// Uses Random sampling method by default (MySQL's approach)
func CollectTableInfoWithVersion(ctx context.Context, db *gorm.DB, database, table string, version util.MySQLVersion) (*TableInfo, error) {
	return CollectTableInfoWithOptions(ctx, db, database, table, version, SamplingMethodRandom)
}

// CollectTableStatsWithOptions collects statistics with full control over sampling
func CollectTableInfoWithOptions(ctx context.Context, db *gorm.DB, database, table string, version util.MySQLVersion, samplingMethod SamplingMethod) (*TableInfo, error) {
	return CollectTableInfoWithHistogramConfig(ctx, db, database, table, version, samplingMethod, nil)
}

// CollectTableStatsWithHistogramConfig collects statistics with custom histogram configuration
func CollectTableInfoWithHistogramConfig(ctx context.Context, db *gorm.DB, database, table string, version util.MySQLVersion, samplingMethod SamplingMethod, histogramConfig *HistogramConfig) (*TableInfo, error) {
	// Get table metadata
	tableMeta, err := GetTableMeta(ctx, db, database, table)
	if err != nil {
		return nil, fmt.Errorf("failed to get table metadata: %w", err)
	}
	indexMetaMap := tableMeta.Indexes
	indexMeta := indexMetaMap.Values()
	pageConfig, err := GetPageConfig(ctx, db, database, table, tableMeta.Rows)
	if err != nil {
		return nil, fmt.Errorf("failed to get page config: %w", err)
	}

	// Select best sampling index
	samplingIndex := selectBestIndex(tableMeta, indexMeta)
	if samplingIndex == nil {
		return nil, fmt.Errorf("no suitable index found for sampling")
	}

	// Estimate total pages using dynamic calculation
	var totalPages int64
	if pageConfig != nil && pageConfig.RowsPerPage > 0 {
		totalPages = pageConfig.EstimatedPages
	} else {
		// Fallback to default if PageConfig is not available
		totalPages = (tableMeta.Rows + DefaultRowsPerPage - 1) / DefaultRowsPerPage
	}

	var pageSamples []*PageSample
	var columnStats []*ColumnStats
	var histograms map[string]*Histogram

	// Use different sampling and calculation algorithms based on version
	if version.GEV8() {
		// MySQL 8.0+ sampling
		pageSamples, err = sampleTablePages80WithMethod(db, tableMeta, samplingIndex, samplingMethod)
		if err != nil {
			return nil, fmt.Errorf("failed to sample table pages (8.0): %w", err)
		}

		// Get histogram configuration
		// Use provided config, or read from database, or use defaults
		if histogramConfig == nil {
			histogramConfig = NewHistogramConfigFromDB(db, database, table)
		}

		// Calculate statistics with histogram support
		rowsPerPage := int64(DefaultRowsPerPage)
		if pageConfig != nil && pageConfig.RowsPerPage > 0 {
			rowsPerPage = pageConfig.RowsPerPage
		}
		columnStats, histograms = CalculateColumnStatsWithHistogram(
			pageSamples, tableMeta.Columns, totalPages, int64(len(pageSamples)), rowsPerPage, histogramConfig)

	} else {
		// MySQL 5.7 sampling
		pageSamples, err = sampleTablePagesWithMethod(db, tableMeta, samplingIndex, samplingMethod)
		if err != nil {
			return nil, fmt.Errorf("failed to sample table pages (5.7): %w", err)
		}

		// Calculate statistics without histogram
		rowsPerPage := int64(DefaultRowsPerPage)
		if pageConfig != nil && pageConfig.RowsPerPage > 0 {
			rowsPerPage = pageConfig.RowsPerPage
		}
		columnStats = calculateColumnStatsFromPages(
			pageSamples, tableMeta.Columns, totalPages, int64(len(pageSamples)), rowsPerPage)
		histograms = nil
	}

	// Get dynamic rows per page
	rowsPerPage := int64(DefaultRowsPerPage)
	if pageConfig != nil && pageConfig.RowsPerPage > 0 {
		rowsPerPage = pageConfig.RowsPerPage
	}

	// Get InnoDB buffer pool size for memory estimation
	bufferPoolSize := getBufferPoolSize(ctx, db)

	// Build result
	stats := &TableStats{
		Database:     database,
		Table:        table,
		TotalRows:    tableMeta.Rows,
		TotalPages:   totalPages,
		RowsPerPage:  rowsPerPage,
		SampledPages: len(pageSamples),
		//SamplingMethod: describeSamplingMethod(samplingIndex, version, samplingMethod),
		MySQLVersion:   version,
		BufferPoolSize: bufferPoolSize,
		Columns:        columnStats,
		columnsMap:     collections.NewMap[string, *ColumnStats](),
		Histograms:     histograms,
		PageSamples:    pageSamples, // Save raw samples for composite index cardinality calculation
	}
	for _, col := range columnStats {
		stats.columnsMap.Set(strings.ToLower(col.Name), col)
	}

	// Convert metadata indexes to IndexStats
	stats.Indexes = convertToIndexStats(indexMeta, stats)

	tableInfo := &TableInfo{
		Meta:               tableMeta,
		Stats:              stats,
		PageConfig:         pageConfig,
		Columns:            make([]*TableColumnInfo, 0),
		Indexes:            make([]*TableIndexInfo, 0),
		ColIndexes:         make(map[string][]*TableIndexInfo),
		CompositeIndexCols: make(map[string][]*TableIndexInfo),
	}

	// TableColumnInfo
	for _, col := range columnStats {
		colMeta := tableMeta.GetColumn(strings.ToLower(col.Name))
		tableInfo.Columns = append(tableInfo.Columns, &TableColumnInfo{
			Meta:  colMeta,
			Stats: col,
		})
	}

	// TableIndexInfo
	for _, index := range stats.Indexes {
		meta := indexMetaMap.Get(index.Name)
		tableInfo.Indexes = append(tableInfo.Indexes, &TableIndexInfo{
			Meta:  meta,
			Stats: index,
		})
	}
	for _, index := range tableInfo.Indexes {
		for _, col := range index.Meta.Columns {
			tableInfo.ColIndexes[col.ColumnNameL] = append(tableInfo.ColIndexes[col.ColumnNameL], index)
			if len(index.Meta.Columns) > 1 {
				tableInfo.CompositeIndexCols[col.ColumnNameL] = append(tableInfo.CompositeIndexCols[col.ColumnNameL], index)
			}
		}
	}

	return tableInfo, nil
}

// CollectTableStatsWithHistogramConfig collects statistics with custom histogram configuration
// If histogramConfig is nil, it will be read from database or use defaults
func CollectTableInfoWithoutStats(ctx context.Context, db *gorm.DB, database, table string) (*TableInfo, error) {
	// Get table metadata
	tableMeta, err := GetTableMeta(ctx, db, database, table)
	if err != nil {
		return nil, fmt.Errorf("failed to get table metadata: %w", err)
	}
	indexMeta, err := GetIndexMeta(ctx, db, database, table)
	if err != nil {
		return nil, fmt.Errorf("failed to get index metadata: %w", err)
	}

	tableInfo := &TableInfo{
		Meta:               tableMeta,
		Columns:            make([]*TableColumnInfo, 0),
		Indexes:            make([]*TableIndexInfo, 0),
		ColIndexes:         make(map[string][]*TableIndexInfo),
		CompositeIndexCols: make(map[string][]*TableIndexInfo),
	}

	// TableColumnInfo
	for _, col := range tableMeta.Columns {
		tableInfo.Columns = append(tableInfo.Columns, &TableColumnInfo{
			Meta: col,
		})
	}

	indexMeta.Each(func(key string, value *TableIndexMeta) {
		tableInfo.Indexes = append(tableInfo.Indexes, &TableIndexInfo{
			Meta: value,
		})
	})

	for _, index := range tableInfo.Indexes {
		for _, col := range index.Meta.Columns {
			tableInfo.ColIndexes[col.ColumnNameL] = append(tableInfo.ColIndexes[col.ColumnNameL], index)
			if len(index.Meta.Columns) > 1 {
				tableInfo.CompositeIndexCols[col.ColumnNameL] = append(tableInfo.CompositeIndexCols[col.ColumnNameL], index)
			}
		}
	}

	return tableInfo, nil
}

func CollectTableStatsByTableMetaWithHistogramConfig(ctx context.Context, db *gorm.DB, meta *TableInfo, version util.MySQLVersion, samplingMethod SamplingMethod, histogramConfig *HistogramConfig) (*TableInfo, error) {

	tableMeta := meta.Meta
	pageConfig := meta.PageConfig
	indexMeta := []*TableIndexMeta{}
	indexMetaMap := *collections.NewMap[string, *TableIndexMeta]()
	for _, idx := range meta.Indexes {
		indexMeta = append(indexMeta, idx.Meta)
		indexMetaMap.Set(idx.Meta.Name, idx.Meta)
	}

	// Select best sampling index
	samplingIndex := selectBestIndex(tableMeta, indexMeta)
	if samplingIndex == nil {
		return nil, fmt.Errorf("no suitable index found for sampling")
	}

	// Estimate total pages using dynamic calculation
	var totalPages int64
	if pageConfig != nil && pageConfig.RowsPerPage > 0 {
		totalPages = pageConfig.EstimatedPages
	} else {
		// Fallback to default if PageConfig is not available
		totalPages = (tableMeta.Rows + DefaultRowsPerPage - 1) / DefaultRowsPerPage
	}

	var pageSamples []*PageSample
	var columnStats []*ColumnStats
	var histograms map[string]*Histogram

	// Use different sampling and calculation algorithms based on version
	if version.GEV8() {
		// MySQL 8.0+ sampling
		pageSamples, err := sampleTablePages80WithMethod(db, tableMeta, samplingIndex, samplingMethod)
		if err != nil {
			return nil, fmt.Errorf("failed to sample table pages (8.0): %w", err)
		}

		// Get histogram configuration
		// Use provided config, or read from database, or use defaults
		if histogramConfig == nil {
			histogramConfig = NewHistogramConfigFromDB(db, meta.Meta.Schema, meta.Meta.Name)
		}

		// Calculate statistics with histogram support
		rowsPerPage := int64(DefaultRowsPerPage)
		if pageConfig != nil && pageConfig.RowsPerPage > 0 {
			rowsPerPage = pageConfig.RowsPerPage
		}
		columnStats, histograms = CalculateColumnStatsWithHistogram(
			pageSamples, tableMeta.Columns, totalPages, int64(len(pageSamples)), rowsPerPage, histogramConfig)

	} else {
		// MySQL 5.7 sampling
		pageSamples, err := sampleTablePagesWithMethod(db, tableMeta, samplingIndex, samplingMethod)
		if err != nil {
			return nil, fmt.Errorf("failed to sample table pages (5.7): %w", err)
		}

		// Calculate statistics without histogram
		rowsPerPage := int64(DefaultRowsPerPage)
		if pageConfig != nil && pageConfig.RowsPerPage > 0 {
			rowsPerPage = pageConfig.RowsPerPage
		}
		columnStats = calculateColumnStatsFromPages(
			pageSamples, tableMeta.Columns, totalPages, int64(len(pageSamples)), rowsPerPage)
		histograms = nil
	}

	// Get dynamic rows per page
	rowsPerPage := int64(DefaultRowsPerPage)
	if pageConfig != nil && pageConfig.RowsPerPage > 0 {
		rowsPerPage = pageConfig.RowsPerPage
	}
	stats := &TableStats{
		Database:     meta.Meta.Schema,
		Table:        meta.Meta.Name,
		TotalRows:    tableMeta.Rows,
		TotalPages:   totalPages,
		RowsPerPage:  rowsPerPage,
		SampledPages: len(pageSamples),
		//SamplingMethod: describeSamplingMethod(samplingIndex, version, samplingMethod),
		MySQLVersion: version,
		Columns:      columnStats,
		columnsMap:   collections.NewMap[string, *ColumnStats](),
		Histograms:   histograms,
		PageSamples:  pageSamples, // Save raw samples for composite index cardinality calculation
	}

	// Convert metadata indexes to IndexStats
	stats.Indexes = convertToIndexStats(indexMeta, stats)

	// Build result

	for _, col := range columnStats {
		stats.columnsMap.Set(strings.ToLower(col.Name), col)
	}

	tableInfo := &TableInfo{
		Meta:               tableMeta,
		Stats:              stats,
		PageConfig:         pageConfig,
		Columns:            make([]*TableColumnInfo, 0),
		Indexes:            make([]*TableIndexInfo, 0),
		ColIndexes:         make(map[string][]*TableIndexInfo),
		CompositeIndexCols: make(map[string][]*TableIndexInfo),
	}

	// TableColumnInfo
	for _, col := range columnStats {
		colMeta := tableMeta.GetColumn(strings.ToLower(col.Name))
		tableInfo.Columns = append(tableInfo.Columns, &TableColumnInfo{
			Meta:  colMeta,
			Stats: col,
		})
	}

	// TableIndexInfo
	for _, index := range stats.Indexes {
		meta := indexMetaMap.Get(index.Name)
		tableInfo.Indexes = append(tableInfo.Indexes, &TableIndexInfo{
			Meta:  meta,
			Stats: index,
		})
	}

	for _, index := range tableInfo.Indexes {
		for _, col := range index.Meta.Columns {
			tableInfo.ColIndexes[col.ColumnNameL] = append(tableInfo.ColIndexes[col.ColumnNameL], index)
			if len(index.Meta.Columns) > 1 {
				tableInfo.CompositeIndexCols[col.ColumnNameL] = append(tableInfo.CompositeIndexCols[col.ColumnNameL], index)
			}
		}
	}

	return tableInfo, nil
}

// calculateColumnStatsFromPages computes statistics by simulating MySQL's algorithm:
// For each column, cardinality = avg_distinct_per_page * total_pages
// This matches the formula: V * (P1 + P2 + ... + PN) / N
// where V = total_pages, Pi = distinct values in page i, N = sampled pages
func calculateColumnStatsFromPages(pageSamples []*PageSample, columns []*TableColumnMeta, totalPages, sampledPages, rowsPerPage int64) []*ColumnStats {
	stats := make([]*ColumnStats, 0, len(columns))

	for _, col := range columns {
		colStats := &ColumnStats{
			Name:     col.Name,
			DataType: col.DataType,
		}

		// Track per-page distinct counts
		pageDistinctCounts := make([]int, 0, len(pageSamples))
		totalNulls := 0
		globalDistinct := make(map[string]bool) // For min/max tracking
		var minVal, maxVal any

		// Process each page sample
		for _, page := range pageSamples {
			pageDistinct := make(map[string]bool)
			pageNulls := 0

			for _, row := range page.Rows {
				val, exists := row[col.Name]
				if !exists || val == nil {
					pageNulls++
					continue
				}

				// Track distinct values in this page
				valStr := fmt.Sprintf("%v", val)
				pageDistinct[valStr] = true
				globalDistinct[valStr] = true

				// Track min/max
				if minVal == nil {
					minVal = val
					maxVal = val
				} else {
					if compareValues(val, minVal) < 0 {
						minVal = val
					}
					if compareValues(val, maxVal) > 0 {
						maxVal = val
					}
				}
			}

			pageDistinctCounts = append(pageDistinctCounts, len(pageDistinct))
			totalNulls += pageNulls
		}

		// MySQL's cardinality estimation formula:
		// cardinality = (sum of distinct values in each page / number of pages) * total pages
		sumDistinct := 0
		for _, count := range pageDistinctCounts {
			sumDistinct += count
		}

		// Estimate total distinct count
		if sampledPages > 0 {
			avgDistinctPerPage := float64(sumDistinct) / float64(sampledPages)
			estimatedDistinct := avgDistinctPerPage * float64(totalPages)
			colStats.DistinctCount = int64(math.Round(estimatedDistinct))

			// Cap at reasonable bounds
			if colStats.DistinctCount < int64(len(globalDistinct)) {
				colStats.DistinctCount = int64(len(globalDistinct))
			}
			if int64(colStats.DistinctCount) > totalPages*rowsPerPage {
				colStats.DistinctCount = (totalPages * rowsPerPage)
			}
		} else {
			colStats.DistinctCount = int64(len(globalDistinct))
		}

		// Calculate null count proportion
		totalSampledRows := 0
		for _, page := range pageSamples {
			totalSampledRows += len(page.Rows)
		}
		if totalSampledRows > 0 {
			nullRatio := float64(totalNulls) / float64(totalSampledRows)
			colStats.NullCount = int(math.Round(nullRatio * float64(totalPages*rowsPerPage)))
		}

		// Set min/max values
		colStats.MinValue = minVal
		colStats.MaxValue = maxVal

		// Calculate average length for string/binary types
		if col.GetType() == ColumnDataTypeString {
			totalLength := 0
			valueCount := 0

			for _, page := range pageSamples {
				for _, row := range page.Rows {
					val, exists := row[col.Name]
					if !exists || val == nil {
						continue
					}

					if str, ok := val.(string); ok {
						totalLength += len(str)
						valueCount++
					} else if bytes, ok := val.([]byte); ok {
						totalLength += len(bytes)
						valueCount++
					}
				}
			}

			if valueCount > 0 {
				colStats.AvgLength = float64(totalLength) / float64(valueCount)
			}
		}

		stats = append(stats, colStats)
	}

	return stats
}

func compareValues(a, b any) int {
	// Try numeric comparison first
	aNum, aIsNum := toFloat(a)
	bNum, bIsNum := toFloat(b)

	// If both numeric
	if aIsNum && bIsNum {
		if aNum < bNum {
			return -1
		}
		if aNum > bNum {
			return 1
		}
		return 0
	}

	// Fallback to string compare
	aStr := ToStringForceUnsafe(a)
	bStr := ToStringForceUnsafe(b)

	if aStr < bStr {
		return -1
	}
	if aStr > bStr {
		return 1
	}
	return 0
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case int, int8, int16, int32, int64:
		return float64(reflect.ValueOf(n).Int()), true
	case uint, uint8, uint16, uint32, uint64:
		return float64(reflect.ValueOf(n).Uint()), true
	case float32:
		return float64(n), true
	case float64:
		return n, true
	default:
		return 0, false
	}
}

// toString2 将值转换为字符串
func ToStringUnsafe(v any) (string, bool) {
	switch s := v.(type) {
	case string:
		return s, true
	case []byte:
		return unsafeBytesToString(s), true
	default:
		return "", false
	}
}

func ToStringForceUnsafe(v any) string {
	switch s := v.(type) {
	case string:
		return s
	case []byte:
		return unsafeBytesToString(s)
	default:
		return fmt.Sprint(v) // fmt.Sprint 比 Sprintf(%v) 更快
	}
}

func unsafeBytesToString(b []byte) string {
	return *(*string)(unsafe.Pointer(&b))
}

// describeSamplingMethod returns a human-readable description of the sampling method
func describeSamplingMethod(samplingIndex *SamplingIndex, version util.MySQLVersion, samplingMethod SamplingMethod) string {
	if samplingIndex == nil {
		return "No index (full table scan)"
	}

	var method string

	// Describe sampling algorithm
	switch samplingMethod {
	case SamplingMethodRandom:
		if version.GEV8() {
			method = "Random sampling (MySQL 8.0 Random Dive, 100 samples × 1000 rows)"
		} else {
			method = "Random sampling (MySQL 5.7 Random Dive, 20 samples × 1000 rows)"
		}
	case SamplingMethodSystematic:
		if version.GEV8() {
			method = "Systematic sampling (fixed intervals, 100 samples × 1000 rows)"
		} else {
			method = "Systematic sampling (fixed intervals, 20 samples × 1000 rows)"
		}
	default:
		method = fmt.Sprintf("Unknown sampling method: %s", samplingMethod)
	}

	// Add index type info
	if samplingIndex.LeadingColType() == ColumnDataTypeInt {
		method += " using integer range queries"
	} else {
		method += " using offset-based sampling"
	}

	// Add index name
	if samplingIndex.Name != "NO_INDEX" {
		if samplingIndex.IsComposite {
			method += fmt.Sprintf(" on composite index '%s'", samplingIndex.Name)
		} else {
			method += fmt.Sprintf(" on index '%s'", samplingIndex.Name)
		}
	}

	return method
}

// convertToIndexStats converts metadata IndexColInfo to IndexStats
func convertToIndexStats(metadataIndexes []*TableIndexMeta, tableStats *TableStats) []*IndexStats {
	indexes := make([]*IndexStats, 0, len(metadataIndexes))

	for _, indexCols := range metadataIndexes {
		if len(indexCols.Columns) == 0 {
			continue
		}

		columns := make([]string, len(indexCols.Columns))
		for i, col := range indexCols.Columns {
			columns[i] = col.ColumnName
		}

		indexStats := calculateIndexStatistics(indexCols.Name, columns, tableStats, indexCols.Columns[0].IsUnique)
		indexes = append(indexes, &indexStats)
	}
	return indexes
}

// getBufferPoolSize 获取 InnoDB buffer pool size（字节数）
// MySQL 使用此值来估算表/索引在内存中的缓存比例
// Reference: handler.cc:5993-5994
func getBufferPoolSize(ctx context.Context, db *gorm.DB) int64 {
	const defaultBufferPoolSize = 100 * 1024 * 1024 // 100MB default

	if db == nil {
		return defaultBufferPoolSize
	}

	var bufferPoolSize int64
	err := db.WithContext(ctx).Raw("SELECT @@innodb_buffer_pool_size").Row().Scan(&bufferPoolSize)
	if err != nil || bufferPoolSize <= 0 {
		return defaultBufferPoolSize
	}
	return bufferPoolSize
}

// DefaultOptimizerSwitches returns the default optimizer switch settings
// matching MySQL 8.0 defaults
func DefaultOptimizerSwitches() *OptimizerSwitches {
	return &OptimizerSwitches{
		ConditionFanoutFilter:   true, // ON by default in MySQL 5.7+ and 8.0+
		IndexMerge:              true,
		IndexMergeUnion:         true,
		IndexMergeSort:          true,
		IndexMergeIntersection:  true,
		EngineConditionPushdown: true,
		IndexConditionPushdown:  true,
		MRR:                     true,
		MRRCostBased:            true,
		BatchedKeyAccess:        false, // OFF by default
		BlockNestedLoop:         true,
		UseInvisibleIndexes:     false, // OFF by default
		SkipScan:                true,
		HashJoin:                true,
		Subquery:                true,
		DerivedMerge:            true,
		PreferOrderingIndex:     true,
	}
}

// GetOptimizerSwitches reads the current optimizer_switch settings from MySQL
// Returns default settings if database query fails
func GetOptimizerSwitches(db *gorm.DB) *OptimizerSwitches {
	switches := DefaultOptimizerSwitches()

	if db == nil {
		return switches
	}

	// Query optimizer_switch from database
	var optimizerSwitch string
	err := db.Raw("SELECT @@optimizer_switch").Row().Scan(&optimizerSwitch)
	if err != nil {
		return switches
	}

	// Parse the optimizer_switch string
	// Format: "switch1=on,switch2=off,switch3=on,..."
	return ParseOptimizerSwitch(optimizerSwitch)
}

// ParseOptimizerSwitch parses the optimizer_switch string from MySQL
// and returns an OptimizerSwitches struct
func ParseOptimizerSwitch(switchStr string) *OptimizerSwitches {
	switches := DefaultOptimizerSwitches()

	if switchStr == "" {
		return switches
	}

	// Parse each switch setting
	// Format: "switch1=on,switch2=off,switch3=on,..."
	parts := splitOptSwitches(switchStr)

	for _, part := range parts {
		kv := splitOptSwitch(part)
		if len(kv) != 2 {
			continue
		}

		name := kv[0]
		value := kv[1] == "on"

		switch name {
		case "condition_fanout_filter":
			switches.ConditionFanoutFilter = value
		case "index_merge":
			switches.IndexMerge = value
		case "index_merge_union":
			switches.IndexMergeUnion = value
		case "index_merge_sort_union":
			switches.IndexMergeSort = value
		case "index_merge_intersection":
			switches.IndexMergeIntersection = value
		case "engine_condition_pushdown":
			switches.EngineConditionPushdown = value
		case "index_condition_pushdown":
			switches.IndexConditionPushdown = value
		case "mrr":
			switches.MRR = value
		case "mrr_cost_based":
			switches.MRRCostBased = value
		case "batched_key_access":
			switches.BatchedKeyAccess = value
		case "block_nested_loop":
			switches.BlockNestedLoop = value
		case "use_invisible_indexes":
			switches.UseInvisibleIndexes = value
		case "skip_scan":
			switches.SkipScan = value
		case "hash_join":
			switches.HashJoin = value
		case "subquery_materialization_cost_based", "materialization", "semijoin":
			// These are all related to subquery optimization
			if name == "subquery_materialization_cost_based" || name == "materialization" {
				switches.Subquery = value
			}
		case "derived_merge":
			switches.DerivedMerge = value
		case "prefer_ordering_index":
			switches.PreferOrderingIndex = value
		}
	}

	return switches
}

// splitOptSwitches splits the optimizer_switch string by comma
func splitOptSwitches(s string) []string {
	var result []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ',' {
			if start < i {
				result = append(result, s[start:i])
			}
			start = i + 1
		}
	}
	if start < len(s) {
		result = append(result, s[start:])
	}
	return result
}

// splitOptSwitch splits a single optimizer switch by '='
func splitOptSwitch(s string) []string {
	for i := 0; i < len(s); i++ {
		if s[i] == '=' {
			return []string{s[:i], s[i+1:]}
		}
	}
	return nil
}
