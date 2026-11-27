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
	mysqldriver "github.com/go-sql-driver/mysql"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

func newMetadataDegradationMockDB(t *testing.T) (*gorm.DB, sqlmock.Sqlmock) {
	t.Helper()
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
	return gormDB, mock
}

func expectSchemaMetaQuery(mock sqlmock.Sqlmock, schema string) {
	mock.ExpectQuery(regexp.QuoteMeta("SELECT CATALOG_NAME, SCHEMA_NAME, DEFAULT_CHARACTER_SET_NAME, DEFAULT_COLLATION_NAME, SQL_PATH FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?")).
		WithArgs(schema).
		WillReturnRows(sqlmock.NewRows([]string{
			"CATALOG_NAME", "SCHEMA_NAME", "DEFAULT_CHARACTER_SET_NAME", "DEFAULT_COLLATION_NAME", "SQL_PATH",
		}).AddRow("def", schema, "utf8mb4", "utf8mb4_general_ci", nil))
}

func expectTableMetaQueries(mock sqlmock.Sqlmock, schema, table string, rows int64) {
	createTime := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	mock.ExpectQuery("SELECT.*FROM information_schema.tables").
		WithArgs(schema, table).
		WillReturnRows(sqlmock.NewRows([]string{
			"table_catalog", "table_schema", "table_name", "table_type",
			"engine", "version", "row_format", "table_rows",
			"avg_row_length", "data_length", "max_data_length", "index_length",
			"data_free", "auto_increment", "create_time", "update_time",
			"check_time", "table_collation", "checksum", "create_options",
			"table_comment",
		}).AddRow("def", schema, table, "BASE TABLE",
			"InnoDB", 10, "Dynamic", rows,
			100, 1000000, 0, 500000,
			0, rows+1, createTime, nil,
			nil, "utf8mb4_general_ci", nil, "",
			""))
	mock.ExpectQuery("SELECT.*FROM information_schema.PARTITIONS").
		WithArgs(schema, table).
		WillReturnRows(sqlmock.NewRows([]string{
			"PARTITION_NAME", "PARTITION_METHOD", "PARTITION_EXPRESSION", "PARTITION_DESCRIPTION",
			"PARTITION_ORDINAL_POSITION", "TABLE_ROWS", "DATA_LENGTH", "INDEX_LENGTH",
		}).AddRow(nil, nil, nil, nil, nil, rows, 1000000, 500000))
	mock.ExpectQuery("SELECT.*FROM information_schema.columns").
		WithArgs(schema, table).
		WillReturnRows(sqlmock.NewRows([]string{
			"TABLE_CATALOG", "TABLE_SCHEMA", "TABLE_NAME", "COLUMN_NAME",
			"ORDINAL_POSITION", "COLUMN_DEFAULT", "is_nullable", "DATA_TYPE",
			"CHARACTER_MAXIMUM_LENGTH", "CHARACTER_OCTET_LENGTH",
			"NUMERIC_PRECISION", "NUMERIC_SCALE", "DATETIME_PRECISION",
			"CHARACTER_SET_NAME", "COLLATION_NAME", "COLUMN_TYPE",
			"COLUMN_KEY", "EXTRA", "PRIVILEGES", "COLUMN_COMMENT",
			"GENERATION_EXPRESSION",
		}).AddRow("def", schema, table, "id",
			1, nil, false, "bigint",
			nil, nil, 20, 0, nil,
			nil, nil, "bigint(20) unsigned",
			"PRI", "auto_increment", "select,insert,update", "",
			nil))
	mock.ExpectQuery("SELECT.*FROM INFORMATION_SCHEMA.STATISTICS").
		WithArgs(schema, table).
		WillReturnRows(sqlmock.NewRows([]string{
			"INDEX_NAME", "COLUMN_NAME", "is_unique", "is_primary", "SEQ_IN_INDEX", "CARDINALITY",
			"SUB_PART", "COLLATION", "INDEX_TYPE", "IS_VISIBLE", "EXPRESSION",
		}).AddRow("PRIMARY", "id", true, true, 1, rows, nil, "A", "BTREE", "YES", nil))
}

func expectPageConfigQueries(mock sqlmock.Sqlmock, schema, table string, rows int64) {
	mock.ExpectQuery(regexp.QuoteMeta("SELECT @@innodb_page_size")).
		WillReturnRows(sqlmock.NewRows([]string{"@@innodb_page_size"}).AddRow(int64(16384)))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT @@innodb_fill_factor")).
		WillReturnRows(sqlmock.NewRows([]string{"@@innodb_fill_factor"}).AddRow(int64(100)))
	mock.ExpectQuery("FROM INFORMATION_SCHEMA.TABLES").
		WithArgs(schema, table).
		WillReturnRows(sqlmock.NewRows([]string{"AVG_ROW_LENGTH", "DATA_LENGTH", "TABLE_ROWS"}).
			AddRow(int64(100), int64(1000000), rows))
}

func expectShowCreateTableQuery(mock sqlmock.Sqlmock, schema, table, ddl string) {
	mock.ExpectQuery(regexp.QuoteMeta("SHOW CREATE TABLE `" + schema + "`.`" + table + "`")).
		WillReturnRows(sqlmock.NewRows([]string{"Table", "Create Table"}).AddRow(table, ddl))
}

type analysisTableInfoSourceStub struct {
	ctx         context.Context
	samplesInfo *db.TableInfo
	samplesErr  error
	cachedStats *db.TableInfo
	baseInfo    *db.TableInfo
	baseErr     error
	calls       []string
}

func (s *analysisTableInfoSourceStub) GetCtx() context.Context {
	return s.ctx
}

func (s *analysisTableInfoSourceStub) GetTableInfoForAnalysis(_, _ string) (*db.TableInfo, error) {
	s.calls = append(s.calls, "samples")
	return s.samplesInfo, s.samplesErr
}

func (s *analysisTableInfoSourceStub) GetCachedTableInfo(_, _ string) (*db.TableInfo, bool) {
	s.calls = append(s.calls, "cached_stats")
	return s.cachedStats, s.cachedStats != nil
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

func TestCollectAnalysisTableInfoPrefersCachedStatsOverBase(t *testing.T) {
	cached := statsOnlyUsersInfo()
	source := &analysisTableInfoSourceStub{
		samplesErr:  errors.New("sampling unavailable"),
		cachedStats: cached,
		baseErr:     errors.New("should not query base when cached stats exist"),
	}

	info, status := collectAnalysisTableInfo(source, "db_a", "users")
	if info != cached || status != tableInfoCollectionPartial {
		t.Fatalf("collection result = (%#v, %d), want cached stats with partial status", info, status)
	}
	if got := strings.Join(source.calls, ","); got != "samples,cached_stats" {
		t.Fatalf("collection calls = %q, want samples,cached_stats", got)
	}
}

func TestCollectAnalysisTableInfoFallsBackToBaseMetadata(t *testing.T) {
	base := db.NewTableInfo(&db.TableMeta{Schema: "mlbp", Name: "stream_runtime_log", Columns: []*db.TableColumnMeta{{Name: "id", NameL: "id"}}})
	base.CreateTableSQL = "CREATE TABLE `stream_runtime_log` (`id` bigint NOT NULL PRIMARY KEY)"
	source := &analysisTableInfoSourceStub{
		samplesErr: errors.New("sampling unavailable"),
		baseInfo:   base,
	}

	info, status := collectAnalysisTableInfo(source, "mlbp", "stream_runtime_log")
	if info != base || status != tableInfoCollectionPartial {
		t.Fatalf("collection result = (%#v, %d), want base metadata with partial status", info, status)
	}
	if got := strings.Join(source.calls, ","); got != "samples,cached_stats,base" {
		t.Fatalf("collection calls = %q, want samples,cached_stats,base", got)
	}

	structure := buildTableStructure(relation.Key{Database: "mlbp", Table: "stream_runtime_log"}, info)
	if structure.Status != "AVAILABLE" || structure.CreateTableSQL == "" || structure.Diagnostic != nil {
		t.Fatalf("table structure = %#v, want available base definition", structure)
	}
	statistics := candidateTableStatistics(nil, relation.Key{Database: "mlbp", Table: "stream_runtime_log"}, info)
	if statistics.Status != "PARTIAL" {
		t.Fatalf("statistics status = %q, want PARTIAL", statistics.Status)
	}
}

func TestCollectAnalysisTableInfoReportsUnavailableAfterAllLevelsFail(t *testing.T) {
	source := &analysisTableInfoSourceStub{
		samplesErr: errors.New("sampling unavailable"),
		baseErr:    errors.New("metadata unavailable"),
	}

	info, status := collectAnalysisTableInfo(source, "mlbp", "stream_runtime_log")
	if info != nil || status != tableInfoCollectionUnavailable {
		t.Fatalf("collection result = (%#v, %d), want unavailable", info, status)
	}
	if got := strings.Join(source.calls, ","); got != "samples,cached_stats,base" {
		t.Fatalf("collection calls = %q, want samples,cached_stats,base", got)
	}
	structure := buildTableStructure(relation.Key{Database: "mlbp", Table: "stream_runtime_log"}, info)
	if structure.Diagnostic == nil || structure.Diagnostic.Code != "TABLE_METADATA_UNAVAILABLE" {
		t.Fatalf("table structure = %#v, want metadata-unavailable diagnostic", structure)
	}
}

func TestCollectAnalysisTableInfoShortCircuitsOnTableNotFound(t *testing.T) {
	t.Run("samples_not_found", func(t *testing.T) {
		source := &analysisTableInfoSourceStub{
			samplesErr:  db.ErrTableNotFound,
			cachedStats: statsOnlyUsersInfo(),
			baseErr:     errors.New("should not retry base"),
		}
		info, status := collectAnalysisTableInfo(source, "test_db", "missing_tbl")
		if info != nil || status != tableInfoCollectionUnavailable {
			t.Fatalf("collection result = (%#v, %d), want unavailable", info, status)
		}
		if got := strings.Join(source.calls, ","); got != "samples" {
			t.Fatalf("collection calls = %q, want samples only", got)
		}
	})

	t.Run("parent_context_canceled", func(t *testing.T) {
		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		source := &analysisTableInfoSourceStub{
			ctx:         canceledCtx,
			samplesErr:  context.Canceled,
			cachedStats: statsOnlyUsersInfo(),
			baseErr:     errors.New("should not retry base"),
		}
		info, status := collectAnalysisTableInfo(source, "test_db", "users")
		if info != nil || status != tableInfoCollectionUnavailable {
			t.Fatalf("collection result = (%#v, %d), want unavailable", info, status)
		}
		if got := strings.Join(source.calls, ","); got != "samples" {
			t.Fatalf("collection calls = %q, want samples only", got)
		}
	})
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

func TestFetchTableInfoToleratesNilDBContextContext(t *testing.T) {
	const sqlText = "SELECT id FROM users WHERE id = 1"
	parsed, err := parser.ParseOneStmt(sqlText)
	if err != nil {
		t.Fatalf("parse SQL: %v", err)
	}
	custom := parser.ConvertTiDBStmtToCustom(parsed)

	cache := db.NewTableInfoLayeredCache(&db.TableInfoCacheConfig{
		BaseTTL: time.Minute, MaxBaseEntries: 8, EnableSampleLayer: true,
		SampleTTL: time.Minute, MaxSampleEntries: 8, SweepInterval: 0,
	})
	t.Cleanup(cache.Close)
	info := statsOnlyUsersInfo()
	info.Stats.PageSamples = []*db.PageSample{{}}
	cache.SetTableInfo("db_a", "users", info)

	// DBContext with nil Context (e.g. partially initialized context)
	// must not panic when EnsureTableInfos checks for cancellation.
	dbCtx := db.NewDBContextForRequestWithVersion(context.Background(), nil, "db_a", relation.MustCanonicalizer(1), cache, util.ParseVersion("8.0.36"))
	dbCtx.Context = nil

	ctx, err := NewOptimizer().prepareExplainContextWithStmt(dbCtx, sqlText, custom, "db_a")
	if err != nil {
		t.Fatalf("prepareExplainContextWithStmt: %v", err)
	}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("EnsureTableInfos panicked with nil dbCtx.Context: %v", r)
		}
	}()
	ctx.EnsureTableInfos()
}

func TestCollectAnalysisTableInfoDoesNotResampleAfterSamplingFailure(t *testing.T) {
	const (
		schema = "db_a"
		table  = "users"
		ddl    = "CREATE TABLE `users` (`id` bigint unsigned NOT NULL AUTO_INCREMENT PRIMARY KEY)"
	)
	samplingQuery := regexp.QuoteMeta("SELECT MIN(`id`) as min_val, MAX(`id`) as max_val FROM `db_a`.`users`")

	for _, tc := range []struct {
		name string
		err  error
	}{
		{
			name: "cold_cache_permission_denied_1142",
			err:  &mysqldriver.MySQLError{Number: 1142, Message: "SELECT command denied to user 'audit'@'%' for table 'users'"},
		},
		{
			name: "cold_cache_child_timeout_with_background_context",
			err:  context.DeadlineExceeded,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gormDB, mock := newMetadataDegradationMockDB(t)
			var samplingCalls int
			if err := gormDB.Callback().Row().Before("gorm:row").Register("count_sampling_queries", func(tx *gorm.DB) {
				if tx.Statement != nil && strings.Contains(tx.Statement.SQL.String(), "SELECT MIN(`id`)") {
					samplingCalls++
				}
			}); err != nil {
				t.Fatalf("register callback: %v", err)
			}

			cache := db.NewTableInfoLayeredCache(&db.TableInfoCacheConfig{
				BaseTTL: time.Minute, MaxBaseEntries: 8, EnableSampleLayer: true,
				SampleTTL: time.Minute, MaxSampleEntries: 8, SweepInterval: 0,
			})
			t.Cleanup(cache.Close)

			// First pass: GetTableInfoForAnalysis runs metadata + page config + sampling once.
			expectSchemaMetaQuery(mock, schema)
			expectTableMetaQueries(mock, schema, table, 10000)
			expectPageConfigQueries(mock, schema, table, 10000)
			mock.ExpectQuery(samplingQuery).WillReturnError(tc.err)

			// Fallback pass must go straight to base metadata without a second sampling attempt.
			expectTableMetaQueries(mock, schema, table, 10000)
			expectShowCreateTableQuery(mock, schema, table, ddl)

			dbCtx := db.NewDBContextForRequestWithVersion(
				context.Background(), gormDB, schema, cache.Canonicalizer(), cache, util.ParseVersion("8.0.36"),
			)

			info, status := collectAnalysisTableInfo(dbCtx, schema, table)
			if status != tableInfoCollectionPartial {
				t.Fatalf("status = %d, want partial (%d)", status, tableInfoCollectionPartial)
			}
			if info == nil || info.Meta == nil || info.Stats != nil || info.CreateTableSQL != ddl {
				t.Fatalf("fallback TableInfo = %#v, want base metadata with DDL and nil Stats", info)
			}
			if samplingCalls != 1 {
				t.Fatalf("sampling query count = %d, want 1 (must not re-sample on fallback)", samplingCalls)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatalf("sqlmock expectations: %v", err)
			}
		})
	}

	t.Run("warm_base_cache_reuses_base_without_second_sampling", func(t *testing.T) {
		gormDB, mock := newMetadataDegradationMockDB(t)
		var samplingCalls int
		if err := gormDB.Callback().Row().Before("gorm:row").Register("count_sampling_queries_base_warm", func(tx *gorm.DB) {
			if tx.Statement != nil && strings.Contains(tx.Statement.SQL.String(), "SELECT MIN(`id`)") {
				samplingCalls++
			}
		}); err != nil {
			t.Fatalf("register callback: %v", err)
		}

		cache := db.NewTableInfoLayeredCache(&db.TableInfoCacheConfig{
			BaseTTL: time.Minute, MaxBaseEntries: 8, EnableSampleLayer: true,
			SampleTTL: time.Minute, MaxSampleEntries: 8, SweepInterval: 0,
		})
		t.Cleanup(cache.Close)

		idCol := &db.TableColumnMeta{
			TableSchema: schema, TableName: table, Name: "id", NameL: "id",
			DataType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true,
		}
		pkIdx := &db.TableIndexMeta{
			Name: "PRIMARY",
			Columns: []*db.IndexColMeta{{
				IndexName: "PRIMARY", ColumnName: "id", ColumnNameL: "id",
				IsUnique: true, IsPrimary: true, SeqInIndex: 1, Cardinality: 10000,
			}},
		}
		base := db.NewTableInfo(&db.TableMeta{
			Schema: schema, Name: table, Rows: 10000, AvgRowLength: 100, DataLength: 1000000,
			Columns: []*db.TableColumnMeta{idCol},
		})
		base.Columns = []*db.TableColumnInfo{{Meta: idCol}}
		base.Indexes = []*db.TableIndexInfo{{Meta: pkIdx}}
		base.CreateTableSQL = ddl
		cache.SetTableInfo(schema, table, base)

		expectSchemaMetaQuery(mock, schema)
		mock.ExpectQuery(samplingQuery).WillReturnError(context.DeadlineExceeded)

		dbCtx := db.NewDBContextForRequestWithVersion(
			context.Background(), gormDB, schema, cache.Canonicalizer(), cache, util.ParseVersion("8.0.36"),
		)

		info, status := collectAnalysisTableInfo(dbCtx, schema, table)
		if status != tableInfoCollectionPartial {
			t.Fatalf("status = %d, want partial (%d)", status, tableInfoCollectionPartial)
		}
		if info == nil || info.Meta == nil || info.Stats != nil || info.CreateTableSQL != ddl {
			t.Fatalf("fallback TableInfo = %#v, want cached base metadata", info)
		}
		if samplingCalls != 1 {
			t.Fatalf("sampling query count = %d, want 1", samplingCalls)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock expectations: %v", err)
		}
	})

	t.Run("warm_stats_cache_preserves_cached_stats_without_second_sampling", func(t *testing.T) {
		gormDB, mock := newMetadataDegradationMockDB(t)
		var samplingCalls int
		if err := gormDB.Callback().Row().Before("gorm:row").Register("count_sampling_queries_stats_warm", func(tx *gorm.DB) {
			if tx.Statement != nil && strings.Contains(tx.Statement.SQL.String(), "SELECT MIN(`id`)") {
				samplingCalls++
			}
		}); err != nil {
			t.Fatalf("register callback: %v", err)
		}

		cache := db.NewTableInfoLayeredCache(&db.TableInfoCacheConfig{
			BaseTTL: time.Minute, MaxBaseEntries: 8, EnableSampleLayer: true,
			SampleTTL: time.Minute, MaxSampleEntries: 8, SweepInterval: 0,
		})
		t.Cleanup(cache.Close)
		cache.SetTableInfo(schema, table, statsOnlyUsersInfo())

		// First pass misses SampleTTL and attempts a fresh sampled load once.
		expectSchemaMetaQuery(mock, schema)
		expectTableMetaQueries(mock, schema, table, 10000)
		expectPageConfigQueries(mock, schema, table, 10000)
		mock.ExpectQuery(samplingQuery).WillReturnError(context.DeadlineExceeded)

		dbCtx := db.NewDBContextForRequestWithVersion(
			context.Background(), gormDB, schema, cache.Canonicalizer(), cache, util.ParseVersion("8.0.36"),
		)

		info, status := collectAnalysisTableInfo(dbCtx, schema, table)
		if status != tableInfoCollectionPartial {
			t.Fatalf("status = %d, want partial (%d)", status, tableInfoCollectionPartial)
		}
		if info == nil || info.Stats == nil || info.Stats.TotalRows != 1000 {
			t.Fatalf("fallback TableInfo = %#v, want cached aggregate stats", info)
		}
		if len(info.Stats.PageSamples) != 0 {
			t.Fatalf("fallback PageSamples = %#v, want empty", info.Stats.PageSamples)
		}
		if samplingCalls != 1 {
			t.Fatalf("sampling query count = %d, want 1", samplingCalls)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock expectations: %v", err)
		}
	})

	t.Run("parent_context_canceled_short_circuits_without_base_fallback", func(t *testing.T) {
		gormDB, mock := newMetadataDegradationMockDB(t)
		parentCtx, cancel := context.WithCancel(context.Background())
		defer cancel()

		cache := db.NewTableInfoLayeredCache(&db.TableInfoCacheConfig{
			BaseTTL: time.Minute, MaxBaseEntries: 8, EnableSampleLayer: true,
			SampleTTL: time.Minute, MaxSampleEntries: 8, SweepInterval: 0,
		})
		t.Cleanup(cache.Close)

		expectSchemaMetaQuery(mock, schema)
		expectTableMetaQueries(mock, schema, table, 10000)
		expectPageConfigQueries(mock, schema, table, 10000)
		mock.ExpectQuery(samplingQuery).WillReturnError(context.Canceled)
		if err := gormDB.Callback().Row().After("gorm:row").Register("cancel_parent_on_sampling", func(tx *gorm.DB) {
			if tx.Statement != nil && strings.Contains(tx.Statement.SQL.String(), "SELECT MIN(`id`)") {
				cancel()
			}
		}); err != nil {
			t.Fatalf("register callback: %v", err)
		}

		dbCtx := db.NewDBContextForRequestWithVersion(
			parentCtx, gormDB, schema, cache.Canonicalizer(), cache, util.ParseVersion("8.0.36"),
		)

		info, status := collectAnalysisTableInfo(dbCtx, schema, table)
		if info != nil || status != tableInfoCollectionUnavailable {
			t.Fatalf("collection result = (%#v, %d), want unavailable after parent cancel", info, status)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("sqlmock expectations: %v", err)
		}
	})
}
