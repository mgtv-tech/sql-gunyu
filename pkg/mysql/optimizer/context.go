package optimizer

import (
	"strings"

	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	"github.com/nicksnyder/go-i18n/v2/i18n"
)

// AnalyzeContext 分析上下文，包含诊断所需的所有信息
// 静态分析时 VTable/ExplainJSON/CurrentCost/DBCtx 为 nil
// 动态分析时所有字段都有值
type AnalyzeContext struct {
	SQL      string           // 原始 SQL（始终有值）
	Stmt     parser.StmtNode  // 解析后的 AST（始终有值）
	Language string           // 语言 (en/zh)
	Schema   string           // 数据库名
	Catalog  *sqli18n.Catalog // 文案目录

	// 以下字段仅动态分析时有值
	VTable       *explain.VirtualTable    // 虚拟表树
	ExplainJSON  *explain.ExplainResult   // JSON EXPLAIN 结果
	TableInfos   map[string]*db.TableInfo // 表信息 (lowercase table name -> info)
	AllPhyTables []*explain.VirtualTable  // 所有物理表
	CurrentCost  *cost.QueryCost          // 当前代价估算
	DBCtx        *db.DBContext            // 数据库上下文
	CTE          *CTESemantics            // CTE 归一化语义缓存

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

// ResolveCTEColumnToPhysical 解析 CTE 列引用到底层物理表及列名
func (ctx *AnalyzeContext) ResolveCTEColumnToPhysical(tableNameL, colNameL string) (*db.TableInfo, string) {
	if ctx == nil || tableNameL == "" || colNameL == "" {
		return nil, ""
	}

	if ctx.CTE != nil {
		if entry := ctx.CTE.findByName(tableNameL); entry != nil {
			if binding, ok := entry.OutputBind[colNameL]; ok && binding.Exact {
				if ti := ctx.GetTableInfo(binding.TableL); ti != nil {
					return ti, binding.ColumnL
				}
			}
		}
	}

	return nil, ""
}

// ResolveTableColumnToPhysical 解析 table.col 到底层物理表列
// table 可以是物理表名、CTE 名或 CTE 别名。
func (ctx *AnalyzeContext) ResolveTableColumnToPhysical(tableNameL, colNameL string) (*db.TableInfo, string) {
	if tableNameL == "" || colNameL == "" {
		return nil, ""
	}
	if ti := ctx.GetTableInfo(tableNameL); ti != nil {
		return ti, colNameL
	}
	return ctx.ResolveCTEColumnToPhysical(tableNameL, colNameL)
}

// GetCTEExecutionModeForRef 返回 CTE 引用节点的执行模式
func (ctx *AnalyzeContext) GetCTEExecutionModeForRef(ref *explain.VirtualTable) CTEExecutionMode {
	if ref == nil || !ref.IsCTERef() {
		return CTEExecUnknown
	}
	if ctx.CTE != nil {
		if entry := ctx.CTE.entryForRef(ref); entry != nil {
			return entry.ExecMode
		}
	}
	if ref.CTERef != nil && ref.CTERef.IsRecursiveCTE {
		return CTEExecRecursiveMaterialized
	}
	return CTEExecUnknown
}

// findCTEDef 在 VTable 树中查找指定名称的 CTE 定义
// 支持两种匹配方式：
// 1. 按 CTE 定义名匹配（如 "usertoporders"）
// 2. 按 CTE 引用别名匹配（如 "uto" → 找到别名为 uto 的 VTableCTERef，返回其 CTERef 指向的定义）
func (ctx *AnalyzeContext) findCTEDef(cteNameL string) *explain.VirtualTable {
	if ctx.VTable == nil {
		return nil
	}
	// 1. 按 CTE 定义名直接匹配
	for _, cteDef := range ctx.VTable.CTEDefs {
		if strings.EqualFold(cteDef.GetRealNameL(), cteNameL) ||
			strings.EqualFold(cteDef.GetNameL(), cteNameL) {
			return cteDef
		}
	}
	// 2. 按 CTE 引用别名匹配：遍历 VTable 树找到别名匹配的 VTableCTERef
	var found *explain.VirtualTable
	ctx.VTable.Walk(func(vt *explain.VirtualTable) bool {
		if found != nil {
			return false
		}
		if vt.IsCTERef() && strings.EqualFold(vt.GetNameL(), cteNameL) && vt.CTERef != nil {
			found = vt.CTERef
			return false
		}
		return true
	})
	return found
}

// AdvisorContext 建议上下文
type AdvisorContext struct {
	*AnalyzeContext
	Issues []*Issue // 已诊断出的问题
}

func (ctx *AnalyzeContext) Localize(msg *i18n.Message, args map[string]any) string {
	return sqli18n.LocalizeWithCatalog(ctx.Catalog, ctx.Language, msg, args)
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
