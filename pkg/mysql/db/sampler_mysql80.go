package db

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
	"gorm.io/gorm"
)

// MySQL 8.0+ 采样逻辑
// MySQL 8.0 引入了持久化直方图统计和改进的采样算法

const (
	// MySQL 8.0 默认直方图桶数
	DefaultHistogramBuckets = 100

	// MySQL 8.0 使用更多的采样页
	MySQL80SamplePages = 100
)

// HistogramConfig holds histogram generation configuration
// In MySQL 8.0, these parameters can be configured via system variables or ANALYZE TABLE options
type HistogramConfig struct {
	// NumBuckets is the number of buckets in the histogram (default 100)
	// Corresponds to the number specified in ANALYZE TABLE ... UPDATE HISTOGRAM ON ... WITH N BUCKETS
	NumBuckets int
}

// DefaultHistogramConfig returns the default histogram configuration
// This matches MySQL 8.0's default behavior
func DefaultHistogramConfig() *HistogramConfig {
	return &HistogramConfig{
		NumBuckets: DefaultHistogramBuckets,
	}
}

// NewHistogramConfigFromDB 从 MySQL 获取特定表的直方图配置
func NewHistogramConfigFromDB(db *gorm.DB, schema, table string) *HistogramConfig {
	config := DefaultHistogramConfig()

	var result struct {
		BucketsSpecified string `gorm:"column:buckets_specified"`
		BucketsCreated   string `gorm:"buckets_created"`
	}

	query := `
		SELECT 
			HISTOGRAM->>'$."number-of-buckets-specified"' AS buckets_specified,
			JSON_LENGTH(HISTOGRAM->>'$."buckets"') AS buckets_created
		FROM information_schema.column_statistics 
		WHERE SCHEMA_NAME = ? AND TABLE_NAME = ? 
		LIMIT 1
	`

	err := db.Raw(query, schema, table).Scan(&result).Error

	if err == nil && result.BucketsSpecified != "" {
		if val, err := strconv.Atoi(result.BucketsSpecified); err == nil && val > 0 {
			config.NumBuckets = val
			return config
		}
	}

	return config
}

func queryColMinMax(db *gorm.DB, table string, index *SamplingIndex) (int64, int64, float64, float64, error) {
	var err error
	// Get index boundaries
	var minInt, maxInt int64
	var minFlt, maxFlt float64
	indexCol, quoteErr := relation.QuoteIdentifier(index.Columns[0])
	if quoteErr != nil {
		return 0, 0, 0, 0, fmt.Errorf("quote sampling index column: %w", quoteErr)
	}
	if index.LeadingColType() == ColumnDataTypeInt {
		err = db.Raw(fmt.Sprintf("SELECT MIN(%s) as min_val, MAX(%s) as max_val FROM %s",
			indexCol, indexCol, table)).Row().Scan(&minInt, &maxInt)
	} else if index.LeadingColType() == ColumnDataTypeFloat {
		err = db.Raw(fmt.Sprintf("SELECT MIN(%s) as min_val, MAX(%s) as max_val FROM %s",
			indexCol, indexCol, table)).Row().Scan(&minFlt, &maxFlt)
	} else {
	}
	if err != nil {
		return 0, 0, 0, 0, fmt.Errorf("failed to get index boundaries: %w", err)
	}
	return minInt, maxInt, minFlt, maxFlt, nil
}

// sampleTablePages80WithMethod implements MySQL 8.0+ sampling with configurable method
// Key differences from 5.7:
// 1. Samples more intervals than 5.7 (100 vs 20)
// 2. Each interval covers fixed range (1000 rows)
// 3. Can utilize persistent statistics if available
func sampleTablePages80WithMethod(db *gorm.DB, metadata *TableMeta, samplingIndex *SamplingIndex, method SamplingMethod) ([]*PageSample, error) {
	numPages := MySQL80SamplePages

	tableName, err := relation.QuoteQualified(metadata.Schema, metadata.Name)
	if err != nil {
		return nil, fmt.Errorf("quote sampling table: %w", err)
	}
	totalRows := metadata.Rows

	if totalRows == 0 {
		return nil, fmt.Errorf("table is empty")
	}

	minInt, maxInt, minFlt, maxFlt, err := queryColMinMax(db, tableName, samplingIndex)
	if err != nil {
		return nil, err
	}

	indexCol := samplingIndex.Columns[0]
	// Use specified sampling method
	switch method {
	case SamplingMethodRandom:
		if samplingIndex.LeadingColType() == ColumnDataTypeInt {
			return randomSamplingInteger(db, tableName, indexCol, minInt, maxInt, numPages)
		} else if samplingIndex.LeadingColType() == ColumnDataTypeFloat {
			return randomSamplingFloat(db, tableName, indexCol, minFlt, maxFlt, numPages)
		} else {
			return randomSamplingOffset(db, tableName, totalRows, numPages)
		}

	case SamplingMethodSystematic:
		if samplingIndex.LeadingColType() == ColumnDataTypeInt {
			return systematicSamplingInteger(db, tableName, indexCol, minInt, maxInt, numPages)
		} else if samplingIndex.LeadingColType() == ColumnDataTypeFloat {
			return systematicSamplingFloat(db, tableName, indexCol, minFlt, maxFlt, numPages)
		} else {
			return systematicSamplingOffset(db, tableName, totalRows, numPages)
		}

	default:
		return nil, fmt.Errorf("unknown sampling method: %s", method)
	}
}

// buildHistogram creates a histogram from sampled data (MySQL 8.0 feature).
// Overlapping sample ranges leave its population SamplingRate unknown.
// Automatically chooses between singleton and equi-height based on cardinality
func buildHistogram(colMeta *TableColumnMeta, pageSamples []*PageSample, config *HistogramConfig) *Histogram {
	if config == nil {
		config = DefaultHistogramConfig()
	}

	columnName := colMeta.Name

	// Collect all values
	var values []interface{}
	for _, page := range pageSamples {
		if page == nil {
			continue
		}
		for _, row := range page.Rows {
			if val, exists := sampledColumnValue(row, columnName); exists && val != nil {
				values = append(values, val)
			}
		}
	}

	if len(values) == 0 {
		return nil
	}

	// Count distinct values
	distinctValues := make(map[string]interface{})
	for _, val := range values {
		key := fmt.Sprintf("%v", val)
		if _, exists := distinctValues[key]; !exists {
			distinctValues[key] = val
		}
	}

	// Infer histogram data type from MySQL column type
	dataType := inferHistogramDataType(colMeta.DataType)

	/*
	   If the number of buckets specified is greater or equal to the number
	   of distinct values, we create a Singleton histogram. Otherwise we create
	   an equi-height histogram.
	*/
	var histogram *Histogram
	if len(distinctValues) <= config.NumBuckets {
		histogram = buildSingletonHistogram(columnName, values, distinctValues)
	} else {
		histogram = buildEquiHeightHistogram(columnName, values, config.NumBuckets)
	}

	// Set type and collation info
	if histogram != nil {
		histogram.DataType = dataType
		histogram.CharsetName = colMeta.CharacterSetName
		histogram.CollationName = colMeta.CollationName
	}

	return histogram
}

// inferHistogramDataType infers the histogram data type from MySQL column type
func inferHistogramDataType(mysqlType string) string {
	mysqlType = strings.ToLower(mysqlType)

	switch {
	// Integer types
	case strings.HasPrefix(mysqlType, "tinyint"),
		strings.HasPrefix(mysqlType, "smallint"),
		strings.HasPrefix(mysqlType, "mediumint"),
		strings.HasPrefix(mysqlType, "int"),
		strings.HasPrefix(mysqlType, "bigint"),
		strings.HasPrefix(mysqlType, "decimal"),
		strings.HasPrefix(mysqlType, "numeric"),
		strings.HasPrefix(mysqlType, "float"),
		strings.HasPrefix(mysqlType, "double"),
		strings.HasPrefix(mysqlType, "real"),
		mysqlType == "bit":
		return "numeric"

	// String types
	case strings.HasPrefix(mysqlType, "char"),
		strings.HasPrefix(mysqlType, "varchar"),
		strings.HasPrefix(mysqlType, "tinytext"),
		strings.HasPrefix(mysqlType, "text"),
		strings.HasPrefix(mysqlType, "mediumtext"),
		strings.HasPrefix(mysqlType, "longtext"),
		strings.HasPrefix(mysqlType, "enum"),
		strings.HasPrefix(mysqlType, "set"):
		return "string"

	// Binary types
	case strings.HasPrefix(mysqlType, "binary"),
		strings.HasPrefix(mysqlType, "varbinary"),
		strings.HasPrefix(mysqlType, "tinyblob"),
		strings.HasPrefix(mysqlType, "blob"),
		strings.HasPrefix(mysqlType, "mediumblob"),
		strings.HasPrefix(mysqlType, "longblob"):
		return "binary"

	// Datetime types
	case strings.HasPrefix(mysqlType, "date"),
		strings.HasPrefix(mysqlType, "datetime"),
		strings.HasPrefix(mysqlType, "timestamp"),
		strings.HasPrefix(mysqlType, "time"),
		strings.HasPrefix(mysqlType, "year"):
		return "datetime"

	// JSON type - treat as string for comparison
	case mysqlType == "json":
		return "string"

	default:
		return "numeric"
	}
}

// buildSingletonHistogram creates a singleton histogram (one bucket per distinct value)
func buildSingletonHistogram(columnName string, values []interface{}, distinctValues map[string]interface{}) *Histogram {
	// Count frequency of each value
	valueCounts := make(map[string]int)
	for _, val := range values {
		// @TODO @optimize
		key := fmt.Sprintf("%v", val)
		valueCounts[key]++
	}

	// Create buckets sorted by value
	type valueFreq struct {
		value interface{}
		count int
	}
	var sortedValues []valueFreq
	for key, val := range distinctValues {
		sortedValues = append(sortedValues, valueFreq{
			value: val,
			count: valueCounts[key],
		})
	}

	// Sort by value
	sort.Slice(sortedValues, func(i, j int) bool {
		return compareValues(sortedValues[i].value, sortedValues[j].value) < 0
	})

	// Build histogram
	histogram := &Histogram{
		ColumnName:    columnName,
		Buckets:       make([]HistogramBucket, 0, len(sortedValues)),
		HistogramType: "singleton",
	}

	cumulativeFreq := 0
	for i, vf := range sortedValues {
		cumulativeFreq += vf.count
		bucket := HistogramBucket{
			BucketNumber:  i,
			LowerBound:    vf.value,
			UpperBound:    vf.value, // Singleton: lower = upper
			Frequency:     float64(cumulativeFreq) / float64(len(values)),
			DistinctCount: 1, // Singleton: always 1
		}
		histogram.Buckets = append(histogram.Buckets, bucket)
	}

	return histogram
}

// buildEquiHeightHistogram creates an equi-height histogram
func buildEquiHeightHistogram(columnName string, values []interface{}, numBuckets int) *Histogram {
	// Build equi-height histogram
	histogram := &Histogram{
		ColumnName:    columnName,
		Buckets:       make([]HistogramBucket, 0, numBuckets),
		HistogramType: "equi-height",
	}

	// Sort values for histogram construction
	sortValues(values)

	// Calculate bucket size
	bucketSize := len(values) / numBuckets
	if bucketSize < 1 {
		bucketSize = 1
		numBuckets = len(values)
	}

	// Create buckets
	for i := 0; i < numBuckets; i++ {
		startIdx := i * bucketSize
		endIdx := startIdx + bucketSize
		if i == numBuckets-1 {
			endIdx = len(values) // Last bucket takes remaining values
		}

		if startIdx >= len(values) {
			break
		}
		if endIdx > len(values) {
			endIdx = len(values)
		}

		bucketValues := values[startIdx:endIdx]
		distinctCount := countDistinct(bucketValues)

		bucket := HistogramBucket{
			BucketNumber:  i,
			LowerBound:    bucketValues[0],
			UpperBound:    bucketValues[len(bucketValues)-1],
			Frequency:     float64(endIdx) / float64(len(values)),
			DistinctCount: distinctCount,
		}

		histogram.Buckets = append(histogram.Buckets, bucket)
	}

	return histogram
}

// sortValues sorts a slice of interface{} values
func sortValues(values []interface{}) {
	sort.Slice(values, func(i, j int) bool {
		return compareValues(values[i], values[j]) < 0
	})
}

// countDistinct counts distinct values in a slice
func countDistinct(values []interface{}) int {
	seen := make(map[string]bool)
	for _, val := range values {
		key := fmt.Sprintf("%v", val)
		seen[key] = true
	}
	return len(seen)
}

// EstimateSelectivityWithHistogram estimates selectivity using histogram (MySQL 8.0)
func EstimateSelectivityWithHistogram(histogram *Histogram, operator string, value interface{}) float64 {
	if histogram == nil || len(histogram.Buckets) == 0 {
		// Fallback to default selectivity
		return 0.1
	}

	// Handle singleton and equi-height histograms differently
	if histogram.HistogramType == "singleton" {
		return estimateSelectivitySingleton(histogram, operator, value)
	}
	return estimateSelectivityEquiHeight(histogram, operator, value)
}

// estimateSelectivitySingleton handles selectivity for singleton histograms
func estimateSelectivitySingleton(histogram *Histogram, operator string, value interface{}) float64 {
	switch operator {
	case "=":
		// For singleton histogram, find exact match
		for i, bucket := range histogram.Buckets {
			if compareValues(bucket.LowerBound, value) == 0 {
				// Found exact match
				prevFreq := 0.0
				if i > 0 {
					prevFreq = histogram.Buckets[i-1].Frequency
				}
				return bucket.Frequency - prevFreq
			}
		}
		// Value not found in histogram, return very low selectivity
		return 0.0

	case ">", ">=":
		// Sum frequencies of all buckets >= value
		selectivity := 0.0
		for i, bucket := range histogram.Buckets {
			cmp := compareValues(bucket.LowerBound, value)
			if (operator == ">" && cmp > 0) || (operator == ">=" && cmp >= 0) {
				// This bucket and all following buckets qualify
				prevFreq := 0.0
				if i > 0 {
					prevFreq = histogram.Buckets[i-1].Frequency
				}
				selectivity = 1.0 - prevFreq
				break
			}
		}
		return selectivity

	case "<", "<=":
		// Sum frequencies of all buckets <= value
		selectivity := 0.0
		for _, bucket := range histogram.Buckets {
			cmp := compareValues(bucket.LowerBound, value)
			if (operator == "<" && cmp < 0) || (operator == "<=" && cmp <= 0) {
				selectivity = bucket.Frequency
			} else {
				break
			}
		}
		return selectivity

	default:
		return 0.1 // Default selectivity
	}
}

// estimateSelectivityEquiHeight handles selectivity for equi-height histograms
func estimateSelectivityEquiHeight(histogram *Histogram, operator string, value interface{}) float64 {
	switch operator {
	case "=":
		// For equality, estimate based on bucket frequency
		bucket := findBucket(histogram, value)
		if bucket != nil {
			// Selectivity = 1 / distinct_count_in_bucket
			if bucket.DistinctCount > 0 {
				bucketSelectivity := 1.0 / float64(bucket.DistinctCount)
				// Weight by bucket frequency
				prevFreq := 0.0
				if bucket.BucketNumber > 0 {
					prevFreq = histogram.Buckets[bucket.BucketNumber-1].Frequency
				}
				bucketWeight := bucket.Frequency - prevFreq
				return bucketSelectivity * bucketWeight
			}
		}
		return 1.0 / float64(len(histogram.Buckets)*10) // Conservative estimate

	case ">", ">=":
		// For range queries, sum frequencies of qualifying buckets
		selectivity := 0.0
		for i, bucket := range histogram.Buckets {
			if compareValues(bucket.LowerBound, value) >= 0 {
				// This bucket and all following buckets qualify
				prevFreq := 0.0
				if i > 0 {
					prevFreq = histogram.Buckets[i-1].Frequency
				}
				selectivity = 1.0 - prevFreq
				break
			} else if compareValues(bucket.UpperBound, value) >= 0 {
				// Value is in this bucket, estimate partial bucket
				prevFreq := 0.0
				if i > 0 {
					prevFreq = histogram.Buckets[i-1].Frequency
				}
				bucketRange := bucket.Frequency - prevFreq
				// Assume uniform distribution within bucket
				selectivity = bucketRange * 0.5         // Conservative: assume half the bucket
				selectivity += (1.0 - bucket.Frequency) // Plus all following buckets
				break
			}
		}
		return selectivity

	case "<", "<=":
		// For less than queries
		selectivity := 0.0
		for i, bucket := range histogram.Buckets {
			if compareValues(bucket.UpperBound, value) <= 0 {
				selectivity = bucket.Frequency
			} else if compareValues(bucket.LowerBound, value) <= 0 {
				// Value is in this bucket
				prevFreq := 0.0
				if i > 0 {
					prevFreq = histogram.Buckets[i-1].Frequency
				}
				bucketRange := bucket.Frequency - prevFreq
				selectivity = prevFreq + bucketRange*0.5 // Partial bucket
				break
			} else {
				break
			}
		}
		return selectivity

	default:
		return 0.1 // Default selectivity
	}
}

// findBucket finds the histogram bucket containing the value
func findBucket(histogram *Histogram, value interface{}) *HistogramBucket {
	for i := range histogram.Buckets {
		bucket := &histogram.Buckets[i]
		if compareValues(value, bucket.LowerBound) >= 0 &&
			compareValues(value, bucket.UpperBound) <= 0 {
			return bucket
		}
	}
	return nil
}

// CalculateColumnStatsWithHistogram calculates statistics using histogram (MySQL 8.0)
func CalculateColumnStatsWithHistogram(pageSamples []*PageSample, columns []*TableColumnMeta,
	totalPages, sampledPages, rowsPerPage int64, histogramConfig *HistogramConfig) ([]*ColumnStats, map[string]*Histogram) {

	if histogramConfig == nil {
		histogramConfig = DefaultHistogramConfig()
	}

	stats := make([]*ColumnStats, 0, len(columns))
	histograms := make(map[string]*Histogram)

	for _, col := range columns {
		colStats := ColumnStats{
			Name:     col.Name,
			DataType: col.DataType,
		}

		// Build histogram for this column using the provided configuration
		histogram := buildHistogram(col, pageSamples, histogramConfig)
		if histogram != nil {
			histograms[col.NameL] = histogram
		}

		// Calculate statistics (similar to 5.7 but with histogram enhancement)
		totalNulls, observedRows := 0, 0
		globalFrequencies := make(map[string]int)
		var minVal, maxVal interface{}

		for _, page := range pageSamples {
			if page == nil {
				continue
			}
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

				valStr := fmt.Sprintf("%v", val)
				globalFrequencies[valStr]++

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

			totalNulls += pageNulls
		}

		// Extrapolating "distinct values per page" linearly makes any repeated
		// high-cardinality column look unique. Estimate unseen values from sample
		// coverage instead; this behaves like MySQL's sampled n_diff_pfx stats:
		// saturated enum domains stay small, repeated foreign keys converge to
		// their domain size, and truly unique columns approach the row count.
		totalRows := totalPages * rowsPerPage
		colStats.DistinctCount = estimateDistinctFromSampleFrequencies(globalFrequencies, totalRows)
		if col.DataTypeClass == ColumnDataTypeInt {
			colStats.DistinctCount = adjustDistinctForDenseIntegerRange(
				colStats.DistinctCount, int64(len(globalFrequencies)), minVal, maxVal, totalRows,
			)
		}

		// Bounds checking
		if colStats.DistinctCount < int64(len(globalFrequencies)) {
			colStats.DistinctCount = int64(len(globalFrequencies))
		}
		if int64(colStats.DistinctCount) > totalPages*rowsPerPage {
			colStats.DistinctCount = (totalPages * rowsPerPage)
		}

		// Calculate null count
		if observedRows == 0 {
			continue
		}
		nullRatio := float64(totalNulls) / float64(observedRows)
		colStats.NullCount = int(math.Round(nullRatio * float64(totalPages*rowsPerPage)))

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

		stats = append(stats, &colStats)
	}

	return stats, histograms
}

// estimateDistinctFromSampleFrequencies uses the Good-Turing sample coverage
// (1 - singleton/sample_rows) with a Chao-style fallback. It is deliberately
// bounded by totalRows because index cardinality cannot exceed table rows.
func estimateDistinctFromSampleFrequencies(frequencies map[string]int, totalRows int64) int64 {
	observed := int64(len(frequencies))
	if observed == 0 || totalRows <= 0 {
		return observed
	}
	var sampledRows, singletons, doubletons int64
	for _, frequency := range frequencies {
		sampledRows += int64(frequency)
		switch frequency {
		case 1:
			singletons++
		case 2:
			doubletons++
		}
	}
	return estimateDistinctFromCounts(observed, sampledRows, singletons, doubletons, totalRows)
}

func estimateDistinctFromCounts(observed, sampledRows, singletons, doubletons, totalRows int64) int64 {
	if sampledRows <= 0 || sampledRows >= totalRows || singletons == 0 {
		return minInt64DB(observed, totalRows)
	}

	coverage := 1 - float64(singletons)/float64(sampledRows)
	estimate := float64(observed)
	if coverage > 0.01 {
		estimate = math.Max(estimate, float64(observed)/coverage)
	}
	if doubletons > 0 {
		chao := float64(observed) + float64(singletons*singletons)/(2*float64(doubletons))
		estimate = math.Max(estimate, chao)
	} else {
		// A sample consisting almost entirely of singletons is indistinguishable
		// from a unique column; let the table-row bound provide the safe limit.
		estimate = float64(totalRows)
	}
	if estimate > float64(totalRows) {
		estimate = float64(totalRows)
	}
	return int64(math.Max(math.Round(estimate), float64(observed)))
}

func minInt64DB(left, right int64) int64 {
	if left < right {
		return left
	}
	return right
}

func adjustDistinctForDenseIntegerRange(estimate, observed int64, minValue, maxValue any, totalRows int64) int64 {
	minimum, minOK := integerSampleValue(minValue)
	maximum, maxOK := integerSampleValue(maxValue)
	if !minOK || !maxOK || maximum < minimum || estimate <= 0 {
		return estimate
	}
	domain := maximum - minimum + 1
	if domain <= 0 || domain > totalRows {
		return estimate
	}
	// Treat the sampled min/max range as a dense-domain correction only when at
	// least half the integer domain was observed and the coverage estimate is of
	// the same order. This corrects repeated dense foreign keys without turning
	// sparse identifiers into a contiguous domain.
	if observed*2 < domain {
		return estimate
	}
	ratio := float64(domain) / float64(estimate)
	if ratio >= 0.5 && ratio <= 1.5 {
		return domain
	}
	return estimate
}

func integerSampleValue(value any) (int64, bool) {
	switch v := value.(type) {
	case int:
		return int64(v), true
	case int8:
		return int64(v), true
	case int16:
		return int64(v), true
	case int32:
		return int64(v), true
	case int64:
		return v, true
	case uint:
		return int64(v), uint64(v) <= math.MaxInt64
	case uint8:
		return int64(v), true
	case uint16:
		return int64(v), true
	case uint32:
		return int64(v), true
	case uint64:
		return int64(v), v <= math.MaxInt64
	default:
		return 0, false
	}
}
