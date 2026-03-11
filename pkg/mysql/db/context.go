package db

import (
	"context"
	"log/slog"
	"time"

	"github.com/nicksnyder/go-i18n/v2/i18n"
	"gorm.io/gorm"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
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

	schemaCache *collections.Map[string, *schemaCachedInfo]
	sysVarCache *collections.Map[string, string]
	kvCache     *collections.Map[string, any]
	tableCache  *TableInfoLayeredCache
	Version     util.MySQLVersion
}

func NewDBContext(ctx context.Context, db *gorm.DB) *DBContext {
	return NewDBContextWithTableCache(ctx, db, nil)
}

func NewDBContextWithTableCache(ctx context.Context, db *gorm.DB, tableCache *TableInfoLayeredCache) *DBContext {
	return &DBContext{
		Context:     ctx,
		db:          db,
		schemaCache: collections.NewMap[string, *schemaCachedInfo](),
		sysVarCache: collections.NewMap[string, string](),
		kvCache:     collections.NewMap[string, any](),
		tableCache:  tableCache,
		Version:     *GetMySQLVersion(ctx, db),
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

func (ctx *DBContext) GetTableMeta(schemaName, tableName string) (*TableMeta, error) {
	scm := ctx.schemaCache.Get(schemaName)
	if scm != nil {
		info := scm.tables.Get(tableName)
		if info != nil {
			if info.updated.Add(time.Hour).After(time.Now()) {
				return info.info.Meta, nil
			}
		}
	}
	if scm == nil {
		schemeMeta, err := GetSchemaMeta(ctx.Context, ctx.db, schemaName)
		if err != nil {
			return nil, err
		}
		scm = &schemaCachedInfo{
			meta:   schemeMeta,
			tables: collections.NewMap[string, *tableCachedInfo](),
		}
		ctx.schemaCache.Set(schemaName, scm)
	}

	meta, err := GetTableMeta(ctx.Context, ctx.db, schemaName, tableName)
	if err != nil {
		return nil, err
	}

	scm.tables.Set(tableName, &tableCachedInfo{
		info: &TableInfo{
			Meta: meta,
		},
		updated: time.Now(),
	})

	return meta, nil
}

func (ctx *DBContext) GetTableInfo(schemaName, tableName string) (*TableInfo, error) {
	scm := ctx.schemaCache.Get(schemaName)
	if scm != nil {
		info := scm.tables.Get(tableName)
		if info != nil {
			if info.updated.Add(time.Hour).After(time.Now()) && info.info.Stats != nil {
				if ctx.tableCache != nil && info.info.Stats != nil && len(info.info.Stats.PageSamples) == 0 {
					// Local cache can be warm from base layer only. Try to upgrade with sample layer.
					if cached, ok := ctx.tableCache.GetTableInfo(schemaName, tableName); ok && cached != nil {
						info.info = cached
						info.updated = time.Now()
					}
				}
				return info.info, nil
			}
		}
	}

	if scm == nil {
		schemeMeta, err := GetSchemaMeta(ctx.Context, ctx.db, schemaName)
		if err != nil {
			return nil, err
		}
		scm = &schemaCachedInfo{
			meta:   schemeMeta,
			tables: collections.NewMap[string, *tableCachedInfo](),
		}
		ctx.schemaCache.Set(schemaName, scm)
	}

	// Prefer process-level shared layered cache before sampling from DB.
	if ctx.tableCache != nil {
		if cached, ok := ctx.tableCache.GetTableInfo(schemaName, tableName); ok && cached != nil {
			scm.tables.Set(tableName, &tableCachedInfo{
				info:    cached,
				updated: time.Now(),
			})
			return cached, nil
		}
	}

	// fetch schema
	ti, err := CollectTableInfoWithVersion(ctx.Context, ctx.db, schemaName, tableName, ctx.Version)
	if err != nil {
		return nil, err
	}

	if ctx.tableCache != nil {
		ctx.tableCache.SetTableInfo(schemaName, tableName, ti)
	}

	scm.tables.Set(tableName, &tableCachedInfo{
		info:    ti,
		updated: time.Now(),
	})
	return ti, nil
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

func (ac *DBContext) LowerCaseTableName() bool {
	lowerCaseTableNames, err := GetSystemVariable(ac.Context, ac.db, sysVarLowerCaseTableNames)
	if err != nil {
		slog.Error("get system variable failed", "err", err)
		lowerCaseTableNames = "0"
	}
	return lowerCaseTableNames != "0"
}

func (ac *DBContext) GetSystemVariable(key string) (string, error) {
	return GetSystemVariable(ac.Context, ac.db, key)
}
