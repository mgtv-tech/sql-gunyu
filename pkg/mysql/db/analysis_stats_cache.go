package db

import (
	"encoding/binary"
	"strings"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/internal/analysisctx"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

type analysisSnapshot struct {
	relation relation.Key
	revision uint64
}

func (ctx *DBContext) getAnalysisSnapshot(key relation.Key) *TableInfo {
	ctx.analysisSnapshotsMu.Lock()
	defer ctx.analysisSnapshotsMu.Unlock()
	if ctx.analysisSnapshotPtrs == nil {
		return nil
	}
	return ctx.analysisSnapshotPtrs[key]
}

func (ctx *DBContext) registerAnalysisSnapshot(key relation.Key, info *TableInfo) *TableInfo {
	if ctx == nil || info == nil || info.sampleRevision == 0 {
		return info
	}
	ctx.analysisSnapshotsMu.Lock()
	defer ctx.analysisSnapshotsMu.Unlock()
	if ctx.analysisSnapshotPtrs == nil {
		ctx.analysisSnapshotPtrs = make(map[relation.Key]*TableInfo)
	}
	if prev := ctx.analysisSnapshotPtrs[key]; prev != nil {
		if prev == info || prev.sampleRevision >= info.sampleRevision {
			return prev
		}
		ctx.analysisSnapshots.Delete(prev)
	}
	ctx.analysisSnapshotPtrs[key] = info
	ctx.analysisSnapshots.Store(info, analysisSnapshot{relation: key, revision: info.sampleRevision})
	return info
}

func (ctx *DBContext) deleteAnalysisSnapshot(key relation.Key) {
	if ctx == nil {
		return
	}
	ctx.analysisSnapshotsMu.Lock()
	defer ctx.analysisSnapshotsMu.Unlock()
	if ctx.analysisSnapshotPtrs == nil {
		return
	}
	if prev := ctx.analysisSnapshotPtrs[key]; prev != nil {
		ctx.analysisSnapshots.Delete(prev)
		delete(ctx.analysisSnapshotPtrs, key)
	}
}

// GetTableInfoForAnalysis retrieves statistics for analysis. The built-in
// Agent may borrow immutable samples. Other requests receive owned samples.
// Only views registered here can use the shared statistics derivatives.
func (ctx *DBContext) GetTableInfoForAnalysis(schema, table string) (*TableInfo, error) {
	if ctx.tableCache == nil || !analysisctx.SharesSamples(ctx.Context) {
		return ctx.GetTableInfoWithSamples(schema, table)
	}
	key := ctx.RelationKey(schema, table)
	now := time.Now()
	startGen := ctx.tableCache.tableGeneration(key.Encode())
	if local, _ := ctx.getLocalTableInfo(key); local != nil && local.updated.Add(time.Hour).After(now) &&
		local.info != nil && !(local.fromCache && local.cacheGen != startGen) &&
		tableInfoSatisfiesDetail(local.info, tableInfoDetailSamples) {
		// Ordinary getters expose the request-local copy to its owner. Its
		// contents may already have diverged from the cache revision.
		return local.info, nil
	}
	// Reuse the context's already-borrowed immutable snapshot if the shared
	// cache revision has not changed; otherwise replace it in place by key.
	if prev := ctx.getAnalysisSnapshot(key); prev != nil && prev.sampleRevision > 0 &&
		ctx.tableCache.currentSampleRevision(key.Encode(), now) == prev.sampleRevision {
		return prev, nil
	}
	// A cache-borrowed view is read-only and never exposed by ordinary getters.
	if borrowed := ctx.tableCache.borrowSampledTableInfo(key.Encode(), now); borrowed != nil {
		return ctx.registerAnalysisSnapshot(key, borrowed), nil
	}
	loaded, borrowed, err := ctx.getTableInfoWithBorrow(schema, table, tableInfoDetailSamples, true)
	if err != nil || loaded == nil {
		return loaded, err
	}
	if borrowed && loaded.sampleRevision > 0 {
		return ctx.registerAnalysisSnapshot(key, loaded), nil
	}
	return loaded, nil
}

// IsRegisteredAnalysisSnapshot reports whether info is an immutable borrowed
// snapshot registered on ctx from the shared table cache.
func (ctx *DBContext) IsRegisteredAnalysisSnapshot(info *TableInfo) bool {
	if ctx == nil || info == nil || info.sampleRevision == 0 {
		return false
	}
	record, ok := ctx.analysisSnapshots.Load(info)
	if !ok {
		return false
	}
	snap, ok := record.(analysisSnapshot)
	return ok && snap.revision > 0 && snap.revision == info.sampleRevision
}

// AllRegisteredAnalysisSnapshots reports whether every entry in infos is an
// immutable borrowed snapshot registered on ctx from the shared table cache.
func (ctx *DBContext) AllRegisteredAnalysisSnapshots(infos map[relation.Key]*TableInfo) bool {
	if ctx == nil || len(infos) == 0 {
		return false
	}
	for key, info := range infos {
		if info == nil || info.sampleRevision == 0 {
			return false
		}
		record, ok := ctx.analysisSnapshots.Load(info)
		if !ok {
			return false
		}
		snap, ok := record.(analysisSnapshot)
		if !ok || snap.relation != key || snap.revision == 0 || snap.revision != info.sampleRevision {
			return false
		}
	}
	return true
}

// PrecomputedSnapshotFingerprint returns the single-table typed fingerprint
// precomputed when info was written into the shared cache. It returns ok=false
// unless info is an immutable borrowed snapshot registered on ctx for key with
// a matching sampleRevision and precomputed fingerprint.
func (ctx *DBContext) PrecomputedSnapshotFingerprint(key relation.Key, info *TableInfo) (fp string, cacheable bool, ok bool) {
	if ctx == nil || info == nil || info.sampleRevision == 0 || !info.snapshotFPSet || !analysisctx.SharesSamples(ctx.Context) {
		return "", false, false
	}
	record, loaded := ctx.analysisSnapshots.Load(info)
	if !loaded {
		return "", false, false
	}
	snap, valid := record.(analysisSnapshot)
	if !valid || snap.relation != key || snap.revision != info.sampleRevision {
		return "", false, false
	}
	return info.snapshotFP, info.snapshotFPCacheable, true
}

func vidxLockShard(key string) uint32 {
	const (
		offset32 = 2166136261
		prime32  = 16777619
	)
	var h uint32 = offset32
	for i := 0; i < len(key); i++ {
		h ^= uint32(key[i])
		h *= prime32
	}
	return h & 63
}

// BuildAnalysisVirtualIndex reuses the sample-derived part of an index's
// statistics. The name, known catalog prefixes, uniqueness and key width are
// still resolved for each requested definition on a private result.
func (ctx *DBContext) BuildAnalysisVirtualIndex(info *TableInfo, table string, columns []string, unique bool) (*VirtualIndex, error) {
	if ctx == nil || ctx.tableCache == nil || ctx.tableCache.virtualIndexStats == nil || info == nil || info.Stats == nil || len(columns) == 0 {
		return info.BuildVirtualIndex(table, columns, unique)
	}
	// A zero-page completed sample keeps samplesCollected/sampleRevision to avoid
	// re-sampling, but has no sampled rows for sample-based index estimation;
	// fall back to column-statistics estimation just like BuildVirtualIndex.
	if !info.HasPageSamples() {
		return info.BuildVirtualIndex(table, columns, unique)
	}
	record, ok := ctx.analysisSnapshots.Load(info)
	if !ok {
		return info.BuildVirtualIndex(table, columns, unique)
	}
	snap, ok := record.(analysisSnapshot)
	if !ok || snap.revision == 0 || snap.revision != info.sampleRevision {
		return info.BuildVirtualIndex(table, columns, unique)
	}
	key := binary.AppendUvarint(nil, snap.revision)
	for _, column := range columns {
		normalized := strings.ToLower(strings.TrimSpace(column))
		key = binary.AppendUvarint(key, uint64(len(normalized)))
		key = append(key, normalized...)
	}
	keyStr := string(key)
	memo := ctx.tableCache.virtualIndexStats
	if sampled, ok := memo.Get(keyStr, time.Now()); ok {
		return info.buildVirtualIndex(table, columns, unique, &sampled)
	}
	if ctx.Context != nil && ctx.Context.Err() != nil {
		return nil, ctx.Context.Err()
	}

	mu := &ctx.tableCache.vidxLocks[vidxLockShard(keyStr)]
	mu.Lock()
	defer mu.Unlock()
	if sampled, ok := memo.Get(keyStr, time.Now()); ok {
		return info.buildVirtualIndex(table, columns, unique, &sampled)
	}
	if ctx.Context != nil && ctx.Context.Err() != nil {
		return nil, ctx.Context.Err()
	}
	sampled := calculateIndexStatisticsFromSamples(columns, info.Stats, info.Stats.TotalRows)
	memo.Set(keyStr, sampled, time.Now())
	return info.buildVirtualIndex(table, columns, unique, &sampled)
}
