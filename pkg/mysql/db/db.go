package db

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func ShowCreateSchema(ctx context.Context, db *gorm.DB, schema string) (string, error) {
	if schema == "" {
		return "", fmt.Errorf("invalid schema name: %s", schema)
	}

	type showCreateDB struct {
		DB     string
		Create string
	}

	quotedSchema, err := relation.QuoteIdentifier(schema)
	if err != nil {
		return "", fmt.Errorf("quote schema name: %w", err)
	}
	query := "SHOW CREATE DATABASE " + quotedSchema

	var row showCreateDB
	res, err := db.WithContext(ctx).Raw(query).Rows()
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

func ShowCreateTableSQL(ctx context.Context, db *gorm.DB, schema, table string) (string, error) {
	type showCreateTable struct {
		Table  string
		Create string
	}

	quotedTable, err := relation.QuoteIdentifier(table)
	if err != nil {
		return "", fmt.Errorf("quote table name: %w", err)
	}
	var query string
	if schema == "" {
		query = "SHOW CREATE TABLE " + quotedTable
	} else {
		quotedName, quoteErr := relation.QuoteQualified(schema, table)
		if quoteErr != nil {
			return "", fmt.Errorf("quote qualified table name: %w", quoteErr)
		}
		query = "SHOW CREATE TABLE " + quotedName
	}

	var row showCreateTable
	res, err := db.WithContext(ctx).Raw(query).Rows()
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

func validSystemVariableName(name string) bool {
	if name == "" {
		return false
	}
	for _, char := range name {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') ||
			(char >= '0' && char <= '9') || char == '_' {
			continue
		}
		return false
	}
	return true
}

func GetSystemVariable(ctx context.Context, db *gorm.DB, varName string) (string, error) {
	if !validSystemVariableName(varName) {
		return "", fmt.Errorf("invalid variable name: %q", varName)
	}

	results, err := db.WithContext(ctx).Raw(fmt.Sprintf(`SHOW GLOBAL VARIABLES LIKE '%s'`, varName)).Rows()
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

// GetLowerCaseTableNamesMode reads and strictly validates the server's frozen
// lower_case_table_names identity mode.
func GetLowerCaseTableNamesMode(ctx context.Context, db *gorm.DB) (relation.CaseMode, error) {
	if db == nil {
		return relation.CaseSensitive, fmt.Errorf("read lower_case_table_names: nil database handle")
	}
	value, err := GetSystemVariable(ctx, db, sysVarLowerCaseTableNames)
	if err != nil {
		return relation.CaseSensitive, fmt.Errorf("read lower_case_table_names: %w", err)
	}
	switch strings.TrimSpace(value) {
	case "0":
		return relation.CaseSensitive, nil
	case "1":
		return relation.CaseLower, nil
	case "2":
		return relation.CaseInsensitive, nil
	default:
		return relation.CaseSensitive, fmt.Errorf("read lower_case_table_names: unexpected value %q", value)
	}
}

// GetRelationCanonicalizer reads lower_case_table_names and returns the
// canonicalizer that must be shared by an Agent and all of its request caches.
func GetRelationCanonicalizer(ctx context.Context, db *gorm.DB) (relation.Canonicalizer, error) {
	mode, err := GetLowerCaseTableNamesMode(ctx, db)
	if err != nil {
		return relation.Canonicalizer{}, err
	}
	return relation.NewCanonicalizer(int(mode))
}

func GetMySQLVersion(ctx context.Context, db *gorm.DB) *util.MySQLVersion {
	// Driver errors may contain connection identities; neither logger may echo them.
	rows, err := db.WithContext(ctx).Session(&gorm.Session{Logger: logger.Discard}).Raw("SELECT VERSION()").Rows()
	if err != nil {
		slog.Error("get mysql version failed")
		return &util.MySQLVersion{}
	}
	defer rows.Close()

	var versionString string
	if rows.Next() {
		err = rows.Scan(&versionString)
		if err != nil {
			slog.Error("get mysql version failed, scan result")
			return &util.MySQLVersion{}
		}
	}
	version := util.ParseVersion(versionString)
	return &version
}
