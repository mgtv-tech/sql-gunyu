package optimizer

import (
	"fmt"
	"strings"

	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
)

// simpleIndexSuggestion 基于 issue 列信息生成简单索引建议
func simpleIndexSuggestion(ctx *AnalyzeContext, tableName string, issue *Issue) []*Suggestion {
	indexCols := sanitizeIndexColumns(issue.Columns)
	if len(indexCols) == 0 {
		return nil
	}
	indexName := generateIndexName(tableName, indexCols)
	actionSQL := fmt.Sprintf("CREATE INDEX %s ON %s (%s)", indexName, tableName, strings.Join(indexCols, ", "))
	var basis string
	if ctx != nil {
		tableInfo := ctx.GetTableInfo(strings.ToLower(tableName))
		basis = buildIndexBasis(ctx, tableInfo, indexCols)
	}

	return []*Suggestion{{
		ID:      nextSuggestionID(),
		IssueID: issue.ID,
		Table:   tableName,
		Message: ctx.Localize(OptSugSimpleIndexMessage, map[string]any{
			"Columns": strings.Join(indexCols, ", "),
		}),
		Basis: basis,
		Actions: []*SugAction{{
			Type:    SugCreateIndex,
			SQL:     actionSQL,
			Message: ctx.Localize(OptSugCreateIndexActionMessage, map[string]any{"IndexName": indexName, "Table": tableName}),
		}},
		Reason:       ctx.Localize(OptSugSimpleIndexReason, nil),
		Priority:     calculatePriority(issue),
		IndexColumns: indexCols,
	}}
}

func buildIndexBasis(ctx *AnalyzeContext, tableInfo *db.TableInfo, cols []string) string {
	if tableInfo == nil || len(cols) == 0 {
		return ""
	}
	rows := tableInfo.GetTableRows()
	if rows <= 0 {
		return ""
	}
	parts := []string{localizeIndexBasis(ctx, OptIndexBasisTableRows, map[string]any{"Rows": rows})}
	var colParts []string
	for _, col := range cols {
		stats := tableInfo.GetColumnStats(strings.ToLower(col))
		if stats == nil {
			continue
		}
		cardinality := stats.GetDistinctCount()
		selectivity := float64(0)
		if rows > 0 {
			selectivity = float64(cardinality) / float64(rows)
		}
		colParts = append(colParts, localizeIndexBasis(ctx, OptIndexBasisColumnStats, map[string]any{
			"Column":      col,
			"Cardinality": cardinality,
			"Selectivity": fmt.Sprintf("%.2f%%", selectivity*100),
		}))
	}
	if len(colParts) > 0 {
		parts = append(parts, localizeIndexBasis(ctx, OptIndexBasisColumns, map[string]any{
			"Columns": strings.Join(colParts, ", "),
		}))
	}
	return strings.Join(parts, localizeIndexBasis(ctx, OptIndexBasisSeparator, nil))
}

func localizeIndexBasis(ctx *AnalyzeContext, msg *goi18n.Message, args map[string]any) string {
	if ctx == nil {
		return sqli18n.Localize("en", msg, args)
	}
	return ctx.Localize(msg, args)
}

// suggestSubqueryToJoin IN 子查询改写为 JOIN
func suggestSubqueryToJoin(ctx *AnalyzeContext, issue *Issue) []*Suggestion {
	if len(issue.Columns) == 0 {
		return nil
	}
	tableName := issue.Table
	colName := issue.Columns[0]

	// 格式化的注释模板（SugRewriteSQL 类型），不是可直接执行的 SQL。
	actionSQL := fmt.Sprintf(
		"-- Rewrite as JOIN:\n-- SELECT %s.* FROM %s INNER JOIN <subquery_table> ON %s.%s = <subquery_table>.%s WHERE ...\n-- Or rewrite as EXISTS:\n-- SELECT * FROM %s WHERE EXISTS (SELECT 1 FROM <subquery_table> WHERE <subquery_table>.%s = %s.%s AND ...)",
		tableName, tableName, tableName, colName, colName,
		tableName, colName, tableName, colName,
	)

	return []*Suggestion{{
		ID:      nextSuggestionID(),
		IssueID: issue.ID,
		Table:   tableName,
		Message: ctx.Localize(OptSugSubqueryToJoinMessage, nil),
		Actions: []*SugAction{{
			Type:    SugRewriteSQL,
			SQL:     actionSQL,
			Message: ctx.Localize(OptSugSubqueryToJoinActionMessage, nil),
		}},
		Reason:   ctx.Localize(OptSugSubqueryToJoinReason, nil),
		Priority: 5,
	}}
}

// suggestLargeOffsetRewrite 大偏移量 LIMIT 改写建议
func suggestLargeOffsetRewrite(ctx *AnalyzeContext, issue *Issue) []*Suggestion {
	tableName := issue.Table
	if tableName == "" {
		return nil
	}

	var suggestions []*Suggestion

	// 延迟关联改写
	// 延迟关联：先在子查询中只取主键/排序列（走覆盖索引，开销小），再用这些主键回表取完整行
	// 对于 SELECT * FROM t ORDER BY id LIMIT 100000, 10 这样的查询，MySQL 需要扫描前 100010 行再丢弃前 100000行，非常低效
	//           SELECT t.* FROM t
	//   INNER JOIN (
	//       SELECT id FROM t ORDER BY id LIMIT 100000, 10
	//   ) AS tmp ON t.id = tmp.id
	//   子查询 SELECT id FROM t ORDER BY id LIMIT 100000, 10 只需要扫描索引，不需要回表读取完整行数据，所以快得多。
	deferredDemo := "SELECT t.* FROM <table> t INNER JOIN (SELECT <pk> FROM <table> ORDER BY <pk> LIMIT <offset>, <count>) AS tmp ON t.<pk> = tmp.<pk>"
	suggestions = append(suggestions, &Suggestion{
		ID:      nextSuggestionID(),
		IssueID: issue.ID,
		Table:   tableName,
		Message: ctx.Localize(OptSugDeferredJoinMessage, nil),
		Actions: []*SugAction{{
			Type:    SugRewriteSQL,
			SQL:     deferredDemo,
			Message: ctx.Localize(OptSugDeferredJoinActionMessage, nil),
		}},
		Reason:   ctx.Localize(OptSugDeferredJoinReason, nil),
		Priority: 8,
	})

	// 游标分页建议
	cursorDemo := "SELECT * FROM <table> WHERE <pk> > <last_pk_value> ORDER BY <pk> LIMIT <count>"
	suggestions = append(suggestions, &Suggestion{
		ID:      nextSuggestionID(),
		IssueID: issue.ID,
		Table:   tableName,
		Message: ctx.Localize(OptSugCursorPageMessage, nil),
		Actions: []*SugAction{{
			Type:    SugRewriteSQL,
			SQL:     cursorDemo,
			Message: ctx.Localize(OptSugCursorPageActionMessage, nil),
		}},
		Reason:   ctx.Localize(OptSugCursorPageReason, nil),
		Risk:     ctx.Localize(OptSugCursorPageRisk, nil),
		Priority: 7,
	})

	return suggestions
}

// generateIndexName 生成索引名
func generateIndexName(tableName string, cols []string) string {
	cols = sanitizeIndexColumns(cols)
	if len(cols) == 0 {
		return fmt.Sprintf("idx_%s", strings.ToLower(tableName))
	}

	shortCols := make([]string, len(cols))
	for i, c := range cols {
		// 截取列名前 10 个字符
		if len(c) > 10 {
			shortCols[i] = c[:10]
		} else {
			shortCols[i] = c
		}
	}
	name := fmt.Sprintf("idx_%s_%s", strings.ToLower(tableName), strings.Join(shortCols, "_"))
	// 限制总长度
	if len(name) > 64 {
		name = name[:64]
	}
	return name
}

// sanitizeIndexColumns 对索引列做标准化：
// 1) trim 空白 2) 去空 3) case-insensitive 去重并保持首次出现顺序
func sanitizeIndexColumns(cols []string) []string {
	if len(cols) == 0 {
		return nil
	}

	seen := make(map[string]bool, len(cols))
	result := make([]string, 0, len(cols))
	for _, col := range cols {
		col = strings.TrimSpace(col)
		if col == "" {
			continue
		}
		key := strings.ToLower(col)
		if seen[key] {
			continue
		}
		seen[key] = true
		result = append(result, col)
	}
	return result
}

// calculatePriority 根据 Issue 严重程度计算建议优先级
func calculatePriority(issue *Issue) int {
	switch issue.Severity {
	case SeverityCritical:
		return 10
	case SeverityError:
		return 8
	case SeverityWarning:
		return 6
	case SeverityNotice:
		return 4
	default:
		return 2
	}
}
