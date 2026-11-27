package optimizer

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

func TestSanitizeIndexColumns(t *testing.T) {
	cols := []string{" log_text ", "LOG_TEXT", "", "created_at", "created_at", "id"}
	got := sanitizeIndexColumns(cols)
	want := []string{"log_text", "created_at", "id"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sanitizeIndexColumns() = %v, want %v", got, want)
	}
}

func TestSimpleIndexSuggestion_DedupColumnsInActionSQL(t *testing.T) {
	ctx := &AnalyzeContext{
		Language:           "en",
		Schema:             testRelationDatabase(),
		OptimizationConfig: DefaultOptimizationConfig(),
	}
	issue := &Issue{
		ID:      "EXP001",
		Table:   "logs",
		Columns: []string{"log_text", "log_text", "created_at", "created_at"},
	}

	sugs := simpleIndexSuggestion(ctx, "logs", issue)
	if len(sugs) != 1 {
		t.Fatalf("expected 1 suggestion, got %d", len(sugs))
	}
	if len(sugs[0].Actions) != 1 {
		t.Fatalf("expected 1 action, got %d", len(sugs[0].Actions))
	}

	gotSQL := sugs[0].Actions[0].SQL
	wantSQL := "CREATE INDEX `idx_logs_log_text_created_at` ON `test`.`logs` (`log_text`, `created_at`)"
	if gotSQL != wantSQL {
		t.Fatalf("action SQL = %q, want %q", gotSQL, wantSQL)
	}

	if !reflect.DeepEqual(sugs[0].IndexColumns, []string{"log_text", "created_at"}) {
		t.Fatalf("IndexColumns = %v, want [log_text created_at]", sugs[0].IndexColumns)
	}
}

func TestBuildIndexBasisLocalizesEvidence(t *testing.T) {
	stats := &db.TableStats{
		TotalRows: 3021154,
		Columns: []*db.ColumnStats{{
			Name:          "sku",
			DistinctCount: 98091,
		}},
	}
	stats.InitColumnsMap()
	tableInfo := &db.TableInfo{Stats: stats}

	enCtx := &AnalyzeContext{Language: "en"}
	if got, want := buildIndexBasis(enCtx, tableInfo, []string{"sku"}), "table rows=3021154; columns=[sku (cardinality=98091, selectivity=3.25%)]"; got != want {
		t.Fatalf("english basis = %q, want %q", got, want)
	}

	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatalf("load zh translations: %v", err)
	}

	zhCtx := &AnalyzeContext{Language: "zh-CN", Catalog: catalog}
	if got, want := buildIndexBasis(zhCtx, tableInfo, []string{"sku"}), "表行数=3021154；相关列=[sku（基数=98091，选择度=3.25%）]"; got != want {
		t.Fatalf("chinese basis = %q, want %q", got, want)
	}
}

func TestBuildIndexSuggestion_DedupColumnsInActionSQL(t *testing.T) {
	tableInfo := &db.TableInfo{
		Meta: &db.TableMeta{
			Schema: testRelationDatabase(),
			Name:   "logs",
			Columns: []*db.TableColumnMeta{
				{Name: "log_text", NameL: "log_text"},
				{Name: "created_at", NameL: "created_at"},
			},
		},
	}
	ctx := &AdvisorContext{
		AnalyzeContext: &AnalyzeContext{
			Language:           "en",
			Schema:             testRelationDatabase(),
			OptimizationConfig: DefaultOptimizationConfig(),
			TableInfos:         keyedTableInfos(map[string]*db.TableInfo{"logs": tableInfo}),
		},
	}
	candidate := &candidateIndex{
		columnNames: []string{"log_text", "LOG_TEXT", "created_at", "created_at"},
		joinCols:    "log_text,log_text,created_at,created_at",
	}

	sug := buildIndexSuggestion(ctx, "logs", candidate, "", tableInfo)
	if sug == nil {
		t.Fatal("expected suggestion not nil")
	}
	if len(sug.Actions) != 1 {
		t.Fatalf("expected 1 action, got %d", len(sug.Actions))
	}

	gotSQL := sug.Actions[0].SQL
	wantSQL := "CREATE INDEX `idx_logs_log_text_created_at` ON `test`.`logs` (`log_text`, `created_at`)"
	if gotSQL != wantSQL {
		t.Fatalf("action SQL = %q, want %q", gotSQL, wantSQL)
	}

	if !reflect.DeepEqual(sug.IndexColumns, []string{"log_text", "created_at"}) {
		t.Fatalf("IndexColumns = %v, want [log_text created_at]", sug.IndexColumns)
	}
	if sug.Priority != 8 {
		t.Fatalf("Priority = %d, want stable non-local-cost priority 8", sug.Priority)
	}
}

func TestBuildIndexSuggestion_RejectsUnknownPhysicalColumn(t *testing.T) {
	ctx := &AdvisorContext{
		AnalyzeContext: &AnalyzeContext{
			Language:           "en",
			OptimizationConfig: DefaultOptimizationConfig(),
		},
	}
	tableInfo := mockIndexCandidateTableInfo("order_items", 100000, map[string]int64{
		"sku":   10000,
		"qty":   5,
		"price": 30000,
	})
	candidate := &candidateIndex{
		columnNames: []string{"qty", "item_total", "sku", "price"},
	}

	if sug := buildIndexSuggestion(ctx, "order_items", candidate, "", tableInfo); sug != nil {
		t.Fatalf("expected unknown aggregate alias to reject suggestion, got %#v", sug)
	}
}

func TestCandidateIndexesForConjunct_EnumeratesRangeLeadingAlternatives(t *testing.T) {
	for _, sqlOrder := range [][]string{{"qty", "price"}, {"price", "qty"}} {
		t.Run(strings.Join(sqlOrder, "_then_"), func(t *testing.T) {
			tableInfo := mockIndexCandidateTableInfo("order_items", 2992006, map[string]int64{
				"sku":   93565,
				"qty":   5,
				"price": 35415,
			})
			pt := explain.NewVirtualTable(parser.NewCIStr("order_items"), explain.VTablePhysical, nil)
			pt.RealName = parser.NewCIStr("order_items")
			pt.Schema = parser.NewCIStr(testRelationDatabase())
			pt.AllColumns.Add("sku")
			pt.AllColumns.Add("qty")
			pt.AllColumns.Add("price")
			pt.AvailableColumns.Add(explain.NewVirtualField(&parser.ColumnName{Name: parser.NewCIStr("sku")}, explain.VFieldSelect))
			pt.AvailableColumns.Add(explain.NewVirtualField(&parser.ColumnName{Name: parser.NewCIStr("qty")}, explain.VFieldSelect))
			pt.AvailableColumns.Add(explain.NewVirtualField(&parser.ColumnName{Name: parser.NewCIStr("price")}, explain.VFieldSelect))

			conjunct := explain.NewConjunct()
			for _, column := range sqlOrder {
				conjunct.AppendCondition(&explain.OpCondition{
					ColumnL: column,
					Code:    explain.OpConditionCodeRange,
				})
			}

			ctx := &AdvisorContext{AnalyzeContext: &AnalyzeContext{
				Language:           "en",
				OptimizationConfig: DefaultOptimizationConfig(),
			}}
			candidates, warnings := candidateIndexesForConjuncts(ctx, pt, tableInfo, []*explain.Conjunct{conjunct}, nil)
			if len(warnings) != 0 {
				t.Fatalf("unexpected warnings: %#v", warnings)
			}

			leaders := make(map[string]bool)
			for _, candidate := range candidates {
				if len(candidate.columnNames) > 0 {
					leaders[strings.ToLower(candidate.columnNames[0])] = true
				}
			}
			if !leaders["qty"] || !leaders["price"] {
				t.Fatalf("range-leading candidates = %v, want both qty and price; candidates=%#v", leaders, candidates)
			}
		})
	}
}

func TestCandidateIndexesKeepLocalEqualityBeforeCorrelatedKey(t *testing.T) {
	for _, tc := range []struct {
		name, predicate, version string
		existingCols             []string
		want                     bool
	}{
		{"correlated", "d.parent_id = p.id AND d.code = 7", "8.0.36", []string{"parent_id", "code"}, true},
		{"reversed operands", "9 = d.code AND p.id = d.parent_id", "8.0.16", []string{"parent_id", "code"}, true},
		{"existing key with trailing column", "d.parent_id = p.id AND d.code = 7", "8.0.36", []string{"parent_id", "code", "id"}, true},
		{"without existing key", "d.parent_id = p.id AND d.code = 7", "8.0.36", nil, true},
		{"repeated local equality", "d.parent_id = p.id AND d.code = 7 AND d.code = 7", "8.0.36", []string{"parent_id", "code"}, true},
		{"predicate order swapped", "d.code = 7 AND d.parent_id = p.id", "8.0.36", []string{"parent_id", "code"}, true},
		{"disjunction rejects independent covering shortcut", "d.parent_id = p.id OR d.code = 7", "8.0.36", []string{"parent_id", "code"}, false},
		{"both columns local", "d.parent_id = d.id AND d.code = 7", "8.0.36", []string{"parent_id", "code"}, false},
		{"prior to EXISTS semijoin support", "d.parent_id = p.id AND d.code = 7", "8.0.15", []string{"parent_id", "code"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const main = "SELECT p.id FROM parents p WHERE EXISTS (SELECT 1 FROM details d WHERE "
			parsed, err := parser.ParseOneStmt(main + tc.predicate + ")")
			if err != nil {
				t.Fatal(err)
			}
			stmt := parser.ConvertTiDBStmtToCustom(parsed)
			root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(testRelationDatabase()).WithColumnProvider(indexSuggestionColumnProvider{
				"parents": {"id"}, "details": {"id", "parent_id", "code"},
			}).BuildVirtualTable(stmt)
			if err != nil {
				t.Fatal(err)
			}
			var detail *explain.VirtualTable
			for _, table := range root.AllPhysicalTables() {
				if table.GetNameL() == "d" {
					detail = table
				}
			}
			if detail == nil {
				t.Fatal("bound detail occurrence missing")
			}
			info := mockIndexCandidateTableInfo("details", 120000, map[string]int64{"id": 120000, "parent_id": 60000, "code": 1000})
			info.Stats.MySQLVersion = util.ParseVersion(tc.version)
			info.Meta.Engine = "InnoDB"
			for _, column := range info.Meta.Columns {
				column.DataTypeClass = db.ColumnDataTypeInt
			}
			ctx := &AdvisorContext{AnalyzeContext: &AnalyzeContext{Language: "en", OptimizationConfig: DefaultOptimizationConfig()}}
			var existing []*db.VirtualIndex
			if len(tc.existingCols) > 0 {
				existing = []*db.VirtualIndex{db.NewVirtualIndex("details", "bound_key", tc.existingCols, &db.IndexStats{})}
			}
			candidates, _ := candidateIndexesForConjuncts(ctx, detail, info, detail.WhereDNF.Conjuncts, existing)
			found := false
			for _, candidate := range candidates {
				found = found || columnsEqual(candidate.columnNames, []string{"code", "parent_id"})
			}
			if found != tc.want {
				t.Fatalf("found filter-leading covering index = %v, want %v (candidates=%#v)", found, tc.want, candidates)
			}
		})
	}
}

func TestCorrelatedExistsDriverRolesByQueryBlockOwnership(t *testing.T) {
	buildRoot := func(t *testing.T, sql string, schema indexSuggestionColumnProvider) *explain.VirtualTable {
		t.Helper()
		parsed, err := parser.ParseOneStmt(sql)
		if err != nil {
			t.Fatal(err)
		}
		stmt := parser.ConvertTiDBStmtToCustom(parsed)
		root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(testRelationDatabase()).
			WithColumnProvider(schema).BuildVirtualTable(stmt)
		if err != nil {
			t.Fatal(err)
		}
		return root
	}
	makeInnoDB80Info := func(name string, rows int64, cols map[string]int64) *db.TableInfo {
		info := mockIndexCandidateTableInfo(name, rows, cols)
		info.Stats.MySQLVersion = util.ParseVersion("8.0.36")
		info.Meta.Engine = "InnoDB"
		for _, col := range info.Meta.Columns {
			col.DataTypeClass = db.ColumnDataTypeInt
		}
		return info
	}
	findTable := func(t *testing.T, root *explain.VirtualTable, alias string) *explain.VirtualTable {
		t.Helper()
		for _, tbl := range root.AllPhysicalTables() {
			if tbl.GetNameL() == alias {
				return tbl
			}
		}
		t.Fatalf("table alias %q not found", alias)
		return nil
	}

	t.Run("3-level nested EXISTS middle table generates filter-leading driver candidate", func(t *testing.T) {
		sql := `SELECT a.id FROM accounts a
		WHERE EXISTS (
			SELECT 1 FROM invoices i WHERE i.account_id = a.id
			AND EXISTS (
				SELECT 1 FROM shipments s WHERE s.invoice_id = i.id AND s.tenant_id = 1 AND s.region_code = 'US'
				AND EXISTS (SELECT 1 FROM parcel_events e WHERE e.shipment_id = s.id AND e.kind = 'DELIVERED')
			)
		) ORDER BY a.id LIMIT 20`
		schema := indexSuggestionColumnProvider{
			"accounts":      {"id"},
			"invoices":      {"id", "account_id"},
			"shipments":     {"id", "invoice_id", "tenant_id", "region_code"},
			"parcel_events": {"id", "shipment_id", "kind"},
		}
		root := buildRoot(t, sql, schema)
		shipments := findTable(t, root, "s")
		if len(shipments.WhereSubs) != 1 {
			t.Fatalf("expected middle table shipments to have 1 WhereSub, got %d", len(shipments.WhereSubs))
		}
		shipments.PKColumns.Add("id")
		info := makeInnoDB80Info("shipments", 500000, map[string]int64{
			"id": 500000, "invoice_id": 250000, "tenant_id": 100, "region_code": 10,
		})
		existing := []*db.VirtualIndex{db.NewVirtualIndex("shipments", "idx_inv_tenant_region", []string{"invoice_id", "tenant_id", "region_code"}, &db.IndexStats{})}

		for _, withRoot := range []bool{true, false} {
			name := "with_root_vtable"
			var vtable *explain.VirtualTable
			if withRoot {
				vtable = root
			} else {
				name = "without_root_vtable"
			}
			t.Run(name, func(t *testing.T) {
				ctx := &AdvisorContext{AnalyzeContext: &AnalyzeContext{
					Language:           "en",
					VTable:             vtable,
					OptimizationConfig: DefaultOptimizationConfig(),
				}}
				candidates, _ := candidateIndexesForConjuncts(ctx, shipments, info, shipments.WhereDNF.Conjuncts, existing)
				found := false
				for _, c := range candidates {
					if columnsEqual(c.columnNames, []string{"region_code", "tenant_id", "invoice_id"}) {
						found = true
					}
				}
				if !found {
					t.Fatalf("expected middle-table driver candidate (region_code, tenant_id, invoice_id), got %#v", candidates)
				}
			})
		}
	})

	t.Run("ordinary INNER JOIN does not trigger correlated-EXISTS driver roles", func(t *testing.T) {
		sql := `SELECT o.id FROM orders o INNER JOIN customers c ON o.customer_id = c.id WHERE o.customer_id = c.id AND o.status = 'PAID'`
		schema := indexSuggestionColumnProvider{
			"orders":    {"id", "customer_id", "status"},
			"customers": {"id"},
		}
		root := buildRoot(t, sql, schema)
		orders := findTable(t, root, "o")
		info := makeInnoDB80Info("orders", 200000, map[string]int64{"id": 200000, "customer_id": 100000, "status": 5})

		for _, vtable := range []*explain.VirtualTable{root, nil} {
			local, corr := correlatedExistsDriverRoles(vtable, orders, info, orders.WhereDNF.Conjuncts[0])
			if len(local) != 0 || len(corr) != 0 {
				t.Fatalf("ordinary INNER JOIN must not produce correlated-EXISTS roles, got local=%v corr=%v", local, corr)
			}
		}
	})

	t.Run("multi-table EXISTS block distinguishes ancestor correlation from same-block join", func(t *testing.T) {
		sql := `SELECT i.id FROM invoices i
		WHERE EXISTS (
			SELECT 1 FROM shipments s JOIN warehouses w ON s.wh_id = w.id
			WHERE s.invoice_id = i.id AND s.wh_id = w.id AND s.tenant_id = 1 AND w.active = 1
		)`
		schema := indexSuggestionColumnProvider{
			"invoices":   {"id"},
			"shipments":  {"id", "invoice_id", "wh_id", "tenant_id"},
			"warehouses": {"id", "active"},
		}
		root := buildRoot(t, sql, schema)
		shipments := findTable(t, root, "s")
		info := makeInnoDB80Info("shipments", 500000, map[string]int64{"id": 500000, "invoice_id": 250000, "wh_id": 50, "tenant_id": 100})
		local, corr := correlatedExistsDriverRoles(root, shipments, info, shipments.WhereDNF.Conjuncts[0])
		if !columnsEqual(local, []string{"tenant_id"}) {
			t.Fatalf("local columns = %v, want [tenant_id] (excluding warehouses.active)", local)
		}
		if !columnsEqual(corr, []string{"invoice_id"}) {
			t.Fatalf("correlated columns = %v, want [invoice_id] (excluding same-block wh_id)", corr)
		}
	})

	t.Run("NOT EXISTS and IN subqueries do not emit positive EXISTS driver roles", func(t *testing.T) {
		schema := indexSuggestionColumnProvider{
			"parents": {"id"},
			"details": {"id", "parent_id", "code"},
		}
		for _, tc := range []struct {
			name, sql string
		}{
			{"NOT EXISTS", "SELECT p.id FROM parents p WHERE NOT EXISTS (SELECT 1 FROM details d WHERE d.parent_id = p.id AND d.code = 7)"},
			{"IN subquery", "SELECT p.id FROM parents p WHERE p.id IN (SELECT d.parent_id FROM details d WHERE d.parent_id = p.id AND d.code = 7)"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				root := buildRoot(t, tc.sql, schema)
				detail := findTable(t, root, "d")
				info := makeInnoDB80Info("details", 120000, map[string]int64{"id": 120000, "parent_id": 60000, "code": 1000})
				local, corr := correlatedExistsDriverRoles(root, detail, info, detail.WhereDNF.Conjuncts[0])
				if len(local) != 0 || len(corr) != 0 {
					t.Fatalf("%s must not produce positive EXISTS driver roles, got local=%v corr=%v", tc.name, local, corr)
				}
			})
		}
	})

	t.Run("over-wide correlated driver is not silently truncated when exceeding MaxIndexColumns", func(t *testing.T) {
		sql := `SELECT a.id FROM accounts a WHERE EXISTS (
			SELECT 1 FROM shipments s WHERE s.account_id = a.id AND s.tenant_id = 1 AND s.region_code = 'US'
		)`
		schema := indexSuggestionColumnProvider{
			"accounts":  {"id"},
			"shipments": {"id", "account_id", "tenant_id", "region_code"},
		}
		root := buildRoot(t, sql, schema)
		shipments := findTable(t, root, "s")
		info := makeInnoDB80Info("shipments", 500000, map[string]int64{"id": 500000, "account_id": 250000, "tenant_id": 100, "region_code": 10})
		cfg := DefaultOptimizationConfig()
		cfg.MaxIndexColumns = 2
		ctx := &AdvisorContext{AnalyzeContext: &AnalyzeContext{
			Language:           "en",
			VTable:             root,
			OptimizationConfig: cfg,
		}}
		candidates, _ := candidateIndexesForConjuncts(ctx, shipments, info, shipments.WhereDNF.Conjuncts, nil)
		for _, c := range candidates {
			if len(c.columnNames) > 2 {
				t.Fatalf("candidate exceeded MaxIndexColumns=2: %v", c.columnNames)
			}
			if columnsEqual(c.columnNames, []string{"region_code", "tenant_id"}) {
				t.Fatalf("correlated driver must not be silently truncated to local columns only: %#v", candidates)
			}
		}
	})
}

type indexSuggestionColumnProvider map[string][]string

func (p indexSuggestionColumnProvider) GetTableColumns(_, table string) []string {
	return p[table]
}

func (p indexSuggestionColumnProvider) GetPrimaryKeyColumns(_, _ string) []string {
	return nil
}

type streamRuntimeColumnProvider struct{}

func (streamRuntimeColumnProvider) GetTableColumns(_, table string) []string {
	if table != "stream_runtime_log" {
		return nil
	}
	return []string{"id", "created_at", "app_name", "stream_id", "frame", "send_bytes", "recv_bytes", "kbps_send_30", "kbps_recv_30"}
}

func (streamRuntimeColumnProvider) GetPrimaryKeyColumns(_, table string) []string {
	if table == "stream_runtime_log" {
		return []string{"id"}
	}
	return nil
}

func TestHandleMissingIndex_RetainsSelectiveCompositeOfLowDistinctRatioColumns(t *testing.T) {
	const sql = "SELECT * FROM stream_runtime_log WHERE app_name = 'live_test-100001' AND stream_id = 'ZVjlJ1' ORDER BY id DESC LIMIT 2"
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL: %v", err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	pt, err := explain.NewVirtualTableBuilder().
		WithDefaultDatabase(testRelationDatabase()).
		WithColumnProvider(streamRuntimeColumnProvider{}).
		BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build virtual table: %v", err)
	}
	pt.TableAccess = &explain.ExplainTableAccess{AccessType: "index", RowsExaminedPerScan: 2}

	tableInfo := mockIndexCandidateTableInfo("stream_runtime_log", 3_000_000, map[string]int64{
		"id":        3_000_000,
		"app_name":  100,
		"stream_id": 1000,
	})
	ctx := &AdvisorContext{AnalyzeContext: &AnalyzeContext{
		SQL:                sql,
		Stmt:               stmt,
		Schema:             testRelationDatabase(),
		VTable:             pt,
		TableInfos:         keyedTableInfos(map[string]*db.TableInfo{"stream_runtime_log": tableInfo}),
		Language:           "en",
		OptimizationConfig: DefaultOptimizationConfig(),
	}}

	issues := handleMissingIndexByNew(ctx, pt, tableInfo, pt.WhereDNF.Conjuncts, nil)
	if len(issues) != 1 || len(issues[0].Suggestions) != 1 {
		t.Fatalf("issues = %#v, want one actionable composite-index suggestion", issues)
	}
	suggestion := issues[0].Suggestions[0]
	if got, want := suggestion.IndexColumns, []string{"stream_id", "app_name"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("index columns = %v, want %v", got, want)
	}
	if len(suggestion.Actions) != 1 || !strings.Contains(suggestion.Actions[0].SQL, "(`stream_id`, `app_name`)") {
		t.Fatalf("actions = %#v, want executable composite-index DDL", suggestion.Actions)
	}
}

func TestHandleMissingIndex_AdmitsLowDistinctRatioCompositeForEvaluation(t *testing.T) {
	const sql = "SELECT id FROM events WHERE enabled = 1 AND status = 'ready'"
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL: %v", err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	pt, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(testRelationDatabase()).WithColumnProvider(indexSuggestionColumnProvider{
		"events": {"id", "enabled", "status"},
	}).BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build virtual table: %v", err)
	}
	pt.TableAccess = &explain.ExplainTableAccess{AccessType: "ALL", RowsExaminedPerScan: 3_000_000}

	tableInfo := mockIndexCandidateTableInfo("events", 3_000_000, map[string]int64{
		"id":      3_000_000,
		"enabled": 2,
		"status":  4,
	})
	ctx := &AdvisorContext{AnalyzeContext: &AnalyzeContext{
		SQL:                sql,
		Stmt:               stmt,
		Schema:             testRelationDatabase(),
		VTable:             pt,
		TableInfos:         keyedTableInfos(map[string]*db.TableInfo{"events": tableInfo}),
		Language:           "en",
		OptimizationConfig: DefaultOptimizationConfig(),
	}}

	issues := handleMissingIndexByNew(ctx, pt, tableInfo, pt.WhereDNF.Conjuncts, nil)
	if len(issues) != 1 || issues[0].Type != IssueFullTableScan || len(issues[0].Suggestions) == 0 {
		t.Fatalf("legal low-NDV composite must reach evaluation: %+v", issues)
	}
	got := make([][]string, 0, len(issues[0].Suggestions))
	for _, suggestion := range issues[0].Suggestions {
		got = append(got, suggestion.IndexColumns)
	}
	want := [][]string{{"status", "enabled"}, {"status", "enabled", "id"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("narrow and covering columns=%v, want %v", got, want)
	}
}

func TestHandleMissingIndex_AggregateAliasAndRangeAlternatives(t *testing.T) {
	const sql = "SELECT sku, SUM(qty * price) AS item_total FROM order_items WHERE qty >= 2 AND price >= 10 GROUP BY sku ORDER BY item_total DESC LIMIT 50"
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL: %v", err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	pt, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(testRelationDatabase()).WithColumnProvider(indexSuggestionColumnProvider{
		"order_items": {"id", "order_id", "sku", "qty", "price", "created_at"},
	}).BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build virtual table: %v", err)
	}
	pt.TableAccess = &explain.ExplainTableAccess{AccessType: "ALL", RowsExaminedPerScan: 2992006}

	tableInfo := mockIndexCandidateTableInfo("order_items", 2992006, map[string]int64{
		"sku":   93565,
		"qty":   5,
		"price": 35415,
	})
	ctx := &AdvisorContext{AnalyzeContext: &AnalyzeContext{
		SQL:                sql,
		Stmt:               stmt,
		Schema:             testRelationDatabase(),
		VTable:             pt,
		TableInfos:         keyedTableInfos(map[string]*db.TableInfo{"order_items": tableInfo}),
		Language:           "en",
		OptimizationConfig: DefaultOptimizationConfig(),
	}}
	issues := handleMissingIndexByNew(ctx, pt, tableInfo, pt.WhereDNF.Conjuncts, nil)
	if len(issues) != 1 {
		t.Fatalf("issues = %d, want one issue containing alternatives", len(issues))
	}
	if len(issues[0].Suggestions) < 2 {
		t.Fatalf("suggestions = %d, want range-leading alternatives", len(issues[0].Suggestions))
	}

	want := map[string]bool{
		"price,qty,sku": false,
		"qty,price,sku": false,
	}
	for _, suggestion := range issues[0].Suggestions {
		if strings.Contains(suggestion.Reason, "eliminates filesort") || strings.Contains(suggestion.Reason, "filtered via ICP") {
			t.Fatalf("aggregate ordering was incorrectly satisfied: %s", suggestion.Reason)
		}
		columns := strings.ToLower(strings.Join(suggestion.IndexColumns, ","))
		if strings.Contains(columns, "item_total") || strings.Contains(suggestion.Actions[0].SQL, "item_total") {
			t.Fatalf("aggregate alias leaked into executable suggestion: %#v", suggestion)
		}
		if _, ok := want[columns]; ok {
			want[columns] = true
		}
	}
	for columns, found := range want {
		if !found {
			t.Fatalf("missing candidate %s; suggestions=%#v", columns, issues[0].Suggestions)
		}
	}
}

func TestGetColumnSelectivity_ReturnsClampedDistinctRatio(t *testing.T) {
	tableInfo := mockIndexCandidateTableInfo("items", 100, map[string]int64{
		"normal": 25,
		"capped": 200,
	})
	if got := getColumnSelectivity(tableInfo, "normal"); got != 0.25 {
		t.Fatalf("normal distinct ratio = %v, want 0.25", got)
	}
	if got := getColumnSelectivity(tableInfo, "capped"); got != 1 {
		t.Fatalf("capped distinct ratio = %v, want 1", got)
	}
	if got := getColumnSelectivity(tableInfo, "missing"); got != 0 {
		t.Fatalf("missing-column distinct ratio = %v, want 0", got)
	}
}

func mockIndexCandidateTableInfo(table string, rows int64, columns map[string]int64) *db.TableInfo {
	meta := &db.TableMeta{Name: table, Rows: rows}
	stats := &db.TableStats{Table: table, TotalRows: rows}
	for name, distinct := range columns {
		meta.Columns = append(meta.Columns, &db.TableColumnMeta{Name: name, NameL: strings.ToLower(name), DataType: "bigint"})
		stats.Columns = append(stats.Columns, &db.ColumnStats{Name: name, DataType: "bigint", DistinctCount: distinct})
	}
	stats.InitColumnsMap()
	return &db.TableInfo{Meta: meta, Stats: stats}
}

func TestJoinRuleCheckJoinIndex_DedupIssueColumns(t *testing.T) {
	rule := &JoinRule{}
	pt := explain.NewVirtualTable(parser.NewCIStr("logs"), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr("logs")
	pt.Schema = parser.NewCIStr(testRelationDatabase())
	pt.TableAccess = &explain.ExplainTableAccess{
		AccessType:          "ALL",
		RowsExaminedPerScan: 1000,
	}
	pt.JoinFields = explain.NewVirtualFieldSet()

	newJoinCol := func(name string) *parser.ColumnName {
		return &parser.ColumnName{
			Table: parser.NewCIStr("logs"),
			Name:  parser.NewCIStr(name),
		}
	}
	pt.JoinFields.Add(explain.NewVirtualField(newJoinCol("log_text"), explain.VFieldJoinOn))
	pt.JoinFields.Add(explain.NewVirtualField(newJoinCol("log_text"), explain.VFieldJoinOn))
	pt.JoinFields.Add(explain.NewVirtualField(newJoinCol("created_at"), explain.VFieldJoinOn))
	pt.JoinFields.Add(explain.NewVirtualField(newJoinCol("created_at"), explain.VFieldJoinOn))

	ctx := &AnalyzeContext{
		Language:           "en",
		Schema:             testRelationDatabase(),
		OptimizationConfig: DefaultOptimizationConfig(),
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"logs": {
				ColIndexes: map[string][]*db.TableIndexInfo{},
			},
		}),
	}

	issues := rule.checkJoinIndex(ctx, pt, 0)
	if len(issues) != 1 {
		t.Fatalf("expected 1 issue, got %d", len(issues))
	}

	got := issues[0].Columns
	want := []string{"log_text", "created_at"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("issue columns = %v, want %v", got, want)
	}
}

func TestJoinRuleCheckJoinIndex_DedupSameColumnsAcrossJoinIDs(t *testing.T) {
	rule := &JoinRule{}
	pt := explain.NewVirtualTable(parser.NewCIStr("logs"), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr("logs")
	pt.Schema = parser.NewCIStr(testRelationDatabase())
	pt.TableAccess = &explain.ExplainTableAccess{
		AccessType:          "ALL",
		RowsExaminedPerScan: 1000,
	}
	pt.JoinFields = explain.NewVirtualFieldSet()

	newJoinCol := func(name string) *parser.ColumnName {
		return &parser.ColumnName{
			Table: parser.NewCIStr("logs"),
			Name:  parser.NewCIStr(name),
		}
	}
	addJoinField := func(joinID int, col string) {
		vf := explain.NewVirtualField(newJoinCol(col), explain.VFieldJoinOn)
		vf.JoinID = joinID
		pt.JoinFields.Add(vf)
	}

	addJoinField(1, "a")
	addJoinField(1, "b")
	addJoinField(2, "a")
	addJoinField(2, "b")

	ctx := &AnalyzeContext{
		Language:           "en",
		Schema:             testRelationDatabase(),
		OptimizationConfig: DefaultOptimizationConfig(),
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"logs": {
				ColIndexes: map[string][]*db.TableIndexInfo{},
			},
		}),
	}

	issues := rule.checkJoinIndex(ctx, pt, 0)
	if len(issues) != 1 {
		t.Fatalf("expected 1 issue, got %d", len(issues))
	}

	got := strings.ToLower(strings.Join(issues[0].Columns, ","))
	if got != "a,b" {
		t.Fatalf("issue columns = %q, want %q", got, "a,b")
	}
}

func TestJoinRuleCheckJoinIndex_KeepLongestWhenPrefixCovered(t *testing.T) {
	rule := &JoinRule{}
	pt := explain.NewVirtualTable(parser.NewCIStr("logs"), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr("logs")
	pt.Schema = parser.NewCIStr(testRelationDatabase())
	pt.TableAccess = &explain.ExplainTableAccess{
		AccessType:          "ALL",
		RowsExaminedPerScan: 1000,
	}
	pt.JoinFields = explain.NewVirtualFieldSet()

	newJoinCol := func(name string) *parser.ColumnName {
		return &parser.ColumnName{
			Table: parser.NewCIStr("logs"),
			Name:  parser.NewCIStr(name),
		}
	}
	addJoinField := func(joinID int, col string) {
		vf := explain.NewVirtualField(newJoinCol(col), explain.VFieldJoinOn)
		vf.JoinID = joinID
		pt.JoinFields.Add(vf)
	}

	// joinID=1 -> (a)
	addJoinField(1, "a")
	// joinID=2 -> (a,b)
	addJoinField(2, "a")
	addJoinField(2, "b")
	// joinID=3 -> (a,b,c)
	addJoinField(3, "a")
	addJoinField(3, "b")
	addJoinField(3, "c")
	// joinID=4 -> (a,d) 非前缀覆盖，需保留
	addJoinField(4, "a")
	addJoinField(4, "d")

	ctx := &AnalyzeContext{
		Language:           "en",
		Schema:             testRelationDatabase(),
		OptimizationConfig: DefaultOptimizationConfig(),
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"logs": {
				ColIndexes: map[string][]*db.TableIndexInfo{},
			},
		}),
	}

	issues := rule.checkJoinIndex(ctx, pt, 0)
	if len(issues) != 2 {
		t.Fatalf("expected 2 issues, got %d", len(issues))
	}

	got := map[string]bool{}
	for _, issue := range issues {
		got[strings.ToLower(strings.Join(issue.Columns, ","))] = true
	}

	if !got["a,b,c"] || !got["a,d"] {
		t.Fatalf("unexpected issue columns set: %+v", got)
	}
	if got["a"] || got["a,b"] {
		t.Fatalf("prefix-covered candidates should be removed, got: %+v", got)
	}
}

func TestJoinRuleCheckJoinIndex_MultiColumnJoinNeedsAllColumnsCovered(t *testing.T) {
	rule := &JoinRule{}
	pt := explain.NewVirtualTable(parser.NewCIStr("logs"), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr("logs")
	pt.Schema = parser.NewCIStr(testRelationDatabase())
	pt.TableAccess = &explain.ExplainTableAccess{
		AccessType:          "ALL",
		RowsExaminedPerScan: 1000,
	}
	pt.JoinFields = explain.NewVirtualFieldSet()

	addJoinField := func(joinID int, col string) {
		vf := explain.NewVirtualField(&parser.ColumnName{
			Table: parser.NewCIStr("logs"),
			Name:  parser.NewCIStr(col),
		}, explain.VFieldJoinOn)
		vf.JoinID = joinID
		pt.JoinFields.Add(vf)
	}
	addJoinField(1, "a")
	addJoinField(1, "b")

	idxA := newTableIndexInfo("idx_a", "logs", "a")
	ctx := &AnalyzeContext{
		Language:           "en",
		Schema:             testRelationDatabase(),
		OptimizationConfig: DefaultOptimizationConfig(),
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"logs": {
				Indexes: []*db.TableIndexInfo{idxA},
				ColIndexes: map[string][]*db.TableIndexInfo{
					"a": {idxA},
				},
				CompositeIndexCols: map[string][]*db.TableIndexInfo{},
			},
		}),
	}

	issues := rule.checkJoinIndex(ctx, pt, 0)
	if len(issues) != 1 {
		t.Fatalf("expected 1 issue, got %d", len(issues))
	}
	if got := strings.ToLower(strings.Join(issues[0].Columns, ",")); got != "a,b" {
		t.Fatalf("issue columns = %q, want %q", got, "a,b")
	}
}

func TestJoinRuleCheckJoinIndex_MultiColumnJoinRequiresOneCompletePrefix(t *testing.T) {
	rule := &JoinRule{}
	pt := explain.NewVirtualTable(parser.NewCIStr("logs"), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr("logs")
	pt.Schema = parser.NewCIStr(testRelationDatabase())
	pt.TableAccess = &explain.ExplainTableAccess{
		AccessType:          "ALL",
		RowsExaminedPerScan: 1000,
	}
	pt.JoinFields = explain.NewVirtualFieldSet()

	addJoinField := func(joinID int, col string) {
		vf := explain.NewVirtualField(&parser.ColumnName{
			Table: parser.NewCIStr("logs"),
			Name:  parser.NewCIStr(col),
		}, explain.VFieldJoinOn)
		vf.JoinID = joinID
		pt.JoinFields.Add(vf)
	}
	addJoinField(1, "a")
	addJoinField(1, "b")
	addJoinField(1, "c")

	idxAB := newTableIndexInfo("idx_a_b", "logs", "a", "b")
	idxBC := newTableIndexInfo("idx_b_c", "logs", "b", "c")
	ctx := &AnalyzeContext{
		Language:           "en",
		Schema:             testRelationDatabase(),
		OptimizationConfig: DefaultOptimizationConfig(),
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"logs": {
				Indexes: []*db.TableIndexInfo{idxAB, idxBC},
				ColIndexes: map[string][]*db.TableIndexInfo{
					"a": {idxAB},
					"b": {idxAB, idxBC},
					"c": {idxBC},
				},
				CompositeIndexCols: map[string][]*db.TableIndexInfo{
					"a": {idxAB},
					"b": {idxAB, idxBC},
					"c": {idxBC},
				},
			},
		}),
	}

	issues := rule.checkJoinIndex(ctx, pt, 0)
	if len(issues) != 1 {
		t.Fatalf("expected 1 issue, got %d", len(issues))
	}
	if got := strings.ToLower(strings.Join(issues[0].Columns, ",")); got != "a,b,c" {
		t.Fatalf("issue columns = %q, want %q", got, "a,b,c")
	}
}

func TestJoinRuleCheckJoinIndex_MultiColumnJoinAcceptsCompositeIndexInDifferentOrder(t *testing.T) {
	rule := &JoinRule{}
	pt := explain.NewVirtualTable(parser.NewCIStr("logs"), explain.VTablePhysical, nil)
	pt.RealName = parser.NewCIStr("logs")
	pt.Schema = parser.NewCIStr(testRelationDatabase())
	pt.TableAccess = &explain.ExplainTableAccess{
		AccessType:          "ALL",
		RowsExaminedPerScan: 1000,
	}
	pt.JoinFields = explain.NewVirtualFieldSet()

	addJoinField := func(joinID int, col string) {
		vf := explain.NewVirtualField(&parser.ColumnName{
			Table: parser.NewCIStr("logs"),
			Name:  parser.NewCIStr(col),
		}, explain.VFieldJoinOn)
		vf.JoinID = joinID
		pt.JoinFields.Add(vf)
	}
	addJoinField(1, "a")
	addJoinField(1, "b")

	idxBA := newTableIndexInfo("idx_b_a", "logs", "b", "a")
	ctx := &AnalyzeContext{
		Language:           "en",
		Schema:             testRelationDatabase(),
		OptimizationConfig: DefaultOptimizationConfig(),
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"logs": {
				Indexes: []*db.TableIndexInfo{idxBA},
				ColIndexes: map[string][]*db.TableIndexInfo{
					"a": {idxBA},
					"b": {idxBA},
				},
				CompositeIndexCols: map[string][]*db.TableIndexInfo{
					"a": {idxBA},
					"b": {idxBA},
				},
			},
		}),
	}

	issues := rule.checkJoinIndex(ctx, pt, 0)
	if len(issues) != 0 {
		t.Fatalf("expected 0 issues, got %d", len(issues))
	}
}

func newTableIndexInfo(name string, table string, cols ...string) *db.TableIndexInfo {
	indexCols := make([]*db.IndexColMeta, 0, len(cols))
	for _, col := range cols {
		indexCols = append(indexCols, &db.IndexColMeta{
			IndexName:   name,
			ColumnName:  col,
			ColumnNameL: strings.ToLower(col),
		})
	}
	return &db.TableIndexInfo{
		Meta: &db.TableIndexMeta{
			Table:   table,
			Name:    name,
			Columns: indexCols,
		},
	}
}

func TestCorrelatedExistsDriverRolesBoundaries(t *testing.T) {
	buildRoot := func(sql string, schema indexSuggestionColumnProvider) *explain.VirtualTable {
		t.Helper()
		parsed, err := parser.ParseOneStmt(sql)
		if err != nil {
			t.Fatalf("ParseOneStmt failed: %v", err)
		}
		stmt := parser.ConvertTiDBStmtToCustom(parsed)
		root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(testRelationDatabase()).
			WithColumnProvider(schema).BuildVirtualTable(stmt)
		if err != nil {
			t.Fatalf("BuildVirtualTable failed: %v", err)
		}
		return root
	}
	findTable := func(root *explain.VirtualTable, alias string) *explain.VirtualTable {
		t.Helper()
		for _, tbl := range root.AllPhysicalTables() {
			if tbl.GetNameL() == alias {
				return tbl
			}
		}
		t.Fatalf("table alias %q not found", alias)
		return nil
	}
	makeInfo := func(name string, rows int64, cols map[string]int64) *db.TableInfo {
		info := mockIndexCandidateTableInfo(name, rows, cols)
		info.Stats.MySQLVersion = util.ParseVersion("8.0.36")
		info.Meta.Engine = "InnoDB"
		for _, col := range info.Meta.Columns {
			col.DataTypeClass = db.ColumnDataTypeInt
		}
		return info
	}

	schema := indexSuggestionColumnProvider{
		"parents": {"id"},
		"details": {"id", "parent_id", "code"},
	}

	// rootVTable == nil must fail closed even when QueryBlockID > 1.
	notExistsRoot := buildRoot(
		"SELECT p.id FROM parents p WHERE NOT EXISTS (SELECT 1 FROM details d WHERE d.parent_id = p.id AND d.code = 7)",
		schema,
	)
	detail := findTable(notExistsRoot, "d")
	if detail.QueryBlockID <= 1 {
		t.Fatalf("expected detail QueryBlockID > 1, got %d", detail.QueryBlockID)
	}

	info := makeInfo("details", 120000, map[string]int64{"id": 120000, "parent_id": 60000, "code": 1000})
	local, corr := correlatedExistsDriverRoles(nil, detail, info, detail.WhereDNF.Conjuncts[0])
	if len(local) != 0 || len(corr) != 0 {
		t.Fatalf("expected empty driver roles when rootVTable is nil, got local=%v corr=%v", local, corr)
	}

	// Nullable correlated column inside positive EXISTS is eligible for candidate roles.
	existsRoot := buildRoot(
		"SELECT p.id FROM parents p WHERE EXISTS (SELECT 1 FROM details d WHERE d.parent_id = p.id AND d.code = 7)",
		schema,
	)
	existsDetail := findTable(existsRoot, "d")
	nullableInfo := makeInfo("details", 120000, map[string]int64{"id": 120000, "parent_id": 60000, "code": 1000})
	for _, c := range nullableInfo.Meta.Columns {
		if c.NameL == "parent_id" {
			c.IsNullable = true
		}
	}
	local, corr = correlatedExistsDriverRoles(existsRoot, existsDetail, nullableInfo, existsDetail.WhereDNF.Conjuncts[0])
	if !reflect.DeepEqual(local, []string{"code"}) || !reflect.DeepEqual(corr, []string{"parent_id"}) {
		t.Fatalf("driver roles = (local=%v, corr=%v), want ([code], [parent_id])", local, corr)
	}
}

func TestCorrelatedExistsBlockContext_DerivedTableInMultiTableJoin(t *testing.T) {
	buildRoot := func(sql string, schema indexSuggestionColumnProvider) *explain.VirtualTable {
		t.Helper()
		stmt, err := parser.ParseOneStmt(sql)
		if err != nil {
			t.Fatalf("parse %q: %v", sql, err)
		}
		vt, err := explain.NewVirtualTableBuilder().WithColumnProvider(schema).BuildVirtualTable(parser.ConvertTiDBStmtToCustom(stmt))
		if err != nil {
			t.Fatalf("build vtable for %q: %v", sql, err)
		}
		return vt
	}
	findTable := func(root *explain.VirtualTable, alias string) *explain.VirtualTable {
		t.Helper()
		for _, pt := range root.AllPhysicalTables() {
			if pt.GetNameL() == alias || pt.GetRealNameL() == alias {
				return pt
			}
		}
		t.Fatalf("table %q not found", alias)
		return nil
	}

	schema := indexSuggestionColumnProvider{
		"accounts":  {"id"},
		"orders":    {"id", "account_id", "status"},
		"details":   {"id", "order_id", "code"},
		"details_b": {"id", "order_id", "code"},
		"shipments": {"id", "order_id"},
	}

	tests := []struct {
		name         string
		sql          string
		wantInExists map[string]bool
	}{
		{
			name: "three_table_join_with_derived_table",
			sql: `SELECT a.id FROM accounts a WHERE EXISTS (
				SELECT 1 FROM orders o
				JOIN (SELECT d.id, d.order_id FROM details d WHERE d.code = 1) dt ON dt.order_id = o.id
				JOIN shipments s ON s.order_id = o.id
				WHERE o.account_id = a.id AND o.status = 'PAID'
			)`,
			wantInExists: map[string]bool{
				"a": false,
				"o": true,
				"s": true,
				"d": false,
			},
		},
		{
			name: "three_table_join_with_union_derived_table",
			sql: `SELECT a.id FROM accounts a WHERE EXISTS (
				SELECT 1 FROM orders o
				JOIN (
					SELECT d1.id, d1.order_id FROM details d1 WHERE d1.code = 1
					UNION
					SELECT d2.id, d2.order_id FROM details_b d2 WHERE d2.code = 2
				) dt ON dt.order_id = o.id
				JOIN shipments s ON s.order_id = o.id
				WHERE o.account_id = a.id AND o.status = 'PAID'
			)`,
			wantInExists: map[string]bool{
				"a":  false,
				"o":  true,
				"s":  true,
				"d1": false,
				"d2": false,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := buildRoot(tc.sql, schema)
			for alias, want := range tc.wantInExists {
				pt := findTable(root, alias)
				if pt.InPositiveExists() != want {
					t.Errorf("alias %q: InPositiveExists() = %v, want %v", alias, pt.InPositiveExists(), want)
				}
				gotWithRoot, _, _, _ := correlatedExistsBlockContext(root, pt)
				if gotWithRoot != want {
					t.Errorf("alias %q (with_root): correlatedExistsBlockContext inExists = %v, want %v", alias, gotWithRoot, want)
				}
				// Without rootVTable, derived-table physical tables and multi-table JOIN
				// members must fail closed (never leak positive EXISTS scope).
				gotNilRoot, _, _, _ := correlatedExistsBlockContext(nil, pt)
				if gotNilRoot {
					t.Errorf("alias %q (nil_root): correlatedExistsBlockContext inExists = true, want false", alias)
				}
			}
		})
	}
}
