package cost

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	cachecore "git.imgo.tv/ft/sql-gunyu/internal/cache"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
)

const OptimizationCacheContextKey = "sql_gunyu.global_cost_optimization_cache"

// OptimizationCacheConfig controls the shared whole-query what-if plan cache.
// PersistencePath is optional. A new cache loads that file when it exists.
// Close discards in-memory entries and deletes the file; Flush writes it.
type OptimizationCacheConfig struct {
	MaxEntries      int
	TTL             time.Duration
	PersistencePath string
}

func DefaultOptimizationCacheConfig() *OptimizationCacheConfig {
	return &OptimizationCacheConfig{MaxEntries: 256, TTL: 30 * time.Minute}
}

// SharedOptimizationCache reuses isolated whole-query plan estimates across
// backends. Persistence and lifecycle remain separate from the storage policy.
type SharedOptimizationCache struct {
	// mu serializes file operations; cache readers/writers never acquire it.
	mu              sync.Mutex
	config          OptimizationCacheConfig
	plans           *cachecore.Cache[*QueryPlanEstimate]
	flushedRevision uint64
}

type persistedOptimizationCache struct {
	Version int                               `json:"version"`
	Entries []persistedOptimizationCacheEntry `json:"entries"`
}

type persistedOptimizationCacheEntry struct {
	Key       string             `json:"key"`
	ExpiresAt time.Time          `json:"expires_at"`
	Plan      *QueryPlanEstimate `json:"plan"`
}

func NewSharedOptimizationCache(config *OptimizationCacheConfig) (*SharedOptimizationCache, error) {
	if config == nil {
		config = DefaultOptimizationCacheConfig()
	}
	resolved := *config
	if resolved.MaxEntries <= 0 {
		resolved.MaxEntries = DefaultOptimizationCacheConfig().MaxEntries
	}
	if resolved.TTL <= 0 {
		resolved.TTL = DefaultOptimizationCacheConfig().TTL
	}
	cache := &SharedOptimizationCache{
		config: resolved,
		plans: cachecore.New(cachecore.Config[*QueryPlanEstimate]{
			MaxEntries: resolved.MaxEntries, TTL: resolved.TTL,
		}),
	}
	if err := cache.load(); err != nil {
		return nil, err
	}
	return cache, nil
}

func (c *SharedOptimizationCache) get(key string) (*QueryPlanEstimate, bool) {
	if c == nil || key == "" {
		return nil, false
	}
	plan, ok := c.plans.Get(key, time.Now())
	if !ok {
		return nil, false
	}
	return cloneQueryPlanEstimate(plan), true
}

func (c *SharedOptimizationCache) put(key string, plan *QueryPlanEstimate) {
	if c == nil || key == "" || plan == nil {
		return
	}
	// Stored plans are immutable, so copying does not hold the storage lock.
	c.plans.Set(key, cloneQueryPlanEstimate(plan), time.Now())
}

func (c *SharedOptimizationCache) stats() OptimizationCacheStats {
	if c == nil {
		return OptimizationCacheStats{}
	}
	stats := c.plans.Stats()
	return OptimizationCacheStats{Hits: stats.Hits, Misses: stats.Misses, Entries: stats.Entries}
}

func (c *SharedOptimizationCache) load() error {
	if c == nil || c.config.PersistencePath == "" {
		return nil
	}
	data, err := os.ReadFile(c.config.PersistencePath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read optimization cache: %w", err)
	}
	var persisted persistedOptimizationCache
	if err := json.Unmarshal(data, &persisted); err != nil {
		return fmt.Errorf("decode optimization cache: %w", err)
	}
	if persisted.Version != 2 {
		return nil
	}
	now := time.Now()
	entries := make([]cachecore.Entry[*QueryPlanEstimate], 0)
	for _, item := range persisted.Entries {
		if item.Key == "" || item.Plan == nil || now.After(item.ExpiresAt) {
			continue
		}
		entries = append(entries, cachecore.Entry[*QueryPlanEstimate]{Key: item.Key, Value: item.Plan, ExpiresAt: item.ExpiresAt})
		if len(entries) >= c.config.MaxEntries {
			break
		}
	}
	c.plans.Restore(entries, now)
	c.flushedRevision = c.plans.Stats().Revision
	return nil
}

// Flush persists a snapshot without holding the plan storage lock during file
// I/O. Updates made after the snapshot remain pending for the next Flush.
func (c *SharedOptimizationCache) Flush() error {
	if c == nil || c.config.PersistencePath == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.plans.Stats().Revision == c.flushedRevision {
		return nil
	}
	snapshot := c.plans.Snapshot(time.Now())
	persisted := persistedOptimizationCache{Version: 2}
	for _, entry := range snapshot.Entries {
		persisted.Entries = append(persisted.Entries, persistedOptimizationCacheEntry{
			Key: entry.Key, ExpiresAt: entry.ExpiresAt, Plan: entry.Value,
		})
	}
	data, err := json.Marshal(persisted)
	if err != nil {
		return fmt.Errorf("encode optimization cache: %w", err)
	}
	directory := filepath.Dir(c.config.PersistencePath)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create optimization cache directory: %w", err)
	}
	temporary, err := os.CreateTemp(directory, ".global-cost-cache-*")
	if err != nil {
		return fmt.Errorf("create optimization cache temp file: %w", err)
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return fmt.Errorf("write optimization cache: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryName, c.config.PersistencePath); err != nil {
		return fmt.Errorf("replace optimization cache: %w", err)
	}
	// Writes made after the snapshot retain a newer revision and are flushed
	// next time. File I/O never blocks plan lookups or inserts.
	c.flushedRevision = snapshot.Revision
	return nil
}

// Close drops every in-memory plan and deletes PersistencePath when it is set.
// It deletes the file even after an explicit Flush, so another cache must load
// it before Close. A missing file is not an error, and Close is idempotent.
func (c *SharedOptimizationCache) Close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flushedRevision = c.plans.Clear()
	path := c.config.PersistencePath
	if path == "" {
		return nil
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove optimization cache: %w", err)
	}
	return nil
}

type OptimizationCacheStats struct {
	Hits               int64
	Misses             int64
	Entries            int
	PlanHits           int64
	PlanMisses         int64
	PlanEntries        int
	AccessPathHits     int64
	AccessPathMisses   int64
	AccessPathEntries  int
	CardinalityHits    int64
	CardinalityMisses  int64
	CardinalityEntries int
}

type joinAccessPathCache struct {
	mu      sync.RWMutex
	entries map[string]*joinMemoEntry
	hits    int64
	misses  int64
}

type joinCardinalityMemo struct {
	rows       map[int]int64
	confidence float64
	warnings   []string
}

type joinCardinalityCache struct {
	mu      sync.RWMutex
	entries map[string]joinCardinalityMemo
	hits    int64
	misses  int64
}

type optimizationPlanCache struct {
	mu     sync.RWMutex
	plans  map[string]*QueryPlanEstimate
	hits   int64
	misses int64
	shared *SharedOptimizationCache
}

func newOptimizationPlanCache() *optimizationPlanCache {
	return &optimizationPlanCache{plans: make(map[string]*QueryPlanEstimate)}
}

func newOptimizationPlanCacheWithShared(shared *SharedOptimizationCache) *optimizationPlanCache {
	return &optimizationPlanCache{plans: make(map[string]*QueryPlanEstimate), shared: shared}
}

func newJoinAccessPathCache() *joinAccessPathCache {
	return &joinAccessPathCache{entries: make(map[string]*joinMemoEntry)}
}

func newJoinCardinalityCache() *joinCardinalityCache {
	return &joinCardinalityCache{entries: make(map[string]joinCardinalityMemo)}
}

func (c *optimizationPlanCache) get(key string) (*QueryPlanEstimate, bool) {
	if c == nil || key == "" {
		return nil, false
	}
	if c.shared != nil {
		return c.shared.get(key)
	}
	c.mu.RLock()
	plan := c.plans[key]
	c.mu.RUnlock()
	c.mu.Lock()
	if plan == nil {
		c.misses++
	} else {
		c.hits++
	}
	c.mu.Unlock()
	if plan == nil {
		return nil, false
	}
	return cloneQueryPlanEstimate(plan), true
}

func (c *optimizationPlanCache) put(key string, plan *QueryPlanEstimate) {
	if c == nil || key == "" || plan == nil {
		return
	}
	if c.shared != nil {
		c.shared.put(key, plan)
		return
	}
	c.mu.Lock()
	c.plans[key] = cloneQueryPlanEstimate(plan)
	c.mu.Unlock()
}

func (c *optimizationPlanCache) stats() OptimizationCacheStats {
	if c == nil {
		return OptimizationCacheStats{}
	}
	if c.shared != nil {
		return c.shared.stats()
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return OptimizationCacheStats{Hits: c.hits, Misses: c.misses, Entries: len(c.plans)}
}

func (b *InternalWhatIfBackend) CacheStats() OptimizationCacheStats {
	if b == nil {
		return OptimizationCacheStats{}
	}
	plan := b.planCache.stats()
	stats := OptimizationCacheStats{
		PlanHits: plan.Hits, PlanMisses: plan.Misses, PlanEntries: plan.Entries,
	}
	if b.accessCache != nil {
		b.accessCache.mu.RLock()
		stats.AccessPathHits, stats.AccessPathMisses, stats.AccessPathEntries =
			b.accessCache.hits, b.accessCache.misses, len(b.accessCache.entries)
		b.accessCache.mu.RUnlock()
	}
	if b.cardinalityCache != nil {
		b.cardinalityCache.mu.RLock()
		stats.CardinalityHits, stats.CardinalityMisses, stats.CardinalityEntries =
			b.cardinalityCache.hits, b.cardinalityCache.misses, len(b.cardinalityCache.entries)
		b.cardinalityCache.mu.RUnlock()
	}
	stats.Hits = stats.PlanHits + stats.AccessPathHits + stats.CardinalityHits
	stats.Misses = stats.PlanMisses + stats.AccessPathMisses + stats.CardinalityMisses
	stats.Entries = stats.PlanEntries + stats.AccessPathEntries + stats.CardinalityEntries
	return stats
}

func (b *InternalWhatIfBackend) CacheVersion() string {
	if b == nil {
		return ""
	}
	parts := tableStatsFingerprint(b.TableInfos) + "|" + costModelFingerprint(NewCostContext(b.DBCtx).Cost)
	sum := sha256.Sum256([]byte(parts))
	return hex.EncodeToString(sum[:8])
}

func TableStatsVersion(tableInfos map[relation.Key]*db.TableInfo) string {
	return tableStatsFingerprint(tableInfos)
}

func (b *InternalWhatIfBackend) optimizationCacheKey(query *LogicalQuery, design *PhysicalDesign,
	options OptimizeOptions) string {
	// Nested SELECTs may have no source text. The legacy query fingerprint
	// cannot distinguish their complete semantics, so never cache a partial key.
	if !hasQueryCacheIdentity(query) {
		return ""
	}
	stats := cacheStatsFingerprint(b.TableInfos, options.WholeQueryCost)
	if stats == "" {
		return ""
	}
	parts := []string{
		"access-semantics-v8",
		RecommendationModelVersion,
		logicalQueryFingerprint(query),
		design.fingerprint(true),
		stats,
		costModelFingerprint(NewCostContext(b.DBCtx).Cost),
		optimizeOptionsFingerprint(options),
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:])
}

func hasQueryCacheIdentity(query *LogicalQuery) bool {
	return query != nil && query.Statement != nil && strings.TrimSpace(query.Statement.Text()) != ""
}

func (b *InternalWhatIfBackend) joinAccessPathCacheKey(table *LogicalTable, design *PhysicalDesign,
	constraints *PlanConstraints) string {
	if table == nil {
		return ""
	}
	tableKey := logicalRelationKey(table)
	info := b.tableInfoForLogical(table)
	stats := cacheStatsFingerprint(map[relation.Key]*db.TableInfo{tableKey: info}, true)
	if stats == "" {
		return ""
	}
	nodeText := ""
	if table.Node != nil {
		if table.Node.StmtNode != nil {
			nodeText = table.Node.StmtNode.Text()
		}
		fingerprint, ok := accessNodeFingerprint(table.Node)
		if !ok {
			return ""
		}
		nodeText += "|" + fingerprint
	}
	constraintFingerprint := ""
	if constraints != nil {
		constraintFingerprint = constraints.Fingerprint()
	}
	parts := fmt.Sprintf("%s:%s:%s:%s:%s:%s:%s", tableKey.Encode(), table.RealName, table.Alias, nodeText,
		design.tableFingerprint(tableKey, true), stats, constraintFingerprint)
	sum := sha256.Sum256([]byte(parts + "|" + costModelFingerprint(NewCostContext(b.DBCtx).Cost)))
	return hex.EncodeToString(sum[:])
}

// accessNodeFingerprint includes pushed predicates absent from a leaf's
// WhereExpr and occurrence-local dependencies absent from its SELECT list.
// Sorting copies keeps cache identity deterministic without mutating the IR.
func accessNodeFingerprint(node *explain.VirtualTable) (string, bool) {
	where, ok := accessExpressionFingerprint(node.GetWhereExpr())
	if !ok {
		return "", false
	}
	parts := []any{node.QueryBlockID, where}
	if node.AllColumns != nil {
		columns := append([]string(nil), node.AllColumns.Items()...)
		sort.Strings(columns)
		parts = append(parts, columns)
	}
	for _, fields := range []*explain.VirtualFieldSet{node.SelectFields, node.JoinFields, node.OrderFields, node.GroupFields} {
		var columns []string
		if fields != nil {
			columns = fields.GetColumnNames()
		}
		parts = append(parts, columns)
	}
	if dnf := node.GetWhereDNF(); dnf != nil {
		parts = append(parts, fmt.Sprintf("overflow:%t", dnf.Overflow))
		var arms []string
		for _, conjunct := range dnf.Conjuncts {
			if conjunct == nil {
				arms = append(arms, "null")
				continue
			}
			var conditions []string
			for _, condition := range conjunct.OpConditions.Data() {
				if condition == nil {
					continue
				}
				value, ok := accessExpressionFingerprint(condition.Expr)
				if !ok {
					return "", false
				}
				if condition.Expr == nil {
					encoded, err := json.Marshal(condition.Value)
					if err != nil {
						return "", false
					}
					value = string(encoded)
				}
				encoded, _ := json.Marshal([]string{condition.SchemaL, condition.TableL, condition.RealTableL, condition.ColumnL,
					fmt.Sprint(condition.Code), fmt.Sprint(condition.Op), value})
				conditions = append(conditions, string(encoded))
			}
			for _, condition := range conjunct.OtherConditions.Data() {
				value, ok := accessExpressionFingerprint(condition)
				if !ok {
					return "", false
				}
				conditions = append(conditions, value)
			}
			sort.Strings(conditions)
			encoded, _ := json.Marshal(conditions)
			arms = append(arms, string(encoded))
		}
		sort.Strings(arms)
		encoded, _ := json.Marshal(arms)
		parts = append(parts, string(encoded))
	}
	encoded, _ := json.Marshal(parts)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), true
}

func (b *InternalWhatIfBackend) getJoinAccessPath(key string) (*joinMemoEntry, bool) {
	if b == nil || b.accessCache == nil || key == "" {
		return nil, false
	}
	b.accessCache.mu.RLock()
	entry := b.accessCache.entries[key]
	b.accessCache.mu.RUnlock()
	b.accessCache.mu.Lock()
	if entry == nil {
		b.accessCache.misses++
	} else {
		b.accessCache.hits++
	}
	b.accessCache.mu.Unlock()
	if entry == nil {
		return nil, false
	}
	return &joinMemoEntry{plan: clonePlanNode(entry.plan), confidence: entry.confidence,
		warnings: append([]string(nil), entry.warnings...), scanAlternative: clonePlanNode(entry.scanAlternative)}, true
}

func (b *InternalWhatIfBackend) putJoinAccessPath(key string, entry *joinMemoEntry) {
	if b == nil || b.accessCache == nil || key == "" || entry == nil {
		return
	}
	b.accessCache.mu.Lock()
	b.accessCache.entries[key] = &joinMemoEntry{plan: clonePlanNode(entry.plan), confidence: entry.confidence,
		warnings: append([]string(nil), entry.warnings...), scanAlternative: clonePlanNode(entry.scanAlternative)}
	b.accessCache.mu.Unlock()
}

func (b *InternalWhatIfBackend) cachedJoinSubsetRows(query *LogicalQuery, baseRows []int64) (map[int]int64, float64, []string) {
	if !hasQueryCacheIdentity(query) {
		return b.estimateJoinSubsetRows(query, baseRows)
	}
	keyText := logicalQueryFingerprint(query) + "|" + tableStatsFingerprint(b.TableInfos) + fmt.Sprintf("|%v", baseRows)
	sum := sha256.Sum256([]byte(keyText))
	key := hex.EncodeToString(sum[:])
	if b.cardinalityCache != nil {
		b.cardinalityCache.mu.RLock()
		memo, ok := b.cardinalityCache.entries[key]
		b.cardinalityCache.mu.RUnlock()
		b.cardinalityCache.mu.Lock()
		if ok {
			b.cardinalityCache.hits++
		} else {
			b.cardinalityCache.misses++
		}
		b.cardinalityCache.mu.Unlock()
		if ok {
			return cloneSubsetRows(memo.rows), memo.confidence, append([]string(nil), memo.warnings...)
		}
	}
	rows, confidence, warnings := b.estimateJoinSubsetRows(query, baseRows)
	if b.cardinalityCache != nil {
		b.cardinalityCache.mu.Lock()
		b.cardinalityCache.entries[key] = joinCardinalityMemo{
			rows: cloneSubsetRows(rows), confidence: confidence, warnings: append([]string(nil), warnings...),
		}
		b.cardinalityCache.mu.Unlock()
	}
	return rows, confidence, warnings
}

func cloneSubsetRows(rows map[int]int64) map[int]int64 {
	clone := make(map[int]int64, len(rows))
	for key, value := range rows {
		clone[key] = value
	}
	return clone
}

func logicalQueryFingerprint(query *LogicalQuery) string {
	if query == nil {
		return ""
	}
	parts := []string{fmt.Sprintf("%T", query.Statement)}
	if query.Statement != nil {
		parts = append(parts, strings.TrimSpace(query.Statement.Text()))
	}
	if query.Root != nil {
		parts = append(parts, fmt.Sprintf("block:%d:case:%d", query.Root.QueryBlockID, query.Root.Canonicalizer().Mode()))
	}
	for _, table := range query.Tables {
		if table != nil {
			block := 0
			if table.Node != nil {
				block = table.Node.QueryBlockID
			}
			parts = append(parts, fmt.Sprintf("t:%d:%d:%s:%s:%s:%s:%s", table.ID, block, logicalRelationKey(table).Encode(), table.Alias, table.RealName, table.CTEName, table.DerivedName))
		}
	}
	for _, join := range query.Joins {
		parts = append(parts, fmt.Sprintf("j:%d.%s=%d.%s", join.Left.TableID, join.Left.Column, join.Right.TableID, join.Right.Column))
	}
	if query.CTE != nil {
		parts = append(parts, "cte:"+query.CTE.Name)
	}
	if query.SetOp != nil {
		parts = append(parts, fmt.Sprintf("set:%v", query.SetOp.Operators))
		for _, branch := range query.SetOp.Branches {
			if branch != nil && branch.Root != nil {
				parts = append(parts, fmt.Sprintf("branch-block:%d", branch.Root.QueryBlockID))
			}
		}
	}
	if query.DML != nil {
		parts = append(parts, fmt.Sprintf("dml:%v", query.DML.Kind))
		for _, target := range query.DML.Targets {
			parts = append(parts, fmt.Sprintf("dml-target:%d:%s:%s:%s:%v",
				target.TableID, target.Relation.Encode(), target.Table, target.Alias, target.UpdatedColumns))
		}
		if query.DML.Read != nil {
			parts = append(parts, "dml-read:"+logicalQueryFingerprint(query.DML.Read))
		}
	}
	return strings.Join(parts, ";")
}

func tableStatsFingerprint(tableInfos map[relation.Key]*db.TableInfo) string {
	return planningStatsFingerprint(tableInfos, false)
}

func planningStatsFingerprint(tableInfos map[relation.Key]*db.TableInfo, includeWorkMetadata bool) string {
	return encodeStatsFingerprint(tableInfos, includeWorkMetadata, false)
}

// Whole-query plans and their leaf memos use typed evidence in their private
// cache keys. The reported and legacy planning identities retain their encoding.
func cacheStatsFingerprint(tableInfos map[relation.Key]*db.TableInfo, wholeQuery bool) string {
	return encodeStatsFingerprint(tableInfos, wholeQuery, wholeQuery)
}

func encodeStatsFingerprint(tableInfos map[relation.Key]*db.TableInfo, includeWorkMetadata, typedEvidence bool) string {
	keys := make([]relation.Key, 0, len(tableInfos))
	for key := range tableInfos {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Encode() < keys[j].Encode() })
	// Preserve the fingerprint's byte format while hashing sampled rows
	// incrementally. Scratch storage grows with row width, not row count.
	digest := sha256.New()
	var buffer []byte
	var rowKeys []string
	for i, key := range keys {
		info := tableInfos[key]
		buffer = buffer[:0]
		if i > 0 {
			buffer = append(buffer, '|')
		}
		buffer = append(buffer, key.Encode()...)
		buffer = append(buffer, ':')
		if info == nil {
			buffer = append(buffer, "nil"...)
			digest.Write(buffer)
			continue
		}
		var metaPart string
		if info.Meta != nil {
			metaPart = fmt.Sprintf("%d:%d:%d:%d:%d", info.Meta.Version, info.Meta.Rows,
				info.Meta.DataLength, info.Meta.IndexLength, info.Meta.UpdateTime.UnixNano())
			if includeWorkMetadata {
				metaPart += fmt.Sprintf(":%s:%d:%s", info.Meta.Engine, len(info.Meta.Partitions), columnBindingFingerprint(info.Meta))
			}
		}
		var statsParts []string
		if info.Stats != nil {
			statsParts = append(statsParts, fmt.Sprintf("rows=%d:pages=%d:rpp=%d:samples=%d:method=%s",
				info.Stats.TotalRows, info.Stats.TotalPages, info.Stats.RowsPerPage,
				len(info.Stats.PageSamples), info.Stats.SamplingMethod))
			if includeWorkMetadata {
				statsParts = append(statsParts, fmt.Sprintf("version=%v", info.Stats.MySQLVersion))
			}
			if limit := db.IndexDiveLimit(info); limit != db.EqRangeIndexDiveLimit {
				statsParts = append(statsParts, fmt.Sprintf("in-dive-limit=%d", limit))
			}
			if info.Stats.OptimizerSwitches.UsesIndexExtensions() {
				statsParts = append(statsParts, "index-extensions=on")
			}
			columns := append([]*db.ColumnStats(nil), info.Stats.Columns...)
			sort.SliceStable(columns, func(i, j int) bool { return columns[i].Name < columns[j].Name })
			for _, column := range columns {
				if column != nil {
					statsParts = append(statsParts, fmt.Sprintf("c:%s:%d:%d:%v:%v:%.6f", column.Name,
						column.DistinctCount, column.NullCount, column.MinValue, column.MaxValue, column.AvgLength))
				}
			}
			indexes := append([]*db.IndexStats(nil), info.Stats.Indexes...)
			sort.SliceStable(indexes, func(i, j int) bool { return indexes[i].Name < indexes[j].Name })
			for _, index := range indexes {
				if index != nil {
					statsParts = append(statsParts, fmt.Sprintf("i:%s:%d:%v:%d:%d:%d:%d:%.6f", index.Name,
						index.Cardinality, index.PrefixCardinalities, index.IndexPages, index.LeafPages,
						index.TreeHeight, index.KeyLength, index.Selectivity))
				}
			}
			histogramNames := make([]string, 0, len(info.Stats.Histograms))
			for name := range info.Stats.Histograms {
				histogramNames = append(histogramNames, name)
			}
			sort.Strings(histogramNames)
			for _, name := range histogramNames {
				histogram := info.Stats.Histograms[name]
				if histogram == nil {
					statsParts = append(statsParts, "h:"+name+":nil")
					continue
				}
				if typedEvidence && histogram.HistogramType == "singleton" {
					// Domain coverage distinguishes complete from nearly complete
					// histograms and interprets integer endpoints by their type.
					statsParts = append(statsParts, fmt.Sprintf("h:%s:%s:%d:%g:%q:%q:%q", name,
						histogram.HistogramType, len(histogram.Buckets), histogram.SamplingRate,
						histogram.DataType, histogram.CharsetName, histogram.CollationName))
					for _, bucket := range histogram.Buckets {
						statsParts = append(statsParts, fmt.Sprintf("b:%d:%T:%v:%T:%v:%g:%d", bucket.BucketNumber,
							bucket.LowerBound, bucket.LowerBound, bucket.UpperBound, bucket.UpperBound, bucket.Frequency, bucket.DistinctCount))
					}
					continue
				}
				statsParts = append(statsParts, fmt.Sprintf("h:%s:%s:%d:%.6f", name,
					histogram.HistogramType, len(histogram.Buckets), histogram.SamplingRate))
				for _, bucket := range histogram.Buckets {
					statsParts = append(statsParts, fmt.Sprintf("b:%d:%v:%v:%.8f:%d", bucket.BucketNumber,
						bucket.LowerBound, bucket.UpperBound, bucket.Frequency, bucket.DistinctCount))
				}
			}
		}
		buffer = append(buffer, metaPart...)
		buffer = append(buffer, ':')
		buffer = append(buffer, strings.Join(statsParts, ",")...)
		digest.Write(buffer)
		if info.Stats == nil {
			continue
		}
		for _, sample := range info.Stats.PageSamples {
			if sample == nil {
				continue
			}
			buffer = append(buffer[:0], ",p:"...)
			buffer = strconv.AppendInt(buffer, int64(sample.PageNumber), 10)
			buffer = strconv.AppendInt(append(buffer, ':'), int64(sample.RecordCount), 10)
			buffer = strconv.AppendInt(append(buffer, ':'), sample.ApproxBytes, 10)
			digest.Write(buffer)
			for _, row := range sample.Rows {
				rowKeys = rowKeys[:0]
				for name := range row {
					rowKeys = append(rowKeys, name)
				}
				sort.Strings(rowKeys)
				buffer = append(buffer[:0], ",r:"...)
				if typedEvidence {
					buffer = binary.AppendUvarint(buffer, uint64(len(rowKeys)))
					for _, name := range rowKeys {
						buffer = appendSizedText(buffer, name)
						var ok bool
						buffer, ok = appendCacheSampleValue(buffer, row[name])
						if !ok {
							return ""
						}
					}
					digest.Write(buffer)
					continue
				}
				for j, name := range rowKeys {
					if j > 0 {
						buffer = append(buffer, ',')
					}
					buffer = append(buffer, name...)
					buffer = appendSampleValue(append(buffer, '='), row[name])
				}
				digest.Write(buffer)
			}
		}
	}
	sum := digest.Sum(nil)
	return hex.EncodeToString(sum[:8])
}

func appendSizedText(buffer []byte, s string) []byte {
	buffer = binary.AppendUvarint(buffer, uint64(len(s)))
	return append(buffer, s...)
}

// appendCacheSampleValue writes a type tag and one self-delimiting SQL value.
// Unsupported representations bypass private memoization.
func appendCacheSampleValue(buffer []byte, value any) ([]byte, bool) {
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

// Grouped access and parameterized predicates also depend on the bound
// column metadata when the statistics snapshot is otherwise identical.
func columnBindingFingerprint(meta *db.TableMeta) string {
	types := make([]string, 0, len(meta.Columns))
	add := func(name string, column *db.TableColumnMeta) {
		if column == nil {
			return
		}
		types = append(types, name+":"+column.DataType+":"+column.ColumnType+":"+
			strconv.Itoa(int(column.DataTypeClass))+":"+strconv.FormatBool(column.IsNullable)+":"+strconv.FormatBool(column.PrimaryKey))
	}
	if meta.ColumnMap != nil {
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

// appendSampleValue uses the default fmt representation of sampled values.
func appendSampleValue(buffer []byte, value any) []byte {
	switch value := value.(type) {
	case nil:
		return append(buffer, "<nil>"...)
	case string:
		return append(buffer, value...)
	case int:
		return strconv.AppendInt(buffer, int64(value), 10)
	case int64:
		return strconv.AppendInt(buffer, value, 10)
	case uint64:
		return strconv.AppendUint(buffer, value, 10)
	case float32:
		return strconv.AppendFloat(buffer, float64(value), 'g', -1, 32)
	case float64:
		return strconv.AppendFloat(buffer, value, 'g', -1, 64)
	case bool:
		return strconv.AppendBool(buffer, value)
	default:
		return fmt.Append(buffer, value)
	}
}

func costModelFingerprint(model *costModel) string {
	if model == nil {
		return ""
	}
	return fmt.Sprintf("%.8f:%.8f:%.8f:%.8f:%.8f:%.8f:%.8f:%.8f",
		model.MemoryBlockReadCost, model.IOBlockReadCost, model.RowEvaluateCost, model.KeyCompareCost,
		model.DiskTempTableCreateCost, model.DiskTempTableRowCost,
		model.MemoryTempTableCreateCost, model.MemoryTempTableRowCost)
}

func optimizeOptionsFingerprint(options OptimizeOptions) string {
	constraintFingerprint := ""
	if options.PlanConstraints != nil {
		constraintFingerprint = options.PlanConstraints.Fingerprint()
	}
	return fmt.Sprintf("%d:%d:%d:%d:%d:%d:%t:%t:%t:%s", options.RecursiveCTEMaxIterations,
		options.RecursiveCTEMemoryBytes, options.RecursiveCTEDefaultRowWidth,
		options.BKAJoinBufferBytes, options.MRRBufferBytes, options.BKAMinOuterRows,
		options.DisableBKA, options.DisableMRR, options.WholeQueryCost, constraintFingerprint)
}

func cloneQueryPlanEstimate(plan *QueryPlanEstimate) *QueryPlanEstimate {
	if plan == nil {
		return nil
	}
	clone := *plan
	clone.Root = clonePlanNode(plan.Root)
	clone.UsedIndexes = append([]IndexRef(nil), plan.UsedIndexes...)
	clone.Warnings = append([]string(nil), plan.Warnings...)
	clone.Unsupported = append([]string(nil), plan.Unsupported...)
	return &clone
}

func clonePlanNode(node *PlanNode) *PlanNode {
	if node == nil {
		return nil
	}
	clone := *node
	clone.Children = make([]*PlanNode, len(node.Children))
	for i, child := range node.Children {
		clone.Children[i] = clonePlanNode(child)
	}
	clone.UsedIndexes = append([]IndexRef(nil), node.UsedIndexes...)
	clone.Properties.Ordering = append([]OrderKey(nil), node.Properties.Ordering...)
	clone.Properties.ParameterizedBy = append([]string(nil), node.Properties.ParameterizedBy...)
	clone.Details = make(map[string]any, len(node.Details))
	for key, value := range node.Details {
		clone.Details[key] = value
	}
	return &clone
}
