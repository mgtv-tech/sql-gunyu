package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unsafe"

	"gorm.io/gorm"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

var errNoSamplingIndex = errors.New("no suitable index found for sampling")

func contextFailure(ctx context.Context, err error) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}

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
	ctx = samplingContext(ctx, db)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Get table metadata
	tableMeta, err := getTableMeta(ctx, db, database, table, &version)
	if err != nil {
		if ctxErr := contextFailure(ctx, err); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("failed to get table metadata: %w", err)
	}
	indexMetaMap := tableMeta.Indexes
	indexMeta := sortedIndexMetasFromMap(indexMetaMap)
	pageConfig, serverPageSize, err := getPageConfig(ctx, db, database, table, tableMeta.Rows, &version)
	if err != nil {
		if ctxErr := contextFailure(ctx, err); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("failed to get page config: %w", err)
	}

	// Select best sampling index
	samplingIndex := selectBestIndex(tableMeta, indexMeta)
	if samplingIndex == nil {
		return nil, errNoSamplingIndex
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
		pageSamples, err = sampleTablePages80WithMethod(ctx, db, tableMeta, samplingIndex, samplingMethod)
		if err != nil {
			if ctxErr := contextFailure(ctx, err); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, fmt.Errorf("failed to sample table pages (8.0): %w", err)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		// Get histogram configuration
		// Use provided config, or read from database, or use defaults
		if histogramConfig == nil {
			histogramConfig, err = queryHistogramConfigFromDB(ctx, db, database, table)
			if err != nil {
				if ctxErr := contextFailure(ctx, err); ctxErr != nil {
					return nil, ctxErr
				}
				return nil, err
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		// Calculate statistics with histogram support
		rowsPerPage := int64(DefaultRowsPerPage)
		if pageConfig != nil && pageConfig.RowsPerPage > 0 {
			rowsPerPage = pageConfig.RowsPerPage
		}
		columnStats, histograms = calculateColumnStatsWithHistogramForRows(
			pageSamples, tableMeta.Columns, columnStatsEstimatedTotalRows(tableMeta, totalPages, rowsPerPage), histogramConfig)

	} else {
		// MySQL 5.7 sampling
		pageSamples, err = sampleTablePagesWithMethod(ctx, db, tableMeta, samplingIndex, samplingMethod)
		if err != nil {
			if ctxErr := contextFailure(ctx, err); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, fmt.Errorf("failed to sample table pages (5.7): %w", err)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		// Calculate statistics without histogram
		rowsPerPage := int64(DefaultRowsPerPage)
		if pageConfig != nil && pageConfig.RowsPerPage > 0 {
			rowsPerPage = pageConfig.RowsPerPage
		}
		columnStats = calculateColumnStatsFromPagesForRows(
			pageSamples, tableMeta.Columns, columnStatsEstimatedTotalRows(tableMeta, totalPages, rowsPerPage))
		histograms = nil
	}

	// Get dynamic rows per page
	rowsPerPage := int64(DefaultRowsPerPage)
	if pageConfig != nil && pageConfig.RowsPerPage > 0 {
		rowsPerPage = pageConfig.RowsPerPage
	}

	// Get server/session cost inputs used by access-path selection.
	bufferPoolSize, err := queryBufferPoolSize(ctx, db)
	if err != nil {
		return nil, err
	}
	// Keep sample extrapolation on its existing geometry. The clustered
	// allocation estimates scan work over the complete table, before filters.
	if hasClusteredAllocation(tableMeta, version) {
		if pages := clusteredAllocationPages(tableMeta.DataLength, serverPageSize); pages > 0 {
			totalPages = pages
		}
	}
	joinBufferSize, readRndBufferSize, err := getJoinAndMRRBufferSizes(ctx, db)
	if err != nil {
		return nil, err
	}
	diveLimit, err := queryEqRangeIndexDiveLimit(ctx, db, &version)
	if err != nil {
		return nil, err
	}
	session, err := readOptimizerSessionWithErr(ctx, db, &version)
	if err != nil {
		return nil, err
	}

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
		samplesCollected:      true,
		OptimizerSwitches:     session.switches,
		MaxHeapTableSize:      session.heapBytes,
	}
	for _, col := range columnStats {
		stats.columnsMap.Set(strings.ToLower(col.Name), col)
	}
	calibrateColumnStatsWithCatalogIndexes(stats, tableMeta, indexMeta)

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
	if err := collectCreateTableDefinition(ctx, db, database, table, info); err != nil {
		return nil, err
	}
	return info, nil
}

// CollectTableStatsWithHistogramConfig collects statistics with custom histogram configuration
// If histogramConfig is nil, it will be read from database or use defaults
func CollectTableInfoWithoutStats(ctx context.Context, db *gorm.DB, database, table string) (*TableInfo, error) {
	return collectTableInfoWithoutStats(ctx, db, database, table, nil)
}

func collectTableInfoWithoutStats(ctx context.Context, db *gorm.DB, database, table string, version *util.MySQLVersion) (*TableInfo, error) {
	ctx = samplingContext(ctx, db)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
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

	sortedIndexes := sortedIndexMetasFromMap(tableMeta.Indexes)
	indexes := make([]*TableIndexInfo, 0, len(sortedIndexes))
	for _, value := range sortedIndexes {
		indexes = append(indexes, &TableIndexInfo{
			Meta: value,
		})
	}

	info := buildTableInfo(tableMeta, nil, nil, columns, indexes)
	if err := collectCreateTableDefinition(ctx, db, database, table, info); err != nil {
		return nil, err
	}
	return info, nil
}

func CollectTableStatsByTableMetaWithHistogramConfig(ctx context.Context, db *gorm.DB, meta *TableInfo, version util.MySQLVersion, samplingMethod SamplingMethod, histogramConfig *HistogramConfig) (*TableInfo, error) {
	if meta == nil || meta.Meta == nil {
		return nil, fmt.Errorf("table metadata is nil")
	}
	ctx = samplingContext(ctx, db)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	tableMeta := meta.Meta
	pageConfig := meta.PageConfig
	if pageConfig == nil || pageConfig.RowsPerPage <= 0 {
		if pageConfig != nil && pageConfig.PageSize > 0 {
			pageConfig = pageConfigWithPageSize(pageConfig, tableMeta, pageConfig.PageSize)
		} else {
			pageConfig, _ = getPageConfigFromTableMeta(ctx, db, tableMeta, &version)
		}
	}
	indexMeta := []*TableIndexMeta{}
	indexMetaMap := *collections.NewMap[string, *TableIndexMeta]()
	for _, idx := range meta.Indexes {
		indexMeta = append(indexMeta, idx.Meta)
		indexMetaMap.Set(idx.Meta.Name, idx.Meta)
	}
	sortTableIndexMetas(indexMeta)

	// Select best sampling index
	samplingIndex := selectBestIndex(tableMeta, indexMeta)
	if samplingIndex == nil {
		return nil, errNoSamplingIndex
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
		pageSamples, err = sampleTablePages80WithMethod(ctx, db, tableMeta, samplingIndex, samplingMethod)
		if err != nil {
			return nil, fmt.Errorf("failed to sample table pages (8.0): %w", err)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		// Get histogram configuration
		// Use provided config, or read from database, or use defaults
		if histogramConfig == nil {
			histogramConfig, err = queryHistogramConfigFromDB(ctx, db, meta.Meta.Schema, meta.Meta.Name)
			if err != nil {
				return nil, err
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		// Calculate statistics with histogram support
		rowsPerPage := int64(DefaultRowsPerPage)
		if pageConfig != nil && pageConfig.RowsPerPage > 0 {
			rowsPerPage = pageConfig.RowsPerPage
		}
		columnStats, histograms = calculateColumnStatsWithHistogramForRows(
			pageSamples, tableMeta.Columns, columnStatsEstimatedTotalRows(tableMeta, totalPages, rowsPerPage), histogramConfig)

	} else {
		// MySQL 5.7 sampling
		pageSamples, err = sampleTablePagesWithMethod(ctx, db, tableMeta, samplingIndex, samplingMethod)
		if err != nil {
			return nil, fmt.Errorf("failed to sample table pages (5.7): %w", err)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		// Calculate statistics without histogram
		rowsPerPage := int64(DefaultRowsPerPage)
		if pageConfig != nil && pageConfig.RowsPerPage > 0 {
			rowsPerPage = pageConfig.RowsPerPage
		}
		columnStats = calculateColumnStatsFromPagesForRows(
			pageSamples, tableMeta.Columns, columnStatsEstimatedTotalRows(tableMeta, totalPages, rowsPerPage))
		histograms = nil
	}

	// Read InnoDB storage geometry alongside buffer pool size in a single query
	// when clustered allocation applies or when the cold upgrade lacks a prior
	// PageConfig (e.g. MySQL 5.6/5.7 or partitioned uncompressed InnoDB tables).
	var bufferPoolSize int64
	needPageSize := hasClusteredAllocation(tableMeta, version) ||
		(meta.PageConfig == nil && tableMeta != nil && strings.EqualFold(tableMeta.Engine, "InnoDB") && tableMeta.DataLength > 0 && !strings.EqualFold(tableMeta.RowFormat, "Compressed"))
	if needPageSize {
		var pageSize int64
		bufferPoolSize, pageSize, err = getInnoDBStorageSettings(ctx, db)
		if err != nil {
			return nil, err
		}
		if pageSize > 0 {
			pageConfig = pageConfigWithPageSize(pageConfig, tableMeta, pageSize)
			if hasClusteredAllocation(tableMeta, version) {
				if pages := clusteredAllocationPages(tableMeta.DataLength, pageSize); pages > 0 {
					totalPages = pages
				} else if pageConfig != nil && pageConfig.EstimatedPages > 0 {
					totalPages = pageConfig.EstimatedPages
				}
			} else if pageConfig != nil && pageConfig.EstimatedPages > 0 {
				totalPages = pageConfig.EstimatedPages
			}
		}
	} else {
		bufferPoolSize, err = queryBufferPoolSize(ctx, db)
		if err != nil {
			return nil, err
		}
	}
	// Get dynamic rows per page after observed page geometry is finalized.
	rowsPerPage := int64(DefaultRowsPerPage)
	if pageConfig != nil && pageConfig.RowsPerPage > 0 {
		rowsPerPage = pageConfig.RowsPerPage
	}
	joinBufferSize, readRndBufferSize, err := getJoinAndMRRBufferSizes(ctx, db)
	if err != nil {
		return nil, err
	}
	diveLimit, err := queryEqRangeIndexDiveLimit(ctx, db, &version)
	if err != nil {
		return nil, err
	}
	session, err := readOptimizerSessionWithErr(ctx, db, &version)
	if err != nil {
		return nil, err
	}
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
		samplesCollected:      true,
		OptimizerSwitches:     session.switches,
		MaxHeapTableSize:      session.heapBytes,
	}

	for _, col := range columnStats {
		stats.columnsMap.Set(strings.ToLower(col.Name), col)
	}
	calibrateColumnStatsWithCatalogIndexes(stats, tableMeta, indexMeta)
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

func collectCreateTableDefinition(ctx context.Context, database *gorm.DB, schema, table string, info *TableInfo) error {
	if info == nil || database == nil {
		return nil
	}
	ctx = samplingContext(ctx, database)
	if err := ctx.Err(); err != nil {
		return err
	}
	definition, err := ShowCreateTableSQL(ctx, database, schema, table)
	if err != nil {
		if ctxErr := contextFailure(ctx, err); ctxErr != nil {
			return ctxErr
		}
		info.CreateTableError = err.Error()
		return nil
	}
	if strings.TrimSpace(definition) == "" {
		info.CreateTableError = "SHOW CREATE TABLE returned no definition"
		return nil
	}
	info.CreateTableSQL = definition
	return nil
}

// columnStatsEstimatedTotalRows selects the table-row population for column
// statistics extrapolation. Preferring TableMeta.Rows keeps extrapolated counts
// (such as NullCount) on the same population scale as TableStats.TotalRows and
// TableInfo.GetTableRows() instead of rounding small narrow tables up to full
// page capacity (EstimatedPages * RowsPerPage).
func columnStatsEstimatedTotalRows(tableMeta *TableMeta, totalPages, rowsPerPage int64) int64 {
	if tableMeta != nil && tableMeta.Rows > 0 {
		return tableMeta.Rows
	}
	if totalPages > 0 && rowsPerPage > 0 {
		return totalPages * rowsPerPage
	}
	return 0
}

// calculateColumnStatsFromPages computes column statistics from sampled pages
// using Good-Turing / Chao distinct-value estimation bounded by estimated total
// rows, avoiding linear page-count extrapolation that inflates low-NDV columns.
func calculateColumnStatsFromPages(pageSamples []*PageSample, columns []*TableColumnMeta, totalPages, sampledPages, rowsPerPage int64) []*ColumnStats {
	return calculateColumnStatsFromPagesForRows(pageSamples, columns, totalPages*rowsPerPage)
}

func calculateColumnStatsFromPagesForRows(pageSamples []*PageSample, columns []*TableColumnMeta, estimatedTotalRows int64) []*ColumnStats {
	stats := make([]*ColumnStats, 0, len(columns))
	if estimatedTotalRows < 0 {
		estimatedTotalRows = 0
	}

	for _, col := range columns {
		colStats := &ColumnStats{
			Name:     col.Name,
			DataType: col.DataType,
		}

		totalNulls, observedRows := 0, 0
		maxPageObserved, maxPageNulls := 0, 0
		frequencies := make(map[string]int)
		var minVal, maxVal any

		for _, page := range pageSamples {
			if page == nil {
				continue
			}
			pageObserved := 0
			pageNulls := 0
			for _, row := range page.Rows {
				val, exists := sampledColumnValue(row, col.Name)
				if !exists {
					continue
				}
				observedRows++
				pageObserved++
				if val == nil {
					pageNulls++
					continue
				}

				valStr := fmt.Sprintf("%v", val)
				frequencies[valStr]++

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
			if pageObserved > maxPageObserved {
				maxPageObserved = pageObserved
			}
			if pageNulls > maxPageNulls {
				maxPageNulls = pageNulls
			}
			totalNulls += pageNulls
		}

		if observedRows == 0 {
			continue
		}

		observedDistinct, nonNullSampledRows, singletons, doubletons := sampleFrequencyCounts(frequencies)
		colStats.observedRows = int64(observedRows)
		colStats.observedNulls = int64(totalNulls)
		colStats.observedDistinct = observedDistinct
		colStats.sampleSingletons = singletons
		provenMinRows := provenMinTableRows(int64(maxPageObserved), int64(maxPageNulls), observedDistinct)
		rowBound := estimatedTotalRows
		if rowBound < provenMinRows {
			rowBound = provenMinRows
		}
		nullRatio := float64(totalNulls) / float64(observedRows)
		colStats.NullCount = int(math.Round(nullRatio * float64(rowBound)))

		if observedDistinct > 0 {
			nonNullRowBound := rowBound - int64(colStats.NullCount)
			if nonNullRowBound < observedDistinct {
				nonNullRowBound = observedDistinct
			}
			estimatedDistinct := estimateDistinctFromCounts(observedDistinct, nonNullSampledRows, singletons, doubletons, nonNullRowBound)
			if col.GetType() == ColumnDataTypeInt {
				estimatedDistinct = adjustDistinctForDenseIntegerRange(estimatedDistinct, observedDistinct, minVal, maxVal, nonNullRowBound)
			}
			colStats.DistinctCount = estimatedDistinct
		}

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

// IndexKeyAlwaysFullWidth reports whether MySQL disallows a prefix length for this type.
func (column *TableColumnMeta) IndexKeyAlwaysFullWidth() bool {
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

func (part *IndexColMeta) coversColumn(column *TableColumnMeta) bool {
	if part == nil || part.IsExpression() {
		return false
	}
	return part.fullWidth || !part.prefixOnly && column.IndexKeyAlwaysFullWidth()
}

// calibrateColumnStatsWithCatalogIndexes anchors non-saturated, non-NULL
// sampled column NDV estimates to full-width visible BTREE/HASH leading-column
// catalog index cardinalities when sample coverage is partial.
func calibrateColumnStatsWithCatalogIndexes(stats *TableStats, tableMeta *TableMeta, indexMeta []*TableIndexMeta) {
	if stats == nil || len(stats.PageSamples) == 0 || len(indexMeta) == 0 || stats.TotalRows <= 0 {
		return
	}
	for _, col := range stats.Columns {
		if col == nil || col.observedDistinct <= 0 || col.sampleSingletons == 0 {
			continue
		}
		// Guard against innodb_stats_method=nulls_unequal inflating catalog
		// cardinality when NULL rows exist.
		if col.observedNulls > 0 || col.NullCount > 0 {
			continue
		}
		colNameL := strings.ToLower(col.Name)
		if h := stats.Histograms[colNameL]; h != nil && h.HistogramType == "singleton" && h.SamplingRate == 1 && len(h.Buckets) > 0 {
			continue
		}
		nonNullObserved := col.observedRows - col.observedNulls
		nonNullRowBound := stats.TotalRows - int64(col.NullCount)
		if nonNullObserved <= 0 || nonNullRowBound <= 0 || nonNullObserved >= nonNullRowBound {
			continue
		}
		var colMeta *TableColumnMeta
		if tableMeta != nil {
			colMeta = tableMeta.GetColumn(colNameL)
		}
		var valid []int64
		anchoredExact := false
		for _, idx := range indexMeta {
			if idx == nil || len(idx.Columns) == 0 || idx.Columns[0] == nil {
				continue
			}
			part0 := idx.Columns[0]
			if part0.IsExpression() || part0.IsInvisible() {
				continue
			}
			if !strings.EqualFold(part0.ColumnName, col.Name) && !strings.EqualFold(part0.ColumnNameL, colNameL) {
				continue
			}
			if part0.indexType != "" && !strings.EqualFold(part0.indexType, "BTREE") && !strings.EqualFold(part0.indexType, "HASH") {
				continue
			}
			if !part0.coversColumn(colMeta) {
				continue
			}
			isSinglePrimary := len(idx.Columns) == 1 && (part0.IsPrimary || strings.EqualFold(idx.Name, "PRIMARY"))
			isSingleUniqueNotNull := len(idx.Columns) == 1 && part0.IsUnique && nonNullKey(tableMeta, []string{col.Name})
			if isSinglePrimary || isSingleUniqueNotNull {
				col.DistinctCount = nonNullRowBound
				col.catalogAnchored = true
				anchoredExact = true
				break
			}
			if part0.Cardinality >= col.observedDistinct && part0.Cardinality <= nonNullRowBound {
				valid = append(valid, part0.Cardinality)
			}
		}
		if anchoredExact || len(valid) == 0 {
			continue
		}
		sort.Slice(valid, func(i, j int) bool { return valid[i] < valid[j] })
		if valid[len(valid)-1] > 2*valid[0] {
			continue
		}
		cand := valid[(len(valid)-1)/2]
		isInt := false
		if colMeta != nil && colMeta.DataType != "" {
			isInt = colMeta.GetType() == ColumnDataTypeInt
		} else if col.DataType != "" {
			isInt = isIntegerMySQLTypeName(col.DataType)
		}
		if isInt {
			cand = adjustDistinctForDenseIntegerRange(cand, col.observedDistinct, col.MinValue, col.MaxValue, nonNullRowBound)
		}
		if cand < col.observedDistinct {
			cand = col.observedDistinct
		}
		if cand > nonNullRowBound {
			cand = nonNullRowBound
		}
		col.DistinctCount = cand
		col.catalogAnchored = true
	}
}

func isIntegerMySQLTypeName(dataType string) bool {
	base := strings.ToLower(strings.TrimSpace(dataType))
	if idx := strings.IndexAny(base, "( "); idx >= 0 {
		base = base[:idx]
	}
	switch base {
	case "tinyint", "smallint", "mediumint", "int", "integer", "bigint":
		return true
	default:
		return false
	}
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
			if !part.coversColumn(meta.GetColumn(strings.ToLower(part.ColumnName))) {
				break
			}
			fullWidthPrefix++
		}
		indexStats := calculateIndexStatistics(indexCols.Name, columns, tableStats, first.IsUnique, fullWidthPrefix)
		for i, part := range indexCols.Columns {
			indexStats.Columns[i].fullWidth = part.coversColumn(meta.GetColumn(strings.ToLower(part.ColumnName)))
		}
		indexStats.IsPrimary = first.IsPrimary || strings.EqualFold(indexCols.Name, "PRIMARY")
		indexStats.IsUnique = indexStats.IsUnique || indexStats.IsPrimary
		// The catalog describes each actual prefix, even when no rows containing
		// its columns were sampled. Zero denotes an unavailable estimate.
		for i, part := range indexCols.Columns {
			if (i >= len(indexStats.PrefixCardinalities) || indexStats.PrefixCardinalities[i] == 0) && part.Cardinality > 0 && part.Cardinality <= tableStats.TotalRows {
				indexStats.fillCatalogPrefix(i, part.Cardinality)
			}
		}
		if indexStats.IsPrimary || (first.IsUnique && nonNullKey(meta, columns)) {
			setUniqueIndexCardinality(&indexStats, len(columns), tableStats.TotalRows)
		} else if len(indexStats.PrefixCardinalities) == len(columns) {
			setIndexCardinality(&indexStats, indexStats.PrefixCardinalities[len(columns)-1], tableStats.TotalRows)
		}
		indexes = append(indexes, &indexStats)
	}
	sortIndexStats(indexes)
	return indexes
}

const defaultBufferPoolSize = 100 * 1024 * 1024

// getBufferPoolSize 获取 InnoDB buffer pool size（字节数）
// MySQL 使用此值来估算表/索引在内存中的缓存比例
// Reference: handler.cc:5993-5994
func getBufferPoolSize(ctx context.Context, db *gorm.DB) int64 {
	size, _ := queryBufferPoolSize(ctx, db)
	return size
}

func queryBufferPoolSize(ctx context.Context, db *gorm.DB) (int64, error) {
	ctx = samplingContext(ctx, db)
	if err := ctx.Err(); err != nil {
		return defaultBufferPoolSize, err
	}
	if db == nil {
		return defaultBufferPoolSize, nil
	}

	var bufferPoolSize int64
	tx := db.WithContext(ctx).Raw("SELECT @@innodb_buffer_pool_size")
	if err := scanSQLRowInt64(tx.Row(), tx.Error, &bufferPoolSize); err != nil {
		if ctxErr := contextFailure(ctx, err); ctxErr != nil {
			return defaultBufferPoolSize, ctxErr
		}
		return defaultBufferPoolSize, nil
	}
	if bufferPoolSize <= 0 {
		return defaultBufferPoolSize, nil
	}
	return bufferPoolSize, nil
}

// SHOW returns available settings independently. A missing page size must
// leave scan page evidence unknown without losing a valid buffer pool size.
func getInnoDBStorageSettings(ctx context.Context, db *gorm.DB) (bufferPoolSize, pageSize int64, err error) {
	bufferPoolSize = defaultBufferPoolSize
	ctx = samplingContext(ctx, db)
	if err := ctx.Err(); err != nil {
		return bufferPoolSize, 0, err
	}
	if db == nil {
		return bufferPoolSize, 0, nil
	}
	var settings []struct {
		Name  string `gorm:"column:Variable_name"`
		Value string `gorm:"column:Value"`
	}
	err = db.WithContext(ctx).Raw(
		"SHOW GLOBAL VARIABLES WHERE Variable_name IN ('innodb_buffer_pool_size', 'innodb_page_size')",
	).Scan(&settings).Error
	if err != nil {
		if ctxErr := contextFailure(ctx, err); ctxErr != nil {
			return bufferPoolSize, 0, ctxErr
		}
		return bufferPoolSize, 0, nil
	}
	for _, setting := range settings {
		value, err := strconv.ParseInt(setting.Value, 10, 64)
		if err != nil || value <= 0 {
			continue
		}
		switch setting.Name {
		case "innodb_buffer_pool_size":
			bufferPoolSize = value
		case "innodb_page_size":
			pageSize = value
		}
	}
	return bufferPoolSize, pageSize, nil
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

func getJoinAndMRRBufferSizes(ctx context.Context, database *gorm.DB) (int64, int64, error) {
	const defaultBufferSize = int64(256 * 1024)
	ctx = samplingContext(ctx, database)
	if err := ctx.Err(); err != nil {
		return defaultBufferSize, defaultBufferSize, err
	}
	if database == nil {
		return defaultBufferSize, defaultBufferSize, nil
	}
	var settings struct {
		JoinBufferSize    int64 `gorm:"column:join_buffer_size"`
		ReadRndBufferSize int64 `gorm:"column:read_rnd_buffer_size"`
	}
	err := database.WithContext(ctx).Raw(
		"SELECT @@join_buffer_size AS join_buffer_size, @@read_rnd_buffer_size AS read_rnd_buffer_size",
	).Scan(&settings).Error
	if err != nil {
		if ctxErr := contextFailure(ctx, err); ctxErr != nil {
			return defaultBufferSize, defaultBufferSize, ctxErr
		}
		return defaultBufferSize, defaultBufferSize, nil
	}
	if settings.JoinBufferSize <= 0 {
		settings.JoinBufferSize = defaultBufferSize
	}
	if settings.ReadRndBufferSize <= 0 {
		settings.ReadRndBufferSize = defaultBufferSize
	}
	return settings.JoinBufferSize, settings.ReadRndBufferSize, nil
}

// eqRangeIndexDiveLimit reads @@eq_range_index_dive_limit. A missing or
// non-positive value falls back to 10 for MySQL before 5.7 and 200 otherwise,
// including unknown versions. The server value wins when the query succeeds.
func eqRangeIndexDiveLimit(ctx context.Context, database *gorm.DB, version *util.MySQLVersion) int {
	limit, _ := queryEqRangeIndexDiveLimit(ctx, database, version)
	return limit
}

func queryEqRangeIndexDiveLimit(ctx context.Context, database *gorm.DB, version *util.MySQLVersion) (int, error) {
	fallback := EqRangeIndexDiveLimit
	if version != nil && version.BeforeMySQL57() {
		fallback = EqRangeIndexDiveLimit56
	}
	ctx = samplingContext(ctx, database)
	if err := ctx.Err(); err != nil {
		return fallback, err
	}
	if database == nil {
		return fallback, nil
	}
	var limit int64
	err := database.WithContext(ctx).Raw("SELECT @@eq_range_index_dive_limit").Scan(&limit).Error
	if err != nil {
		if ctxErr := contextFailure(ctx, err); ctxErr != nil {
			return fallback, ctxErr
		}
		return fallback, nil
	}
	if limit <= 0 {
		return fallback, nil
	}
	return int(limit), nil
}

// DefaultOptimizerSwitches returns MySQL 8.0 default optimizer_switch values.
// Unknown versions and non-MySQL servers use this baseline.
func DefaultOptimizerSwitches() *OptimizerSwitches {
	return mysql80OptimizerSwitches()
}

// DefaultOptimizerSwitchesFor returns the optimizer_switch baseline for version.
// MySQL 5.6 uses 5.6.23 defaults, MySQL 5.7 uses 5.7 defaults (with 8.0-only
// switches off), and MySQL 8.0.x respects feature introduction patch levels.
// Unknown versions and non-MySQL servers keep the MySQL 8.0 defaults.
func DefaultOptimizerSwitchesFor(version *util.MySQLVersion) *OptimizerSwitches {
	if version != nil && version.IsMySQL() {
		if version.BeforeMySQL57() {
			return mysql56OptimizerSwitches()
		}
		if version.Major < 8 {
			return mysql57OptimizerSwitches()
		}
		if version.Major == 8 && version.Minor == 0 {
			switches := mysql80OptimizerSwitches()
			if version.Patch < 13 {
				switches.SkipScan = false
			}
			if version.Patch < 18 {
				switches.HashJoin = false
			}
			if version.Patch < 21 {
				switches.PreferOrderingIndex = false
			}
			return switches
		}
	}
	return mysql80OptimizerSwitches()
}

// mysql57OptimizerSwitches matches the MySQL 5.7 optimizer_switch baseline.
// MySQL 8.0-only switches (hash_join, skip_scan, prefer_ordering_index) stay off.
func mysql57OptimizerSwitches() *OptimizerSwitches {
	switches := mysql56OptimizerSwitches()
	switches.ConditionFanoutFilter = true
	switches.DerivedMerge = true
	return switches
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

// GetOptimizerSwitchesWithContext reads optimizer_switch using ctx and the MySQL 8.0 baseline.
// Returns default settings if the database query fails.
func GetOptimizerSwitchesWithContext(ctx context.Context, db *gorm.DB) *OptimizerSwitches {
	return GetOptimizerSwitchesForWithContext(ctx, db, nil)
}

// GetOptimizerSwitchesFor reads optimizer_switch and overlays only the flags
// present in the server string onto the baseline for version.
func GetOptimizerSwitchesFor(db *gorm.DB, version *util.MySQLVersion) *OptimizerSwitches {
	return GetOptimizerSwitchesForWithContext(samplingContext(nil, db), db, version)
}

// GetOptimizerSwitchesForWithContext reads optimizer_switch using ctx and overlays
// only the flags present in the server string onto the baseline for version.
func GetOptimizerSwitchesForWithContext(ctx context.Context, db *gorm.DB, version *util.MySQLVersion) *OptimizerSwitches {
	ctx, cancel := samplingContextWithTimeout(ctx, db)
	defer cancel()
	return readOptimizerSessionWithContext(ctx, db, version).switches
}

type optimizerSession struct {
	switches  *OptimizerSwitches
	heapBytes uint64
}

func readOptimizerSession(db *gorm.DB, version *util.MySQLVersion) optimizerSession {
	ctx, cancel := samplingContextWithTimeout(nil, db)
	defer cancel()
	session, _ := readOptimizerSessionWithErr(ctx, db, version)
	return session
}

func readOptimizerSessionWithContext(ctx context.Context, db *gorm.DB, version *util.MySQLVersion) optimizerSession {
	session, _ := readOptimizerSessionWithErr(ctx, db, version)
	return session
}

func readOptimizerSessionWithErr(ctx context.Context, db *gorm.DB, version *util.MySQLVersion) (optimizerSession, error) {
	settings := optimizerSession{switches: DefaultOptimizerSwitchesFor(version)}
	ctx = samplingContext(ctx, db)
	if err := ctx.Err(); err != nil {
		return settings, err
	}
	if db == nil {
		return settings, nil
	}
	var values struct {
		Switches  string `gorm:"column:optimizer_switch"`
		HeapBytes uint64 `gorm:"column:max_heap_table_size"`
	}
	const query = "SELECT @@optimizer_switch AS optimizer_switch, @@SESSION.max_heap_table_size AS max_heap_table_size"
	if err := db.WithContext(ctx).Raw(query).Scan(&values).Error; err == nil {
		applyOptimizerSwitchString(settings.switches, values.Switches)
		settings.heapBytes = values.HeapBytes
		return settings, nil
	} else if ctxErr := contextFailure(ctx, err); ctxErr != nil {
		return settings, ctxErr
	}

	// Fallback to independent per-variable queries so an unsupported variable
	// on an older or compatible server does not discard the other setting.
	var switchStr string
	if err := db.WithContext(ctx).Raw("SELECT @@optimizer_switch").Scan(&switchStr).Error; err == nil {
		applyOptimizerSwitchString(settings.switches, switchStr)
	} else if ctxErr := contextFailure(ctx, err); ctxErr != nil {
		return settings, ctxErr
	}
	var heapBytes uint64
	if err := db.WithContext(ctx).Raw("SELECT @@SESSION.max_heap_table_size").Scan(&heapBytes).Error; err == nil {
		settings.heapBytes = heapBytes
	} else if ctxErr := contextFailure(ctx, err); ctxErr != nil {
		return settings, ctxErr
	}
	return settings, nil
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
	var sawBNL, bnlVal, sawHashJoin, hashJoinVal bool

	for _, part := range parts {
		kv := splitOptSwitch(part)
		if len(kv) != 2 {
			continue
		}

		name := strings.ToLower(strings.TrimSpace(kv[0]))
		val := strings.ToLower(strings.TrimSpace(kv[1]))
		if val != "on" && val != "off" {
			continue
		}
		value := val == "on"
		if flag := semijoinSwitchNames[name]; flag != 0 && flag != SemijoinBuffer {
			switches.SemijoinKnown |= flag
			switches.SemijoinEnabled &^= flag
			if value {
				switches.SemijoinEnabled |= flag
			}
		}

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
			sawBNL, bnlVal = true, value
		case "use_invisible_indexes":
			switches.UseInvisibleIndexes = value
		case "use_index_extensions":
			switches.UseIndexExtensions = value
		case "skip_scan":
			switches.SkipScan = value
		case "hash_join":
			switches.HashJoin = value
			sawHashJoin, hashJoinVal = true, value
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
	// MySQL 8.0.20+ controls hash semijoins via block_nested_loop, while
	// MySQL 8.0.18 and 8.4 sessions may also expose hash_join directly.
	// When both appear, both must be on; when only one appears, follow it.
	if sawBNL || sawHashJoin {
		switches.SemijoinKnown |= SemijoinBuffer
		switches.SemijoinEnabled &^= SemijoinBuffer
		bufferOn := (!sawBNL || bnlVal) && (!sawHashJoin || hashJoinVal)
		if bufferOn {
			switches.SemijoinEnabled |= SemijoinBuffer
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
