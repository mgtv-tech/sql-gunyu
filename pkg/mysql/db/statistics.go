package db

import (
	"context"
	"database/sql"
	"fmt"
	"math"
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
	tableMeta, err := getTableMeta(ctx, db, database, table, &version)
	if err != nil {
		return nil, fmt.Errorf("failed to get table metadata: %w", err)
	}
	indexMetaMap := tableMeta.Indexes
	indexMeta := indexMetaMap.Values()
	pageConfig, err := getPageConfig(ctx, db, database, table, tableMeta.Rows, &version)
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

	// Get server/session cost inputs used by access-path selection.
	bufferPoolSize := getBufferPoolSize(ctx, db)
	joinBufferSize, readRndBufferSize := getJoinAndMRRBufferSizes(ctx, db)
	diveLimit := eqRangeIndexDiveLimit(ctx, db, &version)

	// Build result
	stats := &TableStats{
		Database:     database,
		Table:        table,
		TotalRows:    tableMeta.Rows,
		TotalPages:   totalPages,
		RowsPerPage:  rowsPerPage,
		SampledPages: len(pageSamples),
		//SamplingMethod: describeSamplingMethod(samplingIndex, version, samplingMethod),
		MySQLVersion:          version,
		BufferPoolSize:        bufferPoolSize,
		JoinBufferSize:        joinBufferSize,
		ReadRndBufferSize:     readRndBufferSize,
		EqRangeIndexDiveLimit: diveLimit,
		Columns:               columnStats,
		columnsMap:            collections.NewMap[string, *ColumnStats](),
		Histograms:            histograms,
		PageSamples:           pageSamples, // Save raw samples for composite index cardinality calculation
		OptimizerSwitches:     GetOptimizerSwitchesFor(db, &version),
	}
	for _, col := range columnStats {
		stats.columnsMap.Set(strings.ToLower(col.Name), col)
	}

	// Convert metadata indexes to IndexStats
	stats.Indexes = convertToIndexStats(indexMeta, stats, tableMeta)

	columns := make([]*TableColumnInfo, 0, len(tableMeta.Columns))
	for _, colMeta := range tableMeta.Columns {
		columns = append(columns, &TableColumnInfo{
			Meta:  colMeta,
			Stats: stats.GetColumnStats(colMeta.Name),
		})
	}

	indexes := make([]*TableIndexInfo, 0, len(stats.Indexes))

	// TableIndexInfo
	for _, index := range stats.Indexes {
		meta := indexMetaMap.Get(index.Name)
		indexes = append(indexes, &TableIndexInfo{
			Meta:  meta,
			Stats: index,
		})
	}

	info := buildTableInfo(tableMeta, stats, pageConfig, columns, indexes)
	collectCreateTableDefinition(ctx, db, database, table, info)
	return info, nil
}

// CollectTableStatsWithHistogramConfig collects statistics with custom histogram configuration
// If histogramConfig is nil, it will be read from database or use defaults
func CollectTableInfoWithoutStats(ctx context.Context, db *gorm.DB, database, table string) (*TableInfo, error) {
	return collectTableInfoWithoutStats(ctx, db, database, table, nil)
}

func collectTableInfoWithoutStats(ctx context.Context, db *gorm.DB, database, table string, version *util.MySQLVersion) (*TableInfo, error) {
	// Get table metadata
	tableMeta, err := getTableMeta(ctx, db, database, table, version)
	if err != nil {
		return nil, fmt.Errorf("failed to get table metadata: %w", err)
	}

	columns := make([]*TableColumnInfo, 0, len(tableMeta.Columns))

	// TableColumnInfo
	for _, col := range tableMeta.Columns {
		columns = append(columns, &TableColumnInfo{
			Meta: col,
		})
	}

	indexes := make([]*TableIndexInfo, 0)
	tableMeta.Indexes.Each(func(key string, value *TableIndexMeta) {
		indexes = append(indexes, &TableIndexInfo{
			Meta: value,
		})
	})

	info := buildTableInfo(tableMeta, nil, nil, columns, indexes)
	collectCreateTableDefinition(ctx, db, database, table, info)
	return info, nil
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
	var err error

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
	bufferPoolSize := getBufferPoolSize(ctx, db)
	joinBufferSize, readRndBufferSize := getJoinAndMRRBufferSizes(ctx, db)
	diveLimit := eqRangeIndexDiveLimit(ctx, db, &version)
	stats := &TableStats{
		Database:     meta.Meta.Schema,
		Table:        meta.Meta.Name,
		TotalRows:    tableMeta.Rows,
		TotalPages:   totalPages,
		RowsPerPage:  rowsPerPage,
		SampledPages: len(pageSamples),
		//SamplingMethod: describeSamplingMethod(samplingIndex, version, samplingMethod),
		MySQLVersion:          version,
		BufferPoolSize:        bufferPoolSize,
		JoinBufferSize:        joinBufferSize,
		ReadRndBufferSize:     readRndBufferSize,
		EqRangeIndexDiveLimit: diveLimit,
		Columns:               columnStats,
		columnsMap:            collections.NewMap[string, *ColumnStats](),
		Histograms:            histograms,
		PageSamples:           pageSamples, // Save raw samples for composite index cardinality calculation
		OptimizerSwitches:     GetOptimizerSwitchesFor(db, &version),
	}

	for _, col := range columnStats {
		stats.columnsMap.Set(strings.ToLower(col.Name), col)
	}
	// Index prefix estimates look up the sampled column statistics by name.
	stats.Indexes = convertToIndexStats(indexMeta, stats, tableMeta)

	columns := make([]*TableColumnInfo, 0, len(tableMeta.Columns))
	for _, colMeta := range tableMeta.Columns {
		columns = append(columns, &TableColumnInfo{
			Meta:  colMeta,
			Stats: stats.GetColumnStats(colMeta.Name),
		})
	}

	indexes := make([]*TableIndexInfo, 0, len(stats.Indexes))

	// TableIndexInfo
	for _, index := range stats.Indexes {
		meta := indexMetaMap.Get(index.Name)
		indexes = append(indexes, &TableIndexInfo{
			Meta:  meta,
			Stats: index,
		})
	}

	info := buildTableInfo(tableMeta, stats, pageConfig, columns, indexes)
	info.CreateTableSQL = meta.CreateTableSQL
	info.CreateTableError = meta.CreateTableError
	return info, nil
}

func collectCreateTableDefinition(ctx context.Context, database *gorm.DB, schema, table string, info *TableInfo) {
	if info == nil || database == nil {
		return
	}
	definition, err := ShowCreateTableSQL(ctx, database, schema, table)
	if err != nil {
		info.CreateTableError = err.Error()
		return
	}
	if strings.TrimSpace(definition) == "" {
		info.CreateTableError = "SHOW CREATE TABLE returned no definition"
		return
	}
	info.CreateTableSQL = definition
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
		totalNulls, observedRows := 0, 0
		globalDistinct := make(map[string]bool) // For min/max tracking
		var minVal, maxVal any

		// Process each page sample
		for _, page := range pageSamples {
			if page == nil {
				continue
			}
			before := observedRows
			pageDistinct := make(map[string]bool)
			pageNulls := 0

			for _, row := range page.Rows {
				val, exists := sampledColumnValue(row, col.Name)
				if !exists {
					continue
				}
				observedRows++
				if val == nil {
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

			if observedRows > before {
				pageDistinctCounts = append(pageDistinctCounts, len(pageDistinct))
			}
			totalNulls += pageNulls
		}

		// MySQL's cardinality estimation formula:
		// cardinality = (sum of distinct values in each page / number of pages) * total pages
		sumDistinct := 0
		for _, count := range pageDistinctCounts {
			sumDistinct += count
		}

		// Estimate total distinct count
		if len(pageDistinctCounts) > 0 {
			avgDistinctPerPage := float64(sumDistinct) / float64(len(pageDistinctCounts))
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
		if observedRows == 0 {
			continue
		}
		nullRatio := float64(totalNulls) / float64(observedRows)
		colStats.NullCount = int(math.Round(nullRatio * float64(totalPages*rowsPerPage)))

		// Set min/max values
		colStats.MinValue = minVal
		colStats.MaxValue = maxVal

		// Calculate average length for string/binary types
		if col.GetType() == ColumnDataTypeString {
			totalLength := 0
			valueCount := 0

			for _, page := range pageSamples {
				if page == nil {
					continue
				}
				for _, row := range page.Rows {
					val, exists := sampledColumnValue(row, col.Name)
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
	return ToNumber(v)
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

// Older catalog snapshots may omit SUB_PART. These MySQL types cannot be
// prefix-indexed, so their stored key part still covers the full column.
func indexKeyAlwaysFullWidth(column *TableColumnMeta) bool {
	if column == nil {
		return false
	}
	switch strings.ToLower(column.DataType) {
	case "tinyint", "smallint", "mediumint", "int", "integer", "bigint",
		"decimal", "numeric", "float", "double", "real", "bit",
		"date", "time", "datetime", "timestamp", "year":
		return true
	}
	return false
}

// convertToIndexStats converts metadata IndexColInfo to IndexStats
func convertToIndexStats(metadataIndexes []*TableIndexMeta, tableStats *TableStats, meta *TableMeta) []*IndexStats {
	indexes := make([]*IndexStats, 0, len(metadataIndexes))

	for _, indexCols := range metadataIndexes {
		if len(indexCols.Columns) == 0 {
			continue
		}
		columns := make([]string, len(indexCols.Columns))
		for i, col := range indexCols.Columns {
			columns[i] = col.ColumnName
		}

		first := indexCols.Columns[0]
		fullWidthPrefix := 0
		for _, part := range indexCols.Columns {
			if !part.fullWidth && !indexKeyAlwaysFullWidth(meta.GetColumn(strings.ToLower(part.ColumnName))) {
				break
			}
			fullWidthPrefix++
		}
		indexStats := calculateIndexStatistics(indexCols.Name, columns, tableStats, first.IsUnique, fullWidthPrefix)
		for i := 0; i < fullWidthPrefix; i++ {
			indexStats.Columns[i].fullWidth = true
		}
		indexStats.IsPrimary = first.IsPrimary || strings.EqualFold(indexCols.Name, "PRIMARY")
		indexStats.IsUnique = indexStats.IsUnique || indexStats.IsPrimary
		// The catalog describes each actual prefix, even when no rows containing
		// its columns were sampled. Zero denotes an unavailable estimate.
		for i, part := range indexCols.Columns {
			if i >= len(indexStats.PrefixCardinalities) && part.Cardinality > 0 && part.Cardinality <= tableStats.TotalRows {
				indexStats.setPrefixCardinality(i, part.Cardinality)
			}
		}
		if indexStats.IsPrimary || (first.IsUnique && nonNullKey(meta, columns)) {
			setUniqueIndexCardinality(&indexStats, len(columns), tableStats.TotalRows)
		} else if len(indexStats.PrefixCardinalities) == len(columns) {
			setIndexCardinality(&indexStats, indexStats.PrefixCardinalities[len(columns)-1], tableStats.TotalRows)
		}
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
	tx := db.WithContext(ctx).Raw("SELECT @@innodb_buffer_pool_size")
	if err := scanSQLRowInt64(tx.Row(), tx.Error, &bufferPoolSize); err != nil || bufferPoolSize <= 0 {
		return defaultBufferPoolSize
	}
	return bufferPoolSize
}

// scanSQLRowInt64 guards GORM Row() which can return a nil *sql.Row after a
// canceled or failed query. Calling Scan on that nil pointer panics.
func scanSQLRowInt64(row *sql.Row, fallbackErr error, dest *int64) error {
	if row == nil {
		if fallbackErr != nil {
			return fallbackErr
		}
		return context.Canceled
	}
	return row.Scan(dest)
}

func getJoinAndMRRBufferSizes(ctx context.Context, database *gorm.DB) (int64, int64) {
	const defaultBufferSize = int64(256 * 1024)
	if database == nil {
		return defaultBufferSize, defaultBufferSize
	}
	var settings struct {
		JoinBufferSize    int64 `gorm:"column:join_buffer_size"`
		ReadRndBufferSize int64 `gorm:"column:read_rnd_buffer_size"`
	}
	err := database.WithContext(ctx).Raw(
		"SELECT @@join_buffer_size AS join_buffer_size, @@read_rnd_buffer_size AS read_rnd_buffer_size",
	).Scan(&settings).Error
	if err != nil {
		return defaultBufferSize, defaultBufferSize
	}
	if settings.JoinBufferSize <= 0 {
		settings.JoinBufferSize = defaultBufferSize
	}
	if settings.ReadRndBufferSize <= 0 {
		settings.ReadRndBufferSize = defaultBufferSize
	}
	return settings.JoinBufferSize, settings.ReadRndBufferSize
}

// eqRangeIndexDiveLimit reads @@eq_range_index_dive_limit. A missing or
// non-positive value falls back to 10 for MySQL before 5.7 and 200 otherwise,
// including unknown versions. The server value wins when the query succeeds.
func eqRangeIndexDiveLimit(ctx context.Context, database *gorm.DB, version *util.MySQLVersion) int {
	fallback := EqRangeIndexDiveLimit
	if version != nil && version.BeforeMySQL57() {
		fallback = EqRangeIndexDiveLimit56
	}
	if database == nil {
		return fallback
	}
	var limit int64
	err := database.WithContext(ctx).Raw("SELECT @@eq_range_index_dive_limit").Scan(&limit).Error
	if err != nil || limit <= 0 {
		return fallback
	}
	return int(limit)
}

// DefaultOptimizerSwitches returns MySQL 8.0 default optimizer_switch values.
// Unknown versions and non-MySQL servers use this baseline.
func DefaultOptimizerSwitches() *OptimizerSwitches {
	return mysql80OptimizerSwitches()
}

// DefaultOptimizerSwitchesFor returns the optimizer_switch baseline for version.
// MySQL versions before 5.7 use the MySQL 5.6.23 defaults. Unknown versions,
// MariaDB, and MySQL 5.7+ keep the MySQL 8.0 defaults.
func DefaultOptimizerSwitchesFor(version *util.MySQLVersion) *OptimizerSwitches {
	if version != nil && version.BeforeMySQL57() {
		return mysql56OptimizerSwitches()
	}
	return mysql80OptimizerSwitches()
}

func mysql80OptimizerSwitches() *OptimizerSwitches {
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

// mysql56OptimizerSwitches matches the MySQL 5.6.23 optimizer_switch baseline.
// Switches introduced after 5.6 stay off unless the server string sets them.
func mysql56OptimizerSwitches() *OptimizerSwitches {
	return &OptimizerSwitches{
		ConditionFanoutFilter:   false,
		IndexMerge:              true,
		IndexMergeUnion:         true,
		IndexMergeSort:          true,
		IndexMergeIntersection:  true,
		EngineConditionPushdown: true,
		IndexConditionPushdown:  true,
		MRR:                     true,
		MRRCostBased:            true,
		BatchedKeyAccess:        false,
		BlockNestedLoop:         true,
		UseInvisibleIndexes:     false,
		SkipScan:                false,
		HashJoin:                false,
		Subquery:                true,
		DerivedMerge:            false,
		PreferOrderingIndex:     false,
	}
}

// GetOptimizerSwitches reads optimizer_switch using the MySQL 8.0 baseline.
// Returns default settings if the database query fails.
func GetOptimizerSwitches(db *gorm.DB) *OptimizerSwitches {
	return GetOptimizerSwitchesFor(db, nil)
}

// GetOptimizerSwitchesFor reads optimizer_switch and overlays only the flags
// present in the server string onto the baseline for version.
func GetOptimizerSwitchesFor(db *gorm.DB, version *util.MySQLVersion) *OptimizerSwitches {
	switches := DefaultOptimizerSwitchesFor(version)
	if db == nil {
		return switches
	}

	var optimizerSwitch string
	err := db.Raw("SELECT @@optimizer_switch").Row().Scan(&optimizerSwitch)
	if err != nil {
		return switches
	}
	applyOptimizerSwitchString(switches, optimizerSwitch)
	return switches
}

// ParseOptimizerSwitch parses an optimizer_switch string onto the MySQL 8.0
// baseline. Only flags present in switchStr change that baseline.
func ParseOptimizerSwitch(switchStr string) *OptimizerSwitches {
	return ParseOptimizerSwitchFor(switchStr, nil)
}

// ParseOptimizerSwitchFor parses an optimizer_switch string onto the baseline
// selected by version. Flags absent from switchStr keep that baseline.
func ParseOptimizerSwitchFor(switchStr string, version *util.MySQLVersion) *OptimizerSwitches {
	switches := DefaultOptimizerSwitchesFor(version)
	applyOptimizerSwitchString(switches, switchStr)
	return switches
}

func applyOptimizerSwitchString(switches *OptimizerSwitches, switchStr string) {
	if switches == nil || switchStr == "" {
		return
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
		case "use_index_extensions":
			switches.UseIndexExtensions = value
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
