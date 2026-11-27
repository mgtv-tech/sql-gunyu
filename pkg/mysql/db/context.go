package db

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"gorm.io/gorm"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/internal/reqtrace"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

type DBContext struct {
	Context   context.Context
	Language  string
	Schema    string
	Charset   string
	Collation string

	catalog        *sqli18n.Catalog
	db             *gorm.DB
	globalConfigDB *gorm.DB

	schemaCacheMu        sync.RWMutex
	schemaCache          *collections.Map[string, *schemaCachedInfo]
	kvCache              sync.Map
	tableCache           *TableInfoLayeredCache
	analysisSnapshots    sync.Map // *TableInfo -> analysisSnapshot for immutable borrowed views
	analysisSnapshotsMu  sync.Mutex
	analysisSnapshotPtrs map[relation.Key]*TableInfo

	optimizerSessionOnce   sync.Once
	optimizerSessionVal    optimizerSession
	optimizerSessionLoaded atomic.Bool
	costConstantsOnce      sync.Once
	costConstants          CostConstants
	sortBufferOnce         sync.Once
	sortBufferSize         int64
	sortBufferKnown        bool
	frozenOnline           bool
	sessionDetached        bool

	sampleMatchCacheMu sync.Mutex
	sampleMatchCache   *SampleMatchCache

	canonicalizer    relation.Canonicalizer
	canonicalizerSet bool
	Version          util.MySQLVersion
}

func NewDBContext(ctx context.Context, db *gorm.DB) *DBContext {
	return NewDBContextWithTableCache(ctx, db, nil)
}

func NewDBContextWithTableCache(ctx context.Context, db *gorm.DB, tableCache *TableInfoLayeredCache) *DBContext {
	canonicalizer := relation.MustCanonicalizer(1)
	if tableCache != nil {
		canonicalizer = tableCache.Canonicalizer()
	}
	return NewDBContextForRequest(ctx, db, "", canonicalizer, tableCache)
}

// NewDBContextForRequest constructs a request-local context around a pinned
// GORM connection, request default database, and frozen relation canonicalizer.
// When a shared cache is provided, its frozen canonicalizer is authoritative so
// local and shared lookup identities cannot diverge.
func NewDBContextForRequest(
	ctx context.Context,
	pinnedDB *gorm.DB,
	requestDefault string,
	canonicalizer relation.Canonicalizer,
	tableCache *TableInfoLayeredCache,
) *DBContext {
	version := GetMySQLVersion(ctx, pinnedDB)
	var resolved util.MySQLVersion
	if version != nil {
		resolved = *version
	}
	return NewDBContextForRequestWithVersion(ctx, pinnedDB, requestDefault, canonicalizer, tableCache, resolved)
}

// NewDBContextForRequestWithVersion constructs a request-local context using
// an already observed server version without querying it again. The version is
// copied, and a shared table cache remains authoritative for relation identity.
func NewDBContextForRequestWithVersion(
	ctx context.Context,
	pinnedDB *gorm.DB,
	requestDefault string,
	canonicalizer relation.Canonicalizer,
	tableCache *TableInfoLayeredCache,
	version util.MySQLVersion,
) *DBContext {
	if ctx == nil {
		ctx = context.Background()
	}
	if tableCache != nil {
		canonicalizer = tableCache.Canonicalizer()
	}
	return &DBContext{
		Context:          ctx,
		Schema:           requestDefault,
		db:               pinnedDB,
		schemaCache:      collections.NewMap[string, *schemaCachedInfo](),
		tableCache:       tableCache,
		canonicalizer:    canonicalizer,
		canonicalizerSet: true,
		Version:          version,
	}
}

// Canonicalizer returns the frozen relation canonicalizer used by this request.
func (ctx *DBContext) Canonicalizer() relation.Canonicalizer {
	if ctx == nil || !ctx.canonicalizerSet {
		return relation.MustCanonicalizer(1)
	}
	return ctx.canonicalizer
}

// RelationKey returns the request's canonical lookup identity for a table.
func (ctx *DBContext) RelationKey(schemaName, tableName string) relation.Key {
	return ctx.Canonicalizer().Key(schemaName, tableName)
}

// InvalidateTableInfo removes cached metadata, statistics, and samples for one
// table from both the request-local cache and the optional shared table cache.
// Callers that execute DDL or ANALYZE TABLE must invalidate before collecting
// table information again so cost and what-if evaluation cannot observe a
// stale physical design or stale statistics.
func (ctx *DBContext) InvalidateTableInfo(schemaName, tableName string) {
	if ctx == nil {
		return
	}
	schemaName = strings.TrimSpace(schemaName)
	tableName = strings.TrimSpace(tableName)
	if schemaName == "" || tableName == "" {
		return
	}
	ctx.InvalidateTableInfoByKey(ctx.RelationKey(schemaName, tableName))
}

// InvalidateTableInfoByKey removes request-local and shared entries for one
// canonical physical relation.
func (ctx *DBContext) InvalidateTableInfoByKey(key relation.Key) {
	if ctx == nil || key.Empty() {
		return
	}
	ctx.schemaCacheMu.Lock()
	if ctx.schemaCache != nil {
		if schema := ctx.schemaCache.Get(key.Database); schema != nil && schema.tables != nil {
			schema.tables.Delete(key.Table)
		}

		// Preserve compatibility for contexts assembled directly instead of via
		// a constructor, whose maps may still contain display-form keys.
		if !ctx.canonicalizerSet {
			for _, schemaKey := range ctx.schemaCache.Keys() {
				if !strings.EqualFold(schemaKey, key.Database) {
					continue
				}
				schema := ctx.schemaCache.Get(schemaKey)
				if schema == nil || schema.tables == nil {
					continue
				}
				for _, tableKey := range schema.tables.Keys() {
					if strings.EqualFold(tableKey, key.Table) {
						schema.tables.Delete(tableKey)
					}
				}
			}
		}
	}
	ctx.schemaCacheMu.Unlock()
	ctx.deleteAnalysisSnapshot(key)
	ctx.ResetSampleMatchCache()
	if ctx.tableCache != nil {
		ctx.tableCache.InvalidateRelation(key)
	}
}

// SampleMatchCache returns the request-scoped bounded sample match cache,
// initializing it lazily on first use.
func (ctx *DBContext) SampleMatchCache() *SampleMatchCache {
	if ctx == nil {
		return nil
	}
	ctx.sampleMatchCacheMu.Lock()
	defer ctx.sampleMatchCacheMu.Unlock()
	if ctx.sampleMatchCache == nil {
		ctx.sampleMatchCache = NewSampleMatchCache(DefaultSampleMatchCacheMaxEntries)
	}
	return ctx.sampleMatchCache
}

// SetSampleMatchCache replaces the request-scoped sample match cache.
func (ctx *DBContext) SetSampleMatchCache(cache *SampleMatchCache) {
	if ctx == nil {
		return
	}
	ctx.sampleMatchCacheMu.Lock()
	ctx.sampleMatchCache = cache
	ctx.sampleMatchCacheMu.Unlock()
}

// ResetSampleMatchCache drops cached sample match counts for this request.
func (ctx *DBContext) ResetSampleMatchCache() {
	if ctx == nil {
		return
	}
	ctx.sampleMatchCacheMu.Lock()
	cache := ctx.sampleMatchCache
	ctx.sampleMatchCacheMu.Unlock()
	if cache != nil {
		cache.Reset()
	}
}

type schemaCachedInfo struct {
	meta   *SchemaMeta
	tables *collections.Map[string, *tableCachedInfo]
}

// tableCachedInfo entries are immutable once stored in schemaCache.
type tableCachedInfo struct {
	info      *TableInfo
	updated   time.Time
	cacheGen  uint64
	fromCache bool
}

func (ctx *DBContext) getLocalTableInfo(key relation.Key) (*tableCachedInfo, bool) {
	if ctx == nil {
		return nil, false
	}
	ctx.schemaCacheMu.RLock()
	defer ctx.schemaCacheMu.RUnlock()
	if ctx.schemaCache == nil {
		return nil, false
	}
	scm := ctx.schemaCache.Get(key.Database)
	if scm == nil {
		return nil, false
	}
	if scm.tables == nil {
		return nil, true
	}
	return scm.tables.Get(key.Table), true
}

func (ctx *DBContext) ensureLocalSchema(key relation.Key, schemaMeta *SchemaMeta) {
	if ctx == nil {
		return
	}
	ctx.schemaCacheMu.Lock()
	defer ctx.schemaCacheMu.Unlock()
	if ctx.schemaCache == nil {
		ctx.schemaCache = collections.NewMap[string, *schemaCachedInfo]()
	}
	if existing := ctx.schemaCache.Get(key.Database); existing != nil {
		if existing.tables == nil {
			existing.tables = collections.NewMap[string, *tableCachedInfo]()
		}
		if existing.meta == nil {
			existing.meta = schemaMeta
		}
		return
	}
	ctx.schemaCache.Set(key.Database, &schemaCachedInfo{
		meta:   schemaMeta,
		tables: collections.NewMap[string, *tableCachedInfo](),
	})
}

func (ctx *DBContext) setLocalTableInfoIfSchemaCached(key relation.Key, info *TableInfo, updated time.Time) {
	ctx.setLocalTableInfoWithGeneration(key, info, updated, 0, false)
}

func (ctx *DBContext) setLocalTableInfoWithGeneration(key relation.Key, info *TableInfo, updated time.Time, cacheGen uint64, fromCache bool) {
	if ctx == nil || info == nil {
		return
	}
	ctx.schemaCacheMu.Lock()
	defer ctx.schemaCacheMu.Unlock()
	if ctx.schemaCache == nil {
		return
	}
	scm := ctx.schemaCache.Get(key.Database)
	if scm == nil {
		return
	}
	if scm.tables == nil {
		scm.tables = collections.NewMap[string, *tableCachedInfo]()
	}
	if existing := scm.tables.Get(key.Table); existing != nil && existing.info != nil && existing.updated.Add(time.Hour).After(updated) {
		sameGen := !fromCache || !existing.fromCache || existing.cacheGen == cacheGen
		if sameGen && tableInfoCacheDetailRank(existing.info, existing.info.hasSampledDetail(), existing.info.HasPageSamples()) >
			tableInfoCacheDetailRank(info, info.hasSampledDetail(), info.HasPageSamples()) {
			return
		}
	}
	scm.tables.Set(key.Table, &tableCachedInfo{
		info:      info,
		updated:   updated,
		cacheGen:  cacheGen,
		fromCache: fromCache,
	})
}

type tableInfoDetail uint8

const (
	// 只返回元数据：Meta + Columns + Indexes，不加载 Stats / PageSamples
	tableInfoDetailBase tableInfoDetail = iota
	// 返回元数据加统计信息，适合规则和 cost 读取 rows/index/histogram，但不保证 PageSamples
	tableInfoDetailStats
	// 返回完整信息，包含 PageSamples，只给 what-if / sample 依赖路径用
	tableInfoDetailSamples
)

func (ctx *DBContext) GetTableMeta(schemaName, tableName string) (*TableMeta, error) {
	key := ctx.RelationKey(schemaName, tableName)
	now := time.Now()
	var startGen uint64
	if ctx.tableCache != nil {
		startGen = ctx.tableCache.tableGeneration(key.Encode())
	}

	local, hasSchema := ctx.getLocalTableInfo(key)
	if local != nil && local.info != nil && local.info.Meta != nil &&
		local.updated.Add(time.Hour).After(now) &&
		!(ctx.tableCache != nil && local.fromCache && local.cacheGen != startGen) {
		return local.info.Meta, nil
	}

	if ctx.tableCache != nil {
		if cached, cachedGen, ok := ctx.tableCache.getTableInfoWithDetailAndGeneration(key.Encode(), now, tableInfoDetailBase); ok && cached != nil && cached.Meta != nil {
			ctx.setLocalTableInfoWithGeneration(key, cached, time.Now(), cachedGen, true)
			return cached.Meta, nil
		}
	}

	if ctx.Context != nil {
		if err := ctx.Context.Err(); err != nil {
			return nil, err
		}
	}
	if ctx.db == nil {
		return nil, errors.New("database connection is not attached")
	}

	trace := reqtrace.FromContext(ctx.Context)
	var loadStart time.Time
	if trace != nil {
		loadStart = time.Now()
		defer func() {
			trace.AddMetadataLoad(time.Since(loadStart))
		}()
	}

	if !hasSchema {
		schemaMeta, err := GetSchemaMeta(ctx.Context, ctx.db, schemaName)
		if err != nil {
			return nil, err
		}
		ctx.ensureLocalSchema(key, schemaMeta)
	}

	meta, err := getTableMeta(ctx.Context, ctx.db, schemaName, tableName, &ctx.Version)
	if err != nil {
		return nil, err
	}

	ctx.setLocalTableInfoWithGeneration(key, &TableInfo{
		Meta: meta,
	}, time.Now(), startGen, ctx.tableCache != nil)

	return meta, nil
}

// GetTableInfo returns table metadata plus column/index statistics.
// Use this for callers that need stats but do not require raw sampled pages.
func (ctx *DBContext) GetTableInfo(schemaName, tableName string) (*TableInfo, error) {
	return ctx.getTableInfo(schemaName, tableName, tableInfoDetailStats)
}

// GetCachedTableInfo returns already cached table metadata plus aggregate
// statistics from the request-local or shared cache without querying the
// database. It returns (nil, false) when only base metadata or no valid cached
// entry is available.
func (ctx *DBContext) GetCachedTableInfo(schemaName, tableName string) (*TableInfo, bool) {
	if ctx == nil {
		return nil, false
	}
	key := ctx.RelationKey(schemaName, tableName)
	now := time.Now()
	var startGen uint64
	if ctx.tableCache != nil {
		startGen = ctx.tableCache.tableGeneration(key.Encode())
	}

	if local, _ := ctx.getLocalTableInfo(key); local != nil && local.updated.Add(time.Hour).After(now) && local.info != nil &&
		!(ctx.tableCache != nil && local.fromCache && local.cacheGen != startGen) &&
		tableInfoSatisfiesDetail(local.info, tableInfoDetailStats) {
		return local.info, true
	}

	if ctx.tableCache != nil {
		if cached, cachedGen, ok := ctx.tableCache.getTableInfoWithDetailAndGeneration(key.Encode(), now, tableInfoDetailStats); ok &&
			tableInfoSatisfiesDetail(cached, tableInfoDetailStats) {
			ctx.setLocalTableInfoWithGeneration(key, cached, now, cachedGen, true)
			return cached, true
		}
	}

	return nil, false
}

// GetTableInfoBase returns only metadata needed for schema-aware features
// such as column expansion and PK lookup. It intentionally skips stats/samples.
func (ctx *DBContext) GetTableInfoBase(schemaName, tableName string) (*TableInfo, error) {
	return ctx.getTableInfo(schemaName, tableName, tableInfoDetailBase)
}

// GetTableInfoWithSamples returns full metadata, statistics, and sampled pages.
// Use this only for cost/index what-if paths that depend on PageSamples.
func (ctx *DBContext) GetTableInfoWithSamples(schemaName, tableName string) (*TableInfo, error) {
	return ctx.getTableInfo(schemaName, tableName, tableInfoDetailSamples)
}

func (ctx *DBContext) getTableInfo(schemaName, tableName string, detail tableInfoDetail) (*TableInfo, error) {
	info, _, err := ctx.getTableInfoWithBorrow(schemaName, tableName, detail, false)
	return info, err
}

// getTableInfoWithBorrow loads table information up to detail. When
// borrowSamples is true and detail is tableInfoDetailSamples, a cache-backed
// read-only view is returned with borrowed=true and is never stored in
// schemaCache; any entry satisfied from schemaCache or returned as a mutable
// copy returns borrowed=false.
func (ctx *DBContext) getTableInfoWithBorrow(schemaName, tableName string, detail tableInfoDetail, borrowSamples bool) (*TableInfo, bool, error) {
	key := ctx.RelationKey(schemaName, tableName)
	now := time.Now()
	var baseHint *TableInfo
	var baseHintGen uint64
	var startGen uint64
	if ctx.tableCache != nil {
		startGen = ctx.tableCache.tableGeneration(key.Encode())
	}

	local, hasSchema := ctx.getLocalTableInfo(key)
	if local != nil && local.updated.Add(time.Hour).After(now) && local.info != nil &&
		!(ctx.tableCache != nil && local.fromCache && local.cacheGen != startGen) {
		if tableInfoSatisfiesDetail(local.info, detail) {
			return local.info, false, nil
		}

		// Reuse base-only metadata (Stats == nil) when upgrading to stats/samples,
		// preserving its original BaseTTL expiry. Never reuse a cached entry that
		// already had Stats (whose samples expired after SampleTTL < BaseTTL),
		// because resampling against stale TableMeta creates a torn snapshot.
		if local.info.Stats == nil {
			baseHint = local.info
			baseHintGen = startGen
		}
	}

	if ctx.tableCache != nil {
		if borrowSamples && detail == tableInfoDetailSamples {
			if borrowed := ctx.tableCache.borrowSampledTableInfo(key.Encode(), now); borrowed != nil {
				return borrowed, true, nil
			}
			// Never fall through to getTableInfoWithDetail(..., tableInfoDetailSamples)
			// on the borrow path: that would deep-copy PageSamples and expose a mutable
			// copy to both schemaCache and analysisSnapshots. Only check for a base-only
			// hint so cold upgrades can reuse cached TableMeta without re-querying it.
			if baseHint == nil {
				if cached, cachedGen, ok := ctx.tableCache.getTableInfoWithDetailAndGeneration(key.Encode(), now, tableInfoDetailBase); ok && cached != nil && cached.Stats == nil {
					baseHint = cached
					baseHintGen = cachedGen
				}
			}
		} else {
			if cached, cachedGen, ok := ctx.tableCache.getTableInfoWithDetailAndGeneration(key.Encode(), now, detail); ok && cached != nil {
				if tableInfoSatisfiesDetail(cached, detail) {
					ctx.setLocalTableInfoWithGeneration(key, cached, time.Now(), cachedGen, true)
					return cached, false, nil
				}
				if cached.Stats == nil {
					baseHint = cached
					baseHintGen = cachedGen
				}
			}
		}
	}

	if ctx.Context != nil {
		if err := ctx.Context.Err(); err != nil {
			return nil, false, err
		}
	}
	if ctx.db == nil {
		return nil, false, errors.New("database connection is not attached")
	}

	trace := reqtrace.FromContext(ctx.Context)
	var loadStart time.Time
	if trace != nil {
		loadStart = time.Now()
		defer func() {
			trace.AddMetadataLoad(time.Since(loadStart))
		}()
	}

	if !hasSchema {
		schemaMeta, err := GetSchemaMeta(ctx.Context, ctx.db, schemaName)
		if err != nil {
			return nil, false, err
		}
		ctx.ensureLocalSchema(key, schemaMeta)
	}

	reusedBase := false
	var reusedBaseVersion uint64
	loader := func(attemptGen uint64) (*TableInfo, error) {
		reusedBase = false
		reusedBaseVersion = 0
		if detail != tableInfoDetailBase && tableInfoHasBaseMetadata(baseHint) &&
			(ctx.tableCache == nil || attemptGen == baseHintGen) {
			ti, err := CollectTableStatsByTableMetaWithHistogramConfig(
				ctx.Context, ctx.db, baseHint, ctx.Version, SamplingMethodRandom, nil,
			)
			if err == nil && ti != nil {
				reusedBase = true
				reusedBaseVersion = baseHint.baseVersion
				return ti, nil
			}
			if ctxErr := contextFailure(ctx.Context, err); ctxErr != nil {
				return nil, ctxErr
			}
			if err != nil && !shouldRetryColdStatsUpgrade(ctx.Context, err) {
				return nil, err
			}
		}

		if detail == tableInfoDetailBase {
			return collectTableInfoWithoutStats(ctx.Context, ctx.db, schemaName, tableName, &ctx.Version)
		}
		return CollectTableInfoWithVersion(ctx.Context, ctx.db, schemaName, tableName, ctx.Version)
	}

	var (
		ti           *TableInfo
		effectiveGen = startGen
		err          error
	)
	if ctx.tableCache != nil {
		ti, effectiveGen, err = ctx.tableCache.loadTableInfo(ctx.Context, key, tableLoadOptions{
			detail:        detail,
			borrowSamples: borrowSamples,
			startGen:      startGen,
			hasStartGen:   true,
			baseUpgrade: func() tableBaseUpgradePolicy {
				return tableBaseUpgradePolicy{
					preserveBaseExpiry:  reusedBase,
					expectedBaseVersion: reusedBaseVersion,
					enforceBaseVersion:  reusedBase,
				}
			},
			loader: loader,
		})
	} else {
		ti, err = loader(startGen)
	}
	if err != nil {
		return nil, false, err
	}

	borrowed := ctx.tableCache != nil && borrowSamples && detail == tableInfoDetailSamples && ti != nil && ti.sampleRevision > 0 && ti.hasSampledDetail()
	if !borrowed {
		ctx.setLocalTableInfoWithGeneration(key, ti, time.Now(), effectiveGen, ctx.tableCache != nil)
	}
	return ti, borrowed, nil
}

func tableInfoSatisfiesDetail(info *TableInfo, detail tableInfoDetail) bool {
	if info == nil {
		return false
	}

	switch detail {
	case tableInfoDetailBase:
		return tableInfoHasBaseMetadata(info)
	case tableInfoDetailStats:
		return info.Meta != nil && info.Stats != nil
	case tableInfoDetailSamples:
		return info.Meta != nil && info.hasSampledDetail()
	default:
		return false
	}
}

func tableInfoHasBaseMetadata(info *TableInfo) bool {
	return info != nil && info.Meta != nil && len(info.Columns) > 0
}

// shouldRetryColdStatsUpgrade reports whether a failed base-metadata upgrade
// indicates stale or incomplete cached metadata (rather than a permission,
// timeout, connectivity, or sampling error) where refetching full metadata via
// CollectTableInfoWithVersion can legitimately recover.
func shouldRetryColdStatsUpgrade(ctx context.Context, err error) bool {
	if err == nil || contextFailure(ctx, err) != nil {
		return false
	}
	if errors.Is(err, errNoSamplingIndex) {
		return true
	}
	var driverErr *mysqldriver.MySQLError
	if errors.As(err, &driverErr) {
		// ER_BAD_FIELD_ERROR (1054): cached base metadata referenced a column
		// that was dropped or renamed before sampling ran.
		return driverErr.Number == 1054
	}
	return false
}

func (ctx *DBContext) GetCtx() context.Context {
	return ctx.Context
}

func (ctx *DBContext) GetDB() *gorm.DB {
	return ctx.db
}

func (ctx *DBContext) ValidDB() bool {
	return ctx.db != nil
}

func (ctx *DBContext) SetContextKV(key string, value any) {
	if ctx == nil {
		return
	}
	ctx.kvCache.Store(key, value)
}

func (ctx *DBContext) GetContextValue(key string) any {
	if ctx == nil {
		return nil
	}
	v, _ := ctx.kvCache.Load(key)
	return v
}

func (ctx *DBContext) GetContextValueString(key string) string {
	v := ctx.GetContextValue(key)
	if str, ok := v.(string); ok {
		return str
	}
	return ""
}

func (ac *DBContext) GetLanguage() string {
	return ac.Language
}

func (ac *DBContext) SetLanguage(language string) *DBContext {
	if language == "" {
		language = "en"
	}
	ac.Language = language
	return ac
}

func (ac *DBContext) SetLocaleCatalog(catalog *sqli18n.Catalog) *DBContext {
	ac.catalog = catalog
	return ac
}

func (ac *DBContext) GetLocaleCatalog() *sqli18n.Catalog {
	if ac == nil || ac.catalog == nil {
		return sqli18n.DefaultCatalog()
	}
	return ac.catalog
}

func (ac *DBContext) Localize(msg *i18n.Message, args map[string]any) string {
	return sqli18n.LocalizeWithCatalog(ac.GetLocaleCatalog(), ac.GetLanguage(), msg, args)
}

func (ac *DBContext) SetCharset(charset string) *DBContext {
	ac.Charset = charset
	return ac
}

func (ac *DBContext) SetCollation(collation string) *DBContext {
	ac.Collation = collation
	return ac
}

const (
	SysVarMaxConnections       = "max_connections"
	sysVarLowerCaseTableNames  = "lower_case_table_names"
	SysVarInnonDBStatsPersist  = "innodb_stats_persistent"
	SysVarSortBufferSize       = "sort_buffer_size"
	SysVarInnoDBBufferPoolSize = "innodb_buffer_pool_size"
)

// LowerCaseTableNamesMode returns the server's lower_case_table_names mode.
func (ac *DBContext) LowerCaseTableNamesMode() (relation.CaseMode, error) {
	return GetLowerCaseTableNamesMode(ac.Context, ac.db)
}

func (ac *DBContext) LowerCaseTableName() bool {
	mode, err := ac.LowerCaseTableNamesMode()
	if err != nil {
		slog.Error("get system variable failed", "err", err)
		return false
	}
	return mode != relation.CaseSensitive
}

func (ac *DBContext) GetSystemVariable(key string) (string, error) {
	return GetSystemVariable(ac.Context, ac.db, key)
}
