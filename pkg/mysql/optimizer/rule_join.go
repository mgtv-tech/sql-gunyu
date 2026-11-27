package optimizer

import (
	"fmt"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// JoinRule JOIN 规则
// 通过 EXPLAIN 结果分析 JOIN 相关问题，并生成索引建议
type JoinRule struct{}

type joinAnalysisTarget struct {
	table       *explain.VirtualTable
	explainLine int
}

func (r *JoinRule) Name() string       { return "join" }
func (r *JoinRule) SubRules() []string { return checkNames(r.Checks()) }

// Checks declares execution dependencies for each selectable check.
func (r *JoinRule) Checks() []RuleCheck {
	return []RuleCheck{
		{Name: "full_scan", Requires: RequiresExplain | RequiresMetadata},
		{Name: "driver_table", Requires: RequiresExplain | RequiresMetadata},
		{Name: "buffer", Requires: RequiresExplain | RequiresMetadata},
		{Name: "no_index", Requires: RequiresExplain | RequiresMetadata},
	}
}
func (r *JoinRule) Requires() AnalyzerRequires { return RequiresExplain }

func (r *JoinRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	if ctx.VTable == nil || ctx.EnsureExplainJSON() == nil || ctx.EnsureExplainJSON().QueryBlock == nil {
		return &RuleResult{Rule: r.Name()}
	}

	allTables := collectJoinAnalyzableTables(ctx.VTable)
	if len(allTables) <= 1 {
		return &RuleResult{Rule: r.Name()}
	}

	targets, explainedTables := orderJoinAnalysisTargets(allTables, explain.GetExplainJoinOrder(ctx.EnsureExplainJSON()))
	if len(targets) == 0 {
		return &RuleResult{Rule: r.Name()}
	}
	if len(explainedTables) == 0 {
		explainedTables = allTables
	}

	result := &RuleResult{Rule: r.Name()}

	// Inspect both join sides: an index may enable an alternative join order.
	// Coverage findings do not establish physical roles or repeated scan work.
	for _, target := range targets {
		pt := target.table
		if pt.TableAccess == nil {
			continue
		}
		if !virtualTableSupportsIndexDDL(ctx, pt) {
			continue
		}

		var joinBufferIssues []*Issue
		if ctx.IsEnabled("join.buffer") {
			joinBufferIssues = bindIssuesToVirtualTable(r.checkJoinBuffer(ctx, pt, target.explainLine), pt)
			annotateJoinIssueIdentity(pt, joinBufferIssues)
			result.Issues = append(result.Issues, joinBufferIssues...)
		}

		// checkJoinIndex + 内联索引建议
		var joinIssues []*Issue
		if ctx.IsEnabled("join.no_index") {
			joinIssues = bindIssuesToVirtualTable(r.checkJoinIndex(ctx, pt, target.explainLine), pt)
			annotateJoinIssueIdentity(pt, joinIssues)
			result.Issues = append(result.Issues, joinIssues...)
			for _, issue := range joinIssues {
				if issue.Type == IssueJoinNoIndex && len(issue.Columns) > 0 {
					sugs := simpleIndexSuggestion(ctx, issue.Table, issue)
					sugs = append(sugs, joinPatternSuggestions(ctx, pt, issue, sugs)...)
					issue.Suggestions = append(issue.Suggestions, sugs...)
				}
			}
		}
		if ctx.IsEnabled("join.full_scan") {
			fullScanIssues := bindIssuesToVirtualTable(r.checkJoinType(ctx, pt, target.explainLine), pt)
			annotateJoinIssueIdentity(pt, fullScanIssues)
			result.Issues = append(result.Issues, fullScanIssues...)
		}
		result.joinAssessments = append(result.joinAssessments, assessJoinInput(ctx, pt, joinIssues))
	}

	// 检查驱动表选择
	if ctx.IsEnabled("join.driver_table") && len(explainedTables) > 1 {
		driverIssues := bindIssuesToVirtualTable(r.checkDriverTable(ctx, explainedTables), explainedTables[0])
		annotateJoinIssueIdentity(explainedTables[0], driverIssues)
		result.Issues = append(result.Issues, driverIssues...)
	}
	return result
}

func orderJoinAnalysisTargets(allTables []*explain.VirtualTable, joinOrder []string) ([]joinAnalysisTarget, []*explain.VirtualTable) {
	if len(allTables) == 0 {
		return nil, nil
	}

	used := make([]bool, len(allTables))
	targets := make([]joinAnalysisTarget, 0, len(allTables))
	explainedTables := make([]*explain.VirtualTable, 0, len(joinOrder))

	for pos, name := range joinOrder {
		idx := findJoinTableByExplainName(allTables, used, name)
		if idx < 0 {
			continue
		}
		used[idx] = true
		targets = append(targets, joinAnalysisTarget{
			table:       allTables[idx],
			explainLine: pos + 1,
		})
		explainedTables = append(explainedTables, allTables[idx])
	}

	for i, pt := range allTables {
		if used[i] {
			continue
		}
		targets = append(targets, joinAnalysisTarget{
			table:       pt,
			explainLine: -1,
		})
	}

	return targets, explainedTables
}

func findJoinTableByExplainName(allTables []*explain.VirtualTable, used []bool, name string) int {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return -1
	}
	for i, pt := range allTables {
		if used[i] || pt == nil {
			continue
		}
		for _, candidate := range joinLookupNames(pt) {
			if candidate == name {
				return i
			}
		}
	}
	return -1
}

// checkJoinType JOIN 类型检查
func (r *JoinRule) checkJoinType(ctx *AnalyzeContext, pt *explain.VirtualTable, idx int) []*Issue {
	if !virtualTableSupportsIndexDDL(ctx, pt) {
		return nil
	}
	ta := pt.TableAccess
	if !ta.AccessIsAll() && !ta.AccessIsIndex() {
		return nil
	}
	tableName := pt.GetRealNameO()
	tableRows := int64(0)
	if tableInfo := ctx.TableInfoOf(pt); tableInfo != nil {
		tableRows = tableInfo.GetTableRows()
	}
	severity := joinFullScanSeverity(ctx, ta.RowsExaminedPerScan, tableRows)

	return []*Issue{{
		ID:          nextIssueID("EXP"),
		Source:      SourceExplain,
		Category:    IssueCategoryJoin,
		Type:        IssueJoinFullScan,
		Severity:    severity,
		Clause:      "JOIN",
		Table:       tableName,
		ExplainLine: idx,
		Message: ctx.Localize(OptJoinFullScanMessage, map[string]any{
			"Table": tableName, "AccessType": ta.AccessType, "Rows": ta.RowsExaminedPerScan,
		}),
		MessageRef: NewMessageRef(OptJoinFullScanMessage, map[string]any{
			"Table": tableName, "AccessType": ta.AccessType, "Rows": ta.RowsExaminedPerScan,
		}),
		Detail:     ctx.Localize(OptJoinFullScanDetail, nil),
		DetailRef:  NewMessageRef(OptJoinFullScanDetail, nil),
		AccessType: ta.AccessType,
		Rows:       ta.RowsExaminedPerScan,
		Filtered:   ta.Filtered,
	}}
}

// checkDriverTable 驱动表选择检测
func (r *JoinRule) checkDriverTable(ctx *AnalyzeContext, tables []*explain.VirtualTable) []*Issue {
	tables = indexableJoinTables(ctx, tables)
	if len(tables) < 2 {
		return nil
	}

	driver := tables[0]
	if driver.TableAccess == nil {
		return nil
	}
	driverRows := driver.TableAccess.RowsExaminedPerScan

	// 检查是否有被驱动表行数远小于驱动表
	for i := 1; i < len(tables); i++ {
		inner := tables[i]
		if inner.TableAccess == nil {
			continue
		}

		innerTotalRows := int64(0)
		if innerInfo := ctx.TableInfoOf(inner); innerInfo != nil {
			innerTotalRows = innerInfo.GetTableRows()
		}
		// CTE 由调用方显式处理：无物理表元信息时退化使用 EXPLAIN 估计行数。
		if innerTotalRows <= 0 && inner.IsCTERef() && inner.TableAccess != nil &&
			ctx.GetCTEExecutionModeForRef(inner) != CTEExecInlined {
			innerTotalRows = inner.TableAccess.RowsExaminedPerScan
		}
		if innerTotalRows <= 0 {
			continue
		}

		if float64(driverRows) > float64(innerTotalRows)*ctx.rulePolicy().DriverTableRowRatio {
			driverName := driver.GetRealNameO()
			innerName := inner.GetRealNameO()
			ratio := fmt.Sprintf("%.1f", float64(driverRows)/float64(innerTotalRows))
			return []*Issue{{
				ID:       nextIssueID("EXP"),
				Source:   SourceExplain,
				Category: IssueCategoryJoin,
				Type:     IssueBadDriverTable,
				Severity: analysis.SeverityWarning,
				Clause:   "JOIN_ORDER",
				Table:    driverName,
				Message: ctx.Localize(OptBadDriverTableMessage, map[string]any{
					"Driver": driverName, "DriverRows": driverRows,
					"Inner": innerName, "InnerRows": innerTotalRows,
				}),
				MessageRef: NewMessageRef(OptBadDriverTableMessage, map[string]any{
					"Driver": driverName, "DriverRows": driverRows,
					"Inner": innerName, "InnerRows": innerTotalRows,
				}),
				Detail: ctx.Localize(OptBadDriverTableDetail, map[string]any{
					"Ratio": ratio,
				}),
				DetailRef: NewMessageRef(OptBadDriverTableDetail, map[string]any{
					"Ratio": ratio,
				}),
				Rows: driverRows,
			}}
		}
	}
	return nil
}

// checkJoinBuffer JOIN 缓冲区使用检测
func (r *JoinRule) checkJoinBuffer(ctx *AnalyzeContext, pt *explain.VirtualTable, idx int) []*Issue {
	if !virtualTableSupportsIndexDDL(ctx, pt) {
		return nil
	}
	ta := pt.TableAccess
	if ta.UsingJoinBuffer == "" {
		return nil
	}
	tableName := pt.GetRealNameO()
	return []*Issue{{
		ID:          nextIssueID("EXP"),
		Source:      SourceExplain,
		Category:    IssueCategoryJoin,
		Type:        IssueJoinBufferUsed,
		Severity:    analysis.SeverityWarning,
		Clause:      "JOIN",
		Table:       tableName,
		ExplainLine: idx,
		Message: ctx.Localize(OptJoinBufferMessage, map[string]any{
			"Table": tableName, "Buffer": ta.UsingJoinBuffer,
		}),
		MessageRef: NewMessageRef(OptJoinBufferMessage, map[string]any{
			"Table": tableName, "Buffer": ta.UsingJoinBuffer,
		}),
		Detail:     ctx.Localize(OptJoinBufferDetail, nil),
		DetailRef:  NewMessageRef(OptJoinBufferDetail, nil),
		AccessType: ta.AccessType,
		Extra:      fmt.Sprintf("Using join buffer (%s)", ta.UsingJoinBuffer),
		Rows:       ta.RowsExaminedPerScan,
	}}
}

// checkJoinIndex checks lookup-key index coverage independently of join roles.
// Group keys by JoinID so separate join clauses retain separate candidates.
func (r *JoinRule) checkJoinIndex(ctx *AnalyzeContext, pt *explain.VirtualTable, idx int) []*Issue {
	if !virtualTableSupportsIndexDDL(ctx, pt) {
		return nil
	}
	if pt.IsCTERef() {
		switch ctx.GetCTEExecutionModeForRef(pt) {
		case CTEExecMaterialized, CTEExecRecursiveMaterialized, CTEExecUnknown:
			return r.checkJoinIndexForCTERef(ctx, pt, idx)
		case CTEExecInlined:
			// 内联后按普通表映射规则继续检查
		}
	}

	ta := pt.TableAccess

	if ta == nil || ta.AccessType == "" {
		return nil
	}

	// 按 JoinID 分组收集 JOIN 条件列
	type joinGroup struct {
		tableL    string
		tableO    string
		tableInfo *db.TableInfo
		cols      []string
	}
	groupMap := make(map[string]*joinGroup)
	var groupOrder []string

	lookupFields := pt.JoinLookupFields
	if lookupFields == nil {
		// Compatibility for tests and callers that construct VirtualTable
		// manually without the builder's predicate classification.
		lookupFields = pt.JoinFields
	}
	if lookupFields != nil {
		for _, f := range lookupFields.All() {
			if f.Column == nil {
				continue
			}
			if !joinFieldBelongsToVirtualTable(pt, f.Column) {
				continue
			}

			resolved := r.resolveJoinTarget(ctx, pt, f.Column)
			if resolved == nil || resolved.tableInfo == nil {
				continue
			}
			if !tableSupportsIndexDDL(resolved.tableInfo) {
				continue
			}

			groupKey := fmt.Sprintf("%s|%d", resolved.tableNameL, f.JoinID)
			if _, ok := groupMap[groupKey]; !ok {
				groupMap[groupKey] = &joinGroup{
					tableL:    resolved.tableNameL,
					tableO:    resolved.tableNameO,
					tableInfo: resolved.tableInfo,
				}
				groupOrder = append(groupOrder, groupKey)
			}
			groupMap[groupKey].cols = append(groupMap[groupKey].cols, resolved.columnNameO)
		}
	}

	if len(groupMap) == 0 {
		return nil
	}
	var issues []*Issue
	type joinCandidate struct {
		tableL    string
		tableO    string
		tableInfo *db.TableInfo
		cols      []string
	}
	candidates := make([]joinCandidate, 0, len(groupOrder))
	seenCols := make(map[string]bool, len(groupOrder))

	for _, key := range groupOrder {
		g := groupMap[key]
		cols := sanitizeIndexColumns(g.cols)
		if len(cols) == 0 {
			continue
		}
		colsKey := g.tableL + "|" + joinColumnsKey(cols)
		if seenCols[colsKey] {
			continue
		}
		seenCols[colsKey] = true
		candidates = append(candidates, joinCandidate{
			tableL:    g.tableL,
			tableO:    g.tableO,
			tableInfo: g.tableInfo,
			cols:      cols,
		})
	}

	// 前缀覆盖去重：保留最长索引，过滤其前缀候选
	sort.SliceStable(candidates, func(i, j int) bool {
		return len(candidates[i].cols) > len(candidates[j].cols)
	})
	selected := make([]joinCandidate, 0, len(candidates))
	for _, c := range candidates {
		covered := false
		for _, kept := range selected {
			if c.tableL == kept.tableL && isJoinColumnsPrefix(c.cols, kept.cols) {
				covered = true
				break
			}
		}
		if covered {
			continue
		}
		selected = append(selected, c)
	}

	for _, c := range selected {
		cols := c.cols
		uncoverCols := joinColumnsUnCoveredByIndex(c.tableInfo, cols)
		if len(uncoverCols) == 0 {
			continue
		}

		issue := &Issue{
			ID:          nextIssueID("EXP"),
			Source:      SourceExplain,
			Category:    IssueCategoryJoin,
			Type:        IssueJoinNoIndex,
			Severity:    analysis.SeverityError,
			Clause:      "JOIN_ON",
			Table:       c.tableO,
			Columns:     uncoverCols,
			ExplainLine: idx,
			ExprSQL:     strings.Join(cols, ", "),
			Message: ctx.Localize(OptJoinNoIndexMessage, map[string]any{
				"Table": c.tableO, "Columns": strings.Join(uncoverCols, ", "),
			}),
			MessageRef: NewMessageRef(OptJoinNoIndexMessage, map[string]any{
				"Table": c.tableO, "Columns": strings.Join(uncoverCols, ", "),
			}),
			Detail:     ctx.Localize(OptJoinNoIndexDetail, nil),
			DetailRef:  NewMessageRef(OptJoinNoIndexDetail, nil),
			AccessType: ta.AccessType,
			Rows:       ta.RowsExaminedPerScan,
		}

		if !ta.AccessIsAll() || len(ta.Keys) > 0 {
			// 没有索引，但是不是全表扫描，这种可能只是减少了join路径，优先级低
			issue.Severity = analysis.SeverityWarning
		}

		issues = append(issues, issue)
	}

	return issues
}

func indexableJoinTables(ctx *AnalyzeContext, tables []*explain.VirtualTable) []*explain.VirtualTable {
	if len(tables) == 0 {
		return nil
	}
	filtered := make([]*explain.VirtualTable, 0, len(tables))
	for _, table := range tables {
		if virtualTableSupportsIndexDDL(ctx, table) {
			filtered = append(filtered, table)
		}
	}
	return filtered
}

// checkJoinIndexForCTERef CTE 引用的 JOIN 索引检测
// CTE 物化临时表是外层 JOIN 的实际操作对象，物理表索引不影响外层 JOIN。
// - 若 MySQL 已创建 auto_key（access_type=ref 等）：外层 JOIN 已优化，无需报告
// - 若 access_type=ALL 且无 key：报告 CTE 级别的问题，不建议在内部物理表加索引
func (r *JoinRule) checkJoinIndexForCTERef(ctx *AnalyzeContext, pt *explain.VirtualTable, idx int) []*Issue {
	ta := pt.TableAccess
	if ta == nil || ta.AccessType == "" {
		return nil
	}

	// CTE 已有 auto_key 或非 ALL 访问：外层 JOIN 已优化
	if !ta.AccessIsAll() || len(ta.Keys) > 0 {
		return nil
	}

	// CTE 物化表 ALL 扫描且无 key：报告 CTE 级别问题
	cteName := pt.GetNameO()
	if cteName == "" {
		cteName = pt.GetRealNameO()
	}
	return []*Issue{{
		ID:          nextIssueID("EXP"),
		Source:      SourceExplain,
		Category:    IssueCategoryJoin,
		Type:        IssueJoinCTEFullScan,
		Severity:    analysis.SeverityWarning,
		Clause:      "JOIN_ON",
		Table:       cteName,
		ExplainLine: idx,
		Message: ctx.Localize(OptJoinCTEFullScanMessage, map[string]any{
			"CTE": cteName, "AccessType": ta.AccessType, "Rows": ta.RowsExaminedPerScan,
		}),
		MessageRef: NewMessageRef(OptJoinCTEFullScanMessage, map[string]any{
			"CTE": cteName, "AccessType": ta.AccessType, "Rows": ta.RowsExaminedPerScan,
		}),
		Detail:     ctx.Localize(OptJoinCTEFullScanDetail, nil),
		DetailRef:  NewMessageRef(OptJoinCTEFullScanDetail, nil),
		AccessType: ta.AccessType,
		Rows:       ta.RowsExaminedPerScan,
	}}
}

type resolvedJoinTarget struct {
	tableInfo   *db.TableInfo
	tableNameL  string
	tableNameO  string
	columnNameL string
	columnNameO string
}

func (r *JoinRule) resolveJoinTarget(ctx *AnalyzeContext, pt *explain.VirtualTable, col *parser.ColumnName) *resolvedJoinTarget {
	if ctx == nil || pt == nil || col == nil {
		return nil
	}

	if pt.IsCTERef() {
		candidates := []string{
			col.GetOriginalTableNameL(),
			col.GetResolvedPhysicalTableNameL(),
			pt.GetNameL(),
			pt.GetRealNameL(),
		}
		seen := make(map[string]bool, len(candidates))
		for _, tableL := range candidates {
			tableL = strings.ToLower(strings.TrimSpace(tableL))
			if tableL == "" || seen[tableL] {
				continue
			}
			seen[tableL] = true
			ti, resolvedColL := ctx.ResolveCTEColumnToPhysical(tableL, col.GetColumnNameL())
			if ti == nil || resolvedColL == "" {
				continue
			}
			tableNameL, tableNameO := tableInfoName(ctx, ti)
			if tableNameL == "" {
				continue
			}
			return &resolvedJoinTarget{
				tableInfo:   ti,
				tableNameL:  tableNameL,
				tableNameO:  tableNameO,
				columnNameL: strings.ToLower(resolvedColL),
				columnNameO: resolvedColL,
			}
		}
	}

	tableNameL := pt.GetRealNameL()
	if tableNameL == "" {
		return nil
	}
	ti := ctx.TableInfoOf(pt)
	if ti == nil {
		return nil
	}
	tableNameL, tableNameO := tableInfoName(ctx, ti)
	if tableNameL == "" {
		return nil
	}
	colL := strings.ToLower(col.GetColumnNameL())
	colO := col.GetColumnNameO()
	if colO == "" {
		colO = col.GetColumnNameL()
	}
	return &resolvedJoinTarget{
		tableInfo:   ti,
		tableNameL:  tableNameL,
		tableNameO:  tableNameO,
		columnNameL: colL,
		columnNameO: colO,
	}
}

func tableInfoName(ctx *AnalyzeContext, ti *db.TableInfo) (string, string) {
	if ti == nil {
		return "", ""
	}
	if tableName := ti.GetTableName(); tableName != "" {
		return ti.GetTableNameL(), tableName
	}
	if ctx != nil {
		for key, tableInfo := range ctx.EnsureTableInfos() {
			if tableInfo == ti {
				return key.Table, firstNonEmpty(ti.GetTableName(), key.Table)
			}
		}
	}
	return "", ""
}

func joinFieldBelongsToVirtualTable(pt *explain.VirtualTable, col *parser.ColumnName) bool {
	if pt == nil || col == nil {
		return false
	}

	tableNames := map[string]bool{}
	for _, name := range []string{pt.GetNameL(), pt.GetAsNameL(), pt.GetRealNameL()} {
		if name != "" {
			tableNames[strings.ToLower(name)] = true
		}
	}
	if pt.IsCTERef() && pt.CTERef != nil {
		for _, name := range []string{pt.CTERef.GetNameL(), pt.CTERef.GetRealNameL()} {
			if name != "" {
				tableNames[strings.ToLower(name)] = true
			}
		}
	}

	for _, name := range []string{
		col.GetResolvedPhysicalTableNameL(),
		col.GetOriginalTableNameL(),
	} {
		if name != "" && tableNames[strings.ToLower(name)] {
			return true
		}
	}
	return false
}

func collectJoinAnalyzableTables(root *explain.VirtualTable) []*explain.VirtualTable {
	if root == nil {
		return nil
	}

	seen := make(map[*explain.VirtualTable]bool)
	var tables []*explain.VirtualTable
	root.Walk(func(vt *explain.VirtualTable) bool {
		if vt == nil || seen[vt] || vt.TableAccess == nil {
			return true
		}
		if vt.IsPhysical() || vt.IsCTERef() {
			seen[vt] = true
			tables = append(tables, vt)
		}
		return true
	})
	return tables
}

func joinLookupNames(vt *explain.VirtualTable) []string {
	if vt == nil {
		return nil
	}
	names := []string{
		vt.GetAsNameL(),
		vt.GetRealNameL(),
	}
	if vt.TableAccess != nil {
		names = append(names, strings.ToLower(vt.TableAccess.TableName))
	}
	if vt.IsCTERef() && vt.CTERef != nil {
		names = append(names, vt.CTERef.GetNameL(), vt.CTERef.GetRealNameL())
	}

	result := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		result = append(result, name)
	}
	return result
}

func joinColumnsKey(cols []string) string {
	if len(cols) == 0 {
		return ""
	}
	var b strings.Builder
	for i, col := range cols {
		if i > 0 {
			_ = b.WriteByte('\x1f')
		}
		b.WriteString(strings.ToLower(strings.TrimSpace(col)))
	}
	return b.String()
}

func isJoinColumnsPrefix(shortCols, longCols []string) bool {
	if len(shortCols) > len(longCols) {
		return false
	}
	for i := range shortCols {
		if !strings.EqualFold(strings.TrimSpace(shortCols[i]), strings.TrimSpace(longCols[i])) {
			return false
		}
	}
	return true
}

func joinColumnsUnCoveredByIndex(tableInfo *db.TableInfo, cols []string) []string {
	if tableInfo == nil || len(cols) == 0 {
		return cols
	}

	joinSet := make(map[string]struct{}, len(cols))
	for _, col := range cols {
		col = strings.ToLower(strings.TrimSpace(col))
		if col != "" {
			joinSet[col] = struct{}{}
		}
	}
	if len(joinSet) == 0 {
		return nil
	}

	indexes := make(map[*db.TableIndexInfo]struct{})
	for _, idx := range tableInfo.Indexes {
		indexes[idx] = struct{}{}
	}
	for col := range joinSet {
		for _, idx := range tableInfo.GetIndexesByFirstCol(col) {
			indexes[idx] = struct{}{}
		}
		for _, idx := range tableInfo.GetIndexesByCol(col) {
			indexes[idx] = struct{}{}
		}
	}

	for idx := range indexes {
		if idx == nil || idx.Meta == nil || len(idx.Meta.Columns) < len(joinSet) {
			continue
		}
		prefix := make(map[string]struct{}, len(joinSet))
		valid := true
		for _, idxCol := range idx.Meta.Columns[:len(joinSet)] {
			if idxCol == nil {
				valid = false
				break
			}
			col := strings.ToLower(strings.TrimSpace(idxCol.ColumnNameL))
			if _, ok := joinSet[col]; !ok {
				valid = false
				break
			}
			prefix[col] = struct{}{}
		}
		if valid && len(prefix) == len(joinSet) {
			return nil
		}
	}
	// A lookup index must cover the complete equality key in its leading prefix.
	// Separate single-column indexes cannot represent one composite lookup key.
	return append([]string(nil), cols...)
}
