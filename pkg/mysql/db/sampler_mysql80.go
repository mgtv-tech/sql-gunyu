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

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"gorm.io/gorm"
)

var errEmptySamplingBounds = errors.New("sampling index has no non-null boundaries")

// MySQL 8.0+ 采样逻辑
// MySQL 8.0 引入了持久化直方图统计和改进的采样算法

const (
	// MySQL 8.0 默认直方图桶数
	DefaultHistogramBuckets = 100

	// MySQL80SamplePages is the number of application sampling windows for MySQL 8.0+.
	// Together with DefaultSampleRangeSize, it stays within DefaultMaxSampledRows.
	MySQL80SamplePages = 20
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
	return NewHistogramConfigFromDBWithContext(samplingContext(nil, db), db, schema, table)
}

// NewHistogramConfigFromDBWithContext loads histogram configuration for schema.table
// using ctx (falling back to DefaultSamplingTimeout when ctx has no deadline).
func NewHistogramConfigFromDBWithContext(ctx context.Context, db *gorm.DB, schema, table string) *HistogramConfig {
	ctx, cancel := samplingContextWithTimeout(ctx, db)
	defer cancel()
	config, _ := queryHistogramConfigFromDB(ctx, db, schema, table)
	if config == nil {
		return DefaultHistogramConfig()
	}
	return config
}

func queryHistogramConfigFromDB(ctx context.Context, db *gorm.DB, schema, table string) (*HistogramConfig, error) {
	config := DefaultHistogramConfig()
	ctx = samplingContext(ctx, db)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if db == nil {
		return config, nil
	}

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

	err := db.WithContext(ctx).Raw(query, schema, table).Scan(&result).Error
	if err != nil {
		if ctxErr := contextFailure(ctx, err); ctxErr != nil {
			return nil, ctxErr
		}
		return config, nil
	}

	if result.BucketsSpecified != "" {
		if val, err := strconv.Atoi(result.BucketsSpecified); err == nil && val > 0 {
			config.NumBuckets = val
			return config, nil
		}
	}

	return config, nil
}

type samplingBounds struct {
	minInt   int64
	maxInt   int64
	minUint  uint64
	maxUint  uint64
	isUint64 bool
	minFlt   float64
	maxFlt   float64
}

func parseBoundInt64(raw any) (int64, bool, error) {
	switch v := raw.(type) {
	case int64:
		return v, true, nil
	case int:
		return int64(v), true, nil
	case int32:
		return int64(v), true, nil
	case int16:
		return int64(v), true, nil
	case int8:
		return int64(v), true, nil
	case uint64:
		if v > math.MaxInt64 {
			return 0, false, nil
		}
		return int64(v), true, nil
	case uint:
		if uint64(v) > math.MaxInt64 {
			return 0, false, nil
		}
		return int64(v), true, nil
	case uint32:
		return int64(v), true, nil
	case uint16:
		return int64(v), true, nil
	case uint8:
		return int64(v), true, nil
	case []byte:
		s := strings.TrimSpace(string(v))
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n, true, nil
		} else if errors.Is(err, strconv.ErrRange) {
			if _, uerr := strconv.ParseUint(s, 10, 64); uerr == nil {
				return 0, false, nil
			}
			return 0, false, err
		} else {
			return 0, false, err
		}
	case string:
		s := strings.TrimSpace(v)
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n, true, nil
		} else if errors.Is(err, strconv.ErrRange) {
			if _, uerr := strconv.ParseUint(s, 10, 64); uerr == nil {
				return 0, false, nil
			}
			return 0, false, err
		} else {
			return 0, false, err
		}
	default:
		return 0, false, fmt.Errorf("unsupported integer bound type %T", raw)
	}
}

func parseBoundUint64(raw any) (uint64, error) {
	switch v := raw.(type) {
	case uint64:
		return v, nil
	case uint:
		return uint64(v), nil
	case uint32:
		return uint64(v), nil
	case uint16:
		return uint64(v), nil
	case uint8:
		return uint64(v), nil
	case int64:
		if v < 0 {
			return 0, fmt.Errorf("negative unsigned bound: %d", v)
		}
		return uint64(v), nil
	case int:
		if v < 0 {
			return 0, fmt.Errorf("negative unsigned bound: %d", v)
		}
		return uint64(v), nil
	case []byte:
		return strconv.ParseUint(strings.TrimSpace(string(v)), 10, 64)
	case string:
		return strconv.ParseUint(strings.TrimSpace(v), 10, 64)
	default:
		return 0, fmt.Errorf("unsupported unsigned integer bound type %T", raw)
	}
}

func queryColMinMax(ctx context.Context, db *gorm.DB, table string, index *SamplingIndex) (int64, int64, float64, float64, error) {
	b, err := queryColMinMaxBounds(ctx, db, table, index)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	return b.minInt, b.maxInt, b.minFlt, b.maxFlt, nil
}

func queryColMinMaxBounds(ctx context.Context, db *gorm.DB, table string, index *SamplingIndex) (samplingBounds, error) {
	var zero samplingBounds
	ctx = samplingContext(ctx, db)
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if index == nil || len(index.Columns) == 0 || index.Column1 == nil {
		return zero, fmt.Errorf("sampling index is missing leading column")
	}
	if index.isUnindexed() {
		return zero, nil
	}
	indexCol, quoteErr := relation.QuoteIdentifier(index.Columns[0])
	if quoteErr != nil {
		return zero, fmt.Errorf("quote sampling index column: %w", quoteErr)
	}
	colType := index.LeadingColType()
	if colType != ColumnDataTypeInt && colType != ColumnDataTypeFloat {
		return zero, nil
	}
	if db == nil {
		return zero, fmt.Errorf("sampling database handle is nil")
	}

	query := fmt.Sprintf("SELECT MIN(%s) as min_val, MAX(%s) as max_val FROM %s", indexCol, indexCol, table)
	tx := db.WithContext(ctx).Raw(query)
	row := tx.Row()
	if row == nil {
		if ctxErr := contextFailure(ctx, tx.Error); ctxErr != nil {
			return zero, ctxErr
		}
		if tx.Error != nil {
			return zero, fmt.Errorf("failed to get index boundaries: %w", tx.Error)
		}
		return zero, fmt.Errorf("failed to get index boundaries: empty row handle")
	}

	switch colType {
	case ColumnDataTypeInt:
		var minRaw, maxRaw any
		if err := row.Scan(&minRaw, &maxRaw); err != nil {
			if ctxErr := contextFailure(ctx, err); ctxErr != nil {
				return zero, ctxErr
			}
			return zero, fmt.Errorf("failed to get index boundaries: %w", err)
		}
		if minRaw == nil || maxRaw == nil {
			return zero, errEmptySamplingBounds
		}
		minInt, minFits, err := parseBoundInt64(minRaw)
		if err != nil {
			return zero, fmt.Errorf("failed to get index boundaries: %w", err)
		}
		maxInt, maxFits, err := parseBoundInt64(maxRaw)
		if err != nil {
			return zero, fmt.Errorf("failed to get index boundaries: %w", err)
		}
		if minFits && maxFits {
			return samplingBounds{minInt: minInt, maxInt: maxInt}, nil
		}
		minUint, err := parseBoundUint64(minRaw)
		if err != nil {
			return zero, fmt.Errorf("failed to get index boundaries: %w", err)
		}
		maxUint, err := parseBoundUint64(maxRaw)
		if err != nil {
			return zero, fmt.Errorf("failed to get index boundaries: %w", err)
		}
		return samplingBounds{minUint: minUint, maxUint: maxUint, isUint64: true}, nil

	case ColumnDataTypeFloat:
		var minVal, maxVal sql.NullFloat64
		if err := row.Scan(&minVal, &maxVal); err != nil {
			if ctxErr := contextFailure(ctx, err); ctxErr != nil {
				return zero, ctxErr
			}
			return zero, fmt.Errorf("failed to get index boundaries: %w", err)
		}
		if !minVal.Valid || !maxVal.Valid {
			return zero, errEmptySamplingBounds
		}
		if math.IsNaN(minVal.Float64) || math.IsInf(minVal.Float64, 0) ||
			math.IsNaN(maxVal.Float64) || math.IsInf(maxVal.Float64, 0) {
			return zero, fmt.Errorf("non-finite float index boundaries: min=%v max=%v", minVal.Float64, maxVal.Float64)
		}
		return samplingBounds{minFlt: minVal.Float64, maxFlt: maxVal.Float64}, nil
	}
	return zero, nil
}

// sampleTablePages80WithMethod implements MySQL 8.0+ sampling with configurable method.
// Samples up to MySQL80SamplePages intervals (each up to DefaultSampleRangeSize rows,
// capped at DefaultMaxSampledRows total rows) and follows the same empty-sample
// contract as MySQL 5.7 sampling: empty tables (Rows <= 0), all-NULL / empty
// MIN/MAX bounds (errEmptySamplingBounds), and zero sampled rows degrade cleanly
// to (nil, nil) so catalog-only metadata remains available.
func sampleTablePages80WithMethod(ctx context.Context, db *gorm.DB, metadata *TableMeta, samplingIndex *SamplingIndex, method SamplingMethod) ([]*PageSample, error) {
	pageSamples, err := performSampling(ctx, db, metadata, samplingIndex, MySQL80SamplePages, method)
	if err != nil {
		return nil, err
	}
	if len(pageSamples) == 0 {
		return nil, nil
	}
	return pageSamples, nil
}

// buildHistogram creates a histogram from sampled data (MySQL 8.0 feature).
// Overlapping sample ranges leave its population SamplingRate unknown.
// Automatically chooses between singleton and equi-height based on cardinality
func buildHistogram(colMeta *TableColumnMeta, pageSamples []*PageSample, config *HistogramConfig) *Histogram {
	if config == nil {
		config = DefaultHistogramConfig()
	}

	columnName := colMeta.Name

	// Collect all observed values (tracking NULL rows in totalObserved so
	// bucket frequencies represent unconditional full-table probabilities).
	var values []interface{}
	totalObserved := 0
	for _, page := range pageSamples {
		if page == nil {
			continue
		}
		for _, row := range page.Rows {
			val, exists := sampledColumnValue(row, columnName)
			if !exists {
				continue
			}
			totalObserved++
			if val != nil {
				values = append(values, val)
			}
		}
	}

	if len(values) == 0 || totalObserved == 0 {
		return nil
	}

	// Count distinct values
	distinctValues := make(map[string]interface{})
	for _, val := range values {
		key := histogramValueKey(val)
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
		histogram = buildSingletonHistogram(columnName, values, distinctValues, totalObserved)
	} else {
		histogram = buildEquiHeightHistogram(columnName, values, config.NumBuckets, totalObserved)
	}

	// Set type, null fraction, and collation info
	if histogram != nil {
		histogram.NullValuesFraction = float64(totalObserved-len(values)) / float64(totalObserved)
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

// histogramValueKey converts a sampled column value into a canonical map key
// without formatting []byte slices as space-delimited decimal byte arrays.
func histogramValueKey(val any) string {
	switch v := val.(type) {
	case string:
		return "s:" + v
	case []byte:
		return "s:" + string(v)
	case int64:
		return "i:" + strconv.FormatInt(v, 10)
	case int:
		return "i:" + strconv.FormatInt(int64(v), 10)
	case uint64:
		return "u:" + strconv.FormatUint(v, 10)
	case float64:
		return "f:" + strconv.FormatFloat(v, 'g', -1, 64)
	case float32:
		return "f:" + strconv.FormatFloat(float64(v), 'g', -1, 32)
	case bool:
		if v {
			return "b:1"
		}
		return "b:0"
	default:
		return fmt.Sprintf("%T:%v", val, val)
	}
}

// buildSingletonHistogram creates a singleton histogram (one bucket per distinct value).
// Bucket cumulative frequencies are normalized over totalObserved (including NULL rows).
func buildSingletonHistogram(columnName string, values []interface{}, distinctValues map[string]interface{}, totalObserved int) *Histogram {
	if totalObserved < len(values) {
		totalObserved = len(values)
	}
	// Count frequency of each value
	valueCounts := make(map[string]int)
	for _, val := range values {
		key := histogramValueKey(val)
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
			Frequency:     float64(cumulativeFreq) / float64(totalObserved),
			DistinctCount: 1, // Singleton: always 1
		}
		histogram.Buckets = append(histogram.Buckets, bucket)
	}

	return histogram
}

// buildEquiHeightHistogram creates an equi-height histogram.
// Bucket cumulative frequencies are normalized over totalObserved (including NULL rows).
func buildEquiHeightHistogram(columnName string, values []interface{}, numBuckets int, totalObserved int) *Histogram {
	if totalObserved < len(values) {
		totalObserved = len(values)
	}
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
			Frequency:     float64(endIdx) / float64(totalObserved),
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
		seen[histogramValueKey(val)] = true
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
		// Sum frequencies of all buckets >= value (bounded by total non-NULL mass)
		totalFreq := histogram.NonNullMass()
		selectivity := 0.0
		for i, bucket := range histogram.Buckets {
			cmp := compareValues(bucket.LowerBound, value)
			if (operator == ">" && cmp > 0) || (operator == ">=" && cmp >= 0) {
				// This bucket and all following buckets qualify
				prevFreq := 0.0
				if i > 0 {
					prevFreq = histogram.Buckets[i-1].Frequency
				}
				selectivity = math.Max(totalFreq-prevFreq, 0)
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
		// For range queries, sum frequencies of qualifying buckets (bounded by non-NULL mass)
		totalFreq := histogram.NonNullMass()
		selectivity := 0.0
		for i, bucket := range histogram.Buckets {
			if compareValues(bucket.LowerBound, value) >= 0 {
				// This bucket and all following buckets qualify
				prevFreq := 0.0
				if i > 0 {
					prevFreq = histogram.Buckets[i-1].Frequency
				}
				selectivity = math.Max(totalFreq-prevFreq, 0)
				break
			} else if compareValues(bucket.UpperBound, value) >= 0 {
				// Value is in this bucket, estimate partial bucket
				prevFreq := 0.0
				if i > 0 {
					prevFreq = histogram.Buckets[i-1].Frequency
				}
				bucketRange := bucket.Frequency - prevFreq
				// Assume uniform distribution within bucket
				selectivity = bucketRange * 0.5                        // Conservative: assume half the bucket
				selectivity += math.Max(totalFreq-bucket.Frequency, 0) // Plus all following buckets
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

// provenMinTableRows returns the tightest lower bound on total table rows that
// holds even when multiple PageSamples overlap:
//   - every individual PageSample comes from a single scan, so the table has at
//     least maxPageObserved rows and at least maxPageNulls NULL rows;
//   - distinct non-NULL values form a set union across all windows, and NULL
//     rows are disjoint from non-NULL rows, so the table also has at least
//     observedDistinct + maxPageNulls rows.
//
// Summing observed rows across windows is intentionally not used as a lower
// bound because overlapping windows repeat the same physical rows.
func provenMinTableRows(maxPageObserved, maxPageNulls, observedDistinct int64) int64 {
	minRows := maxPageObserved
	if distinctPlusNulls := observedDistinct + maxPageNulls; distinctPlusNulls > minRows {
		minRows = distinctPlusNulls
	}
	return minRows
}

// CalculateColumnStatsWithHistogram calculates statistics using histogram (MySQL 8.0)
func CalculateColumnStatsWithHistogram(pageSamples []*PageSample, columns []*TableColumnMeta,
	totalPages, sampledPages, rowsPerPage int64, histogramConfig *HistogramConfig) ([]*ColumnStats, map[string]*Histogram) {
	return calculateColumnStatsWithHistogramForRows(pageSamples, columns, totalPages*rowsPerPage, histogramConfig)
}

func calculateColumnStatsWithHistogramForRows(pageSamples []*PageSample, columns []*TableColumnMeta,
	estimatedTotalRows int64, histogramConfig *HistogramConfig) ([]*ColumnStats, map[string]*Histogram) {

	if histogramConfig == nil {
		histogramConfig = DefaultHistogramConfig()
	}
	if estimatedTotalRows < 0 {
		estimatedTotalRows = 0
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
		maxPageObserved, maxPageNulls := 0, 0
		globalFrequencies := make(map[string]int)
		var minVal, maxVal interface{}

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

		// Extrapolating "distinct values per page" linearly makes any repeated
		// high-cardinality column look unique. Estimate unseen values from sample
		// coverage instead; this behaves like MySQL's sampled n_diff_pfx stats:
		// saturated enum domains stay small, repeated foreign keys converge to
		// their domain size, and truly unique columns approach the row count.
		// Bound by max(estimatedTotalRows, provenMinRows) so a lagging TABLE_ROWS
		// estimate never truncates observed single-window rows or distinct values,
		// without treating summed overlapping observations as a table-row floor.
		observedDistinct, nonNullSampledRows, singletons, doubletons := sampleFrequencyCounts(globalFrequencies)
		colStats.observedRows = int64(observedRows)
		colStats.observedNulls = int64(totalNulls)
		colStats.observedDistinct = observedDistinct
		colStats.sampleSingletons = singletons
		provenMinRows := provenMinTableRows(int64(maxPageObserved), int64(maxPageNulls), observedDistinct)
		rowBound := estimatedTotalRows
		if rowBound < provenMinRows {
			rowBound = provenMinRows
		}
		// Calculate null count first so non-NULL distinct estimation is bounded
		// by the non-NULL population (rowBound - NullCount), never exceeding the
		// number of non-NULL rows in the table.
		nullRatio := float64(totalNulls) / float64(observedRows)
		colStats.NullCount = int(math.Round(nullRatio * float64(rowBound)))

		if observedDistinct > 0 {
			nonNullRowBound := rowBound - int64(colStats.NullCount)
			if nonNullRowBound < observedDistinct {
				nonNullRowBound = observedDistinct
			}
			colStats.DistinctCount = estimateDistinctFromCounts(observedDistinct, nonNullSampledRows, singletons, doubletons, nonNullRowBound)
			if col.GetType() == ColumnDataTypeInt {
				colStats.DistinctCount = adjustDistinctForDenseIntegerRange(
					colStats.DistinctCount, observedDistinct, minVal, maxVal, nonNullRowBound,
				)
			}

			// Bounds checking
			if colStats.DistinctCount < observedDistinct {
				colStats.DistinctCount = observedDistinct
			}
			if colStats.DistinctCount > nonNullRowBound {
				colStats.DistinctCount = nonNullRowBound
			}
		}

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

func sampleFrequencyCounts(frequencies map[string]int) (observed, sampledRows, singletons, doubletons int64) {
	observed = int64(len(frequencies))
	for _, frequency := range frequencies {
		sampledRows += int64(frequency)
		switch frequency {
		case 1:
			singletons++
		case 2:
			doubletons++
		}
	}
	return observed, sampledRows, singletons, doubletons
}

// estimateDistinctFromSampleFrequencies uses the finite-population
// without-replacement Chao-Lin (2012) estimator. It is deliberately bounded
// to [observed, totalRows] because cardinality cannot exceed population rows.
func estimateDistinctFromSampleFrequencies(frequencies map[string]int, totalRows int64) int64 {
	observed, sampledRows, singletons, doubletons := sampleFrequencyCounts(frequencies)
	if observed == 0 || totalRows <= 0 {
		return 0
	}
	return estimateDistinctFromCounts(observed, sampledRows, singletons, doubletons, totalRows)
}

func estimateDistinctFromCounts(observed, sampledRows, singletons, doubletons, totalRows int64) int64 {
	if observed <= 0 || totalRows <= 0 {
		return 0
	}
	if sampledRows <= 0 || sampledRows >= totalRows || singletons == 0 {
		return minInt64DB(observed, totalRows)
	}

	f1 := float64(singletons)
	f2 := float64(doubletons)
	n := float64(sampledRows)
	qRatio := n / float64(totalRows-sampledRows)
	coverage := 1.0 - f1/n

	nFactor := 1.0
	if n > 1.0 {
		nFactor = n / (n - 1.0)
	}

	var estimate float64
	switch {
	case doubletons > 0:
		estimate = float64(observed) + (f1*f1)/(nFactor*2.0*f2+qRatio*f1)
	case coverage <= 0.01:
		// A sample consisting almost entirely of singletons approaches the
		// finite-population bound under WOR Chao-Lin.
		estimate = float64(observed) + (f1*f1)/(qRatio*f1)
	default:
		// Bias-corrected WOR Chao-Lin for f2 == 0 with high sample coverage:
		// a lone rare value in a saturated sample must not jump to totalRows.
		if singletons <= 1 {
			estimate = float64(observed)
		} else {
			estimate = float64(observed) + (f1*(f1-1.0))/(nFactor*2.0+qRatio*(f1-1.0))
		}
	}
	if math.IsNaN(estimate) || math.IsInf(estimate, 0) {
		return minInt64DB(observed, totalRows)
	}
	if estimate < float64(observed) {
		estimate = float64(observed)
	}
	if estimate > float64(totalRows) {
		estimate = float64(totalRows)
	}
	return int64(math.Round(estimate))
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
