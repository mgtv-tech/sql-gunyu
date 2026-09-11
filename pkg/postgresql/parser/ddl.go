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
	// DDLDropDatabase identifies DROP DATABASE.
	DDLDropDatabase DDLKind = "DROP_DATABASE"
	// DDLAlterTable identifies ALTER TABLE with a supported critical command.
	DDLAlterTable DDLKind = "ALTER_TABLE"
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
	Location        Location
}

// DDLStatement is a PostgreSQL-owned semantic summary of one destructive DDL
// statement. It never contains an executable rewrite.
type DDLStatement struct {
	SQL              string
	Kind             DDLKind
	Location         Location
	Relations        []RelationRef
	Objects          []Identifier
	ObjectLocations  []Location
	Commands         []DDLCommand
	UnsupportedNodes []string
	Cascade          bool
	MissingOK        bool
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
	raw := tree.GetStmts()[0]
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
		return true
	default:
		return false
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
