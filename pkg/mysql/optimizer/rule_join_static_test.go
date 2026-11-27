package optimizer

import (
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func TestJoinStaticRuleCrossSchemaTriggered(t *testing.T) {
	ctx := newJoinStaticTestContext(t, "SELECT a.id FROM db1.users a JOIN db2.orders b ON a.id = b.user_id", "", nil)

	result := (&JoinStaticRule{}).Analyze(ctx)
	if !hasIssue(result.Issues, IssueJoinCrossSchema) {
		t.Fatalf("expected issue type %s", IssueJoinCrossSchema)
	}
}

func TestJoinStaticRuleCrossSchemaNotTriggeredForSameSchema(t *testing.T) {
	ctx := newJoinStaticTestContext(t, "SELECT a.id FROM db1.users a JOIN db1.orders b ON a.id = b.user_id", "", nil)

	result := (&JoinStaticRule{}).Analyze(ctx)
	if hasIssue(result.Issues, IssueJoinCrossSchema) {
		t.Fatalf("did not expect issue type %s", IssueJoinCrossSchema)
	}
}

func TestJoinStaticRuleCrossSchemaTriggeredWithDefaultSchema(t *testing.T) {
	ctx := newJoinStaticTestContext(t, "SELECT a.id FROM users a JOIN db2.orders b ON a.id = b.user_id", "db1", nil)

	result := (&JoinStaticRule{}).Analyze(ctx)
	if !hasIssue(result.Issues, IssueJoinCrossSchema) {
		t.Fatalf("expected issue type %s with default schema", IssueJoinCrossSchema)
	}
}

func TestJoinStaticRuleCrossSchemaCanBeDisabled(t *testing.T) {
	ctx := newJoinStaticTestContext(t, "SELECT a.id FROM db1.users a JOIN db2.orders b ON a.id = b.user_id", "", map[string]bool{
		"join_static.cross_schema": true,
	})

	result := (&JoinStaticRule{}).Analyze(ctx)
	if hasIssue(result.Issues, IssueJoinCrossSchema) {
		t.Fatalf("did not expect issue type %s when disabled", IssueJoinCrossSchema)
	}
}

func newJoinStaticTestContext(t *testing.T, sql string, schema string, disabledRules map[string]bool) *AnalyzeContext {
	t.Helper()

	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL failed: %v", err)
	}

	return &AnalyzeContext{
		SQL:                sql,
		Stmt:               parser.ConvertTiDBStmtToCustom(tidbStmt),
		Language:           "en",
		Schema:             schema,
		OptimizationConfig: DefaultOptimizationConfig(),
		RulePolicy: &RulePolicy{
			DisabledRules: disabledRules,
		},
	}
}

func TestJoinStaticRuleCheckOnAndUsing_DerivedTableOnTypeMismatch(t *testing.T) {
	tableInfos := map[string]*db.TableInfo{
		"users":  newJoinStaticTableInfo("users", []joinStaticCol{{name: "id", dataType: "bigint", columnType: "bigint(20)"}}, "id"),
		"orders": newJoinStaticTableInfo("orders", []joinStaticCol{{name: "user_id", dataType: "varchar", columnType: "varchar(64)"}}, ""),
	}
	ctx, sel := newJoinStaticDBCheckContext(t, "SELECT * FROM (SELECT id FROM users) u JOIN orders o ON u.id = o.user_id", tableInfos)

	issues := (&JoinStaticRule{}).checkJoinOnAndUsing(ctx, sel)
	if !hasIssue(issues, IssueJoinOnNotIndexAST) {
		t.Fatalf("expected issue type %s", IssueJoinOnNotIndexAST)
	}
	if !hasIssue(issues, IssueJoinOnColTypeMismatch) {
		t.Fatalf("expected issue type %s", IssueJoinOnColTypeMismatch)
	}
}

func TestJoinStaticRuleCheckOnAndUsing_UsingByJoinSides(t *testing.T) {
	tableInfos := map[string]*db.TableInfo{
		"users":  newJoinStaticTableInfo("users", []joinStaticCol{{name: "id", dataType: "bigint", columnType: "bigint(20)"}}, "id"),
		"orders": newJoinStaticTableInfo("orders", []joinStaticCol{{name: "id", dataType: "varchar", columnType: "varchar(32)"}}, ""),
	}
	ctx, sel := newJoinStaticDBCheckContext(t, "SELECT * FROM users u JOIN orders o USING(id)", tableInfos)

	issues := (&JoinStaticRule{}).checkJoinOnAndUsing(ctx, sel)
	if !hasIssue(issues, IssueJoinOnNotIndexAST) {
		t.Fatalf("expected issue type %s", IssueJoinOnNotIndexAST)
	}
	if !hasIssue(issues, IssueJoinOnColTypeMismatch) {
		t.Fatalf("expected issue type %s", IssueJoinOnColTypeMismatch)
	}
}

func TestJoinStaticRuleCheckOnAndUsing_NestedJoinScopes(t *testing.T) {
	tableInfos := map[string]*db.TableInfo{
		"t1": newJoinStaticTableInfo("t1", []joinStaticCol{{name: "id", dataType: "bigint", columnType: "bigint(20)"}}, "id"),
		"t2": newJoinStaticTableInfo("t2", []joinStaticCol{{name: "id", dataType: "bigint", columnType: "bigint(20)"}}, "id"),
		"t3": newJoinStaticTableInfo("t3", []joinStaticCol{{name: "id", dataType: "bigint", columnType: "bigint(20)"}}, ""),
	}
	ctx, sel := newJoinStaticDBCheckContext(t, "SELECT * FROM t1 JOIN (t2 JOIN t3 ON t2.id = t3.id) ON t1.id = t3.id", tableInfos)

	issues := (&JoinStaticRule{}).checkJoinOnAndUsing(ctx, sel)
	if got := countIssueType(issues, IssueJoinOnNotIndexAST); got < 2 {
		t.Fatalf("expected at least 2 %s issues for nested join clauses, got %d", IssueJoinOnNotIndexAST, got)
	}
}

type joinStaticCol struct {
	name       string
	dataType   string
	columnType string
	charset    string
}

func newJoinStaticTableInfo(tableName string, cols []joinStaticCol, indexedCols ...string) *db.TableInfo {
	meta := &db.TableMeta{
		Schema:    "testdb",
		Name:      tableName,
		ColumnMap: collections.NewMap[string, *db.TableColumnMeta](),
		Indexes:   collections.NewMap[string, *db.TableIndexMeta](),
	}
	ti := &db.TableInfo{
		Meta:       meta,
		ColIndexes: make(map[string][]*db.TableIndexInfo),
	}

	indexed := make(map[string]bool, len(indexedCols))
	for _, col := range indexedCols {
		colL := strings.ToLower(strings.TrimSpace(col))
		if colL != "" {
			indexed[colL] = true
		}
	}

	for _, col := range cols {
		colL := strings.ToLower(strings.TrimSpace(col.name))
		colMeta := &db.TableColumnMeta{
			TableSchema:      "testdb",
			TableName:        tableName,
			Name:             col.name,
			NameL:            colL,
			DataType:         col.dataType,
			ColumnType:       col.columnType,
			CharacterSetName: col.charset,
		}
		meta.Columns = append(meta.Columns, colMeta)
		meta.ColumnMap.Set(colL, colMeta)
		if indexed[colL] {
			ti.ColIndexes[colL] = []*db.TableIndexInfo{{}}
		}
	}
	return ti
}

type joinStaticTableProvider struct {
	tableInfos map[string]*db.TableInfo
}

func (p *joinStaticTableProvider) GetTableColumns(schema, tableName string) []string {
	if p == nil {
		return nil
	}
	ti := p.tableInfos[strings.ToLower(tableName)]
	if ti == nil || ti.Meta == nil {
		return nil
	}
	cols := make([]string, 0, len(ti.Meta.Columns))
	for _, col := range ti.Meta.Columns {
		if col != nil {
			cols = append(cols, strings.ToLower(col.Name))
		}
	}
	return cols
}

func (p *joinStaticTableProvider) GetPrimaryKeyColumns(schema, tableName string) []string {
	if p == nil {
		return nil
	}
	ti := p.tableInfos[strings.ToLower(tableName)]
	if ti == nil || ti.Meta == nil {
		return nil
	}
	var cols []string
	for _, col := range ti.Meta.Columns {
		if col != nil && col.PrimaryKey {
			cols = append(cols, strings.ToLower(col.Name))
		}
	}
	return cols
}

func newJoinStaticDBCheckContext(t *testing.T, sql string, tableInfos map[string]*db.TableInfo) (*AnalyzeContext, *parser.SelectStmt) {
	t.Helper()

	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL failed: %v", err)
	}

	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	sel, ok := stmt.(*parser.SelectStmt)
	if !ok {
		t.Fatalf("expected SelectStmt, got %T", stmt)
	}

	resolver := parser.NewFieldResolverWithProvider(parser.NewNameResolutionContext(nil), &joinStaticTableProvider{
		tableInfos: tableInfos,
	})
	resolver.ResolveStmt(sel)

	return &AnalyzeContext{
		SQL:                sql,
		Stmt:               stmt,
		Language:           "en",
		Schema:             joinStaticUniqueSchema(tableInfos),
		TableInfos:         keyedTableInfos(tableInfos),
		OptimizationConfig: DefaultOptimizationConfig(),
	}, sel
}

func joinStaticUniqueSchema(tableInfos map[string]*db.TableInfo) string {
	schema := ""
	for _, info := range tableInfos {
		if info == nil || info.Meta == nil || info.Meta.Schema == "" {
			continue
		}
		if schema == "" {
			schema = info.Meta.Schema
			continue
		}
		if schema != info.Meta.Schema {
			return schema
		}
	}
	if schema == "" {
		return "testdb"
	}
	return schema
}
