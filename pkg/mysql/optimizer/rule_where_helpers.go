package optimizer

import (
	"strconv"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

// indexColDTCmpValue compares index column data type with a value expression
// Returns false if the comparison may cause index invalidation due to implicit type conversion
func indexColDTCmpValue(colDataType string, value *parser.ValueExpr) bool {
	tp := value.GetType()
	if tp == nil {
		return true
	}
	valueType := tp.Tp

	switch colDataType {
	// 字符串类型索引列 vs 数值类型值
	case db.ColDataTypeVarchar, db.ColDataTypeChar, db.ColDataTypeText, db.ColDataTypeTinytext,
		db.ColDataTypeMediumtext, db.ColDataTypeLongtext, db.ColDataTypeSet, db.ColDataTypeEnum:
		switch valueType {
		case parser.TypeInt24, parser.TypeLonglong, parser.TypeLong, parser.TypeShort, parser.TypeTiny:
			return false
		case parser.TypeFloat, parser.TypeDouble, parser.TypeNewDecimal:
			return false
		}
	case db.ColDataTypeNumeric, db.ColDataTypeDecimal:
		switch valueType {
		case parser.TypeString, parser.TypeVarString, parser.TypeVarchar:
			val, ok := value.GetValue().(string)
			if !ok {
				return true
			}
			_, err := strconv.ParseInt(val, 10, 64)
			if err != nil {
				return false
			}
			return true
		case parser.TypeGeometry,
			parser.TypeTinyBlob, parser.TypeMediumBlob, parser.TypeLongBlob, parser.TypeBlob,
			parser.TypeJSON, parser.TypeEnum, parser.TypeSet,
			parser.TypeDate, parser.TypeDatetime, parser.TypeTimestamp, parser.TypeYear, parser.TypeNewDate, parser.TypeDuration,
			parser.TypeNull:
			return false
		}
	case db.ColDataTypeDate:
		switch valueType {
		case parser.TypeTiny, parser.TypeShort, parser.TypeLong, parser.TypeLonglong, parser.TypeInt24,
			parser.TypeFloat, parser.TypeDouble, parser.TypeNewDecimal,
			parser.TypeString, parser.TypeVarString,
			parser.TypeTinyBlob, parser.TypeMediumBlob, parser.TypeLongBlob, parser.TypeBlob,
			parser.TypeGeometry, parser.TypeJSON, parser.TypeEnum, parser.TypeSet,
			parser.TypeDatetime, parser.TypeTimestamp, parser.TypeDuration,
			parser.TypeNull:
			return false
		}
	case db.ColDataTypeDatetime:
		switch valueType {
		case parser.TypeTinyBlob, parser.TypeMediumBlob, parser.TypeLongBlob, parser.TypeBlob, parser.TypeGeometry,
			parser.TypeJSON, parser.TypeEnum, parser.TypeSet, parser.TypeNull:
			return false
		case parser.TypeTiny, parser.TypeShort, parser.TypeLong, parser.TypeLonglong, parser.TypeInt24,
			parser.TypeFloat, parser.TypeDouble, parser.TypeNewDecimal, parser.TypeString, parser.TypeVarString:
			// 可能失效
		case parser.TypeDate, parser.TypeNewDate, parser.TypeYear, parser.TypeDuration, parser.TypeTimestamp:
			// 可能失效
		}
	case db.ColDataTypeTimestamp:
		switch valueType {
		case parser.TypeTinyBlob, parser.TypeMediumBlob, parser.TypeLongBlob, parser.TypeBlob, parser.TypeGeometry,
			parser.TypeJSON, parser.TypeEnum, parser.TypeSet, parser.TypeNull:
			return false
		case parser.TypeDate, parser.TypeYear, parser.TypeDuration, parser.TypeNewDate:
			return false
		case parser.TypeTiny, parser.TypeShort, parser.TypeLong, parser.TypeLonglong, parser.TypeInt24,
			parser.TypeFloat, parser.TypeDouble, parser.TypeNewDecimal:
			// 可能失效
		case parser.TypeString, parser.TypeVarString:
			// 可能失效
		}
	case db.ColDataTypeTime:
		switch valueType {
		case parser.TypeTinyBlob, parser.TypeMediumBlob, parser.TypeLongBlob, parser.TypeBlob, parser.TypeGeometry,
			parser.TypeJSON, parser.TypeEnum, parser.TypeSet, parser.TypeNull,
			parser.TypeDate, parser.TypeNewDate, parser.TypeYear, parser.TypeDatetime, parser.TypeTimestamp:
			return false
		case parser.TypeTiny, parser.TypeShort, parser.TypeLong, parser.TypeLonglong, parser.TypeInt24,
			parser.TypeFloat, parser.TypeDouble, parser.TypeNewDecimal:
			// 可能失效
		case parser.TypeString, parser.TypeVarString:
			// 可能失效
		}
	case db.ColDataTypeYear:
		switch valueType {
		case parser.TypeTinyBlob, parser.TypeMediumBlob, parser.TypeLongBlob, parser.TypeBlob, parser.TypeGeometry,
			parser.TypeJSON, parser.TypeEnum, parser.TypeSet, parser.TypeNull:
			return false
		case parser.TypeDuration:
			return false
		case parser.TypeString, parser.TypeVarString:
			val, ok := value.GetValue().(string)
			if !ok {
				return true
			}
			_, err := strconv.ParseInt(val, 10, 64)
			if err != nil {
				return false
			}
		}
	case db.ColDataTypeInt, db.ColDataTypeInteger, db.ColDataTypeSmallint, db.ColDataTypeTinyint, db.ColDataTypeBigint, db.ColDataTypeMediumint:
		switch valueType {
		case parser.TypeTinyBlob, parser.TypeMediumBlob, parser.TypeLongBlob, parser.TypeBlob, parser.TypeGeometry,
			parser.TypeJSON, parser.TypeEnum, parser.TypeSet, parser.TypeNull, parser.TypeDate, parser.TypeNewDate,
			parser.TypeYear, parser.TypeDatetime, parser.TypeTimestamp, parser.TypeDuration:
			return false
		case parser.TypeString, parser.TypeVarString:
			val, ok := value.GetValue().(string)
			if !ok {
				return true
			}
			_, err := strconv.ParseInt(val, 10, 64)
			if err != nil {
				return false
			}
			// 可能失效
		}
	}
	return true
}

// indexColDTCmpColDT compares two column data types to determine if index will be invalidated
// colA is the index column data type, colB is the compared column data type
// Returns false if the comparison may cause index invalidation
func indexColDTCmpColDT(colA string, colB string) bool {
	// 同类型比较，索引有效
	if colA == colB {
		return true
	}

	// 定义类型分组
	isStringType := func(dt string) bool {
		switch dt {
		case db.ColDataTypeVarchar, db.ColDataTypeChar, db.ColDataTypeText,
			db.ColDataTypeTinytext, db.ColDataTypeMediumtext, db.ColDataTypeLongtext:
			return true
		}
		return false
	}

	isIntegerType := func(dt string) bool {
		switch dt {
		case db.ColDataTypeInt, db.ColDataTypeInteger, db.ColDataTypeSmallint,
			db.ColDataTypeTinyint, db.ColDataTypeBigint, db.ColDataTypeMediumint:
			return true
		}
		return false
	}

	isFloatType := func(dt string) bool {
		switch dt {
		case db.ColDataTypeFloat, db.ColDataTypeDouble, db.ColDataTypeReal:
			return true
		}
		return false
	}

	isDecimalType := func(dt string) bool {
		switch dt {
		case db.ColDataTypeDecimal, db.ColDataTypeNumeric:
			return true
		}
		return false
	}

	isBinaryType := func(dt string) bool {
		switch dt {
		case db.ColDataTypeVarbinary, db.ColDataTypeTinyblob, db.ColDataTypeBlob,
			db.ColDataTypeMediumblob, db.ColDataTypeLONGBLOB:
			return true
		}
		return false
	}

	isDateTimeType := func(dt string) bool {
		switch dt {
		case db.ColDataTypeDatetime, db.ColDataTypeTimestamp, db.ColDataTypeDate,
			db.ColDataTypeTime, db.ColDataTypeYear:
			return true
		}
		return false
	}

	// 失效：字符串类型索引列 vs 数值类型列
	if isStringType(colA) {
		if isIntegerType(colB) || isFloatType(colB) || isDecimalType(colB) {
			return false
		}
	}

	// 失效：DECIMAL / NUMERIC 索引列 vs FLOAT / DOUBLE 列
	if isDecimalType(colA) {
		if isFloatType(colB) {
			return false
		}
		if isBinaryType(colB) || isDateTimeType(colB) {
			return false
		}
		if colB == db.ColDataTypeEnum || colB == db.ColDataTypeSet {
			return false
		}
	}

	// 失效：时间类型索引列 vs 不同时间类型列
	switch colA {
	case db.ColDataTypeDate:
		switch colB {
		case db.ColDataTypeDatetime, db.ColDataTypeTimestamp, db.ColDataTypeTime:
			return false
		}
		if isIntegerType(colB) || isFloatType(colB) || isDecimalType(colB) || isStringType(colB) || isBinaryType(colB) {
			return false
		}
	case db.ColDataTypeDatetime:
		if isBinaryType(colB) {
			return false
		}
		if colB == db.ColDataTypeEnum || colB == db.ColDataTypeSet {
			return false
		}
	case db.ColDataTypeTimestamp:
		switch colB {
		case db.ColDataTypeDate, db.ColDataTypeYear, db.ColDataTypeTime:
			return false
		}
		if isBinaryType(colB) {
			return false
		}
		if colB == db.ColDataTypeEnum || colB == db.ColDataTypeSet {
			return false
		}
	case db.ColDataTypeTime:
		switch colB {
		case db.ColDataTypeDate, db.ColDataTypeYear, db.ColDataTypeDatetime, db.ColDataTypeTimestamp:
			return false
		}
		if isBinaryType(colB) {
			return false
		}
		if colB == db.ColDataTypeEnum || colB == db.ColDataTypeSet {
			return false
		}
	case db.ColDataTypeYear:
		if isBinaryType(colB) {
			return false
		}
		if colB == db.ColDataTypeEnum || colB == db.ColDataTypeSet || colB == db.ColDataTypeTime {
			return false
		}
	}

	// 失效：整数类型索引列 vs 不兼容类型
	if isIntegerType(colA) {
		if isBinaryType(colB) || isDateTimeType(colB) {
			return false
		}
		if colB == db.ColDataTypeEnum || colB == db.ColDataTypeSet {
			return false
		}
	}

	// 失效：二进制类型索引列 vs 非二进制类型
	if isBinaryType(colA) {
		if !isBinaryType(colB) {
			return false
		}
	}

	// 失效：ENUM/SET 索引列 vs 数值/时间/二进制类型
	if colA == db.ColDataTypeEnum || colA == db.ColDataTypeSet {
		if isIntegerType(colB) || isFloatType(colB) || isDecimalType(colB) {
			return false
		}
		if isDateTimeType(colB) || isBinaryType(colB) {
			return false
		}
	}

	return true
}

// noUseIndexBinaryOp checks if a binary operation invalidates index usage
func noUseIndexBinaryOp(op parser.Op) bool {
	switch op {
	case parser.OpPlus, parser.OpMinus, parser.OpMul, parser.OpDiv, parser.OpIntDiv, parser.OpMod,
		parser.OpAnd, parser.OpOr, parser.OpXor, parser.OpLeftShift, parser.OpRightShift:
		return true
	}
	return false
}

// noUseIndexUnaryOp checks if a unary operation invalidates index usage
func noUseIndexUnaryOp(op parser.Op) bool {
	switch op {
	case parser.OpBitNeg, parser.OpNot, parser.OpNot2:
		return true
	}
	return false
}

// evalStringFromExpr extracts string value from an expression node
func evalStringFromExpr(expr parser.ExprNode) string {
	if expr == nil {
		return ""
	}
	val, ok := expr.(*parser.ValueExpr)
	if !ok {
		return ""
	}
	if val.Kind() == parser.KindString {
		s, ok := val.GetValue().(string)
		if ok {
			return s
		}
	}
	if val.Kind() == parser.KindBytes {
		b := val.GetBytes()
		if b != nil {
			return string(b)
		}
	}
	return ""
}

// getTableInfoForColumn finds the TableInfo for a column expression
func getTableInfoForColumn(ctx *AnalyzeContext, col *parser.ColumnNameExpr) *db.TableInfo {
	if ctx == nil || ctx.EnsureTableInfos() == nil || col == nil || col.Name == nil {
		return nil
	}
	database := col.Name.GetSchemaNameL()
	for _, tableName := range []string{
		col.Name.GetOriginalTableNameL(),
		col.Name.GetResolvedPhysicalTableNameL(),
		col.Name.GetTableNameL(),
	} {
		if key, ok := ctx.relationKeyForName(database, tableName); ok {
			return ctx.TableInfo(key)
		}
	}

	// An unqualified column is usable only when exactly one relation contains it.
	var resolvedKey relation.Key
	for key, tableInfo := range ctx.EnsureTableInfos() {
		if tableInfo == nil || tableInfo.GetColumn(col.Name.Name.L) == nil {
			continue
		}
		if !resolvedKey.Empty() && resolvedKey != key {
			return nil
		}
		resolvedKey = key
	}
	return ctx.TableInfo(resolvedKey)
}

// isIndexColumn checks if a column is an index column in the given table
func isIndexColumn(tableInfo *db.TableInfo, colNameL string) bool {
	if tableInfo == nil {
		return false
	}
	return len(tableInfo.GetIndexMetasByFirstCol(colNameL)) > 0
}

// getCompositeIndexes returns composite indexes that contain the given column
func getCompositeIndexes(tableInfo *db.TableInfo, colNameL string) []*db.TableIndexMeta {
	return tableInfo.GetCompositeIndexMetasByCol(colNameL)
}
