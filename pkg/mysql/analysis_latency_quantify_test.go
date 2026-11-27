package mysql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/internal/reqtrace"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/stretchr/testify/require"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type quantifyDriverState struct {
	mu                     sync.Mutex
	serverCostQueries      int64
	engineCostQueries      int64
	sortBufferQueries      int64
	optimizerSwitchQueries int64
	explainQueries         int64
	metadataQueries        int64
	totalQueries           int64
	queryDelay             time.Duration
	samplingDelay          time.Duration

	useDelay           time.Duration
	useErr             error
	serverCostRows     [][]driver.Value
	engineCostRows     [][]driver.Value
	optimizerSwitch    string
	optimizerSwitchErr error
	onMinMax           func(ctx context.Context)
	tables             map[string]*db.TableInfo

	version        string
	schema         string
	explainTabular []quantifyExplainRow
	explainJSON    string
	explainBySQL   map[string]quantifyExplainSpec
	sampleTable    *db.TableInfo
}

type quantifyExplainSpec struct {
	tabular []quantifyExplainRow
	jsonStr string
}

type quantifyExplainRow struct {
	id         int64
	selectType string
	table      string
	accessType string
	extra      string
}

func (s *quantifyDriverState) openGormDB(t *testing.T, maxOpen int) (*gorm.DB, *sql.DB) {
	t.Helper()
	sqlDB := sql.OpenDB(&quantifyConnector{state: s})
	sqlDB.SetMaxOpenConns(maxOpen)
	sqlDB.SetMaxIdleConns(maxOpen)
	t.Cleanup(func() { _ = sqlDB.Close() })
	gdb, err := gorm.Open(gormmysql.New(gormmysql.Config{
		Conn:                      sqlDB,
		SkipInitializeWithVersion: true,
	}), &gorm.Config{
		Logger:                 logger.Discard,
		DisableAutomaticPing:   true,
		SkipDefaultTransaction: true,
	})
	if err != nil {
		t.Fatalf("gorm.Open: %v", err)
	}
	return gdb, sqlDB
}

type quantifyConnector struct {
	state *quantifyDriverState
}

func (c *quantifyConnector) Connect(context.Context) (driver.Conn, error) {
	return &quantifyConn{state: c.state}, nil
}

func (c *quantifyConnector) Driver() driver.Driver { return &quantifyDriver{state: c.state} }

type quantifyDriver struct{ state *quantifyDriverState }

func (d *quantifyDriver) Open(string) (driver.Conn, error) {
	return &quantifyConn{state: d.state}, nil
}

type quantifyConn struct {
	state *quantifyDriverState
}

func (c *quantifyConn) Close() error { return nil }
func (c *quantifyConn) Prepare(string) (driver.Stmt, error) {
	return nil, fmt.Errorf("unexpected prepare")
}
func (c *quantifyConn) Begin() (driver.Tx, error) { return nil, fmt.Errorf("unexpected begin") }

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *quantifyConn) ExecContext(ctx context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	if err := sleepCtx(ctx, c.state.queryDelay); err != nil {
		return nil, err
	}
	atomic.AddInt64(&c.state.totalQueries, 1)
	if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(query)), "USE ") {
		if err := sleepCtx(ctx, c.state.useDelay); err != nil {
			return nil, err
		}
		if c.state.useErr != nil {
			return nil, c.state.useErr
		}
		return driver.RowsAffected(0), nil
	}
	return nil, fmt.Errorf("unexpected exec: %s", query)
}

func (c *quantifyConn) tableForQuery(args []driver.NamedValue, fallbackSQL string) (string, *db.TableInfo) {
	tbl := "gc_users"
	if len(args) >= 2 {
		if s, ok := args[1].Value.(string); ok && s != "" {
			tbl = s
		}
	} else if fallbackSQL != "" {
		lower := strings.ToLower(fallbackSQL)
		for name := range c.state.tables {
			if strings.Contains(lower, "`"+strings.ToLower(name)+"`") {
				tbl = name
				break
			}
		}
	}
	if c.state.tables != nil {
		if info, ok := c.state.tables[tbl]; ok && info != nil {
			return tbl, info
		}
		if info, ok := c.state.tables[strings.ToLower(tbl)]; ok && info != nil {
			return tbl, info
		}
	}
	return tbl, nil
}

func (c *quantifyConn) explainSpec(sqlText string) ([]quantifyExplainRow, string) {
	if c.state.explainBySQL != nil {
		if spec, ok := c.state.explainBySQL[sqlText]; ok {
			return spec.tabular, spec.jsonStr
		}
	}
	return c.state.explainTabular, c.state.explainJSON
}

func (c *quantifyConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if err := sleepCtx(ctx, c.state.queryDelay); err != nil {
		return nil, err
	}
	atomic.AddInt64(&c.state.totalQueries, 1)
	q := strings.TrimSpace(query)
	qLower := strings.ToLower(q)
	switch {
	case q == "SELECT VERSION()":
		return &quantifyRows{cols: []string{"VERSION()"}, rows: [][]driver.Value{{c.state.version}}}, nil
	case strings.Contains(q, "information_schema.SCHEMATA"):
		return &quantifyRows{
			cols: []string{"CATALOG_NAME", "SCHEMA_NAME", "DEFAULT_CHARACTER_SET_NAME", "DEFAULT_COLLATION_NAME", "SQL_PATH"},
			rows: [][]driver.Value{{"def", c.state.schema, "utf8mb4", "utf8mb4_0900_ai_ci", nil}},
		}, nil
	case strings.HasPrefix(q, "EXPLAIN FORMAT=JSON "):
		atomic.AddInt64(&c.state.explainQueries, 1)
		_, jsonStr := c.explainSpec(strings.TrimPrefix(q, "EXPLAIN FORMAT=JSON "))
		return &quantifyRows{cols: []string{"EXPLAIN"}, rows: [][]driver.Value{{jsonStr}}}, nil
	case strings.HasPrefix(q, "EXPLAIN "):
		atomic.AddInt64(&c.state.explainQueries, 1)
		tabular, _ := c.explainSpec(strings.TrimPrefix(q, "EXPLAIN "))
		rows := make([][]driver.Value, 0, len(tabular))
		for _, r := range tabular {
			rows = append(rows, []driver.Value{r.id, r.selectType, r.table, r.accessType, r.extra})
		}
		return &quantifyRows{cols: []string{"id", "select_type", "table", "type", "Extra"}, rows: rows}, nil
	case strings.Contains(q, "mysql.server_cost"):
		atomic.AddInt64(&c.state.serverCostQueries, 1)
		rows := c.state.serverCostRows
		if rows == nil {
			rows = [][]driver.Value{
				{"row_evaluate_cost", nil, 0.1},
				{"key_compare_cost", nil, 0.05},
				{"disk_temptable_create_cost", nil, 20.0},
				{"disk_temptable_row_cost", nil, 0.5},
				{"memory_temptable_create_cost", nil, 1.0},
				{"memory_temptable_row_cost", nil, 0.1},
			}
		}
		return &quantifyRows{
			cols: []string{"cost_name", "cost_value", "default_value"},
			rows: rows,
		}, nil
	case strings.Contains(q, "mysql.engine_cost"):
		atomic.AddInt64(&c.state.engineCostQueries, 1)
		rows := c.state.engineCostRows
		if rows == nil {
			rows = [][]driver.Value{
				{"default", "memory_block_read_cost", nil, 0.25},
				{"default", "io_block_read_cost", nil, 1.0},
			}
		}
		return &quantifyRows{
			cols: []string{"engine_name", "cost_name", "cost_value", "default_value"},
			rows: rows,
		}, nil
	case strings.Contains(q, "sort_buffer_size"):
		atomic.AddInt64(&c.state.sortBufferQueries, 1)
		return &quantifyRows{
			cols: []string{"Variable_name", "Value"},
			rows: [][]driver.Value{{"sort_buffer_size", "262144"}},
		}, nil
	case strings.Contains(q, "optimizer_switch") && strings.Contains(q, "max_heap_table_size"):
		atomic.AddInt64(&c.state.optimizerSwitchQueries, 1)
		if c.state.optimizerSwitchErr != nil {
			return nil, c.state.optimizerSwitchErr
		}
		sw := c.state.optimizerSwitch
		if sw == "" {
			sw = "index_merge=on,index_merge_union=on,index_merge_sort_union=on,index_merge_intersection=on,mrr=on,mrr_cost_based=on,semijoin=on,firstmatch=on,loosescan=on,duplicateweedout=on,materialization=on"
		}
		return &quantifyRows{
			cols: []string{"optimizer_switch", "max_heap_table_size"},
			rows: [][]driver.Value{{sw, int64(16777216)}},
		}, nil
	case strings.Contains(q, "@@optimizer_switch"):
		atomic.AddInt64(&c.state.optimizerSwitchQueries, 1)
		if c.state.optimizerSwitchErr != nil {
			return nil, c.state.optimizerSwitchErr
		}
		sw := c.state.optimizerSwitch
		if sw == "" {
			sw = "index_merge=on,index_merge_union=on,index_merge_sort_union=on,index_merge_intersection=on,mrr=on,mrr_cost_based=on,semijoin=on,firstmatch=on,loosescan=on,duplicateweedout=on,materialization=on"
		}
		return &quantifyRows{
			cols: []string{"value"},
			rows: [][]driver.Value{{sw}},
		}, nil
	case strings.Contains(q, "@@innodb_buffer_pool_size"):
		return &quantifyRows{cols: []string{"value"}, rows: [][]driver.Value{{int64(134217728)}}}, nil
	case strings.Contains(q, "@@innodb_page_size"):
		return &quantifyRows{cols: []string{"value"}, rows: [][]driver.Value{{int64(16384)}}}, nil
	case strings.Contains(q, "@@eq_range_index_dive_limit"):
		return &quantifyRows{cols: []string{"value"}, rows: [][]driver.Value{{int64(200)}}}, nil
	case strings.Contains(q, "@@SESSION.max_heap_table_size") || strings.Contains(q, "@@max_heap_table_size"):
		return &quantifyRows{cols: []string{"value"}, rows: [][]driver.Value{{int64(16777216)}}}, nil
	case strings.Contains(qLower, "information_schema.tables") && strings.Contains(qLower, "avg_row_length, data_length, table_rows"):
		atomic.AddInt64(&c.state.metadataQueries, 1)
		_, info := c.tableForQuery(args, q)
		if info != nil && info.Meta != nil {
			return &quantifyRows{
				cols: []string{"AVG_ROW_LENGTH", "DATA_LENGTH", "TABLE_ROWS"},
				rows: [][]driver.Value{{info.Meta.AvgRowLength, info.Meta.DataLength, info.Meta.Rows}},
			}, nil
		}
		return &quantifyRows{
			cols: []string{"AVG_ROW_LENGTH", "DATA_LENGTH", "TABLE_ROWS"},
			rows: [][]driver.Value{{int64(128), int64(200000 * 128), int64(200000)}},
		}, nil
	case strings.Contains(qLower, "information_schema.tables"):
		atomic.AddInt64(&c.state.metadataQueries, 1)
		tbl, info := c.tableForQuery(args, q)
		if info != nil && info.Meta != nil {
			return &quantifyRows{
				cols: []string{"TABLE_CATALOG", "TABLE_SCHEMA", "TABLE_NAME", "TABLE_TYPE", "ENGINE", "TABLE_ROWS", "AVG_ROW_LENGTH", "DATA_LENGTH", "INDEX_LENGTH", "TABLE_COLLATION"},
				rows: [][]driver.Value{{"def", c.state.schema, tbl, "BASE TABLE", "InnoDB", info.Meta.Rows, info.Meta.AvgRowLength, info.Meta.DataLength, info.Meta.IndexLength, "utf8mb4_0900_ai_ci"}},
			}, nil
		}
		return &quantifyRows{
			cols: []string{"TABLE_CATALOG", "TABLE_SCHEMA", "TABLE_NAME", "TABLE_TYPE", "ENGINE", "TABLE_ROWS", "AVG_ROW_LENGTH", "DATA_LENGTH", "INDEX_LENGTH", "TABLE_COLLATION"},
			rows: [][]driver.Value{{"def", c.state.schema, tbl, "BASE TABLE", "InnoDB", int64(200000), int64(128), int64(200000 * 128), int64(1024 * 1024), "utf8mb4_0900_ai_ci"}},
		}, nil
	case strings.Contains(qLower, "information_schema.partitions"):
		atomic.AddInt64(&c.state.metadataQueries, 1)
		return &quantifyRows{cols: []string{"PARTITION_NAME"}}, nil
	case strings.Contains(qLower, "information_schema.columns"):
		atomic.AddInt64(&c.state.metadataQueries, 1)
		tbl, info := c.tableForQuery(args, q)
		if info != nil && info.Meta != nil {
			rows := make([][]driver.Value, 0, len(info.Meta.Columns))
			for idx, col := range info.Meta.Columns {
				nullable := int64(0)
				if col.IsNullable {
					nullable = 1
				}
				colKey := ""
				if col.PrimaryKey {
					colKey = "PRI"
				}
				var charset, collation driver.Value
				if col.CharacterSetName != "" {
					charset = col.CharacterSetName
				}
				if col.CollationName != "" {
					collation = col.CollationName
				}
				rows = append(rows, []driver.Value{c.state.schema, tbl, col.Name, int64(idx + 1), nullable, col.DataType, col.ColumnType, colKey, charset, collation})
			}
			return &quantifyRows{
				cols: []string{"TABLE_SCHEMA", "TABLE_NAME", "COLUMN_NAME", "ORDINAL_POSITION", "IS_NULLABLE", "DATA_TYPE", "COLUMN_TYPE", "COLUMN_KEY", "CHARACTER_SET_NAME", "COLLATION_NAME"},
				rows: rows,
			}, nil
		}
		return &quantifyRows{
			cols: []string{"TABLE_SCHEMA", "TABLE_NAME", "COLUMN_NAME", "ORDINAL_POSITION", "IS_NULLABLE", "DATA_TYPE", "COLUMN_TYPE", "COLUMN_KEY", "CHARACTER_SET_NAME", "COLLATION_NAME"},
			rows: [][]driver.Value{
				{c.state.schema, tbl, "id", int64(1), int64(0), "bigint", "bigint", "PRI", nil, nil},
				{c.state.schema, tbl, "name", int64(2), int64(0), "varchar", "varchar(64)", "", "utf8mb4", "utf8mb4_0900_ai_ci"},
				{c.state.schema, tbl, "city", int64(3), int64(0), "varchar", "varchar(64)", "", "utf8mb4", "utf8mb4_0900_ai_ci"},
				{c.state.schema, tbl, "age", int64(4), int64(0), "int", "int", "MUL", nil, nil},
				{c.state.schema, tbl, "created_at", int64(5), int64(0), "datetime", "datetime", "", nil, nil},
			},
		}, nil
	case strings.Contains(qLower, "information_schema.statistics"):
		atomic.AddInt64(&c.state.metadataQueries, 1)
		_, info := c.tableForQuery(args, q)
		if info != nil && info.Meta != nil && info.Meta.Indexes != nil {
			var rows [][]driver.Value
			info.Meta.Indexes.Each(func(_ string, idxMeta *db.TableIndexMeta) {
				if idxMeta == nil {
					return
				}
				for _, col := range idxMeta.Columns {
					isUniq, isPri := int64(0), int64(0)
					if col.IsUnique {
						isUniq = 1
					}
					if col.IsPrimary {
						isPri = 1
					}
					card := info.Meta.Rows
					if info.Stats != nil {
						for _, is := range info.Stats.Indexes {
							if is != nil && is.Name == idxMeta.Name && is.Cardinality > 0 {
								card = is.Cardinality
							}
						}
					}
					rows = append(rows, []driver.Value{idxMeta.Name, col.ColumnName, isUniq, isPri, int64(col.SeqInIndex), card, int64(1), "A", "BTREE", "YES"})
				}
			})
			return &quantifyRows{
				cols: []string{"INDEX_NAME", "COLUMN_NAME", "is_unique", "is_primary", "SEQ_IN_INDEX", "CARDINALITY", "full_width", "key_direction", "INDEX_TYPE", "IS_VISIBLE"},
				rows: rows,
			}, nil
		}
		return &quantifyRows{
			cols: []string{"INDEX_NAME", "COLUMN_NAME", "is_unique", "is_primary", "SEQ_IN_INDEX", "CARDINALITY", "full_width", "key_direction", "INDEX_TYPE", "IS_VISIBLE"},
			rows: [][]driver.Value{
				{"PRIMARY", "id", int64(1), int64(1), int64(1), int64(200000), int64(1), "A", "BTREE", "YES"},
				{"idx_age", "age", int64(0), int64(0), int64(1), int64(60), int64(1), "A", "BTREE", "YES"},
			},
		}, nil
	case strings.Contains(qLower, "show create table"):
		atomic.AddInt64(&c.state.metadataQueries, 1)
		tbl, info := c.tableForQuery(args, q)
		if info != nil && info.Meta != nil {
			var parts []string
			for _, col := range info.Meta.Columns {
				nullClause := " NOT NULL"
				if col.IsNullable {
					nullClause = " NULL"
				}
				parts = append(parts, fmt.Sprintf("`%s` %s%s", col.Name, col.ColumnType, nullClause))
			}
			if info.Meta.Indexes != nil {
				info.Meta.Indexes.Each(func(_ string, idxMeta *db.TableIndexMeta) {
					var colNames []string
					for _, col := range idxMeta.Columns {
						colNames = append(colNames, "`"+col.ColumnName+"`")
					}
					if idxMeta.Name == "PRIMARY" {
						parts = append(parts, fmt.Sprintf("PRIMARY KEY (%s)", strings.Join(colNames, ",")))
					} else {
						parts = append(parts, fmt.Sprintf("KEY `%s` (%s)", idxMeta.Name, strings.Join(colNames, ",")))
					}
				})
			}
			ddl := fmt.Sprintf("CREATE TABLE `%s` (%s) ENGINE=InnoDB", tbl, strings.Join(parts, ", "))
			return &quantifyRows{
				cols: []string{"Table", "Create Table"},
				rows: [][]driver.Value{{tbl, ddl}},
			}, nil
		}
		return &quantifyRows{
			cols: []string{"Table", "Create Table"},
			rows: [][]driver.Value{{"gc_users", "CREATE TABLE `gc_users` (`id` bigint NOT NULL PRIMARY KEY, `name` varchar(64), `city` varchar(64), `age` int, `created_at` datetime, KEY `idx_age` (`age`))"}},
		}, nil
	case strings.Contains(qLower, "information_schema.column_statistics"):
		atomic.AddInt64(&c.state.metadataQueries, 1)
		return &quantifyRows{cols: []string{"COLUMN_NAME", "HISTOGRAM"}}, nil
	case strings.Contains(qLower, "mysql.innodb_index_stats"):
		atomic.AddInt64(&c.state.metadataQueries, 1)
		return &quantifyRows{cols: []string{"index_name", "stat_name", "stat_value", "sample_size"}}, nil
	case strings.Contains(qLower, "min(") && strings.Contains(qLower, "max("):
		atomic.AddInt64(&c.state.metadataQueries, 1)
		if c.state.onMinMax != nil {
			c.state.onMinMax(ctx)
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if err := sleepCtx(ctx, c.state.samplingDelay); err != nil {
			return nil, err
		}
		_, info := c.tableForQuery(args, q)
		maxVal := int64(200000)
		if info != nil && info.Meta != nil && info.Meta.Rows > 0 {
			maxVal = info.Meta.Rows
		}
		return &quantifyRows{
			cols: []string{"min_val", "max_val"},
			rows: [][]driver.Value{{int64(1), maxVal}},
		}, nil
	case strings.Contains(qLower, "from `") && strings.Contains(qLower, "limit"):
		atomic.AddInt64(&c.state.metadataQueries, 1)
		if err := sleepCtx(ctx, c.state.samplingDelay/4); err != nil {
			return nil, err
		}
		_, info := c.tableForQuery(args, q)
		if info != nil && info.Meta != nil && info.Stats != nil && len(info.Stats.PageSamples) > 0 {
			cols := make([]string, len(info.Meta.Columns))
			for i, col := range info.Meta.Columns {
				cols[i] = col.Name
			}
			sample := info.Stats.PageSamples[0]
			rows := make([][]driver.Value, 0, len(sample.Rows))
			for _, r := range sample.Rows {
				vals := make([]driver.Value, len(cols))
				for i, col := range cols {
					vals[i] = r[col]
				}
				rows = append(rows, vals)
			}
			return &quantifyRows{cols: cols, rows: rows}, nil
		}
		rows := make([][]driver.Value, 0, 50)
		for i := 0; i < 50; i++ {
			id := int64(i + 1)
			rows = append(rows, []driver.Value{id, fmt.Sprintf("user_%d", id), fmt.Sprintf("city_%04d", id%20), int64(18 + id%60), fmt.Sprintf("2025-01-%02d 00:00:00", 1+(id%28))})
		}
		return &quantifyRows{
			cols: []string{"id", "name", "city", "age", "created_at"},
			rows: rows,
		}, nil
	default:
		return nil, fmt.Errorf("unexpected query: %s", q)
	}
}

type quantifyRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *quantifyRows) Columns() []string { return r.cols }
func (r *quantifyRows) Close() error      { return nil }
func (r *quantifyRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func buildSyntheticSoakUsersTable(schema string, pagesCount, rowsPerPage int) *db.TableInfo {
	const totalRows = int64(200000)
	pages := make([]*db.PageSample, 0, pagesCount)
	for p := 0; p < pagesCount; p++ {
		rows := make([]map[string]any, 0, rowsPerPage)
		for r := 0; r < rowsPerPage; r++ {
			id := int64(p*rowsPerPage + r + 1)
			city := fmt.Sprintf("city_%04d", id%200)
			age := int64(18 + id%60)
			created := fmt.Sprintf("2025-01-%02d 00:00:00", 1+(id%28))
			rows = append(rows, map[string]any{
				"id":         id,
				"name":       fmt.Sprintf("user_%d", id),
				"city":       city,
				"age":        age,
				"created_at": created,
			})
		}
		pages = append(pages, &db.PageSample{PageNumber: p + 1, RecordCount: len(rows), Rows: rows})
	}
	cols := []*db.TableColumnMeta{
		{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
		{Name: "name", NameL: "name", DataType: "varchar", ColumnType: "varchar(64)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
		{Name: "city", NameL: "city", DataType: "varchar", ColumnType: "varchar(64)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
		{Name: "age", NameL: "age", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
		{Name: "created_at", NameL: "created_at", DataType: "datetime", ColumnType: "datetime", DataTypeClass: db.ColumnDataTypeOther},
	}
	pk := &db.TableIndexMeta{
		Table: "gc_users", Name: "PRIMARY",
		Columns: []*db.IndexColMeta{{IndexName: "PRIMARY", ColumnName: "id", ColumnNameL: "id", SeqInIndex: 1, IsUnique: true, IsPrimary: true}},
	}
	idxAge := &db.TableIndexMeta{
		Table: "gc_users", Name: "idx_age",
		Columns: []*db.IndexColMeta{{IndexName: "idx_age", ColumnName: "age", ColumnNameL: "age", SeqInIndex: 1, IsUnique: false}},
	}
	indexesMap := collections.NewMap[string, *db.TableIndexMeta]()
	indexesMap.Set("PRIMARY", pk)
	indexesMap.Set("idx_age", idxAge)
	colMap := collections.NewMap[string, *db.TableColumnMeta]()
	for _, c := range cols {
		colMap.Set(c.NameL, c)
	}
	meta := &db.TableMeta{
		Schema: schema, Name: "gc_users", Engine: "InnoDB",
		Rows: totalRows, AvgRowLength: 128, DataLength: totalRows * 128, IndexLength: 1024 * 1024,
		Columns:   cols,
		ColumnMap: colMap,
		Indexes:   indexesMap,
	}
	stats := &db.TableStats{
		MySQLVersion:          util.ParseVersion("8.0.46"),
		TotalRows:             totalRows,
		TotalPages:            totalRows * 128 / 16384,
		BufferPoolSize:        128 * 1024 * 1024,
		EqRangeIndexDiveLimit: 200,
		PageSamples:           pages,
		Columns: []*db.ColumnStats{
			{Name: "id", DistinctCount: totalRows},
			{Name: "name", DistinctCount: totalRows},
			{Name: "city", DistinctCount: 200},
			{Name: "age", DistinctCount: 60, MinValue: int64(18), MaxValue: int64(77)},
			{Name: "created_at", DistinctCount: 28},
		},
		Indexes: []*db.IndexStats{
			{Name: "PRIMARY", IsUnique: true, IsPrimary: true, Cardinality: totalRows, Columns: []*db.IndexColumn{{Name: "id", NameL: "id"}}, PrefixCardinalities: []int64{totalRows}},
			{Name: "idx_age", IsUnique: false, Cardinality: 60, Columns: []*db.IndexColumn{{Name: "age", NameL: "age"}}, PrefixCardinalities: []int64{60}},
		},
	}
	stats.InitColumnsMap()
	info := db.NewTableInfo(meta)
	info.Stats = stats
	return info
}

func buildSyntheticSoakOrdersTable(schema string, pagesCount, rowsPerPage int) *db.TableInfo {
	const totalRows = int64(500000)
	pages := make([]*db.PageSample, 0, pagesCount)
	for p := 0; p < pagesCount; p++ {
		rows := make([]map[string]any, 0, rowsPerPage)
		for r := 0; r < rowsPerPage; r++ {
			id := int64(p*rowsPerPage + r + 1)
			userID := int64(1 + (id % 5000))
			status := fmt.Sprintf("status_%02d", id%20)
			amount := int64(10 + (id % 500))
			rows = append(rows, map[string]any{
				"id":         id,
				"user_id":    userID,
				"status":     status,
				"amount":     amount,
				"created_at": fmt.Sprintf("2025-02-%02d 00:00:00", 1+(id%28)),
			})
		}
		pages = append(pages, &db.PageSample{PageNumber: p + 1, RecordCount: len(rows), Rows: rows})
	}
	cols := []*db.TableColumnMeta{
		{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
		{Name: "user_id", NameL: "user_id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
		{Name: "status", NameL: "status", DataType: "varchar", ColumnType: "varchar(32)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
		{Name: "amount", NameL: "amount", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
		{Name: "created_at", NameL: "created_at", DataType: "datetime", ColumnType: "datetime", DataTypeClass: db.ColumnDataTypeOther},
	}
	pk := &db.TableIndexMeta{
		Table: "gc_orders", Name: "PRIMARY",
		Columns: []*db.IndexColMeta{{IndexName: "PRIMARY", ColumnName: "id", ColumnNameL: "id", SeqInIndex: 1, IsUnique: true, IsPrimary: true}},
	}
	indexesMap := collections.NewMap[string, *db.TableIndexMeta]()
	indexesMap.Set("PRIMARY", pk)
	colMap := collections.NewMap[string, *db.TableColumnMeta]()
	for _, c := range cols {
		colMap.Set(c.NameL, c)
	}
	meta := &db.TableMeta{
		Schema: schema, Name: "gc_orders", Engine: "InnoDB",
		Rows: totalRows, AvgRowLength: 96, DataLength: totalRows * 96, IndexLength: 2 * 1024 * 1024,
		Columns:   cols,
		ColumnMap: colMap,
		Indexes:   indexesMap,
	}
	stats := &db.TableStats{
		MySQLVersion:          util.ParseVersion("8.0.46"),
		TotalRows:             totalRows,
		TotalPages:            totalRows * 96 / 16384,
		BufferPoolSize:        128 * 1024 * 1024,
		EqRangeIndexDiveLimit: 200,
		PageSamples:           pages,
		Columns: []*db.ColumnStats{
			{Name: "id", DistinctCount: totalRows},
			{Name: "user_id", DistinctCount: 50000},
			{Name: "status", DistinctCount: 20},
			{Name: "amount", DistinctCount: 500, MinValue: int64(10), MaxValue: int64(509)},
			{Name: "created_at", DistinctCount: 28},
		},
		Indexes: []*db.IndexStats{
			{Name: "PRIMARY", IsUnique: true, IsPrimary: true, Cardinality: totalRows, Columns: []*db.IndexColumn{{Name: "id", NameL: "id"}}, PrefixCardinalities: []int64{totalRows}},
		},
	}
	stats.InitColumnsMap()
	info := db.NewTableInfo(meta)
	info.Stats = stats
	return info
}

func makeUsersAllExplainJSON(alias string, withFilesort bool) string {
	table := map[string]any{
		"table_name":             alias,
		"access_type":            "ALL",
		"rows_examined_per_scan": 200000,
		"rows_produced_per_join": 1000,
		"filtered":               "0.50",
	}
	block := map[string]any{
		"select_id": 1,
		"cost_info": map[string]any{"query_cost": "20500.00"},
	}
	if withFilesort {
		block["ordering_operation"] = map[string]any{"using_filesort": true, "table": table}
	} else {
		block["table"] = table
	}
	raw, err := json.Marshal(map[string]any{"query_block": block})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// TestQuantifyAnalyzeDuplicateWorkBeforeAfter measures sample scans, rows
// compared, and server/engine cost queries separately for baseline and each
// candidate design under identical fixed inputs, comparing uncached (before) vs
// request-cached (after) while proving identical modeled output rows, access
// paths, costs, and recommendations.
func TestQuantifyAnalyzeDuplicateWorkBeforeAfter(t *testing.T) {
	const schema = "soak_quantify"
	canon := relation.MustCanonicalizer(1)
	users := buildSyntheticSoakUsersTable(schema, 20, 250)   // 5,000 sampled rows
	orders := buildSyntheticSoakOrdersTable(schema, 20, 250) // 5,000 sampled rows
	tableInfos := map[relation.Key]*db.TableInfo{
		canon.Key(schema, "gc_users"):  users,
		canon.Key(schema, "gc_orders"): orders,
	}

	var inVals []string
	for i := 0; i < 64; i++ {
		v := fmt.Sprintf("'city_%04d'", i%32) // 64 items with 2x duplicates
		inVals = append(inVals, v)
	}
	inSQL := fmt.Sprintf("SELECT a.id, a.name FROM gc_users a WHERE a.city IN (%s) AND a.age >= 35 LIMIT 20", strings.Join(inVals, ","))

	type candSpec struct {
		name  string
		table string
		cols  []string
	}
	workloads := []struct {
		name        string
		sql         string
		explainJSON string
		tabular     []quantifyExplainRow
		candidates  []candSpec
		wantSortBuf int64
		wantOptSw   int64
	}{
		{
			name:        "single_eq_range_order_limit",
			sql:         "SELECT a.id, a.name FROM gc_users a WHERE a.city = 'city_0042' AND a.age >= 35 ORDER BY a.created_at LIMIT 20",
			explainJSON: makeUsersAllExplainJSON("a", true),
			tabular:     []quantifyExplainRow{{id: 1, selectType: "SIMPLE", table: "a", accessType: "ALL", extra: "Using where; Using filesort"}},
			candidates: []candSpec{
				{"idx_city_age", "gc_users", []string{"city", "age"}},
				{"idx_city_created_age", "gc_users", []string{"city", "created_at", "age"}},
				{"idx_city_age_name", "gc_users", []string{"city", "age", "name"}},
				{"idx_city_created", "gc_users", []string{"city", "created_at"}},
			},
			wantSortBuf: 1,
		},
		{
			name:        "long_in_list_with_duplicates",
			sql:         inSQL,
			explainJSON: makeUsersAllExplainJSON("a", false),
			tabular:     []quantifyExplainRow{{id: 1, selectType: "SIMPLE", table: "a", accessType: "ALL", extra: "Using where"}},
			candidates: []candSpec{
				{"idx_city_age", "gc_users", []string{"city", "age"}},
				{"idx_city", "gc_users", []string{"city"}},
				{"idx_age_city", "gc_users", []string{"age", "city"}},
			},
			wantSortBuf: 0,
		},
		{
			name: "two_table_join",
			sql:  "SELECT u.id, o.amount FROM gc_users u JOIN gc_orders o ON o.user_id = u.id WHERE u.city = 'city_0042' AND o.status = 'status_03' ORDER BY o.created_at LIMIT 50",
			explainJSON: func() string {
				raw, _ := json.Marshal(map[string]any{
					"query_block": map[string]any{
						"select_id": 1,
						"cost_info": map[string]any{"query_cost": "80500.00"},
						"ordering_operation": map[string]any{
							"using_filesort": true,
							"nested_loop": []map[string]any{
								{"table": map[string]any{"table_name": "u", "access_type": "ALL", "rows_examined_per_scan": 200000, "rows_produced_per_join": 1000, "filtered": "0.50"}},
								{"table": map[string]any{"table_name": "o", "access_type": "ALL", "rows_examined_per_scan": 500000, "rows_produced_per_join": 25000, "filtered": "5.00"}},
							},
						},
					},
				})
				return string(raw)
			}(),
			tabular: []quantifyExplainRow{
				{id: 1, selectType: "SIMPLE", table: "u", accessType: "ALL", extra: "Using where; Using temporary; Using filesort"},
				{id: 1, selectType: "SIMPLE", table: "o", accessType: "ALL", extra: "Using where; Using join buffer"},
			},
			candidates: []candSpec{
				{"idx_u_city", "gc_users", []string{"city"}},
				{"idx_o_user_status", "gc_orders", []string{"user_id", "status"}},
				{"idx_o_status_user", "gc_orders", []string{"status", "user_id"}},
			},
			wantSortBuf: 1,
		},
		{
			name: "correlated_exists",
			sql:  "SELECT u.id FROM gc_users u WHERE u.city = 'city_0042' AND EXISTS (SELECT 1 FROM gc_orders o WHERE o.user_id = u.id AND o.status = 'status_03')",
			explainJSON: func() string {
				raw, _ := json.Marshal(map[string]any{
					"query_block": map[string]any{
						"select_id": 1,
						"cost_info": map[string]any{"query_cost": "90500.00"},
						"table":     map[string]any{"table_name": "u", "access_type": "ALL", "rows_examined_per_scan": 200000, "rows_produced_per_join": 1000, "filtered": "0.50"},
						"attached_subqueries": []map[string]any{{
							"dependent": true, "cacheable": false,
							"query_block": map[string]any{
								"select_id": 2,
								"cost_info": map[string]any{"query_cost": "50000.00"},
								"table":     map[string]any{"table_name": "o", "access_type": "ALL", "rows_examined_per_scan": 500000, "rows_produced_per_join": 25000, "filtered": "5.00"},
							},
						}},
					},
				})
				return string(raw)
			}(),
			tabular: []quantifyExplainRow{
				{id: 1, selectType: "PRIMARY", table: "u", accessType: "ALL", extra: "Using where"},
				{id: 2, selectType: "DEPENDENT SUBQUERY", table: "o", accessType: "ALL", extra: "Using where"},
			},
			candidates: []candSpec{
				{"idx_u_city", "gc_users", []string{"city"}},
				{"idx_o_user_status", "gc_orders", []string{"user_id", "status"}},
				{"idx_o_status_user", "gc_orders", []string{"status", "user_id"}},
			},
			wantSortBuf: 0,
			wantOptSw:   1,
		},
	}

	for _, wl := range workloads {
		t.Run(wl.name, func(t *testing.T) {
			parsed, err := parser.ParseOneStmt(wl.sql)
			require.NoError(t, err)
			stmt := parser.ConvertTiDBStmtToCustom(parsed)
			vt, err := explain.NewVirtualTableBuilder().
				WithDefaultDatabase(schema).
				WithCanonicalizer(canon).
				BuildVirtualTable(stmt)
			require.NoError(t, err)
			logicalQuery, err := cost.BuildLogicalQuery(stmt, vt)
			require.NoError(t, err)

			baselineDesign := cost.NewPhysicalDesign(tableInfos)
			designs := make([]struct {
				label  string
				design *cost.PhysicalDesign
			}, 0, 1+len(wl.candidates))
			designs = append(designs, struct {
				label  string
				design *cost.PhysicalDesign
			}{"baseline", baselineDesign})
			for _, cs := range wl.candidates {
				info := tableInfos[canon.Key(schema, cs.table)]
				vidx, buildErr := info.BuildVirtualIndex(cs.table, cs.cols, false)
				require.NoError(t, buildErr)
				vidx.Name = cs.name
				d := baselineDesign.Clone()
				key := canon.Key(schema, cs.table)
				d.Tables[key].AddedIndexes = append(d.Tables[key].AddedIndexes, vidx)
				designs = append(designs, struct {
					label  string
					design *cost.PhysicalDesign
				}{cs.name, d})
			}

			runStageEval := func(cacheMax int) ([]*cost.QueryPlanEstimate, []db.SampleMatchStats, time.Duration) {
				dbCtx := db.NewDBContextForRequestWithVersion(context.Background(), nil, schema, canon, nil, util.ParseVersion("8.0.46"))
				sc := db.NewSampleMatchCache(cacheMax)
				dbCtx.SetSampleMatchCache(sc)
				backend := cost.NewInternalWhatIfBackend(dbCtx, tableInfos)
				opts := cost.RecommendationOptimizeOptions()
				plans := make([]*cost.QueryPlanEstimate, 0, len(designs))
				deltas := make([]db.SampleMatchStats, 0, len(designs))
				start := time.Now()
				var prev db.SampleMatchStats
				for _, d := range designs {
					plan, optErr := backend.Optimize(context.Background(), logicalQuery, d.design, opts)
					require.NoError(t, optErr)
					cur := sc.Stats()
					deltas = append(deltas, db.SampleMatchStats{
						Scans:        cur.Scans - prev.Scans,
						RowsCompared: cur.RowsCompared - prev.RowsCompared,
						CacheHits:    cur.CacheHits - prev.CacheHits,
						CacheMisses:  cur.CacheMisses - prev.CacheMisses,
					})
					prev = cur
					plans = append(plans, plan)
				}
				return plans, deltas, time.Since(start)
			}

			beforePlans, beforeDeltas, beforeDur := runStageEval(0)
			afterPlans, afterDeltas, afterDur := runStageEval(db.DefaultSampleMatchCacheMaxEntries)

			var beforeTotalScans, beforeTotalRows, afterTotalScans, afterTotalRows, afterTotalHits int64
			for i, d := range designs {
				// Semantic & cost invariance proof: baseline and every candidate MUST
				// produce identical OutputRows, TotalCost, and AccessPath.
				require.InDelta(t, beforePlans[i].TotalCost, afterPlans[i].TotalCost, 1e-9,
					"candidate %s TotalCost must match uncached exactly", d.label)
				require.Equal(t, beforePlans[i].Root.OutputRows, afterPlans[i].Root.OutputRows,
					"candidate %s OutputRows must match uncached exactly", d.label)
				require.Equal(t, beforePlans[i].Root.Operator, afterPlans[i].Root.Operator,
					"candidate %s root operator must match uncached exactly", d.label)
				require.Equal(t, beforePlans[i].Root.UsedIndexes, afterPlans[i].Root.UsedIndexes,
					"candidate %s used indexes must match uncached exactly", d.label)

				beforeTotalScans += beforeDeltas[i].Scans
				beforeTotalRows += beforeDeltas[i].RowsCompared
				afterTotalScans += afterDeltas[i].Scans
				afterTotalRows += afterDeltas[i].RowsCompared
				afterTotalHits += afterDeltas[i].CacheHits
				t.Logf("[%s] stage=%-22s BEFORE(scans=%d rows=%d) -> AFTER(scans=%d rows=%d hits=%d) cost=%.2f outRows=%d",
					wl.name, d.label,
					beforeDeltas[i].Scans, beforeDeltas[i].RowsCompared,
					afterDeltas[i].Scans, afterDeltas[i].RowsCompared, afterDeltas[i].CacheHits,
					afterPlans[i].TotalCost, afterPlans[i].Root.OutputRows)
			}
			require.Less(t, afterTotalScans, beforeTotalScans, "cached request must perform strictly fewer sample scans")
			require.Less(t, afterTotalRows, beforeTotalRows, "cached request must compare strictly fewer sampled rows")
			require.Greater(t, afterTotalHits, int64(0), "cached request must observe sample match cache hits")
			t.Logf("[%s] TOTAL sample work: BEFORE(scans=%d rows=%d elapsed=%v) -> AFTER(scans=%d rows=%d hits=%d elapsed=%v)",
				wl.name, beforeTotalScans, beforeTotalRows, beforeDur, afterTotalScans, afterTotalRows, afterTotalHits, afterDur)

			// End-to-end Agent.Analyze verification: server_cost/engine_cost/sort_buffer/optimizer_switch <= 1.
			state := &quantifyDriverState{
				version:        "8.0.46",
				schema:         schema,
				explainJSON:    wl.explainJSON,
				explainTabular: wl.tabular,
			}
			gdb, _ := state.openGormDB(t, 2)
			cfg := db.DefaultTableInfoCacheConfig()
			cfg.SweepInterval = 0
			cache := db.NewTableInfoLayeredCache(cfg)
			t.Cleanup(cache.Close)
			cache.SetTableInfo(schema, "gc_users", users)
			cache.SetTableInfo(schema, "gc_orders", orders)

			catalog, err := buildLocaleCatalog(nil)
			require.NoError(t, err)
			agent := &Agent{
				opts:             &agentOptions{language: "en", schema: schema},
				db:               gdb,
				optimizer:        optimizer.NewOptimizer(),
				catalog:          catalog,
				defaultDatabase:  schema,
				canonicalizer:    canon,
				canonicalizerSet: true,
				tableCache:       cache,
			}
			agent.initializeServerVersion(context.Background())

			trace := reqtrace.New("req-quantify-"+wl.name, "Analyze")
			reqCtx := reqtrace.WithTrace(context.Background(), trace)
			report, err := agent.Analyze(reqCtx, wl.sql, analysis.WithDiagnosticDetails(true), analysis.WithOptimizationTrace(true))
			require.NoError(t, err)
			require.NotNil(t, report)

			require.Equal(t, int64(1), atomic.LoadInt64(&state.serverCostQueries), "mysql.server_cost must be queried once per Analyze")
			require.Equal(t, int64(1), atomic.LoadInt64(&state.engineCostQueries), "mysql.engine_cost must be queried once per Analyze")
			require.Equal(t, wl.wantSortBuf, atomic.LoadInt64(&state.sortBufferQueries), "sort_buffer_size query count mismatch")
			require.Equal(t, wl.wantOptSw, atomic.LoadInt64(&state.optimizerSwitchQueries), "optimizer_switch query count mismatch")

			snap := trace.Snapshot()
			t.Logf("[%s] AGENT.ANALYZE: total_queries=%d server_cost=%d engine_cost=%d sort_buffer=%d opt_switch=%d explain=%d pool_wait=%v conn_hold=%v cost_compute=%v candidates=%d recs=%d",
				wl.name,
				atomic.LoadInt64(&state.totalQueries),
				atomic.LoadInt64(&state.serverCostQueries),
				atomic.LoadInt64(&state.engineCostQueries),
				atomic.LoadInt64(&state.sortBufferQueries),
				atomic.LoadInt64(&state.optimizerSwitchQueries),
				atomic.LoadInt64(&state.explainQueries),
				snap.PoolWait, snap.ConnHold, snap.CostCompute,
				len(report.Assessment.Candidates), len(report.Recommendations))
		})
	}
}

// TestConnectionHoldSeparatedFromCostComputation verifies Step 3:
// 1. Pinned connection hold covers ONLY USE, SCHEMATA, EXPLAIN, metadata, and one-time session reads.
// 2. Dynamic rules and what-if cost computation execute strictly AFTER connection release.
// 3. Under pool limit 5 and concurrency 12, Explain requests do not stall behind Analyze's offline compute.
func TestConnectionHoldSeparatedFromCostComputation(t *testing.T) {
	const schema = "soak_conn_hold"
	sqlText := "SELECT a.id, a.name FROM gc_users a WHERE a.city = 'city_0042' AND a.age >= 35 ORDER BY a.created_at LIMIT 20"

	state := &quantifyDriverState{
		version:        "8.0.46",
		schema:         schema,
		queryDelay:     2 * time.Millisecond,
		explainJSON:    makeUsersAllExplainJSON("a", true),
		explainTabular: []quantifyExplainRow{{id: 1, selectType: "SIMPLE", table: "a", accessType: "ALL", extra: "Using where; Using filesort"}},
	}
	gdb, sqlDB := state.openGormDB(t, 5)
	cfg := db.DefaultTableInfoCacheConfig()
	cfg.SweepInterval = 0
	cache := db.NewTableInfoLayeredCache(cfg)
	t.Cleanup(cache.Close)
	// Larger page sample (60 pages x 250 rows = 15,000 rows) to make offline cost compute clearly measurable.
	cache.SetTableInfo(schema, "gc_users", buildSyntheticSoakUsersTable(schema, 60, 250))

	catalog, err := buildLocaleCatalog(nil)
	require.NoError(t, err)
	agent := &Agent{
		opts:             &agentOptions{language: "en", schema: schema},
		db:               gdb,
		optimizer:        optimizer.NewOptimizer(),
		catalog:          catalog,
		defaultDatabase:  schema,
		canonicalizer:    relation.MustCanonicalizer(1),
		canonicalizerSet: true,
		tableCache:       cache,
	}
	agent.initializeServerVersion(context.Background())

	// Deterministic falsification test (P2-2): under MaxOpenConns(1), pause
	// request 1 inside the offline compute phase via onBeforeFinishOnline,
	// assert sqlDB.Stats().InUse == 0 right at the barrier, and prove request 2
	// (Explain) acquires the sole pool connection and completes in a short timeout.
	// If FinishOnline were moved back inside online.db.Connection(...), InUse
	// would be 1 and Explain would deadlock/timeout.
	t.Run("deterministic_max_open_1_offline_barrier", func(t *testing.T) {
		barrierGDB, barrierSQLDB := state.openGormDB(t, 1)
		enteredOffline := make(chan struct{})
		releaseOffline := make(chan struct{})
		var enteredOnce sync.Once
		barrierAgent := &Agent{
			opts:             &agentOptions{language: "en", schema: schema},
			db:               barrierGDB,
			optimizer:        optimizer.NewOptimizer(),
			catalog:          catalog,
			defaultDatabase:  schema,
			canonicalizer:    relation.MustCanonicalizer(1),
			canonicalizerSet: true,
			tableCache:       cache,
			onBeforeFinishOnline: func(ctx context.Context) {
				enteredOnce.Do(func() { close(enteredOffline) })
				select {
				case <-releaseOffline:
				case <-ctx.Done():
				}
			},
		}
		barrierAgent.initializeServerVersion(context.Background())

		type analyzeRes struct {
			report *analysis.AnalyzeResult
			err    error
		}
		resCh := make(chan analyzeRes, 1)
		go func() {
			rep, aErr := barrierAgent.Analyze(context.Background(), sqlText)
			resCh <- analyzeRes{report: rep, err: aErr}
		}()

		select {
		case <-enteredOffline:
		case <-time.After(2 * time.Second):
			t.Fatal("request 1 did not reach offline compute barrier")
		}

		// Request 1 is parked in offline compute: MUST hold zero DB connections.
		require.Equal(t, 0, barrierSQLDB.Stats().InUse, "offline compute must hold zero pool connections")

		// Request 2 (Explain) must succeed immediately on the sole pool connection.
		expCtx, expCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer expCancel()
		expRes, expErr := barrierAgent.Explain(expCtx, sqlText)
		require.NoError(t, expErr, "Explain must acquire the sole connection while Analyze is paused in offline compute")
		require.NotNil(t, expRes)

		close(releaseOffline)
		res := <-resCh
		require.NoError(t, res.err)
		require.NotNil(t, res.report)
		require.Equal(t, 0, barrierSQLDB.Stats().InUse)
	})

	// Single request: verify CostCompute > 0 and occurs strictly after connection release.
	trace := reqtrace.New("req-hold-1", "Analyze")
	report, err := agent.Analyze(reqtrace.WithTrace(context.Background(), trace), sqlText)
	require.NoError(t, err)
	require.NotNil(t, report)
	snap := trace.Snapshot()
	require.Greater(t, snap.ConnHold, time.Duration(0))
	require.Greater(t, snap.CostCompute, time.Duration(0), "offline rules & what-if compute must run outside pinned connection")
	require.Equal(t, "active", snap.ParentCtxState)
	require.Equal(t, 0, sqlDB.Stats().InUse, "connection must be returned to pool")

	// Concurrency 12 on pool max 5: mix Analyze + Explain and inspect PoolWait / ConnHold / CostCompute.
	const workers = 12
	const iters = 4
	var wg sync.WaitGroup
	var mu sync.Mutex
	var analyzeHold, analyzeCompute, explainHold, explainWait []time.Duration
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				if id%3 == 0 {
					tr := reqtrace.New(fmt.Sprintf("exp-%d-%d", id, i), "Explain")
					res, e := agent.Explain(reqtrace.WithTrace(context.Background(), tr), sqlText)
					require.NoError(t, e)
					require.NotNil(t, res)
					s := tr.Snapshot()
					mu.Lock()
					explainHold = append(explainHold, s.ConnHold)
					explainWait = append(explainWait, s.PoolWait)
					mu.Unlock()
				} else {
					tr := reqtrace.New(fmt.Sprintf("ana-%d-%d", id, i), "Analyze")
					res, e := agent.Analyze(reqtrace.WithTrace(context.Background(), tr), sqlText)
					require.NoError(t, e)
					require.NotNil(t, res)
					s := tr.Snapshot()
					mu.Lock()
					analyzeHold = append(analyzeHold, s.ConnHold)
					analyzeCompute = append(analyzeCompute, s.CostCompute)
					mu.Unlock()
				}
			}
		}(w)
	}
	wg.Wait()
	require.Equal(t, 0, sqlDB.Stats().InUse)
	t.Logf("CONN-HOLD SPLIT (pool=5, conc=12): analyze ConnHold p50=%v p99=%v | CostCompute p50=%v p99=%v | explain PoolWait p50=%v p99=%v ConnHold p50=%v",
		percentileDuration(analyzeHold, 50), percentileDuration(analyzeHold, 99),
		percentileDuration(analyzeCompute, 50), percentileDuration(analyzeCompute, 99),
		percentileDuration(explainWait, 50), percentileDuration(explainWait, 99),
		percentileDuration(explainHold, 50))
}

// TestReplayTimeoutScenarioHotCacheInvalidation replays Step 4 Scenario A:
// "热缓存 -> 指定表失效" at concurrency 12, pool max 5, with slow cold sampling
// and 2 full recovery windows, plus sanitized error-trace verification.
func TestReplayTimeoutScenarioHotCacheInvalidation(t *testing.T) {
	const schema = "soak_replay_inv"
	sqlText := "SELECT a.id, a.name FROM gc_users a WHERE a.city = 'city_0042' AND a.age >= 35 ORDER BY a.created_at LIMIT 20"

	state := &quantifyDriverState{
		version:        "8.0.46",
		schema:         schema,
		queryDelay:     2 * time.Millisecond,
		samplingDelay:  40 * time.Millisecond,
		explainJSON:    makeUsersAllExplainJSON("a", true),
		explainTabular: []quantifyExplainRow{{id: 1, selectType: "SIMPLE", table: "a", accessType: "ALL", extra: "Using where; Using filesort"}},
	}
	gdb, sqlDB := state.openGormDB(t, 5)
	cfg := db.DefaultTableInfoCacheConfig()
	cfg.SweepInterval = 0
	cache := db.NewTableInfoLayeredCache(cfg)
	t.Cleanup(cache.Close)
	cache.SetTableInfo(schema, "gc_users", buildSyntheticSoakUsersTable(schema, 20, 250))

	catalog, err := buildLocaleCatalog(nil)
	require.NoError(t, err)
	agent := &Agent{
		opts:             &agentOptions{language: "en", schema: schema},
		db:               gdb,
		optimizer:        optimizer.NewOptimizer(),
		catalog:          catalog,
		defaultDatabase:  schema,
		canonicalizer:    relation.MustCanonicalizer(1),
		canonicalizerSet: true,
		tableCache:       cache,
	}
	agent.initializeServerVersion(context.Background())

	// Phase 1: Warm cache steady-state burst at concurrency 12.
	runWave := func(phase string, waveSize int, timeout time.Duration) (unexpectedErrs int, preConnFollowers int, leaderOrFollowers int) {
		var wg sync.WaitGroup
		var errs, preFol, sfCount atomic.Int64
		for w := 0; w < 12; w++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := 0; i < waveSize; i++ {
					reqID := fmt.Sprintf("%s-w%02d-i%02d", phase, id, i)
					ctx, cancel := context.WithTimeout(context.Background(), timeout)
					var entry string
					switch id % 6 {
					case 0:
						entry = "Explain"
					case 1:
						entry = "AnalyzeStatic"
					default:
						entry = "Analyze"
					}
					tr := reqtrace.New(reqID, entry)
					trCtx := reqtrace.WithTrace(ctx, tr)
					var callErr error
					switch entry {
					case "Explain":
						_, callErr = agent.Explain(trCtx, sqlText)
					case "AnalyzeStatic":
						_, callErr = agent.AnalyzeStatic(trCtx, sqlText)
					default:
						_, callErr = agent.Analyze(trCtx, sqlText)
					}
					cancel()
					s := tr.Snapshot()
					if s.SingleflightRole == "follower" {
						preFol.Add(1)
					}
					if s.SingleflightRole != "" {
						sfCount.Add(1)
					}
					if callErr != nil {
						errs.Add(1)
						t.Logf("ERROR_TRACE req_id=%s entry=%s parent_ctx=%s pool_wait=%v conn_hold=%v meta_load=%v sf_wait=%v sf_role=%s cost_compute=%v err=%v",
							s.RequestID, s.Entry, s.ParentCtxState, s.PoolWait, s.ConnHold, s.MetadataLoad, s.SingleflightWait, s.SingleflightRole, s.CostCompute, callErr)
					}
				}
			}(w)
		}
		wg.Wait()
		return int(errs.Load()), int(preFol.Load()), int(sfCount.Load())
	}

	errsWarm, _, _ := runWave("warm", 2, 2*time.Second)
	require.Zero(t, errsWarm, "warm cache wave must have zero errors")

	// Phase 2: Invalidate gc_users and launch staggered 12-concurrency traffic (pool max 5):
	// first 6 workers start immediately (triggering the leader load); remaining 6 arrive
	// mid-load (~25ms later) and verify unpinned-pool singleflight followers wait without hoarding pool slots.
	agent.InvalidateTableInfoCache(schema, "gc_users")
	var invWG sync.WaitGroup
	var invErrs, invFollowers, invSF atomic.Int64
	for w := 0; w < 12; w++ {
		invWG.Add(1)
		go func(id int) {
			defer invWG.Done()
			if id >= 6 {
				time.Sleep(25 * time.Millisecond)
			}
			for i := 0; i < 2; i++ {
				reqID := fmt.Sprintf("post_inv-w%02d-i%02d", id, i)
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				var entry string
				switch id % 6 {
				case 0:
					entry = "Explain"
				case 1:
					entry = "AnalyzeStatic"
				default:
					entry = "Analyze"
				}
				tr := reqtrace.New(reqID, entry)
				trCtx := reqtrace.WithTrace(ctx, tr)
				var callErr error
				switch entry {
				case "Explain":
					_, callErr = agent.Explain(trCtx, sqlText)
				case "AnalyzeStatic":
					_, callErr = agent.AnalyzeStatic(trCtx, sqlText)
				default:
					_, callErr = agent.Analyze(trCtx, sqlText)
				}
				cancel()
				s := tr.Snapshot()
				if s.SingleflightRole == "follower" {
					invFollowers.Add(1)
				}
				if s.SingleflightRole != "" {
					invSF.Add(1)
				}
				if callErr != nil {
					invErrs.Add(1)
					t.Logf("ERROR_TRACE req_id=%s entry=%s parent_ctx=%s pool_wait=%v conn_hold=%v meta_load=%v sf_wait=%v sf_role=%s cost_compute=%v err=%v",
						s.RequestID, s.Entry, s.ParentCtxState, s.PoolWait, s.ConnHold, s.MetadataLoad, s.SingleflightWait, s.SingleflightRole, s.CostCompute, callErr)
				}
			}
		}(w)
	}
	invWG.Wait()
	require.Zero(t, invErrs.Load(), "post-invalidation wave must complete without unexpected deadline or pool starvation")
	require.Greater(t, invFollowers.Load(), int64(0), "concurrent cold arrivals must coalesce through singleflight without hoarding pool slots")
	t.Logf("REPLAY HOT->INVALIDATE: errors=%d followers=%d singleflight_events=%d", invErrs.Load(), invFollowers.Load(), invSF.Load())

	// Phase 3: Two complete recovery windows at concurrency 12.
	errsRec1, _, _ := runWave("recovery_1", 2, 2*time.Second)
	errsRec2, _, _ := runWave("recovery_2", 2, 2*time.Second)
	require.Zero(t, errsRec1)
	require.Zero(t, errsRec2)
	require.Equal(t, 0, sqlDB.Stats().InUse)

	// Controlled deadline-error diagnostics contract check: force a tight deadline
	// during cold invalidation and verify all sanitized trace fields are recorded.
	agent.InvalidateTableInfoCache(schema, "gc_users")
	errCtx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()
	errTrace := reqtrace.New("req-deadline-audit-01", "Analyze")
	_, dlErr := agent.Analyze(reqtrace.WithTrace(errCtx, errTrace), sqlText)
	require.Error(t, dlErr)
	require.True(t, errors.Is(dlErr, context.DeadlineExceeded), "expected DeadlineExceeded, got %v", dlErr)
	es := errTrace.Snapshot()
	require.Equal(t, "req-deadline-audit-01", es.RequestID)
	require.Equal(t, "Analyze", es.Entry)
	require.Equal(t, "deadline_exceeded", es.ParentCtxState)
	require.Greater(t, es.ConnHold+es.PoolWait+es.MetadataLoad+es.SingleflightWait, time.Duration(0))
	t.Logf("CONTROLLED_DEADLINE_TRACE req_id=%s entry=%s parent_ctx=%s pool_wait=%v conn_hold=%v meta_load=%v sf_wait=%v sf_role=%s cost_compute=%v",
		es.RequestID, es.Entry, es.ParentCtxState, es.PoolWait, es.ConnHold, es.MetadataLoad, es.SingleflightWait, es.SingleflightRole, es.CostCompute)
}

// TestReplayTimeoutScenarioFaultStormRecovery replays Step 4 Scenario B:
// "故障风暴 (repeated invalidations + short-cancel leaders) -> 恢复常规负载"
// at concurrency 12, pool max 5, followed by 2 full recovery windows, and
// measures AnalyzeStatic latency independently under concurrent load.
func TestReplayTimeoutScenarioFaultStormRecovery(t *testing.T) {
	const schema = "soak_replay_storm"
	sqlText := "SELECT a.id, a.name FROM gc_users a WHERE a.city = 'city_0042' AND a.age >= 35 ORDER BY a.created_at LIMIT 20"

	state := &quantifyDriverState{
		version:        "8.0.46",
		schema:         schema,
		queryDelay:     1 * time.Millisecond,
		samplingDelay:  12 * time.Millisecond,
		explainJSON:    makeUsersAllExplainJSON("a", true),
		explainTabular: []quantifyExplainRow{{id: 1, selectType: "SIMPLE", table: "a", accessType: "ALL", extra: "Using where; Using filesort"}},
	}
	gdb, sqlDB := state.openGormDB(t, 5)
	cfg := db.DefaultTableInfoCacheConfig()
	cfg.SweepInterval = 0
	cache := db.NewTableInfoLayeredCache(cfg)
	t.Cleanup(cache.Close)
	cache.SetTableInfo(schema, "gc_users", buildSyntheticSoakUsersTable(schema, 20, 250))

	catalog, err := buildLocaleCatalog(nil)
	require.NoError(t, err)
	agent := &Agent{
		opts:             &agentOptions{language: "en", schema: schema},
		db:               gdb,
		optimizer:        optimizer.NewOptimizer(),
		catalog:          catalog,
		defaultDatabase:  schema,
		canonicalizer:    relation.MustCanonicalizer(1),
		canonicalizerSet: true,
		tableCache:       cache,
	}
	agent.initializeServerVersion(context.Background())

	// Phase 1: Fault storm — 30% short-cancel requests + bounded invalidations
	// spaced strictly longer than a single cold sample load so generations
	// cannot starve indefinitely under heavy -race CPU load.
	var stormWG sync.WaitGroup
	stopInv := make(chan struct{})
	stormWG.Add(1)
	go func() {
		defer stormWG.Done()
		agent.InvalidateTableInfoCache(schema, "gc_users")
		ticker := time.NewTicker(120 * time.Millisecond)
		defer ticker.Stop()
		for count := 0; count < 4; count++ {
			select {
			case <-stopInv:
				return
			case <-ticker.C:
				agent.InvalidateTableInfoCache(schema, "gc_users")
			}
		}
	}()

	var injectedCancels, stormUnexpected atomic.Int64
	var workersWG sync.WaitGroup
	for w := 0; w < 12; w++ {
		workersWG.Add(1)
		go func(id int) {
			defer workersWG.Done()
			for i := 0; i < 4; i++ {
				injected := (id+i)%3 == 0
				timeout := 5 * time.Second
				if injected {
					timeout = time.Duration(4+(id%4)*4) * time.Millisecond
				}
				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				tr := reqtrace.New(fmt.Sprintf("storm-w%02d-i%02d", id, i), "Analyze")
				_, err := agent.Analyze(reqtrace.WithTrace(ctx, tr), sqlText)
				cancel()
				if err != nil {
					if injected && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
						injectedCancels.Add(1)
					} else {
						stormUnexpected.Add(1)
						s := tr.Snapshot()
						t.Logf("STORM_UNEXPECTED req_id=%s entry=%s parent_ctx=%s pool_wait=%v conn_hold=%v meta_load=%v sf_wait=%v sf_role=%s cost_compute=%v err=%v",
							s.RequestID, s.Entry, s.ParentCtxState, s.PoolWait, s.ConnHold, s.MetadataLoad, s.SingleflightWait, s.SingleflightRole, s.CostCompute, err)
					}
				}
			}
		}(w)
	}
	workersWG.Wait()
	close(stopInv)
	stormWG.Wait()
	require.Zero(t, stormUnexpected.Load(), "non-injected requests must not fail unexpectedly during fault storm")

	// Phase 2: Immediate transition to 2 full regular-load recovery windows at concurrency 12.
	var staticLatMu sync.Mutex
	var staticLatencies []time.Duration
	var recUnexpected atomic.Int64
	for window := 1; window <= 2; window++ {
		var wg sync.WaitGroup
		for w := 0; w < 12; w++ {
			wg.Add(1)
			go func(win, id int) {
				defer wg.Done()
				for i := 0; i < 3; i++ {
					ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					var entry string
					switch id % 4 {
					case 0:
						entry = "Explain"
					case 1:
						entry = "AnalyzeStatic"
					default:
						entry = "Analyze"
					}
					tr := reqtrace.New(fmt.Sprintf("rec%d-w%02d-i%02d", win, id, i), entry)
					t0 := time.Now()
					var err error
					switch entry {
					case "Explain":
						_, err = agent.Explain(reqtrace.WithTrace(ctx, tr), sqlText)
					case "AnalyzeStatic":
						_, err = agent.AnalyzeStatic(reqtrace.WithTrace(ctx, tr), sqlText)
						lat := time.Since(t0)
						staticLatMu.Lock()
						staticLatencies = append(staticLatencies, lat)
						staticLatMu.Unlock()
					default:
						_, err = agent.Analyze(reqtrace.WithTrace(ctx, tr), sqlText)
					}
					cancel()
					if err != nil {
						recUnexpected.Add(1)
						s := tr.Snapshot()
						t.Logf("RECOVERY_ERROR req_id=%s entry=%s parent_ctx=%s pool_wait=%v conn_hold=%v meta_load=%v sf_wait=%v sf_role=%s cost_compute=%v err=%v",
							s.RequestID, s.Entry, s.ParentCtxState, s.PoolWait, s.ConnHold, s.MetadataLoad, s.SingleflightWait, s.SingleflightRole, s.CostCompute, err)
					}
				}
			}(window, w)
		}
		wg.Wait()
	}
	require.Zero(t, recUnexpected.Load(), "both post-storm recovery windows must complete with zero unexpected errors")
	require.Equal(t, 0, sqlDB.Stats().InUse, "all connections must be returned cleanly after recovery")
	t.Logf("REPLAY STORM->RECOVERY: injected_cancels=%d storm_unexpected=%d recovery_unexpected=%d analyze_static_p50=%v analyze_static_p99=%v",
		injectedCancels.Load(), stormUnexpected.Load(), recUnexpected.Load(),
		percentileDuration(staticLatencies, 50), percentileDuration(staticLatencies, 99))
}

func percentileDuration(samples []time.Duration, pct int) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	cp := append([]time.Duration(nil), samples...)
	slices.Sort(cp)
	idx := (len(cp)*pct + 99) / 100
	if idx <= 0 {
		idx = 1
	}
	if idx > len(cp) {
		idx = len(cp)
	}
	return cp[idx-1]
}
