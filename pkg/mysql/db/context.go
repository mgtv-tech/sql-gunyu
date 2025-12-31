package db

import (
	"context"
	"log/slog"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	"gorm.io/gorm"
)

type DBContext struct {
	Context   context.Context
	Language  string
	Schema    string
	Charset   string
	Collation string

	db *gorm.DB

	//schemaCache map[string]*schemaDefInfo
	sysVarCache *collections.Map[string, string]
	kvCache     *collections.Map[string, any]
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

func (ac *DBContext) SetCharset(charset string) *DBContext {
	ac.Charset = charset
	return ac
}

func (ac *DBContext) SetCollation(collation string) *DBContext {
	ac.Collation = collation
	return ac
}

const (
	SysVarMaxConnections      = "max_connections"
	sysVarLowerCaseTableNames = "lower_case_table_names"
	SysVarInnonDBStatsPersist = "innodb_stats_persistent"
)

func (ac *DBContext) LowerCaseTableName() bool {
	lowerCaseTableNames, err := GetSystemVariable(ac.Context, ac.db, sysVarLowerCaseTableNames)
	if err != nil {
		slog.Error("get system variable failed", "err", err)
		lowerCaseTableNames = "0"
	}
	return lowerCaseTableNames != "0"
}
