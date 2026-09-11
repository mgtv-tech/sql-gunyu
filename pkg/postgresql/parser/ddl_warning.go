package parser

import (
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
)

func applyAddColumnDetails(result *DDLStatement, command *DDLCommand, definition *pgquery.Node) {
	def := definition.GetColumnDef()
	if def == nil {
		return
	}
	if def.GetColname() != "" {
		command.Column, command.Location = locateDDLIdentifierInRange(result.SQL, def.GetColname(), command.Location)
	}
	applyCreateTableColumn(result, def)
	command.VolatileDefault = columnHasVolatileDefault(def)
	command.GeneratedStored = def.GetGenerated() != ""
}

func applyCreateTableColumn(result *DDLStatement, def *pgquery.ColumnDef) {
	if def == nil {
		return
	}
	typeName := strings.ToLower(ddlTypeName(def.GetTypeName()))
	if strings.Contains(typeName, "timetz") || strings.Contains(typeName, "time with time zone") {
		result.StringLiterals = append(result.StringLiterals, "timetz")
	}
	if typeName == "pg_catalog.money" || typeName == "money" || strings.HasSuffix(typeName, ".money") {
		result.StringLiterals = append(result.StringLiterals, "money")
	}
	if columnHasVolatileDefault(def) {
		result.VolatileFunctionNames = append(result.VolatileFunctionNames, "default")
	}
	if def.GetGenerated() != "" {
		result.IndexHasExpression = true
	}
	for _, item := range def.GetConstraints() {
		if constraint := item.GetConstraint(); constraint != nil {
			applyCreateTableConstraint(result, constraint)
		}
	}
}

func applyCreateTableConstraint(result *DDLStatement, constraint *pgquery.Constraint) {
	if constraint == nil {
		return
	}
	switch constraint.GetContype() {
	case pgquery.ConstrType_CONSTR_PRIMARY:
		result.HasPrimaryKey = true
		result.Primary = true
		result.PrimaryKeyColumns += len(constraint.GetKeys())
		if result.PrimaryKeyColumns == 0 {
			result.PrimaryKeyColumns = 1
		}
	case pgquery.ConstrType_CONSTR_FOREIGN:
		result.Objects = append(result.Objects, Identifier{Value: fkActionName(constraint.GetFkDelAction())})
	}
}

func columnHasVolatileDefault(def *pgquery.ColumnDef) bool {
	if def == nil || def.GetRawDefault() == nil {
		return false
	}
	var names []string
	collectNonImmutableFunctions(def.GetRawDefault(), &names)
	for _, name := range names {
		if _, ok := volatileFilterFunctions[name]; ok {
			return true
		}
	}
	return false
}

func fkActionName(code string) string {
	switch strings.ToLower(code) {
	case "c", "cascade":
		return "CASCADE"
	case "n", "set null":
		return "SET NULL"
	case "d", "set default":
		return "SET DEFAULT"
	case "r", "restrict":
		return "RESTRICT"
	default:
		return strings.ToUpper(code)
	}
}

func convertRenameDDL(result *DDLStatement, node *pgquery.RenameStmt) {
	result.Kind = DDLRename
	if node.GetRelation() != nil {
		result.Relations = append(result.Relations, convertRangeVar(result.SQL, node.GetRelation()))
	}
	if node.GetNewname() != "" {
		name, location := locateDDLIdentifierInRange(result.SQL, node.GetNewname(), result.Location)
		result.Objects = append(result.Objects, name)
		result.ObjectLocations = append(result.ObjectLocations, location)
	}
	switch node.GetRenameType() {
	case pgquery.ObjectType_OBJECT_COLUMN:
		command := DDLCommand{Kind: DDLDropColumn, ConstraintKind: "RENAME COLUMN", Location: result.Location}
		if node.GetSubname() != "" {
			command.Column, command.Location = locateDDLIdentifierInRange(result.SQL, node.GetSubname(), result.Location)
		}
		result.Commands = append(result.Commands, command)
	}
}

func convertClusterDDL(result *DDLStatement, node *pgquery.ClusterStmt) {
	result.Kind = DDLCluster
	result.Cluster = true
	if node.GetRelation() != nil {
		result.Relations = append(result.Relations, convertRangeVar(result.SQL, node.GetRelation()))
	}
}

func convertGrantDDL(result *DDLStatement, node *pgquery.GrantStmt) {
	result.Kind = DDLGrant
	for _, grantee := range node.GetGrantees() {
		role := grantee.GetRoleSpec()
		if role != nil && (role.GetRoletype() == pgquery.RoleSpecType_ROLESPEC_PUBLIC || strings.EqualFold(role.GetRolename(), "public")) {
			result.GrantPublic = true
		}
	}
	privileges := make([]string, 0, len(node.GetPrivileges()))
	for _, item := range node.GetPrivileges() {
		if access := item.GetAccessPriv(); access != nil && access.GetPrivName() != "" {
			privileges = append(privileges, strings.ToUpper(access.GetPrivName()))
		}
	}
	result.GrantPrivilege = strings.Join(privileges, ",")
}

func convertVariableSetDDL(result *DDLStatement, node *pgquery.VariableSetStmt) {
	result.Kind = DDLVariableSet
	name := strings.ToLower(node.GetName())
	result.LockTimeoutSet = name == "lock_timeout"
	result.StatementTimeoutSet = name == "statement_timeout"
}

func convertCreateDomainDDL(result *DDLStatement, node *pgquery.CreateDomainStmt) {
	result.Kind = DDLCreateDomain
	result.DomainConstraint = len(node.GetConstraints()) > 0
}
