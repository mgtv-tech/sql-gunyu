package parser

import (
	pgquery "github.com/pganalyze/pg_query_go/v6"
)

// DDLBatch is an ordered, non-executing summary of one migration script.
type DDLBatch struct {
	SQL        string
	Statements []*DDLStatement
}

// ParseDDLBatch accepts one or more PostgreSQL statements for governance
// review. Analyze, AnalyzeStatic, Parse, and ParseDDL remain one-statement.
func ParseDDLBatch(sql string) (*DDLBatch, error) {
	tree, err := pgquery.Parse(sql)
	if err != nil {
		return nil, &SyntaxError{Cause: err}
	}
	if len(tree.GetStmts()) == 0 {
		return nil, &UnsupportedStatementError{NodeType: "EMPTY"}
	}
	batch := &DDLBatch{SQL: sql, Statements: make([]*DDLStatement, 0, len(tree.GetStmts()))}
	for _, raw := range tree.GetStmts() {
		if raw == nil || raw.GetStmt() == nil {
			return nil, &UnsupportedStatementError{NodeType: "EMPTY"}
		}
		if parameter := firstParamRef(raw.GetStmt(), sql); parameter != nil {
			return nil, parameter
		}
		statement, err := convertBatchStatement(sql, raw)
		if err != nil {
			return nil, err
		}
		for _, relation := range statement.Relations {
			if relation.Catalog.Value != "" {
				return nil, &UnsupportedStatementError{NodeType: "cross-database qualified DDL relation"}
			}
		}
		batch.Statements = append(batch.Statements, statement)
	}
	return batch, nil
}

func convertBatchStatement(sql string, raw *pgquery.RawStmt) (*DDLStatement, error) {
	statement, err := convertKnownDDL(sql, raw)
	if err == nil {
		return statement, nil
	}
	var unsupported *UnsupportedStatementError
	if !isUnsupportedDDL(err, &unsupported) {
		return nil, err
	}
	result := &DDLStatement{SQL: sql, Location: sourceLocation(sql, int(raw.GetStmtLocation()), statementEnd(sql, raw))}
	root := raw.GetStmt()
	switch {
	case root.GetTransactionStmt() != nil:
		convertTransactionDDL(result, root.GetTransactionStmt())
	case root.GetAlterEnumStmt() != nil:
		convertAlterEnumDDL(result, root.GetAlterEnumStmt())
	case root.GetCreatePolicyStmt() != nil:
		convertCreatePolicyDDL(result, root.GetCreatePolicyStmt())
	case root.GetReindexStmt() != nil:
		convertReindexDDL(result, root.GetReindexStmt())
	default:
		result.Kind = DDLOther
		result.StringLiterals = collectStringLiterals(root)
		result.UnsupportedNodes = append(result.UnsupportedNodes, unsupported.NodeType)
	}
	return result, nil
}

func convertKnownDDL(sql string, raw *pgquery.RawStmt) (*DDLStatement, error) {
	return parseOneDDL(sql, raw)
}

func isUnsupportedDDL(err error, target **UnsupportedStatementError) bool {
	if err == nil {
		return false
	}
	unsup, ok := err.(*UnsupportedStatementError)
	if !ok {
		return false
	}
	*target = unsup
	return true
}

func convertTransactionDDL(result *DDLStatement, node *pgquery.TransactionStmt) {
	switch node.GetKind() {
	case pgquery.TransactionStmtKind_TRANS_STMT_BEGIN, pgquery.TransactionStmtKind_TRANS_STMT_START:
		result.Kind = DDLBegin
	case pgquery.TransactionStmtKind_TRANS_STMT_COMMIT:
		result.Kind = DDLCommit
	case pgquery.TransactionStmtKind_TRANS_STMT_ROLLBACK:
		result.Kind = DDLRollback
	default:
		result.Kind = DDLSavepoint
	}
}

func convertAlterEnumDDL(result *DDLStatement, node *pgquery.AlterEnumStmt) {
	result.Kind = DDLAlterEnum
	result.EnumValue = node.GetNewVal()
	parts := make([]string, 0, len(node.GetTypeName()))
	for _, name := range node.GetTypeName() {
		if value := name.GetString_(); value != nil {
			parts = append(parts, value.GetSval())
		}
	}
	if len(parts) == 0 {
		return
	}
	identifiers, location, _ := locateDDLName(result.SQL, parts, result.Location.StartOffset)
	if len(identifiers) > 0 {
		result.EnumType = identifiers[len(identifiers)-1]
		result.ObjectLocations = append(result.ObjectLocations, location)
		return
	}
	result.EnumType = Identifier{Value: parts[len(parts)-1], Original: parts[len(parts)-1]}
}

func convertCreatePolicyDDL(result *DDLStatement, node *pgquery.CreatePolicyStmt) {
	result.Kind = DDLCreatePolicy
	if node.GetTable() != nil {
		result.Relations = append(result.Relations, convertRangeVar(result.SQL, node.GetTable()))
	}
	if node.GetPolicyName() != "" {
		result.PolicyName, _ = locateDDLIdentifierInRange(result.SQL, node.GetPolicyName(), result.Location)
	}
}

func convertReindexDDL(result *DDLStatement, node *pgquery.ReindexStmt) {
	result.Kind = DDLReindex
	result.Concurrent = vacuumOptionEnabled(node.GetParams(), "concurrently") || vacuumOptionEnabled(node.GetParams(), "concurrent")
	if node.GetRelation() != nil {
		result.Relations = append(result.Relations, convertRangeVar(result.SQL, node.GetRelation()))
	}
	if node.GetName() != "" {
		name, location := locateDDLIdentifierInRange(result.SQL, node.GetName(), result.Location)
		result.Objects = append(result.Objects, name)
		result.ObjectLocations = append(result.ObjectLocations, location)
	}
}

func collectStringLiterals(node *pgquery.Node) []string {
	if node == nil {
		return nil
	}
	var values []string
	collectStringLiteralsNode(node, &values)
	return values
}

func collectStringLiteralsNode(node *pgquery.Node, values *[]string) {
	if node == nil {
		return
	}
	if constant := node.GetAConst(); constant != nil {
		if sval := constant.GetSval(); sval != nil {
			appendUniqueName(values, sval.GetSval())
		}
	}
	if cast := node.GetTypeCast(); cast != nil {
		collectStringLiteralsNode(cast.GetArg(), values)
	}
	if list := node.GetList(); list != nil {
		for _, item := range list.GetItems() {
			collectStringLiteralsNode(item, values)
		}
	}
	if insert := node.GetInsertStmt(); insert != nil {
		collectStringLiteralsNode(insert.GetSelectStmt(), values)
	}
	if sel := node.GetSelectStmt(); sel != nil {
		for _, target := range sel.GetTargetList() {
			if res := target.GetResTarget(); res != nil {
				collectStringLiteralsNode(res.GetVal(), values)
			}
		}
		collectStringLiteralsNode(sel.GetWhereClause(), values)
		if valuesClause := sel.GetValuesLists(); len(valuesClause) > 0 {
			for _, row := range valuesClause {
				collectStringLiteralsNode(row, values)
			}
		}
	}
	if update := node.GetUpdateStmt(); update != nil {
		for _, target := range update.GetTargetList() {
			if res := target.GetResTarget(); res != nil {
				collectStringLiteralsNode(res.GetVal(), values)
			}
		}
	}
}
