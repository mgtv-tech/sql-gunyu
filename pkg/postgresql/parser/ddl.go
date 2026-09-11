package parser

import (
	"strconv"
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
)

// DDLKind identifies a destructive PostgreSQL DDL statement supported by the
// governance analyzer.
type DDLKind string

const (
	// DDLTruncate identifies TRUNCATE.
	DDLTruncate DDLKind = "TRUNCATE"
	// DDLDropTable identifies DROP TABLE.
	DDLDropTable DDLKind = "DROP_TABLE"
	// DDLDrop identifies DROP of a non-table object, used for CASCADE review.
	DDLDrop DDLKind = "DROP"
	// DDLDropDatabase identifies DROP DATABASE.
	DDLDropDatabase DDLKind = "DROP_DATABASE"
	// DDLAlterTable identifies ALTER TABLE with a supported critical command.
	DDLAlterTable DDLKind = "ALTER_TABLE"
	// DDLCopy identifies COPY.
	DDLCopy DDLKind = "COPY"
	// DDLVacuum identifies VACUUM FULL.
	DDLVacuum DDLKind = "VACUUM"
	// DDLCreateIndex identifies CREATE INDEX.
	DDLCreateIndex DDLKind = "CREATE_INDEX"
	// DDLRefreshMatView identifies REFRESH MATERIALIZED VIEW.
	DDLRefreshMatView DDLKind = "REFRESH_MATVIEW"
	// DDLCreateTable identifies CREATE UNLOGGED TABLE.
	DDLCreateTable DDLKind = "CREATE_TABLE"
	// DDLCreateFunction identifies CREATE FUNCTION or PROCEDURE.
	DDLCreateFunction DDLKind = "CREATE_FUNCTION"
	// DDLCreateExtension identifies CREATE EXTENSION.
	DDLCreateExtension DDLKind = "CREATE_EXTENSION"
	// DDLBegin identifies BEGIN/START TRANSACTION.
	DDLBegin DDLKind = "BEGIN"
	// DDLCommit identifies COMMIT.
	DDLCommit DDLKind = "COMMIT"
	// DDLRollback identifies ROLLBACK.
	DDLRollback DDLKind = "ROLLBACK"
	// DDLSavepoint identifies SAVEPOINT or RELEASE/ROLLBACK TO SAVEPOINT.
	DDLSavepoint DDLKind = "SAVEPOINT"
	// DDLAlterEnum identifies ALTER TYPE ... ADD VALUE.
	DDLAlterEnum DDLKind = "ALTER_ENUM"
	// DDLCreatePolicy identifies CREATE POLICY.
	DDLCreatePolicy DDLKind = "CREATE_POLICY"
	// DDLReindex identifies REINDEX.
	DDLReindex DDLKind = "REINDEX"
	// DDLDropIndex identifies DROP INDEX.
	DDLDropIndex DDLKind = "DROP_INDEX"
	// DDLOther retains a batch statement that is not a modeled governance root.
	DDLOther DDLKind = "OTHER"
	// DDLRename identifies ALTER ... RENAME.
	DDLRename DDLKind = "RENAME"
	// DDLCluster identifies CLUSTER.
	DDLCluster DDLKind = "CLUSTER"
	// DDLGrant identifies GRANT.
	DDLGrant DDLKind = "GRANT"
	// DDLVariableSet identifies SET.
	DDLVariableSet DDLKind = "VARIABLE_SET"
	// DDLCreateDomain identifies CREATE DOMAIN.
	DDLCreateDomain DDLKind = "CREATE_DOMAIN"
	// DDLAlterDomain identifies ALTER DOMAIN.
	DDLAlterDomain DDLKind = "ALTER_DOMAIN"
)

// DDLCommandKind identifies a supported destructive ALTER TABLE subcommand.
type DDLCommandKind string

const (
	// DDLDropColumn identifies ALTER TABLE DROP COLUMN.
	DDLDropColumn DDLCommandKind = "DROP_COLUMN"
	// DDLAlterColumnType identifies ALTER TABLE ALTER COLUMN TYPE.
	DDLAlterColumnType DDLCommandKind = "ALTER_COLUMN_TYPE"
	// DDLDropConstraint identifies DROP CONSTRAINT and DROP NOT NULL.
	DDLDropConstraint DDLCommandKind = "DROP_CONSTRAINT"
	// DDLSetLogged identifies ALTER TABLE SET LOGGED.
	DDLSetLogged DDLCommandKind = "SET_LOGGED"
	// DDLSetUnlogged identifies ALTER TABLE SET UNLOGGED.
	DDLSetUnlogged DDLCommandKind = "SET_UNLOGGED"
	// DDLAddUniqueConstraint identifies ADD PRIMARY KEY or UNIQUE.
	DDLAddUniqueConstraint DDLCommandKind = "ADD_UNIQUE_CONSTRAINT"
	// DDLEnableRowSecurity identifies ALTER TABLE ENABLE ROW LEVEL SECURITY.
	DDLEnableRowSecurity DDLCommandKind = "ENABLE_ROW_SECURITY"
	// DDLAddColumn identifies ALTER TABLE ADD COLUMN.
	DDLAddColumn DDLCommandKind = "ADD_COLUMN"
	// DDLSetNotNull identifies ALTER TABLE SET NOT NULL.
	DDLSetNotNull DDLCommandKind = "SET_NOT_NULL"
	// DDLAddCheck identifies ADD CHECK.
	DDLAddCheck DDLCommandKind = "ADD_CHECK"
	// DDLAddForeignKey identifies ADD FOREIGN KEY.
	DDLAddForeignKey DDLCommandKind = "ADD_FOREIGN_KEY"
	// DDLAttachPartition identifies ATTACH PARTITION.
	DDLAttachPartition DDLCommandKind = "ATTACH_PARTITION"
	// DDLDetachPartition identifies DETACH PARTITION.
	DDLDetachPartition DDLCommandKind = "DETACH_PARTITION"
	// DDLValidateConstraint identifies VALIDATE CONSTRAINT.
	DDLValidateConstraint DDLCommandKind = "VALIDATE_CONSTRAINT"
	// DDLSetTableSpace identifies SET TABLESPACE.
	DDLSetTableSpace DDLCommandKind = "SET_TABLESPACE"
	// DDLForceRowSecurity identifies FORCE ROW LEVEL SECURITY.
	DDLForceRowSecurity DDLCommandKind = "FORCE_ROW_SECURITY"
)

// DDLCommand is source-derived evidence for one destructive ALTER TABLE
// subcommand. HasUsing records an explicit USING expression without retaining
// or evaluating that expression.
type DDLCommand struct {
	Kind            DDLCommandKind
	Column          Identifier
	Constraint      Identifier
	ConstraintKind  string
	NewType         string
	NewTypeModifier string
	HasTypeModifier bool
	HasUsing        bool
	Cascade         bool
	MissingOK       bool
	SkipValidation  bool
	VolatileDefault bool
	GeneratedStored bool
	Concurrent      bool
	FKDeleteAction  string
	FKUpdateAction  string
	Location        Location
}

// DDLStatement is a PostgreSQL-owned semantic summary of one destructive DDL
// statement. It never contains an executable rewrite.
type DDLStatement struct {
	SQL                   string
	Kind                  DDLKind
	Location              Location
	Relations             []RelationRef
	Objects               []Identifier
	ObjectLocations       []Location
	Commands              []DDLCommand
	UnsupportedNodes      []string
	Cascade               bool
	MissingOK             bool
	Concurrent            bool
	Unique                bool
	Primary               bool
	Unlogged              bool
	VacuumFull            bool
	CopyProgram           bool
	CopyStdIO             bool
	SecurityDefiner       bool
	SearchPathSet         bool
	IndexAccessMethod     string
	IndexColumns          []Identifier
	IndexIncludeColumns   []Identifier
	IndexHasExpression    bool
	VolatileFunctionNames []string
	ExtensionSchema       Identifier
	FunctionName          Identifier
	EnumType              Identifier
	EnumValue             string
	PolicyName            Identifier
	StringLiterals        []string
	HasPrimaryKey         bool
	PrimaryKeyColumns     int
	LockTimeoutSet        bool
	StatementTimeoutSet   bool
	GrantPublic           bool
	GrantPrivilege        string
	Cluster               bool
	DomainConstraint      bool
}

// ParseDDL accepts exactly one destructive PostgreSQL DDL statement and
// converts only pg_query native AST fields. Query/DML parsing remains owned by
// Parse and its existing single-statement contract.
func ParseDDL(sql string) (*DDLStatement, error) {
	tree, err := pgquery.Parse(sql)
	if err != nil {
		return nil, &SyntaxError{Cause: err}
	}
	if len(tree.GetStmts()) != 1 {
		return nil, &MultipleStatementsError{Count: len(tree.GetStmts())}
	}
	return parseOneDDL(sql, tree.GetStmts()[0])
}

func parseOneDDL(sql string, raw *pgquery.RawStmt) (*DDLStatement, error) {
	if raw == nil || raw.GetStmt() == nil {
		return nil, &UnsupportedStatementError{NodeType: "EMPTY"}
	}
	if parameter := firstParamRef(raw.GetStmt(), sql); parameter != nil {
		return nil, parameter
	}
	result := &DDLStatement{SQL: sql, Location: sourceLocation(sql, int(raw.GetStmtLocation()), statementEnd(sql, raw))}
	root := raw.GetStmt()
	switch {
	case root.GetTruncateStmt() != nil:
		convertTruncateDDL(result, root.GetTruncateStmt())
	case root.GetDropStmt() != nil:
		if !convertDropDDL(result, root.GetDropStmt()) {
			return nil, &UnsupportedStatementError{NodeType: rootNodeType(root)}
		}
	case root.GetDropdbStmt() != nil:
		convertDropDatabaseDDL(result, root.GetDropdbStmt())
	case root.GetAlterTableStmt() != nil:
		if root.GetAlterTableStmt().GetObjtype() != pgquery.ObjectType_OBJECT_TABLE {
			return nil, &UnsupportedStatementError{NodeType: "AlterTableStmt for non-table object"}
		}
		convertAlterTableDDL(result, root.GetAlterTableStmt())
		if len(result.Commands) == 0 {
			return nil, &UnsupportedStatementError{NodeType: "AlterTableStmt without a supported critical subcommand"}
		}
	case root.GetCopyStmt() != nil:
		convertCopyDDL(result, root.GetCopyStmt())
	case root.GetVacuumStmt() != nil:
		if !convertVacuumDDL(result, root.GetVacuumStmt()) {
			return nil, &UnsupportedStatementError{NodeType: "VacuumStmt without FULL"}
		}
	case root.GetIndexStmt() != nil:
		convertCreateIndexDDL(result, root.GetIndexStmt())
	case root.GetRefreshMatViewStmt() != nil:
		convertRefreshMatViewDDL(result, root.GetRefreshMatViewStmt())
	case root.GetCreateStmt() != nil:
		convertCreateTableDDL(result, root.GetCreateStmt())
	case root.GetCreateFunctionStmt() != nil:
		convertCreateFunctionDDL(result, root.GetCreateFunctionStmt())
	case root.GetCreateExtensionStmt() != nil:
		convertCreateExtensionDDL(result, root.GetCreateExtensionStmt())
	case root.GetRenameStmt() != nil:
		convertRenameDDL(result, root.GetRenameStmt())
	case root.GetClusterStmt() != nil:
		convertClusterDDL(result, root.GetClusterStmt())
	case root.GetGrantStmt() != nil:
		convertGrantDDL(result, root.GetGrantStmt())
	case root.GetVariableSetStmt() != nil:
		convertVariableSetDDL(result, root.GetVariableSetStmt())
	case root.GetCreateDomainStmt() != nil:
		convertCreateDomainDDL(result, root.GetCreateDomainStmt())
	default:
		return nil, &UnsupportedStatementError{NodeType: rootNodeType(root)}
	}
	for _, relation := range result.Relations {
		if relation.Catalog.Value != "" {
			return nil, &UnsupportedStatementError{NodeType: "cross-database qualified DDL relation"}
		}
	}
	return result, nil
}

func convertTruncateDDL(result *DDLStatement, node *pgquery.TruncateStmt) {
	result.Kind = DDLTruncate
	result.Cascade = node.GetBehavior() == pgquery.DropBehavior_DROP_CASCADE
	for _, item := range node.GetRelations() {
		if relation := item.GetRangeVar(); relation != nil {
			result.Relations = append(result.Relations, convertRangeVar(result.SQL, relation))
		}
	}
}

func convertDropDDL(result *DDLStatement, node *pgquery.DropStmt) bool {
	result.Cascade = node.GetBehavior() == pgquery.DropBehavior_DROP_CASCADE
	result.MissingOK = node.GetMissingOk()
	switch node.GetRemoveType() {
	case pgquery.ObjectType_OBJECT_TABLE:
		result.Kind = DDLDropTable
		appendDropRelations(result, node)
		return true
	case pgquery.ObjectType_OBJECT_INDEX:
		result.Kind = DDLDropIndex
		result.Concurrent = node.GetConcurrent()
		appendDropRelations(result, node)
		return true
	case pgquery.ObjectType_OBJECT_VIEW, pgquery.ObjectType_OBJECT_MATVIEW,
		pgquery.ObjectType_OBJECT_SCHEMA, pgquery.ObjectType_OBJECT_SEQUENCE, pgquery.ObjectType_OBJECT_TYPE:
		if !result.Cascade {
			return false
		}
		result.Kind = DDLDrop
		appendDropRelations(result, node)
		return true
	default:
		return false
	}
}

func appendDropRelations(result *DDLStatement, node *pgquery.DropStmt) {
	cursor := result.Location.StartOffset
	for _, object := range node.GetObjects() {
		parts := objectNameParts(object)
		if len(parts) == 0 {
			continue
		}
		identifiers, location, next := locateDDLName(result.SQL, parts, cursor)
		cursor = next
		relation := RelationRef{Location: location}
		if len(parts) > 2 {
			relation.Catalog = identifiers[len(identifiers)-3]
		}
		if len(parts) > 1 {
			relation.Schema = identifiers[len(identifiers)-2]
		}
		relation.Name = identifiers[len(identifiers)-1]
		result.Relations = append(result.Relations, relation)
	}
}

func convertDropDatabaseDDL(result *DDLStatement, node *pgquery.DropdbStmt) {
	result.Kind = DDLDropDatabase
	result.MissingOK = node.GetMissingOk()
	identifiers, location, _ := locateDDLName(result.SQL, []string{node.GetDbname()}, result.Location.StartOffset)
	if len(identifiers) == 1 {
		result.Objects = append(result.Objects, identifiers[0])
		result.ObjectLocations = append(result.ObjectLocations, location)
		return
	}
	result.Objects = append(result.Objects, Identifier{Value: node.GetDbname(), Original: node.GetDbname()})
	result.ObjectLocations = append(result.ObjectLocations, result.Location)
}

func convertAlterTableDDL(result *DDLStatement, node *pgquery.AlterTableStmt) {
	result.Kind = DDLAlterTable
	result.MissingOK = node.GetMissingOk()
	if node.GetRelation() != nil {
		result.Relations = append(result.Relations, convertRangeVar(result.SQL, node.GetRelation()))
	}
	nameCursor := result.Location.StartOffset
	if len(result.Relations) > 0 {
		nameCursor = result.Relations[0].Location.EndOffset
	}
	commandLocations := ddlAlterCommandLocations(result.SQL, nameCursor, result.Location.EndOffset, len(node.GetCmds()))
	for commandIndex, item := range node.GetCmds() {
		command := item.GetAlterTableCmd()
		if command == nil {
			result.UnsupportedNodes = append(result.UnsupportedNodes, "unknown ALTER TABLE command")
			continue
		}
		commandScope := result.Location
		if commandIndex < len(commandLocations) {
			commandScope = commandLocations[commandIndex]
		}
		converted := DDLCommand{Cascade: command.GetBehavior() == pgquery.DropBehavior_DROP_CASCADE, MissingOK: command.GetMissingOk(), Location: commandScope}
		switch command.GetSubtype() {
		case pgquery.AlterTableType_AT_DropColumn:
			converted.Kind = DDLDropColumn
			converted.Column, converted.Location = locateDDLIdentifierInRange(result.SQL, command.GetName(), commandScope)
		case pgquery.AlterTableType_AT_DropNotNull:
			converted.Kind = DDLDropConstraint
			converted.ConstraintKind = "NOT NULL"
			converted.Column, converted.Location = locateDDLIdentifierInRange(result.SQL, command.GetName(), commandScope)
		case pgquery.AlterTableType_AT_AlterColumnType:
			converted.Kind = DDLAlterColumnType
			converted.Column, converted.Location = locateDDLIdentifierInRange(result.SQL, command.GetName(), commandScope)
			if definition := command.GetDef().GetColumnDef(); definition != nil {
				converted.NewType = ddlTypeName(definition.GetTypeName())
				converted.NewTypeModifier = ddlTypeModifier(definition.GetTypeName())
				converted.HasTypeModifier = len(definition.GetTypeName().GetTypmods()) > 0
				converted.HasUsing = definition.GetRawDefault() != nil
			}
		case pgquery.AlterTableType_AT_DropConstraint:
			converted.Kind = DDLDropConstraint
			converted.Constraint, converted.Location = locateDDLIdentifierInRange(result.SQL, command.GetName(), commandScope)
		case pgquery.AlterTableType_AT_SetLogged:
			converted.Kind = DDLSetLogged
		case pgquery.AlterTableType_AT_SetUnLogged:
			converted.Kind = DDLSetUnlogged
			result.Unlogged = true
		case pgquery.AlterTableType_AT_AddConstraint:
			if !convertAddConstraint(result, &converted, command.GetDef()) {
				result.UnsupportedNodes = append(result.UnsupportedNodes, command.GetSubtype().String())
				continue
			}
		case pgquery.AlterTableType_AT_EnableRowSecurity:
			converted.Kind = DDLEnableRowSecurity
		case pgquery.AlterTableType_AT_ForceRowSecurity:
			converted.Kind = DDLForceRowSecurity
		case pgquery.AlterTableType_AT_AddColumn:
			converted.Kind = DDLAddColumn
			applyAddColumnDetails(result, &converted, command.GetDef())
		case pgquery.AlterTableType_AT_SetNotNull:
			converted.Kind = DDLSetNotNull
			converted.Column, converted.Location = locateDDLIdentifierInRange(result.SQL, command.GetName(), commandScope)
		case pgquery.AlterTableType_AT_ValidateConstraint:
			converted.Kind = DDLValidateConstraint
			converted.Constraint, converted.Location = locateDDLIdentifierInRange(result.SQL, command.GetName(), commandScope)
		case pgquery.AlterTableType_AT_AttachPartition:
			converted.Kind = DDLAttachPartition
		case pgquery.AlterTableType_AT_DetachPartition, pgquery.AlterTableType_AT_DetachPartitionFinalize:
			converted.Kind = DDLDetachPartition
			converted.Concurrent = command.GetSubtype() == pgquery.AlterTableType_AT_DetachPartitionFinalize || strings.Contains(strings.ToUpper(result.SQL), "CONCURRENTLY")
		case pgquery.AlterTableType_AT_SetTableSpace:
			converted.Kind = DDLSetTableSpace
		default:
			result.UnsupportedNodes = append(result.UnsupportedNodes, command.GetSubtype().String())
			continue
		}
		result.Commands = append(result.Commands, converted)
	}
}

func ddlTypeName(node *pgquery.TypeName) string {
	if node == nil {
		return ""
	}
	parts := make([]string, 0, len(node.GetNames()))
	for _, name := range node.GetNames() {
		if value := name.GetString_(); value != nil {
			parts = append(parts, canonicalIdentifier(value.GetSval()))
		}
	}
	name := strings.Join(parts, ".")
	if len(node.GetArrayBounds()) > 0 {
		name += strings.Repeat("[]", len(node.GetArrayBounds()))
	}
	return name
}

func ddlTypeModifier(node *pgquery.TypeName) string {
	if node == nil || len(node.GetTypmods()) == 0 {
		return ""
	}
	parts := make([]string, 0, len(node.GetTypmods()))
	for _, modifier := range node.GetTypmods() {
		constant := modifier.GetAConst()
		if constant == nil {
			return "expression"
		}
		if integer := constant.GetIval(); integer != nil {
			parts = append(parts, strconv.FormatInt(int64(integer.GetIval()), 10))
			continue
		}
		return "expression"
	}
	return strings.Join(parts, ",")
}

func ddlAlterCommandLocations(sql string, start, end, expected int) []Location {
	scan, err := pgquery.Scan(sql)
	if err != nil || expected <= 0 {
		return nil
	}
	segmentStart, depth := start, 0
	locations := make([]Location, 0, expected)
	for _, token := range scan.GetTokens() {
		tokenStart, tokenEnd := int(token.GetStart()), int(token.GetEnd())
		if tokenStart < start || tokenStart >= end {
			continue
		}
		lexeme := strings.TrimSpace(sql[tokenStart:tokenEnd])
		switch lexeme {
		case "(", "[":
			depth++
		case ")", "]":
			if depth > 0 {
				depth--
			}
		case ",":
			if depth == 0 {
				locations = append(locations, sourceLocation(sql, segmentStart, tokenStart))
				segmentStart = tokenEnd
			}
		}
	}
	locations = append(locations, sourceLocation(sql, segmentStart, end))
	if len(locations) != expected {
		return nil
	}
	return locations
}

func locateDDLIdentifierInRange(sql, value string, scope Location) (Identifier, Location) {
	identifiers, location, _ := locateDDLName(sql, []string{value}, scope.StartOffset)
	if len(identifiers) == 1 && location.StartOffset >= scope.StartOffset && location.EndOffset <= scope.EndOffset {
		return identifiers[0], location
	}
	return Identifier{Value: value, Original: value}, scope
}

func locateDDLName(sql string, values []string, start int) ([]Identifier, Location, int) {
	scan, err := pgquery.Scan(sql)
	if err != nil || len(values) == 0 {
		return fallbackDDLName(values), sourceLocation(sql, start, start), start
	}
	tokens := scan.GetTokens()
	for i, token := range tokens {
		if int(token.GetStart()) < start {
			continue
		}
		identifiers := make([]Identifier, 0, len(values))
		end, tokenIndex := int(token.GetStart()), i
		matched := true
		for partIndex, value := range values {
			if tokenIndex >= len(tokens) {
				matched = false
				break
			}
			identifier, identifierEnd := scanIdentifier(sql, int(tokens[tokenIndex].GetStart()))
			if identifier.Value != value {
				matched = false
				break
			}
			identifiers = append(identifiers, identifier)
			end = identifierEnd
			tokenIndex++
			if partIndex+1 < len(values) {
				if tokenIndex >= len(tokens) || strings.TrimSpace(sql[tokens[tokenIndex].GetStart():tokens[tokenIndex].GetEnd()]) != "." {
					matched = false
					break
				}
				tokenIndex++
			}
		}
		if matched {
			location := sourceLocation(sql, int(token.GetStart()), end)
			return identifiers, location, end
		}
	}
	return fallbackDDLName(values), sourceLocation(sql, start, start), start
}

func fallbackDDLName(values []string) []Identifier {
	result := make([]Identifier, 0, len(values))
	for _, value := range values {
		result = append(result, Identifier{Value: value, Original: value})
	}
	return result
}

func objectNameParts(node *pgquery.Node) []string {
	if node == nil {
		return nil
	}
	if value := node.GetString_(); value != nil {
		return []string{value.GetSval()}
	}
	list := node.GetList()
	if list == nil {
		return nil
	}
	result := make([]string, 0, len(list.GetItems()))
	for _, item := range list.GetItems() {
		if value := item.GetString_(); value != nil {
			result = append(result, value.GetSval())
		}
	}
	return result
}
