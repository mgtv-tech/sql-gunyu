package parser

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// PredicateAtom retains one original Boolean leaf. Conditions preserve source
// locations; Comparisons contain only ordinary direct-column comparisons.
// The private immutable AST leaf can supply display text and comparison identity
// on demand; ordinary parsing does not eagerly render or clone it.
type PredicateAtom struct {
	Conditions  []Condition
	Comparisons []Predicate
	Columns     []ColumnReference
	node        *pgquery.Node
}

// PredicateClause preserves the bounded disjunction of conjunctions for one
// WHERE or JOIN ON clause. Complete=false forbids branch-level implication:
// negation, unknown Boolean nodes and expansion limits are not flattened away.
type PredicateClause struct {
	QueryBlockID int
	Clause       string
	Branches     [][]PredicateAtom
	Complete     bool
}

// PredicateClauses returns caller-owned Boolean evidence collected from the
// original AST. It does not reparse SQL, resolve names, or infer index access.
func (statement *Statement) PredicateClauses() []PredicateClause {
	if statement == nil {
		return nil
	}
	result := make([]PredicateClause, len(statement.predicateClauses))
	for i, clause := range statement.predicateClauses {
		result[i] = clause
		result[i].Branches = make([][]PredicateAtom, len(clause.Branches))
		for j, branch := range clause.Branches {
			result[i].Branches[j] = make([]PredicateAtom, len(branch))
			for k, atom := range branch {
				copy := atom
				copy.Conditions = append([]Condition(nil), atom.Conditions...)
				for n := range copy.Conditions {
					copy.Conditions[n].Relations = append([]string(nil), copy.Conditions[n].Relations...)
				}
				copy.Comparisons = append([]Predicate(nil), atom.Comparisons...)
				copy.Columns = append([]ColumnReference(nil), atom.Columns...)
				result[i].Branches[j][k] = copy
			}
		}
	}
	return result
}

func collectPredicateClause(statement *Statement, node *pgquery.Node, clause string, block int) {
	if node == nil {
		return
	}
	const maxBranches, maxAtoms = 64, 256
	var expand func(*pgquery.Node) ([][]PredicateAtom, bool)
	expand = func(node *pgquery.Node) ([][]PredicateAtom, bool) {
		if boolean := node.GetBoolExpr(); boolean != nil {
			if boolean.GetBoolop() != pgquery.BoolExprType_AND_EXPR && boolean.GetBoolop() != pgquery.BoolExprType_OR_EXPR {
				return nil, false
			}
			var result [][]PredicateAtom
			for _, child := range boolean.GetArgs() {
				branches, ok := expand(child)
				if !ok {
					return nil, false
				}
				if len(result) == 0 {
					result = branches
					continue
				}
				if boolean.GetBoolop() == pgquery.BoolExprType_OR_EXPR {
					if len(result)+len(branches) > maxBranches {
						return nil, false
					}
					result = append(result, branches...)
					continue
				}
				if len(result)*len(branches) > maxBranches {
					return nil, false
				}
				var product [][]PredicateAtom
				for _, left := range result {
					for _, right := range branches {
						if len(left)+len(right) > maxAtoms {
							return nil, false
						}
						combined := append(append([]PredicateAtom(nil), left...), right...)
						product = append(product, combined)
					}
				}
				result = product
			}
			return result, len(result) > 0
		}
		// Unsupported leaves remain atoms, preventing consumers from treating
		// absent search keys as proof that the entire predicate is understood.
		atom := PredicateAtom{Conditions: collectConditions(statement.SQL, node, clause, block)}
		walkConditionMessage(node.ProtoReflect(), false, func(message protoreflect.Message, _ bool) {
			if native, ok := message.Interface().(*pgquery.ColumnRef); ok {
				if ref, valid := convertColumnReference(statement.SQL, native); valid {
					ref.QueryBlockID = block
					atom.Columns = append(atom.Columns, ref)
				}
			}
		})
		if expression := node.GetAExpr(); expression != nil {
			if predicate, ok := convertPredicate(statement.SQL, expression, block); ok {
				atom.Comparisons = []Predicate{predicate}
			}
		}
		if node.GetAExpr() != nil || node.GetNullTest() != nil || node.GetBooleanTest() != nil {
			atom.node = node
		}
		return [][]PredicateAtom{{atom}}, true
	}
	branches, complete := expand(node)
	statement.predicateClauses = append(statement.predicateClauses, PredicateClause{QueryBlockID: block, Clause: clause, Branches: branches, Complete: complete})
}

// ExpressionSQL renders the original PostgreSQL leaf for display only. It is
// neither an executable rewrite nor proof of predicate pushdown.
func (atom PredicateAtom) ExpressionSQL() string {
	if atom.node == nil {
		return ""
	}
	tree := &pgquery.ParseResult{Stmts: []*pgquery.RawStmt{{Stmt: &pgquery.Node{Node: &pgquery.Node_SelectStmt{SelectStmt: &pgquery.SelectStmt{TargetList: []*pgquery.Node{{Node: &pgquery.Node_ResTarget{ResTarget: &pgquery.ResTarget{Val: atom.node}}}}}}}}}}
	if rendered, err := pgquery.Deparse(tree); err == nil {
		return strings.TrimPrefix(rendered, "SELECT ")
	}
	return ""
}

// Identity excludes source positions. Removing column qualifiers is safe only
// when the consumer separately proves that every column belongs to one bound
// relation occurrence. The private original node is never mutated.
func (atom PredicateAtom) Identity(unqualified bool) string {
	if atom.node == nil {
		return ""
	}
	return predicateNodeIdentity(atom.node, unqualified)
}

func predicateNodeIdentity(node *pgquery.Node, unqualified bool) string {
	copy := proto.Clone(node).(*pgquery.Node)
	walkNode(copy, func(message protoreflect.Message) {
		if wrapper, ok := message.Interface().(*pgquery.Node); ok {
			if cast := wrapper.GetTypeCast(); cast != nil && cast.GetArg().GetAConst().GetSval() != nil {
				names := cast.GetTypeName().GetNames()
				if (len(names) == 1 && names[0].GetString_().GetSval() == "text") || (len(names) == 2 && names[0].GetString_().GetSval() == "pg_catalog" && names[1].GetString_().GetSval() == "text") {
					wrapper.Node = cast.GetArg().Node
				}
			}
		}
		if expression, ok := message.Interface().(*pgquery.A_Expr); ok && (expression.Kind == pgquery.A_Expr_Kind_AEXPR_LIKE || expression.Kind == pgquery.A_Expr_Kind_AEXPR_ILIKE) {
			// PostgreSQL EXPLAIN spells built-in LIKE/ILIKE as ~~ / ~~*. The
			// parsed operator name is already identical; only the syntax tag differs.
			expression.Kind = pgquery.A_Expr_Kind_AEXPR_OP
		}
		if field := message.Descriptor().Fields().ByName("location"); field != nil {
			message.Clear(field)
		}
		if unqualified {
			if column, ok := message.Interface().(*pgquery.ColumnRef); ok && len(column.Fields) > 1 {
				column.Fields = column.Fields[len(column.Fields)-1:]
			}
		}
	})
	data, err := (proto.MarshalOptions{Deterministic: true}).Marshal(copy)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
