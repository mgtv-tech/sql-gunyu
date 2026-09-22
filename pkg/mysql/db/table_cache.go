package db

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"
	"unsafe"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
)

// TableInfoCacheConfig controls shared table statistics cache behavior.
type TableInfoCacheConfig struct {
	// BaseLayer caches table metadata + column/index stats (without raw samples).
	BaseTTL        time.Duration
	MaxBaseEntries int

	// SampleLayer caches raw sampled pages for short-term reuse.
	EnableSampleLayer bool
	SampleTTL         time.Duration
	MaxSampleEntries  int
	// MaxSampleBytes limits total memory budget of sample layer (estimated bytes).
	// Non-positive means unlimited.
	MaxSampleBytes int64
	// MaxSampledRowsPerEntry limits one sample entry size. Non-positive means unlimited.
	MaxSampledRowsPerEntry int

	// SweepInterval controls background expired-entry cleanup cadence.
	// Non-positive disables background sweeper.
	SweepInterval time.Duration
}

func DefaultTableInfoCacheConfig() *TableInfoCacheConfig {
	return &TableInfoCacheConfig{
		BaseTTL:                30 * time.Minute,
		MaxBaseEntries:         128,
		EnableSampleLayer:      true,
		SampleTTL:              10 * time.Minute,
		MaxSampleEntries:       64,
		MaxSampleBytes:         256 * 1024 * 1024,
		MaxSampledRowsPerEntry: 20000,
		SweepInterval:          30 * time.Second,
	}
}

type cacheLayerEntry[T any] struct {
	key       string
	value     T
	weight    int64
	expiresAt time.Time
}

type cacheLayer[T any] struct {
	mu         sync.Mutex
	byKey      map[string]*list.Element
	lru        *list.List
	maxEntries int
	maxBytes   int64
	usedBytes  int64
	ttl        time.Duration
	weightFn   func(v T) int64
}

func newCacheLayer[T any](maxEntries int, maxBytes int64, ttl time.Duration, weightFn func(v T) int64) *cacheLayer[T] {
	if maxEntries < 0 {
		maxEntries = 0
	}
	if maxBytes < 0 {
		maxBytes = 0
	}
	if weightFn == nil {
		weightFn = func(v T) int64 { return 0 }
	}
	return &cacheLayer[T]{
		byKey:      make(map[string]*list.Element),
		lru:        list.New(),
		maxEntries: maxEntries,
		maxBytes:   maxBytes,
		ttl:        ttl,
		weightFn:   weightFn,
	}
}

func (c *cacheLayer[T]) get(key string, now time.Time) (T, bool) {
	var zero T
	if c == nil || c.maxEntries == 0 {
		return zero, false
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	ele, ok := c.byKey[key]
	if !ok {
		return zero, false
	}
	ent := ele.Value.(*cacheLayerEntry[T])
	if now.After(ent.expiresAt) {
		c.deleteElement(ele)
		return zero, false
	}
	c.lru.MoveToFront(ele)
	return ent.value, true
}

func (c *cacheLayer[T]) set(key string, value T, now time.Time) {
	if c == nil || c.maxEntries == 0 || key == "" {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if ele, ok := c.byKey[key]; ok {
		ent := ele.Value.(*cacheLayerEntry[T])
		c.usedBytes -= ent.weight
		ent.value = value
		ent.weight = c.weightFn(value)
		ent.expiresAt = now.Add(c.ttl)
		c.usedBytes += ent.weight
		c.lru.MoveToFront(ele)
		c.evictIfNeededLocked(now)
		return
	}

	ent := &cacheLayerEntry[T]{
		key:       key,
		value:     value,
		weight:    c.weightFn(value),
		expiresAt: now.Add(c.ttl),
	}
	ele := c.lru.PushFront(ent)
	c.byKey[key] = ele
	c.usedBytes += ent.weight
	c.evictIfNeededLocked(now)
}

func (c *cacheLayer[T]) evictIfNeededLocked(now time.Time) {
	if c == nil {
		return
	}
	for c.lru.Len() > c.maxEntries || (c.maxBytes > 0 && c.usedBytes > c.maxBytes) {
		c.deleteElement(c.lru.Back())
	}

	c.pruneExpiredLocked(now)
}

func (c *cacheLayer[T]) deleteElement(ele *list.Element) {
	if c == nil || ele == nil {
		return
	}
	ent := ele.Value.(*cacheLayerEntry[T])
	delete(c.byKey, ent.key)
	c.usedBytes -= ent.weight
	if c.usedBytes < 0 {
		c.usedBytes = 0
	}
	c.lru.Remove(ele)
}

func (c *cacheLayer[T]) pruneExpired(now time.Time) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneExpiredLocked(now)
}

func (c *cacheLayer[T]) pruneExpiredLocked(now time.Time) {
	if c == nil {
		return
	}
	for ele := c.lru.Back(); ele != nil; {
		prev := ele.Prev()
		ent := ele.Value.(*cacheLayerEntry[T])
		if now.After(ent.expiresAt) {
			c.deleteElement(ele)
		}
		ele = prev
	}
}

func (c *cacheLayer[T]) delete(key string) {
	if c == nil || key == "" {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if ele, ok := c.byKey[key]; ok {
		c.deleteElement(ele)
	}
}

type tableInfoLoadCall struct {
	done chan struct{}
	info *TableInfo
	err  error
}

// TableInfoLayeredCache is a process-level shared layered cache.
type TableInfoLayeredCache struct {
	cfg           TableInfoCacheConfig
	canonicalizer relation.Canonicalizer
	base          *cacheLayer[*TableInfo]
	samples       *cacheLayer[[]*PageSample]
	writeMu       sync.Mutex
	loadMu        sync.Mutex
	loadCalls     map[string]*tableInfoLoadCall

	stopCh chan struct{}
	wg     sync.WaitGroup
}

// NewTableInfoLayeredCache constructs a cache with the historical
// case-insensitive, lowercase lookup behavior.
func NewTableInfoLayeredCache(cfg *TableInfoCacheConfig) *TableInfoLayeredCache {
	return NewTableInfoLayeredCacheWithCanonicalizer(cfg, relation.MustCanonicalizer(1))
}

// NewTableInfoLayeredCacheWithCanonicalizer constructs a cache whose relation
// identity rules remain frozen for the lifetime of the cache.
func NewTableInfoLayeredCacheWithCanonicalizer(cfg *TableInfoCacheConfig, canonicalizer relation.Canonicalizer) *TableInfoLayeredCache {
	if cfg == nil {
		cfg = DefaultTableInfoCacheConfig()
	}

	cache := &TableInfoLayeredCache{
		cfg:           *cfg,
		canonicalizer: canonicalizer,
		base:          newCacheLayer[*TableInfo](cfg.MaxBaseEntries, 0, cfg.BaseTTL, nil),
		loadCalls:     make(map[string]*tableInfoLoadCall),
		stopCh:        make(chan struct{}),
	}
	if cfg.EnableSampleLayer {
		var sampleWeightFn func([]*PageSample) int64
		if cfg.MaxSampleBytes > 0 {
			sampleWeightFn = func(v []*PageSample) int64 { return estimatePageSamplesBytes(v) }
		}
		cache.samples = newCacheLayer[[]*PageSample](
			cfg.MaxSampleEntries,
			cfg.MaxSampleBytes,
			cfg.SampleTTL,
			sampleWeightFn,
		)
	}
	if cfg.SweepInterval > 0 {
		cache.wg.Add(1)
		go cache.sweepLoop(cfg.SweepInterval)
	}
	return cache
}

func tableCacheKey(schemaName, tableName string) string {
	return relation.MustCanonicalizer(1).Key(schemaName, tableName).Encode()
}

func cloneTableInfo(src *TableInfo) *TableInfo {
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
		stats.PageSamples = clonePageSamples(src.Stats.PageSamples)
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
	dst.columnNames = append([]string(nil), src.columnNames...)
	dst.columnNamesL = append([]string(nil), src.columnNamesL...)
	dst.primaryKeyColumns = append([]string(nil), src.primaryKeyColumns...)
	dst.autoIncrementCol = cloneColumnMeta(src.autoIncrementCol)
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
func estimatePageSamplesBytes(samples []*PageSample) int64 {
	if len(samples) == 0 {
		return 0
	}

	var total int64
	for _, p := range samples {
		if p == nil {
			continue
		}
		if p.ApproxBytes > 0 {
			total += p.ApproxBytes
			continue
		}
		total += estimatePageSampleBytes(p)
	}
	return total
}

func estimatePageSampleBytes(sample *PageSample) int64 {
	if sample == nil {
		return 0
	}

	total := int64(reflect.TypeOf(PageSample{}).Size())
	if len(sample.Rows) == 0 {
		return total
	}

	state := newEstimateState()
	seenMaps := make(map[uintptr]struct{})

	for _, row := range sample.Rows {
		if row == nil {
			continue
		}
		rv := reflect.ValueOf(row)
		if rv.Kind() == reflect.Map && rv.Pointer() != 0 {
			ptr := rv.Pointer()
			if _, ok := seenMaps[ptr]; !ok {
				seenMaps[ptr] = struct{}{}
				// Approximate map overhead and buckets.
				total += 80 + int64(rv.Len())*32
			}
		}
		for k, v := range row {
			total += int64(len(k))
			total += state.estimateAnyBytes(v, 0)
		}
	}
	return total
}

const (
	maxEstimateDepth       = 8
	maxEstimateNodes       = 4096
	maxMapSampleEntries    = 16
	maxSliceSampleElements = 16
)

type estimateState struct {
	seenStrData map[uintptr]struct{}
	seenBytes   map[uintptr]struct{}
	seenRefs    map[uintptr]struct{}
	nodes       int
}

func newEstimateState() *estimateState {
	return &estimateState{
		seenStrData: make(map[uintptr]struct{}),
		seenBytes:   make(map[uintptr]struct{}),
		seenRefs:    make(map[uintptr]struct{}),
	}
}

func (s *estimateState) canContinue(depth int) bool {
	if s == nil {
		return false
	}
	if depth > maxEstimateDepth || s.nodes >= maxEstimateNodes {
		return false
	}
	s.nodes++
	return true
}

func (s *estimateState) markRef(ptr uintptr) bool {
	if ptr == 0 {
		return false
	}
	if _, ok := s.seenRefs[ptr]; ok {
		return true
	}
	s.seenRefs[ptr] = struct{}{}
	return false
}

func (s *estimateState) estimateAnyBytes(v any, depth int) int64 {
	if !s.canContinue(depth) || v == nil {
		return 0
	}

	switch x := v.(type) {
	case string:
		if x == "" {
			return 0
		}
		ptr := uintptr(unsafe.Pointer(unsafe.StringData(x)))
		if ptr == 0 {
			return 0
		}
		if _, ok := s.seenStrData[ptr]; ok {
			return 0
		}
		s.seenStrData[ptr] = struct{}{}
		return int64(len(x))
	case []byte:
		if len(x) == 0 {
			return 0
		}
		ptr := uintptr(unsafe.Pointer(&x[0]))
		if ptr == 0 {
			return 0
		}
		if _, ok := s.seenBytes[ptr]; ok {
			return 0
		}
		s.seenBytes[ptr] = struct{}{}
		return int64(cap(x))
	case int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64,
		float32, float64, bool:
		return int64(reflect.TypeOf(v).Size())
	default:
		rv := reflect.ValueOf(v)
		if !rv.IsValid() {
			return 0
		}
		// Base object size + recursively referenced memory.
		return int64(rv.Type().Size()) + s.estimateReferencedBytes(rv, depth+1)
	}
}

// estimateReferencedBytes estimates memory reachable from rv, excluding rv's own inline storage.
func (s *estimateState) estimateReferencedBytes(rv reflect.Value, depth int) int64 {
	if !s.canContinue(depth) || !rv.IsValid() {
		return 0
	}

	switch rv.Kind() {
	case reflect.Interface:
		if rv.IsNil() {
			return 0
		}
		elem := rv.Elem()
		return int64(elem.Type().Size()) + s.estimateReferencedBytes(elem, depth+1)

	case reflect.Pointer:
		if rv.IsNil() {
			return 0
		}
		ptr := rv.Pointer()
		if s.markRef(ptr) {
			return 0
		}
		elem := rv.Elem()
		return int64(elem.Type().Size()) + s.estimateReferencedBytes(elem, depth+1)

	case reflect.String:
		return s.estimateAnyBytes(rv.String(), depth+1)

	case reflect.Slice:
		if rv.IsNil() {
			return 0
		}
		// []byte is handled as a special fast path.
		if rv.Type().Elem().Kind() == reflect.Uint8 {
			if b, ok := rv.Interface().([]byte); ok {
				return s.estimateAnyBytes(b, depth+1)
			}
		}

		ptr := rv.Pointer()
		if s.markRef(ptr) {
			return 0
		}

		elemType := rv.Type().Elem()
		size := int64(rv.Cap()) * int64(elemType.Size())
		if !typeMayReference(elemType) {
			return size
		}

		limit := rv.Len()
		if limit > maxSliceSampleElements {
			limit = maxSliceSampleElements
		}
		if limit == 0 {
			return size
		}

		var sampleRefBytes int64
		for i := 0; i < limit; i++ {
			sampleRefBytes += s.estimateReferencedBytes(rv.Index(i), depth+1)
		}
		if rv.Len() > limit {
			sampleRefBytes = sampleRefBytes * int64(rv.Len()) / int64(limit)
		}
		return size + sampleRefBytes

	case reflect.Array:
		if rv.Len() == 0 || !typeMayReference(rv.Type().Elem()) {
			return 0
		}
		limit := rv.Len()
		if limit > maxSliceSampleElements {
			limit = maxSliceSampleElements
		}
		var sampleRefBytes int64
		for i := 0; i < limit; i++ {
			sampleRefBytes += s.estimateReferencedBytes(rv.Index(i), depth+1)
		}
		if rv.Len() > limit {
			sampleRefBytes = sampleRefBytes * int64(rv.Len()) / int64(limit)
		}
		return sampleRefBytes

	case reflect.Map:
		if rv.IsNil() {
			return 0
		}
		ptr := rv.Pointer()
		if s.markRef(ptr) {
			return 0
		}

		size := int64(80 + rv.Len()*32)
		iter := rv.MapRange()
		sampled := 0
		var sampleBytes int64
		for iter.Next() {
			if sampled >= maxMapSampleEntries {
				break
			}
			sampleBytes += s.estimateReferencedBytes(iter.Key(), depth+1)
			sampleBytes += s.estimateReferencedBytes(iter.Value(), depth+1)
			sampled++
		}
		if sampled > 0 && rv.Len() > sampled {
			sampleBytes = sampleBytes * int64(rv.Len()) / int64(sampled)
		}
		return size + sampleBytes

	case reflect.Struct:
		var size int64
		for i := 0; i < rv.NumField(); i++ {
			size += s.estimateReferencedBytes(rv.Field(i), depth+1)
		}
		return size

	default:
		return 0
	}
}

func typeMayReference(t reflect.Type) bool {
	if t == nil {
		return false
	}
	switch t.Kind() {
	case reflect.String, reflect.Slice, reflect.Map, reflect.Pointer, reflect.Interface:
		return true
	case reflect.Array:
		return typeMayReference(t.Elem())
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			if typeMayReference(t.Field(i).Type) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// Canonicalizer returns the immutable relation canonicalizer used by the cache.
func (c *TableInfoLayeredCache) Canonicalizer() relation.Canonicalizer {
	if c == nil {
		return relation.MustCanonicalizer(1)
	}
	return c.canonicalizer
}

func (c *TableInfoLayeredCache) relationKey(schemaName, tableName string) relation.Key {
	return c.canonicalizer.Key(schemaName, tableName)
}

func (c *TableInfoLayeredCache) GetTableInfo(schemaName, tableName string) (*TableInfo, bool) {
	if c == nil {
		return nil, false
	}
	return c.GetTableInfoByKey(c.relationKey(schemaName, tableName))
}

// GetTableInfoByKey returns an independent copy of cached table information.
func (c *TableInfoLayeredCache) GetTableInfoByKey(key relation.Key) (*TableInfo, bool) {
	if c == nil {
		return nil, false
	}
	return c.getTableInfo(key.Encode(), time.Now())
}

func (c *TableInfoLayeredCache) getTableInfo(key string, now time.Time) (*TableInfo, bool) {
	base, ok := c.base.get(key, now)
	if !ok || base == nil {
		return nil, false
	}

	out := cloneTableInfo(base)
	if out == nil || out.Stats == nil {
		return out, true
	}

	if c.samples == nil {
		return out, true
	}
	if samplePages, ok := c.samples.get(key, now); ok {
		out.Stats.PageSamples = clonePageSamples(samplePages)
	}
	return out, true
}

func (c *TableInfoLayeredCache) SetTableInfo(schemaName, tableName string, ti *TableInfo) {
	if c == nil {
		return
	}
	c.SetTableInfoByKey(c.relationKey(schemaName, tableName), ti)
}

func tableInfoCacheDetailRank(info *TableInfo) int {
	switch {
	case tableInfoSatisfiesDetail(info, tableInfoDetailSamples):
		return int(tableInfoDetailSamples)
	case tableInfoSatisfiesDetail(info, tableInfoDetailStats):
		return int(tableInfoDetailStats)
	case tableInfoSatisfiesDetail(info, tableInfoDetailBase):
		return int(tableInfoDetailBase)
	default:
		return -1
	}
}

// SetTableInfoByKey explicitly replaces cached table information under a canonical relation key.
func (c *TableInfoLayeredCache) SetTableInfoByKey(key relation.Key, ti *TableInfo) {
	if c == nil || ti == nil {
		return
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.setTableInfo(key.Encode(), ti, time.Now())
}

func (c *TableInfoLayeredCache) setTableInfoMonotonic(key relation.Key, ti *TableInfo) {
	if c == nil || ti == nil {
		return
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	now := time.Now()
	encoded := key.Encode()
	if existing, ok := c.getTableInfo(encoded, now); ok && tableInfoCacheDetailRank(existing) > tableInfoCacheDetailRank(ti) {
		return
	}
	c.setTableInfo(encoded, ti, now)
}

func (c *TableInfoLayeredCache) setTableInfo(key string, ti *TableInfo, now time.Time) {
	if c.samples != nil {
		c.samples.delete(key)
	}
	base := cloneTableInfo(ti)
	if base != nil && base.Stats != nil {
		base.Stats.PageSamples = nil
	}
	c.base.set(key, base, now)

	if c.samples == nil || ti.Stats == nil || len(ti.Stats.PageSamples) == 0 {
		return
	}
	if c.cfg.MaxSampledRowsPerEntry > 0 && sampledRows(ti.Stats.PageSamples) > c.cfg.MaxSampledRowsPerEntry {
		return
	}
	c.samples.set(key, clonePageSamples(ti.Stats.PageSamples), now)
}

func (c *TableInfoLayeredCache) loadTableInfo(
	ctx context.Context,
	key relation.Key,
	detail tableInfoDetail,
	loader func() (*TableInfo, error),
) (*TableInfo, error) {
	if c == nil {
		return loader()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	flightKey := fmt.Sprintf("%s:%d", key.Encode(), detail)
	c.loadMu.Lock()
	if call := c.loadCalls[flightKey]; call != nil {
		c.loadMu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-call.done:
			if ctx.Err() == nil && (errors.Is(call.err, context.Canceled) || errors.Is(call.err, context.DeadlineExceeded)) {
				return c.loadTableInfo(ctx, key, detail, loader)
			}
			return cloneTableInfo(call.info), call.err
		}
	}
	call := &tableInfoLoadCall{done: make(chan struct{})}
	c.loadCalls[flightKey] = call
	c.loadMu.Unlock()

	// The leader performs the load synchronously. This keeps a request-pinned
	// connection inside its gorm.Connection callback until all of its database
	// work has stopped, while followers may still cancel independently.
	if cached, ok := c.GetTableInfoByKey(key); ok && tableInfoSatisfiesDetail(cached, detail) {
		call.info = cached
	} else {
		call.info, call.err = loader()
		if call.err == nil && call.info != nil {
			c.setTableInfoMonotonic(key, call.info)
		}
	}

	c.loadMu.Lock()
	delete(c.loadCalls, flightKey)
	close(call.done)
	c.loadMu.Unlock()
	return cloneTableInfo(call.info), call.err
}

func (c *TableInfoLayeredCache) InvalidateTable(schemaName, tableName string) {
	if c == nil {
		return
	}
	c.InvalidateRelation(c.relationKey(schemaName, tableName))
}

// InvalidateRelation removes every cached detail level for one canonical relation key.
func (c *TableInfoLayeredCache) InvalidateRelation(key relation.Key) {
	if c == nil {
		return
	}

	encoded := key.Encode()
	c.base.delete(encoded)
	if c.samples != nil {
		c.samples.delete(encoded)
	}
}

func (c *TableInfoLayeredCache) InvalidateTableAll(schemaName, tableName string) {
	c.InvalidateTable(schemaName, tableName)
}

func (c *TableInfoLayeredCache) sweepLoop(interval time.Duration) {
	defer c.wg.Done()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			now := time.Now()
			c.base.pruneExpired(now)
			if c.samples != nil {
				c.samples.pruneExpired(now)
			}
		case <-c.stopCh:
			return
		}
	}
}

// Close stops cache background worker.
func (c *TableInfoLayeredCache) Close() {
	if c == nil {
		return
	}
	select {
	case <-c.stopCh:
		// already closed
	default:
		close(c.stopCh)
	}
	c.wg.Wait()
}
