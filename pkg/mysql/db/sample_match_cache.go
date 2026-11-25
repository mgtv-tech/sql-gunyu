package db

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"
)

// DefaultSampleMatchCacheMaxEntries bounds per-request sample match memoization.
const DefaultSampleMatchCacheMaxEntries = 4096

// SampleMatchStats reports sample-scan activity for one request-scoped cache.
type SampleMatchStats struct {
	Scans           int64
	RowsCompared    int64
	CacheHits       int64
	CacheMisses     int64
	SkippedDueToCap int64
}

type sampleMatchOp uint8

const (
	sampleOpEq sampleMatchOp = iota + 1
	sampleOpIn
	sampleOpRange
	sampleOpExistInt
	sampleOpExistStr
)

// samplePopulationKey uniquely identifies a relation's sampled page population
// for a single request. It guards relation binding, sample revision, slice
// identity, and page/row structure.
type samplePopulationKey struct {
	schema         string
	table          string
	sampleRevision uint64
	contentScope   string
	pagesPtr       uintptr
	pagesLen       int
	totalRows      int64
	pagesDigest    uint64
}

type sampleValueKind uint8

const (
	sampleValNil sampleValueKind = iota
	sampleValString
	sampleValBytes
	sampleValNumber
	sampleValOther
)

// sampleValueKey captures the exact equivalence class of a predicate target
// under ValuesEqual or compareAny.
type sampleValueKey struct {
	kind    sampleValueKind
	strVal  string
	numBits uint64
}

type sampleMatchKey struct {
	pop       samplePopulationKey
	op        sampleMatchOp
	column    string
	collation string
	v1        sampleValueKey
	v2        sampleValueKey
	flags     uint8
	inDigest  [32]byte
}

type sampleMatchValue struct {
	matched int64
	total   int64
	freq    float64
	valid   bool
}

type sampleMatchStore struct {
	mu         sync.RWMutex
	maxEntries int
	entries    map[sampleMatchKey]sampleMatchValue

	scans           atomic.Int64
	rowsCompared    atomic.Int64
	cacheHits       atomic.Int64
	cacheMisses     atomic.Int64
	skippedDueToCap atomic.Int64
}

// SampleMatchCache provides request-scoped, bounded, concurrency-safe reuse of
// page-sample match counts across baseline and candidate evaluations.
type SampleMatchCache struct {
	store        *sampleMatchStore
	contentScope string
}

// NewSampleMatchCache constructs a bounded cache. maxEntries <= 0 disables
// storing results while still recording scan and row-comparison counters.
func NewSampleMatchCache(maxEntries int) *SampleMatchCache {
	var entries map[sampleMatchKey]sampleMatchValue
	if maxEntries > 0 {
		capHint := maxEntries
		if capHint > 64 {
			capHint = 64
		}
		entries = make(map[sampleMatchKey]sampleMatchValue, capHint)
	}
	return &SampleMatchCache{
		store: &sampleMatchStore{
			maxEntries: maxEntries,
			entries:    entries,
		},
	}
}

// WithScope returns a lightweight view sharing the same bounded storage and
// counters while isolating cache keys by contentScope (e.g. a stats content
// fingerprint for unregistered mutable TableInfo inputs).
func (c *SampleMatchCache) WithScope(contentScope string) *SampleMatchCache {
	if c == nil {
		return nil
	}
	if c.contentScope == contentScope {
		return c
	}
	return &SampleMatchCache{
		store:        c.store,
		contentScope: contentScope,
	}
}

// Stats returns a snapshot of scan, row-comparison, and cache-hit counters.
func (c *SampleMatchCache) Stats() SampleMatchStats {
	if c == nil || c.store == nil {
		return SampleMatchStats{}
	}
	return SampleMatchStats{
		Scans:           c.store.scans.Load(),
		RowsCompared:    c.store.rowsCompared.Load(),
		CacheHits:       c.store.cacheHits.Load(),
		CacheMisses:     c.store.cacheMisses.Load(),
		SkippedDueToCap: c.store.skippedDueToCap.Load(),
	}
}

// Len returns the current number of cached entries.
func (c *SampleMatchCache) Len() int {
	if c == nil || c.store == nil {
		return 0
	}
	c.store.mu.RLock()
	defer c.store.mu.RUnlock()
	return len(c.store.entries)
}

// Reset clears all cached entries without resetting lifetime counters.
func (c *SampleMatchCache) Reset() {
	if c == nil || c.store == nil {
		return
	}
	c.store.mu.Lock()
	clear(c.store.entries)
	c.store.mu.Unlock()
}

func (c *SampleMatchCache) get(key sampleMatchKey) (sampleMatchValue, bool) {
	if c == nil || c.store == nil || c.store.maxEntries <= 0 {
		return sampleMatchValue{}, false
	}
	c.store.mu.RLock()
	val, ok := c.store.entries[key]
	c.store.mu.RUnlock()
	if ok {
		c.store.cacheHits.Add(1)
	}
	return val, ok
}

func (c *SampleMatchCache) put(key sampleMatchKey, val sampleMatchValue) {
	if c == nil || c.store == nil || c.store.maxEntries <= 0 {
		return
	}
	c.store.mu.Lock()
	defer c.store.mu.Unlock()
	if c.store.entries == nil {
		c.store.entries = make(map[sampleMatchKey]sampleMatchValue, 16)
	}
	if _, exists := c.store.entries[key]; exists {
		c.store.entries[key] = val
		return
	}
	if len(c.store.entries) >= c.store.maxEntries {
		c.store.skippedDueToCap.Add(1)
		return
	}
	c.store.entries[key] = val
}

func (c *SampleMatchCache) recordScan(rowsCompared int64) {
	if c == nil || c.store == nil {
		return
	}
	c.store.cacheMisses.Add(1)
	c.store.scans.Add(1)
	c.store.rowsCompared.Add(rowsCompared)
}

func (c *SampleMatchCache) populationKey(info *TableInfo, pages []*PageSample) samplePopulationKey {
	var scope string
	if c != nil {
		scope = c.contentScope
	}
	return buildSamplePopulationKey(info, pages, scope)
}

func buildSamplePopulationKey(info *TableInfo, pages []*PageSample, contentScope string) samplePopulationKey {
	var pop samplePopulationKey
	if info != nil {
		if info.Meta != nil {
			pop.schema = info.Meta.Schema
			pop.table = info.Meta.Name
		}
		pop.sampleRevision = info.sampleRevision
	}
	pop.contentScope = contentScope
	pop.pagesLen = len(pages)
	if len(pages) > 0 {
		pop.pagesPtr = uintptr(unsafe.Pointer(unsafe.SliceData(pages)))
	}
	// Mix page pointers and per-page row counts using FNV-1a (O(len(pages))).
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	h := uint64(offset64)
	var totalRows int64
	for _, page := range pages {
		var ptr uint64
		var n uint64
		if page != nil {
			ptr = uint64(uintptr(unsafe.Pointer(page)))
			n = uint64(len(page.Rows))
			totalRows += int64(len(page.Rows))
		}
		h ^= ptr
		h *= prime64
		h ^= n
		h *= prime64
	}
	pop.totalRows = totalRows
	pop.pagesDigest = h
	return pop
}

// makeEqValueKey encodes target's exact equivalence class under ValuesEqual.
func makeEqValueKey(v any) sampleValueKey {
	if v == nil {
		return sampleValueKey{kind: sampleValNil}
	}
	switch x := v.(type) {
	case string:
		return sampleValueKey{kind: sampleValString, strVal: x}
	case []byte:
		return sampleValueKey{kind: sampleValBytes, strVal: string(x)}
	case int:
		return sampleValueKey{kind: sampleValNumber, numBits: math.Float64bits(float64(x)), strVal: strconv.Itoa(x)}
	case int8:
		return sampleValueKey{kind: sampleValNumber, numBits: math.Float64bits(float64(x)), strVal: strconv.FormatInt(int64(x), 10)}
	case int16:
		return sampleValueKey{kind: sampleValNumber, numBits: math.Float64bits(float64(x)), strVal: strconv.FormatInt(int64(x), 10)}
	case int32:
		return sampleValueKey{kind: sampleValNumber, numBits: math.Float64bits(float64(x)), strVal: strconv.FormatInt(int64(x), 10)}
	case int64:
		return sampleValueKey{kind: sampleValNumber, numBits: math.Float64bits(float64(x)), strVal: strconv.FormatInt(x, 10)}
	case uint:
		return sampleValueKey{kind: sampleValNumber, numBits: math.Float64bits(float64(x)), strVal: strconv.FormatUint(uint64(x), 10)}
	case uint8:
		return sampleValueKey{kind: sampleValNumber, numBits: math.Float64bits(float64(x)), strVal: strconv.FormatUint(uint64(x), 10)}
	case uint16:
		return sampleValueKey{kind: sampleValNumber, numBits: math.Float64bits(float64(x)), strVal: strconv.FormatUint(uint64(x), 10)}
	case uint32:
		return sampleValueKey{kind: sampleValNumber, numBits: math.Float64bits(float64(x)), strVal: strconv.FormatUint(uint64(x), 10)}
	case uint64:
		return sampleValueKey{kind: sampleValNumber, numBits: math.Float64bits(float64(x)), strVal: strconv.FormatUint(x, 10)}
	case float32:
		return sampleValueKey{kind: sampleValNumber, numBits: math.Float64bits(float64(x)), strVal: fmt.Sprintf("%v", x)}
	case float64:
		return sampleValueKey{kind: sampleValNumber, numBits: math.Float64bits(x), strVal: fmt.Sprintf("%v", x)}
	default:
		return sampleValueKey{kind: sampleValOther, strVal: fmt.Sprintf("%v", x)}
	}
}

// makeRangeValueKey encodes bound's exact equivalence class under compareAny.
func makeRangeValueKey(v any) sampleValueKey {
	if v == nil {
		return sampleValueKey{kind: sampleValNil}
	}
	if num, ok := ToNumber(v); ok {
		return sampleValueKey{kind: sampleValNumber, numBits: math.Float64bits(num), strVal: fmt.Sprintf("%v", v)}
	}
	return sampleValueKey{kind: sampleValOther, strVal: fmt.Sprintf("%v", v)}
}

func compareSampleValueKey(a, b sampleValueKey) int {
	if a.kind != b.kind {
		if a.kind < b.kind {
			return -1
		}
		return 1
	}
	if a.numBits != b.numBits {
		if a.numBits < b.numBits {
			return -1
		}
		return 1
	}
	return strings.Compare(a.strVal, b.strVal)
}

// digestInValues builds a deterministic digest for the deduplicated non-nil
// predicate values of an IN list.
func digestInValues(keys []sampleValueKey) [32]byte {
	h := sha256.New()
	var buf [17]byte
	for _, k := range keys {
		buf[0] = byte(k.kind)
		binary.LittleEndian.PutUint64(buf[1:9], k.numBits)
		binary.LittleEndian.PutUint64(buf[9:17], uint64(len(k.strVal)))
		_, _ = h.Write(buf[:])
		_, _ = h.Write([]byte(k.strVal))
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

// LookupOrComputeExistenceInt caches exact integer existence sample frequency
// for a table snapshot and column.
func (c *SampleMatchCache) LookupOrComputeExistenceInt(info *TableInfo, column string, target int64, compute func() (float64, bool, int64)) (float64, bool) {
	pages := info.GetStats().GetPageSamples()
	if c == nil || len(pages) == 0 {
		freq, ok, rows := compute()
		if c != nil {
			c.recordScan(rows)
		}
		return freq, ok
	}
	key := sampleMatchKey{
		pop:    c.populationKey(info, pages),
		op:     sampleOpExistInt,
		column: column,
		v1:     sampleValueKey{kind: sampleValNumber, numBits: uint64(target)},
	}
	if cached, ok := c.get(key); ok {
		return cached.freq, cached.valid
	}
	freq, valid, rows := compute()
	c.recordScan(rows)
	c.put(key, sampleMatchValue{freq: freq, valid: valid})
	return freq, valid
}

// LookupOrComputeExistenceString caches collation-aware string existence sample
// frequency for a table snapshot, column, collation, and normalized target.
func (c *SampleMatchCache) LookupOrComputeExistenceString(info *TableInfo, column, collation, normalizedValue string, compute func() (float64, bool, int64)) (float64, bool) {
	pages := info.GetStats().GetPageSamples()
	if c == nil || len(pages) == 0 {
		freq, ok, rows := compute()
		if c != nil {
			c.recordScan(rows)
		}
		return freq, ok
	}
	key := sampleMatchKey{
		pop:       c.populationKey(info, pages),
		op:        sampleOpExistStr,
		column:    column,
		collation: collation,
		v1:        sampleValueKey{kind: sampleValString, strVal: normalizedValue},
	}
	if cached, ok := c.get(key); ok {
		return cached.freq, cached.valid
	}
	freq, valid, rows := compute()
	c.recordScan(rows)
	c.put(key, sampleMatchValue{freq: freq, valid: valid})
	return freq, valid
}

// compiledEqTarget hoists target classification out of the per-row scan loop
// while preserving exact ValuesEqual(v, target) semantics.
type compiledEqTarget struct {
	raw     any
	isNil   bool
	isStr   bool
	strVal  string
	isNum   bool
	numVal  float64
	fmtOnce bool
	fmtVal  string
}

func compileEqTarget(target any) compiledEqTarget {
	if target == nil {
		return compiledEqTarget{isNil: true}
	}
	t := compiledEqTarget{raw: target}
	t.strVal, t.isStr = ToStringUnsafe(target)
	t.numVal, t.isNum = ToNumber(target)
	return t
}

func (t *compiledEqTarget) formatFallback() string {
	if !t.fmtOnce {
		t.fmtVal = fmt.Sprintf("%v", t.raw)
		t.fmtOnce = true
	}
	return t.fmtVal
}

func (t *compiledEqTarget) matches(v any) bool {
	if t.isNil {
		return v == nil
	}
	if v == nil {
		return false
	}
	vStr, vIsStr := ToStringUnsafe(v)
	if vIsStr && t.isStr {
		return vStr == t.strVal
	}
	if t.isNum {
		if vNum, vIsNum := ToNumber(v); vIsNum {
			return vNum == t.numVal
		}
	}
	return fmt.Sprintf("%v", v) == t.formatFallback()
}

// compiledInMatcher evaluates ValuesEqual(v, target) across a deduplicated set
// of non-nil IN-list targets in O(1) per row.
type compiledInMatcher struct {
	empty            bool
	strTargets       map[string]struct{}
	nonStrNumTargets map[float64]struct{}
	allNumTargets    map[float64]struct{}
	nonNumFmtTargets map[string]struct{}
	otherFmtTargets  map[string]struct{}
	allFmtTargets    map[string]struct{}
	hasNonNumTargets bool
	hasOtherTargets  bool
	digest           [32]byte
}

func compileInMatcher(values []any) compiledInMatcher {
	dedupKeys := make([]sampleValueKey, 0, len(values))
	seen := make(map[sampleValueKey]struct{}, len(values))
	m := compiledInMatcher{}
	for _, target := range values {
		if target == nil {
			continue
		}
		vk := makeEqValueKey(target)
		if _, dup := seen[vk]; dup {
			continue
		}
		seen[vk] = struct{}{}
		dedupKeys = append(dedupKeys, vk)

		tStr, tIsStr := ToStringUnsafe(target)
		tNum, tIsNum := ToNumber(target)
		if tIsStr {
			if m.strTargets == nil {
				m.strTargets = make(map[string]struct{}, len(values))
			}
			m.strTargets[tStr] = struct{}{}
		}
		if tIsNum {
			if !math.IsNaN(tNum) {
				// Normalize -0.0 to +0.0 for map key consistency with IEEE-754 ==.
				if tNum == 0 {
					tNum = 0
				}
				if m.allNumTargets == nil {
					m.allNumTargets = make(map[float64]struct{}, len(values))
				}
				m.allNumTargets[tNum] = struct{}{}
				if !tIsStr {
					if m.nonStrNumTargets == nil {
						m.nonStrNumTargets = make(map[float64]struct{}, len(values))
					}
					m.nonStrNumTargets[tNum] = struct{}{}
				}
			}
		} else {
			m.hasNonNumTargets = true
			if m.nonNumFmtTargets == nil {
				m.nonNumFmtTargets = make(map[string]struct{})
			}
			m.nonNumFmtTargets[fmt.Sprintf("%v", target)] = struct{}{}
		}
		if !tIsStr && !tIsNum {
			m.hasOtherTargets = true
			if m.otherFmtTargets == nil {
				m.otherFmtTargets = make(map[string]struct{})
			}
			m.otherFmtTargets[fmt.Sprintf("%v", target)] = struct{}{}
		}
		if m.allFmtTargets == nil {
			m.allFmtTargets = make(map[string]struct{}, len(values))
		}
		m.allFmtTargets[fmt.Sprintf("%v", target)] = struct{}{}
	}
	if len(dedupKeys) == 0 {
		m.empty = true
	}
	sort.Slice(dedupKeys, func(i, j int) bool {
		return compareSampleValueKey(dedupKeys[i], dedupKeys[j]) < 0
	})
	m.digest = digestInValues(dedupKeys)
	return m
}

func (m *compiledInMatcher) matches(v any) bool {
	if m.empty || v == nil {
		return false
	}
	if vStr, vIsStr := ToStringUnsafe(v); vIsStr {
		if _, ok := m.strTargets[vStr]; ok {
			return true
		}
		if len(m.nonStrNumTargets) > 0 {
			if vNum, vIsNum := ToNumber(v); vIsNum && !math.IsNaN(vNum) {
				if vNum == 0 {
					vNum = 0
				}
				if _, ok := m.nonStrNumTargets[vNum]; ok {
					return true
				}
			}
		}
		if m.hasOtherTargets {
			if _, ok := m.otherFmtTargets[fmt.Sprintf("%v", v)]; ok {
				return true
			}
		}
		return false
	}
	if vNum, vIsNum := ToNumber(v); vIsNum {
		if !math.IsNaN(vNum) {
			if vNum == 0 {
				vNum = 0
			}
			if _, ok := m.allNumTargets[vNum]; ok {
				return true
			}
		}
		if m.hasNonNumTargets {
			if _, ok := m.nonNumFmtTargets[fmt.Sprintf("%v", v)]; ok {
				return true
			}
		}
		return false
	}
	_, ok := m.allFmtTargets[fmt.Sprintf("%v", v)]
	return ok
}

// compiledRangeBound hoists compareAny bound conversions out of the row loop.
type compiledRangeBound struct {
	present bool
	isNum   bool
	numVal  float64
	strVal  string
}

func compileRangeBound(v any) compiledRangeBound {
	if v == nil {
		return compiledRangeBound{}
	}
	b := compiledRangeBound{present: true}
	b.numVal, b.isNum = ToNumber(v)
	b.strVal = fmt.Sprintf("%v", v)
	return b
}

func (b compiledRangeBound) compareSample(v any) int {
	if b.isNum {
		if vNum, vIsNum := ToNumber(v); vIsNum {
			if vNum < b.numVal {
				return -1
			}
			if vNum > b.numVal {
				return 1
			}
			return 0
		}
	}
	vStr := fmt.Sprintf("%v", v)
	if vStr < b.strVal {
		return -1
	}
	if vStr > b.strVal {
		return 1
	}
	return 0
}
