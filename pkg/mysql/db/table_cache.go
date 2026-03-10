package db

import (
	"container/list"
	"reflect"
	"strings"
	"sync"
	"time"
	"unsafe"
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
		SampleTTL:              5 * time.Minute,
		MaxSampleEntries:       16,
		MaxSampleBytes:         64 * 1024 * 1024,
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

// TableInfoLayeredCache is a process-level shared layered cache.
type TableInfoLayeredCache struct {
	cfg     TableInfoCacheConfig
	base    *cacheLayer[*TableInfo]
	samples *cacheLayer[[]*PageSample]

	stopCh chan struct{}
	wg     sync.WaitGroup
}

func NewTableInfoLayeredCache(cfg *TableInfoCacheConfig) *TableInfoLayeredCache {
	if cfg == nil {
		cfg = DefaultTableInfoCacheConfig()
	}

	cache := &TableInfoLayeredCache{
		cfg:    *cfg,
		base:   newCacheLayer[*TableInfo](cfg.MaxBaseEntries, 0, cfg.BaseTTL, nil),
		stopCh: make(chan struct{}),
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
	return strings.ToLower(schemaName) + "." + strings.ToLower(tableName)
}

func shallowCloneTableInfo(src *TableInfo) *TableInfo {
	if src == nil {
		return nil
	}
	dst := *src
	if src.Stats != nil {
		statsCopy := *src.Stats
		dst.Stats = &statsCopy
	}
	return &dst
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

func clonePageSamplesHeader(samples []*PageSample) []*PageSample {
	if len(samples) == 0 {
		return nil
	}
	dup := make([]*PageSample, len(samples))
	copy(dup, samples)
	return dup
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
		p.ApproxBytes = estimatePageSampleBytes(p)
		total += p.ApproxBytes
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

func (c *TableInfoLayeredCache) GetTableInfo(schemaName, tableName string) (*TableInfo, bool) {
	if c == nil {
		return nil, false
	}
	now := time.Now()
	key := tableCacheKey(schemaName, tableName)

	base, ok := c.base.get(key, now)
	if !ok || base == nil {
		return nil, false
	}

	out := shallowCloneTableInfo(base)
	if out == nil || out.Stats == nil {
		return out, true
	}

	if c.samples == nil {
		return out, true
	}
	if samplePages, ok := c.samples.get(key, now); ok {
		out.Stats.PageSamples = clonePageSamplesHeader(samplePages)
	}
	return out, true
}

func (c *TableInfoLayeredCache) SetTableInfo(schemaName, tableName string, ti *TableInfo) {
	if c == nil || ti == nil {
		return
	}
	now := time.Now()
	key := tableCacheKey(schemaName, tableName)

	base := shallowCloneTableInfo(ti)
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
	c.samples.set(key, clonePageSamplesHeader(ti.Stats.PageSamples), now)
}

func (c *TableInfoLayeredCache) InvalidateTable(schemaName, tableName string) {
	if c == nil {
		return
	}

	key := tableCacheKey(schemaName, tableName)
	c.base.delete(key)
}

func (c *TableInfoLayeredCache) InvalidateTableAll(schemaName, tableName string) {
	if c == nil {
		return
	}

	key := tableCacheKey(schemaName, tableName)
	c.base.delete(key)
	if c.samples != nil {
		c.samples.delete(key)
	}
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
