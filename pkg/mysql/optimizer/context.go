package optimizer

import (
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

// AnalyzeContext 分析上下文，包含诊断所需的所有信息
// 静态分析时 VTable/ExplainJSON/CurrentCost/DBCtx 为 nil
// 动态分析时所有字段都有值
type AnalyzeContext struct {
	SQL      string          // 原始 SQL（始终有值）
	Stmt     parser.StmtNode // 解析后的 AST（始终有值）
	Language string          // 语言 (en/zh)
	Schema   string          // 数据库名

	// 以下字段仅动态分析时有值
	VTable      *explain.VirtualTable    // 虚拟表树
	ExplainJSON *explain.ExplainResult   // JSON EXPLAIN 结果
	TableInfos  map[string]*db.TableInfo // 表信息 (lowercase table name -> info)
	CurrentCost *cost.QueryCost          // 当前代价估算
	DBCtx       *db.DBContext            // 数据库上下文

	// 配置
	Config *OptimizeConfig
}

// IsEnabled 检查指定检查项是否启用
// 支持层级检查：如果 "sql_style" 被禁用，则 "sql_style.select_star" 也被禁用
func (ctx *AnalyzeContext) IsEnabled(name string) bool {
	if ctx.Config == nil || len(ctx.Config.DisabledRules) == 0 {
		return true
	}
	// 精确匹配
	if ctx.Config.DisabledRules[name] {
		return false
	}

	return true
}

// HasExplain 是否有 EXPLAIN 数据（判断是否为动态分析模式）
func (ctx *AnalyzeContext) HasExplain() bool {
	return ctx.VTable != nil && ctx.ExplainJSON != nil
}

// HasDB 是否有数据库连接
func (ctx *AnalyzeContext) HasDB() bool {
	return ctx.DBCtx != nil
}

// GetTableInfo 获取表信息
func (ctx *AnalyzeContext) GetTableInfo(tableNameL string) *db.TableInfo {
	if ctx.TableInfos == nil {
		return nil
	}
	return ctx.TableInfos[tableNameL]
}

// AdvisorContext 建议上下文
type AdvisorContext struct {
	*AnalyzeContext
	Issues []*Issue // 已诊断出的问题
}

// dbTableInfoProvider 实现 parser.TableInfoProvider 接口
// 用于 VirtualTableBuilder 构建时获取表列信息
type dbTableInfoProvider struct {
	dbCtx      *db.DBContext
	schema     string
	tableInfos map[string]*db.TableInfo // 缓存获取到的表信息
}

func newDBTableInfoProvider(dbCtx *db.DBContext, schema string) *dbTableInfoProvider {
	return &dbTableInfoProvider{
		dbCtx:      dbCtx,
		schema:     schema,
		tableInfos: make(map[string]*db.TableInfo),
	}
}

// GetTableColumns 实现 parser.TableInfoProvider
func (p *dbTableInfoProvider) GetTableColumns(schema, tableName string) []string {
	s := schema
	if s == "" {
		s = p.schema
	}

	key := strings.ToLower(tableName)
	if info, ok := p.tableInfos[key]; ok {
		return tableInfoToColumns(info)
	}

	info, err := p.dbCtx.GetTableInfo(s, tableName)
	if err != nil || info == nil {
		return nil
	}
	p.tableInfos[key] = info
	return tableInfoToColumns(info)
}

// GetPrimaryKeyColumns 实现 parser.TableInfoProvider
func (p *dbTableInfoProvider) GetPrimaryKeyColumns(schema, tableName string) []string {
	s := schema
	if s == "" {
		s = p.schema
	}

	key := strings.ToLower(tableName)
	if info, ok := p.tableInfos[key]; ok {
		return info.GetPrimaryKeyColumns(s, tableName)
	}

	info, err := p.dbCtx.GetTableInfo(s, tableName)
	if err != nil || info == nil {
		return nil
	}
	p.tableInfos[key] = info
	return info.GetPrimaryKeyColumns(s, tableName)
}

// getTableInfos 返回已缓存的表信息
func (p *dbTableInfoProvider) getTableInfos() map[string]*db.TableInfo {
	return p.tableInfos
}

func tableInfoToColumns(info *db.TableInfo) []string {
	if info == nil || info.Meta == nil {
		return nil
	}
	cols := make([]string, 0, len(info.Meta.Columns))
	for _, c := range info.Meta.Columns {
		cols = append(cols, c.Name)
	}
	return cols
}

// costSnapshotFromQueryCost 从 QueryCost 构建 CostSnapshot
func costSnapshotFromQueryCost(qc *cost.QueryCost) *CostSnapshot {
	if qc == nil {
		return nil
	}
	return &CostSnapshot{
		TotalCost:    qc.TotalCost,
		IOCost:       qc.IOCost,
		CPUCost:      qc.CPUCost,
		Rows:         qc.EstimatedRows,
		Filtered:     qc.Filtered,
		AccessMethod: string(qc.AccessMethod),
		IndexUsed:    qc.IndexUsed,
		NeedsSorting: qc.NeedsSorting,
		SortCost:     qc.SortCost,
	}
}
