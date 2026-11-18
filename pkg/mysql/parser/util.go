package parser

// 工具函数（列提取、值提取、类型转换、比较）

// ExtractColumnNameL extracts column name from expression
// return lower case column name
func ExtractColumnNameL(expr ExprNode) string {
	switch e := expr.(type) {
	case *ColumnNameExpr:
		// Use GetBaseTableInfo() to trace through all layers to the base column
		_, _, baseColumn := e.Name.GetBaseTableInfo()
		if baseColumn.L != "" {
			return baseColumn.L
		}
		// Fallback to ActualName() if GetBaseTableInfo() returns empty
		return e.Name.ActualName().L
	case *ParenthesesExpr:
		return ExtractColumnNameL(e.Expr)
	default:
		return ""
	}
}

func ExtractColumn(expr ExprNode) *ColumnName {
	switch e := expr.(type) {
	case *ColumnNameExpr:
		return e.Name
	case *ParenthesesExpr:
		return ExtractColumn(e.Expr)
	default:
		return nil
	}
}

// extractColumnTableAndName extracts both table and column name from expression
func ExtractColumnSchemaTableNameL(expr ExprNode) (schemaName, tableName, columnName string) {
	switch e := expr.(type) {
	case *ColumnNameExpr:
		schema, baseTable, baseColumn := e.Name.GetBaseTableInfo()
		return schema.L, baseTable.L, baseColumn.L
	case *ParenthesesExpr:
		return ExtractColumnSchemaTableNameL(e.Expr)
	default:
		return "", "", ""
	}
}

// extractColumnAndValue extracts column name and comparison value from binary expression
func ExtractColumnAndValue(expr *BinaryOperationExpr) (columnNameL string, value any, ok bool) {
	columnNameL = ExtractColumnNameL(expr.L)
	if columnNameL != "" {
		value = ExtractValueFromExpr(expr.R)
		if value != nil {
			return columnNameL, value, true
		}
	}

	columnNameL = ExtractColumnNameL(expr.R)
	if columnNameL != "" {
		value = ExtractValueFromExpr(expr.L)
		if value != nil {
			return columnNameL, value, true
		}
	}

	return "", nil, false
}

// ==============================================================================
// Value Extraction
// ==============================================================================

// ExtractValueFromExpr extracts value from expression
// Returns the actual Go value (int64, uint64, float64, string, etc.), not the Datum wrapper
func ExtractValueFromExpr(expr ExprNode) any {
	switch e := expr.(type) {
	case *ValueExpr:
		return e.Datum.GetValue()
	case *ParenthesesExpr:
		return ExtractValueFromExpr(e.Expr)
	default:
		return nil
	}
}

// IsNullValue checks if an expression is a NULL literal
func IsNullValue(expr ExprNode) bool {
	switch e := expr.(type) {
	case *ValueExpr:
		return e.GetFlag()&FlagHasParamMarker == 0 && e.Datum.IsNull()
	case *ParenthesesExpr:
		return IsNullValue(e.Expr)
	default:
		return false
	}
}
