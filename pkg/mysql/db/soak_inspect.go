//go:build soak

package db

import (
	"time"

	cachecore "git.imgo.tv/ft/sql-gunyu/internal/cache"
)

// SoakCacheSnapshot exposes bounded storage counters without touching LRU state.
type SoakCacheSnapshot struct {
	Config                      TableInfoCacheConfig
	Layers                      map[string]cachecore.Stats
	EstimatedBytes              map[string]int64
	TableGenerations, LoadCalls int
}

// SoakInspect reads cache counters using the owning locks.
func (c *TableInfoLayeredCache) SoakInspect() SoakCacheSnapshot {
	if c == nil {
		return SoakCacheSnapshot{}
	}
	c.writeMu.RLock()
	s := SoakCacheSnapshot{
		Config: c.cfg,
		Layers: map[string]cachecore.Stats{
			"base":              c.base.Stats(),
			"samples":           c.samples.Stats(),
			"statsFingerprints": c.statsFingerprints.Stats(),
			"virtualIndexStats": c.virtualIndexStats.Stats(),
		},
		TableGenerations: len(c.tableGenerations),
	}
	s.EstimatedBytes = map[string]int64{"samples": s.Layers["samples"].UsedBytes}
	now := time.Now()
	for _, e := range c.base.Snapshot(now).Entries {
		s.EstimatedBytes["base"] += int64(len(e.Key)) + estimateSoakTableInfoBytes(e.Value)
	}
	for _, e := range c.statsFingerprints.Snapshot(now).Entries {
		s.EstimatedBytes["statsFingerprints"] += int64(len(e.Key) + len(e.Value))
	}
	for _, e := range c.virtualIndexStats.Snapshot(now).Entries {
		s.EstimatedBytes["virtualIndexStats"] += int64(len(e.Key)) + estimateSoakIndexStatsBytes(&e.Value, nil)
	}
	c.writeMu.RUnlock()
	c.loadMu.Lock()
	s.LoadCalls = len(c.loadCalls)
	c.loadMu.Unlock()
	return s
}

func estimateSoakTableInfoBytes(ti *TableInfo) int64 {
	if ti == nil {
		return 0
	}
	var total int64 = 240
	total += int64(len(ti.CreateTableSQL) + len(ti.CreateTableError))
	total += estimateSoakStringSliceBytes(ti.columnNames)
	total += estimateSoakStringSliceBytes(ti.columnNamesL)
	total += estimateSoakStringSliceBytes(ti.primaryKeyColumns)

	seenColMeta := make(map[*TableColumnMeta]struct{})
	seenIdxMeta := make(map[*TableIndexMeta]struct{})
	seenColStats := make(map[*ColumnStats]struct{})
	seenIdxStats := make(map[*IndexStats]struct{})

	if ti.Meta != nil {
		m := ti.Meta
		total += 320 + int64(len(m.Catalog)+len(m.Schema)+len(m.Name)+len(m.Type)+len(m.Engine)+
			len(m.RowFormat)+len(m.Collation)+len(m.CreateOptions)+len(m.Comment))
		total += int64(len(m.Columns)) * 8
		for _, col := range m.Columns {
			total += estimateSoakColumnMetaBytes(col, seenColMeta)
		}
		if m.ColumnMap != nil {
			total += int64(mapHeaderBytes + m.ColumnMap.Len()*mapEntryOverheadBytes)
			m.ColumnMap.Each(func(k string, col *TableColumnMeta) {
				total += int64(len(k)) + estimateSoakColumnMetaBytes(col, seenColMeta)
			})
		}
		if m.Indexes != nil {
			total += int64(mapHeaderBytes + m.Indexes.Len()*mapEntryOverheadBytes)
			m.Indexes.Each(func(k string, idx *TableIndexMeta) {
				total += int64(len(k)) + estimateSoakIndexMetaBytes(idx, seenIdxMeta)
			})
		}
		total += int64(len(m.Partitions)) * 8
		for _, part := range m.Partitions {
			if part == nil {
				continue
			}
			total += 160 + int64(len(part.Name)+len(part.Method)+len(part.Expression)+len(part.Description)+
				len(part.SubpartitionName)+len(part.SubpartitionMethod)+len(part.SubpartitionExpression))
		}
	}

	if ti.Stats != nil {
		st := ti.Stats
		total += 240 + int64(len(st.Database)+len(st.Table)+len(st.SamplingMethod))
		total += int64(len(st.Columns)) * 8
		for _, col := range st.Columns {
			total += estimateSoakColumnStatsBytes(col, seenColStats)
		}
		if st.columnsMap != nil {
			total += int64(mapHeaderBytes + st.columnsMap.Len()*mapEntryOverheadBytes)
			st.columnsMap.Each(func(k string, col *ColumnStats) {
				total += int64(len(k)) + estimateSoakColumnStatsBytes(col, seenColStats)
			})
		}
		total += int64(len(st.Indexes)) * 8
		for _, idx := range st.Indexes {
			if idx == nil {
				continue
			}
			if _, ok := seenIdxStats[idx]; !ok {
				seenIdxStats[idx] = struct{}{}
				total += estimateSoakIndexStatsBytes(idx, seenColStats)
			}
		}
		if len(st.Histograms) > 0 {
			total += int64(mapHeaderBytes + len(st.Histograms)*mapEntryOverheadBytes)
			for k, h := range st.Histograms {
				total += int64(len(k)) + estimateSoakHistogramBytes(h)
			}
		}
		if st.OptimizerSwitches != nil {
			total += 32
		}
	}

	if ti.PageConfig != nil {
		total += 72
	}

	total += int64(len(ti.Columns)) * 24
	for _, col := range ti.Columns {
		if col == nil {
			continue
		}
		total += estimateSoakColumnMetaBytes(col.Meta, seenColMeta)
		total += estimateSoakColumnStatsBytes(col.Stats, seenColStats)
	}
	total += int64(len(ti.Indexes)) * 24
	for _, idx := range ti.Indexes {
		if idx == nil {
			continue
		}
		total += estimateSoakIndexMetaBytes(idx.Meta, seenIdxMeta)
		if idx.Stats != nil {
			if _, ok := seenIdxStats[idx.Stats]; !ok {
				seenIdxStats[idx.Stats] = struct{}{}
				total += estimateSoakIndexStatsBytes(idx.Stats, seenColStats)
			}
		}
	}
	total += estimateSoakIndexInfoMapBytes(ti.ColIndexes)
	total += estimateSoakIndexInfoMapBytes(ti.FirstColIndexes)
	total += estimateSoakIndexInfoMapBytes(ti.CompositeIndexCols)
	return total
}

func estimateSoakStringSliceBytes(ss []string) int64 {
	if len(ss) == 0 {
		return 0
	}
	total := int64(len(ss)) * 16
	for _, s := range ss {
		total += int64(len(s))
	}
	return total
}

func estimateSoakColumnMetaBytes(col *TableColumnMeta, seen map[*TableColumnMeta]struct{}) int64 {
	if col == nil {
		return 0
	}
	if _, ok := seen[col]; ok {
		return 0
	}
	seen[col] = struct{}{}
	return 320 + int64(len(col.TableCatalog)+len(col.TableSchema)+len(col.TableName)+
		len(col.Name)+len(col.NameL)+len(col.ColumnDefault)+len(col.DataType)+
		len(col.CharacterSetName)+len(col.CollationName)+len(col.ColumnType)+
		len(col.ColumnKey)+len(col.Extra)+len(col.Privileges)+len(col.ColumnComment)+
		len(col.IsGenerated)+len(col.GenerationExpression))
}

func estimateSoakIndexMetaBytes(idx *TableIndexMeta, seen map[*TableIndexMeta]struct{}) int64 {
	if idx == nil {
		return 0
	}
	if _, ok := seen[idx]; ok {
		return 0
	}
	seen[idx] = struct{}{}
	total := int64(56 + len(idx.Table) + len(idx.Name) + len(idx.Columns)*8)
	for _, col := range idx.Columns {
		if col == nil {
			continue
		}
		total += 112 + int64(len(col.keyDirection)+len(col.indexType)+len(col.IndexName)+len(col.ColumnName)+len(col.ColumnNameL))
	}
	return total
}

func estimateSoakColumnStatsBytes(col *ColumnStats, seen map[*ColumnStats]struct{}) int64 {
	if col == nil {
		return 0
	}
	if seen != nil {
		if _, ok := seen[col]; ok {
			return 0
		}
		seen[col] = struct{}{}
	}
	minBytes, _ := estimateCacheValueBytes(col.MinValue, 0)
	maxBytes, _ := estimateCacheValueBytes(col.MaxValue, 0)
	return 88 + int64(len(col.Name)+len(col.DataType)) + minBytes + maxBytes
}

func estimateSoakIndexStatsBytes(st *IndexStats, seenColStats map[*ColumnStats]struct{}) int64 {
	if st == nil {
		return 0
	}
	total := int64(144 + len(st.Name) + len(st.Columns)*8 + len(st.PrefixCardinalities)*8 + len(st.columnStats)*8)
	for _, col := range st.Columns {
		if col == nil {
			continue
		}
		total += 48 + int64(len(col.Name)+len(col.NameL))
	}
	for _, cs := range st.columnStats {
		total += estimateSoakColumnStatsBytes(cs, seenColStats)
	}
	return total
}

func estimateSoakHistogramBytes(h *Histogram) int64 {
	if h == nil {
		return 0
	}
	total := int64(120 + len(h.ColumnName) + len(h.HistogramType) + len(h.DataType) +
		len(h.CharsetName) + len(h.CollationName) + len(h.Buckets)*56)
	for i := range h.Buckets {
		lb, _ := estimateCacheValueBytes(h.Buckets[i].LowerBound, 0)
		ub, _ := estimateCacheValueBytes(h.Buckets[i].UpperBound, 0)
		total += lb + ub
	}
	return total
}

func estimateSoakIndexInfoMapBytes(m map[string][]*TableIndexInfo) int64 {
	if len(m) == 0 {
		return 0
	}
	total := int64(mapHeaderBytes + len(m)*mapEntryOverheadBytes)
	for k, v := range m {
		total += int64(len(k) + len(v)*8)
	}
	return total
}
