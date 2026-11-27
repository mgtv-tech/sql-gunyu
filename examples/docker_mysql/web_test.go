package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/pingcap/tidb/pkg/parser/ast"
)

func TestAnalyzeQueryBoundary(t *testing.T) {
	tests := []struct {
		name, sql string
		status    int
	}{
		{"default query", defaultSQL, http.StatusOK},
		{"qualified query", "/* sample */ SELECT id FROM sql_gunyu_demo.orders", http.StatusOK},
		{"one set operation", "SELECT id FROM orders UNION SELECT id FROM customers", http.StatusOK},
		{"empty", "", http.StatusBadRequest},
		{"invalid syntax", "SELECT id FRM orders", http.StatusBadRequest},
		{"multiple statements", "SELECT 1; SELECT 2", http.StatusBadRequest},
		{"write", "DELETE FROM orders WHERE id = 1", http.StatusBadRequest},
		{"locking read", "SELECT id FROM orders FOR UPDATE", http.StatusBadRequest},
		{"export", "SELECT id FROM orders INTO OUTFILE '/tmp/orders'", http.StatusBadRequest},
		{"session variable", "SELECT @counter := 1", http.StatusBadRequest},
		{"nested lock function", "SELECT (SELECT GET_LOCK('demo', 1))", http.StatusBadRequest},
		{"external schema", "SELECT * FROM mysql.user", http.StatusBadRequest},
		{"executable comment", "SELECT 1 /*!80000 + SLEEP(1) */", http.StatusBadRequest},
		{"optimizer settings hint", "SELECT /*+ SET_VAR(sort_buffer_size=16777216) */ 1", http.StatusBadRequest},
		{"exact byte limit", "SELECT '" + strings.Repeat("a", maxSQLBytes-len("SELECT ''")) + "'", http.StatusOK},
		{"over byte limit", "SELECT '" + strings.Repeat("a", maxSQLBytes) + "'", http.StatusRequestEntityTooLarge},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			handler := newDemoHandler(func(ctx context.Context, sql string, _ ...analysis.RequestOption) (*analysis.AnalyzeResult, error) {
				called = true
				if sql != tt.sql {
					t.Fatalf("analyzer received different SQL")
				}
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("analysis has no deadline")
				}
				return &analysis.AnalyzeResult{SchemaVersion: analysis.ReportSchemaVersion}, nil
			}, nil)
			payload, err := json.Marshal(map[string]string{"sql": tt.sql})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/analyze", strings.NewReader(string(payload)))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tt.status || called != (tt.status == http.StatusOK) {
				t.Fatalf("status=%d, analyzer called=%v, response=%s", rec.Code, called, rec.Body)
			}
		})
	}
}

func TestAnalyzeReportLanguage(t *testing.T) {
	tests := []struct {
		name, query, language string
		status                int
	}{
		{"defaults to English", "", "en", http.StatusOK},
		{"explicit English", "?lang=en", "en", http.StatusOK},
		{"Chinese", "?lang=zh", "zh", http.StatusOK},
		{"unsupported", "?lang=fr", "", http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got string
			handler := newDemoHandler(func(_ context.Context, _ string, opts ...analysis.RequestOption) (*analysis.AnalyzeResult, error) {
				got = analysis.ResolveRequestOptions(opts...).Language
				return &analysis.AnalyzeResult{Context: analysis.AnalysisContext{Language: got}}, nil
			}, nil)
			req := httptest.NewRequest(http.MethodPost, "/analyze"+tt.query, strings.NewReader(`{"sql":"SELECT 1"}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tt.status || got != tt.language || rec.Header().Get("Content-Language") != tt.language {
				t.Fatalf("status=%d, analysis language=%q, content language=%q", rec.Code, got, rec.Header().Get("Content-Language"))
			}
		})
	}
}

func TestSQLPresetsValidity(t *testing.T) {
	if len(sqlPresets) < 12 {
		t.Fatalf("expected a rich preset library, got %d presets", len(sqlPresets))
	}

	seenIDs := make(map[string]struct{}, len(sqlPresets))
	defaultIndex := -1

	for i, preset := range sqlPresets {
		if preset.Level != i+1 {
			t.Fatalf("preset %q has level %d, want %d", preset.ID, preset.Level, i+1)
		}
		if preset.ID == "" {
			t.Fatalf("preset at index %d has empty ID", i)
		}
		if _, dup := seenIDs[preset.ID]; dup {
			t.Fatalf("duplicate preset ID %q", preset.ID)
		}
		seenIDs[preset.ID] = struct{}{}
		for field, value := range map[string]string{
			"TierEN":  preset.TierEN,
			"TierZH":  preset.TierZH,
			"TitleEN": preset.TitleEN,
			"TitleZH": preset.TitleZH,
			"NoteEN":  preset.NoteEN,
			"NoteZH":  preset.NoteZH,
			"SQL":     preset.SQL,
		} {
			if strings.TrimSpace(value) == "" {
				t.Fatalf("preset %q has empty %s", preset.ID, field)
			}
		}
		if len(preset.SQL) > maxSQLBytes {
			t.Fatalf("preset %q exceeds maxSQLBytes (%d > %d)", preset.ID, len(preset.SQL), maxSQLBytes)
		}
		if err := validateQuery(strings.TrimSpace(preset.SQL)); err != nil {
			t.Fatalf("preset %q failed validateQuery: %v", preset.ID, err)
		}

		// Verify all non-CTE table references belong to the demo schema tables.
		stmt, err := parser.ParseOneStmt(strings.TrimSpace(preset.SQL))
		if err != nil {
			t.Fatalf("preset %q failed parse: %v", preset.ID, err)
		}
		collector := &tableRefCollector{ctes: make(map[string]struct{})}
		stmt.Accept(collector)
		for _, table := range collector.tables {
			if _, isCTE := collector.ctes[table]; isCTE {
				continue
			}
			if !slices.Contains(demoTableNames, table) {
				t.Fatalf("preset %q references unknown table %q", preset.ID, table)
			}
		}

		if preset.ID == defaultPresetID {
			defaultIndex = i
			if preset.SQL != defaultSQL {
				t.Fatalf("default preset SQL does not match defaultSQL")
			}
		}
	}

	if defaultIndex <= 0 || defaultIndex >= len(sqlPresets)-1 {
		t.Fatalf("default preset index %d should allow stepping both simpler and more complex", defaultIndex)
	}

	var flattened []string
	for _, group := range presetGroups() {
		if group.TierEN == "" || group.TierZH == "" || len(group.Presets) == 0 {
			t.Fatalf("invalid preset group: %+v", group)
		}
		for _, preset := range group.Presets {
			flattened = append(flattened, preset.ID)
		}
	}
	if len(flattened) != len(sqlPresets) {
		t.Fatalf("presetGroups flattened length=%d, want %d", len(flattened), len(sqlPresets))
	}
	for i, id := range flattened {
		if id != sqlPresets[i].ID {
			t.Fatalf("presetGroups order mismatch at %d: got %q, want %q", i, id, sqlPresets[i].ID)
		}
	}
}

type tableRefCollector struct {
	ctes   map[string]struct{}
	tables []string
}

func (c *tableRefCollector) Enter(node ast.Node) (ast.Node, bool) {
	switch n := node.(type) {
	case *ast.CommonTableExpression:
		c.ctes[n.Name.L] = struct{}{}
	case *ast.TableName:
		c.tables = append(c.tables, n.Name.L)
	}
	return node, false
}

func (c *tableRefCollector) Leave(node ast.Node) (ast.Node, bool) {
	return node, true
}

func TestIndexPageRendersComplexityControlsAndPresets(t *testing.T) {
	tables := make([]demoTable, 0, len(demoTableNames))
	for _, name := range demoTableNames {
		tables = append(tables, demoTable{
			Name:    name,
			Count:   100,
			DDL:     "CREATE TABLE " + name + " (id INT)",
			Columns: []string{"id", "note"},
			Samples: [][]string{{"1", "NULL"}},
		})
	}
	handler := newDemoHandler(func(context.Context, string, ...analysis.RequestOption) (*analysis.AnalyzeResult, error) {
		return nil, nil
	}, tables)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status=%d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`id="sql-more-complex"`,
		`id="sql-simpler"`,
		`id="complexity-level"`,
		`id="preset-select"`,
		`data-default-preset="` + defaultPresetID + `"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("GET / missing %q", want)
		}
	}
	for _, preset := range sqlPresets {
		if !strings.Contains(body, `value="`+preset.ID+`"`) {
			t.Fatalf("GET / missing preset %q", preset.ID)
		}
	}
	for _, name := range demoTableNames {
		if !strings.Contains(body, "<code>"+name+"</code>") {
			t.Fatalf("GET / missing demo table %q", name)
		}
	}
}

func TestSeedSQLDefinesAllDemoTables(t *testing.T) {
	for _, name := range demoTableNames {
		header := "CREATE TABLE " + name + " (\n  id INT NOT NULL PRIMARY KEY,"
		if !strings.Contains(seedSQL, header) {
			t.Fatalf("seed.sql missing CREATE TABLE with integer PRIMARY KEY for %s", name)
		}
		if !strings.Contains(seedSQL, "INSERT INTO "+name+" ") {
			t.Fatalf("seed.sql missing INSERT INTO for %s", name)
		}
	}
	if !strings.Contains(seedSQL, "ANALYZE TABLE customers, products, orders, order_items;") {
		t.Fatalf("seed.sql missing ANALYZE TABLE for all 4 demo tables")
	}
}

type demoColumnProvider map[string][]string

func (p demoColumnProvider) GetTableColumns(_, table string) []string {
	return p[strings.ToLower(table)]
}

func (p demoColumnProvider) GetPrimaryKeyColumns(_, _ string) []string {
	return []string{"id"}
}

func TestSQLPresetsWholeQueryCostSupported(t *testing.T) {
	makeTable := func(table string, rows int64, columns map[string]int64) *db.TableInfo {
		stats := &db.TableStats{
			Table:       table,
			TotalRows:   rows,
			TotalPages:  max(rows/100, 1),
			RowsPerPage: 100,
			Histograms:  make(map[string]*db.Histogram),
		}
		for name, distinct := range columns {
			stats.Columns = append(stats.Columns, &db.ColumnStats{Name: name, DataType: "int", DistinctCount: distinct})
		}
		stats.InitColumnsMap()
		return &db.TableInfo{
			Meta:  &db.TableMeta{Name: table, Engine: "InnoDB", Rows: rows, DataLength: rows * 100},
			Stats: stats,
			PageConfig: &db.PageConfig{
				PageSize:       16 * 1024,
				RowsPerPage:    100,
				EstimatedPages: max(rows/100, 1),
				TotalRows:      rows,
				DataLength:     rows * 100,
			},
		}
	}
	addIdx := func(info *db.TableInfo, name string, cols []string, card int64) {
		var idxCols []*db.IndexColMeta
		var statCols []*db.IndexColumn
		for i, c := range cols {
			idxCols = append(idxCols, &db.IndexColMeta{
				IndexName: name, ColumnName: c, ColumnNameL: strings.ToLower(c), SeqInIndex: i + 1, Cardinality: card,
			})
			statCols = append(statCols, &db.IndexColumn{Name: c, NameL: strings.ToLower(c), Position: i + 1})
		}
		idxStats := &db.IndexStats{
			Name: name, Columns: statCols, Cardinality: card,
			PrefixCardinalities: []int64{card}, TreeHeight: 2, KeyLength: 16,
		}
		info.Indexes = append(info.Indexes, &db.TableIndexInfo{
			Meta: &db.TableIndexMeta{Table: info.GetTableName(), Name: name, Columns: idxCols}, Stats: idxStats,
		})
		info.Stats.Indexes = append(info.Stats.Indexes, idxStats)
	}

	customers := makeTable("customers", 5000, map[string]int64{"id": 5000, "name": 5000, "region": 3})
	addIdx(customers, "PRIMARY", []string{"id"}, 5000)

	products := makeTable("products", 2000, map[string]int64{"id": 2000, "sku": 2000, "category": 8, "price": 1500, "is_active": 2})
	addIdx(products, "PRIMARY", []string{"id"}, 2000)
	addIdx(products, "idx_category", []string{"category"}, 8)

	orders := makeTable("orders", 120000, map[string]int64{"id": 120000, "tenant_id": 13, "customer_id": 5000, "status": 3, "amount": 20000, "created_at": 120000})
	addIdx(orders, "PRIMARY", []string{"id"}, 120000)

	orderItems := makeTable("order_items", 180000, map[string]int64{"id": 180000, "order_id": 108000, "product_id": 2000, "quantity": 5, "unit_price": 1500, "discount": 3, "coupon_code": 20})
	addIdx(orderItems, "PRIMARY", []string{"id"}, 180000)

	infos := map[relation.Key]*db.TableInfo{
		{Database: demoSchema, Table: "customers"}:   customers,
		{Database: demoSchema, Table: "products"}:    products,
		{Database: demoSchema, Table: "orders"}:      orders,
		{Database: demoSchema, Table: "order_items"}: orderItems,
	}
	provider := demoColumnProvider{
		"customers":   {"id", "name", "region"},
		"products":    {"id", "sku", "category", "price", "is_active"},
		"orders":      {"id", "tenant_id", "customer_id", "status", "amount", "created_at"},
		"order_items": {"id", "order_id", "product_id", "quantity", "unit_price", "discount", "coupon_code"},
	}

	for _, preset := range sqlPresets {
		t.Run(preset.ID, func(t *testing.T) {
			tidbStmt, err := parser.ParseOneStmt(strings.TrimSpace(preset.SQL))
			if err != nil {
				t.Fatalf("parse preset %q: %v", preset.ID, err)
			}
			stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
			vtable, err := explain.NewVirtualTableBuilder().WithColumnProvider(provider).WithDefaultDatabase(demoSchema).BuildVirtualTable(stmt)
			if err != nil {
				t.Fatalf("build virtual table for %q: %v", preset.ID, err)
			}
			lq, err := cost.BuildLogicalQuery(stmt, vtable)
			if err != nil {
				t.Fatalf("build logical query for %q: %v", preset.ID, err)
			}
			backend := cost.NewInternalWhatIfBackend(nil, infos)
			design := cost.NewPhysicalDesign(infos)
			plan, err := backend.Optimize(context.Background(), lq, design, cost.RecommendationOptimizeOptions())
			if err != nil {
				t.Fatalf("optimize preset %q: %v", preset.ID, err)
			}
			if plan == nil || !plan.Valid || plan.UnsupportedScope {
				t.Fatalf("preset %q is not evaluable in whole-query recommendation model: valid=%v unsupported_scope=%v reasons=%v",
					preset.ID, plan != nil && plan.Valid, plan != nil && plan.UnsupportedScope, plan.Unsupported)
			}
		})
	}
}
