package db

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
)

// VirtualIndex represents a hypothetical index that doesn't exist yet
type VirtualIndex struct {
	TableO     string
	TableL     string
	Name       string
	ColumnsL   []string // lower column name
	ColumnsO   []string
	columnSet  *collections.Set[string]
	IsUnique   bool
	IsPrimary  bool
	Statistics *IndexStats
	Exist      bool
}

func (vi *VirtualIndex) ContainsColumn(columnL string) bool {
	return vi.columnSet.Exists(columnL)
}

func NewVirtualIndex(table, name string, columnO []string, stats *IndexStats) *VirtualIndex {
	columnL := make([]string, len(columnO))
	for i, col := range columnO {
		columnL[i] = strings.ToLower(col)
	}
	tableL := strings.ToLower(table)
	columnSet := collections.NewSetFromSlice(columnL)
	return &VirtualIndex{
		TableO:     table,
		TableL:     tableL,
		Name:       name,
		ColumnsL:   columnL,
		ColumnsO:   columnO,
		columnSet:  columnSet,
		IsUnique:   stats.IsUnique,
		IsPrimary:  stats.IsPrimary,
		Statistics: stats,
	}
}

func (index *VirtualIndex) GetStatistics() *IndexStats {
	if index.Statistics == nil {
		return nil
	}
	return index.Statistics
}

// CreateVirtualIndex creates a virtual index based on column statistics and sampled data
func CreateVirtualIndex(tableName string, columns []string, tableStats *TableStats, isUnique bool) (*VirtualIndex, error) {
	if len(columns) == 0 {
		return nil, fmt.Errorf("virtual index must have at least one column")
	}

	// Generate index name from table and columns
	indexName := fmt.Sprintf("idx_%s_%s", tableName, strings.Join(columns, "_"))

	// Normalize column names to lowercase for case-insensitive matching
	normalizedColumns := make([]string, len(columns))
	for i, col := range columns {
		normalizedColumns[i] = strings.ToLower(col)
	}

	var indexStats IndexStats

	// Prefer sample-based calculation for composite indexes
	// This is the MySQL-accurate approach: extract prefix combinations and deduplicate
	if tableStats != nil && len(tableStats.PageSamples) > 0 {
		indexStats = calculateIndexStatisticsFromSamples(columns, tableStats,
			tableStats.TotalRows, tableStats.TotalPages, isUnique,
		)
	} else if tableStats != nil {
		// Fallback to column-based estimation if no sample data available
		indexStats = calculateIndexStatistics(indexName, columns, tableStats, isUnique)
	}
	columnSet := collections.NewSetFromSlice(normalizedColumns)

	return &VirtualIndex{
		TableO:     tableName,
		TableL:     strings.ToLower(tableName),
		Name:       indexName,
		ColumnsO:   columns,
		ColumnsL:   normalizedColumns,
		columnSet:  columnSet,
		IsUnique:   isUnique,
		IsPrimary:  false,
		Statistics: &indexStats,
	}, nil
}

// calculateIndexStatistics estimates index statistics when no sample data is available
// This is a fallback that mimics MySQL's n_diff_pfx calculation approach:
// For composite index (a, b, c):
// - n_diff_pfx[0] = distinct count of (a)
// - n_diff_pfx[1] = distinct count of (a, b) combinations
// - n_diff_pfx[2] = distinct count of (a, b, c) combinations
//
// Without sample data, we estimate using multiplicative principle with constraints:
// - Each additional column can add at most (totalRows / previous_prefix_cardinality) new combinations
// - We apply a correlation factor to account for typical column dependencies
func calculateIndexStatistics(indexName string, columns []string, tableStats *TableStats, isUnique bool) IndexStats {

	indexStats := IndexStats{
		Name:      indexName,
		IsUnique:  isUnique,
		IsPrimary: false,
	}

	// Find column statistics for the indexed columns (for validation)
	for i, colName := range columns {
		colStat := tableStats.GetColumnStats(colName)
		if colStat != nil {
			indexStats.columnStats = append(indexStats.columnStats, colStat)
			indexStats.Columns = append(indexStats.Columns, &IndexColumn{
				Name:     colName,
				NameL:    strings.ToLower(colName),
				Position: i + 1,
			})
		} else {
			// panic  @TODO
		}
	}

	totalRows := tableStats.TotalRows

	if len(indexStats.columnStats) == 0 || totalRows == 0 {
		return indexStats
	}

	// Calculate prefix cardinalities using MySQL's n_diff_pfx approach
	indexStats.PrefixCardinalities = make([]int64, len(indexStats.columnStats))

	for i, colStat := range indexStats.columnStats {
		if i == 0 {
			// First column: n_diff_pfx[0] = distinct(a)
			indexStats.PrefixCardinalities[0] = int64(colStat.DistinctCount)
		} else {
			// Subsequent columns: estimate n_diff_pfx[i] = distinct((a, b, ..., col_i))
			//
			// MySQL approach: For each distinct value in previous prefix,
			// estimate how many distinct values the new column adds. (storage/innobase/dict/dict0stats.cc)
			//
			// Formula: n_diff_pfx[i] = n_diff_pfx[i-1] * avg_distinct_col_i_per_prefix
			// where avg_distinct_col_i_per_prefix = min(distinct(col_i), totalRows / n_diff_pfx[i-1])
			//
			// Apply correlation factor (0.7-0.9) to account for typical dependencies between columns

			prevPrefixCard := indexStats.PrefixCardinalities[i-1]
			if prevPrefixCard == 0 {
				prevPrefixCard = 1
			}

			// Maximum possible distinct values this column can contribute per previous prefix value
			maxDistinctPerPrefix := float64(totalRows) / float64(prevPrefixCard)

			// Effective distinct count for this column (capped by physical constraint)
			effectiveDistinct := math.Min(float64(colStat.DistinctCount), maxDistinctPerPrefix)

			// Apply correlation factor (0.75) to account for typical column correlations
			// This reflects that columns in composite indexes are often somewhat correlated
			correlationFactor := 0.75
			avgDistinctPerPrefix := math.Min(effectiveDistinct*correlationFactor, maxDistinctPerPrefix)

			// Calculate new prefix cardinality
			estimatedCard := float64(prevPrefixCard) * avgDistinctPerPrefix

			// Cap at totalRows (can't exceed number of rows)
			prefixCard := int64(math.Min(estimatedCard, float64(totalRows)))
			if prefixCard < prevPrefixCard {
				prefixCard = prevPrefixCard // Monotonically increasing
			}

			indexStats.PrefixCardinalities[i] = prefixCard
		}
	}

	// Set overall cardinality
	indexStats.Cardinality = indexStats.PrefixCardinalities[len(indexStats.PrefixCardinalities)-1]

	// For unique indexes
	if isUnique {
		indexStats.Cardinality = totalRows
		if len(indexStats.PrefixCardinalities) > 0 {
			indexStats.PrefixCardinalities[len(indexStats.PrefixCardinalities)-1] = totalRows
		}
	}

	// Calculate average rows per key
	if indexStats.Cardinality > 0 {
		indexStats.AvgRowsPerKey = float64(totalRows) / float64(indexStats.Cardinality)
	} else {
		indexStats.AvgRowsPerKey = float64(totalRows)
	}

	// Calculate selectivity
	indexStats.Selectivity = float64(indexStats.Cardinality) / float64(totalRows)
	if indexStats.Selectivity > 1.0 {
		indexStats.Selectivity = 1.0
	}
	indexStats.ClusterFactor, indexStats.ClusterFactorValid = estimateIndexClusterFactor(columns, tableStats.PageSamples)
	if strings.EqualFold(indexName, "PRIMARY") {
		indexStats.IsPrimary = true
		indexStats.ClusterFactor = 0
		indexStats.ClusterFactorValid = true
	}

	// TreeHeight = ceil(log(IndexPages) / log(avgFanout))
	// Assume an average B+Tree fan-out of ~100 for non-leaf (internal) pages.
	//
	// Rationale:
	//   fanout ≈ (page_size * fill_factor) / internal_entry_size
	//
	// For a typical InnoDB-like layout:
	//   page_size            ≈ 16 KB
	//   internal_entry_size  ≈ key_bytes (20~40) + child_ptr (4~8) + overhead (~8)
	//                        ≈ 40~60 bytes
	//   fill_factor          ≈ 0.6 (pages are not kept fully packed to reduce splits)
	//   InnoDB 设计时的理论填充率，预留 1/16 空间用于增长
	//   0.6 是一个保守的工程估算值
	//
	// So the theoretical fan-out is:
	//   fanout ≈ (16384 * 0.6) / 60 ≈ 160
	//
	// In the cost model we intentionally use a lower, conservative value (~100)
	// to account for larger keys (composite / varchar indexes), fragmentation,
	// and to avoid optimistic underestimation of index height and I/O cost.
	// The constant 100 is used as a conservative estimate of how many leaf pages
	//	an internal B+Tree page can reference.
	avgNonLeafFanout := 100.0

	// Estimate index pages using calculated entries per page based on index column sizes
	avgEntriesPerPage := estimateIndexEntriesPerPageFromColumnStats(indexStats.columnStats)
	indexStats.LeafPages = int64(math.Ceil(float64(totalRows) / avgEntriesPerPage))
	nonLeafPages := int64(math.Ceil(float64(indexStats.LeafPages) / avgNonLeafFanout))
	indexStats.IndexPages = indexStats.LeafPages + nonLeafPages

	// Estimate tree height
	// avgFanout models the average branching factor of internal nodes when
	// 	estimating tree height.
	// 150 is a typical average branching factor for
	//  internal B+Tree nodes, reflecting that internal pages are more compact and can
	//  point to more child pages than leaf pages.
	avgFanout := 150.0
	if indexStats.IndexPages > 0 {
		// height = ⌈log_fanout(IndexPages)⌉
		// log_fanout(IndexPages) = ln(IndexPages) / ln(fanout)
		indexStats.TreeHeight = int(math.Ceil(math.Log(float64(indexStats.IndexPages)) / math.Log(avgFanout)))
		if indexStats.TreeHeight < 1 {
			indexStats.TreeHeight = 1
		}
	} else {
		indexStats.TreeHeight = 1
	}

	return indexStats
}

// calculateIndexStatisticsFromSamples computes index statistics from actual sampled data
// This is the correct approach for composite indexes when sample data is available
// For composite index (a, b, c):
// - n_diff_pfx[0] = distinct count of (a)
// - n_diff_pfx[1] = distinct count of (a, b) combinations
// - n_diff_pfx[2] = distinct count of (a, b, c) combinations
//
// Enhancement: For single-column prefixes, prefer histogram data when available
// (especially singleton histograms) as they provide exact cardinality.
func calculateIndexStatisticsFromSamples(columns []string, tableStats *TableStats,
	totalRows, totalPages int64, isUnique bool) IndexStats {
	indexStats := IndexStats{}

	pageSamples := tableStats.PageSamples
	if len(columns) == 0 || totalRows == 0 || len(pageSamples) == 0 {
		return indexStats
	}

	sampledPages := int64(len(pageSamples))
	if sampledPages == 0 {
		sampledPages = 1
	}

	// Build column cardinality lookup for accurate single-column cardinality
	// Priority: 1. Singleton histogram (exact), 2. Column DistinctCount
	columnCard := make(map[string]int64)
	for _, col := range tableStats.Columns {
		colL := strings.ToLower(col.Name)
		// First check histogram for this column
		if hist, ok := tableStats.Histograms[col.Name]; ok && hist != nil {
			if hist.HistogramType == "singleton" {
				// Singleton histogram bucket count is exact cardinality
				columnCard[colL] = int64(len(hist.Buckets))
				continue
			}
		}
		// Fallback to column's DistinctCount
		if col.DistinctCount > 0 {
			columnCard[colL] = col.DistinctCount
		}
	}

	// Calculate cardinality for each prefix: (a), (a,b), (a,b,c)
	// Use Set (map) to deduplicate combinations from unordered sample data
	indexStats.PrefixCardinalities = make([]int64, len(columns))

	for prefixLen := 1; prefixLen <= len(columns); prefixLen++ {
		var estimatedCard int64

		// For single-column prefix, prefer histogram/column stats if available
		if prefixLen == 1 {
			colL := strings.ToLower(columns[0])
			if card, ok := columnCard[colL]; ok && card > 0 {
				estimatedCard = card
				indexStats.PrefixCardinalities[0] = estimatedCard
				continue
			}
		}

		// Count prefix combinations so unseen values can be estimated from
		// sample coverage rather than by multiplying distinct/page by pages.
		prefixFrequencies := make(map[string]int)

		// Iterate through all sampled rows
		for _, page := range pageSamples {
			for _, row := range page.Rows {
				// Extract prefix columns (a), (a,b), (a,b,c), etc.
				prefixCols := columns[:prefixLen]
				keyParts := make([]string, 0, prefixLen)

				allColsPresent := true
				for _, colName := range prefixCols {
					val, exists := row[colName]
					if !exists {
						allColsPresent = false
						break
					}
					// Convert value to string for key construction
					keyParts = append(keyParts, fmt.Sprintf("%v", val))
				}

				if allColsPresent {
					// Construct composite key: "val1|val2|val3"
					key := strings.Join(keyParts, "|")
					prefixFrequencies[key]++
				}
			}
		}

		// Observed distinct count in sampled data
		observedDistinct := int64(len(prefixFrequencies))

		// Calculate theoretical maximum cardinality for this prefix
		// by multiplying individual column cardinalities
		theoreticalMax := int64(1)
		for i := 0; i < prefixLen; i++ {
			colL := strings.ToLower(columns[i])
			if card, ok := columnCard[colL]; ok && card > 0 {
				theoreticalMax *= card
			} else {
				// Unknown cardinality, can't determine saturation
				theoreticalMax = totalRows
				break
			}
		}
		if theoreticalMax > totalRows {
			theoreticalMax = totalRows
		}

		// Saturated low-cardinality prefixes are exact. Otherwise use the same
		// coverage estimator as column statistics; linear page scaling badly
		// overestimates repeated composite keys.
		isSaturated := float64(observedDistinct) >= float64(theoreticalMax)*0.8
		if sampledPages >= totalPages || isSaturated {
			// Full or over-sampling, or saturated: use observed count directly
			// but cap at theoretical maximum
			estimatedCard = observedDistinct
			if estimatedCard > theoreticalMax {
				estimatedCard = theoreticalMax
			}
		} else {
			estimatedCard = estimateDistinctFromSampleFrequencies(prefixFrequencies, totalRows)
			if estimatedCard > theoreticalMax {
				estimatedCard = theoreticalMax
			}
		}

		// Cap at total rows (can't have more distinct values than rows)
		if estimatedCard > totalRows {
			estimatedCard = totalRows
		}
		if estimatedCard < 1 && observedDistinct > 0 {
			estimatedCard = 1
		}

		indexStats.PrefixCardinalities[prefixLen-1] = estimatedCard
	}

	// Set overall cardinality to the last prefix (full index)
	indexStats.Cardinality = indexStats.PrefixCardinalities[len(indexStats.PrefixCardinalities)-1]

	// For unique indexes, the full index cardinality should equal total rows
	if isUnique {
		indexStats.Cardinality = totalRows
		if len(indexStats.PrefixCardinalities) > 0 {
			indexStats.PrefixCardinalities[len(indexStats.PrefixCardinalities)-1] = totalRows
		}
	}

	// Calculate average rows per key
	if indexStats.Cardinality > 0 {
		indexStats.AvgRowsPerKey = float64(totalRows) / float64(indexStats.Cardinality)
	} else {
		indexStats.AvgRowsPerKey = float64(totalRows)
	}

	// Calculate selectivity (lower is more selective)
	indexStats.Selectivity = float64(indexStats.Cardinality) / float64(totalRows)
	if indexStats.Selectivity > 1.0 {
		indexStats.Selectivity = 1.0
	}
	indexStats.ClusterFactor, indexStats.ClusterFactorValid = estimateIndexClusterFactor(columns, pageSamples)

	// Estimate index pages using calculated entries per page based on index column sizes
	avgEntriesPerPage := estimateIndexEntriesPerPage(columns, pageSamples)
	indexStats.LeafPages = int64(math.Ceil(float64(totalRows) / avgEntriesPerPage))
	nonLeafPages := int64(math.Ceil(float64(indexStats.LeafPages) / 100.0))
	indexStats.IndexPages = indexStats.LeafPages + nonLeafPages

	// Estimate tree height
	avgFanout := 150.0
	if indexStats.IndexPages > 0 {
		indexStats.TreeHeight = int(math.Ceil(math.Log(float64(indexStats.IndexPages)) / math.Log(avgFanout)))
		if indexStats.TreeHeight < 1 {
			indexStats.TreeHeight = 1
		}
	} else {
		indexStats.TreeHeight = 1
	}

	return indexStats
}

type sampledIndexLocation struct {
	key  string
	page int
}

// estimateIndexClusterFactor estimates the correlation between index-key order
// and physical page order. It deliberately uses only sampled page identities;
// when the sample cannot distinguish at least two pages the value is unknown.
func estimateIndexClusterFactor(columns []string, pages []*PageSample) (float64, bool) {
	if len(columns) == 0 || len(pages) == 0 {
		return 0, false
	}
	locations := make([]sampledIndexLocation, 0)
	distinctPages := make(map[int]struct{})
	for pagePosition, page := range pages {
		if page == nil {
			continue
		}
		pageNumber := page.PageNumber
		if pageNumber == 0 {
			pageNumber = pagePosition + 1
		}
		for _, row := range page.Rows {
			parts := make([]string, 0, len(columns))
			complete := true
			for _, column := range columns {
				value, ok := row[column]
				if !ok {
					value, ok = row[strings.ToLower(column)]
				}
				if !ok {
					complete = false
					break
				}
				parts = append(parts, sortableSampleValue(value))
			}
			if complete {
				locations = append(locations, sampledIndexLocation{key: strings.Join(parts, "\x00"), page: pageNumber})
				distinctPages[pageNumber] = struct{}{}
			}
		}
	}
	if len(locations) < 3 || len(distinctPages) < 2 {
		return 0, false
	}
	sort.SliceStable(locations, func(i, j int) bool {
		if locations[i].key == locations[j].key {
			return locations[i].page < locations[j].page
		}
		return locations[i].key < locations[j].key
	})
	transitions := 0
	for i := 1; i < len(locations); i++ {
		if locations[i].page != locations[i-1].page {
			transitions++
		}
	}
	ideal := len(distinctPages) - 1
	worst := len(locations) - 1
	if worst <= ideal {
		return 0, true
	}
	factor := float64(transitions-ideal) / float64(worst-ideal)
	return math.Max(0, math.Min(factor, 1)), true
}

func sortableSampleValue(value any) string {
	text := fmt.Sprint(value)
	if raw, ok := value.([]byte); ok {
		text = string(raw)
	}
	if number, err := strconv.ParseFloat(strings.TrimSpace(text), 64); err == nil {
		bits := math.Float64bits(number)
		if bits&(uint64(1)<<63) != 0 {
			bits = ^bits
		} else {
			bits ^= uint64(1) << 63
		}
		return fmt.Sprintf("n:%016x", bits)
	}
	return "s:" + text
}

// estimateIndexEntriesPerPageFromColumnStats calculates entries per page using column statistics
// Used when sample data is not available
func estimateIndexEntriesPerPageFromColumnStats(columnStats []*ColumnStats) float64 {
	if len(columnStats) == 0 {
		return 300.0 // Fallback default
	}

	// Calculate total average key length from column stats
	var avgKeyLength float64
	for _, colStat := range columnStats {
		if colStat.AvgLength > 0 {
			avgKeyLength += colStat.AvgLength
		} else {
			// Estimate based on data type if AvgLength not available
			avgKeyLength += estimateColumnSizeByType(colStat.DataType)
		}
	}

	// InnoDB index entry size
	indexEntrySize := avgKeyLength + 6 + 5 // key + PK pointer + overhead
	if indexEntrySize < 10 {
		indexEntrySize = 10
	}

	const pageSize = 16384
	const pageOverhead = 46
	// Default value of page's entries in InnoDB is 15/16
	const fillFactor = 0.9375

	usableSpace := float64(pageSize-pageOverhead) * fillFactor
	entriesPerPage := usableSpace / indexEntrySize

	if entriesPerPage < 10 {
		entriesPerPage = 10
	}
	if entriesPerPage > 1000 {
		entriesPerPage = 1000
	}

	return entriesPerPage
}

// estimateColumnSizeByType estimates column size based on MySQL data type
func estimateColumnSizeByType(dataType string) float64 {
	dataType = strings.ToUpper(dataType)

	switch {
	case strings.HasPrefix(dataType, "TINYINT"):
		return 1
	case strings.HasPrefix(dataType, "SMALLINT"):
		return 2
	case strings.HasPrefix(dataType, "MEDIUMINT"):
		return 3
	case strings.HasPrefix(dataType, "INT"), strings.HasPrefix(dataType, "INTEGER"):
		return 4
	case strings.HasPrefix(dataType, "BIGINT"):
		return 8
	case strings.HasPrefix(dataType, "FLOAT"):
		return 4
	case strings.HasPrefix(dataType, "DOUBLE"), strings.HasPrefix(dataType, "REAL"):
		return 8
	case strings.HasPrefix(dataType, "DECIMAL"), strings.HasPrefix(dataType, "NUMERIC"):
		return 8 // Varies, use average
	case strings.HasPrefix(dataType, "DATE"):
		return 3
	case strings.HasPrefix(dataType, "TIME"):
		return 3
	case strings.HasPrefix(dataType, "DATETIME"):
		return 8
	case strings.HasPrefix(dataType, "TIMESTAMP"):
		return 4
	case strings.HasPrefix(dataType, "YEAR"):
		return 1
	case strings.HasPrefix(dataType, "CHAR"), strings.HasPrefix(dataType, "VARCHAR"):
		return 20 // Average assumption for string columns
	case strings.HasPrefix(dataType, "BINARY"), strings.HasPrefix(dataType, "VARBINARY"):
		return 20
	case strings.HasPrefix(dataType, "ENUM"):
		return 2
	case strings.HasPrefix(dataType, "SET"):
		return 8
	default:
		return 20 // Default for unknown types
	}
}

// estimateIndexEntriesPerPage calculates the average number of index entries per page
// based on the index columns and sampled data
func estimateIndexEntriesPerPage(columns []string, pageSamples []*PageSample) float64 {
	if len(columns) == 0 || len(pageSamples) == 0 {
		return 300.0 // Fallback default
	}

	// Calculate average key length from sampled data
	var totalKeySize int64
	var rowCount int64

	for _, page := range pageSamples {
		for _, row := range page.Rows {
			var entrySize int64
			allColsPresent := true

			for _, colName := range columns {
				val, exists := row[colName]
				if !exists {
					allColsPresent = false
					break
				}
				entrySize += int64(estimateValueSize(val))
			}

			if allColsPresent {
				totalKeySize += entrySize
				rowCount++
			}
		}
	}

	if rowCount == 0 {
		return 300.0 // Fallback default
	}

	avgKeyLength := float64(totalKeySize) / float64(rowCount)

	// InnoDB index entry size:
	// - Key columns: avgKeyLength
	// - Primary key pointer: ~6 bytes (for secondary indexes)
	// - Record header overhead: ~5 bytes
	indexEntrySize := avgKeyLength + 6 + 5
	if indexEntrySize < 10 {
		indexEntrySize = 10 // Minimum entry size
	}

	// InnoDB page layout:
	// - Page size: 16KB (default)
	// - Page overhead: 38 bytes header + 8 bytes trailer = 46 bytes
	// - Fill factor: ~93.75% (15/16, InnoDB keeps 1/16 free)
	const pageSize = 16384
	const pageOverhead = 46
	const fillFactor = 0.9375

	usableSpace := float64(pageSize-pageOverhead) * fillFactor
	entriesPerPage := usableSpace / indexEntrySize

	// Ensure reasonable bounds
	if entriesPerPage < 10 {
		entriesPerPage = 10
	}
	if entriesPerPage > 1000 {
		entriesPerPage = 1000
	}

	return entriesPerPage
}

// estimateValueSize estimates the storage size of a value in bytes
// This is used to calculate index entry sizes
func estimateValueSize(val interface{}) int {
	if val == nil {
		return 0
	}

	switch v := val.(type) {
	case bool:
		return 1
	case int8, uint8:
		return 1
	case int16, uint16:
		return 2
	case int32, uint32, float32:
		return 4
	case int, int64, uint, uint64, float64:
		return 8
	case string:
		return len(v)
	case []byte:
		return len(v)
	default:
		// For unknown types, use string representation length
		return len(fmt.Sprintf("%v", val))
	}
}
