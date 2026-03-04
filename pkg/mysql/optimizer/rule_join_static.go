package optimizer

import (
	"fmt"
	"sort"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

// JoinStaticRule JOIN 静态分析规则
// 通过 AST 分析 JOIN 相关写法问题（不依赖 EXPLAIN）
type JoinStaticRule struct{ BaseRule }

func (r *JoinStaticRule) Name() string { return "join_static" }
func (r *JoinStaticRule) SubRules() []string {
	return []string{
		"max_table", "no_condition", "cross_schema",
		"where_col_no_alias", "field_no_alias", "field_wildcard",
		"on_op_col", "on_not_index", "on_col_type", "on_col_charset",
	}
}
func (r *JoinStaticRule) Requires() AnalyzerRequires { return RequiresAST }

func (r *JoinStaticRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}

	// 检查 JOIN 表数量
	if ctx.IsEnabled("join_static.max_table") {
		result.Issues = append(result.Issues, r.checkMaxTable(ctx)...)
	}

	// 遍历所有 JOIN 节点进行检查
	joinNodes := r.collectJoinSelects(ctx)
	for _, sel := range joinNodes {
		if ctx.IsEnabled("join_static.cross_schema") {
			result.Issues = append(result.Issues, r.checkCrossSchema(ctx, sel)...)
		}
		if ctx.IsEnabled("join_static.no_condition") {
			result.Issues = append(result.Issues, r.checkNoCondition(ctx, sel)...)
		}
		if ctx.IsEnabled("join_static.where_col_no_alias") {
			result.Issues = append(result.Issues, r.checkWhereColNoAlias(ctx, sel)...)
		}
		if ctx.IsEnabled("join_static.field_no_alias") {
			result.Issues = append(result.Issues, r.checkFieldNoAlias(ctx, sel)...)
		}
		if ctx.IsEnabled("join_static.field_wildcard") {
			result.Issues = append(result.Issues, r.checkFieldWildcard(ctx, sel)...)
		}
		if ctx.IsEnabled("join_static.on_op_col") {
			result.Issues = append(result.Issues, r.checkOnOpCol(ctx, sel)...)
		}

		// DB 依赖检查
		if ctx.HasDB() {
			tables := r.getJoinTableMetas(ctx, sel)
			if ctx.IsEnabled("join_static.on_not_index") {
				result.Issues = append(result.Issues, r.checkOnNotIndex(ctx, sel, tables)...)
			}
			if ctx.IsEnabled("join_static.on_col_type") || ctx.IsEnabled("join_static.on_col_charset") {
				result.Issues = append(result.Issues, r.checkOnColTypeAndCharset(ctx, sel, tables)...)
			}
		}
	}

	return result
}

// checkMaxTable 检查 JOIN 表数量是否超限
func (r *JoinStaticRule) checkMaxTable(ctx *AnalyzeContext) []*Issue {
	count := r.getJoinTableCount(ctx.Stmt)
	maxCount := ctx.Config.MaxJoinTables
	if maxCount <= 0 {
		maxCount = 3
	}
	if count <= maxCount {
		return nil
	}

	lang := ctx.Language
	params := map[string]any{
		"JoinTableCount":    count,
		"MaxJoinTableCount": maxCount,
	}
	return []*Issue{{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategoryJoin,
		Type:        IssueJoinMaxTable,
		Severity:    r.GetSeverity(IssueJoinMaxTable, SeverityWarning),
		Clause:      "JOIN",
		ExplainLine: -1,
		Message:     locale.Localize(lang, OptJoinMaxTableMessage, params),
		Detail:      locale.Localize(lang, OptJoinMaxTableDetail, nil),
	}}
}

// checkCrossSchema 检查 JOIN 是否跨库
func (r *JoinStaticRule) checkCrossSchema(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	if sel == nil || sel.From == nil || sel.From.TableRefs == nil {
		return nil
	}

	schemaSet := make(map[string]string)
	var nodes []parser.ResultSetNode
	nodes = append(nodes, sel.From.TableRefs.Left, sel.From.TableRefs.Right)

	for len(nodes) > 0 {
		node := nodes[0]
		nodes = nodes[1:]
		if node == nil {
			continue
		}

		switch n := node.(type) {
		case *parser.TableSource:
			switch src := n.Source.(type) {
			case *parser.TableName:
				schema := src.Schema.O
				if schema == "" {
					schema = ctx.Schema
				}
				// AST-only 模式下，如果缺少 schema 信息则跳过，不做推断
				if schema == "" {
					continue
				}
				key := strings.ToLower(schema)
				if _, exists := schemaSet[key]; !exists {
					schemaSet[key] = schema
				}
			case *parser.Join:
				nodes = append(nodes, src.Left, src.Right)
			}
		case *parser.Join:
			nodes = append(nodes, n.Left, n.Right)
		}
	}

	if len(schemaSet) <= 1 {
		return nil
	}

	schemas := make([]string, 0, len(schemaSet))
	for _, schema := range schemaSet {
		schemas = append(schemas, schema)
	}
	sort.Strings(schemas)

	lang := ctx.Language
	return []*Issue{{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategoryJoin,
		Type:        IssueJoinCrossSchema,
		Severity:    r.GetSeverity(IssueJoinCrossSchema, SeverityError),
		Clause:      "JOIN",
		Table:       extractFirstTableName(sel),
		ExplainLine: -1,
		Message: locale.Localize(lang, OptJoinCrossSchemaMessage, map[string]any{
			"Schemas": strings.Join(schemas, ", "),
		}),
		Detail: locale.Localize(lang, OptJoinCrossSchemaDetail, nil),
	}}
}

// getJoinTableCount 递归计算 JOIN 表数量
func (r *JoinStaticRule) getJoinTableCount(node parser.Node) int {
	if node == nil {
		return 0
	}
	switch x := node.(type) {
	case *parser.Join:
		return r.getJoinTableCount(x.Left) + r.getJoinTableCount(x.Right)
	case *parser.SelectStmt:
		if x.From == nil {
			return 0
		}
		return r.getJoinTableCount(x.From.TableRefs)
	case *parser.TableSource:
		if x.Source == nil {
			return 0
		}
		switch y := x.Source.(type) {
		case *parser.SelectStmt:
			return r.getJoinTableCount(y)
		case *parser.SubqueryExpr:
			return r.getJoinTableCount(y.Query)
		case *parser.TableName:
			return 1
		case *parser.Join:
			return r.getJoinTableCount(y)
		case *parser.SetOprStmt:
			count := 0
			for _, sel := range y.SelectList.Selects {
				c := r.getJoinTableCount(sel)
				if c > 1 {
					count += c
				}
			}
			return count
		}
	case *parser.InsertStmt:
		count := 0
		if x.Select != nil {
			count += r.getJoinTableCount(x.Select)
		}
		return count
	case *parser.UpdateStmt:
		count := 0
		if x.TableRefs != nil {
			count += r.getJoinTableCount(x.TableRefs.TableRefs)
		}
		return count
	case *parser.DeleteStmt:
		count := 0
		if x.TableRefs != nil {
			count += r.getJoinTableCount(x.TableRefs.TableRefs)
		}
		return count
	}
	return 0
}

// joinSelectVisitor 收集所有包含 JOIN 的 SelectStmt
type joinSelectVisitor struct {
	selects []*parser.SelectStmt
}

func (v *joinSelectVisitor) Enter(node parser.Node) (parser.Node, bool) {
	sel, ok := node.(*parser.SelectStmt)
	if !ok {
		return node, false
	}
	if sel.From == nil {
		return node, false
	}
	if sel.From.TableRefs.Left == nil || sel.From.TableRefs.Right == nil {
		return node, false
	}
	v.selects = append(v.selects, sel)
	return node, false
}

func (v *joinSelectVisitor) Leave(node parser.Node) (parser.Node, bool) {
	return node, true
}

// collectJoinSelects 收集 AST 中所有包含 JOIN 的 SelectStmt
func (r *JoinStaticRule) collectJoinSelects(ctx *AnalyzeContext) []*parser.SelectStmt {
	visitor := &joinSelectVisitor{}
	ctx.Stmt.Accept(visitor)
	return visitor.selects
}

// checkNoCondition 检查 JOIN 是否缺少 ON 条件
func (r *JoinStaticRule) checkNoCondition(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	if sel.From.TableRefs.On != nil || len(sel.From.TableRefs.Using) > 0 {
		return nil
	}

	lang := ctx.Language
	tableName := extractFirstTableName(sel)
	return []*Issue{{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategoryJoin,
		Type:        IssueJoinNoCondition,
		Severity:    r.GetSeverity(IssueJoinNoCondition, SeverityError),
		Clause:      "JOIN_ON",
		Table:       tableName,
		ExplainLine: -1,
		Message:     locale.Localize(lang, OptJoinNoConditionMessage, nil),
		Detail:      locale.Localize(lang, OptJoinNoConditionDetail, nil),
	}}
}

// checkWhereColNoAlias 检查 JOIN ON 条件列是否缺少表别名
func (r *JoinStaticRule) checkWhereColNoAlias(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	if sel.From.TableRefs.On == nil {
		return nil
	}
	tableName := extractFirstTableName(sel)

	visitor := &columnNameVisitor{}
	sel.From.TableRefs.On.Accept(visitor)

	for _, col := range visitor.columns {
		if col.Table.L == "" {
			lang := ctx.Language
			return []*Issue{{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategoryJoin,
				Type:        IssueJoinWhereColNoAlias,
				Severity:    r.GetSeverity(IssueJoinWhereColNoAlias, SeverityNotice),
				Clause:      "JOIN_ON",
				Table:       tableName,
				ExplainLine: -1,
				Message:     locale.Localize(lang, OptJoinWhereColNoAliasMessage, nil),
				Detail:      locale.Localize(lang, OptJoinWhereColNoAliasDetail, nil),
			}}
		}
	}
	return nil
}

// checkFieldNoAlias 检查 JOIN SELECT 字段是否缺少表别名
func (r *JoinStaticRule) checkFieldNoAlias(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	if sel.Fields == nil || len(sel.Fields.Fields) == 0 {
		return nil
	}
	tableName := extractFirstTableName(sel)

	for _, field := range sel.Fields.Fields {
		if field.Expr == nil {
			continue
		}
		col, ok := field.Expr.(*parser.ColumnNameExpr)
		if !ok {
			continue
		}
		if col.Name.Table.L == "" {
			lang := ctx.Language
			return []*Issue{{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategoryJoin,
				Type:        IssueJoinFieldNoAlias,
				Severity:    r.GetSeverity(IssueJoinFieldNoAlias, SeverityNotice),
				Clause:      "SELECT_LIST",
				Table:       tableName,
				ExplainLine: -1,
				Message:     locale.Localize(lang, OptJoinFieldNoAliasMessage, nil),
				Detail:      locale.Localize(lang, OptJoinFieldNoAliasDetail, nil),
			}}
		}
	}
	return nil
}

// checkFieldWildcard 检查 JOIN SELECT 是否使用通配符
func (r *JoinStaticRule) checkFieldWildcard(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	if sel.Fields == nil || len(sel.Fields.Fields) == 0 {
		return nil
	}
	tableName := extractFirstTableName(sel)

	for _, field := range sel.Fields.Fields {
		if field.WildCard != nil {
			lang := ctx.Language
			return []*Issue{{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategoryJoin,
				Type:        IssueJoinFieldWildcard,
				Severity:    r.GetSeverity(IssueJoinFieldWildcard, SeverityNotice),
				Clause:      "SELECT_LIST",
				Table:       tableName,
				ExplainLine: -1,
				Message:     locale.Localize(lang, OptJoinFieldWildcardMessage, nil),
				Detail:      locale.Localize(lang, OptJoinFieldWildcardDetail, nil),
			}}
		}
	}
	return nil
}

// checkOnOpCol 检查 JOIN ON 条件列上是否有运算/函数
func (r *JoinStaticRule) checkOnOpCol(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	if sel.From.TableRefs.On == nil {
		return nil
	}
	tableName := extractFirstTableName(sel)

	visitor := &columnOpVisitor{}
	sel.From.TableRefs.On.Accept(visitor)

	if len(visitor.cols) > 0 {
		lang := ctx.Language
		return []*Issue{{
			ID:          nextIssueID("AST"),
			Source:      SourceAST,
			Category:    IssueCategoryJoin,
			Type:        IssueJoinOnOpCol,
			Severity:    r.GetSeverity(IssueJoinOnOpCol, SeverityWarning),
			Clause:      "JOIN_ON",
			Table:       tableName,
			ExplainLine: -1,
			Message:     locale.Localize(lang, OptJoinOnOpColMessage, nil),
			Detail:      locale.Localize(lang, OptJoinOnOpColDetail, nil),
		}}
	}
	return nil
}

// ==================== DB 依赖检查 ====================

// joinTableMeta JOIN 表元数据
type joinTableMeta struct {
	schema string
	name   string
	info   *tableInfoForJoin
}

// tableInfoForJoin 用于 JOIN 检查的表信息封装
type tableInfoForJoin struct {
	columns    map[string]*columnMetaForJoin // lowercase col name -> meta
	colIndexes map[string]bool               // lowercase col name -> has index
}

// columnMetaForJoin 用于 JOIN 检查的列信息
type columnMetaForJoin struct {
	name             string
	columnType       string
	characterSetName string
}

// joinTableMetas JOIN 表元数据集合
type joinTableMetas struct {
	tables []*joinTableMeta
}

// getTableByCol 根据列名查找表
func (m *joinTableMetas) getTableByCol(col *parser.ColumnName) *joinTableMeta {
	for _, t := range m.tables {
		if col.Schema.L != "" && !strings.EqualFold(col.Schema.L, t.schema) {
			continue
		}
		if col.Table.L != "" && !strings.EqualFold(col.Table.L, t.name) {
			continue
		}
		return t
	}
	return nil
}

// findTablesHaveCol 查找包含指定列的所有表
func (m *joinTableMetas) findTablesHaveCol(col *parser.ColumnName) []*joinTableMeta {
	var tables []*joinTableMeta
	for _, t := range m.tables {
		if col.Schema.L != "" && !strings.EqualFold(col.Schema.L, t.schema) {
			continue
		}
		if col.Table.L != "" && !strings.EqualFold(col.Table.L, t.name) {
			continue
		}
		tables = append(tables, t)
	}
	return tables
}

// getColumn 获取列元数据
func (m *joinTableMetas) getColumn(col *parser.ColumnName) *columnMetaForJoin {
	t := m.getTableByCol(col)
	if t == nil || t.info == nil {
		return nil
	}
	return t.info.columns[col.GetColumnNameL()]
}

// getJoinTableMetas 从 AST 中提取 JOIN 涉及的表元数据
func (r *JoinStaticRule) getJoinTableMetas(ctx *AnalyzeContext, sel *parser.SelectStmt) *joinTableMetas {
	metas := &joinTableMetas{}
	if sel.From == nil || sel.From.TableRefs == nil {
		return metas
	}

	var nodes []parser.ResultSetNode
	nodes = append(nodes, sel.From.TableRefs.Left, sel.From.TableRefs.Right)

	for len(nodes) > 0 {
		n := nodes[0]
		nodes = nodes[1:]
		if n == nil {
			continue
		}
		switch tt := n.(type) {
		case *parser.TableSource:
			tn, ok := tt.Source.(*parser.TableName)
			if !ok {
				continue
			}
			schema := tn.Schema.L
			if schema == "" {
				schema = ctx.Schema
			}
			tableName := tn.Name.L
			tableInfo := ctx.GetTableInfo(tableName)
			if tableInfo == nil {
				// CTE 由调用方单独处理，这里不再隐式解析 CTE 到物理表。
				if ctx.findCTEDef(tableName) != nil {
					tableInfo = nil
				}
				// 尝试通过 DBCtx 获取
				if tableInfo == nil && ctx.DBCtx != nil {
					info, err := ctx.DBCtx.GetTableInfo(schema, tn.Name.O)
					if err == nil && info != nil {
						tableInfo = info
					}
				}
			}
			meta := &joinTableMeta{
				schema: schema,
				name:   tn.Name.O,
			}
			if tableInfo != nil {
				jInfo := &tableInfoForJoin{
					columns:    make(map[string]*columnMetaForJoin),
					colIndexes: make(map[string]bool),
				}
				if tableInfo.Meta != nil {
					for _, col := range tableInfo.Meta.Columns {
						jInfo.columns[strings.ToLower(col.Name)] = &columnMetaForJoin{
							name:             col.Name,
							columnType:       col.ColumnType,
							characterSetName: col.CharacterSetName,
						}
					}
				}
				for colName, indexes := range tableInfo.ColIndexes {
					if len(indexes) > 0 {
						jInfo.colIndexes[colName] = true
					}
				}
				meta.info = jInfo
			}
			metas.tables = append(metas.tables, meta)
		case *parser.Join:
			if tt.Left != nil {
				nodes = append(nodes, tt.Left)
			}
			if tt.Right != nil {
				nodes = append(nodes, tt.Right)
			}
		}
	}
	return metas
}

// checkOnNotIndex 检查 JOIN ON 列是否有索引
func (r *JoinStaticRule) checkOnNotIndex(ctx *AnalyzeContext, sel *parser.SelectStmt, tables *joinTableMetas) []*Issue {
	if sel.From.TableRefs.On == nil && len(sel.From.TableRefs.Using) == 0 {
		return nil
	}

	lang := ctx.Language
	var issues []*Issue

	// 检查 ON 条件中的列
	if sel.From.TableRefs.On != nil {
		visitor := &columnNameVisitor{}
		sel.From.TableRefs.On.Accept(visitor)
		for _, col := range visitor.columns {
			t := tables.getTableByCol(col)
			if t == nil || t.info == nil {
				continue
			}
			colNameL := col.GetColumnNameL()
			if !t.info.colIndexes[colNameL] {
				issues = append(issues, &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategoryJoin,
					Type:        IssueJoinOnNotIndexAST,
					Severity:    r.GetSeverity(IssueJoinOnNotIndexAST, SeverityWarning),
					Clause:      "JOIN_ON",
					Table:       t.name,
					Columns:     []string{col.GetColumnNameO()},
					ExplainLine: -1,
					Message: locale.Localize(lang, OptJoinOnNotIndexASTMessage, map[string]any{
						"Table":  t.name,
						"Column": col.GetColumnNameO(),
					}),
					Detail: locale.Localize(lang, OptJoinOnNotIndexASTDetail, nil),
				})
			}
		}
	}

	// 检查 USING 中的列
	for _, using := range sel.From.TableRefs.Using {
		usingTables := tables.findTablesHaveCol(using)
		for _, t := range usingTables {
			if t.info == nil {
				continue
			}
			colNameL := using.GetColumnNameL()
			if !t.info.colIndexes[colNameL] {
				issues = append(issues, &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategoryJoin,
					Type:        IssueJoinOnNotIndexAST,
					Severity:    r.GetSeverity(IssueJoinOnNotIndexAST, SeverityWarning),
					Clause:      "JOIN_ON",
					Table:       t.name,
					Columns:     []string{using.GetColumnNameO()},
					ExplainLine: -1,
					Message: locale.Localize(lang, OptJoinOnNotIndexASTMessage, map[string]any{
						"Table":  t.name,
						"Column": using.GetColumnNameO(),
					}),
					Detail: locale.Localize(lang, OptJoinOnNotIndexASTDetail, nil),
				})
			}
		}
	}

	return issues
}

// checkOnColTypeAndCharset 检查 JOIN ON 列类型和字符集是否一致
func (r *JoinStaticRule) checkOnColTypeAndCharset(ctx *AnalyzeContext, sel *parser.SelectStmt, tables *joinTableMetas) []*Issue {
	lang := ctx.Language
	tableName := extractFirstTableName(sel)
	var issues []*Issue

	checkColType := ctx.IsEnabled("join_static.on_col_type")
	checkColCharset := ctx.IsEnabled("join_static.on_col_charset")

	// 检查 ON 条件中的 BinaryOperationExpr
	if sel.From.TableRefs.On != nil {
		checkBinaryOp := func(bop *parser.BinaryOperationExpr) {
			if bop.L == nil || bop.R == nil {
				return
			}
			left, ok := bop.L.(*parser.ColumnNameExpr)
			if !ok {
				return
			}
			right, ok := bop.R.(*parser.ColumnNameExpr)
			if !ok {
				return
			}
			leftCol := tables.getColumn(left.Name)
			rightCol := tables.getColumn(right.Name)
			if leftCol == nil || rightCol == nil {
				return
			}

			if checkColType && leftCol.columnType != rightCol.columnType {
				issues = append(issues, &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategoryJoin,
					Type:        IssueJoinOnColTypeMismatch,
					Severity:    r.GetSeverity(IssueJoinOnColTypeMismatch, SeverityWarning),
					Clause:      "JOIN_ON",
					Table:       tableName,
					Columns:     []string{leftCol.name, rightCol.name},
					ExplainLine: -1,
					Message:     locale.Localize(lang, OptJoinOnColTypeMismatchMessage, nil),
					Detail:      locale.Localize(lang, OptJoinOnColTypeMismatchDetail, nil),
				})
			}

			if checkColCharset && leftCol.characterSetName != rightCol.characterSetName {
				issues = append(issues, &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategoryJoin,
					Type:        IssueJoinOnColCharsetMismatch,
					Severity:    r.GetSeverity(IssueJoinOnColCharsetMismatch, SeverityWarning),
					Clause:      "JOIN_ON",
					Table:       tableName,
					Columns:     []string{leftCol.name, rightCol.name},
					ExplainLine: -1,
					Message: locale.Localize(lang, OptJoinOnColCharsetMismatchMessage, map[string]any{
						"Columns": fmt.Sprintf("%s and %s", leftCol.name, rightCol.name),
					}),
					Detail: locale.Localize(lang, OptJoinOnColCharsetMismatchDetail, nil),
				})
			}
		}

		exprVisitor := &exprNodeVisitor{
			checkFunc: func(node parser.ExprNode) bool {
				bop, ok := node.(*parser.BinaryOperationExpr)
				if ok {
					checkBinaryOp(bop)
				}
				return false
			},
		}
		sel.From.TableRefs.On.Accept(exprVisitor)
	}

	// 检查 USING 中的列
	for _, using := range sel.From.TableRefs.Using {
		usingTables := tables.findTablesHaveCol(using)
		tp := ""
		charset := ""
		charsetCol := ""
		for _, t := range usingTables {
			if t.info == nil {
				continue
			}
			colNameL := using.GetColumnNameL()
			col := t.info.columns[colNameL]
			if col == nil {
				continue
			}
			if checkColType {
				if tp != "" && tp != col.columnType {
					issues = append(issues, &Issue{
						ID:          nextIssueID("AST"),
						Source:      SourceAST,
						Category:    IssueCategoryJoin,
						Type:        IssueJoinOnColTypeMismatch,
						Severity:    r.GetSeverity(IssueJoinOnColTypeMismatch, SeverityWarning),
						Clause:      "JOIN_ON",
						Table:       t.name,
						Columns:     []string{using.GetColumnNameO()},
						ExplainLine: -1,
						Message:     locale.Localize(lang, OptJoinOnColTypeMismatchMessage, nil),
						Detail:      locale.Localize(lang, OptJoinOnColTypeMismatchDetail, nil),
					})
					break
				}
				tp = col.columnType
			}
			if checkColCharset {
				curCharset := col.characterSetName
				if charset != "" && charset != curCharset {
					issues = append(issues, &Issue{
						ID:          nextIssueID("AST"),
						Source:      SourceAST,
						Category:    IssueCategoryJoin,
						Type:        IssueJoinOnColCharsetMismatch,
						Severity:    r.GetSeverity(IssueJoinOnColCharsetMismatch, SeverityWarning),
						Clause:      "JOIN_ON",
						Table:       t.name,
						Columns:     []string{col.name, charsetCol},
						ExplainLine: -1,
						Message: locale.Localize(lang, OptJoinOnColCharsetMismatchMessage, map[string]any{
							"Columns": fmt.Sprintf("%s and %s", col.name, charsetCol),
						}),
						Detail: locale.Localize(lang, OptJoinOnColCharsetMismatchDetail, nil),
					})
					break
				}
				charset = curCharset
				charsetCol = col.name
			}
		}
	}
	return issues
}

// columnNameVisitor 收集所有 ColumnName
type columnNameVisitor struct {
	columns []*parser.ColumnName
}

func (v *columnNameVisitor) Enter(node parser.Node) (parser.Node, bool) {
	if col, ok := node.(*parser.ColumnNameExpr); ok {
		v.columns = append(v.columns, col.Name)
	}
	return node, false
}

func (v *columnNameVisitor) Leave(node parser.Node) (parser.Node, bool) {
	return node, true
}

// columnOpVisitor 检测列上的运算/函数
type columnOpVisitor struct {
	cols []*parser.ColumnNameExpr
}

func (v *columnOpVisitor) Enter(node parser.Node) (parser.Node, bool) {
	switch stmt := node.(type) {
	case *parser.FuncCallExpr:
		for _, arg := range stmt.Args {
			col, ok := arg.(*parser.ColumnNameExpr)
			if ok {
				v.cols = append(v.cols, col)
			}
		}
	case *parser.BinaryOperationExpr:
		if isFuncOrOp(stmt) {
			if col, ok := stmt.L.(*parser.ColumnNameExpr); ok {
				v.cols = append(v.cols, col)
			}
			if col, ok := stmt.R.(*parser.ColumnNameExpr); ok {
				v.cols = append(v.cols, col)
			}
		}
	case *parser.UnaryOperationExpr:
		if col, ok := stmt.V.(*parser.ColumnNameExpr); ok {
			v.cols = append(v.cols, col)
		}
	}
	return node, false
}

func (v *columnOpVisitor) Leave(node parser.Node) (parser.Node, bool) {
	return node, true
}

// exprNodeVisitor 遍历表达式节点
type exprNodeVisitor struct {
	checkFunc func(node parser.ExprNode) bool
}

func (v *exprNodeVisitor) Enter(node parser.Node) (parser.Node, bool) {
	if expr, ok := node.(parser.ExprNode); ok {
		if v.checkFunc != nil {
			return node, v.checkFunc(expr)
		}
	}
	return node, false
}

func (v *exprNodeVisitor) Leave(node parser.Node) (parser.Node, bool) {
	return node, true
}
