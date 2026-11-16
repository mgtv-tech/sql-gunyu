package parser

import (
	"fmt"
	"strconv"
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// PlanPredicateConnector identifies the top-level boolean relationship in a
// PostgreSQL EXPLAIN predicate. OTHER means ordering/access-path inference is
// unsafe for the retained shape.
type PlanPredicateConnector string

const (
	PlanPredicateSingle PlanPredicateConnector = "SINGLE"
	PlanPredicateAnd    PlanPredicateConnector = "AND"
	PlanPredicateOr     PlanPredicateConnector = "OR"
	PlanPredicateOther  PlanPredicateConnector = "OTHER"
)

// PlanPredicateTerm retains the column and normalized operator required by
// candidate access-path costing. Constant evidence is transient: it may
// calibrate the current statement's cost but must not influence persistent
// index design selection.
type PlanPredicateTerm struct {
	Column       string
	Operator     string
	Kind         PredicateKind
	Value        string
	HasValue     bool
	NumericValue *float64
}

// PlanPredicateShape is a conservative projection of one PostgreSQL EXPLAIN
// Filter/Index Cond expression for transient candidate costing.
type PlanPredicateShape struct {
	Connector PlanPredicateConnector
	Terms     []PlanPredicateTerm
}

// PlanQualifiedColumn identifies one qualified column in a native join
// condition. Unqualified references are intentionally not inferred because a
// plan node can contain multiple relations with the same column name.
type PlanQualifiedColumn struct {
	Qualifier string
	Column    string
}

// PlanJoinEquality is one AST-proven equality between two qualified columns.
type PlanJoinEquality struct {
	Left  PlanQualifiedColumn
	Right PlanQualifiedColumn
}

// ParsePlanPredicateShape parses an EXPLAIN predicate through pg_query. It
// returns OTHER for NOT, mixed boolean nesting, expression operands, and other
// forms that cannot prove B-tree applicability. Scalar constants are retained
// only as current-statement costing evidence.
func ParsePlanPredicateShape(expression string) (PlanPredicateShape, error) {
	if strings.TrimSpace(expression) == "" {
		return PlanPredicateShape{Connector: PlanPredicateOther}, nil
	}
	sqlText := "SELECT 1 WHERE " + expression
	tree, err := pgquery.Parse(sqlText)
	if err != nil {
		return PlanPredicateShape{}, &SyntaxError{Cause: err}
	}
	if len(tree.GetStmts()) != 1 || tree.GetStmts()[0].GetStmt() == nil {
		return PlanPredicateShape{}, fmt.Errorf("parse PostgreSQL plan predicate: expected one SELECT")
	}
	selectStatement := tree.GetStmts()[0].GetStmt().GetSelectStmt()
	if selectStatement == nil || selectStatement.GetWhereClause() == nil {
		return PlanPredicateShape{}, fmt.Errorf("parse PostgreSQL plan predicate: WHERE clause is unavailable")
	}
	where := selectStatement.GetWhereClause()
	if where.GetAExpr() != nil {
		term, ok := planPredicateTerm(sqlText, where.GetAExpr())
		if !ok {
			return PlanPredicateShape{Connector: PlanPredicateOther}, nil
		}
		return PlanPredicateShape{Connector: PlanPredicateSingle, Terms: []PlanPredicateTerm{term}}, nil
	}
	boolean := where.GetBoolExpr()
	if boolean == nil {
		return PlanPredicateShape{Connector: PlanPredicateOther}, nil
	}
	connector := planPredicateConnector(boolean.GetBoolop())
	if connector == PlanPredicateOther {
		return PlanPredicateShape{Connector: PlanPredicateOther}, nil
	}
	terms, ok := collectPlanPredicateTerms(sqlText, where, boolean.GetBoolop())
	if !ok || len(terms) == 0 {
		return PlanPredicateShape{Connector: PlanPredicateOther}, nil
	}
	return PlanPredicateShape{Connector: connector, Terms: terms}, nil
}

// ParsePlanJoinEqualities returns a flat conjunction of qualified column
// equalities. OR, ranges, literals, expressions, and unqualified columns yield
// no result so candidate join paths are never inferred from ambiguous text.
func ParsePlanJoinEqualities(expression string) ([]PlanJoinEquality, error) {
	if strings.TrimSpace(expression) == "" {
		return nil, nil
	}
	sqlText := "SELECT 1 WHERE " + expression
	tree, err := pgquery.Parse(sqlText)
	if err != nil {
		return nil, &SyntaxError{Cause: err}
	}
	if len(tree.GetStmts()) != 1 || tree.GetStmts()[0].GetStmt() == nil {
		return nil, fmt.Errorf("parse PostgreSQL plan join condition: expected one SELECT")
	}
	selectStatement := tree.GetStmts()[0].GetStmt().GetSelectStmt()
	if selectStatement == nil || selectStatement.GetWhereClause() == nil {
		return nil, fmt.Errorf("parse PostgreSQL plan join condition: WHERE clause is unavailable")
	}
	result, ok := collectPlanJoinEqualities(sqlText, selectStatement.GetWhereClause())
	if !ok {
		return nil, nil
	}
	return result, nil
}

// ParsePlanColumnReferences returns simple column references contained in one
// PostgreSQL plan expression. It is used for plan-level index-only coverage;
// expression semantics are not rewritten or evaluated.
func ParsePlanColumnReferences(expression string) ([]PlanQualifiedColumn, error) {
	if strings.TrimSpace(expression) == "" {
		return nil, nil
	}
	sqlText := "SELECT " + expression
	tree, err := pgquery.Parse(sqlText)
	if err != nil {
		return nil, &SyntaxError{Cause: err}
	}
	if len(tree.GetStmts()) != 1 || tree.GetStmts()[0].GetStmt() == nil {
		return nil, fmt.Errorf("parse PostgreSQL plan expression: expected one SELECT")
	}
	selectStatement := tree.GetStmts()[0].GetStmt().GetSelectStmt()
	if selectStatement == nil || len(selectStatement.GetTargetList()) != 1 {
		return nil, fmt.Errorf("parse PostgreSQL plan expression: expected one target")
	}
	target := selectStatement.GetTargetList()[0].GetResTarget()
	if target == nil || target.GetVal() == nil {
		return nil, fmt.Errorf("parse PostgreSQL plan expression: target expression is unavailable")
	}
	result := make([]PlanQualifiedColumn, 0, 2)
	seen := make(map[string]struct{})
	walkConditionMessage(target.GetVal().ProtoReflect(), false, func(message protoreflect.Message, _ bool) {
		column, ok := message.Interface().(*pgquery.ColumnRef)
		if !ok {
			return
		}
		reference, ok := convertColumnReference(sqlText, column)
		if !ok || reference.Column.Value == "" {
			return
		}
		value := PlanQualifiedColumn{Qualifier: reference.Relation.Value, Column: reference.Column.Value}
		key := value.Qualifier + "\x00" + value.Column
		if _, duplicate := seen[key]; duplicate {
			return
		}
		seen[key] = struct{}{}
		result = append(result, value)
	})
	return result, nil
}

// ParsePlanMinMaxExpression recognizes one direct min(column) or max(column)
// expression. It rejects arithmetic, multiple arguments, and other aggregate
// functions so bounded B-tree costing remains semantics-preserving.
func ParsePlanMinMaxExpression(expression string) (string, PlanQualifiedColumn, bool, error) {
	if strings.TrimSpace(expression) == "" {
		return "", PlanQualifiedColumn{}, false, nil
	}
	sqlText := "SELECT " + expression
	tree, err := pgquery.Parse(sqlText)
	if err != nil {
		return "", PlanQualifiedColumn{}, false, &SyntaxError{Cause: err}
	}
	if len(tree.GetStmts()) != 1 || tree.GetStmts()[0].GetStmt() == nil {
		return "", PlanQualifiedColumn{}, false, fmt.Errorf("parse PostgreSQL min/max expression: expected one SELECT")
	}
	selectStatement := tree.GetStmts()[0].GetStmt().GetSelectStmt()
	if selectStatement == nil || len(selectStatement.GetTargetList()) != 1 {
		return "", PlanQualifiedColumn{}, false, nil
	}
	target := selectStatement.GetTargetList()[0].GetResTarget()
	if target == nil || target.GetVal() == nil {
		return "", PlanQualifiedColumn{}, false, nil
	}
	call := target.GetVal().GetFuncCall()
	if call == nil || len(call.GetArgs()) != 1 || len(call.GetFuncname()) == 0 {
		return "", PlanQualifiedColumn{}, false, nil
	}
	name := ""
	for _, part := range call.GetFuncname() {
		if value := part.GetString_(); value != nil {
			name = value.GetSval()
		}
	}
	if name != "min" && name != "max" {
		return "", PlanQualifiedColumn{}, false, nil
	}
	reference, ok := convertColumnReference(sqlText, call.GetArgs()[0].GetColumnRef())
	if !ok || reference.Column.Value == "" {
		return "", PlanQualifiedColumn{}, false, nil
	}
	return name, PlanQualifiedColumn{Qualifier: reference.Relation.Value, Column: reference.Column.Value}, true, nil
}

func collectPlanJoinEqualities(sqlText string, node *pgquery.Node) ([]PlanJoinEquality, bool) {
	if node == nil {
		return nil, false
	}
	if expression := node.GetAExpr(); expression != nil {
		if expression.GetKind() != pgquery.A_Expr_Kind_AEXPR_OP {
			return nil, false
		}
		predicate, ok := convertPredicate(sqlText, expression, 0)
		if !ok || predicate.Operator != "=" || !predicate.ColumnComparison ||
			predicate.Column.Relation.Value == "" || predicate.RightColumn.Relation.Value == "" {
			return nil, false
		}
		return []PlanJoinEquality{{
			Left:  PlanQualifiedColumn{Qualifier: predicate.Column.Relation.Value, Column: predicate.Column.Column.Value},
			Right: PlanQualifiedColumn{Qualifier: predicate.RightColumn.Relation.Value, Column: predicate.RightColumn.Column.Value},
		}}, true
	}
	boolean := node.GetBoolExpr()
	if boolean == nil || boolean.GetBoolop() != pgquery.BoolExprType_AND_EXPR {
		return nil, false
	}
	result := make([]PlanJoinEquality, 0, len(boolean.GetArgs()))
	for _, argument := range boolean.GetArgs() {
		equalities, ok := collectPlanJoinEqualities(sqlText, argument)
		if !ok {
			return nil, false
		}
		result = append(result, equalities...)
	}
	return result, len(result) > 0
}

func collectPlanPredicateTerms(sqlText string, node *pgquery.Node, operator pgquery.BoolExprType) ([]PlanPredicateTerm, bool) {
	if node == nil {
		return nil, false
	}
	if expression := node.GetAExpr(); expression != nil {
		term, ok := planPredicateTerm(sqlText, expression)
		return []PlanPredicateTerm{term}, ok
	}
	boolean := node.GetBoolExpr()
	if boolean == nil || boolean.GetBoolop() != operator {
		return nil, false
	}
	result := make([]PlanPredicateTerm, 0, len(boolean.GetArgs()))
	for _, argument := range boolean.GetArgs() {
		terms, ok := collectPlanPredicateTerms(sqlText, argument, operator)
		if !ok {
			return nil, false
		}
		result = append(result, terms...)
	}
	return result, true
}

func planPredicateTerm(sqlText string, expression *pgquery.A_Expr) (PlanPredicateTerm, bool) {
	predicate, ok := convertPredicate(sqlText, expression, 0)
	if !ok || predicate.ColumnComparison || predicate.NullComparison || predicate.Column.Column.Value == "" {
		return PlanPredicateTerm{}, false
	}
	if predicate.Kind != PredicateEquality && predicate.Kind != PredicateRange {
		return PlanPredicateTerm{}, false
	}
	constant := expression.GetRexpr()
	if _, leftOK := convertColumnReference(sqlText, expression.GetLexpr().GetColumnRef()); !leftOK {
		constant = expression.GetLexpr()
	}
	value, numeric, hasValue := planPredicateConstant(constant)
	return PlanPredicateTerm{
		Column: predicate.Column.Column.Value, Operator: predicate.Operator, Kind: predicate.Kind,
		Value: value, HasValue: hasValue, NumericValue: numeric,
	}, true
}

func planPredicateConstant(node *pgquery.Node) (string, *float64, bool) {
	if node == nil {
		return "", nil, false
	}
	if cast := node.GetTypeCast(); cast != nil {
		return planPredicateConstant(cast.GetArg())
	}
	if constant := node.GetAConst(); constant != nil && !constant.GetIsnull() {
		if integer := constant.GetIval(); integer != nil {
			value := float64(integer.GetIval())
			return strconv.FormatInt(int64(integer.GetIval()), 10), &value, true
		}
		if numeric := constant.GetFval(); numeric != nil {
			text := numeric.GetFval()
			value, err := strconv.ParseFloat(text, 64)
			if err != nil {
				return text, nil, true
			}
			return text, &value, true
		}
		if text := constant.GetSval(); text != nil {
			value := text.GetSval()
			numeric, err := strconv.ParseFloat(value, 64)
			if err != nil {
				return value, nil, true
			}
			return value, &numeric, true
		}
		if boolean := constant.GetBoolval(); boolean != nil {
			return strconv.FormatBool(boolean.GetBoolval()), nil, true
		}
	}
	if expression := node.GetAExpr(); expression != nil && expression.GetLexpr() == nil {
		operator := expressionOperator(expression)
		if operator != "+" && operator != "-" {
			return "", nil, false
		}
		_, numeric, ok := planPredicateConstant(expression.GetRexpr())
		if !ok || numeric == nil {
			return "", nil, false
		}
		value := *numeric
		if operator == "-" {
			value = -value
		}
		return strconv.FormatFloat(value, 'g', -1, 64), &value, true
	}
	return "", nil, false
}

func planPredicateConnector(operator pgquery.BoolExprType) PlanPredicateConnector {
	switch operator {
	case pgquery.BoolExprType_AND_EXPR:
		return PlanPredicateAnd
	case pgquery.BoolExprType_OR_EXPR:
		return PlanPredicateOr
	default:
		return PlanPredicateOther
	}
}
