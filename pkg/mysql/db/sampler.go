package db

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"math/rand"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"gorm.io/gorm"
)

var samplingSeedSeq atomic.Int64

func newSamplingRNG() *rand.Rand {
	seq := samplingSeedSeq.Add(1)
	return rand.New(rand.NewSource(time.Now().UnixNano() ^ (seq * 0x517cc1b727220a95)))
}

func parseSamplingInt64(val any) (int64, error) {
	switch v := val.(type) {
	case int:
		return int64(v), nil
	case int8:
		return int64(v), nil
	case int16:
		return int64(v), nil
	case int32:
		return int64(v), nil
	case int64:
		return v, nil
	case uint:
		if uint64(v) > math.MaxInt64 {
			return 0, fmt.Errorf("integer sampling bound %d overflows int64", v)
		}
		return int64(v), nil
	case uint8:
		return int64(v), nil
	case uint16:
		return int64(v), nil
	case uint32:
		return int64(v), nil
	case uint64:
		if v > math.MaxInt64 {
			return 0, fmt.Errorf("integer sampling bound %d overflows int64", v)
		}
		return int64(v), nil
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("parse integer sampling bound %q: %w", v, err)
		}
		return parsed, nil
	case []byte:
		parsed, err := strconv.ParseInt(strings.TrimSpace(string(v)), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("parse integer sampling bound %q: %w", string(v), err)
		}
		return parsed, nil
	default:
		parsed, err := strconv.ParseInt(strings.TrimSpace(fmt.Sprintf("%v", val)), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("parse integer sampling bound %v: %w", val, err)
		}
		return parsed, nil
	}
}

func parseSamplingFloat64(val any) (float64, error) {
	var out float64
	switch v := val.(type) {
	case float64:
		out = v
	case float32:
		out = float64(v)
	case int:
		out = float64(v)
	case int8:
		out = float64(v)
	case int16:
		out = float64(v)
	case int32:
		out = float64(v)
	case int64:
		out = float64(v)
	case uint:
		out = float64(v)
	case uint8:
		out = float64(v)
	case uint16:
		out = float64(v)
	case uint32:
		out = float64(v)
	case uint64:
		out = float64(v)
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 0, fmt.Errorf("parse float sampling bound %q: %w", v, err)
		}
		out = parsed
	case []byte:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(string(v)), 64)
		if err != nil {
			return 0, fmt.Errorf("parse float sampling bound %q: %w", string(v), err)
		}
		out = parsed
	default:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprintf("%v", val)), 64)
		if err != nil {
			return 0, fmt.Errorf("parse float sampling bound %v: %w", val, err)
		}
		out = parsed
	}
	if math.IsNaN(out) || math.IsInf(out, 0) {
		return 0, fmt.Errorf("non-finite float sampling bound: %v", val)
	}
	return out, nil
}

func samplingContext(ctx context.Context, db *gorm.DB) context.Context {
	if ctx != nil {
		return ctx
	}
	if db != nil && db.Statement != nil && db.Statement.Context != nil {
		return db.Statement.Context
	}
	return context.Background()
}

func samplingContextWithTimeout(ctx context.Context, db *gorm.DB) (context.Context, context.CancelFunc) {
	ctx = samplingContext(ctx, db)
	if ctx.Err() != nil {
		return ctx, func() {}
	}
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, func() {}
	}
	timeout := time.Duration(defaultSamplingTimeout.Load())
	if timeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, timeout)
}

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

const noIndexSamplingName = "NO_INDEX"

// SamplingIndex represents the selected index for sampling
type SamplingIndex struct {
	Name        string
	Columns     []string
	Column1     *TableColumnMeta
	IsComposite bool
	Priority    int // Lower is better
	unindexed   bool
}

func (si *SamplingIndex) isUnindexed() bool {
	return si == nil || si.unindexed
}

func (si *SamplingIndex) LeadingColType() ColumnDataTypeClass {
	if si == nil || si.Column1 == nil {
		return ColumnDataTypeOther
	}
	return si.Column1.GetType()
}

const (
	// Default InnoDB page size is 16KB, which typically holds 100-200 rows for normal tables
	DefaultRowsPerPage = 100

	// DefaultMaxSampledRows caps total sampled rows per table across all MySQL versions.
	// It aligns sampler output with DefaultTableInfoCacheConfig().MaxSampledRowsPerEntry.
	DefaultMaxSampledRows = 20000

	// DefaultMaxSampledBytes caps cumulative in-memory sampled row bytes per table
	// while streaming sample windows, preventing wide-row tables from spiking memory
	// before entering the shared cache's MaxSampleBytes budget.
	DefaultMaxSampledBytes int64 = 64 * 1024 * 1024

	// DefaultSamplingTimeout provides a built-in per-table sampling deadline when
	// callers pass a context without a deadline (e.g. context.Background()).
	DefaultSamplingTimeout = 30 * time.Second

	// DefaultSamplePages is the number of application sampling windows for MySQL 5.6 and 5.7.
	// Together with DefaultSampleRangeSize, it stays within DefaultMaxSampledRows.
	DefaultSamplePages = 20

	// Fixed range size for each sampling interval (rows per page)
	// This ensures consistent sampling cost regardless of table size
	DefaultSampleRangeSize = 1000
)

var (
	defaultMaxSampledBytes atomic.Int64
	defaultSamplingTimeout atomic.Int64
)

func init() {
	defaultMaxSampledBytes.Store(DefaultMaxSampledBytes)
	defaultSamplingTimeout.Store(int64(DefaultSamplingTimeout))
}

func nextSampleWindowLimit(sampledSoFar, maxRows int) int {
	if maxRows <= 0 {
		return DefaultSampleRangeSize
	}
	remaining := maxRows - sampledSoFar
	if remaining <= 0 {
		return 0
	}
	if remaining < DefaultSampleRangeSize {
		return remaining
	}
	return DefaultSampleRangeSize
}

// selectBestIndex chooses the most suitable index for sampling
// Priority order (matching MySQL's preference):
// 1. Primary key (preferably integer)
// 2. Unique index (preferably integer)
// 3. Any index with good cardinality
func selectBestIndex(tableMeta *TableMeta, indexMeta []*TableIndexMeta) *SamplingIndex {
	if tableMeta == nil {
		return nil
	}
	var bestIndex *SamplingIndex
	var bestIsPrimary bool

	for _, index := range indexMeta {
		if index == nil || len(index.Columns) == 0 || index.Columns[0] == nil {
			continue
		}
		leadPart := index.Columns[0]
		if index.IsInvisible() {
			// MySQL 8.0+ invisible indexes are ignored by default unless
			// use_invisible_indexes=on; never rely on them for MIN/MAX or
			// bounded range sampling.
			continue
		}
		if leadPart.indexType != "" && !strings.EqualFold(leadPart.indexType, "BTREE") {
			// Non-BTREE indexes (e.g. HASH, FULLTEXT, SPATIAL) cannot serve MIN/MAX
			// or bounded range sampling without triggering full table scans.
			continue
		}
		leadNameL := leadPart.ColumnNameL
		if leadNameL == "" {
			leadNameL = strings.ToLower(strings.TrimSpace(leadPart.ColumnName))
		}
		if leadNameL == "" {
			// Skip functional/expression leading key parts that have no plain column.
			continue
		}

		samplingIdx := &SamplingIndex{
			Name:        index.Name,
			IsComposite: len(index.Columns) > 1,
		}
		hasNilPart := false
		for _, colPart := range index.Columns {
			if colPart == nil {
				hasNilPart = true
				break
			}
			colNameL := colPart.ColumnNameL
			if colNameL == "" {
				colNameL = strings.ToLower(strings.TrimSpace(colPart.ColumnName))
			}
			samplingIdx.Columns = append(samplingIdx.Columns, colNameL)
		}
		if hasNilPart || len(samplingIdx.Columns) == 0 {
			continue
		}

		// Get column info for first column
		col1 := tableMeta.GetColumn(leadNameL)
		if col1 == nil {
			for _, col := range tableMeta.Columns {
				if col == nil {
					continue
				}
				if strings.EqualFold(col.Name, leadNameL) || strings.EqualFold(col.Name, leadPart.ColumnName) ||
					(col.NameL != "" && col.NameL == leadNameL) {
					col1 = col
					break
				}
			}
		}
		if col1 == nil {
			continue
		}
		samplingIdx.Column1 = col1

		// Assign priority (lower is better)
		isPrimary := leadPart.IsPrimary
		isUnique := leadPart.IsUnique

		if !samplingIdx.IsComposite {
			colTp := samplingIdx.Column1.GetType()
			if isPrimary {
				samplingIdx.Priority = 1
			} else if isUnique {
				samplingIdx.Priority = 4
			} else {
				samplingIdx.Priority = 7
			}
			switch colTp {
			case ColumnDataTypeInt:
				samplingIdx.Priority += 0
			case ColumnDataTypeFloat:
				samplingIdx.Priority += 1
			case ColumnDataTypeString:
				samplingIdx.Priority += 2
			default:
				samplingIdx.Priority += 10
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

		// Select best index, breaking equal-priority ties canonically by
		// (IsPrimary DESC, NameL ASC, Name ASC) so sampling does not depend on
		// input slice or map iteration order.
		if bestIndex == nil ||
			samplingIdx.Priority < bestIndex.Priority ||
			(samplingIdx.Priority == bestIndex.Priority && compareIndexOrder(isPrimary, samplingIdx.Name, bestIsPrimary, bestIndex.Name)) {
			bestIndex = samplingIdx
			bestIsPrimary = isPrimary
		}
	}

	// If no index found, use first valid column
	if bestIndex == nil {
		for _, firstCol := range tableMeta.Columns {
			if firstCol == nil || strings.TrimSpace(firstCol.Name) == "" {
				continue
			}
			bestIndex = &SamplingIndex{
				Name:        noIndexSamplingName,
				Columns:     []string{firstCol.Name},
				Column1:     firstCol,
				IsComposite: false,
				Priority:    12,
				unindexed:   true,
			}
			break
		}
	}

	return bestIndex
}

func isOversizedSampleColumn(col *TableColumnMeta) bool {
	if col == nil {
		return false
	}
	baseType := strings.ToLower(strings.TrimSpace(col.DataType))
	if baseType == "" {
		baseType = getColumnDataType(strings.ToLower(strings.TrimSpace(col.ColumnType)))
	}
	switch baseType {
	case "mediumtext", "longtext",
		"mediumblob", "longblob",
		"json",
		"geometry", "point", "linestring", "polygon",
		"multipoint", "multilinestring", "multipolygon", "geometrycollection":
		return true
	default:
		return false
	}
}

// samplingSelectClause builds the SELECT projection for table sampling.
// Ordinary tables keep "SELECT *" for compatibility. Tables containing
// oversized LOB/JSON/spatial columns explicitly project only the remaining
// columns so wide payloads are never fetched from MySQL. When every column is
// oversized, hasColumns is false so sampling degrades to catalog-only stats.
func samplingSelectClause(metadata *TableMeta) (clause string, hasColumns bool, err error) {
	if metadata == nil || len(metadata.Columns) == 0 {
		return "*", true, nil
	}
	hasOversized := false
	for _, col := range metadata.Columns {
		if isOversizedSampleColumn(col) {
			hasOversized = true
			break
		}
	}
	if !hasOversized {
		return "*", true, nil
	}
	projected := make([]string, 0, len(metadata.Columns))
	for _, col := range metadata.Columns {
		if col == nil || strings.TrimSpace(col.Name) == "" || isOversizedSampleColumn(col) {
			continue
		}
		quoted, quoteErr := relation.QuoteIdentifier(col.Name)
		if quoteErr != nil {
			return "", false, fmt.Errorf("quote sampling projection column %q: %w", col.Name, quoteErr)
		}
		projected = append(projected, quoted)
	}
	if len(projected) == 0 {
		return "", false, nil
	}
	return strings.Join(projected, ", "), true, nil
}

func estimateSampledRowBytes(row map[string]any) int64 {
	if row == nil {
		return 0
	}
	total := int64(80 + len(row)*32)
	for k, v := range row {
		total += int64(len(k))
		switch x := v.(type) {
		case nil:
		case string:
			total += int64(len(x))
		case []byte:
			total += int64(len(x))
		case int, int8, int16, int32, int64,
			uint, uint8, uint16, uint32, uint64,
			float32, float64, bool:
			total += 8
		case time.Time:
			total += 24
		default:
			total += 16
		}
	}
	return total
}

func estimateSampledPageBytes(pageRows []map[string]any) int64 {
	if len(pageRows) == 0 {
		return 0
	}
	total := int64(48)
	for _, row := range pageRows {
		total += estimateSampledRowBytes(row)
	}
	return total
}

// scanSampleWindow streams one sampling window row-by-row, enforcing the
// cumulative byte circuit breaker and failing fast on any database or context
// error rather than swallowing failures across subsequent windows.
func scanSampleWindow(ctx context.Context, db *gorm.DB, sampledBytes, maxBytes int64, query string, args ...any) ([]map[string]any, int64, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, false, err
	}
	if db == nil {
		return nil, 0, false, fmt.Errorf("sampling database handle is nil")
	}
	scanDB := db.WithContext(ctx)
	rows, err := scanDB.Raw(query, args...).Rows()
	if err != nil {
		if ctxErr := contextFailure(ctx, err); ctxErr != nil {
			return nil, 0, false, ctxErr
		}
		return nil, 0, false, err
	}
	if rows == nil {
		if ctxErr := contextFailure(ctx, scanDB.Error); ctxErr != nil {
			return nil, 0, false, ctxErr
		}
		if scanDB.Error != nil {
			return nil, 0, false, scanDB.Error
		}
		return nil, 0, false, fmt.Errorf("sampling query returned nil rows")
	}
	defer rows.Close()

	var (
		pageRows    []map[string]any
		windowBytes int64
		budgetHit   bool
	)
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, 0, false, err
		}
		var row map[string]any
		if err := scanDB.ScanRows(rows, &row); err != nil {
			if ctxErr := contextFailure(ctx, err); ctxErr != nil {
				return nil, 0, false, ctxErr
			}
			return nil, 0, false, err
		}
		rowBytes := estimateSampledRowBytes(row)
		if maxBytes > 0 && sampledBytes+windowBytes+rowBytes > maxBytes {
			budgetHit = true
			break
		}
		pageRows = append(pageRows, row)
		windowBytes += rowBytes
	}
	if err := rows.Err(); err != nil {
		if ctxErr := contextFailure(ctx, err); ctxErr != nil {
			return nil, 0, false, ctxErr
		}
		return nil, 0, false, err
	}
	return pageRows, windowBytes, budgetHit, nil
}

// performSampling is the main sampling function that selects the appropriate algorithm
func performSampling(ctx context.Context, db *gorm.DB, metadata *TableMeta, samplingIndex *SamplingIndex, numPages int, method SamplingMethod) ([]*PageSample, error) {
	ctx, cancel := samplingContextWithTimeout(ctx, db)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if metadata == nil {
		return nil, fmt.Errorf("table metadata is nil")
	}
	if samplingIndex == nil || len(samplingIndex.Columns) == 0 || samplingIndex.Column1 == nil {
		return nil, fmt.Errorf("no sampling index available")
	}
	if numPages <= 0 {
		return nil, fmt.Errorf("invalid sample page count: %d", numPages)
	}

	tableName, err := relation.QuoteQualified(metadata.Schema, metadata.Name)
	if err != nil {
		return nil, fmt.Errorf("quote sampling table: %w", err)
	}
	indexCol := samplingIndex.Columns[0]

	totalRows := metadata.Rows
	if totalRows <= 0 {
		// Empty tables have no rows to sample; degrade cleanly to catalog-only
		// statistics without issuing any sampling SQL.
		return nil, nil
	}

	selectClause, hasCols, err := samplingSelectClause(metadata)
	if err != nil {
		return nil, err
	}
	if !hasCols {
		return nil, nil
	}

	var random bool
	switch method {
	case SamplingMethodRandom:
		random = true
	case SamplingMethodSystematic:
		random = false
	default:
		return nil, fmt.Errorf("unknown sampling method: %s", method)
	}

	// Never run MIN/MAX or WHERE col BETWEEN range scans when no usable B-Tree
	// index backs samplingIndex; route directly to bounded OFFSET sampling, which
	// degrades to (nil, nil) with zero SQL when totalRows > maxOffsetSamplingRows.
	if samplingIndex.isUnindexed() {
		return samplingOffsetWithSelect(ctx, db, selectClause, tableName, totalRows, numPages, random)
	}

	// Get index boundaries
	bounds, err := queryColMinMaxBounds(ctx, db, tableName, samplingIndex)
	if err != nil {
		if errors.Is(err, errEmptySamplingBounds) {
			// Either the table was emptied while InnoDB TABLE_ROWS remained
			// stale, or the chosen nullable index column is currently all NULL.
			// Degrade cleanly to catalog-only statistics without scanning ranges.
			return nil, nil
		}
		return nil, err
	}

	switch samplingIndex.LeadingColType() {
	case ColumnDataTypeInt:
		if bounds.isUint64 {
			return samplingUint64WithSelect(ctx, db, selectClause, tableName, indexCol, bounds.minUint, bounds.maxUint, numPages, random)
		}
		return samplingInt64WithSelect(ctx, db, selectClause, tableName, indexCol, bounds.minInt, bounds.maxInt, numPages, random)
	case ColumnDataTypeFloat:
		return samplingFloat64WithSelect(ctx, db, selectClause, tableName, indexCol, bounds.minFlt, bounds.maxFlt, numPages, random)
	default:
		return samplingOffsetWithSelect(ctx, db, selectClause, tableName, totalRows, numPages, random)
	}
}

func newPageSample(pageRows []map[string]any, pageNumber int) *PageSample {
	return newPageSampleWithBytes(pageRows, pageNumber, 0)
}

func newPageSampleWithBytes(pageRows []map[string]any, pageNumber int, approxBytes int64) *PageSample {
	if len(pageRows) == 0 {
		return nil
	}
	if approxBytes <= 0 {
		approxBytes = estimateSampledPageBytes(pageRows)
	}

	return &PageSample{
		Rows:        pageRows,
		PageNumber:  pageNumber,
		RecordCount: len(pageRows),
		ApproxBytes: approxBytes,
		PageSource:  PageSampleSourceLogicalWindow,
	}
}

func samplingRangeQuery(tableName, indexCol string) (string, error) {
	return samplingRangeQueryWithSelect("*", tableName, indexCol)
}

func samplingRangeQueryWithSelect(selectClause, tableName, indexCol string) (string, error) {
	quotedColumn, err := relation.QuoteIdentifier(indexCol)
	if err != nil {
		return "", fmt.Errorf("quote sampling column: %w", err)
	}
	if strings.TrimSpace(selectClause) == "" {
		selectClause = "*"
	}
	return fmt.Sprintf("SELECT %s FROM %s WHERE %s >= ? AND %s <= ? LIMIT ?", selectClause, tableName, quotedColumn, quotedColumn), nil
}

func samplingOffsetQueryWithSelect(selectClause, tableName string) string {
	if strings.TrimSpace(selectClause) == "" {
		selectClause = "*"
	}
	return fmt.Sprintf("SELECT %s FROM %s LIMIT ? OFFSET ?", selectClause, tableName)
}

// sampleWindows executes up to numPages sampling windows using query, enforcing
// the shared timeout, row cap, cumulative byte circuit breaker, and fast-fail
// error handling across every sampling strategy.
func sampleWindows(
	ctx context.Context,
	db *gorm.DB,
	query string,
	numPages int,
	nextArgs func(windowIdx, windowLimit int) ([]any, bool),
) ([]*PageSample, error) {
	ctx, cancel := samplingContextWithTimeout(ctx, db)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if numPages <= 0 {
		return nil, fmt.Errorf("invalid sample page count: %d", numPages)
	}

	pageSamples := make([]*PageSample, 0, numPages)
	maxBytes := defaultMaxSampledBytes.Load()
	sampledCount := 0
	var sampledBytes int64

	for i := 0; i < numPages; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		windowLimit := nextSampleWindowLimit(sampledCount, DefaultMaxSampledRows)
		if windowLimit <= 0 || (maxBytes > 0 && sampledBytes >= maxBytes) {
			break
		}
		args, ok := nextArgs(i, windowLimit)
		if !ok {
			break
		}
		pageRows, windowBytes, budgetHit, err := scanSampleWindow(ctx, db, sampledBytes, maxBytes, query, args...)
		if err != nil {
			return nil, err
		}
		if page := newPageSampleWithBytes(pageRows, i, windowBytes); page != nil {
			pageSamples = append(pageSamples, page)
			sampledCount += page.RecordCount
			sampledBytes += page.ApproxBytes
		}
		if budgetHit {
			break
		}
	}

	return pageSamples, ctx.Err()
}

func sampleSingleBucketWithSelect(ctx context.Context, db *gorm.DB, selectClause, tableName, indexCol string, val any) ([]*PageSample, error) {
	query, err := samplingRangeQueryWithSelect(selectClause, tableName, indexCol)
	if err != nil {
		return nil, err
	}
	return sampleWindows(ctx, db, query, 1, func(_, windowLimit int) ([]any, bool) {
		return []any{val, val, windowLimit}, true
	})
}

func randomUint64Offset(rng *rand.Rand, span uint64) uint64 {
	if span <= math.MaxInt64 {
		return uint64(rng.Int63n(int64(span)))
	}
	return rng.Uint64() % span
}

// systematicUint64Offset computes floor(windowIdx * span / numPages) using
// exact 128-bit arithmetic so large BIGINT spans never lose precision or
// overflow through float64.
func systematicUint64Offset(windowIdx, numPages int, span uint64) uint64 {
	hi, lo := bits.Mul64(uint64(windowIdx), span)
	offset, _ := bits.Div64(hi, lo, uint64(numPages))
	return offset
}

func formatUint64QueryArg(v uint64) any {
	if v <= math.MaxInt64 {
		return int64(v)
	}
	return strconv.FormatUint(v, 10)
}

// integerSampleWindowCount returns the number of distinguishable disjoint
// sampling windows for an inclusive integer domain [min, max] with span = max - min > 0.
// When the inclusive domain has at most numPages distinct integer keys
// (span < numPages), window count converges to span + 1 singleton intervals.
func integerSampleWindowCount(span uint64, numPages int) int {
	if numPages <= 0 {
		return 0
	}
	if span < uint64(numPages) {
		return int(span) + 1
	}
	return numPages
}

// integerSampleWindowOffsets computes inclusive [startOffset, endOffset] offsets
// from min for windowIdx in [0, effectivePages). The windows partition [0, span]
// into strictly disjoint non-empty strata so neither systematic nor random
// sampling overlaps across windows or repeats narrow key domains.
func integerSampleWindowOffsets(windowIdx, effectivePages int, span uint64, rng *rand.Rand) (uint64, uint64) {
	if effectivePages <= 1 {
		if span <= DefaultSampleRangeSize {
			return 0, span
		}
		startOffset := uint64(0)
		if rng != nil {
			slack := span - DefaultSampleRangeSize
			startOffset = randomUint64Offset(rng, slack+1)
		}
		return startOffset, startOffset + DefaultSampleRangeSize
	}
	if span <= uint64(effectivePages-1) {
		off := uint64(windowIdx)
		return off, off
	}

	stratumStart := systematicUint64Offset(windowIdx, effectivePages, span)
	stratumEnd := span
	if windowIdx < effectivePages-1 {
		stratumEnd = systematicUint64Offset(windowIdx+1, effectivePages, span) - 1
	}

	stratumSpan := stratumEnd - stratumStart
	if stratumSpan <= DefaultSampleRangeSize {
		return stratumStart, stratumEnd
	}

	startOffset := stratumStart
	if rng != nil {
		// stratumSpan > DefaultSampleRangeSize >= 1, so slack >= 1 and
		// slack+1 <= math.MaxUint64 - DefaultSampleRangeSize + 1 (overflow-free).
		slack := stratumSpan - DefaultSampleRangeSize
		startOffset = stratumStart + randomUint64Offset(rng, slack+1)
	}
	return startOffset, startOffset + DefaultSampleRangeSize
}

func samplingInt64WithSelect(ctx context.Context, db *gorm.DB, selectClause, tableName, indexCol string, min, max int64, numPages int, random bool) ([]*PageSample, error) {
	ctx, cancel := samplingContextWithTimeout(ctx, db)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if max < min {
		return nil, fmt.Errorf("invalid range: min=%d, max=%d", min, max)
	}
	if numPages <= 0 {
		return nil, fmt.Errorf("invalid sample page count: %d", numPages)
	}
	if max == min {
		return sampleSingleBucketWithSelect(ctx, db, selectClause, tableName, indexCol, min)
	}

	query, err := samplingRangeQueryWithSelect(selectClause, tableName, indexCol)
	if err != nil {
		return nil, err
	}

	span := uint64(max) - uint64(min)
	effectivePages := integerSampleWindowCount(span, numPages)
	var rng *rand.Rand
	if random {
		rng = newSamplingRNG()
	}

	return sampleWindows(ctx, db, query, effectivePages, func(i, windowLimit int) ([]any, bool) {
		startOffset, endOffset := integerSampleWindowOffsets(i, effectivePages, span, rng)
		start := int64(uint64(min) + startOffset)
		end := int64(uint64(min) + endOffset)
		return []any{start, end, windowLimit}, true
	})
}

func samplingUint64WithSelect(ctx context.Context, db *gorm.DB, selectClause, tableName, indexCol string, min, max uint64, numPages int, random bool) ([]*PageSample, error) {
	ctx, cancel := samplingContextWithTimeout(ctx, db)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if max < min {
		return nil, fmt.Errorf("invalid range: min=%d, max=%d", min, max)
	}
	if numPages <= 0 {
		return nil, fmt.Errorf("invalid sample page count: %d", numPages)
	}
	if max == min {
		return sampleSingleBucketWithSelect(ctx, db, selectClause, tableName, indexCol, formatUint64QueryArg(min))
	}

	query, err := samplingRangeQueryWithSelect(selectClause, tableName, indexCol)
	if err != nil {
		return nil, err
	}

	span := max - min
	effectivePages := integerSampleWindowCount(span, numPages)
	var rng *rand.Rand
	if random {
		rng = newSamplingRNG()
	}

	return sampleWindows(ctx, db, query, effectivePages, func(i, windowLimit int) ([]any, bool) {
		startOffset, endOffset := integerSampleWindowOffsets(i, effectivePages, span, rng)
		start := min + startOffset
		end := min + endOffset
		return []any{formatUint64QueryArg(start), formatUint64QueryArg(end), windowLimit}, true
	})
}

func samplingFloat64WithSelect(ctx context.Context, db *gorm.DB, selectClause, tableName, indexCol string, minVal, maxVal any, numPages int, random bool) ([]*PageSample, error) {
	ctx, cancel := samplingContextWithTimeout(ctx, db)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	min, err := parseSamplingFloat64(minVal)
	if err != nil {
		return nil, fmt.Errorf("invalid min bound: %w", err)
	}
	max, err := parseSamplingFloat64(maxVal)
	if err != nil {
		return nil, fmt.Errorf("invalid max bound: %w", err)
	}
	if max < min {
		return nil, fmt.Errorf("invalid range: min=%f, max=%f", min, max)
	}
	if numPages <= 0 {
		return nil, fmt.Errorf("invalid sample page count: %d", numPages)
	}
	if max == min {
		return sampleSingleBucketWithSelect(ctx, db, selectClause, tableName, indexCol, min)
	}

	query, err := samplingRangeQueryWithSelect(selectClause, tableName, indexCol)
	if err != nil {
		return nil, err
	}

	totalRange := max - min
	useScaledRange := math.IsInf(totalRange, 0) || math.IsNaN(totalRange)
	halfMin, halfRange := min*0.5, max*0.5-min*0.5

	var step, rangeSize float64
	if useScaledRange {
		step = (halfRange / float64(numPages)) * 2.0
		rangeSize = halfRange * 0.02
	} else {
		step = totalRange / float64(numPages)
		rangeSize = totalRange * 0.01
	}
	if rangeSize < 1.0 {
		rangeSize = 1.0
	}

	var rng *rand.Rand
	if random {
		rng = newSamplingRNG()
	}

	return sampleWindows(ctx, db, query, numPages, func(i, windowLimit int) ([]any, bool) {
		var start float64
		if random {
			if useScaledRange {
				start = (halfMin + rng.Float64()*halfRange) * 2.0
			} else {
				start = min + rng.Float64()*totalRange
			}
		} else {
			if useScaledRange {
				start = (halfMin + float64(i)*(step*0.5)) * 2.0
			} else {
				start = min + float64(i)*step
			}
		}
		end := start + rangeSize
		if math.IsInf(end, 0) || end > max {
			end = max
		}
		return []any{start, end, windowLimit}, true
	})
}

// maxOffsetSamplingRows caps the table size eligible for OFFSET-based sampling.
// Beyond this bound, repeated OFFSET scans traverse O(numPages * totalRows)
// rows on non-numeric primary keys, so sampling safely degrades to catalog stats.
const maxOffsetSamplingRows = int64(DefaultMaxSampledRows)

// samplingOffsetWithSelect implements bounded OFFSET sampling with strictly
// non-overlapping windows. Tables exceeding maxOffsetSamplingRows degrade to
// (nil, nil) to avoid repeated large-OFFSET full table scans.
func samplingOffsetWithSelect(ctx context.Context, db *gorm.DB, selectClause, tableName string, totalRows int64, numPages int, random bool) ([]*PageSample, error) {
	ctx, cancel := samplingContextWithTimeout(ctx, db)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if totalRows <= 0 {
		return nil, nil
	}
	if numPages <= 0 {
		return nil, fmt.Errorf("invalid sample page count: %d", numPages)
	}
	if totalRows > maxOffsetSamplingRows {
		return nil, nil
	}

	query := samplingOffsetQueryWithSelect(selectClause, tableName)
	chunkSize := int64(DefaultSampleRangeSize)
	chunksNeeded := (totalRows + chunkSize - 1) / chunkSize

	// When the sampling window budget covers the entire table, partition
	// [0, totalRows) into disjoint chunkSize-wide chunks (a single OFFSET 0
	// query when totalRows <= chunkSize) to avoid duplicate-row inflation.
	if int64(numPages) >= chunksNeeded {
		return sampleWindows(ctx, db, query, int(chunksNeeded), func(i, windowLimit int) ([]any, bool) {
			offset := int64(i) * chunkSize
			if offset >= totalRows {
				return nil, false
			}
			return []any{windowLimit, offset}, true
		})
	}

	// Sub-sampling mode: numPages < ceil(totalRows / chunkSize), so every
	// stratum [floor(i*N/P), floor((i+1)*N/P)) has width >= chunkSize. Both
	// systematic starts and stratified random starts remain strictly disjoint.
	var rng *rand.Rand
	if random {
		rng = newSamplingRNG()
	}

	return sampleWindows(ctx, db, query, numPages, func(i, windowLimit int) ([]any, bool) {
		stratumStart := (int64(i) * totalRows) / int64(numPages)
		if stratumStart >= totalRows {
			return nil, false
		}
		offset := stratumStart
		if random {
			stratumEnd := (int64(i+1) * totalRows) / int64(numPages)
			if slack := stratumEnd - stratumStart - chunkSize; slack > 0 {
				offset = stratumStart + rng.Int63n(slack+1)
			}
		}
		return []any{windowLimit, offset}, true
	})
}

func randomSamplingInteger(ctx context.Context, db *gorm.DB, tableName, indexCol string, min, max int64, numPages int) ([]*PageSample, error) {
	return samplingInt64WithSelect(ctx, db, "*", tableName, indexCol, min, max, numPages, true)
}

func randomSamplingUint64(ctx context.Context, db *gorm.DB, tableName, indexCol string, min, max uint64, numPages int) ([]*PageSample, error) {
	return samplingUint64WithSelect(ctx, db, "*", tableName, indexCol, min, max, numPages, true)
}

func systematicSamplingUint64(ctx context.Context, db *gorm.DB, tableName, indexCol string, min, max uint64, numPages int) ([]*PageSample, error) {
	return samplingUint64WithSelect(ctx, db, "*", tableName, indexCol, min, max, numPages, false)
}

func randomSamplingFloat(ctx context.Context, db *gorm.DB, tableName, indexCol string, minVal, maxVal any, numPages int) ([]*PageSample, error) {
	return samplingFloat64WithSelect(ctx, db, "*", tableName, indexCol, minVal, maxVal, numPages, true)
}

func randomSamplingOffset(ctx context.Context, db *gorm.DB, tableName string, totalRows int64, numPages int) ([]*PageSample, error) {
	return samplingOffsetWithSelect(ctx, db, "*", tableName, totalRows, numPages, true)
}

func systematicSamplingInteger(ctx context.Context, db *gorm.DB, tableName, indexCol string, minVal, maxVal any, numPages int) ([]*PageSample, error) {
	if err := samplingContext(ctx, db).Err(); err != nil {
		return nil, err
	}
	min, err := parseSamplingInt64(minVal)
	if err != nil {
		return nil, fmt.Errorf("invalid min bound: %w", err)
	}
	max, err := parseSamplingInt64(maxVal)
	if err != nil {
		return nil, fmt.Errorf("invalid max bound: %w", err)
	}
	return samplingInt64WithSelect(ctx, db, "*", tableName, indexCol, min, max, numPages, false)
}

func systematicSamplingFloat(ctx context.Context, db *gorm.DB, tableName, indexCol string, minVal, maxVal any, numPages int) ([]*PageSample, error) {
	return samplingFloat64WithSelect(ctx, db, "*", tableName, indexCol, minVal, maxVal, numPages, false)
}

func systematicSamplingOffset(ctx context.Context, db *gorm.DB, tableName string, totalRows int64, numPages int) ([]*PageSample, error) {
	return samplingOffsetWithSelect(ctx, db, "*", tableName, totalRows, numPages, false)
}

// sampleTablePagesWithMethod orchestrates the sampling process with configurable method
func sampleTablePagesWithMethod(ctx context.Context, db *gorm.DB, metadata *TableMeta, samplingIndex *SamplingIndex, method SamplingMethod) ([]*PageSample, error) {
	numPages := DefaultSamplePages

	// Perform sampling with specified method
	pageSamples, err := performSampling(ctx, db, metadata, samplingIndex, numPages, method)
	if err != nil {
		return nil, fmt.Errorf("failed to perform sampling: %w", err)
	}

	if len(pageSamples) == 0 {
		return nil, nil
	}

	return pageSamples, nil
}
