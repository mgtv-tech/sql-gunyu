package db

import "github.com/mgtv-tech/sql-gunyu/pkg/collections"

func cloneTableInfo(src *TableInfo) *TableInfo {
	return cloneTableInfoWithSamples(src, true)
}

func cloneTableInfoWithSamples(src *TableInfo, includeSamples bool) *TableInfo {
	if src == nil {
		return nil
	}
	dst := *src

	columnMetas := make(map[*TableColumnMeta]*TableColumnMeta)
	indexMetas := make(map[*TableIndexMeta]*TableIndexMeta)
	columnStats := make(map[*ColumnStats]*ColumnStats)
	indexStats := make(map[*IndexStats]*IndexStats)
	columnInfos := make(map[*TableColumnInfo]*TableColumnInfo)
	indexInfos := make(map[*TableIndexInfo]*TableIndexInfo)

	cloneColumnMeta := func(src *TableColumnMeta) *TableColumnMeta {
		if src == nil {
			return nil
		}
		if cloned := columnMetas[src]; cloned != nil {
			return cloned
		}
		cloned := *src
		columnMetas[src] = &cloned
		return &cloned
	}
	cloneIndexMeta := func(src *TableIndexMeta) *TableIndexMeta {
		if src == nil {
			return nil
		}
		if cloned := indexMetas[src]; cloned != nil {
			return cloned
		}
		cloned := *src
		cloned.Columns = clonePointerSlice(src.Columns)
		indexMetas[src] = &cloned
		return &cloned
	}
	cloneColumnStats := func(src *ColumnStats) *ColumnStats {
		if src == nil {
			return nil
		}
		if cloned := columnStats[src]; cloned != nil {
			return cloned
		}
		cloned := *src
		cloned.MinValue = cloneCacheValue(src.MinValue)
		cloned.MaxValue = cloneCacheValue(src.MaxValue)
		columnStats[src] = &cloned
		return &cloned
	}
	cloneIndexStats := func(src *IndexStats) *IndexStats {
		if src == nil {
			return nil
		}
		if cloned := indexStats[src]; cloned != nil {
			return cloned
		}
		cloned := *src
		cloned.Columns = clonePointerSlice(src.Columns)
		cloned.PrefixCardinalities = append([]int64(nil), src.PrefixCardinalities...)
		cloned.columnStats = make([]*ColumnStats, len(src.columnStats))
		indexStats[src] = &cloned
		for i, stat := range src.columnStats {
			cloned.columnStats[i] = cloneColumnStats(stat)
		}
		return &cloned
	}

	if src.Meta != nil {
		meta := *src.Meta
		meta.Columns = make([]*TableColumnMeta, len(src.Meta.Columns))
		for i, column := range src.Meta.Columns {
			meta.Columns[i] = cloneColumnMeta(column)
		}
		if src.Meta.ColumnMap != nil {
			meta.ColumnMap = collections.NewMap[string, *TableColumnMeta]()
			src.Meta.ColumnMap.Each(func(key string, value *TableColumnMeta) {
				meta.ColumnMap.Set(key, cloneColumnMeta(value))
			})
		}
		if src.Meta.Indexes != nil {
			meta.Indexes = collections.NewMap[string, *TableIndexMeta]()
			src.Meta.Indexes.Each(func(key string, value *TableIndexMeta) {
				meta.Indexes.Set(key, cloneIndexMeta(value))
			})
		}
		meta.Partitions = clonePointerSlice(src.Meta.Partitions)
		dst.Meta = &meta
	}
	if src.Stats != nil {
		stats := *src.Stats
		stats.Columns = make([]*ColumnStats, len(src.Stats.Columns))
		for i, stat := range src.Stats.Columns {
			stats.Columns[i] = cloneColumnStats(stat)
		}
		if src.Stats.columnsMap != nil {
			stats.columnsMap = collections.NewMap[string, *ColumnStats]()
			src.Stats.columnsMap.Each(func(key string, value *ColumnStats) {
				stats.columnsMap.Set(key, cloneColumnStats(value))
			})
		}
		stats.Indexes = make([]*IndexStats, len(src.Stats.Indexes))
		for i, stat := range src.Stats.Indexes {
			stats.Indexes[i] = cloneIndexStats(stat)
		}
		if src.Stats.Histograms != nil {
			stats.Histograms = make(map[string]*Histogram, len(src.Stats.Histograms))
			for key, histogram := range src.Stats.Histograms {
				stats.Histograms[key] = cloneHistogram(histogram)
			}
		}
		if includeSamples {
			stats.PageSamples = clonePageSamples(src.Stats.PageSamples)
		} else {
			stats.PageSamples = nil
			stats.samplesCollected = false
		}
		if src.Stats.OptimizerSwitches != nil {
			optimizerSwitches := *src.Stats.OptimizerSwitches
			stats.OptimizerSwitches = &optimizerSwitches
		}
		dst.Stats = &stats
	}
	if src.PageConfig != nil {
		pageConfig := *src.PageConfig
		dst.PageConfig = &pageConfig
	}

	cloneColumnInfo := func(src *TableColumnInfo) *TableColumnInfo {
		if src == nil {
			return nil
		}
		if cloned := columnInfos[src]; cloned != nil {
			return cloned
		}
		cloned := *src
		cloned.Meta = cloneColumnMeta(src.Meta)
		cloned.Stats = cloneColumnStats(src.Stats)
		columnInfos[src] = &cloned
		return &cloned
	}
	cloneIndexInfo := func(src *TableIndexInfo) *TableIndexInfo {
		if src == nil {
			return nil
		}
		if cloned := indexInfos[src]; cloned != nil {
			return cloned
		}
		cloned := *src
		cloned.Meta = cloneIndexMeta(src.Meta)
		cloned.Stats = cloneIndexStats(src.Stats)
		indexInfos[src] = &cloned
		return &cloned
	}
	dst.Columns = make([]*TableColumnInfo, len(src.Columns))
	for i, column := range src.Columns {
		dst.Columns[i] = cloneColumnInfo(column)
	}
	dst.Indexes = make([]*TableIndexInfo, len(src.Indexes))
	for i, index := range src.Indexes {
		dst.Indexes[i] = cloneIndexInfo(index)
	}
	dst.ColIndexes = cloneIndexInfoMap(src.ColIndexes, cloneIndexInfo)
	dst.FirstColIndexes = cloneIndexInfoMap(src.FirstColIndexes, cloneIndexInfo)
	dst.CompositeIndexCols = cloneIndexInfoMap(src.CompositeIndexCols, cloneIndexInfo)
	dst.initDerivedCaches()
	return &dst
}

func cloneIndexInfoMap(src map[string][]*TableIndexInfo, clone func(*TableIndexInfo) *TableIndexInfo) map[string][]*TableIndexInfo {
	if src == nil {
		return nil
	}
	dst := make(map[string][]*TableIndexInfo, len(src))
	for key, indexes := range src {
		dst[key] = make([]*TableIndexInfo, len(indexes))
		for i, index := range indexes {
			dst[key][i] = clone(index)
		}
	}
	return dst
}

func clonePointerSlice[T any](src []*T) []*T {
	if src == nil {
		return nil
	}
	dst := make([]*T, len(src))
	for i, value := range src {
		if value != nil {
			cloned := *value
			dst[i] = &cloned
		}
	}
	return dst
}

func cloneHistogram(src *Histogram) *Histogram {
	if src == nil {
		return nil
	}
	dst := *src
	dst.Buckets = append([]HistogramBucket(nil), src.Buckets...)
	for i := range dst.Buckets {
		dst.Buckets[i].LowerBound = cloneCacheValue(src.Buckets[i].LowerBound)
		dst.Buckets[i].UpperBound = cloneCacheValue(src.Buckets[i].UpperBound)
	}
	return &dst
}

// cloneCacheValue deep-copies mutable first-class cache values ([]byte, []any,
// map[string]any). Scalar SQL values (nil, bool, numeric types, string,
// time.Time) are immutable by value and returned as-is.
func cloneCacheValue(value any) any {
	switch typed := value.(type) {
	case []byte:
		return append([]byte(nil), typed...)
	case []any:
		dst := make([]any, len(typed))
		for i, item := range typed {
			dst[i] = cloneCacheValue(item)
		}
		return dst
	case map[string]any:
		dst := make(map[string]any, len(typed))
		for key, item := range typed {
			dst[key] = cloneCacheValue(item)
		}
		return dst
	default:
		return value
	}
}

func clonePageSamples(samples []*PageSample) []*PageSample {
	if len(samples) == 0 {
		return nil
	}
	dst := make([]*PageSample, len(samples))
	for i, sample := range samples {
		if sample == nil {
			continue
		}
		cloned := *sample
		cloned.Rows = make([]map[string]any, len(sample.Rows))
		for rowIndex, row := range sample.Rows {
			if row == nil {
				continue
			}
			cloned.Rows[rowIndex] = make(map[string]any, len(row))
			for key, value := range row {
				cloned.Rows[rowIndex][key] = cloneCacheValue(value)
			}
		}
		dst[i] = &cloned
	}
	return dst
}
