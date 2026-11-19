package mysqlfixture

import (
	"context"
	"fmt"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/tests/mysql/testkit"
	"github.com/DATA-DOG/go-sqlmock"
)

const schemaQuery = "SELECT CATALOG_NAME, SCHEMA_NAME, DEFAULT_CHARACTER_SET_NAME, DEFAULT_COLLATION_NAME, SQL_PATH FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?"
const tableQuery = "SELECT TABLE_CATALOG, TABLE_SCHEMA, TABLE_NAME, TABLE_TYPE, ENGINE, VERSION, ROW_FORMAT, TABLE_ROWS, AVG_ROW_LENGTH, DATA_LENGTH, MAX_DATA_LENGTH, INDEX_LENGTH, DATA_FREE, AUTO_INCREMENT, CREATE_TIME, UPDATE_TIME, CHECK_TIME, TABLE_COLLATION, CHECKSUM, CREATE_OPTIONS, TABLE_COMMENT FROM information_schema.tables WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?"
const partitionQuery = `SELECT PARTITION_NAME, PARTITION_METHOD, PARTITION_EXPRESSION,
 PARTITION_DESCRIPTION, PARTITION_ORDINAL_POSITION,
 SUBPARTITION_NAME, SUBPARTITION_METHOD, SUBPARTITION_EXPRESSION, SUBPARTITION_ORDINAL_POSITION, TABLE_ROWS,
 DATA_LENGTH, INDEX_LENGTH FROM information_schema.PARTITIONS
 WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? ORDER BY PARTITION_ORDINAL_POSITION`
const columnQuery = "SELECT TABLE_CATALOG, TABLE_SCHEMA, TABLE_NAME, COLUMN_NAME, ORDINAL_POSITION, COLUMN_DEFAULT, IS_NULLABLE = 'YES' as is_nullable, DATA_TYPE, CHARACTER_MAXIMUM_LENGTH, CHARACTER_OCTET_LENGTH, NUMERIC_PRECISION, NUMERIC_SCALE, DATETIME_PRECISION, CHARACTER_SET_NAME, COLLATION_NAME, COLUMN_TYPE, COLUMN_KEY, EXTRA, PRIVILEGES, COLUMN_COMMENT, GENERATION_EXPRESSION FROM information_schema.columns WHERE table_schema = ? AND table_name = ? ORDER BY ORDINAL_POSITION"
const indexQuery = `SELECT INDEX_NAME, COLUMN_NAME, NON_UNIQUE = 0 as is_unique,
 INDEX_NAME = 'PRIMARY' as is_primary, SEQ_IN_INDEX, CARDINALITY, SUB_PART IS NULL AS full_width
 FROM INFORMATION_SCHEMA.STATISTICS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
 ORDER BY INDEX_NAME, SEQ_IN_INDEX`
const metricsQuery = `SELECT AVG_ROW_LENGTH, DATA_LENGTH, TABLE_ROWS FROM INFORMATION_SCHEMA.TABLES WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?`
const serverCostQuery = "SELECT cost_name, cost_value, default_value FROM mysql.server_cost"
const engineCostQuery = "SELECT engine_name, cost_name, cost_value, default_value FROM mysql.engine_cost WHERE engine_name IN ('default', 'InnoDB') ORDER BY engine_name DESC"

// ExpectEvidence declares bounded read-only operations, never arbitrary SQL matching.
func ExpectEvidence(r *IO, s testkit.Scenario, d testkit.Dataset, agent bool) {
	m := r.Mock
	m.MatchExpectationsInOrder(false)
	if agent {
		m.ExpectQuery("SELECT VERSION()").WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow(s.Input.Version)).RowsWillBeClosed()
		if s.Input.Execution == "preflight" || s.Input.Execution == "session_only" {
			return
		}
		use := m.ExpectExec("USE `" + s.Input.Database + "`")
		switch s.Input.Fault {
		case "use_permission":
			use.WillReturnError(PermissionDenied)
			return
		case "use_canceled":
			use.WillReturnError(context.Canceled)
			return
		case "use_deadline":
			use.WillReturnError(context.DeadlineExceeded)
			return
		default:
			use.WillReturnResult(sqlmock.NewResult(0, 0))
		}
		m.ExpectQuery("EXPLAIN " + s.Input.SQL).WillReturnRows(sqlmock.NewRows([]string{"id", "select_type", "table", "type", "Extra"}).AddRow(1, "SIMPLE", "users", "ALL", "")).RowsWillBeClosed()
		expectSchema(m, s.Input.Database)
		if s.Input.Execution == "session_only" {
			m.ExpectQuery("SELECT VERSION()").WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow(s.Input.Version)).RowsWillBeClosed()
			return
		}
	} else {
		// Agent requests reuse the version observed during initialization.
		m.ExpectQuery("SELECT VERSION()").WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow(s.Input.Version)).RowsWillBeClosed()
	}
	schemas := map[string]bool{}
	for _, table := range d.Catalog.Tables {
		if !schemas[table.Database] {
			expectSchema(m, table.Database)
			schemas[table.Database] = true
		}
		estimate := *d.Statistics.Tables[table.Database+"."+table.Name].RowEstimate
		if s.Input.Fault == "metadata_permission" {
			// Binding, fallback collection, and candidate checks retry this boundary.
			for i := 0; i < 6; i++ {
				m.ExpectQuery(tableQuery).WithArgs(table.Database, table.Name).WillReturnError(PermissionDenied)
			}
			continue
		}
		// Wildcard binding collects base metadata. Two richer requests each try
		// upgrading it and then retry collection before retaining the base evidence.
		expectMetadata(m, table, estimate, true)
		if s.Input.Execution == "base_only" || s.Input.Execution == "base_native" {
			continue
		}
		stats := d.Statistics.Tables[table.Database+"."+table.Name]
		if stats.Distribution == "sampled" {
			expectSampledStatistics(m, table, stats)
			continue
		}
		for i := 0; i < 2; i++ {
			// Sampling treats a zero row estimate as an empty table and returns
			// before reading index bounds. A positive estimate reaches that query.
			if estimate > 0 {
				m.ExpectQuery("SELECT MIN(`id`) as min_val, MAX(`id`) as max_val FROM `" + table.Database + "`.`" + table.Name + "`").WillReturnError(PermissionDenied)
			}
			expectMetadata(m, table, estimate, false)
			expectUnavailableStatistics(m, table)
		}
	}
	if !agent && (s.Input.Execution == "no_explain" || s.Input.Execution == "base_only") {
		return
	}
	query := m.ExpectQuery("EXPLAIN FORMAT=JSON " + s.Input.SQL)
	switch s.Input.Fault {
	case "explain_permission":
		query.WillReturnError(PermissionDenied)
	case "explain_canceled":
		query.WillReturnError(context.Canceled)
	case "explain_deadline":
		query.WillReturnError(context.DeadlineExceeded)
	case "explain_malformed":
		query.WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow("{")).RowsWillBeClosed()
	default:
		query.WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow(string(s.Input.Explain))).RowsWillBeClosed()
	}
	// Candidate evaluation reads both cost catalogs twice. Empty results keep
	// the built-in defaults. Scenarios that stop earlier must not declare them.
	if s.Input.Fault == "" && hasTag(s, "candidate") {
		reads := 2
		for _, stats := range d.Statistics.Tables {
			if stats.Distribution == "sampled" {
				// Sampled inputs reach per-index estimation and merge scoring.
				reads = 5
				break
			}
		}
		expectCostConstants(m, reads)
	}
}

func hasTag(s testkit.Scenario, tag string) bool {
	for _, item := range s.Tags {
		if item == tag {
			return true
		}
	}
	return false
}

func expectCostConstants(m sqlmock.Sqlmock, reads int) {
	for i := 0; i < reads; i++ {
		m.ExpectQuery(serverCostQuery).WillReturnRows(sqlmock.NewRows([]string{"cost_name", "cost_value", "default_value"})).RowsWillBeClosed()
		m.ExpectQuery(engineCostQuery).WillReturnRows(sqlmock.NewRows([]string{"engine_name", "cost_name", "cost_value", "default_value"})).RowsWillBeClosed()
	}
}

func expectSchema(m sqlmock.Sqlmock, database string) {
	m.ExpectQuery(schemaQuery).WithArgs(database).WillReturnRows(sqlmock.NewRows([]string{"catalog_name", "schema_name", "default_character_set_name", "default_collation_name", "sql_path"}).AddRow("def", database, "utf8mb4", "utf8mb4_bin", nil)).RowsWillBeClosed()
}

func expectMetadata(m sqlmock.Sqlmock, t testkit.Table, estimate int64, definition bool) {
	m.ExpectQuery(tableQuery).WithArgs(t.Database, t.Name).WillReturnRows(sqlmock.NewRows([]string{"table_catalog", "table_schema", "table_name", "table_type", "engine", "table_rows", "table_collation"}).AddRow("def", t.Database, t.Name, "BASE TABLE", "InnoDB", estimate, "utf8mb4_bin")).RowsWillBeClosed()
	m.ExpectQuery(partitionQuery).WithArgs(t.Database, t.Name).WillReturnRows(sqlmock.NewRows([]string{"partition_name"})).RowsWillBeClosed()
	columns := sqlmock.NewRows([]string{"table_schema", "table_name", "column_name", "ordinal_position", "is_nullable", "data_type", "column_type", "column_key", "character_set_name", "collation_name"})
	for i, c := range t.Columns {
		key := ""
		for _, idx := range t.Indexes {
			for _, name := range idx.Columns {
				if name == c.Name && idx.Name == "PRIMARY" {
					key = "PRI"
				}
			}
		}
		dataType := strings.Split(c.Type, "(")[0]
		charset, collation := "", ""
		if dataType == "varchar" {
			charset, collation = "utf8mb4", "utf8mb4_bin"
		}
		columns.AddRow(t.Database, t.Name, c.Name, i+1, *c.Nullable, dataType, c.Type, key, charset, collation)
	}
	m.ExpectQuery(columnQuery).WithArgs(t.Database, t.Name).WillReturnRows(columns).RowsWillBeClosed()
	m.ExpectQuery("SHOW GLOBAL VARIABLES LIKE 'innodb_stats_persistent'").WillReturnRows(sqlmock.NewRows([]string{"Variable_name", "Value"}).AddRow("innodb_stats_persistent", "OFF")).RowsWillBeClosed()
	indexes := sqlmock.NewRows([]string{"index_name", "column_name", "is_unique", "is_primary", "seq_in_index", "cardinality", "full_width"})
	for _, idx := range t.Indexes {
		for i, name := range idx.Columns {
			indexes.AddRow(idx.Name, name, *idx.Unique, idx.Name == "PRIMARY", i+1, nil, true)
		}
	}
	m.ExpectQuery(indexQuery).WithArgs(t.Database, t.Name).WillReturnRows(indexes).RowsWillBeClosed()
	if definition {
		var parts []string
		for _, c := range t.Columns {
			nullable := " NOT NULL"
			if *c.Nullable {
				nullable = " NULL"
			}
			parts = append(parts, fmt.Sprintf("`%s` %s%s", c.Name, c.Type, nullable))
		}
		for _, idx := range t.Indexes {
			cols := "`" + strings.Join(idx.Columns, "`,`") + "`"
			kind := "KEY `" + idx.Name + "`"
			if *idx.Unique {
				kind = "UNIQUE " + kind
			}
			if idx.Name == "PRIMARY" {
				kind = "PRIMARY KEY"
			}
			parts = append(parts, kind+" ("+cols+")")
		}
		ddl := "CREATE TABLE `" + t.Name + "` (" + strings.Join(parts, ", ") + ") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin"
		m.ExpectQuery("SHOW CREATE TABLE `" + t.Database + "`.`" + t.Name + "`").WillReturnRows(sqlmock.NewRows([]string{"Table", "Create Table"}).AddRow(t.Name, ddl)).RowsWillBeClosed()
	}
}

func expectUnavailableStatistics(m sqlmock.Sqlmock, t testkit.Table) {
	m.ExpectQuery("SELECT @@innodb_page_size").WillReturnRows(sqlmock.NewRows([]string{"@@innodb_page_size"}).AddRow(16384)).RowsWillBeClosed()
	m.ExpectQuery("SELECT @@innodb_fill_factor").WillReturnRows(sqlmock.NewRows([]string{"@@innodb_fill_factor"}).AddRow(94)).RowsWillBeClosed()
	m.ExpectQuery(metricsQuery).WithArgs(t.Database, t.Name).WillReturnError(PermissionDenied)
}
