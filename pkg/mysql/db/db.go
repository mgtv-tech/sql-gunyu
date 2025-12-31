package db

import (
	"context"
	"fmt"
	"log/slog"

	"git.imgo.tv/ft/sql-gunyu/pkg/util"
	"gorm.io/gorm"
)

func ShowCreateSchema(ctx context.Context, db *gorm.DB, schema string) (string, error) {
	if schema == "" {
		return "", fmt.Errorf("invalid schema name: %s", schema)
	}

	type showCreateDB struct {
		DB     string
		Create string
	}

	query := fmt.Sprintf("SHOW CREATE DATABASE `%s`", schema)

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

	var query string
	if schema == "" {
		query = fmt.Sprintf("SHOW CREATE TABLE `%s`", table)
	} else {
		query = fmt.Sprintf("SHOW CREATE TABLE `%s`.`%s`", schema, table)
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

func GetSystemVariable(ctx context.Context, db *gorm.DB, varName string) (string, error) {
	if varName == "" {
		return "", fmt.Errorf("invalid variable name: %s", varName)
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

func GetMySQLVersion(ctx context.Context, db *gorm.DB) *util.MySQLVersion {
	rows, err := db.WithContext(ctx).Raw("SELECT VERSION()").Rows()
	if err != nil {
		slog.Error("get mysql version failed", "err", err)
		return nil
	}
	defer rows.Close()

	var versionString string
	if rows.Next() {
		err = rows.Scan(&versionString)
		if err != nil {
			slog.Error("get mysql version failed, scan result", "err", err)
			return &util.MySQLVersion{}
		}
	}
	version := util.ParseVersion(versionString)
	return &version
}
