package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/go-sql-driver/mysql"
)

type mysqlConnector struct {
	db   *sql.DB
	conn *sql.Conn
}

func (mc *mysqlConnector) Close() {
	mc.conn.Close()
	mc.db.Close()
}

func newMysqlFacade(ctx context.Context, dsn string) (*mysqlConnector, error) {
	db, err := newDB(ctx, dsn)
	if err != nil {
		return nil, err
	}
	conn, err := newDBConn(ctx, db)
	if err != nil {
		db.Close()
		return nil, err
	}
	facade := &mysqlConnector{
		db:   db,
		conn: conn,
	}
	return facade, nil
}

type schemaRo struct {
	Catalog   string
	Name      string
	Character string
	Collation string
	SQLPath   sql.NullString
	Comment   string
}

func (mc *mysqlConnector) QueryContext(ctx context.Context, sql string, args ...interface{}) (*sql.Rows, error) {
	return mc.conn.QueryContext(ctx, sql, args...)
}

func (mc *mysqlConnector) GetSchema(ctx context.Context, schema string) (*schemaRo, error) {
	query := "SELECT CATALOG_NAME, SCHEMA_NAME, DEFAULT_CHARACTER_SET_NAME, DEFAULT_COLLATION_NAME, SQL_PATH, SCHEMA_COMMENT FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?"
	rows, err := mc.conn.QueryContext(ctx, query, schema)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	if rows.Next() {
		schemaRo := &schemaRo{}
		err = rows.Scan(&schemaRo.Catalog, &schemaRo.Name, &schemaRo.Character, &schemaRo.Collation, &schemaRo.SQLPath, &schemaRo.Comment)
		if err != nil {
			return nil, err
		}
		return schemaRo, nil
	}
	return nil, nil
}

type tableRo struct {
	TableCatalog   string         `db:"TABLE_CATALOG"`
	TableSchema    string         `db:"TABLE_SCHEMA"`
	TableName      string         `db:"TABLE_NAME"`
	mysqlTableType string         `db:"TABLE_TYPE"`
	Engine         sql.NullString `db:"ENGINE"`
	Version        sql.NullInt64  `db:"VERSION"`
	tableRowFormat sql.NullString `db:"ROW_FORMAT"`
	TableRows      sql.NullInt64  `db:"TABLE_ROWS"`
	AvgRowLength   sql.NullInt64  `db:"AVG_ROW_LENGTH"`
	DataLength     sql.NullInt64  `db:"DATA_LENGTH"`
	MaxDataLength  sql.NullInt64  `db:"MAX_DATA_LENGTH"`
	IndexLength    sql.NullInt64  `db:"INDEX_LENGTH"`
	DataFree       sql.NullInt64  `db:"DATA_FREE"`
	AutoIncrement  sql.NullInt64  `db:"AUTO_INCREMENT"`
	CreateTime     sql.NullTime   `db:"CREATE_TIME"`
	UpdateTime     sql.NullTime   `db:"UPDATE_TIME"`
	CheckTime      sql.NullTime   `db:"CHECK_TIME"`
	TableCollation sql.NullString `db:"TABLE_COLLATION"`
	Checksum       sql.NullInt64  `db:"CHECKSUM"`
	CreateOptions  sql.NullString `db:"CREATE_OPTIONS"`
	TableComment   string         `db:"TABLE_COMMENT"`
	MaxIndexLength sql.NullInt64  `db:"MAX_INDEX_LENGTH"`
	Temporary      sql.NullString `db:"TEMPORARY"`
}

type tableColumnRo struct {
	TableCatalog           string         `db:"TABLE_CATALOG"`
	TableSchema            string         `db:"TABLE_SCHEMA"`
	TableName              string         `db:"TABLE_NAME"`
	ColumnName             string         `db:"COLUMN_NAME"`
	OrdinalPosition        uint64         `db:"ORDINAL_POSITION"`
	ColumnDefault          sql.NullString `db:"COLUMN_DEFAULT"`
	IsNullable             string         `db:"IS_NULLABLE"`
	DataType               string         `db:"DATA_TYPE"`
	CharacterMaximumLength sql.NullInt64  `db:"CHARACTER_MAXIMUM_LENGTH"`
	CharacterOctetLength   sql.NullInt64  `db:"CHARACTER_OCTET_LENGTH"`
	NumericPrecision       sql.NullInt64  `db:"NUMERIC_PRECISION"`
	NumericScale           sql.NullInt64  `db:"NUMERIC_SCALE"`
	DatetimePrecision      sql.NullInt64  `db:"DATETIME_PRECISION"`
	CharacterSetName       sql.NullString `db:"CHARACTER_SET_NAME"`
	CollationName          sql.NullString `db:"COLLATION_NAME"`
	ColumnType             string         `db:"COLUMN_TYPE"`
	ColumnKey              string         `db:"COLUMN_KEY"`
	Extra                  string         `db:"EXTRA"`
	Privileges             string         `db:"PRIVILEGES"`
	ColumnComment          string         `db:"COLUMN_COMMENT"`
	IsGenerated            string         `db:"IS_GENERATED"`
	GenerationExpression   sql.NullString `db:"GENERATION_EXPRESSION"`
}

func (mc *mysqlConnector) GetTables(ctx context.Context, schema string) ([]*tableRo, error) {
	tbls := []*tableRo{}
	query := "SELECT TABLE_CATALOG, TABLE_SCHEMA, TABLE_NAME, TABLE_TYPE, ENGINE, VERSION, ROW_FORMAT, TABLE_ROWS, AVG_ROW_LENGTH, DATA_LENGTH, MAX_DATA_LENGTH, INDEX_LENGTH, DATA_FREE, AUTO_INCREMENT, CREATE_TIME, UPDATE_TIME, CHECK_TIME, TABLE_COLLATION, CHECKSUM, CREATE_OPTIONS, TABLE_COMMENT, MAX_INDEX_LENGTH, TEMPORARY FROM information_schema.tables WHERE table_schema = ? AND TABLE_TYPE IN ('BASE TABLE','SYSTEM VIEW')"

	rows, err := mc.conn.QueryContext(ctx, query, schema)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		res := tableRo{}
		err = rows.Scan(&res.TableCatalog, &res.TableSchema, &res.TableName, &res.mysqlTableType, &res.Engine, &res.Version, &res.tableRowFormat, &res.TableRows, &res.AvgRowLength, &res.DataLength, &res.MaxDataLength, &res.IndexLength, &res.DataFree, &res.AutoIncrement, &res.CreateTime, &res.UpdateTime, &res.CheckTime, &res.TableCollation, &res.Checksum, &res.CreateOptions, &res.TableComment, &res.MaxIndexLength, &res.Temporary)
		if err != nil {
			return nil, err
		}
		tbls = append(tbls, &res)
	}
	return tbls, nil
}

func (mc *mysqlConnector) GetTable(ctx context.Context, schema, table string) (*tableRo, error) {
	query := "SELECT TABLE_CATALOG, TABLE_SCHEMA, TABLE_NAME, TABLE_TYPE, ENGINE, VERSION, ROW_FORMAT, TABLE_ROWS, AVG_ROW_LENGTH, DATA_LENGTH, MAX_DATA_LENGTH, INDEX_LENGTH, DATA_FREE, AUTO_INCREMENT, CREATE_TIME, UPDATE_TIME, CHECK_TIME, TABLE_COLLATION, CHECKSUM, CREATE_OPTIONS, TABLE_COMMENT, MAX_INDEX_LENGTH, TEMPORARY FROM information_schema.tables WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? AND TABLE_TYPE IN ('BASE TABLE','SYSTEM VIEW')"

	rows, err := mc.conn.QueryContext(ctx, query, schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	//
	if rows.Next() {
		res := tableRo{}
		err = rows.Scan(&res.TableCatalog, &res.TableSchema, &res.TableName, &res.mysqlTableType, &res.Engine, &res.Version, &res.tableRowFormat, &res.TableRows, &res.AvgRowLength, &res.DataLength, &res.MaxDataLength, &res.IndexLength, &res.DataFree, &res.AutoIncrement, &res.CreateTime, &res.UpdateTime, &res.CheckTime, &res.TableCollation, &res.Checksum, &res.CreateOptions, &res.TableComment, &res.MaxIndexLength, &res.Temporary)
		if err != nil {
			return nil, err
		}
		return &res, nil
	}
	return nil, nil
}

func (mc *mysqlConnector) GetTableColumn(ctx context.Context, schema, table string) ([]*tableColumnRo, error) {
	tbls := []*tableColumnRo{}

	query := "SELECT TABLE_CATALOG, TABLE_SCHEMA, TABLE_NAME, COLUMN_NAME, ORDINAL_POSITION, COLUMN_DEFAULT, IS_NULLABLE, DATA_TYPE, CHARACTER_MAXIMUM_LENGTH, CHARACTER_OCTET_LENGTH, NUMERIC_PRECISION, NUMERIC_SCALE, DATETIME_PRECISION, CHARACTER_SET_NAME, COLLATION_NAME, COLUMN_TYPE, COLUMN_KEY, EXTRA, PRIVILEGES, COLUMN_COMMENT, IS_GENERATED, GENERATION_EXPRESSION FROM information_schema.columns WHERE table_schema = ? AND table_name = ?"
	rows, err := mc.conn.QueryContext(ctx, query, schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	//
	for rows.Next() {
		res := tableColumnRo{}
		err = rows.Scan(&res.TableCatalog, &res.TableSchema, &res.TableName, &res.ColumnName, &res.OrdinalPosition, &res.ColumnDefault, &res.IsNullable, &res.DataType, &res.CharacterMaximumLength, &res.CharacterOctetLength, &res.NumericPrecision, &res.NumericScale, &res.DatetimePrecision, &res.CharacterSetName, &res.CollationName, &res.ColumnType, &res.ColumnKey, &res.Extra, &res.Privileges, &res.ColumnComment, &res.IsGenerated, &res.GenerationExpression)
		if err != nil {
			return nil, err
		}
		tbls = append(tbls, &res)
	}
	return tbls, nil
}

func newDB(ctx context.Context, dsn string) (*sql.DB, error) {
	var db *sql.DB
	var err error

	config, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, err
	}

	driver, err := mysql.NewConnector(config)
	if err != nil {
		return nil, err
	}
	db = sql.OpenDB(driver)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxIdleTime(2 * time.Minute)
	db.SetConnMaxLifetime(time.Hour)

	return db, nil
}

func newDBConn(ctx context.Context, db *sql.DB) (*sql.Conn, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}

	return conn, nil
}

func (mc *mysqlConnector) ShowCreateSchema(ctx context.Context, schema string) (string, error) {
	if schema == "" {
		return "", fmt.Errorf("invalid schema name: %s", schema)
	}

	type showCreateDB struct {
		DB     string
		Create string
	}

	query := fmt.Sprintf("SHOW CREATE DATABASE `%s`", schema)

	var row showCreateDB
	res, err := mc.conn.QueryContext(ctx, query)
	if err != nil {
		return "", err
	}
	defer res.Close()
	if res.Next() {
		if res.Scan(&row.DB, &row.Create) == nil {
			return row.Create, nil
		}
	}
	return "", nil
}

func (mc *mysqlConnector) ShowCreateTableSQL(ctx context.Context, schema, table string) (string, error) {
	type showCreateTable struct {
		Table  string
		Create string
	}

	var query string
	if schema == "" {
		query = fmt.Sprintf("SHOW CREATE TABLE `%s`", table)
	} else {
		query = fmt.Sprintf("SHOW CREATE TABLE `%s`.`%s`", schema, table)
	}

	var row showCreateTable
	res, err := mc.conn.QueryContext(ctx, query)
	if err != nil {
		return "", err
	}
	defer res.Close()
	if res.Next() {
		if res.Scan(&row.Table, &row.Create) == nil {
			return row.Create, nil
		}
	}
	return "", nil
}

func (mc *mysqlConnector) GetSystemVariable(ctx context.Context, varName string) (string, error) {
	if varName == "" {
		return "", fmt.Errorf("invalid variable name: %s", varName)
	}

	results, err := mc.conn.QueryContext(ctx, fmt.Sprintf(`SHOW GLOBAL VARIABLES LIKE '%s'`, varName))
	if err != nil {
		return "", err
	}
	defer results.Close()
	var name, val string
	if results.Next() {
		if err := results.Scan(&name, &val); err != nil {
			return "", err
		}
	}
	return val, nil
}
