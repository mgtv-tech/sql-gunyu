package cost

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// accessExpressionFingerprint serializes supported predicate syntax without
// following binding back-references or using ExprNode.Format (a no-op). Unknown
// syntax disables access caching rather than sharing a partial semantic key.
func accessExpressionFingerprint(expr parser.ExprNode) (string, bool) {
	supported := true
	remaining := 4096
	var visit func(parser.ExprNode, int) any
	visit = func(node parser.ExprNode, depth int) any {
		if node == nil || !supported {
			return nil
		}
		remaining--
		if remaining < 0 || depth > 256 {
			supported = false
			return nil
		}
		child := func(n parser.ExprNode) any { return visit(n, depth+1) }
		switch e := node.(type) {
		case *parser.ValueExpr:
			return []any{"value", fmt.Sprintf("%T", e.GetValue()), e.GetValue()}
		case *parser.ColumnNameExpr:
			if e.Name == nil {
				supported = false
				return nil
			}
			c := e.Name
			return []any{"column", c.GetSchemaNameL(), c.GetOriginalTableNameL(), c.GetResolvedPhysicalTableNameL(), c.GetColumnNameL()}
		case *parser.ParenthesesExpr:
			return child(e.Expr)
		case *parser.BinaryOperationExpr:
			return []any{"binary", e.Op, child(e.L), child(e.R)}
		case *parser.UnaryOperationExpr:
			return []any{"unary", e.Op, child(e.V)}
		case *parser.BetweenExpr:
			return []any{"between", e.Not, child(e.Expr), child(e.Left), child(e.Right)}
		case *parser.PatternInExpr:
			if e.Sel != nil {
				supported = false
				return nil
			}
			values := []any{"in", e.Not, child(e.Expr)}
			for _, item := range e.List {
				values = append(values, child(item))
				if !supported {
					return nil
				}
			}
			return values
		case *parser.PatternLikeOrIlikeExpr:
			return []any{"like", e.Not, e.IsLike, e.Escape, child(e.Expr), child(e.Pattern)}
		case *parser.PatternRegexpExpr:
			return []any{"regexp", e.Not, child(e.Expr), child(e.Pattern)}
		case *parser.IsNullExpr:
			return []any{"null", e.Not, child(e.Expr)}
		case *parser.IsTruthExpr:
			return []any{"truth", e.Not, e.True, child(e.Expr)}
		case *parser.FuncCallExpr:
			values := []any{"function", e.Schema.L, e.FnName.L, e.Tp}
			for _, arg := range e.Args {
				values = append(values, child(arg))
				if !supported {
					return nil
				}
			}
			return values
		case *parser.SetCollationExpr:
			return []any{"collation", e.Collate, child(e.Expr)}
		default:
			supported = false
			return nil
		}
	}
	value := visit(expr, 0)
	if !supported {
		return "", false
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", false
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), true
}
