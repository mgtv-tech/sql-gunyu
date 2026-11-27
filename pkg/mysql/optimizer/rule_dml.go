package optimizer

import (
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// DMLRule DML 语句审计规则
// 检查 INSERT/UPDATE 是否显式设置自增列、SELECT FOR UPDATE 锁等
type DMLRule struct{}

func (r *DMLRule) Name() string       { return "dml" }
func (r *DMLRule) SubRules() []string { return checkNames(r.Checks()) }

// Checks declares execution dependencies for each selectable check.
func (r *DMLRule) Checks() []RuleCheck {
	return []RuleCheck{
		{Name: "insert_require_columns", Requires: RequiresAST},
		{Name: "insert_autoincrement", Requires: RequiresAST | RequiresMetadata},
		{Name: "lock_update", Requires: RequiresAST},
		{Name: "update_delete_no_where", Requires: RequiresAST},
	}
}
func (r *DMLRule) Requires() AnalyzerRequires { return RequiresAST }

func (r *DMLRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}

	if ctx.IsEnabled("dml.insert_require_columns") {
		result.Issues = append(result.Issues, r.checkInsertRequireColumns(ctx)...)
	}
	if ctx.IsEnabled("dml.insert_autoincrement") {
		result.Issues = append(result.Issues, r.checkInsertAutoIncrement(ctx)...)
	}
	if ctx.IsEnabled("dml.lock_update") {
		result.Issues = append(result.Issues, r.checkLockUpdate(ctx)...)
	}
	if ctx.IsEnabled("dml.update_delete_no_where") {
		result.Issues = append(result.Issues, r.checkUpdateDeleteNoWhere(ctx)...)
	}

	return result
}

// checkInsertRequireColumns 检查 INSERT 是否显式指定目标列
func (r *DMLRule) checkInsertRequireColumns(ctx *AnalyzeContext) []*Issue {
	insertStmt, ok := ctx.Stmt.(*parser.InsertStmt)
	if !ok {
		return nil
	}

	// INSERT ... (col, ...) VALUES/SELECT ...
	// INSERT ... SET col = val, ...
	if len(insertStmt.Columns) > 0 || len(insertStmt.Setlist) > 0 {
		return nil
	}

	tableName := ""
	if insertStmt.Table != nil && insertStmt.Table.TableRefs != nil {
		tableName = extractTableNameFromNode(insertStmt.Table.TableRefs.Left)
	}
	message, messageRef := localized(ctx, OptInsertRequireColsMessage, nil)
	detail, detailRef := localized(ctx, OptInsertRequireColsDetail, nil)
	return []*Issue{{
		ID:          nextIssueID("DML"),
		Source:      SourceAST,
		Category:    IssueCategoryDML,
		Type:        IssueInsertRequireCols,
		Severity:    analysis.SeverityWarning,
		Clause:      "INSERT",
		Table:       tableName,
		ExplainLine: -1,
		Message:     message,
		MessageRef:  messageRef,
		Detail:      detail,
		DetailRef:   detailRef,
	}}
}

// checkInsertAutoIncrement 检查 INSERT/UPDATE 是否显式设置了自增列
func (r *DMLRule) checkInsertAutoIncrement(ctx *AnalyzeContext) []*Issue {
	// 需要 DB 连接来获取表元数据
	if !ctx.HasDB() {
		// 无 DB 连接时，尝试从 TableInfos 获取（Analyze 模式下已预加载）
		if ctx.EnsureTableInfos() == nil {
			return nil
		}
	}

	// 提取列名和表引用
	checkCols := collections.NewSet[string]()
	var tableNode parser.ResultSetNode
	isInsertStmt := false

	switch node := ctx.Stmt.(type) {
	case *parser.InsertStmt:
		isInsertStmt = true
		// INSERT [INTO] tbl_name [(col_name,...)] VALUES (value,...),(...)
		for _, col := range node.Columns {
			checkCols.Add(col.GetColumnNameL())
		}
		// INSERT [INTO] tbl_name SET col_name=value, ...
		for _, assign := range node.Setlist {
			checkCols.Add(assign.Column.GetColumnNameL())
		}
		if node.Table != nil && node.Table.TableRefs != nil {
			tableNode = node.Table.TableRefs.Left
		}
	case *parser.UpdateStmt:
		// UPDATE tbl_name SET col_name = value, ...
		for _, assign := range node.List {
			checkCols.Add(assign.Column.GetColumnNameL())
		}
		if node.TableRefs != nil && node.TableRefs.TableRefs != nil {
			tableNode = node.TableRefs.TableRefs.Left
		}
	default:
		return nil
	}

	// 获取表名
	tableName := extractTableNameFromNode(tableNode)
	if tableName == "" {
		return nil
	}

	key, ok := ctx.relationKeyForName("", tableName)
	if !ok {
		return nil
	}
	tableInfo := ctx.TableInfo(key)
	if tableInfo == nil {
		return nil
	}

	// 查找自增列
	incrCol := tableInfo.GetAutoIncrementColumn()
	if incrCol == nil {
		return nil
	}
	incrColName := incrCol.Name

	// INSERT 且未指定列时，隐含所有列
	if isInsertStmt && checkCols.Len() == 0 {
		for _, colNameL := range tableInfo.GetColumnNamesL() {
			checkCols.Add(colNameL)
		}
	}

	// 检查自增列是否在列列表中
	incrColNameL := strings.ToLower(incrColName)
	if checkCols.Contains(incrColNameL) {
		clause := "UPDATE_SET"
		if isInsertStmt {
			clause = "INSERT"
		}
		args := map[string]any{"Column": incrColName}
		message, messageRef := localized(ctx, OptInsertAutoIncrementMessage, args)
		detail, detailRef := localized(ctx, OptInsertAutoIncrementDetail, args)
		return []*Issue{{
			ID:          nextIssueID("DML"),
			Source:      SourceAST,
			Category:    IssueCategoryDML,
			Type:        IssueInsertAutoIncrement,
			Severity:    analysis.SeverityWarning,
			Clause:      clause,
			Database:    key.Database,
			Table:       tableName,
			Columns:     []string{incrColName},
			ExplainLine: -1,
			Message:     message,
			MessageRef:  messageRef,
			Detail:      detail,
			DetailRef:   detailRef,
		}}
	}

	return nil
}

// checkLockUpdate 检查 SELECT FOR UPDATE
func (r *DMLRule) checkLockUpdate(ctx *AnalyzeContext) []*Issue {
	sel := getSelectStmt(ctx)
	if sel == nil || sel.LockInfo == nil {
		return nil
	}

	lockType := sel.LockInfo.LockType
	if lockType == parser.SelectLockForUpdate ||
		lockType == parser.SelectLockForUpdateNoWait ||
		lockType == parser.SelectLockForUpdateWaitN ||
		lockType == parser.SelectLockForUpdateSkipLocked {
		tableName := extractFirstTableName(sel)
		message, messageRef := localized(ctx, OptLockUpdateMessage, nil)
		detail, detailRef := localized(ctx, OptLockUpdateDetail, nil)
		return []*Issue{{
			ID:          nextIssueID("DML"),
			Source:      SourceAST,
			Category:    IssueCategoryDML,
			Type:        IssueLockUpdate,
			Severity:    analysis.SeverityWarning,
			Clause:      "LOCK",
			Table:       tableName,
			ExplainLine: -1,
			Message:     message,
			MessageRef:  messageRef,
			Detail:      detail,
			DetailRef:   detailRef,
		}}
	}

	return nil
}

// checkUpdateDeleteNoWhere 检查 UPDATE/DELETE 是否缺少 WHERE 条件
func (r *DMLRule) checkUpdateDeleteNoWhere(ctx *AnalyzeContext) []*Issue {
	tableName := ""
	statementType := ""

	switch stmt := ctx.Stmt.(type) {
	case *parser.UpdateStmt:
		if stmt.Where != nil {
			return nil
		}
		statementType = "UPDATE"
		if stmt.TableRefs != nil && stmt.TableRefs.TableRefs != nil {
			tableName = extractTableNameFromNode(stmt.TableRefs.TableRefs)
		}
	case *parser.DeleteStmt:
		if stmt.Where != nil {
			return nil
		}
		statementType = "DELETE"
		if stmt.TableRefs != nil && stmt.TableRefs.TableRefs != nil {
			tableName = extractTableNameFromNode(stmt.TableRefs.TableRefs)
		}
	default:
		return nil
	}

	args := map[string]any{"StatementType": statementType}
	message, messageRef := localized(ctx, OptUpdateDeleteNoWhereMessage, args)
	detail, detailRef := localized(ctx, OptUpdateDeleteNoWhereDetail, args)
	return []*Issue{{
		ID:          nextIssueID("DML"),
		Source:      SourceAST,
		Category:    IssueCategoryDML,
		Type:        IssueUpdateDeleteNoWhere,
		Severity:    analysis.SeverityCritical,
		Clause:      "WHERE",
		Table:       tableName,
		ExplainLine: -1,
		Message:     message,
		MessageRef:  messageRef,
		Detail:      detail,
		DetailRef:   detailRef,
	}}
}
