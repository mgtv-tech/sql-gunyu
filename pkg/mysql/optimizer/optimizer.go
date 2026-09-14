package optimizer

import (
	"encoding/json"
	"fmt"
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

// AnalyzeOption configures one low-level static analysis request.
type AnalyzeOption func(*analyzeOptions)

type analyzeOptions struct {
	catalog    *sqli18n.Catalog
	ruleSet    *RuleSet
	ruleFilter *RuleFilter
}

func WithAnalyzeRuleSet(rs *RuleSet) AnalyzeOption { return func(o *analyzeOptions) { o.ruleSet = rs } }
func WithAnalyzeRuleFilter(f RuleFilter) AnalyzeOption {
	return func(o *analyzeOptions) { o.ruleFilter = &f }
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

// WithAnalyzeCatalog supplies the request's localization catalog.
func WithAnalyzeCatalog(catalog *sqli18n.Catalog) AnalyzeOption {
	return func(opts *analyzeOptions) {
		opts.catalog = catalog
	}
}

// AnalyzeStatic performs SQL-text analysis without a database connection. Only
// rules whose declared dependency is AST-only are executed.
func (o *Optimizer) AnalyzeStatic(sql string, lang string, opts ...AnalyzeOption) (*OptimizeResult, error) {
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

	return o.analyzeASTStmtWithOptions(sql, stmt, lang, catalog, analyzeOpts)
}

func (o *Optimizer) analyzeASTStmt(sql string, stmt parser.StmtNode, lang string, catalog *sqli18n.Catalog) (*OptimizeResult, error) {
	return o.analyzeASTStmtWithOptions(sql, stmt, lang, catalog, nil)
}
func (o *Optimizer) analyzeASTStmtWithOptions(sql string, stmt parser.StmtNode, lang string, catalog *sqli18n.Catalog, opts *analyzeOptions) (*OptimizeResult, error) {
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
	if opts != nil && opts.ruleSet != nil {
		ctx.EnabledRules = map[string]bool{}
		for _, n := range opts.ruleSet.Rules {
			ctx.EnabledRules[n] = true
		}
	}
	if opts != nil && opts.ruleFilter != nil {
		rs, _ := NewRuleSetFromFilter("request", *opts.ruleFilter)
		if rs != nil {
			ctx.EnabledRules = map[string]bool{}
			for _, n := range rs.Rules {
				ctx.EnabledRules[n] = true
			}
		}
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
		SQL:      sql,
		Language: lang,
		Issues:   issues,
	}
	result.RulesUsed = enabledRuleNames(ctx)
	result.Sort()
	return result, nil
}

// ExplainRows executes traditional EXPLAIN and returns its normalized rows. It
// does not run optimizer rules or produce issues and suggestions.
func (o *Optimizer) ExplainRows(dbCtx *db.DBContext, sql string) ([]ExplainRow, error) {
	explainRows, err := executeExplainPlain(dbCtx, sql, o.config)
	if err != nil {
		return nil, err
	}
	return explainRows, nil
}

// Analyze performs connected analysis by combining AST rules, native EXPLAIN
// facts, metadata-aware diagnostics, and whole-query what-if evaluation. The
// result keeps NativeExplain in the database's cost space and WhatIf in the
// internal model space; callers must not compare their absolute costs.
func (o *Optimizer) Analyze(dbCtx *db.DBContext, sql string) (*OptimizeResult, error) {
	return o.analyzeWithOptions(dbCtx, sql, nil)
}
func (o *Optimizer) AnalyzeWithOptions(dbCtx *db.DBContext, sql string, opts ...AnalyzeOption) (*OptimizeResult, error) {
	a := &analyzeOptions{}
	for _, fn := range opts {
		fn(a)
	}
	return o.analyzeWithOptions(dbCtx, sql, a)
}
func (o *Optimizer) analyzeWithOptions(dbCtx *db.DBContext, sql string, a *analyzeOptions) (*OptimizeResult, error) {
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		return nil, fmt.Errorf("parse SQL failed: %w", err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	if !supportsExplainAnalysis(stmt) {
		return o.analyzeASTStmtWithOptions(sql, stmt, dbCtxLanguage(dbCtx), dbCtxCatalog(dbCtx), a)
	}

	// 1. 准备完整上下文（包含 AST + EXPLAIN + TableInfo + Cost）
	ctx, err := o.prepareExplainContextWithStmt(dbCtx, sql, stmt)
	if err != nil {
		return nil, err
	}
	if a != nil && a.ruleSet != nil {
		ctx.EnabledRules = map[string]bool{}
		for _, n := range a.ruleSet.Rules {
			ctx.EnabledRules[n] = true
		}
	}
	if a != nil && a.ruleFilter != nil {
		rs, e := NewRuleSetFromFilter("request", *a.ruleFilter)
		if e != nil {
			return nil, e
		}
		ctx.EnabledRules = map[string]bool{}
		for _, n := range rs.Rules {
			ctx.EnabledRules[n] = true
		}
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
		Language:       ctx.Language,
		Issues:         issues,
		NativeExplain:  buildNativeExplainBaseline(ctx),
		TablesAnalyzed: extractTableNames(ctx),
	}
	result.RulesUsed = enabledRuleNames(ctx)

	// 7. 在同一内部模型口径下评估整查询的基线与候选方案。
	result.WhatIf = computeWhatIfEvaluation(ctx, issues)
	retainWhatIfSelectedIndexSuggestions(result.Issues, result.WhatIf)

	result.Sort()
	return result, nil
}

func enabledRuleNames(ctx *AnalyzeContext) []string {
	if ctx == nil || ctx.EnabledRules == nil {
		return nil
	}
	var out []string
	for n := range ctx.EnabledRules {
		if strings.Contains(n, ".") {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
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
		NativeCost:   cost.ExplainResultToQueryCost(explainResult),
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
