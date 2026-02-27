package optimizer

import (
	"encoding/json"
	"fmt"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

// Optimizer SQL 优化分析器
type Optimizer struct {
	registry *Registry
	config   *OptimizeConfig
}

// NewOptimizer 创建优化器
func NewOptimizer() *Optimizer {
	return &Optimizer{
		registry: DefaultRegistry(),
		config:   DefaultOptimizeConfig(),
	}
}

// NewOptimizerWithConfig 创建带自定义配置的优化器
func NewOptimizerWithConfig(config *OptimizeConfig) *Optimizer {
	var rc *RuleConfig
	if config != nil {
		rc = config.RuleConfig
	}
	return &Optimizer{
		registry: DefaultRegistryWithConfig(rc),
		config:   config,
	}
}

// Registry 返回注册表，允许自定义规则/后处理器
func (o *Optimizer) Registry() *Registry {
	return o.registry
}

// AnalyzeAST 静态分析（无需 DB 连接）
// 仅运行 RequiresAST 的 Rule
func (o *Optimizer) AnalyzeAST(sql string, lang string) (*OptimizeResult, error) {
	// 1. 解析 SQL， @TODO 根据库、表charset和collation来解析
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		return nil, fmt.Errorf("parse SQL failed: %w", err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)

	// 2. 构建 VirtualTable（无需 DB 连接，用于 AST 规则提取索引提示等信息）
	vtable, _ := explain.NewVirtualTableBuilder().BuildVirtualTable(stmt)

	// 3. 构建上下文（无 EXPLAIN 相关字段）
	ctx := &AnalyzeContext{
		SQL:      sql,
		Stmt:     stmt,
		Language: lang,
		VTable:   vtable,
		Config:   o.config,
	}

	// 4. 只运行 RequiresAST 的 Rule
	var results []*RuleResult
	for _, rule := range o.registry.Rules() {
		if !ctx.IsEnabled(rule.Name()) {
			continue
		}
		req := rule.Requires()
		if req&RequiresAST != 0 && req&RequiresExplain == 0 {
			results = append(results, rule.Analyze(ctx))
		}
	}

	// 5. 组装结果
	issues := flattenRuleResults(results)
	issues = deduplicateIssues(issues)
	result := &OptimizeResult{
		SQL:    sql,
		Issues: issues,
	}
	result.Sort()
	return result, nil
}

// AnalyzeExplain 动态分析（需要 DB 连接）
// 使用传统 EXPLAIN（非 JSON）并返回 ExplainRow 分析结果
func (o *Optimizer) AnalyzeExplain(dbCtx *db.DBContext, sql string) ([]ExplainRow, error) {
	explainRows, err := executeExplainPlain(dbCtx, sql, o.config)
	if err != nil {
		return nil, err
	}
	return explainRows, nil
}

// Analyze 融合分析：静态分析 + 动态验证
// 静态分析发现的问题会经过动态分析验证和增强
func (o *Optimizer) Analyze(dbCtx *db.DBContext, sql string) (*OptimizeResult, error) {
	// 1. 准备完整上下文（包含 AST + EXPLAIN + TableInfo + Cost）
	ctx, err := o.prepareExplainContext(dbCtx, sql)
	if err != nil {
		return nil, err
	}

	// 2. 运行所有规则（AST + EXPLAIN）
	// AST 规则在 ctx.HasExplain() 为 true 时可以用 EXPLAIN 数据验证其发现
	var results []*RuleResult
	for _, rule := range o.registry.Rules() {
		if !ctx.IsEnabled(rule.Name()) {
			continue
		}
		results = append(results, rule.Analyze(ctx))
	}

	// 3. 展开结果
	issues := flattenRuleResults(results)

	// 4. 运行后处理器
	for _, pp := range o.registry.PostProcessors() {
		issues = append(issues, pp.Process(ctx, results)...)
	}

	// 5. 去重合并
	issues = deduplicateIssues(issues)

	// 6. 组装结果
	result := &OptimizeResult{
		SQL:            sql,
		Issues:         issues,
		CurrentCost:    costSnapshotFromQueryCost(ctx.CurrentCost),
		TablesAnalyzed: extractTableNames(ctx),
	}
	result.Sort()
	return result, nil
}

// prepareExplainContext 准备动态分析上下文
func (o *Optimizer) prepareExplainContext(dbCtx *db.DBContext, sql string) (*AnalyzeContext, error) {
	// 1. 解析 SQL
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		return nil, fmt.Errorf("parse SQL failed: %w", err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	schema := dbCtx.Schema

	// 2. 创建 TableInfoProvider（用于 VirtualTableBuilder 的 SELECT * 展开）
	provider := newDBTableInfoProvider(dbCtx, schema)

	// 3. 构建 VirtualTable 树
	vtable, err := explain.NewVirtualTableBuilder().
		WithColumnProvider(provider).
		BuildVirtualTable(stmt)
	if err != nil {
		return nil, fmt.Errorf("build virtual table failed: %w", err)
	}

	// 4. 收集所有物理表的 TableInfo
	tableInfos := provider.getTableInfos()
	for _, pt := range vtable.AllPhysicalTables() {
		tableName := pt.GetRealNameL()
		if _, ok := tableInfos[tableName]; !ok {
			info, err := dbCtx.GetTableInfo(schema, tableName)
			if err == nil && info != nil {
				tableInfos[tableName] = info
			}
		}
	}

	// 5. 执行 EXPLAIN FORMAT=JSON
	explainResult, err := executeExplainJSON(dbCtx, sql)
	if err != nil {
		return nil, fmt.Errorf("execute EXPLAIN failed: %w", err)
	}

	// 6. 将 EXPLAIN 映射到 VirtualTable
	vtable.MapToExplain(*explainResult)

	return &AnalyzeContext{
		SQL:         sql,
		Stmt:        stmt,
		Language:    dbCtx.GetLanguage(),
		Schema:      schema,
		VTable:      vtable,
		ExplainJSON: explainResult,
		TableInfos:  tableInfos,
		CurrentCost: cost.ExplainResultToQueryCost(explainResult),
		DBCtx:       dbCtx,
		Config:      o.config,
	}, nil
}

// executeExplainJSON 执行 EXPLAIN FORMAT=JSON 并解析结果
func executeExplainJSON(dbCtx *db.DBContext, sql string) (*explain.ExplainResult, error) {
	explainSQL := fmt.Sprintf("EXPLAIN FORMAT=JSON %s", sql)
	var jsonStr string
	err := dbCtx.GetDB().Raw(explainSQL).Scan(&jsonStr).Error
	if err != nil {
		return nil, fmt.Errorf("execute EXPLAIN FORMAT=JSON failed: %w", err)
	}

	var jsonResult explain.ExplainJsonResult
	if err := json.Unmarshal([]byte(jsonStr), &jsonResult); err != nil {
		return nil, fmt.Errorf("parse EXPLAIN JSON failed: %w", err)
	}

	result := &explain.ExplainResult{
		QueryBlock: explain.ConvertToQueryBlock(jsonResult.QueryBlock),
	}
	return result, nil
}

// flattenRuleResults 展开所有 RuleResult 为 Issues
func flattenRuleResults(results []*RuleResult) []*Issue {
	var issues []*Issue
	for _, r := range results {
		if r == nil {
			continue
		}
		issues = append(issues, r.Issues...)
	}
	return issues
}

// extractTableNames 提取分析涉及的表名
func extractTableNames(ctx *AnalyzeContext) []string {
	if ctx.VTable == nil {
		return nil
	}
	var tables []string
	seen := make(map[string]bool)
	for _, pt := range ctx.VTable.AllPhysicalTables() {
		name := pt.GetRealNameL()
		if !seen[name] {
			seen[name] = true
			tables = append(tables, name)
		}
	}
	return tables
}

// deduplicateIssues 去重合并相同 Table + Type 的 Issue
// 保留 Severity 更高的，合并 Detail 信息
func deduplicateIssues(issues []*Issue) []*Issue {
	if len(issues) <= 1 {
		return issues
	}

	issueMap := make(map[string]*Issue)
	for _, issue := range issues {
		key := issue.Table + "|" + string(issue.Type)
		if existing, ok := issueMap[key]; ok {
			if issue.Severity > existing.Severity {
				// 保留更高 Severity 的
				if existing.Detail != "" {
					issue.Detail = issue.Detail + "; " + existing.Detail
				}
				issue.Suggestions = mergeSuggestions(issue.Suggestions, existing.Suggestions)
				issueMap[key] = issue
			} else {
				if issue.Detail != "" {
					existing.Detail = existing.Detail + "; " + issue.Detail
				}
				existing.Suggestions = mergeSuggestions(existing.Suggestions, issue.Suggestions)
			}
		} else {
			issueMap[key] = issue
		}
	}

	result := make([]*Issue, 0, len(issueMap))
	for _, issue := range issueMap {
		result = append(result, issue)
	}
	return result
}

func mergeSuggestions(a, b []*Suggestion) []*Suggestion {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}

	merged := make([]*Suggestion, 0, len(a)+len(b))
	index := make(map[string]int, len(a)+len(b))

	appendOrMerge := func(sug *Suggestion) {
		if sug == nil {
			return
		}
		key := suggestionMergeKey(sug)
		if pos, ok := index[key]; ok {
			if sug.Priority > merged[pos].Priority {
				merged[pos] = sug
			}
			return
		}
		index[key] = len(merged)
		merged = append(merged, sug)
	}

	for _, sug := range a {
		appendOrMerge(sug)
	}
	for _, sug := range b {
		appendOrMerge(sug)
	}
	return merged
}

func suggestionMergeKey(s *Suggestion) string {
	if s == nil {
		return ""
	}
	if s.ID != "" {
		return "id:" + s.ID
	}
	return "table:" + s.Table + "|action:" + s.ActionTypesKey() + "|msg:" + s.Message
}

// getSelectStmt 获取 SELECT 语句（安全转换）
func getSelectStmt(ctx *AnalyzeContext) *parser.SelectStmt {
	if ctx == nil || ctx.Stmt == nil {
		return nil
	}
	sel, _ := ctx.Stmt.(*parser.SelectStmt)
	return sel
}

// findVTableForTable 在 VirtualTable 树中查找指定表名的物理表
func findVTableForTable(vtable *explain.VirtualTable, tableName string) *explain.VirtualTable {
	if vtable == nil {
		return nil
	}
	tableName = strings.ToLower(tableName)
	var found *explain.VirtualTable
	vtable.Walk(func(vt *explain.VirtualTable) bool {
		if vt.IsPhysical() && vt.IsTable(tableName) {
			found = vt
			return false
		}
		return true
	})
	return found
}
