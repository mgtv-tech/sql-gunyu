package optimizer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	sqlgunyu "github.com/mgtv-tech/sql-gunyu"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

// Optimizer SQL 优化分析器
type Optimizer struct {
	registry           *Registry
	rulePolicy         *RulePolicy
	optimizationConfig *OptimizationConfig
	diagnosticPolicy   analysis.DiagnosticPolicy
}

// AnalyzeOption configures one low-level static analysis request.
type AnalyzeOption func(*analyzeOptions)

type analyzeOptions struct {
	catalog          *sqli18n.Catalog
	ruleSet          *RuleSet
	ruleFilter       *RuleFilter
	defaultDatabase  string
	canonicalizer    relation.Canonicalizer
	canonicalizerSet bool
	unprobedServer   bool
	serverMajor      int
	reportContext    analysis.AnalysisContext
	reportOptions    analysis.RequestOptions
}

func WithAnalyzeRuleSet(rs *RuleSet) AnalyzeOption { return func(o *analyzeOptions) { o.ruleSet = rs } }
func WithAnalyzeRuleFilter(f RuleFilter) AnalyzeOption {
	return func(o *analyzeOptions) { o.ruleFilter = &f }
}

// WithAnalyzeDefaultDatabase supplies the frozen request default used to bind
// unqualified physical relations during static or connected analysis.
func WithAnalyzeDefaultDatabase(database string) AnalyzeOption {
	return func(o *analyzeOptions) { o.defaultDatabase = strings.TrimSpace(database) }
}

// WithAnalyzeServerMajor supplies observed version semantics to syntax checks.
// Zero means no server version was observed.
func WithAnalyzeServerMajor(major int) AnalyzeOption {
	return func(o *analyzeOptions) { o.serverMajor = major }
}

// WithAnalyzeUnprobedServer defers checks requiring server identifier or version
// semantics until continuation. Syntax facts still retain original spelling.
func WithAnalyzeUnprobedServer() AnalyzeOption {
	return func(o *analyzeOptions) { o.unprobedServer = true }
}

// WithAnalyzeCanonicalizer supplies the request-frozen identifier semantics.
func WithAnalyzeCanonicalizer(canonicalizer relation.Canonicalizer) AnalyzeOption {
	return func(o *analyzeOptions) {
		o.canonicalizer = canonicalizer
		o.canonicalizerSet = true
	}
}

// NewOptimizer 创建优化器
func NewOptimizer() *Optimizer {
	return NewOptimizerWithPolicies(*DefaultRulePolicy(), *DefaultOptimizationConfig(), analysis.DefaultDiagnosticPolicy())
}

// NewOptimizerWithPolicies creates an optimizer from frozen policy snapshots.
// Agent constructors resolve and validate all values before calling it.
func NewOptimizerWithPolicies(rulePolicy RulePolicy, optimizationConfig OptimizationConfig, policy analysis.DiagnosticPolicy) *Optimizer {
	resolvedRules, err := rulePolicy.Resolve()
	if err != nil {
		resolvedRules, _ = DefaultRulePolicy().Resolve()
	}
	resolvedOptimization, err := optimizationConfig.Resolve()
	if err != nil {
		resolvedOptimization, _ = DefaultOptimizationConfig().Resolve()
	}
	policy = resolvedDiagnosticPolicy(policy)
	return &Optimizer{
		registry:           DefaultRegistry(),
		rulePolicy:         ptrRulePolicy(resolvedRules.Clone()),
		optimizationConfig: ptrOptimizationConfig(resolvedOptimization.Clone()),
		diagnosticPolicy:   policy.Clone(),
	}
}

func ptrRulePolicy(policy RulePolicy) *RulePolicy                         { return &policy }
func ptrOptimizationConfig(config OptimizationConfig) *OptimizationConfig { return &config }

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

// WithAnalyzeReport supplies request report options without changing rule or
// model execution.
func WithAnalyzeReport(context analysis.AnalysisContext, options analysis.RequestOptions) AnalyzeOption {
	context.Capabilities = append([]analysis.CapabilityStatus(nil), context.Capabilities...)
	return func(opts *analyzeOptions) {
		opts.reportContext = context
		opts.reportOptions = options
	}
}

// AnalyzeStatic performs SQL-text analysis without a database connection. Only
// rules whose declared dependency is AST-only are executed. Its OptimizeResult
// remains the compatibility surface for existing optimizer consumers.
func (o *Optimizer) AnalyzeStatic(sql string, lang string, opts ...AnalyzeOption) (*OptimizeResult, error) {
	analyzeOpts := &analyzeOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(analyzeOpts)
		}
	}
	catalog := analyzeOpts.catalog
	if catalog == nil {
		catalog = sqli18n.NewCatalog()
	}
	return o.analyzeStaticFacts(sql, lang, analyzeOpts, catalog, nil)
}

// AnalyzeStaticFacts runs AST-only analysis with already-resolved options for
// report assembly inside this package.
func (o *Optimizer) AnalyzeStaticFacts(sql string, lang string, analyzeOpts *analyzeOptions, catalog *sqli18n.Catalog) (*OptimizeResult, error) {
	return o.analyzeStaticFacts(sql, lang, analyzeOpts, catalog, nil)
}

func (o *Optimizer) analyzeStaticFacts(sql string, lang string, analyzeOpts *analyzeOptions, catalog *sqli18n.Catalog, prepared *PreparedAnalysis) (*OptimizeResult, error) {
	if analyzeOpts == nil {
		analyzeOpts = &analyzeOptions{}
	}
	if catalog == nil {
		catalog = sqli18n.NewCatalog()
	}
	// 1. 解析 SQL， @TODO 根据库、表charset和collation来解析
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		return nil, fmt.Errorf("parse SQL failed: %w", err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)

	// The caller's report context, when supplied by the Agent, owns the mode.
	if analyzeOpts.reportContext.Mode == "" {
		analyzeOpts.reportContext.Mode = "STATIC"
	}

	return o.analyzeASTStmtWithOptions(sql, stmt, lang, catalog, analyzeOpts, prepared)
}

func (o *Optimizer) analyzeASTStmtWithOptions(sql string, stmt parser.StmtNode, lang string, catalog *sqli18n.Catalog, opts *analyzeOptions, prepared *PreparedAnalysis) (*OptimizeResult, error) {
	if stmt == nil {
		return nil, &analysis.AnalysisError{Code: analysis.ErrUnsupportedSQLShape, Engine: analysis.EngineMySQL, Stage: analysis.StageParse, Message: "Statement has no supported analysis AST"}
	}
	if catalog == nil {
		catalog = sqli18n.NewCatalog()
	}

	defaultDatabase := ""
	canonicalizer := relation.MustCanonicalizer(1)
	if opts != nil {
		defaultDatabase = opts.defaultDatabase
		if opts.canonicalizerSet {
			canonicalizer = opts.canonicalizer
		}
	}
	// 构建 VirtualTable，并在 builder 内为未限定物理表绑定请求默认 database。
	vtable, err := explain.NewVirtualTableBuilder().
		WithDefaultDatabase(defaultDatabase).
		WithCanonicalizer(canonicalizer).
		BuildVirtualTable(stmt)
	if err != nil {
		if supportsExplainAnalysis(stmt) {
			return nil, fmt.Errorf("build virtual table failed: %w", err)
		}
		// DDL and other AST-only statements have no VirtualTable representation;
		// schema-neutral static rules must still run.
		vtable = nil
	}
	var allPhysical []*explain.VirtualTable
	if vtable != nil {
		allPhysical = vtable.AllPhysicalTables()
	}
	status, warnings, unsupported := relationBindingDiagnostics(allPhysical)

	// 构建上下文（无 EXPLAIN 相关字段）
	ctx := &AnalyzeContext{
		unprobedServer:     opts != nil && opts.unprobedServer,
		SQL:                sql,
		offlineChecks:      true,
		executedChecks:     map[string]bool{},
		Stmt:               stmt,
		Language:           lang,
		Schema:             defaultDatabase,
		Catalog:            catalog,
		VTable:             vtable,
		AllPhyTables:       allPhysical,
		CTE:                BuildCTESemantics(vtable, nil),
		Status:             status,
		Warnings:           warnings,
		Unsupported:        unsupported,
		RulePolicy:         o.rulePolicy,
		OptimizationConfig: o.optimizationConfig,
		DiagnosticPolicy:   o.diagnosticPolicy.Clone(),
	}
	if opts != nil {
		ctx.serverMajor = opts.serverMajor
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

	// Run only checks whose registered dependencies are available offline.
	var results []*RuleResult
	for _, rule := range o.registry.executableRules() {
		if prepared != nil && prepared.context.Err() != nil {
			ctx.Status = AnalysisStatusPartial
			break
		}
		_, pending := enableRuleChecks(ctx, rule)
		if len(pending) == 0 {
			continue
		}
		results = append(results, rule.Analyze(ctx))
		for _, name := range pending {
			ctx.executedChecks[name] = true
		}
	}

	issues := flattenRuleResults(results)
	if prepared != nil {
		prepared.stmt, prepared.results, prepared.completedChecks = stmt, results, ctx.executedChecks
	}
	populateIssueLocations(sql, issues)
	populateIssueRelations(ctx, issues)
	issues = deduplicateIssues(issues)
	applyRulePriorityOverrides(issues, o.rulePolicy.PriorityOverrides)
	applyDiagnosticSeverityPolicy(issues, o.diagnosticPolicy.Severity)
	result := &OptimizeResult{
		SQL:            sql,
		Language:       lang,
		Database:       defaultDatabase,
		Status:         ctx.Status,
		Warnings:       append([]Diagnostic(nil), ctx.Warnings...),
		Unsupported:    append([]Diagnostic(nil), ctx.Unsupported...),
		Issues:         issues,
		TablesAnalyzed: extractRelationRefs(ctx),
	}
	result.RulesUsed = enabledRuleNames(ctx)
	if ctx.fetchExplainErr != nil {
		return nil, ctx.fetchExplainErr
	}
	if ctx.fetchTableErr != nil {
		return nil, ctx.fetchTableErr
	}

	result.Sort()
	return result, nil
}

// ExplainRows executes traditional EXPLAIN and returns its normalized rows. It
// does not run optimizer rules or produce issues and suggestions.
func (o *Optimizer) ExplainRows(dbCtx *db.DBContext, sql string) ([]ExplainRow, error) {
	explainRows, err := executeExplainPlain(dbCtx, sql, o.rulePolicy)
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
	return o.analyzePreparedWithOptions(dbCtx, sql, stmt, a, nil)
}

// AnalyzePreparedWithOptions analyzes an already parsed statement. It is used
// by Agent so request options, database snapshots, and SQL parsing are resolved
// once before entering the pinned-connection callback.
func (o *Optimizer) AnalyzePreparedWithOptions(dbCtx *db.DBContext, sql string, stmt parser.StmtNode, opts ...AnalyzeOption) (*OptimizeResult, error) {
	a := &analyzeOptions{}
	for _, option := range opts {
		option(a)
	}
	return o.analyzePreparedWithOptions(dbCtx, sql, stmt, a, nil)
}

func (o *Optimizer) analyzePreparedWithOptions(dbCtx *db.DBContext, sql string, stmt parser.StmtNode, a *analyzeOptions, prepared *PreparedAnalysis) (*OptimizeResult, error) {
	ctx, fallback, err := o.prepareOnlineContext(dbCtx, sql, stmt, a, prepared, nil)
	if err != nil {
		return nil, err
	}
	if fallback {
		return o.analyzeUnsupportedOnline(dbCtx, sql, stmt, a)
	}
	return o.finishPreparedOnlineContext(ctx, sql, prepared)
}

func (o *Optimizer) analyzeUnsupportedOnline(dbCtx *db.DBContext, sql string, stmt parser.StmtNode, a *analyzeOptions) (*OptimizeResult, error) {
	explainSafetyErr := explain.ValidateExplainSQL(sql)
	result, err := o.analyzeASTStmtWithOptions(sql, stmt, dbCtxLanguage(dbCtx), dbCtxCatalog(dbCtx), a, nil)
	if err != nil || result == nil {
		return result, err
	}
	var unsupported []string
	if !supportsExplainAnalysis(stmt) {
		unsupported = []string{fmt.Sprintf("statement type %T does not support connected whole-query what-if analysis", stmt)}
	} else {
		unsupported = []string{fmt.Sprintf("SQL is not eligible for read-only native EXPLAIN execution: %v", explainSafetyErr)}
	}
	evaluation := notEvaluableWhatIfEvaluation(nil, StatusNotEvaluableUnsupported, nil, unsupported)
	result.WhatIf = finalizeCandidateOutcome(nil, collectEvaluationInputs(result.Issues, nil), evaluation, candidateOutcomeState{})
	return result, nil
}

type precollectedExplain struct {
	done   bool
	result *explain.ExplainResult
	err    error
}

func (o *Optimizer) prepareOnlineContext(dbCtx *db.DBContext, sql string, stmt parser.StmtNode, a *analyzeOptions, prepared *PreparedAnalysis, precollected *precollectedExplain) (*AnalyzeContext, bool, error) {
	if stmt == nil {
		return nil, false, fmt.Errorf("analyze prepared SQL: statement is nil")
	}
	explainSafetyErr := explain.ValidateExplainSQL(sql)
	if !supportsExplainAnalysis(stmt) || explainSafetyErr != nil {
		return nil, true, nil
	}

	requestDefault := ""
	if a != nil {
		requestDefault = a.defaultDatabase
	}
	// 1. 准备完整上下文（包含 AST + EXPLAIN + TableInfo + Cost）
	ctx, err := o.prepareExplainContextWithStmtAndExplain(dbCtx, sql, stmt, requestDefault, precollected)
	if err != nil {
		return nil, false, err
	}
	if prepared != nil {
		prepared.onlineContext = ctx
		ctx.completedChecks = prepared.completedChecks
		ctx.EnsureExplainJSON()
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
			return nil, false, e
		}
		ctx.EnabledRules = map[string]bool{}
		for _, n := range rs.Rules {
			ctx.EnabledRules[n] = true
		}
	}

	return ctx, false, nil
}

// collectOnlineMetadata loads table metadata and statistics on the unpinned
// pool for any pending rule check or static-result enrichment that requires
// metadata, before the caller freezes metadata DB access for offline compute.
func (o *Optimizer) collectOnlineMetadata(ctx *AnalyzeContext, prepared *PreparedAnalysis) {
	if ctx == nil || ctx.DBCtx == nil {
		return
	}
	rules := o.registry.executableRules()
	needExplain := false
	needMetadata := prepared.needsMetadataEnrichment()
	for _, rule := range rules {
		requirements, pending := enableRuleChecks(ctx, rule)
		if len(pending) == 0 {
			continue
		}
		if requirements&RequiresExplain != 0 {
			needExplain = true
		}
		if requirements&RequiresMetadata != 0 {
			needMetadata = true
		}
	}
	if needExplain && dbContextErr(ctx.DBCtx) == nil {
		ctx.EnsureExplainJSON()
	}
	if needMetadata && dbContextErr(ctx.DBCtx) == nil {
		ctx.EnsureTableInfos()
	}
}

func (o *Optimizer) hasPendingMetadataOrDynamicRules(a *analyzeOptions, completedChecks map[string]bool) bool {
	probe := &AnalyzeContext{
		RulePolicy:      o.rulePolicy,
		completedChecks: completedChecks,
	}
	if a != nil && a.ruleSet != nil {
		probe.EnabledRules = map[string]bool{}
		for _, n := range a.ruleSet.Rules {
			probe.EnabledRules[n] = true
		}
	}
	if a != nil && a.ruleFilter != nil {
		rs, err := NewRuleSetFromFilter("request", *a.ruleFilter)
		if err != nil {
			return true
		}
		probe.EnabledRules = map[string]bool{}
		for _, n := range rs.Rules {
			probe.EnabledRules[n] = true
		}
	}
	for _, rule := range o.registry.executableRules() {
		requirements, pending := enableRuleChecks(probe, rule)
		if len(pending) > 0 && requirements&(RequiresExplain|RequiresMetadata) != 0 {
			return true
		}
	}
	return false
}

type optimizerSessionScan struct {
	needsOptimizerSession bool
	version               util.MySQLVersion
	dbCtx                 *db.DBContext
	defaultSchema         string
}

func (v *optimizerSessionScan) Enter(node parser.Node) (parser.Node, bool) {
	if v.needsOptimizerSession {
		return node, true
	}
	switch n := node.(type) {
	case *parser.PatternInExpr:
		if n.Sel != nil {
			if !n.Not {
				v.needsOptimizerSession = true
				return node, true
			}
			// MySQL 8.0.17+ supports NOT IN anti-join when both sides are
			// non-null; prefetch session switches unless cached metadata
			// already proves the NOT IN subquery output is nullable.
			if mysqlPatchAtLeast(v.version, 17) && !notInProvablyNullableFromCache(n, v.dbCtx, v.defaultSchema) {
				v.needsOptimizerSession = true
				return node, true
			}
		}
	case *parser.ExistsSubqueryExpr:
		if mysqlPatchAtLeast(v.version, 16) {
			v.needsOptimizerSession = true
			return node, true
		}
	}
	return node, false
}

func (v *optimizerSessionScan) Leave(node parser.Node) (parser.Node, bool) {
	return node, true
}

func mysqlPatchAtLeast(version util.MySQLVersion, patch int) bool {
	return version.IsMySQL() && (version.Major > 8 || (version.Major == 8 && (version.Minor > 0 || version.Patch >= patch)))
}

// stmtNeedsOptimizerSession reports whether stmt may read session-scoped
// @@optimizer_switch or @@SESSION.max_heap_table_size during cost evaluation.
func stmtNeedsOptimizerSession(stmt parser.StmtNode, dbCtx *db.DBContext, defaultSchema string) bool {
	if stmt == nil || dbCtx == nil {
		return false
	}
	scan := optimizerSessionScan{
		version:       dbCtx.Version,
		dbCtx:         dbCtx,
		defaultSchema: defaultSchema,
	}
	stmt.Accept(&scan)
	return scan.needsOptimizerSession
}

// notInProvablyNullableFromCache returns true when cached metadata (zero DB
// I/O) already proves that a NOT IN subquery's selected column can produce
// NULL and no inner WHERE predicate can reject NULLs. In that case MySQL and
// the cost model must keep NULL-aware evaluation and never enter AntiJoin, so
// reading @@optimizer_switch is unnecessary.
func notInProvablyNullableFromCache(inExpr *parser.PatternInExpr, dbCtx *db.DBContext, defaultSchema string) bool {
	if inExpr == nil || !inExpr.Not || inExpr.Sel == nil || dbCtx == nil {
		return false
	}
	inner, ok := inExpr.Sel.Query.(*parser.SelectStmt)
	if !ok || inner == nil || inner.Where != nil || inner.Fields == nil || len(inner.Fields.Fields) != 1 || inner.Fields.Fields[0] == nil {
		return false
	}
	col := parser.ExtractColumn(inner.Fields.Fields[0].Expr)
	if col == nil || inner.From == nil || inner.From.TableRefs == nil {
		return false
	}
	var sources []*parser.TableSource
	collectFromTableSources(inner.From.TableRefs, &sources)
	var matched *parser.TableName
	colTableL := col.Table.L
	for _, src := range sources {
		if src == nil {
			continue
		}
		tn, ok := src.Source.(*parser.TableName)
		if !ok || tn == nil {
			continue
		}
		if colTableL == "" {
			if len(sources) == 1 {
				matched = tn
				break
			}
			continue
		}
		if src.AsName.L != "" {
			if src.AsName.L == colTableL {
				matched = tn
				break
			}
		} else if tn.Name.L == colTableL {
			matched = tn
			break
		}
	}
	if matched == nil {
		return false
	}
	schema := matched.Schema.O
	if schema == "" {
		schema = defaultSchema
	}
	if schema == "" {
		schema = dbCtx.Schema
	}
	if schema == "" {
		return false
	}
	info, ok := dbCtx.GetCachedTableInfo(schema, matched.Name.O)
	if !ok || info == nil {
		return false
	}
	if meta := info.GetColumn(col.Name.L); meta != nil && meta.IsNullable {
		return true
	}
	if stats := info.GetColumnStats(col.Name.L); stats != nil && stats.NullCount > 0 {
		return true
	}
	return false
}

func collectFromTableSources(node parser.ResultSetNode, out *[]*parser.TableSource) {
	if node == nil {
		return
	}
	switch n := node.(type) {
	case *parser.TableSource:
		*out = append(*out, n)
	case *parser.Join:
		collectFromTableSources(n.Left, out)
		collectFromTableSources(n.Right, out)
	}
}

func (o *Optimizer) finishPreparedOnlineContext(ctx *AnalyzeContext, sql string, prepared *PreparedAnalysis) (*OptimizeResult, error) {
	// 2. 运行所有规则（AST + EXPLAIN）
	// 调度器负责兑现规则声明的依赖，避免 EXPLAIN 懒加载结果取决于规则顺序。
	results := runConnectedRules(ctx, o.registry.executableRules())
	if prepared != nil {
		results = append(prepared.enrichStaticResults(ctx), results...)
	}
	opportunities := collectRuleOpportunities(results)

	// 3. 展开结果
	issues := flattenRuleResults(results)

	// 4. 运行后处理器。每个处理器返回替换后的完整集合。
	for _, pp := range o.registry.PostProcessors() {
		issues = pp.Process(ctx, results)
	}

	// 5. 补齐 AST Issue 位置、relation identity 并去重合并
	populateIssueLocations(sql, issues)
	populateIssueRelations(ctx, issues)
	issues = deduplicateIssues(issues)
	applyRulePriorityOverrides(issues, o.rulePolicy.PriorityOverrides)
	applyDiagnosticSeverityPolicy(issues, o.diagnosticPolicy.Severity)

	// 6. 组装结果
	result := &OptimizeResult{
		SQL:            sql,
		Language:       ctx.Language,
		Database:       ctx.Schema,
		Status:         ctx.Status,
		Warnings:       append([]Diagnostic(nil), ctx.Warnings...),
		Unsupported:    append([]Diagnostic(nil), ctx.Unsupported...),
		Issues:         issues,
		NativeExplain:  buildNativeExplainBaseline(ctx),
		TablesAnalyzed: extractRelationRefs(ctx),
	}
	result.RulesUsed = enabledRuleNames(ctx)

	// 7. 在同一内部模型口径下评估整查询的基线与候选方案。
	result.opportunities = opportunities
	result.improvementSeverity = opportunitySeverity(o.diagnosticPolicy.Severity)
	inputs := collectEvaluationInputs(result.Issues, result.opportunities)
	result.WhatIf = computeWhatIfEvaluation(ctx, inputs)
	retainWhatIfSelectedIndexSuggestions(result.Issues, result.WhatIf)
	result.TableStructures = buildTableStructures(ctx)

	if ctx.fetchExplainErr != nil {
		if prepared != nil {
			return result, ctx.fetchExplainErr
		}
		return nil, ctx.fetchExplainErr
	}
	if ctx.fetchTableErr != nil {
		if prepared != nil {
			return result, ctx.fetchTableErr
		}
		return nil, ctx.fetchTableErr
	}

	result.Sort()
	return result, nil
}

func runConnectedRules(ctx *AnalyzeContext, rules []Rule) []*RuleResult {
	var results []*RuleResult
	for _, rule := range rules {
		if ctx.DBCtx != nil && ctx.DBCtx.Context != nil && ctx.DBCtx.Context.Err() != nil {
			break
		}
		requirements, pending := enableRuleChecks(ctx, rule)
		if len(pending) == 0 {
			continue
		}
		if requirements&RequiresExplain != 0 {
			ctx.EnsureExplainJSON()
		}
		if requirements&RequiresMetadata != 0 {
			ctx.EnsureTableInfos()
		}
		results = append(results, rule.Analyze(ctx))
	}
	return results
}

func dbContextErr(dbCtx *db.DBContext) error {
	if dbCtx == nil || dbCtx.Context == nil {
		return nil
	}
	return dbCtx.Context.Err()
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

func (o *Optimizer) prepareExplainContextWithStmt(dbCtx *db.DBContext, sql string, stmt parser.StmtNode, requestDefault string) (*AnalyzeContext, error) {
	return o.prepareExplainContextWithStmtAndExplain(dbCtx, sql, stmt, requestDefault, nil)
}

func (o *Optimizer) prepareExplainContextWithStmtAndExplain(dbCtx *db.DBContext, sql string, stmt parser.StmtNode, requestDefault string, precollected *precollectedExplain) (*AnalyzeContext, error) {
	schema := strings.TrimSpace(requestDefault)
	if schema == "" {
		schema = dbCtx.Schema
	}

	// 2. 创建 TableInfoProvider（用于 VirtualTableBuilder 的 SELECT * 展开）
	provider := newDBTableInfoProvider(dbCtx, schema)

	// 3. 构建 VirtualTable 树并绑定每个物理 relation 的 database。
	vtable, err := explain.NewVirtualTableBuilder().
		WithColumnProvider(provider).
		WithDefaultDatabase(schema).
		WithCanonicalizer(dbCtx.Canonicalizer()).
		BuildVirtualTable(stmt)
	if err != nil {
		return nil, fmt.Errorf("build virtual table failed: %w", err)
	}

	// 4. 准备上下文，按需收集统计信息和 EXPLAIN
	allPhyTables := vtable.AllPhysicalTables()
	ctx := &AnalyzeContext{
		SQL:                  sql,
		Stmt:                 stmt,
		Language:             dbCtx.GetLanguage(),
		Schema:               schema,
		Catalog:              dbCtx.GetLocaleCatalog(),
		VTable:               vtable,
		AllPhyTables:         allPhyTables,
		DBCtx:                dbCtx,
		Status:               AnalysisStatusComplete,
		RulePolicy:           o.rulePolicy,
		OptimizationConfig:   o.optimizationConfig,
		DiagnosticPolicy:     o.diagnosticPolicy.Clone(),
		fetchBaseTableInfoFn: dbCtx.GetTableInfoBase,
	}

	ctx.fetchTableFn = func() (map[relation.Key]*db.TableInfo, error) {
		tableInfos := make(map[relation.Key]*db.TableInfo, len(allPhyTables))
		metadataSeen := make(map[relation.Key]bool, len(allPhyTables))
		var metadataWarnings []Diagnostic
		for _, pt := range allPhyTables {
			if err := dbContextErr(dbCtx); err != nil {
				return tableInfos, err
			}
			key := relationKeyOf(pt)
			if key.Empty() || metadataSeen[key] {
				continue
			}
			metadataSeen[key] = true
			database := pt.Schema.O
			if database == "" {
				database = key.Database
			}
			tableName := pt.GetRealNameO()
			if tableName == "" {
				tableName = key.Table
			}
			info, collectionStatus := collectAnalysisTableInfo(dbCtx, database, tableName)
			if err := dbContextErr(dbCtx); err != nil {
				return tableInfos, err
			}
			if collectionStatus != tableInfoCollectionComplete {
				message := "full relation statistics or samples are unavailable"
				if collectionStatus == tableInfoCollectionUnavailable {
					message = "relation metadata is unavailable"
				}
				metadataWarnings = append(metadataWarnings, Diagnostic{
					Code: "METADATA_UNAVAILABLE", Message: message,
					Database: database, Table: tableName,
				})
			}
			if info != nil {
				tableInfos[key] = info
			}
		}

		if len(metadataWarnings) > 0 {
			ctx.Status = AnalysisStatusPartial
			ctx.Warnings = append(ctx.Warnings, metadataWarnings...)
		}

		status, warnings, unsupported := relationBindingDiagnostics(allPhyTables)
		if status == AnalysisStatusPartial {
			ctx.Status = AnalysisStatusPartial
		}
		ctx.Warnings = append(ctx.Warnings, warnings...)
		ctx.Unsupported = append(ctx.Unsupported, unsupported...)

		return tableInfos, nil
	}

	ctx.fetchExplainFn = func() (*explain.ExplainResult, error) {
		var (
			explainResult *explain.ExplainResult
			err           error
		)
		if precollected != nil && precollected.done {
			explainResult, err = precollected.result, precollected.err
		} else {
			explainResult, err = executeExplainJSON(dbCtx, sql)
		}
		if err != nil {
			return nil, fmt.Errorf("execute EXPLAIN failed: %w", err)
		}

		bindings := vtable.MapToExplain(*explainResult)
		bindingStatus, bindingWarnings, bindingUnsupported := explainBindingDiagnostics(bindings)
		if bindingStatus == AnalysisStatusPartial {
			ctx.Status = AnalysisStatusPartial
		}
		ctx.Warnings = append(ctx.Warnings, bindingWarnings...)
		ctx.Unsupported = append(ctx.Unsupported, bindingUnsupported...)

		ctx.NativeCost = cost.ExplainResultToQueryCost(explainResult)
		ctx.CTE = BuildCTESemantics(vtable, explainResult)

		return explainResult, nil
	}

	return ctx, nil
}

type tableInfoCollectionStatus uint8

const (
	tableInfoCollectionComplete tableInfoCollectionStatus = iota
	tableInfoCollectionPartial
	tableInfoCollectionUnavailable
)

type analysisTableInfoSource interface {
	GetTableInfoForAnalysis(schemaName, tableName string) (*db.TableInfo, error)
	GetCachedTableInfo(schemaName, tableName string) (*db.TableInfo, bool)
	GetTableInfoBase(schemaName, tableName string) (*db.TableInfo, error)
}

func analysisSourceContextErr(source analysisTableInfoSource) error {
	ctxProvider, ok := source.(interface{ GetCtx() context.Context })
	if !ok {
		return nil
	}
	if ctx := ctxProvider.GetCtx(); ctx != nil {
		return ctx.Err()
	}
	return nil
}

// collectAnalysisTableInfo preserves schema evidence when expensive statistics
// or row sampling cannot be collected, without re-triggering sampling on
// fallback.
func collectAnalysisTableInfo(source analysisTableInfoSource, database, table string) (*db.TableInfo, tableInfoCollectionStatus) {
	if source == nil {
		return nil, tableInfoCollectionUnavailable
	}
	if info, err := source.GetTableInfoForAnalysis(database, table); err == nil && info != nil {
		return info, tableInfoCollectionComplete
	} else if errors.Is(err, db.ErrTableNotFound) || analysisSourceContextErr(source) != nil {
		return nil, tableInfoCollectionUnavailable
	}
	if info, ok := source.GetCachedTableInfo(database, table); ok && info != nil {
		return info, tableInfoCollectionPartial
	}
	if info, err := source.GetTableInfoBase(database, table); err == nil && info != nil {
		return info, tableInfoCollectionPartial
	}
	return nil, tableInfoCollectionUnavailable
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
	if err := explain.ValidateExplainSQL(sql); err != nil {
		return nil, fmt.Errorf("validate EXPLAIN FORMAT=JSON SQL: %w: %v", sqlgunyu.ErrExplainUnsupported, err)
	}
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

// extractRelationRefs returns deterministic structured physical relation identities.
func extractRelationRefs(ctx *AnalyzeContext) []RelationRef {
	if ctx == nil {
		return nil
	}
	seen := make(map[relation.Key]bool)
	var relations []RelationRef
	for _, table := range ctx.physicalTables() {
		key := relationKeyOf(table)
		if key.Table == "" || seen[key] {
			continue
		}
		seen[key] = true
		database := table.Schema.O
		if database == "" {
			database = key.Database
		}
		tableName := table.GetRealNameO()
		if tableName == "" {
			tableName = key.Table
		}
		relations = append(relations, RelationRef{Database: database, Table: tableName})
	}
	sort.Slice(relations, func(i, j int) bool {
		if relations[i].Database != relations[j].Database {
			return relations[i].Database < relations[j].Database
		}
		return relations[i].Table < relations[j].Table
	})
	return relations
}

func buildTableStructures(ctx *AnalyzeContext) []TableStructure {
	if ctx == nil {
		return nil
	}
	infos := ctx.PeekTableInfos()
	if len(infos) == 0 {
		return nil
	}
	structures := make([]TableStructure, 0, len(infos))
	for key, info := range infos {
		if info == nil {
			continue
		}
		structures = append(structures, buildTableStructure(key, info))
	}
	sort.Slice(structures, func(i, j int) bool {
		if structures[i].Database != structures[j].Database {
			return structures[i].Database < structures[j].Database
		}
		return structures[i].Table < structures[j].Table
	})
	return structures
}

func buildTableStructure(key relation.Key, info *db.TableInfo) TableStructure {
	database, table := key.Database, key.Table
	if info != nil && info.Meta != nil {
		if info.Meta.Schema != "" {
			database = info.Meta.Schema
		}
		if info.Meta.Name != "" {
			table = info.Meta.Name
		}
	}
	structure := TableStructure{Database: database, Table: table, Status: "UNAVAILABLE"}
	if info == nil {
		structure.Diagnostic = &Diagnostic{
			Code: "TABLE_METADATA_UNAVAILABLE", Message: "table metadata is unavailable",
			Database: database, Table: table,
		}
		return structure
	}
	snapshot := capturePublicTable(database, table, info)
	structure.snapshot = &snapshot
	structure.existingIndexes = captureExistingCatalogIndexes(info)
	structure.CreateTableSQL = info.CreateTableSQL
	if structure.CreateTableSQL != "" {
		structure.Status = "AVAILABLE"
		return structure
	}
	message := info.CreateTableError
	if message == "" {
		message = "SHOW CREATE TABLE definition was not collected"
	}
	structure.Diagnostic = &Diagnostic{
		Code: "TABLE_DEFINITION_UNAVAILABLE", Message: message, Database: database, Table: table,
	}
	return structure
}

func relationBindingDiagnostics(tables []*explain.VirtualTable) (AnalysisStatus, []Diagnostic, []Diagnostic) {
	status := AnalysisStatusComplete
	var unsupported []Diagnostic
	for _, table := range tables {
		if table == nil || !table.IsPhysical() || table.GetSchemaL() != "" {
			continue
		}
		status = AnalysisStatusPartial
		unsupported = append(unsupported, Diagnostic{
			Code: "DATABASE_UNRESOLVED", Message: "physical relation has no bound database",
			Table: table.GetRealNameO(),
		})
	}
	return status, nil, unsupported
}

func explainBindingDiagnostics(bindings []explain.ExplainRelationBinding) (AnalysisStatus, []Diagnostic, []Diagnostic) {
	status := AnalysisStatusComplete
	var warnings []Diagnostic
	var unsupported []Diagnostic
	for _, binding := range bindings {
		if binding.Status == explain.ExplainRelationMapped {
			continue
		}
		status = AnalysisStatusPartial
		diagnostic := Diagnostic{Message: binding.Reason}
		if binding.Relation != nil {
			diagnostic.Database = binding.Relation.DisplayDatabase
			diagnostic.Table = binding.Relation.DisplayTable
		}
		switch binding.Status {
		case explain.ExplainRelationAmbiguous:
			diagnostic.Code = "EXPLAIN_RELATION_AMBIGUOUS"
			unsupported = append(unsupported, diagnostic)
		case explain.ExplainRelationMissing:
			diagnostic.Code = "EXPLAIN_RELATION_MISSING"
			warnings = append(warnings, diagnostic)
		}
	}
	return status, warnings, unsupported
}

func bindIssuesToVirtualTable(issues []*Issue, table *explain.VirtualTable) []*Issue {
	key := relationKeyOf(table)
	if key.Empty() {
		return issues
	}
	identity := table.RelationIdentity()
	database := identity.DisplayDatabase
	if database == "" {
		database = key.Database
	}
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		issue.relationKey = key
		issue.sourceTable = table
		if issue.Database == "" {
			issue.Database = database
		}
		for _, suggestion := range issue.Suggestions {
			if suggestion == nil {
				continue
			}
			suggestion.relationKey = key
			if suggestion.Database == "" {
				suggestion.Database = database
			}
		}
	}
	return issues
}

func populateIssueRelations(ctx *AnalyzeContext, issues []*Issue) {
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		// Preserve occurrence identity before diagnostic deduplication, but only
		// after coordination has processed the original rule-level symptoms.
		annotateJoinIssueIdentity(issue.sourceTable, []*Issue{issue})
		key := relation.Key{}
		if issue.Database != "" {
			key, _ = ctx.relationKeyForName(issue.Database, firstNonEmpty(issue.TableAlias, issue.Table))
		} else {
			for _, name := range []string{issue.TableAlias, issue.Table} {
				if resolved, ok := ctx.relationKeyForName("", name); ok {
					key = resolved
					break
				}
			}
		}
		if !key.Empty() {
			issue.relationKey = key
			issue.Database = ctx.relationIdentity(key).DisplayDatabase
		}
		for _, suggestion := range issue.Suggestions {
			if suggestion == nil {
				continue
			}
			if !key.Empty() {
				suggestion.relationKey = key
			}
			if suggestion.Database == "" {
				suggestion.Database = issue.Database
			}
			if suggestion.Index != nil && suggestion.Index.Schema == "" {
				suggestion.Index.Schema = suggestion.Database
			}
		}
		issue.LocationKey = issue.LocationSignature()
	}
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
	database := strings.ToLower(strings.TrimSpace(s.Database))
	table := strings.ToLower(strings.TrimSpace(s.Table))
	if !s.relationKey.Empty() {
		database = s.relationKey.Database
		table = s.relationKey.Table
	}
	if s.ID != "" {
		return "database:" + database + "|id:" + s.ID
	}
	return "database:" + database + "|table:" + table + "|action:" + s.ActionTypesKey() + "|msg:" + s.Message
}

// getSelectStmt 获取 SELECT 语句（安全转换）
func getSelectStmt(ctx *AnalyzeContext) *parser.SelectStmt {
	if ctx == nil || ctx.Stmt == nil {
		return nil
	}
	sel, _ := ctx.Stmt.(*parser.SelectStmt)
	return sel
}
