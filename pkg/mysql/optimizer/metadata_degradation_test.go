package optimizer

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
)

type analysisTableInfoSourceStub struct {
	samplesInfo *db.TableInfo
	samplesErr  error
	statsInfo   *db.TableInfo
	statsErr    error
	baseInfo    *db.TableInfo
	baseErr     error
	calls       []string
}

func (s *analysisTableInfoSourceStub) GetTableInfoWithSamples(_, _ string) (*db.TableInfo, error) {
	s.calls = append(s.calls, "samples")
	return s.samplesInfo, s.samplesErr
}

func (s *analysisTableInfoSourceStub) GetTableInfo(_, _ string) (*db.TableInfo, error) {
	s.calls = append(s.calls, "stats")
	return s.statsInfo, s.statsErr
}

func (s *analysisTableInfoSourceStub) GetTableInfoBase(_, _ string) (*db.TableInfo, error) {
	s.calls = append(s.calls, "base")
	return s.baseInfo, s.baseErr
}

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

func TestCollectAnalysisTableInfoUsesCompleteSamples(t *testing.T) {
	complete := statsOnlyUsersInfo()
	complete.Stats.PageSamples = []*db.PageSample{{}}
	source := &analysisTableInfoSourceStub{samplesInfo: complete}

	info, status := collectAnalysisTableInfo(source, "db_a", "users")
	if info != complete || status != tableInfoCollectionComplete {
		t.Fatalf("collection result = (%#v, %d), want complete samples", info, status)
	}
	if got := strings.Join(source.calls, ","); got != "samples" {
		t.Fatalf("collection calls = %q, want samples only", got)
	}
}

func TestCollectAnalysisTableInfoFallsBackToBaseMetadata(t *testing.T) {
	base := db.NewTableInfo(&db.TableMeta{Schema: "mlbp", Name: "stream_runtime_log", Columns: []*db.TableColumnMeta{{Name: "id", NameL: "id"}}})
	base.CreateTableSQL = "CREATE TABLE `stream_runtime_log` (`id` bigint NOT NULL PRIMARY KEY)"
	source := &analysisTableInfoSourceStub{
		samplesErr: errors.New("sampling unavailable"),
		statsErr:   errors.New("statistics unavailable"),
		baseInfo:   base,
	}

	info, status := collectAnalysisTableInfo(source, "mlbp", "stream_runtime_log")
	if info != base || status != tableInfoCollectionPartial {
		t.Fatalf("collection result = (%#v, %d), want base metadata with partial status", info, status)
	}
	if got := strings.Join(source.calls, ","); got != "samples,stats,base" {
		t.Fatalf("collection calls = %q, want samples,stats,base", got)
	}

	structure := buildTableStructure(relation.Key{Database: "mlbp", Table: "stream_runtime_log"}, info)
	if structure.Status != "AVAILABLE" || structure.CreateTableSQL == "" || structure.Diagnostic != nil {
		t.Fatalf("table structure = %#v, want available base definition", structure)
	}
	statistics := candidateTableStatistics(relation.Key{Database: "mlbp", Table: "stream_runtime_log"}, info)
	if statistics.Status != "PARTIAL" {
		t.Fatalf("statistics status = %q, want PARTIAL", statistics.Status)
	}
}

func TestCollectAnalysisTableInfoReportsUnavailableAfterAllLevelsFail(t *testing.T) {
	source := &analysisTableInfoSourceStub{
		samplesErr: errors.New("sampling unavailable"),
		statsErr:   errors.New("statistics unavailable"),
		baseErr:    errors.New("metadata unavailable"),
	}

	info, status := collectAnalysisTableInfo(source, "mlbp", "stream_runtime_log")
	if info != nil || status != tableInfoCollectionUnavailable {
		t.Fatalf("collection result = (%#v, %d), want unavailable", info, status)
	}
	if got := strings.Join(source.calls, ","); got != "samples,stats,base" {
		t.Fatalf("collection calls = %q, want samples,stats,base", got)
	}
	structure := buildTableStructure(relation.Key{Database: "mlbp", Table: "stream_runtime_log"}, info)
	if structure.Diagnostic == nil || structure.Diagnostic.Code != "TABLE_METADATA_UNAVAILABLE" {
		t.Fatalf("table structure = %#v, want metadata-unavailable diagnostic", structure)
	}
}

func TestCandidateRelationEvidenceLoadsBaseMetadataWithoutSampling(t *testing.T) {
	const sqlText = "SELECT id FROM stream_runtime_log WHERE app_name = 'live'"
	parsed, err := parser.ParseOneStmt(sqlText)
	if err != nil {
		t.Fatalf("parse SQL: %v", err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(parsed)
	vtable, err := explain.NewVirtualTableBuilder().
		WithDefaultDatabase("mlbp").
		BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build virtual table: %v", err)
	}
	physicalTables := vtable.AllPhysicalTables()
	if len(physicalTables) != 1 {
		t.Fatalf("physical tables = %d, want 1", len(physicalTables))
	}

	base := db.NewTableInfo(&db.TableMeta{Schema: "mlbp", Name: "stream_runtime_log", Columns: []*db.TableColumnMeta{{Name: "id", NameL: "id"}}})
	base.CreateTableSQL = "CREATE TABLE `stream_runtime_log` (`id` bigint NOT NULL PRIMARY KEY)"
	fullLoads := 0
	baseLoads := 0
	ctx := &AnalyzeContext{Stmt: stmt, VTable: vtable, AllPhyTables: physicalTables}
	ctx.fetchTableFn = func() (map[relation.Key]*db.TableInfo, error) {
		fullLoads++
		return nil, errors.New("full metadata collection must not run")
	}
	ctx.fetchBaseTableInfoFn = func(database, table string) (*db.TableInfo, error) {
		baseLoads++
		if database != "mlbp" || table != "stream_runtime_log" {
			t.Fatalf("base metadata identity = %s.%s", database, table)
		}
		return base, nil
	}

	relations := buildCandidateRelationEvidence(ctx, nil)
	if fullLoads != 0 || baseLoads != 1 {
		t.Fatalf("metadata loads = full:%d base:%d, want full:0 base:1", fullLoads, baseLoads)
	}
	if len(relations) != 1 || relations[0].TableStructure == nil {
		t.Fatalf("relations = %#v, want one relation with table structure", relations)
	}
	if relations[0].TableStructure.Status != "AVAILABLE" || relations[0].TableStructure.CreateTableSQL == "" {
		t.Fatalf("table structure = %#v, want available base definition", relations[0].TableStructure)
	}
	if relations[0].Statistics.Status != "PARTIAL" {
		t.Fatalf("statistics = %#v, want PARTIAL", relations[0].Statistics)
	}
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
