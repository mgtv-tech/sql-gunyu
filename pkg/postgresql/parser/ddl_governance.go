package parser

import (
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
)

var nonImmutableIndexFunctions = map[string]struct{}{
	"random": {}, "clock_timestamp": {}, "timeofday": {}, "statement_timestamp": {},
	"now": {}, "current_timestamp": {}, "current_date": {}, "current_time": {},
	"localtime": {}, "localtimestamp": {}, "nextval": {}, "currval": {}, "lastval": {},
	"pg_sleep": {}, "txid_current": {},
}

func convertCopyDDL(result *DDLStatement, node *pgquery.CopyStmt) {
	result.Kind = DDLCopy
	result.CopyProgram = node.GetIsProgram()
	result.CopyStdIO = !node.GetIsProgram() && node.GetFilename() == ""
	if node.GetRelation() != nil {
		result.Relations = append(result.Relations, convertRangeVar(result.SQL, node.GetRelation()))
	}
}

func convertVacuumDDL(result *DDLStatement, node *pgquery.VacuumStmt) bool {
	if node == nil || !node.GetIsVacuumcmd() || !vacuumOptionEnabled(node.GetOptions(), "full") {
		return false
	}
	result.Kind = DDLVacuum
	result.VacuumFull = true
	for _, item := range node.GetRels() {
		if relation := item.GetVacuumRelation(); relation != nil && relation.GetRelation() != nil {
			result.Relations = append(result.Relations, convertRangeVar(result.SQL, relation.GetRelation()))
		}
	}
	return true
}

func convertCreateIndexDDL(result *DDLStatement, node *pgquery.IndexStmt) {
	result.Kind = DDLCreateIndex
	result.Concurrent = node.GetConcurrent()
	result.Unique = node.GetUnique()
	result.Primary = node.GetPrimary()
	result.MissingOK = node.GetIfNotExists()
	if method := strings.ToLower(node.GetAccessMethod()); method != "" && (method != "btree" || indexUsingSpecified(result.SQL)) {
		result.IndexAccessMethod = method
	}
	if node.GetRelation() != nil {
		result.Relations = append(result.Relations, convertRangeVar(result.SQL, node.GetRelation()))
	}
	if node.GetIdxname() != "" {
		name, location := locateDDLIdentifierInRange(result.SQL, node.GetIdxname(), result.Location)
		result.Objects = append(result.Objects, name)
		result.ObjectLocations = append(result.ObjectLocations, location)
	}
	scope := Location{StartOffset: 0, EndOffset: len(result.SQL)}
	result.IndexColumns = indexElemColumns(result.SQL, node.GetIndexParams(), scope)
	result.IndexIncludeColumns = indexElemColumns(result.SQL, node.GetIndexIncludingParams(), scope)
	for _, item := range node.GetIndexParams() {
		elem := item.GetIndexElem()
		if elem == nil {
			continue
		}
		if elem.GetExpr() != nil {
			result.IndexHasExpression = true
			collectNonImmutableFunctions(elem.GetExpr(), &result.VolatileFunctionNames)
		}
	}
	if node.GetWhereClause() != nil {
		collectNonImmutableFunctions(node.GetWhereClause(), &result.VolatileFunctionNames)
	}
}

func convertRefreshMatViewDDL(result *DDLStatement, node *pgquery.RefreshMatViewStmt) {
	result.Kind = DDLRefreshMatView
	result.Concurrent = node.GetConcurrent()
	if node.GetRelation() != nil {
		result.Relations = append(result.Relations, convertRangeVar(result.SQL, node.GetRelation()))
	}
}

func convertCreateTableDDL(result *DDLStatement, node *pgquery.CreateStmt) {
	if node == nil || node.GetRelation() == nil {
		return
	}
	result.Kind = DDLCreateTable
	result.Unlogged = node.GetRelation().GetRelpersistence() == "u"
	result.MissingOK = node.GetIfNotExists()
	result.Relations = append(result.Relations, convertRangeVar(result.SQL, node.GetRelation()))
	for _, item := range node.GetTableElts() {
		if def := item.GetColumnDef(); def != nil {
			applyCreateTableColumn(result, def)
			continue
		}
		if constraint := item.GetConstraint(); constraint != nil {
			applyCreateTableConstraint(result, constraint)
		}
	}
}

func convertCreateFunctionDDL(result *DDLStatement, node *pgquery.CreateFunctionStmt) {
	result.Kind = DDLCreateFunction
	parts := make([]string, 0, len(node.GetFuncname()))
	for _, name := range node.GetFuncname() {
		if value := name.GetString_(); value != nil {
			parts = append(parts, value.GetSval())
		}
	}
	if len(parts) > 0 {
		identifiers, location, _ := locateDDLName(result.SQL, parts, result.Location.StartOffset)
		if len(identifiers) > 0 {
			result.FunctionName = identifiers[len(identifiers)-1]
			result.ObjectLocations = append(result.ObjectLocations, location)
		} else {
			result.FunctionName = Identifier{Value: parts[len(parts)-1], Original: parts[len(parts)-1]}
		}
	}
	for _, option := range node.GetOptions() {
		elem := option.GetDefElem()
		if elem == nil {
			continue
		}
		switch strings.ToLower(elem.GetDefname()) {
		case "security":
			value := strings.ToLower(defElemString(elem))
			result.SecurityDefiner = value == "definer" || value == "true" || value == "1"
		case "set":
			if set := elem.GetArg().GetVariableSetStmt(); set != nil && strings.EqualFold(set.GetName(), "search_path") {
				result.SearchPathSet = true
			}
		}
	}
}

func convertCreateExtensionDDL(result *DDLStatement, node *pgquery.CreateExtensionStmt) {
	result.Kind = DDLCreateExtension
	result.MissingOK = node.GetIfNotExists()
	name, location := locateDDLIdentifierInRange(result.SQL, node.GetExtname(), result.Location)
	result.Objects = append(result.Objects, name)
	result.ObjectLocations = append(result.ObjectLocations, location)
	for _, option := range node.GetOptions() {
		elem := option.GetDefElem()
		if elem == nil || !strings.EqualFold(elem.GetDefname(), "schema") {
			continue
		}
		schema := defElemString(elem)
		if schema == "" {
			continue
		}
		result.ExtensionSchema, _ = locateDDLIdentifierInRange(result.SQL, schema, result.Location)
	}
}

func convertAddConstraint(result *DDLStatement, command *DDLCommand, definition *pgquery.Node) bool {
	constraint := definition.GetConstraint()
	if constraint == nil {
		return false
	}
	command.SkipValidation = constraint.GetSkipValidation()
	switch constraint.GetContype() {
	case pgquery.ConstrType_CONSTR_PRIMARY:
		command.Kind = DDLAddUniqueConstraint
		command.ConstraintKind = "PRIMARY KEY"
		result.Primary = true
		result.Unique = true
		result.HasPrimaryKey = true
	case pgquery.ConstrType_CONSTR_UNIQUE:
		command.Kind = DDLAddUniqueConstraint
		command.ConstraintKind = "UNIQUE"
		result.Unique = true
	case pgquery.ConstrType_CONSTR_CHECK:
		command.Kind = DDLAddCheck
		command.ConstraintKind = "CHECK"
	case pgquery.ConstrType_CONSTR_FOREIGN:
		command.Kind = DDLAddForeignKey
		command.ConstraintKind = "FOREIGN KEY"
		command.FKDeleteAction = fkActionName(constraint.GetFkDelAction())
		command.FKUpdateAction = fkActionName(constraint.GetFkUpdAction())
	default:
		return false
	}
	if constraint.GetConname() != "" {
		command.Constraint, command.Location = locateDDLIdentifierInRange(result.SQL, constraint.GetConname(), command.Location)
	}
	for _, key := range constraint.GetKeys() {
		if value := key.GetString_(); value != nil {
			column, location := locateDDLIdentifierInRange(result.SQL, value.GetSval(), command.Location)
			result.IndexColumns = append(result.IndexColumns, column)
			if command.Location.EndOffset <= command.Location.StartOffset {
				command.Location = location
			}
		}
	}
	return true
}

func convertAddUniqueConstraint(result *DDLStatement, command *DDLCommand, definition *pgquery.Node) bool {
	constraint := definition.GetConstraint()
	if constraint == nil {
		return false
	}
	switch constraint.GetContype() {
	case pgquery.ConstrType_CONSTR_PRIMARY:
		command.Kind = DDLAddUniqueConstraint
		command.ConstraintKind = "PRIMARY KEY"
		result.Primary = true
		result.Unique = true
	case pgquery.ConstrType_CONSTR_UNIQUE:
		command.Kind = DDLAddUniqueConstraint
		command.ConstraintKind = "UNIQUE"
		result.Unique = true
	default:
		return false
	}
	if constraint.GetConname() != "" {
		command.Constraint, command.Location = locateDDLIdentifierInRange(result.SQL, constraint.GetConname(), command.Location)
	}
	for _, key := range constraint.GetKeys() {
		if value := key.GetString_(); value != nil {
			column, location := locateDDLIdentifierInRange(result.SQL, value.GetSval(), command.Location)
			result.IndexColumns = append(result.IndexColumns, column)
			if command.Location.EndOffset <= command.Location.StartOffset {
				command.Location = location
			}
		}
	}
	return true
}

func vacuumOptionEnabled(options []*pgquery.Node, name string) bool {
	for _, option := range options {
		elem := option.GetDefElem()
		if elem == nil || !strings.EqualFold(elem.GetDefname(), name) {
			continue
		}
		if elem.GetArg() == nil {
			return true
		}
		value := strings.ToLower(defElemString(elem))
		return value != "false" && value != "0" && value != "off" && value != "no"
	}
	return false
}

func defElemString(elem *pgquery.DefElem) string {
	if elem == nil || elem.GetArg() == nil {
		return ""
	}
	arg := elem.GetArg()
	if value := arg.GetString_(); value != nil {
		return value.GetSval()
	}
	if boolean := arg.GetBoolean(); boolean != nil {
		if boolean.GetBoolval() {
			return "true"
		}
		return "false"
	}
	if constant := arg.GetAConst(); constant != nil {
		if sval := constant.GetSval(); sval != nil {
			return sval.GetSval()
		}
		if boolean := constant.GetBoolval(); boolean != nil {
			if boolean.GetBoolval() {
				return "true"
			}
			return "false"
		}
		if integer := constant.GetIval(); integer != nil {
			if integer.GetIval() == 0 {
				return "0"
			}
			return "1"
		}
	}
	return ""
}

func indexUsingSpecified(sql string) bool {
	lower := strings.ToLower(sql)
	return strings.Contains(lower, " using ") || strings.Contains(lower, " using\n") || strings.Contains(lower, " using\t")
}

func indexElemColumns(sql string, params []*pgquery.Node, scope Location) []Identifier {
	columns := make([]Identifier, 0, len(params))
	for _, item := range params {
		elem := item.GetIndexElem()
		if elem == nil || elem.GetName() == "" {
			continue
		}
		column, _ := locateDDLIdentifierInRange(sql, elem.GetName(), scope)
		if column.Value == "" {
			column = Identifier{Value: elem.GetName(), Original: elem.GetName()}
		}
		columns = append(columns, column)
	}
	return columns
}

func collectNonImmutableFunctions(node *pgquery.Node, names *[]string) {
	if node == nil {
		return
	}
	if function := node.GetFuncCall(); function != nil {
		parts := strings.Split(functionName(function), ".")
		last := strings.ToLower(parts[len(parts)-1])
		if _, known := nonImmutableIndexFunctions[last]; known {
			appendUniqueName(names, last)
		}
		for _, arg := range function.GetArgs() {
			collectNonImmutableFunctions(arg, names)
		}
	}
	if value := node.GetSqlvalueFunction(); value != nil {
		switch value.GetOp() {
		case pgquery.SQLValueFunctionOp_SVFOP_CURRENT_DATE:
			appendUniqueName(names, "current_date")
		case pgquery.SQLValueFunctionOp_SVFOP_CURRENT_TIME, pgquery.SQLValueFunctionOp_SVFOP_CURRENT_TIME_N:
			appendUniqueName(names, "current_time")
		case pgquery.SQLValueFunctionOp_SVFOP_CURRENT_TIMESTAMP, pgquery.SQLValueFunctionOp_SVFOP_CURRENT_TIMESTAMP_N:
			appendUniqueName(names, "current_timestamp")
		case pgquery.SQLValueFunctionOp_SVFOP_LOCALTIME, pgquery.SQLValueFunctionOp_SVFOP_LOCALTIME_N:
			appendUniqueName(names, "localtime")
		case pgquery.SQLValueFunctionOp_SVFOP_LOCALTIMESTAMP, pgquery.SQLValueFunctionOp_SVFOP_LOCALTIMESTAMP_N:
			appendUniqueName(names, "localtimestamp")
		}
	}
	if expr := node.GetAExpr(); expr != nil {
		collectNonImmutableFunctions(expr.GetLexpr(), names)
		collectNonImmutableFunctions(expr.GetRexpr(), names)
	}
	if cast := node.GetTypeCast(); cast != nil {
		collectNonImmutableFunctions(cast.GetArg(), names)
	}
	if list := node.GetList(); list != nil {
		for _, item := range list.GetItems() {
			collectNonImmutableFunctions(item, names)
		}
	}
}

func appendUniqueName(names *[]string, name string) {
	for _, existing := range *names {
		if existing == name {
			return
		}
	}
	*names = append(*names, name)
}
