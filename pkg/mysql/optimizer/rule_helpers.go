package optimizer

import (
	"fmt"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

// simpleIndexSuggestion 基于 issue 列信息生成简单索引建议
func simpleIndexSuggestion(ctx *AnalyzeContext, tableName string, issue *Issue) []*Suggestion {
	indexCols := sanitizeIndexColumns(issue.Columns)
	if len(indexCols) == 0 || ctx == nil {
		return nil
	}
	key, ok := ctx.relationKeyForName(issue.Database, tableName)
	identity := relation.Identity{}
	switch {
	case ok:
		identity = ctx.relationIdentity(key)
	case issue.Database != "":
		identity = relation.MustCanonicalizer(1).Identity(issue.Database, tableName)
	case len(ctx.physicalTables()) == 0 && ctx.Schema != "":
		identity = relation.MustCanonicalizer(1).Identity(ctx.Schema, tableName)
	default:
		return nil
	}
	key = identity.Key
	tableInfo := ctx.TableInfo(key)
	indexName := generateUniqueIndexName(identity.DisplayTable, indexCols, tableInfo)
	actionSQL, err := renderCreateIndexSQL(identity, indexName, indexCols)
	if err != nil {
		return nil
	}
	basis := buildIndexBasis(ctx, tableInfo, indexCols)
	messageArgs := map[string]interface{}{"Columns": strings.Join(indexCols, ", ")}
	actionArgs := map[string]interface{}{"IndexName": indexName, "Table": identity.DisplayDatabase + "." + identity.DisplayTable}
	evidence := buildIndexEvidence(tableInfo, indexCols)

	return []*Suggestion{{
		ID:         nextSuggestionID(),
		IssueID:    issue.ID,
		Database:   identity.DisplayDatabase,
		Table:      identity.DisplayTable,
		Message:    ctx.Localize(OptSugSimpleIndexMessage, messageArgs),
		MessageRef: NewMessageRef(OptSugSimpleIndexMessage, messageArgs),
		Basis:      basis,
		BasisRef:   indexEvidenceMessageRef(evidence),
		Actions: []*SugAction{{
			Type:       SugCreateIndex,
			SQL:        actionSQL,
			Message:    ctx.Localize(OptSugCreateIndexActionMessage, actionArgs),
			MessageRef: NewMessageRef(OptSugCreateIndexActionMessage, actionArgs),
		}},
		Reason:       ctx.Localize(OptSugSimpleIndexReason, nil),
		ReasonRefs:   []*MessageRef{NewMessageRef(OptSugSimpleIndexReason, nil)},
		Priority:     calculatePriority(issue),
		IndexColumns: indexCols,
		Index:        newIndexSpec(identity, indexName, indexCols, nil),
		Evidence:     evidence,
	}}
}

func buildIndexBasis(ctx *AnalyzeContext, tableInfo *db.TableInfo, cols []string) string {
	evidence := buildIndexEvidence(tableInfo, cols)
	if evidence == nil {
		return ""
	}
	if ctx == nil {
		return renderIndexEvidence(nil, "en", evidence)
	}
	return renderIndexEvidence(ctx.Catalog, ctx.Language, evidence)
}

func buildIndexEvidence(tableInfo *db.TableInfo, cols []string) *IndexEvidence {
	if tableInfo == nil || len(cols) == 0 {
		return nil
	}
	rows := tableInfo.GetTableRows()
	if rows <= 0 {
		return nil
	}
	evidence := &IndexEvidence{TableRows: rows}
	for _, col := range cols {
		stats := tableInfo.GetColumnStats(strings.ToLower(col))
		if stats == nil {
			continue
		}
		cardinality := stats.GetDistinctCount()
		evidence.Columns = append(evidence.Columns, IndexColumnEvidence{
			Column:      col,
			Cardinality: cardinality,
			Selectivity: float64(cardinality) / float64(rows),
		})
	}
	return evidence
}

func newIndexSpec(identity relation.Identity, indexName string, columns, coveringColumns []string) *IndexSpec {
	spec := &IndexSpec{
		Schema:          identity.DisplayDatabase,
		Table:           identity.DisplayTable,
		Name:            indexName,
		Method:          "BTREE",
		KeyParts:        make([]IndexKeyPart, 0, len(columns)),
		CoveringColumns: append([]string(nil), coveringColumns...),
	}
	for _, column := range columns {
		spec.KeyParts = append(spec.KeyParts, IndexKeyPart{Column: column})
	}
	return spec
}

func renderCreateIndexSQL(identity relation.Identity, indexName string, columns []string) (string, error) {
	quotedIndex, err := relation.QuoteIdentifier(indexName)
	if err != nil {
		return "", err
	}
	quotedTable, err := relation.QuoteQualified(identity.DisplayDatabase, identity.DisplayTable)
	if err != nil {
		return "", err
	}
	quotedColumns := make([]string, 0, len(columns))
	for _, column := range columns {
		quotedColumn, quoteErr := relation.QuoteIdentifier(column)
		if quoteErr != nil {
			return "", quoteErr
		}
		quotedColumns = append(quotedColumns, quotedColumn)
	}
	if len(quotedColumns) == 0 {
		return "", fmt.Errorf("index has no key columns")
	}
	return fmt.Sprintf("CREATE INDEX %s ON %s (%s)", quotedIndex, quotedTable, strings.Join(quotedColumns, ", ")), nil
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

	message, messageRef := localized(ctx, OptSugSubqueryToJoinMessage, nil)
	actionMessage, actionMessageRef := localized(ctx, OptSugSubqueryToJoinActionMessage, nil)
	reason, reasonRef := localized(ctx, OptSugSubqueryToJoinReason, nil)
	return []*Suggestion{{
		ID:         nextSuggestionID(),
		IssueID:    issue.ID,
		Table:      tableName,
		Message:    message,
		MessageRef: messageRef,
		Actions: []*SugAction{{
			Type:       SugRewriteSQL,
			SQL:        actionSQL,
			Message:    actionMessage,
			MessageRef: actionMessageRef,
		}},
		Reason:     reason,
		ReasonRefs: []*MessageRef{reasonRef},
		Priority:   5,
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
	deferredMessage, deferredMessageRef := localized(ctx, OptSugDeferredJoinMessage, nil)
	deferredActionMessage, deferredActionMessageRef := localized(ctx, OptSugDeferredJoinActionMessage, nil)
	deferredReason, deferredReasonRef := localized(ctx, OptSugDeferredJoinReason, nil)
	suggestions = append(suggestions, &Suggestion{
		ID:         nextSuggestionID(),
		IssueID:    issue.ID,
		Table:      tableName,
		Message:    deferredMessage,
		MessageRef: deferredMessageRef,
		Actions: []*SugAction{{
			Type:       SugRewriteSQL,
			SQL:        deferredDemo,
			Message:    deferredActionMessage,
			MessageRef: deferredActionMessageRef,
		}},
		Reason:     deferredReason,
		ReasonRefs: []*MessageRef{deferredReasonRef},
		Priority:   8,
	})

	// 游标分页建议
	cursorDemo := "SELECT * FROM <table> WHERE <pk> > <last_pk_value> ORDER BY <pk> LIMIT <count>"
	cursorMessage, cursorMessageRef := localized(ctx, OptSugCursorPageMessage, nil)
	cursorActionMessage, cursorActionMessageRef := localized(ctx, OptSugCursorPageActionMessage, nil)
	cursorReason, cursorReasonRef := localized(ctx, OptSugCursorPageReason, nil)
	cursorRisk, cursorRiskRef := localized(ctx, OptSugCursorPageRisk, nil)
	suggestions = append(suggestions, &Suggestion{
		ID:         nextSuggestionID(),
		IssueID:    issue.ID,
		Table:      tableName,
		Message:    cursorMessage,
		MessageRef: cursorMessageRef,
		Actions: []*SugAction{{
			Type:       SugRewriteSQL,
			SQL:        cursorDemo,
			Message:    cursorActionMessage,
			MessageRef: cursorActionMessageRef,
		}},
		Reason:     cursorReason,
		ReasonRefs: []*MessageRef{cursorReasonRef},
		Risk:       cursorRisk,
		RiskRef:    cursorRiskRef,
		Priority:   7,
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

// generateUniqueIndexName generates a valid MySQL index name (<= 64 chars) that
// does not collide case-insensitively with any existing index on tableInfo.
func generateUniqueIndexName(tableName string, cols []string, tableInfo *db.TableInfo) string {
	base := generateIndexName(tableName, cols)
	used := existingTableIndexNames(tableInfo)
	if len(used) == 0 || !used[strings.ToLower(base)] {
		return base
	}
	for suffix := 2; ; suffix++ {
		tail := fmt.Sprintf("_%d", suffix)
		prefix := base
		if len(prefix)+len(tail) > 64 {
			prefix = prefix[:64-len(tail)]
		}
		candidate := prefix + tail
		if !used[strings.ToLower(candidate)] {
			return candidate
		}
	}
}

func existingTableIndexNames(tableInfo *db.TableInfo) map[string]bool {
	if tableInfo == nil {
		return nil
	}
	var used map[string]bool
	record := func(name string) {
		if name == "" {
			return
		}
		if used == nil {
			used = make(map[string]bool)
		}
		used[strings.ToLower(name)] = true
	}
	for _, idx := range tableInfo.Indexes {
		if idx == nil {
			continue
		}
		if idx.Meta != nil {
			record(idx.Meta.Name)
		}
		if idx.Stats != nil {
			record(idx.Stats.Name)
		}
	}
	if tableInfo.Meta != nil && tableInfo.Meta.Indexes != nil {
		tableInfo.Meta.Indexes.Each(func(key string, idx *db.TableIndexMeta) {
			record(key)
			if idx != nil {
				record(idx.Name)
			}
		})
	}
	if tableInfo.Stats != nil {
		for _, idx := range tableInfo.Stats.Indexes {
			if idx != nil {
				record(idx.Name)
			}
		}
	}
	return used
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
	case analysis.SeverityCritical:
		return 10
	case analysis.SeverityError:
		return 8
	case analysis.SeverityWarning:
		return 6
	case analysis.SeverityNotice:
		return 4
	default:
		return 2
	}
}
