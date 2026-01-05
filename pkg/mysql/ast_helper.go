package mysql

import (
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"github.com/pingcap/tidb/pkg/parser/ast"
)

func getTableName(ctx *db.DBContext, table string) string {
	if ctx.LowerCaseTableName() {
		return strings.ToLower(table)
	}
	return table
}

func getSchemaName(ctx *db.DBContext, table *ast.TableName) string {
	if table.Schema.String() != "" {
		return table.Schema.String()
	}
	return ctx.Schema
}

func GetSchemaTableDefInfo(ctx *db.DBContext, table *ast.TableSource) (*tableSourceDefInfo, error) {
	meta, err := GetSchemaTableMeta(ctx, table)
	if err != nil {
		return nil, err
	}
	return &tableSourceDefInfo{
		Meta:    meta,
		AsNameO: table.AsName.O,
		AsNameL: getTableName(ctx, table.AsName.O),
	}, nil
}

func GetSchemaTableMeta(ctx *db.DBContext, table *ast.TableSource) (*db.TableMeta, error) {
	if table == nil || table.Source == nil {
		return nil, nil
	}

	// @TODO: only support TableName
	tn, ok := table.Source.(*ast.TableName)
	if !ok {
		return nil, nil
	}

	schemaName := tn.Schema.O
	if schemaName == "" {
		schemaName = ctx.Schema
	}
	tableName := tn.Name.O

	return ctx.GetTableMeta(schemaName, tableName)
}

func getSelectStmtTableSources(ctx *RuleHandlerCtx, node *ast.SelectStmt) *tableSourceDefInfos {
	tables := &tableSourceDefInfos{}
	results := []ast.ResultSetNode{node.From.TableRefs.Left, node.From.TableRefs.Right}
	for len(results) > 0 {
		table := results[0]
		results = results[1:]
		switch tt := table.(type) {
		case *ast.TableSource:
			tableMeta, err := GetSchemaTableMeta(ctx.dbCtx, tt)
			if err != nil {
				continue
			}
			if tableMeta != nil {
				tables.AddTable(tableMeta)
			}
		case *ast.Join:
			if tt.Left != nil {
				results = append(results, tt.Left)
			}
			if tt.Right != nil {
				results = append(results, tt.Right)
			}
		}
	}
	return tables
}
