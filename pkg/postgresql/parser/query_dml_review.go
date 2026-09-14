package parser

import (
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const windowFrameOptionNonDefault int32 = 0x1

// QueryDMLFactKind identifies source evidence used by DQL/DML warning rules.
type QueryDMLFactKind string

const (
	// QueryDMLWindow records one window function call and its resolved window shape.
	QueryDMLWindow QueryDMLFactKind = "WINDOW"
	// QueryDMLLateral records a LATERAL subquery or function range.
	QueryDMLLateral QueryDMLFactKind = "LATERAL"
	// QueryDMLVolatileFilter records a known pg_catalog VOLATILE function in a filter.
	QueryDMLVolatileFilter QueryDMLFactKind = "VOLATILE_FUNCTION_FILTER"
	// QueryDMLCTID records a ctid system-column reference.
	QueryDMLCTID QueryDMLFactKind = "CTID_REFERENCE"
	// QueryDMLTimeTZ records a time with time zone type name.
	QueryDMLTimeTZ QueryDMLFactKind = "TIME_WITH_TIME_ZONE"
	// QueryDMLMoney records a money type name.
	QueryDMLMoney QueryDMLFactKind = "MONEY_TYPE"
)

// QueryDMLFact retains window, LATERAL, ctid, and volatile-filter evidence.
type QueryDMLFact struct {
	Kind           QueryDMLFactKind
	QueryBlockID   int
	Clause         string
	FunctionSchema string
	FunctionName   string
	Alias          Identifier
	Column         ColumnReference
	HasPartition   bool
	HasOrder       bool
	ExplicitFrame  bool
	Location       Location
}

var orderSensitiveWindowFunctions = map[string]struct{}{
	"row_number": {}, "rank": {}, "dense_rank": {}, "percent_rank": {}, "cume_dist": {},
	"ntile": {}, "lag": {}, "lead": {}, "first_value": {}, "last_value": {}, "nth_value": {},
}

var defaultFrameSurpriseWindowFunctions = map[string]struct{}{
	"last_value": {}, "nth_value": {},
}

var volatileFilterFunctions = map[string]struct{}{
	"random": {}, "clock_timestamp": {}, "timeofday": {}, "nextval": {}, "setval": {}, "pg_sleep": {},
}

func collectQueryDMLReview(statement *Statement, message protoreflect.Message, block int) {
	switch node := message.Interface().(type) {
	case *pgquery.SelectStmt:
		if node == nil || node.GetOp() != pgquery.SetOperation_SETOP_NONE {
			return
		}
		named := namedWindows(node)
		for _, target := range node.GetTargetList() {
			collectQueryDMLWalk(statement, target, block, "SELECT", named)
		}
		collectQueryDMLWalk(statement, node.GetWhereClause(), block, "WHERE", named)
		collectQueryDMLWalk(statement, node.GetHavingClause(), block, "HAVING", named)
		for _, sort := range node.GetSortClause() {
			collectQueryDMLWalk(statement, sort, block, "ORDER_BY", named)
		}
		for _, from := range node.GetFromClause() {
			collectQueryDMLJoin(statement, from, block, named)
		}
	case *pgquery.UpdateStmt:
		collectQueryDMLWalk(statement, node.GetWhereClause(), block, "WHERE", nil)
		for _, from := range node.GetFromClause() {
			collectQueryDMLJoin(statement, from, block, nil)
		}
	case *pgquery.DeleteStmt:
		collectQueryDMLWalk(statement, node.GetWhereClause(), block, "WHERE", nil)
		for _, using := range node.GetUsingClause() {
			collectQueryDMLJoin(statement, using, block, nil)
		}
	case *pgquery.RangeSubselect:
		collectLateralFact(statement, node.GetLateral(), node.GetAlias(), block)
	case *pgquery.RangeFunction:
		collectLateralFact(statement, node.GetLateral(), node.GetAlias(), block)
	}
}

func namedWindows(selectNode *pgquery.SelectStmt) map[string]*pgquery.WindowDef {
	named := make(map[string]*pgquery.WindowDef)
	for _, item := range selectNode.GetWindowClause() {
		if def := item.GetWindowDef(); def != nil && def.GetName() != "" {
			named[def.GetName()] = def
		}
	}
	return named
}

func collectQueryDMLJoin(statement *Statement, node *pgquery.Node, block int, named map[string]*pgquery.WindowDef) {
	if node == nil {
		return
	}
	if join := node.GetJoinExpr(); join != nil {
		collectQueryDMLWalk(statement, join.GetQuals(), block, "JOIN_ON", named)
		collectQueryDMLJoin(statement, join.GetLarg(), block, named)
		collectQueryDMLJoin(statement, join.GetRarg(), block, named)
	}
}

func collectQueryDMLWalk(statement *Statement, node *pgquery.Node, block int, clause string, named map[string]*pgquery.WindowDef) {
	if node == nil {
		return
	}
	collectQueryDMLMessage(statement, node.ProtoReflect(), block, clause, named)
}

func collectQueryDMLMessage(statement *Statement, message protoreflect.Message, block int, clause string, named map[string]*pgquery.WindowDef) {
	if !message.IsValid() {
		return
	}
	switch message.Interface().(type) {
	case *pgquery.SelectStmt, *pgquery.InsertStmt, *pgquery.UpdateStmt, *pgquery.DeleteStmt, *pgquery.MergeStmt:
		return
	}
	if function, ok := message.Interface().(*pgquery.FuncCall); ok {
		collectWindowFact(statement, function, block, clause, named)
		collectVolatileFilterFact(statement, function, block, clause)
	}
	if column, ok := message.Interface().(*pgquery.ColumnRef); ok {
		collectCTIDFact(statement, column, block, clause)
	}
	if cast, ok := message.Interface().(*pgquery.TypeCast); ok {
		collectTypeNameFact(statement, cast.GetTypeName(), block, clause)
	}
	if message.Descriptor() == nodeMessageDescriptor {
		oneofs := message.Descriptor().Oneofs()
		if oneofs.Len() == 1 {
			if field := message.WhichOneof(oneofs.Get(0)); field != nil && field.Kind() == protoreflect.MessageKind {
				collectQueryDMLMessage(statement, message.Get(field).Message(), block, clause, named)
			}
		}
		return
	}
	fields := message.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		field := fields.Get(i)
		if !message.Has(field) || field.Kind() != protoreflect.MessageKind {
			continue
		}
		value := message.Get(field)
		if field.IsList() {
			for j := 0; j < value.List().Len(); j++ {
				collectQueryDMLMessage(statement, value.List().Get(j).Message(), block, clause, named)
			}
			continue
		}
		collectQueryDMLMessage(statement, value.Message(), block, clause, named)
	}
}

func collectWindowFact(statement *Statement, function *pgquery.FuncCall, block int, clause string, named map[string]*pgquery.WindowDef) {
	over := function.GetOver()
	if over == nil {
		return
	}
	schema, name := funcCallIdentity(function)
	if name == "" || !windowFunctionAdmitted(schema, name) {
		return
	}
	partition, order, explicitFrame, ok := resolveWindow(named, over)
	if !ok {
		return
	}
	start := int(function.GetLocation())
	_, end := sourceFunctionParts(statement.SQL, function)
	statement.QueryDMLFacts = append(statement.QueryDMLFacts, QueryDMLFact{
		Kind: QueryDMLWindow, QueryBlockID: block, Clause: clause,
		FunctionSchema: schema, FunctionName: name, HasPartition: partition, HasOrder: order,
		ExplicitFrame: explicitFrame, Location: sourceLocation(statement.SQL, start, end),
	})
}

func collectVolatileFilterFact(statement *Statement, function *pgquery.FuncCall, block int, clause string) {
	switch clause {
	case "WHERE", "HAVING", "JOIN_ON":
	default:
		return
	}
	schema, name := funcCallIdentity(function)
	if name == "" || !volatileFilterAdmitted(schema, name) {
		return
	}
	start := int(function.GetLocation())
	_, end := sourceFunctionParts(statement.SQL, function)
	statement.QueryDMLFacts = append(statement.QueryDMLFacts, QueryDMLFact{
		Kind: QueryDMLVolatileFilter, QueryBlockID: block, Clause: clause,
		FunctionSchema: schema, FunctionName: name, Location: sourceLocation(statement.SQL, start, end),
	})
}

func collectCTIDFact(statement *Statement, column *pgquery.ColumnRef, block int, clause string) {
	reference, ok := convertColumnReference(statement.SQL, column)
	if !ok || reference.Column.Value != "ctid" {
		return
	}
	reference.QueryBlockID = block
	statement.QueryDMLFacts = append(statement.QueryDMLFacts, QueryDMLFact{
		Kind: QueryDMLCTID, QueryBlockID: block, Clause: clause, Column: reference, Location: reference.Location,
	})
}

func collectTypeNameFact(statement *Statement, typeName *pgquery.TypeName, block int, clause string) {
	name := strings.ToLower(strings.Join(typeNameParts(typeName), "."))
	kind := QueryDMLFactKind("")
	switch {
	case strings.Contains(name, "timetz") || strings.Contains(name, "time with time zone"):
		kind = QueryDMLTimeTZ
	case name == "money" || strings.HasSuffix(name, ".money"):
		kind = QueryDMLMoney
	}
	if kind == "" {
		return
	}
	location := statement.Location
	if typeName != nil && typeName.GetLocation() >= 0 {
		location = sourceLocation(statement.SQL, int(typeName.GetLocation()), boundedEnd(statement.SQL, int(typeName.GetLocation())+1))
	}
	statement.QueryDMLFacts = append(statement.QueryDMLFacts, QueryDMLFact{
		Kind: kind, QueryBlockID: block, Clause: clause, Location: location,
	})
}

func typeNameParts(typeName *pgquery.TypeName) []string {
	if typeName == nil {
		return nil
	}
	parts := make([]string, 0, len(typeName.GetNames()))
	for _, name := range typeName.GetNames() {
		if value := name.GetString_(); value != nil {
			parts = append(parts, value.GetSval())
		}
	}
	return parts
}

func collectLateralFact(statement *Statement, lateral bool, alias *pgquery.Alias, block int) {
	if !lateral {
		return
	}
	fact := QueryDMLFact{Kind: QueryDMLLateral, QueryBlockID: block, Clause: "FROM", Location: statement.Location}
	if alias != nil && alias.GetAliasname() != "" {
		fact.Alias = Identifier{Value: alias.GetAliasname()}
	}
	statement.QueryDMLFacts = append(statement.QueryDMLFacts, fact)
}

func resolveWindow(named map[string]*pgquery.WindowDef, over *pgquery.WindowDef) (partition, order, explicitFrame, ok bool) {
	apply := func(current *pgquery.WindowDef) {
		if current == nil {
			return
		}
		if len(current.GetPartitionClause()) > 0 {
			partition = true
		}
		if len(current.GetOrderClause()) > 0 {
			order = true
		}
		if current.GetFrameOptions()&windowFrameOptionNonDefault != 0 {
			explicitFrame = true
		}
	}
	apply(over)
	ref := over.GetRefname()
	if ref == "" {
		ref = over.GetName()
	}
	if ref == "" {
		return partition, order, explicitFrame, true
	}
	seen := map[string]struct{}{ref: {}}
	current, exists := named[ref]
	if !exists {
		return false, false, false, false
	}
	for remaining := 8; current != nil && remaining > 0; remaining-- {
		apply(current)
		next := current.GetRefname()
		if next == "" {
			return partition, order, explicitFrame, true
		}
		if _, cycle := seen[next]; cycle {
			return false, false, false, false
		}
		seen[next] = struct{}{}
		var found bool
		current, found = named[next]
		if !found {
			return false, false, false, false
		}
	}
	return false, false, false, false
}

func funcCallIdentity(function *pgquery.FuncCall) (schema, name string) {
	parts := function.GetFuncname()
	switch len(parts) {
	case 1:
		name = strings.ToLower(parts[0].GetString_().GetSval())
	case 2:
		schema = strings.ToLower(parts[0].GetString_().GetSval())
		name = strings.ToLower(parts[1].GetString_().GetSval())
	}
	return schema, name
}

func windowFunctionAdmitted(schema, name string) bool {
	if schema != "" && schema != "pg_catalog" {
		return false
	}
	_, orderSensitive := orderSensitiveWindowFunctions[name]
	_, frameSurprise := defaultFrameSurpriseWindowFunctions[name]
	return orderSensitive || frameSurprise
}

func volatileFilterAdmitted(schema, name string) bool {
	if schema != "" && schema != "pg_catalog" {
		return false
	}
	_, ok := volatileFilterFunctions[name]
	return ok
}
