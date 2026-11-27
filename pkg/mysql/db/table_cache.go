package db

import (
	"context"
	"sort"
	"sync"
	"time"

	cachecore "github.com/mgtv-tech/sql-gunyu/internal/cache"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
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

// DefaultTableInfoCacheConfig returns the default layered table cache configuration,
// bounded to DefaultMaxSampledRows (20,000) raw sampled rows per table across all versions.
func DefaultTableInfoCacheConfig() *TableInfoCacheConfig {
	return &TableInfoCacheConfig{
		BaseTTL:                30 * time.Minute,
		MaxBaseEntries:         128,
		EnableSampleLayer:      true,
		SampleTTL:              10 * time.Minute,
		MaxSampleEntries:       64,
		MaxSampleBytes:         256 * 1024 * 1024,
		MaxSampledRowsPerEntry: DefaultMaxSampledRows,
		SweepInterval:          30 * time.Second,
	}
}

type tableGenerationEntry struct {
	gen       uint64
	updatedAt time.Time
}

// TableInfoLayeredCache is a process-level shared layered cache.
type TableInfoLayeredCache struct {
	cfg               TableInfoCacheConfig
	canonicalizer     relation.Canonicalizer
	base              *cachecore.Cache[*TableInfo]
	samples           *cachecore.Cache[[]*PageSample]
	virtualIndexStats *cachecore.Cache[IndexStats]
	writeMu           sync.RWMutex
	baseVersionSeq    uint64
	sampleRevision    uint64
	generationSeq     uint64
	clearGeneration   uint64
	tableGenerations  map[string]tableGenerationEntry
	loadMu            sync.Mutex
	loadCalls         map[string]*tableInfoLoadCall
	vidxLocks         [64]sync.Mutex

	stopCh        chan struct{}
	closeStopOnce sync.Once
	wg            sync.WaitGroup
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
		base: cachecore.New(cachecore.Config[*TableInfo]{
			MaxEntries: cfg.MaxBaseEntries, TTL: cfg.BaseTTL, PruneOnSet: true,
		}),
		tableGenerations: make(map[string]tableGenerationEntry),
		loadCalls:        make(map[string]*tableInfoLoadCall),
		stopCh:           make(chan struct{}),
	}
	if cfg.EnableSampleLayer {
		var sampleWeightFn func([]*PageSample) int64
		if cfg.MaxSampleBytes > 0 {
			sampleWeightFn = func(v []*PageSample) int64 { return estimatePageSamplesBytes(v) }
		}
		cache.samples = cachecore.New(cachecore.Config[[]*PageSample]{
			MaxEntries: cfg.MaxSampleEntries,
			MaxBytes:   cfg.MaxSampleBytes,
			TTL:        cfg.SampleTTL,
			Weight:     sampleWeightFn,
			PruneOnSet: true,
		})
		// Small sample-derived index statistics contain no raw sampled rows. Keep
		// their storage bounded even when many queries visit different index shapes.
		cache.virtualIndexStats = cachecore.New(cachecore.Config[IndexStats]{MaxEntries: 512, TTL: cfg.SampleTTL})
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
	return c.getTableInfoWithDetail(key, now, tableInfoDetailSamples)
}

func (c *TableInfoLayeredCache) getTableInfoWithDetail(key string, now time.Time, detail tableInfoDetail) (*TableInfo, bool) {
	info, _, ok := c.getTableInfoWithDetailAndGeneration(key, now, detail)
	return info, ok
}

func (c *TableInfoLayeredCache) getTableInfoWithDetailAndGeneration(key string, now time.Time, detail tableInfoDetail) (*TableInfo, uint64, bool) {
	wantSamples := detail == tableInfoDetailSamples
	base, pages, hasSampleEntry, gen := c.readTableInfoSnapshotWithGeneration(key, now, wantSamples)
	if base == nil {
		return nil, gen, false
	}
	out := cloneTableInfoWithSamples(base, false)
	out.snapshotFP = ""
	out.snapshotFPCacheable = false
	out.snapshotFPSet = false
	if !wantSamples || !hasSampleEntry || out.Stats == nil {
		out.sampleRevision = 0
	} else {
		out.Stats.PageSamples = clonePageSamples(pages)
		out.Stats.samplesCollected = true
	}
	return out, gen, true
}

// currentSampleRevision returns the active sample revision when both base
// metadata and live sample state are present in the cache, or 0 otherwise.
func (c *TableInfoLayeredCache) currentSampleRevision(key string, now time.Time) uint64 {
	base, _, hasSampleEntry := c.readTableInfoSnapshot(key, now, true)
	if !hasSampleEntry || base == nil || base.Meta == nil || base.Stats == nil {
		return 0
	}
	return base.sampleRevision
}

// borrowSampledTableInfo copies the table structure and aggregate statistics.
// Only its sample pages are shared and must remain read-only.
func (c *TableInfoLayeredCache) borrowSampledTableInfo(key string, now time.Time) *TableInfo {
	base, pages, hasSampleEntry := c.readTableInfoSnapshot(key, now, true)
	if !hasSampleEntry || base == nil || base.Meta == nil || base.Stats == nil || base.sampleRevision == 0 {
		return nil
	}
	out := cloneTableInfoWithSamples(base, false)
	out.Stats.PageSamples = pages
	out.Stats.samplesCollected = true
	return out
}

func (c *TableInfoLayeredCache) readTableInfoSnapshot(key string, now time.Time, withSamples bool) (*TableInfo, []*PageSample, bool) {
	base, pages, hasSampleEntry, _ := c.readTableInfoSnapshotWithGeneration(key, now, withSamples)
	return base, pages, hasSampleEntry
}

func (c *TableInfoLayeredCache) readTableInfoSnapshotWithGeneration(key string, now time.Time, withSamples bool) (*TableInfo, []*PageSample, bool, uint64) {
	c.writeMu.RLock()
	defer c.writeMu.RUnlock()
	base, pages, hasSampleEntry := c.lookupTableInfo(key, now, withSamples)
	return base, pages, hasSampleEntry, c.tableGenerationLocked(key)
}

// lookupTableInfo captures both immutable cache entries under writeMu. Copying
// the returned data can then proceed outside the lock.
func (c *TableInfoLayeredCache) lookupTableInfo(key string, now time.Time, withSamples bool) (*TableInfo, []*PageSample, bool) {
	base, _ := c.base.Get(key, now)
	if base == nil || base.Stats == nil || !withSamples {
		return base, nil, false
	}
	pages, ok := c.samples.Get(key, now)
	return base, pages, ok
}

func (c *TableInfoLayeredCache) SetTableInfo(schemaName, tableName string, ti *TableInfo) {
	if c == nil {
		return
	}
	c.SetTableInfoByKey(c.relationKey(schemaName, tableName), ti)
}

type tableInfoDetailRank uint8

const (
	detailRankNone tableInfoDetailRank = iota
	detailRankBase
	detailRankStats
	detailRankSampledEmpty
	detailRankSampledWithPages
)

func tableInfoCacheDetailRank(info *TableInfo, hasSampleState, hasPageSamples bool) tableInfoDetailRank {
	switch {
	case tableInfoSatisfiesDetail(info, tableInfoDetailStats):
		if hasPageSamples {
			return detailRankSampledWithPages
		}
		if hasSampleState {
			return detailRankSampledEmpty
		}
		return detailRankStats
	case tableInfoSatisfiesDetail(info, tableInfoDetailBase):
		return detailRankBase
	default:
		return detailRankNone
	}
}

type preparedTableCacheWrite struct {
	base           *TableInfo
	hasSampleWrite bool
	pages          []*PageSample
	sampleWeight   int64
	detailRank     tableInfoDetailRank
}

type tableWriteResult struct {
	baseVersion         uint64
	sampleRevision      uint64
	storedPages         []*PageSample
	snapshotFP          string
	snapshotFPCacheable bool
	snapshotFPSet       bool
}

// prepareTableCacheWrite performs all expensive deep-copying, sample memory
// weight estimation, and snapshot fingerprinting outside writeMu and cache
// locks so large writes never block concurrent readers or mutate shared state.
func (c *TableInfoLayeredCache) prepareTableCacheWrite(ti *TableInfo) preparedTableCacheWrite {
	if c == nil || ti == nil || c.cfg.MaxBaseEntries <= 0 {
		return preparedTableCacheWrite{}
	}
	header := *ti
	header.sampleRevision = 0
	header.baseVersion = 0
	header.snapshotFP = ""
	header.snapshotFPCacheable = false
	header.snapshotFPSet = false
	if ti.Stats != nil {
		stats := *ti.Stats
		stats.PageSamples = nil
		stats.samplesCollected = false
		header.Stats = &stats
	}
	prepared := preparedTableCacheWrite{
		base:       cloneTableInfoWithSamples(&header, false),
		detailRank: tableInfoCacheDetailRank(ti, ti.hasSampledDetail(), ti.HasPageSamples()),
	}
	if c.samples != nil && c.cfg.MaxSampleEntries > 0 && ti.hasSampledDetail() {
		maxRows := c.cfg.MaxSampledRowsPerEntry
		if !ti.HasPageSamples() || maxRows <= 0 || sampledRows(ti.Stats.PageSamples) <= maxRows {
			if !ti.HasPageSamples() {
				prepared.hasSampleWrite = true
			} else if sampleWeight, supported := estimatePageSamplesBytesChecked(ti.Stats.PageSamples); supported {
				prepared.hasSampleWrite = true
				prepared.pages = clonePageSamples(ti.Stats.PageSamples)
				if c.cfg.MaxSampleBytes > 0 {
					prepared.sampleWeight = sampleWeight
				}
			}
		}
	}
	if prepared.hasSampleWrite {
		fp, cacheable := computeTableSnapshotFingerprint(context.Background(), prepared.base, prepared.pages)
		prepared.base.snapshotFP = fp
		prepared.base.snapshotFPCacheable = cacheable
		prepared.base.snapshotFPSet = true
	}
	if ti.HasPageSamples() && !prepared.hasSampleWrite && prepared.detailRank > detailRankStats {
		prepared.detailRank = detailRankStats
	}
	return prepared
}

// SetTableInfoByKey explicitly replaces cached table information under a canonical relation key.
//
// Sample-layer caching supports first-class SQL scalar values (nil, bool,
// numeric types, string, []byte, time.Time) and bounded nested []any /
// map[string]any values, matching cloneCacheValue's deep-copy isolation domain.
// If a PageSample omits ApproxBytes (<= 0) and contains unsupported opaque Go
// types or excessively deep containers, the sample layer is skipped and only
// base metadata and aggregate statistics are cached; callers that intentionally
// store custom values may pre-populate ApproxBytes > 0.
func (c *TableInfoLayeredCache) SetTableInfoByKey(key relation.Key, ti *TableInfo) {
	if c == nil || ti == nil {
		return
	}
	encoded := key.Encode()
	// Deep-copy and estimate memory weight completely before acquiring writeMu
	// or modifying any shared generation/cache state.
	prepared := c.prepareTableCacheWrite(ti)
	now := time.Now()
	var newGen uint64
	func() {
		c.writeMu.Lock()
		defer c.writeMu.Unlock()
		newGen = c.advanceTableGenerationLocked(encoded, now)
		c.publishPreparedTableCacheWriteLocked(encoded, &prepared, now, tableBaseUpgradePolicy{})
	}()

	c.evictStaleLoadCalls(encoded, newGen)
}

func (c *TableInfoLayeredCache) advanceTableGenerationLocked(encoded string, now time.Time) uint64 {
	c.generationSeq++
	newGen := c.generationSeq
	if c.tableGenerations == nil {
		c.tableGenerations = make(map[string]tableGenerationEntry)
	}
	c.tableGenerations[encoded] = tableGenerationEntry{gen: newGen, updatedAt: now}
	if len(c.tableGenerations) > c.maxTableGenerations() {
		c.pruneTableGenerationsLocked(now)
	}
	return newGen
}

func (c *TableInfoLayeredCache) tableGenerationLocked(encoded string) uint64 {
	gen := c.clearGeneration
	if entry := c.tableGenerations[encoded]; entry.gen > gen {
		gen = entry.gen
	}
	return gen
}

func (c *TableInfoLayeredCache) maxTableGenerations() int {
	limit := c.cfg.MaxBaseEntries * 4
	if limit < 4096 {
		limit = 4096
	}
	return limit
}

// pruneTableGenerationsLocked keeps tableGenerations bounded while preserving
// strict monotonicity of tableGenerationLocked(key) by advancing clearGeneration
// to at least the highest evicted per-table generation.
func (c *TableInfoLayeredCache) pruneTableGenerationsLocked(now time.Time) {
	if len(c.tableGenerations) == 0 {
		return
	}
	horizon := c.cfg.BaseTTL
	if horizon < time.Hour {
		horizon = time.Hour
	}
	var floor uint64
	for _, entry := range c.tableGenerations {
		if now.Sub(entry.updatedAt) > horizon && entry.gen > floor {
			floor = entry.gen
		}
	}
	if floor > c.clearGeneration {
		c.clearGeneration = floor
		for k, entry := range c.tableGenerations {
			if entry.gen <= c.clearGeneration {
				delete(c.tableGenerations, k)
			}
		}
	}
	limit := c.maxTableGenerations()
	if len(c.tableGenerations) <= limit {
		return
	}
	gens := make([]uint64, 0, len(c.tableGenerations))
	for _, entry := range c.tableGenerations {
		gens = append(gens, entry.gen)
	}
	sort.Slice(gens, func(i, j int) bool { return gens[i] < gens[j] })
	cutIdx := len(gens) - limit/2 - 1
	if cutIdx >= 0 && cutIdx < len(gens) && gens[cutIdx] > c.clearGeneration {
		c.clearGeneration = gens[cutIdx]
	}
	for k, entry := range c.tableGenerations {
		if entry.gen <= c.clearGeneration {
			delete(c.tableGenerations, k)
		}
	}
}

func (c *TableInfoLayeredCache) tableGeneration(encoded string) uint64 {
	if c == nil {
		return 0
	}
	c.writeMu.RLock()
	defer c.writeMu.RUnlock()
	return c.tableGenerationLocked(encoded)
}

func (c *TableInfoLayeredCache) setTableInfoMonotonic(
	key relation.Key,
	ti *TableInfo,
	expectedGen uint64,
	upgrade tableBaseUpgradePolicy,
) tableWriteResult {
	if c == nil || ti == nil || c.cfg.MaxBaseEntries <= 0 {
		return tableWriteResult{}
	}
	encoded := key.Encode()
	incomingRank := tableInfoCacheDetailRank(ti, ti.hasSampledDetail(), ti.HasPageSamples())

	// Fast read-locked pre-check avoids deep-copying and estimating large sample
	// sets when the write is already known to be stale or outranked.
	if !c.canAcceptMonotonicWrite(encoded, time.Now(), incomingRank, expectedGen, upgrade) {
		return tableWriteResult{}
	}

	// Prepare cloned structures and sample byte weights completely outside locks.
	prepared := c.prepareTableCacheWrite(ti)

	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	now := time.Now()
	if c.tableGenerationLocked(encoded) != expectedGen {
		return tableWriteResult{}
	}
	var existing *TableInfo
	var hasExistingSampleEntry bool
	var hasExistingPageSamples bool
	baseEntry, baseOK := c.base.PeekEntry(encoded, now)
	if baseOK {
		existing = baseEntry.Value
		if existing != nil && existing.Stats != nil && c.samples != nil {
			if sampleEntry, ok := c.samples.PeekEntry(encoded, now); ok {
				hasExistingSampleEntry = true
				hasExistingPageSamples = len(sampleEntry.Value) > 0
			}
		}
	}
	if upgrade.preserveBaseExpiry {
		if !baseOK {
			if c.samples != nil {
				c.samples.Delete(encoded)
			}
			return tableWriteResult{}
		}
		if upgrade.enforceBaseVersion && (existing == nil || upgrade.expectedBaseVersion == 0 || existing.baseVersion != upgrade.expectedBaseVersion) {
			// Base snapshot was expired/evicted and replaced by a newer load:
			// leave the newer base entry and any samples belonging to it untouched.
			return tableWriteResult{}
		}
	}
	if tableInfoCacheDetailRank(existing, hasExistingSampleEntry, hasExistingPageSamples) > prepared.detailRank {
		return tableWriteResult{}
	}
	return c.publishPreparedTableCacheWriteLocked(encoded, &prepared, now, upgrade)
}

func (c *TableInfoLayeredCache) canAcceptMonotonicWrite(
	encoded string,
	now time.Time,
	incomingRank tableInfoDetailRank,
	expectedGen uint64,
	upgrade tableBaseUpgradePolicy,
) bool {
	c.writeMu.RLock()
	defer c.writeMu.RUnlock()
	if c.tableGenerationLocked(encoded) != expectedGen {
		return false
	}
	baseEntry, baseOK := c.base.PeekEntry(encoded, now)
	if upgrade.preserveBaseExpiry {
		if !baseOK {
			// Still allow entering the write lock only if orphan samples exist to clean up.
			if c.samples != nil {
				_, hasSample := c.samples.PeekEntry(encoded, now)
				return hasSample
			}
			return false
		}
		if upgrade.enforceBaseVersion && (baseEntry.Value == nil || upgrade.expectedBaseVersion == 0 || baseEntry.Value.baseVersion != upgrade.expectedBaseVersion) {
			return false
		}
	}
	var existing *TableInfo
	var hasExistingSampleEntry bool
	var hasExistingPageSamples bool
	if baseOK {
		existing = baseEntry.Value
		if existing != nil && existing.Stats != nil && c.samples != nil {
			if sampleEntry, ok := c.samples.PeekEntry(encoded, now); ok {
				hasExistingSampleEntry = true
				hasExistingPageSamples = len(sampleEntry.Value) > 0
			}
		}
	}
	return tableInfoCacheDetailRank(existing, hasExistingSampleEntry, hasExistingPageSamples) <= incomingRank
}

// setTableInfoAt is a deterministic-clock helper for single-threaded tests;
// production writes go through SetTableInfoByKey or setTableInfoMonotonic.
func (c *TableInfoLayeredCache) setTableInfoAt(
	key string,
	ti *TableInfo,
	now time.Time,
	preserveBaseExpiry bool,
) tableWriteResult {
	if c == nil || ti == nil || c.cfg.MaxBaseEntries <= 0 {
		return tableWriteResult{}
	}
	prepared := c.prepareTableCacheWrite(ti)
	return c.publishPreparedTableCacheWriteLocked(key, &prepared, now, tableBaseUpgradePolicy{
		preserveBaseExpiry: preserveBaseExpiry,
	})
}

func (c *TableInfoLayeredCache) publishPreparedTableCacheWriteLocked(
	key string,
	prepared *preparedTableCacheWrite,
	now time.Time,
	upgrade tableBaseUpgradePolicy,
) tableWriteResult {
	if c == nil || prepared == nil || prepared.base == nil || c.cfg.MaxBaseEntries <= 0 {
		return tableWriteResult{}
	}

	var baseExpiresAt time.Time
	var targetBaseVersion uint64
	if upgrade.preserveBaseExpiry {
		existingEntry, ok := c.base.PeekEntry(key, now)
		if !ok {
			// Base entry is absent, expired, or invalidated: never resurrect stale
			// metadata or leave orphan samples behind.
			if c.samples != nil {
				c.samples.Delete(key)
			}
			return tableWriteResult{}
		}
		if upgrade.enforceBaseVersion && (existingEntry.Value == nil || upgrade.expectedBaseVersion == 0 || existingEntry.Value.baseVersion != upgrade.expectedBaseVersion) {
			return tableWriteResult{}
		}
		baseExpiresAt = existingEntry.ExpiresAt
		if existingEntry.Value != nil && existingEntry.Value.baseVersion > 0 {
			targetBaseVersion = existingEntry.Value.baseVersion
		} else {
			c.baseVersionSeq++
			targetBaseVersion = c.baseVersionSeq
		}
	} else {
		baseExpiresAt = now.Add(c.cfg.BaseTTL)
		c.baseVersionSeq++
		targetBaseVersion = c.baseVersionSeq
	}

	if c.samples != nil {
		c.samples.Delete(key)
	}
	prepared.base.sampleRevision = 0
	prepared.base.baseVersion = targetBaseVersion

	var storedPages []*PageSample
	if c.samples != nil && c.cfg.MaxSampleEntries > 0 && prepared.hasSampleWrite && !now.After(baseExpiresAt) {
		sampleExpiresAt := now.Add(c.cfg.SampleTTL)
		if sampleExpiresAt.After(baseExpiresAt) {
			sampleExpiresAt = baseExpiresAt
		}
		if c.samples.SetWithExpiryAndWeight(key, prepared.pages, prepared.sampleWeight, now, sampleExpiresAt) {
			c.sampleRevision++
			prepared.base.sampleRevision = c.sampleRevision
			storedPages = prepared.pages
		}
	}
	if prepared.base.sampleRevision == 0 {
		prepared.base.snapshotFP = ""
		prepared.base.snapshotFPCacheable = false
		prepared.base.snapshotFPSet = false
	}

	var baseStored bool
	if upgrade.preserveBaseExpiry {
		_, baseStored = c.base.SetPreserveExpiry(key, prepared.base, now)
	} else {
		baseStored = c.base.SetWithExpiry(key, prepared.base, now, baseExpiresAt)
	}
	if !baseStored {
		if c.samples != nil {
			c.samples.Delete(key)
		}
		return tableWriteResult{}
	}
	return tableWriteResult{
		baseVersion:         targetBaseVersion,
		sampleRevision:      prepared.base.sampleRevision,
		storedPages:         storedPages,
		snapshotFP:          prepared.base.snapshotFP,
		snapshotFPCacheable: prepared.base.snapshotFPCacheable,
		snapshotFPSet:       prepared.base.snapshotFPSet,
	}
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
	now := time.Now()
	var newGen uint64
	func() {
		c.writeMu.Lock()
		defer c.writeMu.Unlock()
		newGen = c.advanceTableGenerationLocked(encoded, now)
		c.base.Delete(encoded)
		if c.samples != nil {
			c.samples.Delete(encoded)
		}
	}()

	c.evictStaleLoadCalls(encoded, newGen)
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
			c.base.PruneExpired(now)
			if c.samples != nil {
				c.samples.PruneExpired(now)
				c.virtualIndexStats.PruneExpired(now)
			}
			func() {
				c.writeMu.Lock()
				defer c.writeMu.Unlock()
				c.pruneTableGenerationsLocked(now)
			}()
		case <-c.stopCh:
			return
		}
	}
}

// Close stops the background sweeper and drops cached table metadata and samples.
// It is safe to call repeatedly and concurrently.
func (c *TableInfoLayeredCache) Close() {
	if c == nil {
		return
	}
	c.closeStopOnce.Do(func() {
		close(c.stopCh)
	})
	c.wg.Wait()
	func() {
		c.writeMu.Lock()
		defer c.writeMu.Unlock()
		c.generationSeq++
		c.clearGeneration = c.generationSeq
		clear(c.tableGenerations)
		if c.base != nil {
			c.base.Clear()
		}
		if c.samples != nil {
			c.samples.Clear()
			c.virtualIndexStats.Clear()
		}
	}()

	func() {
		c.loadMu.Lock()
		defer c.loadMu.Unlock()
		clear(c.loadCalls)
	}()
}
