package db

import (
	"sort"
	"time"
)

const (
	// pageSampleBaseBytes approximates the fixed PageSample struct header on 64-bit.
	pageSampleBaseBytes = 56
	// mapHeaderBytes and mapEntryOverheadBytes approximate Go map header/bucket overhead.
	mapHeaderBytes        = 80
	mapEntryOverheadBytes = 32
	// sliceElemOverheadBytes is the inline element header size of []any on 64-bit.
	sliceElemOverheadBytes = 16
	// opaqueValueFallbackBytes is a deterministic positive fallback weight used
	// if estimatePageSamplesBytes is called directly on unsupported opaque values.
	opaqueValueFallbackBytes = 64

	maxEstimateDepth       = 8
	maxMapSampleEntries    = 16
	maxSliceSampleElements = 16
)

func sampledRows(pages []*PageSample) int {
	total := 0
	for _, p := range pages {
		if p != nil {
			total += p.RecordCount
		}
	}
	return total
}

// estimatePageSamplesBytes estimates retained memory for sampled pages.
// Pages with pre-populated ApproxBytes > 0 reuse that weight directly.
func estimatePageSamplesBytes(samples []*PageSample) int64 {
	bytes, _ := estimatePageSamplesBytesChecked(samples)
	return bytes
}

// estimatePageSamplesBytesChecked estimates retained memory for sampled pages
// and reports whether every page without a pre-populated ApproxBytes contains
// only first-class supported cache values.
//
// First-class supported values match cloneCacheValue's deep-copy domain:
//   - nil
//   - SQL driver scalars: bool, signed/unsigned integers, float32/float64,
//     string, []byte, time.Time
//   - bounded nested []any and map[string]any (depth <= maxEstimateDepth)
//
// Any page with ApproxBytes > 0 is accepted using its caller-provided weight.
// When ApproxBytes <= 0 and a non-first-class opaque Go type (or excessively
// deep container) is encountered, supported is false so the cache can reject
// sample-layer storage instead of silently underestimating memory or sharing
// uncloned mutable custom values.
func estimatePageSamplesBytesChecked(samples []*PageSample) (int64, bool) {
	if len(samples) == 0 {
		return 0, true
	}

	var total int64
	supported := true
	for _, p := range samples {
		if p == nil {
			continue
		}
		if p.ApproxBytes > 0 {
			total += p.ApproxBytes
			continue
		}
		pageBytes, ok := estimatePageSampleBytesChecked(p)
		total += pageBytes
		if !ok {
			supported = false
		}
	}
	return total, supported
}

func estimatePageSampleBytes(sample *PageSample) int64 {
	bytes, _ := estimatePageSampleBytesChecked(sample)
	return bytes
}

func estimatePageSampleBytesChecked(sample *PageSample) (int64, bool) {
	if sample == nil {
		return 0, true
	}

	total := int64(pageSampleBaseBytes)
	if len(sample.Rows) == 0 {
		return total, true
	}

	supported := true
	for _, row := range sample.Rows {
		if row == nil {
			continue
		}
		total += int64(mapHeaderBytes + len(row)*mapEntryOverheadBytes)
		for k, v := range row {
			total += int64(len(k))
			valBytes, ok := estimateCacheValueBytes(v, 0)
			total += valBytes
			if !ok {
				supported = false
			}
		}
	}
	return total, supported
}

func estimateCacheValueBytes(v any, depth int) (int64, bool) {
	switch x := v.(type) {
	case nil:
		return 0, true
	case bool, int8, uint8:
		return 1, true
	case int16, uint16:
		return 2, true
	case int32, uint32, float32:
		return 4, true
	case int, uint, int64, uint64, float64:
		return 8, true
	case time.Time:
		return 24, true
	case string:
		return int64(len(x)), true
	case []byte:
		return int64(len(x)), true
	case []any:
		if depth >= maxEstimateDepth {
			return opaqueValueFallbackBytes, false
		}
		size := int64(len(x)) * sliceElemOverheadBytes
		if len(x) == 0 {
			return size, true
		}
		limit := len(x)
		if limit > maxSliceSampleElements {
			limit = maxSliceSampleElements
		}
		var sampleBytes int64
		supported := true
		for i := 0; i < limit; i++ {
			elemBytes, ok := estimateCacheValueBytes(x[i], depth+1)
			sampleBytes += elemBytes
			if !ok {
				supported = false
			}
		}
		if len(x) > limit {
			sampleBytes = sampleBytes * int64(len(x)) / int64(limit)
			if supported {
				for i := limit; i < len(x); i++ {
					if !isSupportedCacheValue(x[i], depth+1) {
						supported = false
						break
					}
				}
			}
		}
		return size + sampleBytes, supported
	case map[string]any:
		if depth >= maxEstimateDepth {
			return opaqueValueFallbackBytes, false
		}
		size := int64(mapHeaderBytes + len(x)*mapEntryOverheadBytes)
		if len(x) == 0 {
			return size, true
		}
		var sampleBytes int64
		supported := true
		if len(x) <= maxMapSampleEntries {
			for k, item := range x {
				valBytes, ok := estimateCacheValueBytes(item, depth+1)
				sampleBytes += int64(len(k)) + valBytes
				if !ok {
					supported = false
				}
			}
		} else {
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys[:maxMapSampleEntries] {
				valBytes, ok := estimateCacheValueBytes(x[k], depth+1)
				sampleBytes += int64(len(k)) + valBytes
				if !ok {
					supported = false
				}
			}
			sampleBytes = sampleBytes * int64(len(x)) / int64(maxMapSampleEntries)
			if supported {
				for _, k := range keys[maxMapSampleEntries:] {
					if !isSupportedCacheValue(x[k], depth+1) {
						supported = false
						break
					}
				}
			}
		}
		return size + sampleBytes, supported
	default:
		return opaqueValueFallbackBytes, false
	}
}

func isSupportedCacheValue(v any, depth int) bool {
	switch x := v.(type) {
	case nil,
		bool,
		int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64,
		float32, float64,
		string, []byte, time.Time:
		return true
	case []any:
		if depth >= maxEstimateDepth {
			return false
		}
		for _, item := range x {
			if !isSupportedCacheValue(item, depth+1) {
				return false
			}
		}
		return true
	case map[string]any:
		if depth >= maxEstimateDepth {
			return false
		}
		for _, item := range x {
			if !isSupportedCacheValue(item, depth+1) {
				return false
			}
		}
		return true
	default:
		return false
	}
}
