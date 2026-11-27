package optimizer

import (
	"strings"
	"sync"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/nicksnyder/go-i18n/v2/i18n"
)

// AnalyzeContext 分析上下文，包含诊断所需的所有信息
// 静态分析时 VTable/ExplainJSON/NativeCost/DBCtx 为 nil
// 动态分析时所有字段都有值
type AnalyzeContext struct {
	SQL      string           // 原始 SQL（始终有值）
	Stmt     parser.StmtNode  // 解析后的 AST（始终有值）
	Language string           // 语言 (en/zh)
	Schema   string           // 数据库名
	Catalog  *sqli18n.Catalog // 文案目录

	// 以下字段仅动态分析时有值
	VTable       *explain.VirtualTable   // 虚拟表树
	AllPhyTables []*explain.VirtualTable // 所有物理表
	NativeCost   *cost.QueryCost         // MySQL EXPLAIN 原生代价摘要
	DBCtx        *db.DBContext           // 数据库上下文
	CTE          *CTESemantics           // CTE 归一化语义缓存
	Status       AnalysisStatus          // 分析完整性
	Warnings     []Diagnostic            // 非致命诊断
	Unsupported  []Diagnostic            // 不可评估能力
	// CandidateReasons records terminal candidate-generation decisions so a
	// no-candidate result can explain where opportunities were filtered.
	CandidateReasons []CandidateReason
	// CandidateFunnel records rule-layer candidate counts before the global
	// what-if collector sees executable suggestions.
	CandidateFunnel CandidateCounts

	// 配置
	RulePolicy           *RulePolicy
	OptimizationConfig   *OptimizationConfig
	DiagnosticPolicy     analysis.DiagnosticPolicy
	EnabledRules         map[string]bool
	completedChecks      map[string]bool
	executedChecks       map[string]bool
	checkRequirements    map[string]AnalyzerRequires
	offlineChecks        bool
	unprobedServer       bool
	serverMajor          int
	checkServerSemantics map[string]bool
	// 懒加载控制
	ExplainJSON *explain.ExplainResult
	TableInfos  map[relation.Key]*db.TableInfo

	fetchExplainOnce sync.Once
	fetchExplainErr  error
	fetchExplainFn   func() (*explain.ExplainResult, error)

	fetchTableOnce sync.Once
	fetchTableErr  error
	fetchTableFn   func() (map[relation.Key]*db.TableInfo, error)

	// Candidate evidence uses this base-only loader when dynamic rules did not
	// request statistics or samples.
	fetchBaseTableInfoFn func(schemaName, tableName string) (*db.TableInfo, error)
}

func (ctx *AnalyzeContext) rulePolicy() *RulePolicy {
	if ctx != nil && ctx.RulePolicy != nil {
		return ctx.RulePolicy
	}
	return DefaultRulePolicy()
}

// IsEnabled 检查指定检查项是否启用
// 支持层级检查：如果 "sql_style" 被禁用，则 "sql_style.select_star" 也被禁用
func (ctx *AnalyzeContext) IsEnabled(name string) bool {
	if ctx.unprobedServer && ctx.checkServerSemantics[name] {
		return false
	}
	if ctx.offlineChecks && ctx.checkRequirements[name] & ^RequiresAST != 0 {
		return false
	}
	if ctx.completedChecks[name] {
		return false
	}
	parent := name
	if i := strings.IndexByte(name, '.'); i >= 0 {
		parent = name[:i]
	}
	if policy := ctx.rulePolicy(); policy != nil {
		if policy.DisabledRules[name] || (parent != name && policy.DisabledRules[parent]) {
			return false
		}
	}
	if ctx.EnabledRules == nil {
		return true
	}
	if ctx.EnabledRules[name] || ctx.EnabledRules[parent] {
		return true
	}
	if name == parent {
		for n := range ctx.EnabledRules {
			if strings.HasPrefix(n, parent+".") {
				return true
			}
		}
	}
	return false
}

// EnsureTableInfos 按需获取带有 Samples 的 TableInfo
func (ctx *AnalyzeContext) EnsureTableInfos() map[relation.Key]*db.TableInfo {
	if ctx.TableInfos != nil {
		return ctx.TableInfos
	}
	if ctx.DBCtx != nil && ctx.DBCtx.Context != nil && ctx.DBCtx.Context.Err() != nil {
		ctx.fetchTableErr = ctx.DBCtx.Context.Err()
		return nil
	}
	if ctx.fetchTableFn != nil {
		ctx.fetchTableOnce.Do(func() {
			ctx.TableInfos, ctx.fetchTableErr = ctx.fetchTableFn()
		})
	}
	return ctx.TableInfos
}

// EnsureExplainJSON 按需获取 EXPLAIN
func (ctx *AnalyzeContext) EnsureExplainJSON() *explain.ExplainResult {
	if ctx.ExplainJSON != nil {
		return ctx.ExplainJSON
	}
	if ctx.DBCtx != nil && ctx.DBCtx.Context != nil && ctx.DBCtx.Context.Err() != nil {
		ctx.fetchExplainErr = ctx.DBCtx.Context.Err()
		return nil
	}
	if ctx.fetchExplainFn != nil {
		ctx.fetchExplainOnce.Do(func() {
			ctx.ExplainJSON, ctx.fetchExplainErr = ctx.fetchExplainFn()
		})
	}
	return ctx.ExplainJSON
}

// PeekExplainJSON 返回可能已加载的 EXPLAIN 结果，但不主动触发获取
func (ctx *AnalyzeContext) PeekExplainJSON() *explain.ExplainResult {
	return ctx.ExplainJSON
}

// PeekTableInfos 返回可能已加载的物理表统计信息，但不主动触发获取
func (ctx *AnalyzeContext) PeekTableInfos() map[relation.Key]*db.TableInfo {
	return ctx.TableInfos
}

func (ctx *AnalyzeContext) loadBaseTableInfo(database, table string) *db.TableInfo {
	if ctx == nil || ctx.fetchBaseTableInfoFn == nil {
		return nil
	}
	info, err := ctx.fetchBaseTableInfoFn(database, table)
	if err != nil {
		return nil
	}
	return info
}

// HasExplain 是否有 EXPLAIN 数据
func (ctx *AnalyzeContext) HasExplain() bool {
	return ctx.VTable != nil && ctx.EnsureExplainJSON() != nil
}

// HasDB 是否有数据库连接
func (ctx *AnalyzeContext) HasDB() bool {
	return ctx.DBCtx != nil
}

// TableInfo returns metadata for one fully bound physical relation.
func (ctx *AnalyzeContext) TableInfo(key relation.Key) *db.TableInfo {
	if ctx == nil || key.Empty() {
		return nil
	}
	tableInfos := ctx.EnsureTableInfos()
	if tableInfos == nil {
		return nil
	}
	return tableInfos[key]
}

// TableInfoOf returns metadata for a bound physical VirtualTable.
func (ctx *AnalyzeContext) TableInfoOf(table *explain.VirtualTable) *db.TableInfo {
	return ctx.TableInfo(relationKeyOf(table))
}

func relationKeyOf(table *explain.VirtualTable) relation.Key {
	if table == nil || !table.IsPhysical() {
		return relation.Key{}
	}
	if key := table.RelationKey(); !key.Empty() {
		return key
	}
	return relation.Key{Database: table.GetSchemaL(), Table: table.GetRealNameL()}
}

// relationKeyForName resolves a database/table-or-alias reference only when it
// identifies exactly one bound physical relation in this request.
func (ctx *AnalyzeContext) relationKeyForName(database, name string) (relation.Key, bool) {
	if ctx == nil || strings.TrimSpace(name) == "" {
		return relation.Key{}, false
	}
	database = strings.TrimSpace(database)
	name = strings.TrimSpace(name)
	var resolved relation.Key
	for _, table := range ctx.physicalTables() {
		key := relationKeyOf(table)
		if key.Empty() {
			continue
		}
		equal := strings.EqualFold
		if table.Canonicalizer().Mode() == relation.CaseSensitive {
			equal = func(left, right string) bool { return left == right }
		}
		identity := table.RelationIdentity()
		if database != "" && !equal(key.Database, database) && !equal(identity.DisplayDatabase, database) {
			continue
		}
		matches := false
		for _, candidate := range []string{key.Table, identity.DisplayTable, table.GetRealNameO(), table.GetNameO(), table.Alias.O} {
			if candidate != "" && equal(candidate, name) {
				matches = true
				break
			}
		}
		if !matches {
			continue
		}
		if !resolved.Empty() && resolved != key {
			return relation.Key{}, false
		}
		resolved = key
	}
	if !resolved.Empty() {
		return resolved, true
	}

	// Some rule-level callers provide an already bound metadata map without a
	// VirtualTable tree. Resolve that representation only when the structured
	// relation key is unique; duplicate bare names across databases stay unresolved.
	var metadataResolved relation.Key
	tableInfos := ctx.EnsureTableInfos()
	for key := range tableInfos {
		if database != "" && !strings.EqualFold(key.Database, database) {
			continue
		}
		if !strings.EqualFold(key.Table, name) {
			continue
		}
		if !metadataResolved.Empty() && metadataResolved != key {
			return relation.Key{}, false
		}
		metadataResolved = key
	}
	return metadataResolved, !metadataResolved.Empty()
}

func (ctx *AnalyzeContext) relationKeyForTableInfo(info *db.TableInfo) (relation.Key, bool) {
	if ctx == nil || info == nil {
		return relation.Key{}, false
	}
	var resolved relation.Key
	tableInfos := ctx.EnsureTableInfos()
	for key, candidate := range tableInfos {
		if candidate != info {
			continue
		}
		if !resolved.Empty() && resolved != key {
			return relation.Key{}, false
		}
		resolved = key
	}
	return resolved, !resolved.Empty()
}

func (ctx *AnalyzeContext) relationIdentity(key relation.Key) relation.Identity {
	identity := relation.Identity{Key: key, DisplayDatabase: key.Database, DisplayTable: key.Table}
	if ctx == nil || key.Empty() {
		return identity
	}
	for _, table := range ctx.physicalTables() {
		if relationKeyOf(table) != key {
			continue
		}
		if bound := table.RelationIdentity(); bound.Key == key {
			return bound
		}
		if table.Schema.O != "" {
			identity.DisplayDatabase = table.Schema.O
		}
		if table.GetRealNameO() != "" {
			identity.DisplayTable = table.GetRealNameO()
		}
		break
	}
	return identity
}

func (ctx *AnalyzeContext) physicalTables() []*explain.VirtualTable {
	if ctx == nil {
		return nil
	}
	if len(ctx.AllPhyTables) > 0 {
		return ctx.AllPhyTables
	}
	if ctx.VTable != nil {
		return ctx.VTable.AllPhysicalTables()
	}
	return nil
}

// ResolveCTEColumnToPhysical 解析 CTE 列引用到底层物理表及列名
func (ctx *AnalyzeContext) ResolveCTEColumnToPhysical(tableNameL, colNameL string) (*db.TableInfo, string) {
	if ctx == nil || tableNameL == "" || colNameL == "" {
		return nil, ""
	}

	if ctx.CTE != nil {
		if entry := ctx.CTE.findByName(tableNameL); entry != nil {
			if binding, ok := entry.OutputBind[colNameL]; ok && binding.Exact {
				key := binding.Relation
				if key.Empty() {
					key, _ = ctx.relationKeyForName("", binding.TableL)
				}
				if ti := ctx.TableInfo(key); ti != nil {
					return ti, binding.ColumnL
				}
			}
		}
	}

	if cteDef := ctx.findCTEDef(tableNameL); cteDef != nil {
		for _, field := range cteDef.SelectFields.All() {
			if field == nil || field.Column == nil || !strings.EqualFold(field.Alias(), colNameL) {
				continue
			}
			bindingTableL := field.Table()
			bindingColL := field.Name()
			if bindingTableL == "" || bindingColL == "" {
				continue
			}
			if key, ok := ctx.relationKeyForName(field.Column.GetSchemaNameL(), bindingTableL); ok {
				if ti := ctx.TableInfo(key); ti != nil {
					return ti, bindingColL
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
	if key, ok := ctx.relationKeyForName("", tableNameL); ok {
		if ti := ctx.TableInfo(key); ti != nil {
			return ti, colNameL
		}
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
	dbCtx  *db.DBContext
	schema string
}

func newDBTableInfoProvider(dbCtx *db.DBContext, schema string) *dbTableInfoProvider {
	return &dbTableInfoProvider{
		dbCtx:  dbCtx,
		schema: schema,
	}
}

// GetTableColumns 实现 parser.TableInfoProvider
func (p *dbTableInfoProvider) GetTableColumns(schema, tableName string) []string {
	info := p.getBaseTableInfo(schema, tableName)
	if info == nil {
		return nil
	}
	return tableInfoToColumns(info)
}

// GetPrimaryKeyColumns 实现 parser.TableInfoProvider
func (p *dbTableInfoProvider) GetPrimaryKeyColumns(schema, tableName string) []string {
	info := p.getBaseTableInfo(schema, tableName)
	if info == nil {
		return nil
	}
	s := schema
	if s == "" {
		s = p.schema
	}
	return info.GetPrimaryKeyColumns(s, tableName)
}

func (p *dbTableInfoProvider) getBaseTableInfo(schema, tableName string) *db.TableInfo {
	if p == nil || p.dbCtx == nil || tableName == "" {
		return nil
	}
	s := schema
	if s == "" {
		s = p.schema
	}
	info, err := p.dbCtx.GetTableInfoBase(s, tableName)
	if err != nil || info == nil {
		return nil
	}
	return info
}

func tableInfoToColumns(info *db.TableInfo) []string {
	return info.GetColumnNames()
}
