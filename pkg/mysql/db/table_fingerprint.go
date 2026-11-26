package db

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ComputeTableInfoFingerprint computes a deterministic, strongly-typed content
// fingerprint for a single TableInfo snapshot (metadata, page geometry,
// aggregate statistics, histograms, and raw sampled rows).
//
// It returns cacheable=false when ctx is canceled or when any sampled row
// contains an unsupported Go value (such as a monotonic time.Time reading or an
// opaque struct) that cannot be encoded unambiguously.
func ComputeTableInfoFingerprint(ctx context.Context, info *TableInfo) (fp string, cacheable bool) {
	var pages []*PageSample
	if info != nil && info.Stats != nil {
		pages = info.Stats.PageSamples
	}
	return computeTableSnapshotFingerprint(ctx, info, pages)
}

func computeTableSnapshotFingerprint(ctx context.Context, base *TableInfo, pages []*PageSample) (fp string, cacheable bool) {
	if ctx != nil && ctx.Err() != nil {
		return "", false
	}
	if base == nil {
		return "nil", true
	}

	const fingerprintFlushThreshold = 4096
	digest := sha256.New()
	buffer := make([]byte, 0, fingerprintFlushThreshold)
	flushBuffer := func() {
		if len(buffer) > 0 {
			digest.Write(buffer)
			buffer = buffer[:0]
		}
	}

	var metaPart string
	if base.Meta != nil {
		metaPart = fmt.Sprintf("%d:%d:%d:%d:%d:%s:%d:%s",
			base.Meta.Version, base.Meta.Rows, base.Meta.DataLength, base.Meta.IndexLength,
			base.Meta.UpdateTime.UnixNano(), base.Meta.Engine, len(base.Meta.Partitions),
			columnBindingFingerprint(base.Meta))
	}

	var statsParts []string
	if base.PageConfig != nil {
		pc := base.PageConfig
		statsParts = append(statsParts, fmt.Sprintf("pc=%d:%g:%d:%d:%d:%d:%d:%d",
			pc.PageSize, pc.FillFactor, pc.AvgRowLength, pc.DataLength,
			pc.TotalRows, pc.UsableSpace, pc.RowsPerPage, pc.EstimatedPages))
	}
	if base.Stats != nil {
		statsParts = append(statsParts, fmt.Sprintf("rows=%d:pages=%d:rpp=%d:samples=%d:method=%s",
			base.Stats.TotalRows, base.Stats.TotalPages, base.Stats.RowsPerPage,
			len(pages), base.Stats.SamplingMethod))
		statsParts = append(statsParts, fmt.Sprintf("version=%v", base.Stats.MySQLVersion))
		if limit := IndexDiveLimit(base); limit != EqRangeIndexDiveLimit {
			statsParts = append(statsParts, fmt.Sprintf("in-dive-limit=%d", limit))
		}
		if base.Stats.OptimizerSwitches.UsesIndexExtensions() {
			statsParts = append(statsParts, "index-extensions=on")
		}
		if len(base.Stats.Columns) > 0 {
			columns := make([]*ColumnStats, 0, len(base.Stats.Columns))
			for _, column := range base.Stats.Columns {
				if column != nil {
					columns = append(columns, column)
				}
			}
			sort.SliceStable(columns, func(i, j int) bool { return columns[i].Name < columns[j].Name })
			for _, column := range columns {
				entry := fmt.Sprintf("c:%s:%d:%d:%v:%v:%.6f", column.Name,
					column.DistinctCount, column.NullCount, column.MinValue, column.MaxValue, column.AvgLength)
				if column.catalogAnchored {
					entry += ":ca"
				}
				statsParts = append(statsParts, entry)
			}
		}
		if len(base.Stats.Indexes) > 0 {
			indexes := make([]*IndexStats, 0, len(base.Stats.Indexes))
			for _, index := range base.Stats.Indexes {
				if index != nil {
					indexes = append(indexes, index)
				}
			}
			sort.SliceStable(indexes, func(i, j int) bool { return indexes[i].Name < indexes[j].Name })
			for _, index := range indexes {
				statsParts = append(statsParts, fmt.Sprintf("i:%s:%d:%v:%d:%d:%d:%d:%.6f", index.Name,
					index.Cardinality, index.PrefixCardinalities, index.IndexPages, index.LeafPages,
					index.TreeHeight, index.KeyLength, index.Selectivity))
			}
		}
		if len(base.Stats.Histograms) > 0 {
			histogramNames := make([]string, 0, len(base.Stats.Histograms))
			for name := range base.Stats.Histograms {
				histogramNames = append(histogramNames, name)
			}
			sort.Strings(histogramNames)
			for _, name := range histogramNames {
				histogram := base.Stats.Histograms[name]
				if histogram == nil {
					statsParts = append(statsParts, "h:"+name+":nil")
					continue
				}
				if histogram.HistogramType == "singleton" && histogram.ColumnName != "" && !strings.EqualFold(histogram.ColumnName, name) {
					statsParts = append(statsParts, fmt.Sprintf("singleton-column-mismatch=%q", name))
				}
				statsParts = append(statsParts, fmt.Sprintf("h:%s:%s:%d:%g:%g:%q:%q:%q", name,
					histogram.HistogramType, len(histogram.Buckets), histogram.SamplingRate,
					histogram.NullValuesFraction,
					histogram.DataType, histogram.CharsetName, histogram.CollationName))
				for _, bucket := range histogram.Buckets {
					statsParts = append(statsParts, fmt.Sprintf("b:%d:%T:%v:%T:%v:%g:%d", bucket.BucketNumber,
						bucket.LowerBound, bucket.LowerBound, bucket.UpperBound, bucket.UpperBound, bucket.Frequency, bucket.DistinctCount))
				}
			}
		}
	}

	buffer = append(buffer, metaPart...)
	buffer = append(buffer, ':')
	buffer = append(buffer, strings.Join(statsParts, ",")...)
	if len(buffer) >= fingerprintFlushThreshold {
		flushBuffer()
	}

	if base.Stats != nil {
		var rowKeys []string
		var prevKeys []string
		var rowVals []any
		for _, sample := range pages {
			if ctx != nil && ctx.Err() != nil {
				return "", false
			}
			if sample == nil {
				continue
			}
			buffer = append(buffer, ",p:"...)
			buffer = strconv.AppendInt(buffer, int64(sample.PageNumber), 10)
			buffer = strconv.AppendInt(append(buffer, ':'), int64(sample.PageSource), 10)
			buffer = strconv.AppendInt(append(buffer, ':'), int64(sample.RecordCount), 10)
			buffer = strconv.AppendInt(append(buffer, ':'), sample.ApproxBytes, 10)
			if len(buffer) >= fingerprintFlushThreshold {
				flushBuffer()
			}
			for rowIdx, row := range sample.Rows {
				if rowIdx&511 == 0 && ctx != nil && ctx.Err() != nil {
					return "", false
				}
				usePrev := len(prevKeys) > 0 && len(row) == len(prevKeys)
				if usePrev {
					rowVals = rowVals[:0]
					for _, name := range prevKeys {
						v, ok := row[name]
						if !ok {
							usePrev = false
							break
						}
						rowVals = append(rowVals, v)
					}
				}
				if !usePrev {
					rowKeys = rowKeys[:0]
					for name := range row {
						rowKeys = append(rowKeys, name)
					}
					sort.Strings(rowKeys)
					prevKeys = append(prevKeys[:0], rowKeys...)
					rowVals = rowVals[:0]
					for _, name := range prevKeys {
						rowVals = append(rowVals, row[name])
					}
				}
				buffer = append(buffer, ",r:"...)
				buffer = binary.AppendUvarint(buffer, uint64(len(prevKeys)))
				for j, name := range prevKeys {
					buffer = appendSizedText(buffer, name)
					var ok bool
					buffer, ok = AppendTypedSampleValue(buffer, rowVals[j])
					if !ok {
						return "", false
					}
				}
				if len(buffer) >= fingerprintFlushThreshold {
					flushBuffer()
				}
			}
		}
	}

	flushBuffer()
	sum := digest.Sum(nil)
	return hex.EncodeToString(sum[:8]), true
}

func columnBindingFingerprint(meta *TableMeta) string {
	if meta == nil {
		return ""
	}
	types := make([]string, 0, len(meta.Columns))
	add := func(name string, column *TableColumnMeta) {
		if column == nil {
			return
		}
		binding := name + ":" + column.DataType + ":" + column.ColumnType + ":" +
			strconv.Itoa(int(column.DataTypeClass)) + ":" + strconv.FormatBool(column.IsNullable) + ":" +
			strconv.FormatBool(column.PrimaryKey) + ":" + column.CharacterSetName + ":" + column.CollationName
		types = append(types, binding)
	}
	if meta.ColumnMap != nil && meta.ColumnMap.Len() > 0 {
		meta.ColumnMap.Each(add)
	} else {
		for _, column := range meta.Columns {
			if column != nil {
				add(column.NameL+":"+column.Name, column)
			}
		}
	}
	sort.Strings(types)
	return strings.Join(types, ",")
}

func appendSizedText(buffer []byte, s string) []byte {
	buffer = binary.AppendUvarint(buffer, uint64(len(s)))
	return append(buffer, s...)
}

// AppendTypedSampleValue appends a type-tagged, self-delimiting binary encoding
// of one SQL sample cell value to buffer. It returns ok=false for unsupported
// Go representations (such as monotonic time.Time readings or opaque structs).
func AppendTypedSampleValue(buffer []byte, value any) ([]byte, bool) {
	const (
		nullTag byte = iota
		stringTag
		bytesTag
		nilBytesTag
		intTag
		int8Tag
		int16Tag
		int32Tag
		int64Tag
		uintTag
		uint8Tag
		uint16Tag
		uint32Tag
		uint64Tag
		float32Tag
		float64Tag
		falseTag
		trueTag
		numberTag
		timeTag
	)
	switch x := value.(type) {
	case nil:
		return append(buffer, nullTag), true
	case string:
		return appendSizedText(append(buffer, stringTag), x), true
	case []byte:
		if x == nil {
			return append(buffer, nilBytesTag), true
		}
		buffer = binary.AppendUvarint(append(buffer, bytesTag), uint64(len(x)))
		return append(buffer, x...), true
	case int:
		return binary.AppendVarint(append(buffer, intTag), int64(x)), true
	case int8:
		return binary.AppendVarint(append(buffer, int8Tag), int64(x)), true
	case int16:
		return binary.AppendVarint(append(buffer, int16Tag), int64(x)), true
	case int32:
		return binary.AppendVarint(append(buffer, int32Tag), int64(x)), true
	case int64:
		return binary.AppendVarint(append(buffer, int64Tag), x), true
	case uint:
		return binary.AppendUvarint(append(buffer, uintTag), uint64(x)), true
	case uint8:
		return binary.AppendUvarint(append(buffer, uint8Tag), uint64(x)), true
	case uint16:
		return binary.AppendUvarint(append(buffer, uint16Tag), uint64(x)), true
	case uint32:
		return binary.AppendUvarint(append(buffer, uint32Tag), uint64(x)), true
	case uint64:
		return binary.AppendUvarint(append(buffer, uint64Tag), x), true
	case float32:
		return binary.LittleEndian.AppendUint32(append(buffer, float32Tag), math.Float32bits(x)), true
	case float64:
		return binary.LittleEndian.AppendUint64(append(buffer, float64Tag), math.Float64bits(x)), true
	case bool:
		if x {
			return append(buffer, trueTag), true
		}
		return append(buffer, falseTag), true
	case json.Number:
		return appendSizedText(append(buffer, numberTag), string(x)), true
	case time.Time:
		if x != x.Round(0) {
			return buffer, false // Monotonic clock readings are not SQL timestamps.
		}
		zone, offset := x.Zone()
		buffer = binary.AppendVarint(append(buffer, timeTag), x.Unix())
		buffer = binary.AppendUvarint(buffer, uint64(x.Nanosecond()))
		buffer = binary.AppendVarint(buffer, int64(offset))
		return appendSizedText(buffer, zone), true
	default:
		return buffer, false
	}
}
