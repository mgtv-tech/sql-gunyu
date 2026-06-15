package optimizer

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode/utf8"

	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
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

type AnalyzeOption func(*analyzeOptions)

type analyzeOptions struct {
	catalog *sqli18n.Catalog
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

func WithAnalyzeCatalog(catalog *sqli18n.Catalog) AnalyzeOption {
	return func(opts *analyzeOptions) {
		opts.catalog = catalog
	}
}

// AnalyzeAST 静态分析（无需 DB 连接）
// 仅运行 RequiresAST 的 Rule
func (o *Optimizer) AnalyzeAST(sql string, lang string, opts ...AnalyzeOption) (*OptimizeResult, error) {
	// 1. 解析 SQL， @TODO 根据库、表charset和collation来解析
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		return nil, fmt.Errorf("parse SQL failed: %w", err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)

	analyzeOpts := &analyzeOptions{}
	for _, opt := range opts {
		opt(analyzeOpts)
	}
	catalog := analyzeOpts.catalog
	if catalog == nil {
		catalog = sqli18n.NewCatalog()
	}

	return o.analyzeASTStmt(sql, stmt, lang, catalog)
}

func (o *Optimizer) analyzeASTStmt(sql string, stmt parser.StmtNode, lang string, catalog *sqli18n.Catalog) (*OptimizeResult, error) {
	if catalog == nil {
		catalog = sqli18n.NewCatalog()
	}

	// 构建 VirtualTable（无需 DB 连接，用于 AST 规则提取索引提示等信息）
	vtable, _ := explain.NewVirtualTableBuilder().BuildVirtualTable(stmt)

	// 构建上下文（无 EXPLAIN 相关字段）
	ctx := &AnalyzeContext{
		SQL:      sql,
		Stmt:     stmt,
		Language: lang,
		Catalog:  catalog,
		VTable:   vtable,
		CTE:      BuildCTESemantics(vtable, nil),
		Config:   o.config,
	}

	// 只运行 RequiresAST 的 Rule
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

	issues := flattenRuleResults(results)
	populateIssueLocations(sql, issues)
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
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		return nil, fmt.Errorf("parse SQL failed: %w", err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	if !supportsExplainAnalysis(stmt) {
		return o.analyzeASTStmt(sql, stmt, dbCtxLanguage(dbCtx), dbCtxCatalog(dbCtx))
	}

	// 1. 准备完整上下文（包含 AST + EXPLAIN + TableInfo + Cost）
	ctx, err := o.prepareExplainContextWithStmt(dbCtx, sql, stmt)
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

	// 5. 补齐 AST Issue 位置并去重合并
	populateIssueLocations(sql, issues)
	issues = deduplicateIssues(issues)

	// 6. 组装结果
	result := &OptimizeResult{
		SQL:            sql,
		Issues:         issues,
		CurrentCost:    costSnapshotFromQueryCost(ctx.CurrentCost),
		TablesAnalyzed: extractTableNames(ctx),
	}

	// 7. 基于所有建议的新索引，计算全局代价对比
	result.GlobalCost = computeGlobalCostComparison(ctx, issues)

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
	return o.prepareExplainContextWithStmt(dbCtx, sql, stmt)
}

func (o *Optimizer) prepareExplainContextWithStmt(dbCtx *db.DBContext, sql string, stmt parser.StmtNode) (*AnalyzeContext, error) {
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

	// 4. 收集所有物理表的 TableInfo。
	// provider 可能只为 SELECT * / PK 推导拿到了 base metadata，这里统一升级到
	// 带 samples 的版本，供后续 cost / rule 分析复用。
	allPhyTables := vtable.AllPhysicalTables()
	tableInfos := make(map[string]*db.TableInfo, len(allPhyTables))
	for _, pt := range allPhyTables {
		tableName := pt.GetRealNameL()
		info, err := dbCtx.GetTableInfoWithSamples(schema, tableName)
		if err == nil && info != nil {
			tableInfos[tableName] = info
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
		SQL:          sql,
		Stmt:         stmt,
		Language:     dbCtx.GetLanguage(),
		Schema:       schema,
		Catalog:      dbCtx.GetLocaleCatalog(),
		VTable:       vtable,
		AllPhyTables: allPhyTables,
		ExplainJSON:  explainResult,
		TableInfos:   tableInfos,
		CurrentCost:  cost.ExplainResultToQueryCost(explainResult),
		DBCtx:        dbCtx,
		CTE:          BuildCTESemantics(vtable, explainResult),
		Config:       o.config,
	}, nil
}

func supportsExplainAnalysis(stmt parser.StmtNode) bool {
	switch stmt.(type) {
	case *parser.SelectStmt, *parser.DeleteStmt, *parser.UpdateStmt, *parser.InsertStmt, *parser.SetOprStmt:
		return true
	default:
		return false
	}
}

func dbCtxLanguage(dbCtx *db.DBContext) string {
	if dbCtx == nil {
		return ""
	}
	return dbCtx.GetLanguage()
}

func dbCtxCatalog(dbCtx *db.DBContext) *sqli18n.Catalog {
	if dbCtx == nil {
		return nil
	}
	return dbCtx.GetLocaleCatalog()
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
		RawJSON:    []byte(jsonStr),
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
		for _, issue := range r.Issues {
			if issue == nil {
				continue
			}
			if issue.Rule == "" {
				issue.Rule = r.Rule
			}
			ensureIssueDefaults(issue)
			issues = append(issues, issue)
		}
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
	for _, pt := range ctx.AllPhyTables {
		name := pt.GetRealNameL()
		if !seen[name] {
			seen[name] = true
			tables = append(tables, name)
		}
	}
	return tables
}

// deduplicateIssues 去重合并相同位置签名 + Type 的 Issue
// 保留 Severity 更高的，合并 Detail 信息
func deduplicateIssues(issues []*Issue) []*Issue {
	if len(issues) <= 1 {
		return issues
	}

	issueMap := make(map[string]*Issue)
	for _, issue := range issues {
		ensureIssueDefaults(issue)
		key := issue.MergeKey()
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

func ensureIssueDefaults(issue *Issue) {
	if issue == nil {
		return
	}
	if issue.Clause == "" {
		switch issue.Source {
		case SourceExplain:
			issue.Clause = "PLAN"
		default:
			issue.Clause = "STATEMENT"
		}
	}
	if issue.LocationKey == "" {
		issue.LocationKey = issue.LocationSignature()
	}
}

func populateIssueLocations(sql string, issues []*Issue) {
	if sql == "" || len(issues) == 0 {
		return
	}
	locator := newSQLLineLocator(sql)
	for _, issue := range issues {
		if issue == nil || !issueHasOffset(issue) {
			continue
		}

		start := clampOffset(issue.StartOffset, len(sql))
		end := issue.EndOffset
		if end <= start {
			end = start + 1
		}
		end = clampOffset(end, len(sql))
		if end < start {
			end = start
		}

		issue.StartOffset = start
		issue.EndOffset = end

		if issue.StartLine <= 0 || issue.StartColumn <= 0 {
			issue.StartLine, issue.StartColumn = locator.lineColumn(start)
		}
		if issue.EndLine <= 0 || issue.EndColumn <= 0 {
			issue.EndLine, issue.EndColumn = locator.lineColumn(end)
		}
	}
}

func issueHasOffset(issue *Issue) bool {
	if issue == nil {
		return false
	}
	if issue.StartOffset > 0 {
		return true
	}
	return issue.StartOffset == 0 && issue.EndOffset > 0
}

func clampOffset(offset, max int) int {
	if offset < 0 {
		return 0
	}
	if offset > max {
		return max
	}
	return offset
}

type sqlLineLocator struct {
	sql        string
	lineStarts []int
}

func newSQLLineLocator(sql string) *sqlLineLocator {
	lineStarts := []int{0}
	for i := 0; i < len(sql); i++ {
		if sql[i] == '\n' {
			lineStarts = append(lineStarts, i+1)
		}
	}
	return &sqlLineLocator{
		sql:        sql,
		lineStarts: lineStarts,
	}
}

func (l *sqlLineLocator) lineColumn(offset int) (line, column int) {
	if l == nil {
		return 0, 0
	}
	offset = clampOffset(offset, len(l.sql))
	lineIdx := sort.Search(len(l.lineStarts), func(i int) bool {
		return l.lineStarts[i] > offset
	}) - 1
	if lineIdx < 0 {
		lineIdx = 0
	}
	lineStart := l.lineStarts[lineIdx]
	return lineIdx + 1, utf8.RuneCountInString(l.sql[lineStart:offset]) + 1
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

// computeGlobalCostComparison 基于每个 Issue 中成本提升最大的索引建议，计算全局代价对比
// Before = ctx.CurrentCost（EXPLAIN 的真实全局代价）
// After = ctx.CurrentCost - Σ(per_table_baseline - per_table_optimized)
// 即用真实全局代价作为基准，减去每个表的 per-table 估算节省量。
// Issue.Suggestions 语义为 OR，因此同一个 Issue 仅选择一条索引建议参与全局估算。
func computeGlobalCostComparison(ctx *AnalyzeContext, issues []*Issue) *CostComparison {
	if ctx == nil || ctx.CurrentCost == nil || ctx.CurrentCost.TotalCost <= 0 || ctx.VTable == nil {
		return nil
	}

	// 1. 收集所有建议的新索引，按表分组
	type tableIndex struct {
		table   string
		columns []string
	}
	var newIndexes []tableIndex
	seen := make(map[string]bool)
	for _, issue := range issues {
		sug := selectBestSuggestionForGlobalCost(issue)
		if sug == nil {
			continue
		}
		key := strings.ToLower(sug.Table) + "|" + strings.Join(sug.IndexColumns, ",")
		if seen[key] {
			continue
		}
		seen[key] = true
		newIndexes = append(newIndexes, tableIndex{table: sug.Table, columns: sug.IndexColumns})
	}
	if len(newIndexes) == 0 {
		return nil
	}

	// 2. 按表分组
	tableNewIndexes := make(map[string][]tableIndex)
	for _, idx := range newIndexes {
		tableL := strings.ToLower(idx.table)
		tableNewIndexes[tableL] = append(tableNewIndexes[tableL], idx)
	}

	// 3. 对每个表计算 per-table delta（baseline - optimized），汇总节省量
	totalCostDelta := float64(0)
	totalRowsDelta := int64(0)
	evaluated := false

	for tableL, indexes := range tableNewIndexes {
		tableInfo := ctx.TableInfos[tableL]
		if tableInfo == nil || !tableInfo.HasStats() {
			continue
		}

		pt := findVTableForTable(ctx.VTable, tableL)
		if pt == nil {
			continue
		}

		advCtx := &AdvisorContext{AnalyzeContext: ctx}

		// baseline: 仅现有索引
		existingIndexes := tableInfo.GetVirtualIndexes()
		baselineCost := evaluateCostWithIndexes(advCtx, existingIndexes, pt, tableInfo, false)
		if baselineCost == nil || baselineCost.TotalCost <= 0 {
			continue
		}

		// optimized: 现有索引 + 所有新建议索引
		allIndexes := make([]*db.VirtualIndex, len(existingIndexes))
		copy(allIndexes, existingIndexes)
		for _, idx := range indexes {
			vIndex, err := tableInfo.BuildVirtualIndex(idx.table, idx.columns, false)
			if err != nil {
				continue
			}
			allIndexes = append(allIndexes, vIndex)
		}

		tim := &cost.TableInfoMap{TableInfos: ctx.TableInfos}
		opts := cost.DefaultCostEstimateOptions()
		opts.PriorVirtualIndex = true
		opts.IncludeSortGroupCost = true
		optimizedCost := cost.EstimateCost80ForNewIndex(ctx.DBCtx, allIndexes, pt, *tim, opts)
		if optimizedCost == nil || optimizedCost.TotalCost <= 0 {
			continue
		}

		// 累计 per-table 节省量
		totalCostDelta += baselineCost.TotalCost - optimizedCost.TotalCost
		totalRowsDelta += baselineCost.EstimatedRows - optimizedCost.EstimatedRows
		evaluated = true
	}

	if !evaluated {
		return nil
	}

	// 4. Before = 真实全局代价，After = 全局代价 - 累计节省量
	globalBefore := ctx.CurrentCost.TotalCost
	globalAfter := globalBefore - totalCostDelta
	if globalAfter < 0 {
		globalAfter = 0
	}

	globalBeforeRows := ctx.CurrentCost.EstimatedRows
	globalAfterRows := globalBeforeRows - totalRowsDelta
	if globalAfterRows < 0 {
		globalAfterRows = 0
	}

	before := &CostSnapshot{TotalCost: globalBefore, Rows: globalBeforeRows}
	after := &CostSnapshot{TotalCost: globalAfter, Rows: globalAfterRows}
	improvement := improvementPercent(globalBefore, globalAfter)
	reduced := float64(0)
	if globalBeforeRows > 0 {
		reduced = float64(globalBeforeRows-globalAfterRows) / float64(globalBeforeRows) * 100
	}

	return &CostComparison{
		Before:      *before,
		After:       *after,
		Improvement: improvement,
		RowsReduced: reduced,
	}
}

func selectBestSuggestionForGlobalCost(issue *Issue) *Suggestion {
	if issue == nil {
		return nil
	}

	var best *Suggestion
	bestDelta := math.Inf(-1)
	bestImprovement := math.Inf(-1)

	var fallback *Suggestion

	for _, sug := range issue.Suggestions {
		if sug == nil || len(sug.IndexColumns) == 0 || sug.Table == "" || !sug.HasIndexAction() {
			continue
		}
		if fallback == nil || sug.Priority > fallback.Priority {
			fallback = sug
		}
		if sug.Cost == nil {
			continue
		}

		delta := sug.Cost.Before.TotalCost - sug.Cost.After.TotalCost
		improvement := sug.Cost.Improvement
		if delta > bestDelta ||
			(delta == bestDelta && improvement > bestImprovement) ||
			(delta == bestDelta && improvement == bestImprovement && best != nil && sug.Priority > best.Priority) {
			best = sug
			bestDelta = delta
			bestImprovement = improvement
		}
	}

	if best != nil {
		return best
	}
	return fallback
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
