package optimizer

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
)

func statsOnlyUsersInfo() *db.TableInfo {
	columnMeta := &db.TableColumnMeta{TableSchema: "db_a", TableName: "users", Name: "id", NameL: "id", PrimaryKey: true}
	columnStats := &db.ColumnStats{Name: "id", DistinctCount: 1000}
	stats := &db.TableStats{
		Database: "db_a", Table: "users", TotalRows: 1000, TotalPages: 10, RowsPerPage: 100,
		Columns: []*db.ColumnStats{columnStats},
	}
	stats.InitColumnsMap()
	info := db.NewTableInfo(&db.TableMeta{Schema: "db_a", Name: "users", Rows: 1000, Columns: []*db.TableColumnMeta{columnMeta}})
	info.Stats = stats
	info.Columns = []*db.TableColumnInfo{{Meta: columnMeta, Stats: columnStats}}
	return info
}

func TestMetadataSampleFailureKeepsStatsAndMarksPartial(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	gormDB, err := gorm.Open(mysql.New(mysql.Config{
		Conn:                      sqlDB,
		SkipInitializeWithVersion: true,
	}), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("gorm.Open: %v", err)
	}

	cache := db.NewTableInfoLayeredCache(&db.TableInfoCacheConfig{
		BaseTTL: time.Minute, MaxBaseEntries: 8, EnableSampleLayer: true,
		SampleTTL: time.Minute, MaxSampleEntries: 8, SweepInterval: 0,
	})
	t.Cleanup(cache.Close)
	info := statsOnlyUsersInfo()
	cache.SetTableInfo("db_a", "users", info)

	mock.MatchExpectationsInOrder(false)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT VERSION()")).
		WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("8.0.36"))
	explainJSON := `{"query_block":{"select_id":1,"cost_info":{"query_cost":"3.00"},"table":{"table_name":"users","access_type":"ALL","rows_examined_per_scan":1000,"rows_produced_per_join":10,"filtered":"1.00"}}}`
	sqlText := "SELECT id FROM users WHERE id = 1"
	mock.ExpectQuery("EXPLAIN FORMAT=JSON").
		WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow(explainJSON))

	dbCtx := db.NewDBContextForRequest(context.Background(), gormDB, "db_a", relation.MustCanonicalizer(1), cache)
	stmt, err := parser.ParseOneStmt(sqlText)
	if err != nil {
		t.Fatal(err)
	}
	custom := parser.ConvertTiDBStmtToCustom(stmt)
	ctx, err := NewOptimizer().prepareExplainContextWithStmt(dbCtx, sqlText, custom, "db_a")
	if err != nil {
		t.Fatalf("prepareExplainContextWithStmt: %v", err)
	}
	ctx.EnsureTableInfos()
	ctx.EnsureExplainJSON()
	if ctx.Status != AnalysisStatusPartial {
		t.Fatalf("Status = %s, want PARTIAL", ctx.Status)
	}
	found := false
	for _, warning := range ctx.Warnings {
		if warning.Code != "METADATA_UNAVAILABLE" {
			continue
		}
		found = true
		if warning.Database != "db_a" || warning.Table != "users" {
			t.Fatalf("METADATA_UNAVAILABLE identity = %+v", warning)
		}
		if strings.Contains(strings.ToLower(warning.Message), "tcp(") ||
			strings.Contains(warning.Message, "@") ||
			strings.Contains(strings.ToLower(warning.Message), "password") ||
			strings.Contains(warning.Message, "user:pass") {
			t.Fatalf("warning leaked connection details: %q", warning.Message)
		}
	}
	if !found {
		t.Fatalf("missing METADATA_UNAVAILABLE warning: %#v", ctx.Warnings)
	}

	key := relation.Key{Database: "db_a", Table: "users"}
	got := ctx.TableInfo(key)
	if got == nil || got.Stats == nil || got.Stats.TotalRows != 1000 {
		t.Fatalf("stats fallback lost: %#v", got)
	}
	if got.Stats != nil && len(got.Stats.PageSamples) != 0 {
		t.Fatalf("sample failure must not invent PageSamples: %#v", got.Stats.PageSamples)
	}

	result := &OptimizeResult{
		Status:         ctx.Status,
		Warnings:       append([]Diagnostic(nil), ctx.Warnings...),
		TablesAnalyzed: extractRelationRefs(ctx),
	}
	if result.Status != AnalysisStatusPartial {
		t.Fatalf("OptimizeResult.Status = %s", result.Status)
	}
	payload, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(payload), `"code":"METADATA_UNAVAILABLE"`) {
		t.Fatalf("result JSON missing METADATA_UNAVAILABLE: %s", payload)
	}
}

func TestMetadataUnavailableDiagnosticOmitsConnectionSecrets(t *testing.T) {
	info := statsOnlyUsersInfo()
	ctx := &AnalyzeContext{
		Status: AnalysisStatusPartial,
		Warnings: []Diagnostic{{
			Code: "METADATA_UNAVAILABLE", Message: "full relation statistics or samples are unavailable",
			Database: "db_a", Table: "users",
		}},
		TableInfos: map[relation.Key]*db.TableInfo{
			{Database: "db_a", Table: "users"}: info,
		},
	}
	if ctx.TableInfo(relation.Key{Database: "db_a", Table: "users"}) != info {
		t.Fatal("stats fallback TableInfo must remain addressable by relation.Key")
	}
	for _, warning := range ctx.Warnings {
		for _, leak := range []string{"user:pass", "tcp(", "dsn=", "password="} {
			if strings.Contains(strings.ToLower(warning.Message), leak) {
				t.Fatalf("diagnostic leaked %q: %q", leak, warning.Message)
			}
		}
	}
}
