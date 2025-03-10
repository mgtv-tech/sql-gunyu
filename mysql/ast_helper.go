package mysql

import "github.com/pingcap/tidb/pkg/parser/ast"

func getSelectStmtTableSources(ctx *RuleHandlerCtx, node *ast.SelectStmt) *tableSourceDefInfos {
	tables := &tableSourceDefInfos{}
	results := []ast.ResultSetNode{node.From.TableRefs.Left, node.From.TableRefs.Right}
	for len(results) > 0 {
		table := results[0]
		results = results[1:]
		switch tt := table.(type) {
		case *ast.TableSource:
			tableSource, err := ctx.ctx.GetSchemaTableSourceInfo(tt)
			if err != nil {
				continue
			}
			if tableSource != nil {
				tables.AddTable(tableSource)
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
