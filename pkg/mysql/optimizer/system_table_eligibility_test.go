package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func TestTableSupportsIndexDDLRejectsServerManagedRelations(t *testing.T) {
	tests := []struct {
		name string
		info *db.TableInfo
		want bool
	}{
		{
			name: "information schema",
			info: &db.TableInfo{Meta: &db.TableMeta{Schema: "information_schema", Name: "PROCESSLIST", Type: "SYSTEM VIEW"}},
			want: false,
		},
		{
			name: "performance schema",
			info: &db.TableInfo{Meta: &db.TableMeta{Schema: "performance_schema", Name: "events_statements_summary_by_digest", Type: "BASE TABLE"}},
			want: false,
		},
		{
			name: "view in user schema",
			info: &db.TableInfo{Meta: &db.TableMeta{Schema: "shop", Name: "order_view", Type: "VIEW"}},
			want: false,
		},
		{
			name: "ordinary table",
			info: &db.TableInfo{Meta: &db.TableMeta{Schema: "shop", Name: "orders", Type: "BASE TABLE"}},
			want: true,
		},
		{
			name: "unknown metadata",
			info: nil,
			want: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := tableSupportsIndexDDL(test.info); got != test.want {
				t.Fatalf("tableSupportsIndexDDL() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestVirtualTableSupportsIndexDDLUsesBoundSchemaWithoutMetadata(t *testing.T) {
	table := explain.NewVirtualTable(parser.NewCIStr("PROCESSLIST"), explain.VTablePhysical, nil)
	table.Schema = parser.NewCIStr("information_schema")

	if virtualTableSupportsIndexDDL(&AnalyzeContext{}, table) {
		t.Fatal("bound information_schema relation was treated as indexable without metadata")
	}
}

func TestTableIndexRuleSkipsServerManagedRelations(t *testing.T) {
	ctx, table := newSystemTableAnalyzeContext(t,
		"SELECT p.id FROM information_schema.processlist p WHERE p.db = 'shop'",
		"information_schema", "processlist", "SYSTEM VIEW",
		map[string]int64{"id": 100000, "db": 10, "command": 20, "time": 1000})

	table.TableAccess = &explain.ExplainTableAccess{AccessType: "ALL", RowsExaminedPerScan: 100000}

	result := (&TableIndexRule{}).Analyze(ctx)
	if len(result.Issues) != 0 {
		t.Fatalf("server-managed relation produced index issues: %#v", result.Issues)
	}
}

func TestJoinRuleSkipsServerManagedRelations(t *testing.T) {
	ctx, right := newJoinRuleAnalyzeContext(nil, nil)
	right.RealName = parser.NewCIStr("INNODB_TRX")
	right.Schema = parser.NewCIStr("information_schema")
	right.TableAccess.TableName = "INNODB_TRX"
	right.TableAccess.UsingJoinBuffer = "hash join"
	right.JoinFields.Add(explain.NewVirtualField(&parser.ColumnName{
		Table: parser.NewCIStr("INNODB_TRX"),
		Name:  parser.NewCIStr("trx_mysql_thread_id"),
	}, explain.VFieldJoinOn))

	info := mockIndexCandidateTableInfo("INNODB_TRX", 100000, map[string]int64{"trx_mysql_thread_id": 1000})
	info.Meta.Schema = "information_schema"
	info.Meta.Type = "SYSTEM VIEW"
	ctx.TableInfos = keyedTableInfos(map[string]*db.TableInfo{"INNODB_TRX": info})

	rule := &JoinRule{}
	if issues := rule.checkJoinType(ctx, right, 2); len(issues) != 0 {
		t.Fatalf("server-managed relation produced full-scan issues: %#v", issues)
	}
	if issues := rule.checkJoinBuffer(ctx, right, 2); len(issues) != 0 {
		t.Fatalf("server-managed relation produced join-buffer issues: %#v", issues)
	}
	if issues := rule.checkJoinIndex(ctx, right, 2); len(issues) != 0 {
		t.Fatalf("server-managed relation produced join-index issues: %#v", issues)
	}

	result := rule.Analyze(ctx)
	for _, issue := range result.Issues {
		if issue != nil && issue.Table == "INNODB_TRX" {
			t.Fatalf("server-managed relation produced join issue: %#v", issue)
		}
	}
}

func TestWhereAuditSkipsIndexChecksForServerManagedRelations(t *testing.T) {
	ctx, table := newSystemTableAnalyzeContext(t,
		"SELECT p.id FROM information_schema.processlist p WHERE p.db = 'shop'",
		"information_schema", "processlist", "SYSTEM VIEW",
		map[string]int64{"id": 100000, "db": 10, "command": 20, "time": 1000})
	info := ctx.TableInfoOf(table)

	if issue := (&WhereAuditRule{}).hasIndexIssueFromDNF(ctx, table, info); issue != nil {
		t.Fatalf("server-managed relation produced where-index issue: %#v", issue)
	}
}

func newSystemTableAnalyzeContext(t *testing.T, sql, schema, table, tableType string, columns map[string]int64) (*AnalyzeContext, *explain.VirtualTable) {
	t.Helper()
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL: %v", err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	columnNames := make([]string, 0, len(columns))
	for column := range columns {
		columnNames = append(columnNames, column)
	}
	vtable, err := explain.NewVirtualTableBuilder().
		WithDefaultDatabase(schema).
		WithColumnProvider(globalCostColumnProvider{columns: map[string][]string{table: columnNames}}).
		BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build virtual table: %v", err)
	}
	tables := vtable.AllPhysicalTables()
	if len(tables) != 1 {
		t.Fatalf("physical tables = %d, want 1", len(tables))
	}
	info := mockIndexCandidateTableInfo(table, 100000, columns)
	info.Meta.Schema = schema
	info.Meta.Type = tableType

	return &AnalyzeContext{
		Language:           "en",
		Schema:             schema,
		VTable:             vtable,
		AllPhyTables:       tables,
		TableInfos:         keyedTableInfos(map[string]*db.TableInfo{table: info}),
		OptimizationConfig: DefaultOptimizationConfig(),
		RulePolicy:         DefaultRulePolicy(),
	}, tables[0]
}
