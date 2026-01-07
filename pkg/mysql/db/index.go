package db

import (
	"fmt"
	"math"
	"strings"
)

// VirtualIndex represents a hypothetical index that doesn't exist yet
type VirtualIndex struct {
	Table      string
	Name       string
	Columns    []string
	IsUnique   bool
	IsPrimary  bool
	Statistics IndexStatistics
}

// IndexStatistics contains statistical information about an index
type IndexStatistics struct {
	Cardinality         int64   // Estimated number of distinct values (full index)
	PrefixCardinalities []int64 // Cardinality for each prefix: (a), (a,b), (a,b,c), etc.
	AvgRowsPerKey       float64 // Average number of rows per distinct key value
	IndexPages          int64   // Estimated number of index pages
	LeafPages           int64   // Estimated number of leaf pages
	TreeHeight          int     // Estimated B-tree height
	Selectivity         float64 // Selectivity ratio (0-1, lower means more selective)
}

// CreateVirtualIndex creates a virtual index based on column statistics and sampled data
func CreateVirtualIndex(name string, columns []string, tableStats *TableStats, isUnique bool) (*VirtualIndex, error) {
	if len(columns) == 0 {
		return nil, fmt.Errorf("virtual index must have at least one column")
	}
	if len(name) == 0 {
		name = fmt.Sprintf("idx_%s", strings.Join(columns, "_"))
	}

	// Find column statistics for the indexed columns (for validation)
	var columnStats []*ColumnStats
	for _, colName := range columns {
		found := false
		for _, colStat := range tableStats.Columns {
			if colStat.Name == colName {
				columnStats = append(columnStats, colStat)
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("column %s not found in table statistics", colName)
		}
	}

	var indexStats IndexStatistics

	// Prefer sample-based calculation for composite indexes
	// This is the MySQL-accurate approach: extract prefix combinations and deduplicate
	if len(tableStats.PageSamples) > 0 && len(columns) > 0 {
		indexStats = calculateIndexStatisticsFromSamples(columns, tableStats.PageSamples,
			tableStats.TotalRows, tableStats.TotalPages, isUnique,
		)
	} else {
		// Fallback to column-based estimation if no sample data available
		indexStats = calculateIndexStatistics(columnStats, tableStats, isUnique)
	}

	return &VirtualIndex{
		Name:       name,
		Columns:    columns,
		IsUnique:   isUnique,
		IsPrimary:  false,
		Statistics: indexStats,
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
func calculateIndexStatistics(columnStats []*ColumnStats, tableStats *TableStats, isUnique bool) IndexStatistics {
	indexStats := IndexStatistics{}
	totalRows := tableStats.TotalRows

	if len(columnStats) == 0 || totalRows == 0 {
		return indexStats
	}

	// Calculate prefix cardinalities using MySQL's n_diff_pfx approach
	indexStats.PrefixCardinalities = make([]int64, len(columnStats))

	for i, colStat := range columnStats {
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
	avgEntriesPerPage := estimateIndexEntriesPerPageFromColumnStats(columnStats)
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
func calculateIndexStatisticsFromSamples(columns []string, pageSamples []*PageSample,
	totalRows, totalPages int64, isUnique bool) IndexStatistics {
	indexStats := IndexStatistics{}

	if len(columns) == 0 || totalRows == 0 || len(pageSamples) == 0 {
		return indexStats
	}

	sampledPages := int64(len(pageSamples))
	if sampledPages == 0 {
		sampledPages = 1
	}

	// Calculate cardinality for each prefix: (a), (a,b), (a,b,c)
	// Use Set (map) to deduplicate combinations from unordered sample data
	indexStats.PrefixCardinalities = make([]int64, len(columns))

	// @TODO @Optimization
	for prefixLen := 1; prefixLen <= len(columns); prefixLen++ {
		// Create a set to store distinct prefix combinations
		distinctSet := make(map[string]struct{})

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
					distinctSet[key] = struct{}{}
				}
			}
		}

		// Observed distinct count in sampled data
		observedDistinct := int64(len(distinctSet))

		// Apply MySQL's extrapolation formula:
		// estimated_cardinality = observed_distinct * (total_pages / sampled_pages)
		estimatedCard := observedDistinct * totalPages / sampledPages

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
