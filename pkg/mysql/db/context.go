package db

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/nicksnyder/go-i18n/v2/i18n"
	"gorm.io/gorm"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
	"git.imgo.tv/ft/sql-gunyu/pkg/util"
)

type DBContext struct {
	Context   context.Context
	Language  string
	Schema    string
	Charset   string
	Collation string

	catalog *sqli18n.Catalog
	db      *gorm.DB

	schemaCache      *collections.Map[string, *schemaCachedInfo]
	sysVarCache      *collections.Map[string, string]
	kvCache          *collections.Map[string, any]
	tableCache       *TableInfoLayeredCache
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
		sysVarCache:      collections.NewMap[string, string](),
		kvCache:          collections.NewMap[string, any](),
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
	if ctx.tableCache != nil {
		ctx.tableCache.InvalidateRelation(key)
	}
}

type schemaCachedInfo struct {
	meta   *SchemaMeta
	tables *collections.Map[string, *tableCachedInfo]
}

type tableCachedInfo struct {
	info    *TableInfo
	updated time.Time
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
	scm := ctx.schemaCache.Get(key.Database)
	if scm != nil {
		info := scm.tables.Get(key.Table)
		if info != nil && info.info != nil && info.updated.Add(time.Hour).After(time.Now()) {
			return info.info.Meta, nil
		}
	}
	if scm == nil {
		schemaMeta, err := GetSchemaMeta(ctx.Context, ctx.db, schemaName)
		if err != nil {
			return nil, err
		}
		scm = &schemaCachedInfo{
			meta:   schemaMeta,
			tables: collections.NewMap[string, *tableCachedInfo](),
		}
		ctx.schemaCache.Set(key.Database, scm)
	}

	meta, err := getTableMeta(ctx.Context, ctx.db, schemaName, tableName, &ctx.Version)
	if err != nil {
		return nil, err
	}

	scm.tables.Set(key.Table, &tableCachedInfo{
		info: &TableInfo{
			Meta: meta,
		},
		updated: time.Now(),
	})

	return meta, nil
}

// GetTableInfo returns table metadata plus column/index statistics.
// Use this for callers that need stats but do not require raw sampled pages.
func (ctx *DBContext) GetTableInfo(schemaName, tableName string) (*TableInfo, error) {
	return ctx.getTableInfo(schemaName, tableName, tableInfoDetailStats)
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
	key := ctx.RelationKey(schemaName, tableName)
	scm := ctx.schemaCache.Get(key.Database)
	var baseHint *TableInfo
	if scm != nil {
		info := scm.tables.Get(key.Table)
		if info != nil && info.updated.Add(time.Hour).After(time.Now()) && info.info != nil {
			if tableInfoSatisfiesDetail(info.info, detail) {
				if ctx.tableCache != nil && info.info.Stats != nil && len(info.info.Stats.PageSamples) == 0 {
					if cached, ok := ctx.tableCache.GetTableInfoByKey(key); ok && cached != nil &&
						cached.Stats != nil && len(cached.Stats.PageSamples) > 0 {
						info.info = cached
						info.updated = time.Now()
						return cached, nil
					}
				}
				return info.info, nil
			}

			baseHint = info.info
			if ctx.tableCache != nil {
				if cached, ok := ctx.tableCache.GetTableInfoByKey(key); ok && cached != nil {
					info.info = cached
					info.updated = time.Now()
					if tableInfoSatisfiesDetail(cached, detail) {
						return cached, nil
					}
					baseHint = cached
				}
			}
		}
	}

	if ctx.tableCache != nil {
		if cached, ok := ctx.tableCache.GetTableInfoByKey(key); ok && cached != nil {
			if tableInfoSatisfiesDetail(cached, detail) {
				if scm != nil {
					scm.tables.Set(key.Table, &tableCachedInfo{info: cached, updated: time.Now()})
				}
				return cached, nil
			}
			baseHint = cached
			if scm != nil {
				scm.tables.Set(key.Table, &tableCachedInfo{info: baseHint, updated: time.Now()})
			}
		}
	}

	if scm == nil {
		schemaMeta, err := GetSchemaMeta(ctx.Context, ctx.db, schemaName)
		if err != nil {
			return nil, err
		}
		scm = &schemaCachedInfo{
			meta:   schemaMeta,
			tables: collections.NewMap[string, *tableCachedInfo](),
		}
		ctx.schemaCache.Set(key.Database, scm)
	}

	if baseHint != nil {
		scm.tables.Set(key.Table, &tableCachedInfo{info: baseHint, updated: time.Now()})
	}

	loader := func() (*TableInfo, error) {
		if detail != tableInfoDetailBase && tableInfoHasBaseMetadata(baseHint) {
			ti, err := CollectTableStatsByTableMetaWithHistogramConfig(
				ctx.Context, ctx.db, baseHint, ctx.Version, SamplingMethodRandom, nil,
			)
			if err == nil && ti != nil {
				return ti, nil
			}
		}

		if detail == tableInfoDetailBase {
			return collectTableInfoWithoutStats(ctx.Context, ctx.db, schemaName, tableName, &ctx.Version)
		}
		return CollectTableInfoWithVersion(ctx.Context, ctx.db, schemaName, tableName, ctx.Version)
	}

	var (
		ti  *TableInfo
		err error
	)
	if ctx.tableCache != nil {
		ti, err = ctx.tableCache.loadTableInfo(ctx.Context, key, detail, loader)
	} else {
		ti, err = loader()
	}
	if err != nil {
		return nil, err
	}

	scm.tables.Set(key.Table, &tableCachedInfo{
		info:    ti,
		updated: time.Now(),
	})
	return ti, nil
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
		return info.Meta != nil && info.Stats != nil && len(info.Stats.PageSamples) > 0
	default:
		return false
	}
}

func tableInfoHasBaseMetadata(info *TableInfo) bool {
	return info != nil && info.Meta != nil && len(info.Columns) > 0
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
	ctx.kvCache.Set(key, value)
}

func (ctx *DBContext) GetContextValue(key string) any {
	v := ctx.kvCache.Get(key)
	return v
}

func (ctx *DBContext) GetContextValueString(key string) string {
	v := ctx.kvCache.Get(key)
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
