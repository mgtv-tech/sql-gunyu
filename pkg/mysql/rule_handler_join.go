package mysql

import (
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/helper"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
	"github.com/pingcap/tidb/pkg/parser/ast"
)

func sqlJoinMaxTableHandler(ctx *RuleHandlerCtx) {
	maxJoinTableRule := ctx.getAuditRuleByID(SQLRuleJoinMaxTableID)
	if maxJoinTableRule == nil {
		return
	}

	maxJoinTableCount := maxJoinTableRule.GetParam(sqlRuleJoinMaxTableCountParam).Value.(int)
	count := 0
	switch node := ctx.node.(type) {
	case *ast.InsertStmt:
		where := node.WhereExpr()
		if where != nil {
			count = helper.GetJoinTableCount(where)
		}
		if node.Select != nil {
			count += helper.GetJoinTableCount(node.Select)
		}
	case *ast.SelectStmt:
		count = helper.GetJoinTableCount(node)
	case *ast.UpdateStmt:
		where := node.WhereExpr()
		if where != nil {
			count = helper.GetJoinTableCount(where)
		}
		if node.TableRefs != nil {
			count += helper.GetJoinTableCount(node.TableRefs)
		}
	case *ast.DeleteStmt:
		where := node.WhereExpr()
		if where != nil {
			count = helper.GetJoinTableCount(where)
		}
		if node.TableRefs != nil {
			count += helper.GetJoinTableCount(node.TableRefs)
		}
	}
	if count > maxJoinTableCount {
		params := map[string]interface{}{
			"JoinTableCount":    count,
			"MaxJoinTableCount": maxJoinTableCount,
		}
		ctx.AddResults(&SQLAuditRuleResult{
			Rule:   maxJoinTableRule,
			Pos:    ctx.node.OriginTextPosition(),
			Msg:    locale.Localize(ctx.GetLanguage(), locale.SQLRuleJoinMaxTableMessage, params),
			Params: params,
		})
	}
}

func sqlJoinTableAliasHandler(ctx *RuleHandlerCtx) {
	joinWhereColNoAliasRule := ctx.getAuditRuleByID(SQLRuleJoinWhereColNoAliasID)
	joinFieldNoAliasRule := ctx.getAuditRuleByID(SQLRuleJoinFieldNoAliasID)
	joinFieldHasWildcardRule := ctx.getAuditRuleByID(SQLRuleJoinFieldHasWildcardID)
	joinNoJoinConditionRule := ctx.getAuditRuleByID(SQLRuleJoinNoJoinConditionID)
	if joinWhereColNoAliasRule == nil && joinFieldNoAliasRule == nil &&
		joinFieldHasWildcardRule == nil && joinNoJoinConditionRule == nil {
		return
	}

	joinWhereColNoAliasRuleCheck := true
	joinFieldNoAliasRuleCheck := true
	joinFieldHasWildcardRuleCheck := true
	joinNoJoinConditionRuleCheck := true

	visitor := &helper.JoinVisitor{
		CheckFunc: func(node *ast.SelectStmt) bool {
			if joinWhereColNoAliasRuleCheck && joinWhereColNoAliasRule != nil && node.From.TableRefs.On != nil {
				columnVisitor := &helper.ColumnVisitor{
					CheckFunc: func(node *ast.ColumnName) bool {
						if node.Table.String() == "" {
							ctx.AddResults(&SQLAuditRuleResult{
								Rule: joinWhereColNoAliasRule,
								Pos:  ctx.node.OriginTextPosition(),
								Msg:  locale.Localize(ctx.GetLanguage(), joinWhereColNoAliasRule.Message, nil),
							})
							joinWhereColNoAliasRuleCheck = false
							return true
						}
						return false
					},
				}
				node.From.TableRefs.On.Accept(columnVisitor)
			}

			if len(node.Fields.Fields) > 0 {
				if joinFieldNoAliasRuleCheck && joinFieldNoAliasRule != nil {
					for _, field := range node.Fields.Fields {
						if field.Expr != nil {
							col, ok := field.Expr.(*ast.ColumnNameExpr)
							if ok {
								if col.Name.Table.String() == "" {
									ctx.AddResults(&SQLAuditRuleResult{
										Rule: joinFieldNoAliasRule,
										Pos:  ctx.node.OriginTextPosition(),
										Msg:  locale.Localize(ctx.GetLanguage(), joinFieldNoAliasRule.Message, nil),
									})
									joinFieldNoAliasRuleCheck = false
									break
								}
							}
						}
					}
				}
				if joinFieldHasWildcardRuleCheck && joinFieldHasWildcardRule != nil {
					for _, field := range node.Fields.Fields {
						if field.WildCard != nil {
							ctx.AddResults(&SQLAuditRuleResult{
								Rule: joinFieldHasWildcardRule,
								Pos:  ctx.node.OriginTextPosition(),
								Msg:  locale.Localize(ctx.GetLanguage(), joinFieldHasWildcardRule.Message, nil),
							})
							joinFieldHasWildcardRuleCheck = false
						}
					}
				}
			}

			if joinNoJoinConditionRuleCheck && joinNoJoinConditionRule != nil && node.From.TableRefs.On == nil {
				ctx.AddResults(&SQLAuditRuleResult{
					Rule: joinNoJoinConditionRule,
					Pos:  ctx.node.OriginTextPosition(),
					Msg:  locale.Localize(ctx.GetLanguage(), joinNoJoinConditionRule.Message, nil),
				})
				joinNoJoinConditionRuleCheck = false
			}

			return false
		},
	}
	ctx.node.Accept(visitor)
}

func sqlJoinOnNotIndexHandler(ctx *RuleHandlerCtx) {
	rule := ctx.getAuditRuleByID(SQLRuleJoinCheckOnID)
	onNotIndexRule := ctx.getAuditRuleByID(SQLRuleJoinOnNotIndexID)
	opColRule := ctx.getAuditRuleByID(SQLRuleJoinOnNotIndexOpColID)
	onColTypeRule := ctx.getAuditRuleByID(SQLRuleJoinOnColTypeID)
	onColCharsetRule := ctx.getAuditRuleByID(SQLRuleJoinOnColCharsetID)
	if rule == nil && onNotIndexRule == nil && opColRule == nil && onColTypeRule == nil && onColCharsetRule == nil {
		return
	}

	visitor := &helper.JoinVisitor{
		CheckFunc: func(node *ast.SelectStmt) bool {
			if node.From.TableRefs.On != nil {
				tables := getSelectStmtTableSources(ctx, node)

				if opColRule != nil {
					colOpVisitor := &helper.ColumnOpVisitor{}
					node.From.TableRefs.On.Accept(colOpVisitor)
					if len(colOpVisitor.Cols) > 0 {
						ctx.AddResults(&SQLAuditRuleResult{
							Rule: opColRule,
							Pos:  colOpVisitor.Cols[0].OriginTextPosition(),
							Msg:  locale.Localize(ctx.GetLanguage(), opColRule.Message, nil),
						})
					}
				}

				if onNotIndexRule != nil {
					colVisitor := &helper.ColumnVisitor{}
					node.From.TableRefs.On.Accept(colVisitor)
					for _, col := range colVisitor.Columns {
						table := tables.GetTableByCol(col)
						if table != nil {
							index := table.Table.GetIndexCol(col.Name.O)
							if len(index) == 0 {
								ctx.AddResults(&SQLAuditRuleResult{
									Rule: onNotIndexRule,
									Pos:  col.OriginTextPosition(),
									Msg: locale.Localize(ctx.GetLanguage(), onNotIndexRule.Message, map[string]interface{}{
										"Table":  table.Table.TableNameO,
										"Column": col.Name.O}),
								})
							}
						}
					}
					// using
					if len(node.From.TableRefs.Using) > 0 {
						for _, using := range node.From.TableRefs.Using {
							tables := tables.FindTablesHaveCol(using)
							for _, table := range tables {
								index := table.Table.GetIndexCol(using.Name.O)
								if len(index) == 0 {
									ctx.AddResults(&SQLAuditRuleResult{
										Rule: onNotIndexRule,
										Pos:  using.OriginTextPosition(),
										Msg: locale.Localize(ctx.GetLanguage(), onNotIndexRule.Message, map[string]interface{}{
											"Table":  table.Table.TableNameO,
											"Column": using.Name.O}),
									})
								}
							}
						}
					}
				}

				if onColTypeRule != nil || onColCharsetRule != nil {
					checkOnColType := func(binaryOp *ast.BinaryOperationExpr) {
						if binaryOp.L == nil || binaryOp.R == nil {
							return
						}
						left, ok := binaryOp.L.(*ast.ColumnNameExpr)
						if !ok {
							return
						}
						right, ok := binaryOp.R.(*ast.ColumnNameExpr)
						if !ok {
							return
						}
						leftCol := tables.GetColumn(left.Name)
						rightCol := tables.GetColumn(right.Name)
						if leftCol == nil || rightCol == nil {
							return
						}

						if onColTypeRule != nil {
							if leftCol.Tp.GetType() != rightCol.Tp.GetType() {
								ctx.AddResults(&SQLAuditRuleResult{
									Rule: onColTypeRule,
									Pos:  left.OriginTextPosition(),
									Msg:  locale.Localize(ctx.GetLanguage(), onColTypeRule.Message, nil),
								})
							}
						}

						if onColCharsetRule != nil {
							lTable := tables.GetTableByCol(left.Name)
							rTable := tables.GetTableByCol(right.Name)
							lCharset := lTable.Table.GetCharset()
							rCharset := rTable.Table.GetCharset()

							if leftCol.Tp.GetCharset() != "" {
								lCharset = leftCol.Tp.GetCharset()
							}
							if rightCol.Tp.GetCharset() != "" {
								rCharset = rightCol.Tp.GetCharset()
							}

							if lCharset != rCharset {
								ctx.AddResults(&SQLAuditRuleResult{
									Rule: onColCharsetRule,
									Pos:  left.OriginTextPosition(),
									Msg:  locale.Localize(ctx.GetLanguage(), onColCharsetRule.Message, nil),
								})
							}
						}
					}

					visitor := helper.ExprNodeVisitor{
						CheckFunc: func(node ast.ExprNode) bool {
							bop, ok := node.(*ast.BinaryOperationExpr)
							if ok {
								checkOnColType(bop)
							}
							return false
						},
					}
					node.From.TableRefs.On.Accept(&visitor)

					// using
					if len(node.From.TableRefs.Using) > 0 {
						for _, using := range node.From.TableRefs.Using {
							usingTables := tables.FindTablesHaveCol(using)
							tp := byte(0)
							charset := ""
							for _, table := range usingTables {
								col := table.GetColumn(using)
								if col != nil {
									if onColTypeRule != nil {
										if tp != 0 && tp != col.Tp.GetType() {
											ctx.AddResults(&SQLAuditRuleResult{
												Rule: onColTypeRule,
												Pos:  using.OriginTextPosition(),
												Msg:  locale.Localize(ctx.GetLanguage(), onColTypeRule.Message, nil),
											})
											break
										}
										tp = col.Tp.GetType()
									}
									if onColCharsetRule != nil {
										curCharset := table.Table.GetCharset()
										if col.Tp.GetCharset() != "" {
											curCharset = col.Tp.GetCharset()
										}
										if charset != "" && charset != curCharset {
											ctx.AddResults(&SQLAuditRuleResult{
												Rule: onColCharsetRule,
												Pos:  using.OriginTextPosition(),
												Msg:  locale.Localize(ctx.GetLanguage(), onColCharsetRule.Message, nil),
											})
											break
										}
										charset = curCharset
									}
								}
							}
						}
					}
				}
			}
			return false
		},
	}
	ctx.node.Accept(visitor)
}
