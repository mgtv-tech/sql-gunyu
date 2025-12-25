package stats

import (
	"fmt"
	"math/rand"
	"time"

	"gorm.io/gorm"
)

// SamplingMethod represents the sampling algorithm to use
type SamplingMethod string

const (
	// SamplingMethodRandom uses MySQL's Random Dive algorithm
	// - Completely random selection
	// - Statistically unbiased
	// - MySQL's official approach
	SamplingMethodRandom SamplingMethod = "random"

	// SamplingMethodSystematic uses fixed-interval systematic sampling
	// - Evenly distributed intervals
	// - Predictable performance
	// - Better coverage but may be biased if data has periodicity
	SamplingMethodSystematic SamplingMethod = "systematic"
)

// SamplingIndex represents the selected index for sampling
type SamplingIndex struct {
	Name        string
	Columns     []string
	Column1     ColumnInfo
	IsComposite bool
	Priority    int // Lower is better
}

func (si *SamplingIndex) setLeadingCol(col ColumnInfo) {
	si.Column1 = col
}

func (si *SamplingIndex) LeadingColIsInt() bool {
	return si.Column1.IsInt()
}

func (si *SamplingIndex) IsCol1Float() bool {
	return si.Column1.IsFloat()
}

func (si *SamplingIndex) IsCol1Str() bool {
	return si.Column1.IsString()
}

// PageSample represents a sampled page of data
type PageSample struct {
	Rows        []map[string]interface{}
	PageNumber  int
	RecordCount int
}

const (
	// Default InnoDB page size is 16KB, which typically holds 100-200 rows for normal tables
	DefaultRowsPerPage = 100

	// MySQL uses 8 pages for transient stats, 20 for persistent stats
	// Fixed number of pages to sample (constant sampling cost)
	DefaultSamplePages = 20

	// Fixed range size for each sampling interval (rows per page)
	// This ensures consistent sampling cost regardless of table size
	DefaultSampleRangeSize = 1000
)

// selectBestIndex chooses the most suitable index for sampling
// Priority order (matching MySQL's preference):
// 1. Primary key (preferably integer)
// 2. Unique index (preferably integer)
// 3. Any index with good cardinality
func selectBestIndex(metadata *TableMetadata) *SamplingIndex {
	var bestIndex *SamplingIndex

	for indexName, indexCols := range metadata.Indexes {
		if len(indexCols) == 0 {
			continue
		}

		samplingIdx := &SamplingIndex{
			Name:        indexName,
			Columns:     make([]string, len(indexCols)),
			IsComposite: len(indexCols) > 1,
		}

		// Collect column names
		for i, col := range indexCols {
			samplingIdx.Columns[i] = col.ColumnName
		}

		// Get column info for first column
		var firstColInfo *ColumnInfo
		for _, col := range metadata.Columns {
			if col.Name == indexCols[0].ColumnName {
				firstColInfo = &col
				break
			}
		}

		if firstColInfo == nil {
			continue
		}

		// Check data type
		samplingIdx.setLeadingCol(*firstColInfo)

		// Assign priority (lower is better)
		isPrimary := indexCols[0].IsPrimary
		isUnique := indexCols[0].IsUnique

		if !samplingIdx.IsComposite {
			// Single column indexes
			if isPrimary && samplingIdx.LeadingColIsInt() {
				samplingIdx.Priority = 1
			} else if isPrimary && samplingIdx.IsCol1Float() {
				samplingIdx.Priority = 2
			} else if isPrimary && samplingIdx.IsCol1Str() {
				samplingIdx.Priority = 3
			} else if isUnique && samplingIdx.LeadingColIsInt() {
				samplingIdx.Priority = 4
			} else if isUnique && samplingIdx.IsCol1Float() {
				samplingIdx.Priority = 5
			} else if isUnique && samplingIdx.IsCol1Str() {
				samplingIdx.Priority = 6
			} else if samplingIdx.LeadingColIsInt() {
				samplingIdx.Priority = 7
			} else if samplingIdx.IsCol1Float() {
				samplingIdx.Priority = 8
			} else if samplingIdx.IsCol1Str() {
				samplingIdx.Priority = 9
			} else {
				samplingIdx.Priority = 10
			}
		} else {
			// Composite indexes - use first column
			if isPrimary {
				samplingIdx.Priority = 4
			} else if isUnique {
				samplingIdx.Priority = 6
			} else {
				samplingIdx.Priority = 11
			}
		}

		// Select best index
		if bestIndex == nil || samplingIdx.Priority < bestIndex.Priority {
			bestIndex = samplingIdx
		}
	}

	// If no index found, use first column
	if bestIndex == nil && len(metadata.Columns) > 0 {
		firstCol := metadata.Columns[0]
		bestIndex = &SamplingIndex{
			Name:        "NO_INDEX",
			Columns:     []string{firstCol.Name},
			IsComposite: false,
			Priority:    12,
		}
		bestIndex.setLeadingCol(firstCol)
	}

	return bestIndex
}

// performSampling is the main sampling function that selects the appropriate algorithm
func performSampling(db *gorm.DB, metadata *TableMetadata, samplingIndex *SamplingIndex, numPages int, method SamplingMethod) ([]PageSample, error) {
	if samplingIndex == nil {
		return nil, fmt.Errorf("no sampling index available")
	}

	tableName := fmt.Sprintf("`%s`.`%s`", metadata.Database, metadata.Table)
	indexCol := samplingIndex.Columns[0]

	totalRows := metadata.RowCount
	if totalRows == 0 {
		return nil, fmt.Errorf("table is empty")
	}

	// Get index boundaries
	minInt, maxInt, minFlt, maxFlt, err := queryColMinMax(db, tableName, samplingIndex)
	if err != nil {
		return nil, err
	}

	// Select sampling algorithm based on method
	switch method {
	case SamplingMethodRandom:
		// MySQL's Random Dive algorithm
		if samplingIndex.LeadingColIsInt() {
			return randomSamplingInteger(db, tableName, indexCol, minInt, maxInt, numPages)
		} else if samplingIndex.IsCol1Float() {
			return randomSamplingFloat(db, tableName, indexCol, minFlt, maxFlt, numPages)
		} else {
			return randomSamplingOffset(db, tableName, totalRows, numPages)
		}

	case SamplingMethodSystematic:
		// Fixed-interval systematic sampling
		if samplingIndex.LeadingColIsInt() {
			return systematicSamplingInteger(db, tableName, indexCol, minFlt, maxFlt, numPages)
		} else if samplingIndex.IsCol1Float() {
			return systematicSamplingFloat(db, tableName, indexCol, minFlt, maxFlt, numPages)
		} else {
			return systematicSamplingOffset(db, tableName, totalRows, numPages)
		}

	default:
		return nil, fmt.Errorf("unknown sampling method: %s", method)
	}
}

// performRandomDive is kept for backward compatibility
// It now calls performSampling with the Random method (MySQL default)
func performRandomDive(db *gorm.DB, metadata *TableMetadata, samplingIndex *SamplingIndex, numPages int) ([]PageSample, error) {
	return performSampling(db, metadata, samplingIndex, numPages, SamplingMethodRandom)
}

// randomSamplingInteger implements MySQL's Random Dive algorithm for integer indexes
// Algorithm: Completely random selection of starting points
// Each sample is independent and randomly chosen
func randomSamplingInteger(db *gorm.DB, tableName, indexCol string, min, max int64, numPages int) ([]PageSample, error) {
	// Convert to int64 for range calculations

	if max <= min {
		return nil, fmt.Errorf("invalid range: min=%d, max=%d", min, max)
	}

	totalRange := max - min
	pageSamples := make([]PageSample, 0, numPages)

	// Initialize random seed
	rand.Seed(time.Now().UnixNano())

	// Perform random sampling
	for i := 0; i < numPages; i++ {
		// Completely random starting point (MySQL Random Dive)
		randomStart := min + rand.Int63n(totalRange)
		end := randomStart + int64(DefaultSampleRangeSize)

		// Ensure we don't exceed max
		if end > max {
			end = max
		}

		// Fetch data in this range
		var pageRows []map[string]interface{}
		query := fmt.Sprintf("SELECT * FROM %s WHERE `%s` >= ? AND `%s` <= ? LIMIT ?",
			tableName, indexCol, indexCol)

		err := db.Raw(query, randomStart, end, DefaultSampleRangeSize).Scan(&pageRows).Error
		if err != nil {
			// Skip this sample on error
			continue
		}

		if len(pageRows) > 0 {
			pageSamples = append(pageSamples, PageSample{
				Rows:        pageRows,
				PageNumber:  i,
				RecordCount: len(pageRows),
			})
		}
	}

	return pageSamples, nil
}

// randomSamplingFloat implements MySQL's Random Dive algorithm for float indexes
// Algorithm: Completely random selection of starting points using float ranges
// Each sample is independent and randomly chosen
func randomSamplingFloat(db *gorm.DB, tableName, indexCol string, minVal, maxVal interface{}, numPages int) ([]PageSample, error) {
	// Convert to float64 for range calculations
	var min, max float64
	fmt.Sscanf(fmt.Sprintf("%v", minVal), "%f", &min)
	fmt.Sscanf(fmt.Sprintf("%v", maxVal), "%f", &max)

	if max <= min {
		return nil, fmt.Errorf("invalid range: min=%f, max=%f", min, max)
	}

	totalRange := max - min
	pageSamples := make([]PageSample, 0, numPages)

	// Initialize random seed
	rand.Seed(time.Now().UnixNano())

	// Perform random sampling
	for i := 0; i < numPages; i++ {
		// Completely random starting point (MySQL Random Dive)
		randomStart := min + rand.Float64()*totalRange
		// For floats, we use a percentage-based range (e.g., 1% of total range)
		rangeSize := totalRange * 0.01
		if rangeSize < 1.0 {
			rangeSize = 1.0
		}
		end := randomStart + rangeSize

		// Ensure we don't exceed max
		if end > max {
			end = max
		}

		// Fetch data in this range
		var pageRows []map[string]interface{}
		query := fmt.Sprintf("SELECT * FROM %s WHERE `%s` >= ? AND `%s` <= ? LIMIT ?",
			tableName, indexCol, indexCol)

		err := db.Raw(query, randomStart, end, DefaultSampleRangeSize).Scan(&pageRows).Error
		if err != nil {
			// Skip this sample on error
			continue
		}

		if len(pageRows) > 0 {
			pageSamples = append(pageSamples, PageSample{
				Rows:        pageRows,
				PageNumber:  i,
				RecordCount: len(pageRows),
			})
		}
	}

	return pageSamples, nil
}

// randomSamplingOffset implements random sampling for non-integer indexes using OFFSET
func randomSamplingOffset(db *gorm.DB, tableName string, totalRows int64, numPages int) ([]PageSample, error) {
	if totalRows == 0 {
		return nil, fmt.Errorf("table is empty")
	}

	pageSamples := make([]PageSample, 0, numPages)

	// Initialize random seed
	rand.Seed(time.Now().UnixNano())

	maxOffset := totalRows - int64(DefaultSampleRangeSize)
	if maxOffset < 0 {
		maxOffset = 0
	}

	for i := 0; i < numPages; i++ {
		// Random offset
		var offset int64
		if maxOffset > 0 {
			offset = rand.Int63n(maxOffset)
		}

		// Fetch data at this offset
		var pageRows []map[string]interface{}
		query := fmt.Sprintf("SELECT * FROM %s LIMIT ? OFFSET ?", tableName)

		err := db.Raw(query, DefaultSampleRangeSize, offset).Scan(&pageRows).Error
		if err != nil {
			continue
		}

		if len(pageRows) > 0 {
			pageSamples = append(pageSamples, PageSample{
				Rows:        pageRows,
				PageNumber:  i,
				RecordCount: len(pageRows),
			})
		}
	}

	return pageSamples, nil
}

// systematicSamplingInteger implements fixed-count systematic sampling for integer indexes
// Algorithm: Fixed number of samples (20) with dynamic step size
// step = (max - min) / num_samples
// Each sample covers a fixed range (DefaultSampleRangeSize = 1000)
func systematicSamplingInteger(db *gorm.DB, tableName, indexCol string, minVal, maxVal interface{}, numPages int) ([]PageSample, error) {
	// Convert to int64 for range calculations
	var min, max int64
	fmt.Sscanf(fmt.Sprintf("%v", minVal), "%d", &min)
	fmt.Sscanf(fmt.Sprintf("%v", maxVal), "%d", &max)

	if max <= min {
		return nil, fmt.Errorf("invalid range: min=%d, max=%d", min, max)
	}

	totalRange := max - min

	// Calculate step size: divide total range by number of samples
	// This ensures fixed sampling count regardless of table size
	step := float64(totalRange) / float64(numPages)

	pageSamples := make([]PageSample, 0, numPages)

	// Generate systematic sampling intervals
	for i := 0; i < numPages; i++ {
		// Calculate start position for this sample
		start := min + int64(float64(i)*step)
		end := start + int64(DefaultSampleRangeSize)

		// Ensure we don't exceed max
		if end > max {
			end = max
		}

		// Fetch data in this range using COUNT queries (database-side aggregation)
		var pageRows []map[string]interface{}
		query := fmt.Sprintf("SELECT * FROM %s WHERE `%s` >= ? AND `%s` <= ? LIMIT ?",
			tableName, indexCol, indexCol)

		err := db.Raw(query, start, end, DefaultSampleRangeSize).Scan(&pageRows).Error
		if err != nil {
			// Skip this interval on error
			continue
		}

		if len(pageRows) > 0 {
			pageSamples = append(pageSamples, PageSample{
				Rows:        pageRows,
				PageNumber:  i,
				RecordCount: len(pageRows),
			})
		}
	}

	return pageSamples, nil
}

// systematicSamplingFloat implements fixed-count systematic sampling for float indexes
// Algorithm: Fixed number of samples (20) with dynamic step size
// step = (max - min) / num_samples
// Each sample covers a percentage-based range
func systematicSamplingFloat(db *gorm.DB, tableName, indexCol string, minVal, maxVal interface{}, numPages int) ([]PageSample, error) {
	// Convert to float64 for range calculations
	var min, max float64
	fmt.Sscanf(fmt.Sprintf("%v", minVal), "%f", &min)
	fmt.Sscanf(fmt.Sprintf("%v", maxVal), "%f", &max)

	if max <= min {
		return nil, fmt.Errorf("invalid range: min=%f, max=%f", min, max)
	}

	totalRange := max - min

	// Calculate step size: divide total range by number of samples
	// This ensures fixed sampling count regardless of table size
	step := totalRange / float64(numPages)

	// For floats, use a percentage-based range (e.g., 1% of total range)
	rangeSize := totalRange * 0.01
	if rangeSize < 1.0 {
		rangeSize = 1.0
	}

	pageSamples := make([]PageSample, 0, numPages)

	// Generate systematic sampling intervals
	for i := 0; i < numPages; i++ {
		// Calculate start position for this sample
		start := min + float64(i)*step
		end := start + rangeSize

		// Ensure we don't exceed max
		if end > max {
			end = max
		}

		// Fetch data in this range using database-side filtering
		var pageRows []map[string]interface{}
		query := fmt.Sprintf("SELECT * FROM %s WHERE `%s` >= ? AND `%s` <= ? LIMIT ?",
			tableName, indexCol, indexCol)

		err := db.Raw(query, start, end, DefaultSampleRangeSize).Scan(&pageRows).Error
		if err != nil {
			// Skip this interval on error
			continue
		}

		if len(pageRows) > 0 {
			pageSamples = append(pageSamples, PageSample{
				Rows:        pageRows,
				PageNumber:  i,
				RecordCount: len(pageRows),
			})
		}
	}

	return pageSamples, nil
}

// systematicSamplingOffset implements fixed-count systematic sampling for non-integer indexes
// Uses OFFSET-based approach with fixed step size
func systematicSamplingOffset(db *gorm.DB, tableName string, totalRows int64, numPages int) ([]PageSample, error) {
	if totalRows == 0 {
		return nil, fmt.Errorf("table is empty")
	}

	// Calculate step size based on total rows
	step := float64(totalRows) / float64(numPages)

	pageSamples := make([]PageSample, 0, numPages)

	for i := 0; i < numPages; i++ {
		// Calculate offset for this sample
		offset := int64(float64(i) * step)

		// Ensure we don't exceed table bounds
		if offset >= totalRows {
			break
		}

		// Fetch data at this offset
		var pageRows []map[string]interface{}
		query := fmt.Sprintf("SELECT * FROM %s LIMIT ? OFFSET ?", tableName)

		err := db.Raw(query, DefaultSampleRangeSize, offset).Scan(&pageRows).Error
		if err != nil {
			continue
		}

		if len(pageRows) > 0 {
			pageSamples = append(pageSamples, PageSample{
				Rows:        pageRows,
				PageNumber:  i,
				RecordCount: len(pageRows),
			})
		}
	}

	return pageSamples, nil
}

// sampleTablePagesWithMethod orchestrates the sampling process with configurable method
func sampleTablePagesWithMethod(db *gorm.DB, metadata *TableMetadata, samplingIndex *SamplingIndex, method SamplingMethod) ([]PageSample, error) {
	// Use default number of pages (20 for persistent stats)
	numPages := DefaultSamplePages

	// Perform sampling with specified method
	pageSamples, err := performSampling(db, metadata, samplingIndex, numPages, method)
	if err != nil {
		return nil, fmt.Errorf("failed to perform sampling: %w", err)
	}

	if len(pageSamples) == 0 {
		return nil, fmt.Errorf("no pages sampled")
	}

	return pageSamples, nil
}

// flattenPageSamples converts page samples into a flat list of rows
func flattenPageSamples(pageSamples []PageSample) []map[string]interface{} {
	totalRows := 0
	for _, page := range pageSamples {
		totalRows += len(page.Rows)
	}

	allRows := make([]map[string]interface{}, 0, totalRows)
	for _, page := range pageSamples {
		allRows = append(allRows, page.Rows...)
	}

	return allRows
}
