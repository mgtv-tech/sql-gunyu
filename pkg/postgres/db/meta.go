package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"

	sqlmeta "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/meta"
	"gorm.io/gorm"
)

// ErrNotFound is returned when requested PostgreSQL metadata cannot be found.
var ErrNotFound = errors.New("postgresql metadata not found")

type SchemaMeta = sqlmeta.SchemaMeta
type TableMeta = sqlmeta.TableMeta
type ColumnMeta = sqlmeta.ColumnMeta
type IndexMeta = sqlmeta.IndexMeta
type IndexColumn = sqlmeta.IndexColumn
type ColumnStats = sqlmeta.ColumnStats
type TableStats = sqlmeta.TableStats
type TableInfo = sqlmeta.TableInfo
type ColumnInfo = sqlmeta.ColumnInfo
type IndexInfo = sqlmeta.IndexInfo

// GetSchemaMeta reads PostgreSQL schema metadata from pg_namespace.
func GetSchemaMeta(ctx context.Context, conn *gorm.DB, schema string) (*SchemaMeta, error) {
	if err := requireDB(conn); err != nil {
		return nil, err
	}
	schema = normalizeSchema(schema)

	type schemaRow struct {
		Name string `gorm:"column:name"`
	}

	var row schemaRow
	query := `
		SELECT n.nspname AS name
		FROM pg_namespace n
		WHERE n.nspname = ?
	`
	if err := conn.WithContext(ctx).Raw(query, schema).Scan(&row).Error; err != nil {
		return nil, err
	}
	if row.Name == "" {
		return nil, fmt.Errorf("%w: schema %s", ErrNotFound, schema)
	}
	return &SchemaMeta{Name: row.Name}, nil
}

// GetTableMeta reads table, column, and index metadata from PostgreSQL catalogs.
func GetTableMeta(ctx context.Context, conn *gorm.DB, schema, table string) (*TableMeta, error) {
	if err := requireDB(conn); err != nil {
		return nil, err
	}
	schema = normalizeSchema(schema)
	table = strings.TrimSpace(table)
	if table == "" {
		return nil, errors.New("empty postgresql table name")
	}

	type tableRow struct {
		Schema        string  `gorm:"column:schema_name"`
		Name          string  `gorm:"column:table_name"`
		Kind          string  `gorm:"column:table_kind"`
		EstimatedRows float64 `gorm:"column:estimated_rows"`
		Pages         int64   `gorm:"column:pages"`
	}

	var row tableRow
	query := `
		SELECT
			n.nspname AS schema_name,
			c.relname AS table_name,
			c.relkind::text AS table_kind,
			c.reltuples::float8 AS estimated_rows,
			c.relpages::bigint AS pages
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = ?
			AND c.relname = ?
			AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
	`
	if err := conn.WithContext(ctx).Raw(query, schema, table).Scan(&row).Error; err != nil {
		return nil, err
	}
	if row.Name == "" {
		return nil, fmt.Errorf("%w: table %s.%s", ErrNotFound, schema, table)
	}

	columns, err := GetTableColumnMeta(ctx, conn, schema, table)
	if err != nil {
		return nil, fmt.Errorf("get postgresql table columns %s.%s: %w", schema, table, err)
	}

	indexes, err := GetIndexMeta(ctx, conn, schema, table)
	if err != nil {
		return nil, fmt.Errorf("get postgresql table indexes %s.%s: %w", schema, table, err)
	}

	meta := &TableMeta{
		Schema:  row.Schema,
		Name:    row.Name,
		Kind:    row.Kind,
		Rows:    roundEstimatedRows(row.EstimatedRows),
		Pages:   row.Pages,
		Columns: columns,
		Indexes: indexes,
	}
	meta.Normalize()
	return meta, nil
}

// GetTableColumnMeta reads table columns, data types, nullability, and basic
// primary/unique flags from PostgreSQL catalogs.
func GetTableColumnMeta(ctx context.Context, conn *gorm.DB, schema, table string) ([]*ColumnMeta, error) {
	if err := requireDB(conn); err != nil {
		return nil, err
	}
	schema = normalizeSchema(schema)
	table = strings.TrimSpace(table)
	if table == "" {
		return nil, errors.New("empty postgresql table name")
	}

	type columnRow struct {
		Schema          string `gorm:"column:schema_name"`
		Table           string `gorm:"column:table_name"`
		Name            string `gorm:"column:column_name"`
		OrdinalPosition int    `gorm:"column:ordinal_position"`
		DataType        string `gorm:"column:data_type"`
		Nullable        bool   `gorm:"column:nullable"`
		PrimaryKey      bool   `gorm:"column:primary_key"`
		Unique          bool   `gorm:"column:unique_key"`
		Default         string `gorm:"column:column_default"`
		Identity        bool   `gorm:"column:identity_column"`
		Collation       string `gorm:"column:collation_name"`
	}

	var rows []columnRow
	query := `
		WITH primary_key_columns AS (
			SELECT i.indrelid, keys.attnum
			FROM pg_index i
			JOIN LATERAL unnest(i.indkey) WITH ORDINALITY AS keys(attnum, ordinality) ON true
			WHERE i.indisprimary
				AND keys.ordinality <= i.indnkeyatts
		),
		single_column_unique_indexes AS (
			SELECT i.indrelid, keys.attnum
			FROM pg_index i
			JOIN LATERAL unnest(i.indkey) WITH ORDINALITY AS keys(attnum, ordinality) ON true
			WHERE i.indisunique
				AND NOT i.indisprimary
				AND i.indnkeyatts = 1
				AND keys.ordinality = 1
		)
		SELECT
			n.nspname AS schema_name,
			c.relname AS table_name,
			a.attname AS column_name,
			a.attnum::int AS ordinal_position,
			format_type(a.atttypid, a.atttypmod) AS data_type,
			NOT a.attnotnull AS nullable,
			COALESCE(pk.attnum IS NOT NULL, false) AS primary_key,
			COALESCE(uq.attnum IS NOT NULL, false) AS unique_key,
			COALESCE(pg_get_expr(ad.adbin, ad.adrelid), '') AS column_default,
			a.attidentity <> '' AS identity_column,
			COALESCE(coll.collname, '') AS collation_name
		FROM pg_attribute a
		JOIN pg_class c ON c.oid = a.attrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_type t ON t.oid = a.atttypid
		LEFT JOIN pg_collation coll ON coll.oid = a.attcollation AND a.attcollation <> t.typcollation
		LEFT JOIN pg_attrdef ad ON ad.adrelid = a.attrelid AND ad.adnum = a.attnum
		LEFT JOIN primary_key_columns pk ON pk.indrelid = a.attrelid AND pk.attnum = a.attnum
		LEFT JOIN single_column_unique_indexes uq ON uq.indrelid = a.attrelid AND uq.attnum = a.attnum
		WHERE n.nspname = ?
			AND c.relname = ?
			AND a.attnum > 0
			AND NOT a.attisdropped
		ORDER BY a.attnum
	`
	if err := conn.WithContext(ctx).Raw(query, schema, table).Scan(&rows).Error; err != nil {
		return nil, err
	}

	columns := make([]*ColumnMeta, 0, len(rows))
	for _, row := range rows {
		columns = append(columns, &ColumnMeta{
			Schema:          row.Schema,
			Table:           row.Table,
			Name:            row.Name,
			OrdinalPosition: row.OrdinalPosition,
			DataType:        row.DataType,
			Nullable:        row.Nullable,
			PrimaryKey:      row.PrimaryKey,
			Unique:          row.Unique,
			Default:         row.Default,
			Identity:        row.Identity,
			Collation:       row.Collation,
		})
	}
	return columns, nil
}

// GetIndexMeta reads PostgreSQL index metadata, including ordinary columns,
// expression indexes, partial predicates, and operator classes.
func GetIndexMeta(ctx context.Context, conn *gorm.DB, schema, table string) ([]*IndexMeta, error) {
	if err := requireDB(conn); err != nil {
		return nil, err
	}
	schema = normalizeSchema(schema)
	table = strings.TrimSpace(table)
	if table == "" {
		return nil, errors.New("empty postgresql table name")
	}

	type indexRow struct {
		Schema          string `gorm:"column:schema_name"`
		Table           string `gorm:"column:table_name"`
		IndexName       string `gorm:"column:index_name"`
		IndexType       string `gorm:"column:index_type"`
		Unique          bool   `gorm:"column:is_unique"`
		Primary         bool   `gorm:"column:is_primary"`
		OrdinalPosition int    `gorm:"column:ordinal_position"`
		ColumnName      string `gorm:"column:column_name"`
		OpClass         string `gorm:"column:op_class"`
		Predicate       string `gorm:"column:predicate"`
		Expression      string `gorm:"column:expression"`
	}

	var rows []indexRow
	query := `
		SELECT
			n.nspname AS schema_name,
			table_cls.relname AS table_name,
			index_cls.relname AS index_name,
			am.amname AS index_type,
			idx.indisunique AS is_unique,
			idx.indisprimary AS is_primary,
			key_cols.ordinality::int AS ordinal_position,
			COALESCE(att.attname, '') AS column_name,
			COALESCE(opc.opcname, '') AS op_class,
			COALESCE(pg_get_expr(idx.indpred, idx.indrelid), '') AS predicate,
			COALESCE(pg_get_expr(idx.indexprs, idx.indrelid), '') AS expression
		FROM pg_index idx
		JOIN pg_class table_cls ON table_cls.oid = idx.indrelid
		JOIN pg_namespace n ON n.oid = table_cls.relnamespace
		JOIN pg_class index_cls ON index_cls.oid = idx.indexrelid
		JOIN pg_am am ON am.oid = index_cls.relam
		JOIN LATERAL unnest(idx.indkey) WITH ORDINALITY AS key_cols(attnum, ordinality) ON true
		LEFT JOIN LATERAL unnest(idx.indclass) WITH ORDINALITY AS op_classes(opclass_oid, ordinality)
			ON op_classes.ordinality = key_cols.ordinality
		LEFT JOIN pg_opclass opc ON opc.oid = op_classes.opclass_oid
		LEFT JOIN pg_attribute att ON att.attrelid = table_cls.oid AND att.attnum = key_cols.attnum
		WHERE n.nspname = ?
			AND table_cls.relname = ?
			AND key_cols.ordinality <= idx.indnkeyatts
			AND COALESCE(att.attisdropped, false) = false
		ORDER BY index_cls.relname, key_cols.ordinality
	`
	if err := conn.WithContext(ctx).Raw(query, schema, table).Scan(&rows).Error; err != nil {
		return nil, err
	}

	indexesByName := make(map[string]*IndexMeta)
	order := make([]string, 0)
	for _, row := range rows {
		key := strings.ToLower(row.IndexName)
		idx := indexesByName[key]
		if idx == nil {
			idx = &IndexMeta{
				Schema:     row.Schema,
				Table:      row.Table,
				Name:       row.IndexName,
				Unique:     row.Unique,
				Primary:    row.Primary,
				IndexType:  strings.ToLower(row.IndexType),
				Predicate:  row.Predicate,
				Expression: row.Expression,
			}
			indexesByName[key] = idx
			order = append(order, key)
		}
		idx.Columns = append(idx.Columns, IndexColumn{
			Name:       row.ColumnName,
			Position:   row.OrdinalPosition,
			Expression: row.Expression,
			OpClass:    row.OpClass,
		})
	}

	indexes := make([]*IndexMeta, 0, len(order))
	for _, key := range order {
		indexes = append(indexes, indexesByName[key])
	}
	return indexes, nil
}

// CollectTableInfoBase collects PostgreSQL table metadata without pg_stats.
func CollectTableInfoBase(ctx context.Context, conn *gorm.DB, schema, table string) (*TableInfo, error) {
	meta, err := GetTableMeta(ctx, conn, schema, table)
	if err != nil {
		return nil, err
	}
	return sqlmeta.NewTableInfo(meta, nil), nil
}

// CollectTableInfoWithStats collects PostgreSQL table metadata and pg_stats.
func CollectTableInfoWithStats(ctx context.Context, conn *gorm.DB, schema, table string) (*TableInfo, error) {
	meta, err := GetTableMeta(ctx, conn, schema, table)
	if err != nil {
		return nil, err
	}
	stats, err := GetTableStats(ctx, conn, meta.Schema, meta.Name, meta.Rows)
	if err != nil {
		return nil, err
	}
	return sqlmeta.NewTableInfo(meta, stats), nil
}

// GetTableStats reads basic column statistics from pg_stats.
func GetTableStats(ctx context.Context, conn *gorm.DB, schema, table string, rows int64) (*TableStats, error) {
	if err := requireDB(conn); err != nil {
		return nil, err
	}
	schema = normalizeSchema(schema)
	table = strings.TrimSpace(table)
	if table == "" {
		return nil, errors.New("empty postgresql table name")
	}

	type tableStatRow struct {
		LastAnalyze          sql.NullTime `gorm:"column:last_analyze"`
		LastAutoAnalyze      sql.NullTime `gorm:"column:last_auto_analyze"`
		ModifiedSinceAnalyze int64        `gorm:"column:n_mod_since_analyze"`
	}
	var tableStat tableStatRow
	tableStatQuery := `
		SELECT
			s.last_analyze,
			s.last_autoanalyze AS last_auto_analyze,
			s.n_mod_since_analyze::bigint AS n_mod_since_analyze
		FROM pg_stat_all_tables s
		JOIN pg_class c ON c.oid = s.relid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = ?
			AND c.relname = ?
	`
	if err := conn.WithContext(ctx).Raw(tableStatQuery, schema, table).Scan(&tableStat).Error; err != nil {
		return nil, err
	}

	type statRow struct {
		Schema       string  `gorm:"column:schema_name"`
		Table        string  `gorm:"column:table_name"`
		Name         string  `gorm:"column:column_name"`
		NullFraction float64 `gorm:"column:null_fraction"`
		AvgWidth     int64   `gorm:"column:avg_width"`
		NDistinct    float64 `gorm:"column:n_distinct"`
	}

	var rowsOut []statRow
	query := `
		SELECT
			s.schemaname AS schema_name,
			s.tablename AS table_name,
			s.attname AS column_name,
			s.null_frac::float8 AS null_fraction,
			s.avg_width::bigint AS avg_width,
			s.n_distinct::float8 AS n_distinct
		FROM pg_stats s
		WHERE s.schemaname = ?
			AND s.tablename = ?
		ORDER BY s.attname
	`
	if err := conn.WithContext(ctx).Raw(query, schema, table).Scan(&rowsOut).Error; err != nil {
		return nil, err
	}

	stats := &TableStats{
		Schema:               schema,
		Table:                table,
		Rows:                 rows,
		ModifiedSinceAnalyze: tableStat.ModifiedSinceAnalyze,
		ColumnStats:          make(map[string]*ColumnStats, len(rowsOut)),
	}
	if tableStat.LastAnalyze.Valid {
		stats.LastAnalyze = tableStat.LastAnalyze.Time
	}
	if tableStat.LastAutoAnalyze.Valid {
		stats.LastAutoAnalyze = tableStat.LastAutoAnalyze.Time
	}
	for _, row := range rowsOut {
		stats.ColumnStats[strings.ToLower(row.Name)] = &ColumnStats{
			Schema:       row.Schema,
			Table:        row.Table,
			Name:         row.Name,
			NullFraction: row.NullFraction,
			AvgWidth:     row.AvgWidth,
			NDistinct:    row.NDistinct,
		}
	}
	return stats, nil
}

func requireDB(conn *gorm.DB) error {
	if conn == nil {
		return errors.New("nil postgresql gorm db")
	}
	return nil
}

func normalizeSchema(schema string) string {
	schema = strings.TrimSpace(schema)
	if schema == "" {
		return "public"
	}
	return schema
}

func roundEstimatedRows(rows float64) int64 {
	if rows <= 0 {
		return 0
	}
	return int64(math.Round(rows))
}
