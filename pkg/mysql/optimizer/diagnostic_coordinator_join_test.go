package optimizer

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func TestJoinCoordinationScenarioBlockedOnOpSuppressesScan(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u JOIN orders o ON DATE(o.create_time) = u.create_time",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id", "create_time"}, indexes: map[string][]string{"idx_users_create_time": {"create_time"}}},
			"orders": {columns: []string{"id", "user_id", "create_time"}, indexes: map[string][]string{"idx_create_time": {"create_time"}}},
		},
		map[string]explain.ExplainTableAccess{
			"users":  {AccessType: "ref", RowsExaminedPerScan: 10},
			"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000, Filtered: 100},
		},
	)
	issues := analyzeJoinCoordination(ctx)
	ops := issuesOfType(issues, IssueJoinOnOpCol)
	if len(ops) != 1 || ops[0].Severity != analysis.SeverityWarning {
		t.Fatalf("blocked JOIN ON fact = %+v, want one Warning", ops)
	}
	if ops[0].DetailRef == nil || ops[0].DetailRef.Args["Expression"] == "" || ops[0].DetailRef.Args["Index"] != "idx_create_time" {
		t.Fatalf("blocked JOIN detail ref = %+v, want expression and index", ops[0].DetailRef)
	}
	if len(issuesOfType(issues, IssueJoinFullScan)) != 0 {
		t.Fatalf("duplicate JOIN scan was not suppressed: %+v", issues)
	}
	if ops[0].AccessType != "ALL" || ops[0].Rows == 0 {
		t.Fatalf("JOIN scan evidence was not transferred: %+v", ops[0])
	}
	if len(issuesOfType(issues, IssueJoinNoIndex)) != 0 {
		t.Fatalf("existing-index side invented JOIN_NO_INDEX: %+v", issues)
	}
}

func TestJoinCoordinationMissingIndexKeepsSuggestion(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u JOIN orders o ON DATE(o.create_time) = u.create_time",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id", "create_time"}, indexes: map[string][]string{"idx_users_id": {"id"}}},
			"orders": {columns: []string{"id", "user_id", "create_time"}},
		},
		map[string]explain.ExplainTableAccess{
			"users":  {AccessType: "ref", RowsExaminedPerScan: 10},
			"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000},
		},
	)
	issues := analyzeJoinCoordination(ctx)
	if len(issuesOfType(issues, IssueJoinOnOpCol)) != 1 {
		t.Fatalf("JOIN ON function fact missing: %+v", issues)
	}
	ops := issuesOfType(issues, IssueJoinOnOpCol)
	if ops[0].DetailRef != nil && ops[0].DetailRef.ID == OptJoinBlockedExistingIndexDetail.ID {
		t.Fatalf("missing-index JOIN ON fact was treated as blocked existing index: %+v", ops[0].DetailRef)
	}
	if len(issuesOfType(issues, IssueJoinNoIndex)) == 0 {
		t.Fatalf("JOIN_NO_INDEX was dropped: %+v", issues)
	}
	if len(issuesOfType(issues, IssueJoinFullScan)) != 0 {
		t.Fatalf("JOIN_FULL_SCAN should stay suppressed by JOIN_NO_INDEX: %+v", issues)
	}
}

func TestJoinCoordinationTypeMismatchDoesNotSuppressScan(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u JOIN orders o ON u.id = o.user_id",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id"}, colTypes: map[string]string{"id": "bigint"}, indexes: map[string][]string{"idx_users_id": {"id"}}},
			"orders": {columns: []string{"id", "user_id"}, colTypes: map[string]string{"id": "bigint", "user_id": "varchar"}, indexes: map[string][]string{"idx_user_id": {"user_id"}}},
		},
		map[string]explain.ExplainTableAccess{
			"users":  {AccessType: "ref", RowsExaminedPerScan: 10},
			"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000},
		},
	)
	issues := analyzeJoinCoordination(ctx)
	if len(issuesOfType(issues, IssueJoinOnColTypeMismatch)) != 1 {
		t.Fatalf("type mismatch fact missing: %+v", issues)
	}
	if len(issuesOfType(issues, IssueJoinFullScan)) == 0 {
		t.Fatalf("type mismatch must not suppress JOIN_FULL_SCAN: %+v", issues)
	}
	mismatch := issuesOfType(issues, IssueJoinOnColTypeMismatch)[0]
	if mismatch.DetailRef != nil && mismatch.DetailRef.ID == OptJoinBlockedExistingIndexDetail.ID {
		t.Fatalf("type mismatch was treated as a proven blocked index: %+v", mismatch.DetailRef)
	}
}

func TestJoinCoordinationOtherSideWhereDoesNotExplainJoin(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u JOIN orders o ON u.id = o.user_id WHERE DATE(u.create_time) = '2023-01-01'",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id", "create_time"}, indexes: map[string][]string{"idx_create_time": {"create_time"}}},
			"orders": {columns: []string{"id", "user_id"}},
		},
		map[string]explain.ExplainTableAccess{
			"users":  {AccessType: "ALL", RowsExaminedPerScan: 1000},
			"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000},
		},
	)
	issues := analyzeJoinCoordination(ctx)
	if len(issuesOfType(issues, IssueJoinNoIndex))+len(issuesOfType(issues, IssueJoinFullScan)) == 0 {
		t.Fatalf("orders JOIN diagnosis was explained by users WHERE: %+v", issues)
	}
}

func TestJoinCoordinationCTEFullScanDoesNotBackPropagate(t *testing.T) {
	cteDef := explain.NewVirtualTable(parser.NewCIStr("ua"), explain.VTableCTE, nil)
	cteDef.RealName = parser.NewCIStr("ua")
	ref := explain.NewVirtualTable(parser.NewCIStr("ua"), explain.VTableCTERef, nil)
	ref.RealName = parser.NewCIStr("ua")
	ref.CTERef = cteDef
	ref.TableAccess = &explain.ExplainTableAccess{TableName: "ua", AccessType: "ALL", RowsExaminedPerScan: 100}

	users := newJoinRulePhysicalTable("users", "ref", 10)
	root := explain.NewVirtualTable(parser.CIStr{}, explain.VTableSubquery, nil)
	root.AddChild(users)
	root.AddChild(ref)

	ctx := &AnalyzeContext{
		Language:           "en",
		Schema:             testRelationDatabase(),
		OptimizationConfig: DefaultOptimizationConfig(),
		VTable:             root,
		ExplainJSON:        &explain.ExplainResult{QueryBlock: &explain.ExplainQueryBlock{}},
		CTE: &CTESemantics{
			refEntry: map[*explain.VirtualTable]*CTEEntry{
				ref: {ExecMode: CTEExecMaterialized, Def: cteDef},
			},
		},
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"users": {Meta: &db.TableMeta{Name: "users", Schema: testRelationDatabase()}},
		}),
	}
	joinResult := (&JoinRule{}).Analyze(ctx)
	inner := &Issue{ID: "inner-op", Rule: "join_static", Type: IssueJoinOnOpCol, Severity: analysis.SeverityWarning, Table: "users", Columns: []string{"id"}, relationKey: relation.Key{Database: testRelationDatabase(), Table: "users"}}
	got := (&diagnosticCoordinator{}).Process(ctx, []*RuleResult{
		joinResult,
		{Rule: "join_static", Issues: []*Issue{inner}, joinOnFacts: []joinOnFact{{Issue: inner, Kind: joinFactFunction, Table: "users", Column: "id", RelationKey: inner.relationKey, Bound: true, ExistingIndexColumns: []string{"idx_users_id"}}}},
	})
	// The CTE-level symptom must survive coordination with its stable identity:
	// it is a plan-derived Warning on the CTE relation carrying the CTE detail
	// ref. Asserting the fields, not merely the presence, keeps this case from
	// passing on an unrelated issue of the same type.
	cteScans := issuesOfType(got, IssueJoinCTEFullScan)
	if len(cteScans) != 1 {
		t.Fatalf("%s count = %d, want 1 (issues=%+v)", IssueJoinCTEFullScan, len(cteScans), got)
	}
	if cteScans[0].Severity != analysis.SeverityWarning || cteScans[0].Table != "ua" || cteScans[0].AccessType != "ALL" || cteScans[0].Rows != 100 {
		t.Fatalf("CTE full scan = severity %s table %s access %s rows %d, want Warning/ua/ALL/100", cteScans[0].Severity, cteScans[0].Table, cteScans[0].AccessType, cteScans[0].Rows)
	}
	if cteScans[0].DetailRef == nil || cteScans[0].DetailRef.ID != OptJoinCTEFullScanDetail.ID {
		t.Fatalf("CTE full scan detail = %+v, want %s", cteScans[0].DetailRef, OptJoinCTEFullScanDetail.ID)
	}
	if hasIssue(got, IssueJoinFullScan) {
		t.Fatalf("JOIN_FULL_SCAN should stay suppressed by CTE full scan: %+v", got)
	}
	if !containsIssue(got, inner) {
		t.Fatalf("inner-table JOIN ON fact was consumed by CTE scan")
	}
	if len(issuesOfType(got, IssueJoinNoIndex)) != 0 {
		t.Fatalf("CTE scan invented an inner-table missing index: %+v", got)
	}
}

func TestJoinCoordinationDriverTableStaysIndependent(t *testing.T) {
	scan := boundScanIssue(IssueJoinFullScan, "orders", "o", 1, "ALL", "", 20000, 100, "")
	scan.Rule = "join"
	noIndex := boundScanIssue(IssueJoinNoIndex, "orders", "o", 1, "ALL", "", 20000, 100, "")
	noIndex.Rule = "join"
	noIndex.Type = IssueJoinNoIndex
	driver := &Issue{ID: "driver", Rule: "join", Type: IssueBadDriverTable, Severity: analysis.SeverityWarning, Table: "users", TableAlias: "u", QueryBlockID: 1, relationKey: relation.Key{Database: "test", Table: "users"}}
	got := (&diagnosticCoordinator{}).Process(nil, []*RuleResult{{
		Rule:   "join",
		Issues: []*Issue{scan, noIndex, driver},
	}})
	if hasIssue(got, IssueJoinFullScan) {
		t.Fatalf("expected same-side JOIN_FULL_SCAN suppression: %+v", got)
	}
	if !containsIssue(got, driver) {
		t.Fatalf("driver table issue was changed")
	}
}

func TestJoinCoordinationOtherQueryBlockNotMerged(t *testing.T) {
	outer := boundScanIssue(IssueJoinFullScan, "orders", "o", 1, "ALL", "", 10, 100, "")
	inner := boundScanIssue(IssueJoinNoIndex, "orders", "o", 2, "ALL", "", 10, 100, "")
	inner.Type = IssueJoinNoIndex
	got := (&diagnosticCoordinator{}).Process(nil, []*RuleResult{{Rule: "join", Issues: []*Issue{outer, inner}}})
	if len(issuesOfType(got, IssueJoinFullScan)) != 1 || len(issuesOfType(got, IssueJoinNoIndex)) != 1 {
		t.Fatalf("different query blocks were merged: %+v", got)
	}
}

func TestJoinCoordinationOneEnabledRuleDoesNotInventTheOther(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u JOIN orders o ON DATE(o.create_time) = u.create_time",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id", "create_time"}, indexes: map[string][]string{"idx_users_id": {"id"}}},
			"orders": {columns: []string{"id", "user_id", "create_time"}, indexes: map[string][]string{"idx_create_time": {"create_time"}}},
		},
		map[string]explain.ExplainTableAccess{"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000}},
	)
	ctx.EnabledRules = map[string]bool{"join_static": true}
	onlyStatic := analyzeJoinCoordination(ctx)
	if len(issuesOfType(onlyStatic, IssueJoinFullScan)) != 0 {
		t.Fatalf("disabled join was invented: %+v", onlyStatic)
	}
	ctx.EnabledRules = map[string]bool{"join": true}
	onlyJoin := analyzeJoinCoordination(ctx)
	if len(issuesOfType(onlyJoin, IssueJoinOnOpCol)) != 0 {
		t.Fatalf("disabled join_static was invented: %+v", onlyJoin)
	}
}

func TestJoinCoordinationDeferredRulesStayUntouched(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u JOIN orders o ON DATE(o.create_time) = u.create_time",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id", "create_time"}},
			"orders": {columns: []string{"id", "create_time"}, indexes: map[string][]string{"idx_create_time": {"create_time"}}},
		},
		map[string]explain.ExplainTableAccess{"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000}},
	)
	style := &Issue{ID: "style", Rule: "sql_style", Type: IssueType("SELECT_STAR"), Severity: analysis.SeverityNotice}
	dml := &Issue{ID: "dml", Rule: "dml", Type: IssueType("UPDATE_NO_WHERE"), Severity: analysis.SeverityWarning}
	cte := &Issue{ID: "cte", Rule: "cte", Type: IssueType("CTE_RECURSIVE"), Severity: analysis.SeverityNotice}
	got := (&diagnosticCoordinator{}).Process(ctx, []*RuleResult{
		(&JoinStaticRule{}).Analyze(ctx),
		(&JoinRule{}).Analyze(ctx),
		{Rule: "sql_style", Issues: []*Issue{style}},
		{Rule: "dml", Issues: []*Issue{dml}},
		{Rule: "cte", Issues: []*Issue{cte}},
	})
	for _, want := range []*Issue{style, dml, cte} {
		if !containsIssue(got, want) {
			t.Fatalf("deferred issue %s was changed", want.ID)
		}
	}
}

func TestJoinCoordinationUnknownEvidenceDoesNotUpgrade(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u JOIN orders o ON DATE(o.create_time) = u.create_time",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id", "create_time"}},
			"orders": {columns: []string{"id", "create_time"}, indexes: map[string][]string{"idx_create_time": {"create_time"}}},
		},
		map[string]explain.ExplainTableAccess{"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000, RawKey: "idx_create_time"}},
	)
	issues := analyzeJoinCoordination(ctx)
	ops := issuesOfType(issues, IssueJoinOnOpCol)
	if len(ops) != 1 {
		t.Fatalf("expected JOIN ON fact: %+v", issues)
	}
	if ops[0].DetailRef != nil && ops[0].DetailRef.ID == OptJoinBlockedExistingIndexDetail.ID {
		t.Fatalf("conflicting EXPLAIN key still upgraded JOIN ON: %+v", ops[0].DetailRef)
	}
}

func TestJoinCoordinationBlockedOnOpUpgradesOnlyItsOwnSide(t *testing.T) {
	// W-1.5 / J-1: DATE(t2.ref_id) blocks idx_ref_id on the t2 side only. The
	// ON fact upgrades to Warning with the blocked index named, t2's
	// JOIN_FULL_SCAN is suppressed and its evidence transferred, while t1's own
	// full scan and the static wildcard notice stay untouched.
	ctx := joinCoordinationContext(t,
		"SELECT * FROM t1 JOIN t2 ON DATE(t2.ref_id) = t1.id",
		map[string]joinCoordTable{
			"t1": {columns: []string{"id"}, indexes: map[string][]string{"idx_t1_id": {"id"}}, rows: 20000},
			"t2": {columns: []string{"id", "ref_id"}, indexes: map[string][]string{"idx_ref_id": {"ref_id"}}, rows: 20000},
		},
		map[string]explain.ExplainTableAccess{
			"t1": {AccessType: "ALL", RowsExaminedPerScan: 20000},
			"t2": {AccessType: "ALL", RowsExaminedPerScan: 20000},
		},
	)
	results := []*RuleResult{(&JoinStaticRule{}).Analyze(ctx), (&JoinRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	if got := len(issuesOfType(before, IssueJoinFullScan)); got != 2 {
		t.Fatalf("JOIN_FULL_SCAN before coordination = %d, want both sides (issues=%+v)", got, before)
	}
	after := (&diagnosticCoordinator{}).Process(ctx, results)

	ops := issuesOfType(after, IssueJoinOnOpCol)
	if len(ops) != 1 || ops[0].Severity != analysis.SeverityWarning {
		t.Fatalf("blocked JOIN ON fact = %+v, want one Warning", ops)
	}
	if ops[0].Table != "t2" || ops[0].TableAlias != "t2" || ops[0].QueryBlockID != 1 {
		t.Fatalf("blocked JOIN ON relation = %s/%s qb=%d, want t2/t2 qb=1", ops[0].Table, ops[0].TableAlias, ops[0].QueryBlockID)
	}
	if len(ops[0].Columns) != 1 || ops[0].Columns[0] != "ref_id" || ops[0].ExprSQL != "DATE(ref_id)" {
		t.Fatalf("blocked JOIN ON identity = columns %v expr %q, want [ref_id] / DATE(ref_id)", ops[0].Columns, ops[0].ExprSQL)
	}
	if ops[0].DetailRef == nil || ops[0].DetailRef.ID != OptJoinBlockedExistingIndexDetail.ID {
		t.Fatalf("blocked JOIN ON detail = %+v, want %s", ops[0].DetailRef, OptJoinBlockedExistingIndexDetail.ID)
	}
	if ops[0].DetailRef.Args["Expression"] != "DATE(ref_id)" || ops[0].DetailRef.Args["Index"] != "idx_ref_id" {
		t.Fatalf("blocked JOIN ON detail args = %+v, want DATE(ref_id) / idx_ref_id", ops[0].DetailRef.Args)
	}
	// Scan evidence from the suppressed t2 side is transferred onto the fact.
	if ops[0].AccessType != "ALL" || ops[0].Rows != 20000 {
		t.Fatalf("blocked JOIN ON evidence = access %s rows %d, want ALL/20000", ops[0].AccessType, ops[0].Rows)
	}

	// Only the explained side's scan is removed; t1 keeps its own diagnosis.
	scans := issuesOfType(after, IssueJoinFullScan)
	if len(scans) != 1 {
		t.Fatalf("JOIN_FULL_SCAN after coordination = %d, want only t1 (issues=%+v)", len(scans), after)
	}
	if scans[0].Table != "t1" || scans[0].TableAlias != "t1" || scans[0].Severity != analysis.SeverityError {
		t.Fatalf("retained JOIN_FULL_SCAN = %s/%s severity %s, want t1/t1 Error", scans[0].Table, scans[0].TableAlias, scans[0].Severity)
	}
	// The unrelated static wildcard notice is not consumed by the upgrade.
	if len(issuesOfType(after, IssueJoinFieldWildcard)) != 1 {
		t.Fatalf("static wildcard notice = %+v, want it preserved", after)
	}
	if len(issuesOfType(after, IssueJoinNoIndex)) != 0 {
		t.Fatalf("indexed side invented JOIN_NO_INDEX: %+v", after)
	}
}

func TestJoinCoordinationLanguageOverrideKeepsRefs(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u JOIN orders o ON DATE(o.create_time) = u.create_time",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id", "create_time"}},
			"orders": {columns: []string{"id", "create_time"}, indexes: map[string][]string{"idx_create_time": {"create_time"}}},
		},
		map[string]explain.ExplainTableAccess{"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000}},
	)
	ctx.Language = "en"
	issues := analyzeJoinCoordination(ctx)
	ops := issuesOfType(issues, IssueJoinOnOpCol)
	if len(ops) != 1 || ops[0].MessageRef == nil || ops[0].DetailRef == nil {
		t.Fatalf("language refs missing: %+v", ops)
	}
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatal(err)
	}
	result := &OptimizeResult{Issues: issues}
	RenderResult(result, catalog, "zh")
	if !strings.Contains(ops[0].Detail, "idx_create_time") || ops[0].Detail == ops[0].DetailRef.Default {
		t.Fatalf("Chinese render did not use the translated detail: %q", ops[0].Detail)
	}
	RenderResult(result, catalog, "fr")
	if !strings.Contains(ops[0].Detail, "idx_create_time") {
		t.Fatalf("request override lost the blocked index: %q", ops[0].Detail)
	}
}

type joinCoordTable struct {
	columns  []string
	indexes  map[string][]string
	colTypes map[string]string
	rows     int64
}

type joinCoordColumnProvider struct {
	columns map[string][]string
}

func (p joinCoordColumnProvider) GetTableColumns(_, table string) []string {
	return p.columns[strings.ToLower(table)]
}

func (p joinCoordColumnProvider) GetPrimaryKeyColumns(_, _ string) []string { return nil }

func analyzeJoinCoordination(ctx *AnalyzeContext) []*Issue {
	var results []*RuleResult
	if ctx.IsEnabled("join_static") {
		results = append(results, (&JoinStaticRule{}).Analyze(ctx))
	}
	if ctx.IsEnabled("join") {
		results = append(results, (&JoinRule{}).Analyze(ctx))
	}
	if ctx.IsEnabled("where_audit") {
		results = append(results, (&WhereAuditRule{}).Analyze(ctx))
	}
	return (&diagnosticCoordinator{}).Process(ctx, results)
}

func joinCoordinationContext(t *testing.T, sql string, tables map[string]joinCoordTable, access map[string]explain.ExplainTableAccess) *AnalyzeContext {
	t.Helper()
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatal(err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	columns := map[string][]string{}
	tableInfos := map[string]*db.TableInfo{}
	for name, table := range tables {
		columns[strings.ToLower(name)] = table.columns
		tableInfos[name] = newJoinCoordTableInfo(name, table)
	}
	if sel, ok := stmt.(*parser.SelectStmt); ok {
		parser.NewFieldResolverWithProvider(parser.NewNameResolutionContext(nil), joinCoordColumnProvider{columns: columns}).ResolveStmt(sel)
	}
	vtable, err := explain.NewVirtualTableBuilder().WithColumnProvider(joinCoordColumnProvider{columns: columns}).WithDefaultDatabase("test").BuildVirtualTable(stmt)
	if err != nil {
		t.Fatal(err)
	}
	ctx := &AnalyzeContext{
		SQL: sql, Stmt: stmt, Language: "en", Schema: "test", RulePolicy: DefaultRulePolicy(), OptimizationConfig: DefaultOptimizationConfig(),
		VTable: vtable, AllPhyTables: vtable.AllPhysicalTables(),
		ExplainJSON: &explain.ExplainResult{QueryBlock: &explain.ExplainQueryBlock{}},
		TableInfos:  keyedTableInfos(tableInfos),
		DBCtx:       &db.DBContext{},
	}
	for _, table := range ctx.AllPhyTables {
		name := strings.ToLower(table.GetRealNameL())
		ta, ok := access[name]
		if !ok {
			ta = explain.ExplainTableAccess{AccessType: "ref", RowsExaminedPerScan: 10, Filtered: 100}
		}
		copied := ta
		if copied.TableName == "" {
			copied.TableName = table.GetRealNameO()
		}
		table.TableAccess = &copied
		table.ExplainBinding = &explain.ExplainRelationBinding{Status: explain.ExplainRelationMapped, QueryBlockID: table.QueryBlockID, TableAccess: table.TableAccess}
	}
	return ctx
}

func newJoinCoordTableInfo(tableName string, table joinCoordTable) *db.TableInfo {
	meta := &db.TableMeta{
		Name: tableName, Schema: "test", Rows: table.rows,
		ColumnMap: collections.NewMap[string, *db.TableColumnMeta](),
		Indexes:   collections.NewMap[string, *db.TableIndexMeta](),
	}
	var indexInfos []*db.TableIndexInfo
	for _, column := range table.columns {
		dataType := "bigint"
		if table.colTypes != nil && table.colTypes[column] != "" {
			dataType = table.colTypes[column]
		}
		meta.ColumnMap.Set(column, &db.TableColumnMeta{Name: column, NameL: column, TableName: tableName, DataType: dataType, ColumnType: dataType})
	}
	for name, cols := range table.indexes {
		metaCols := make([]*db.IndexColMeta, len(cols))
		for i, column := range cols {
			metaCols[i] = &db.IndexColMeta{IndexName: name, ColumnName: column, ColumnNameL: column, SeqInIndex: i + 1}
		}
		indexMeta := &db.TableIndexMeta{Table: tableName, Name: name, Columns: metaCols}
		meta.Indexes.Set(name, indexMeta)
		indexInfos = append(indexInfos, &db.TableIndexInfo{Meta: indexMeta, Stats: &db.IndexStats{}})
	}
	info := &db.TableInfo{
		Meta:            meta,
		Indexes:         indexInfos,
		ColIndexes:      map[string][]*db.TableIndexInfo{},
		FirstColIndexes: map[string][]*db.TableIndexInfo{},
	}
	for _, index := range indexInfos {
		if index == nil || index.Meta == nil || len(index.Meta.Columns) == 0 {
			continue
		}
		first := index.Meta.Columns[0].ColumnNameL
		info.FirstColIndexes[first] = append(info.FirstColIndexes[first], index)
		for _, col := range index.Meta.Columns {
			info.ColIndexes[col.ColumnNameL] = append(info.ColIndexes[col.ColumnNameL], index)
		}
	}
	return info
}
