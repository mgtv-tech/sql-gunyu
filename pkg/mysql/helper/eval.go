package helper

import (
	"github.com/pingcap/tidb/pkg/parser/ast"
)

var evalFunctionMap = map[string]func(expr *ast.FuncCallExpr) interface{}{}

func init() {
	evalFunctionMap = map[string]func(expr *ast.FuncCallExpr) interface{}{
		"concat":    evalStringFunctionConcat,
		"lower":     evalStringFunctionLower,
		"upper":     evalStringFunctionUpper,
		"substr":    evalStringFunctionSubStr,
		"substring": evalStringFunctionSubStr,
		"length":    evalStringFunctionLength,
		"reverse":   evalStringFunctionReverse,
		"replace":   evalStringFunctionReplace,
		"locate":    evalStringFunctionLocate,
		"trim":      evalStringFunctionTrim,
		"ltrim":     evalStringFunctionTrim,
		"rtrim":     evalStringFunctionTrim,
		"lpad":      evalStringFunctionPad,
		"rpad":      evalStringFunctionPad,
		"char":      evalStringFunctionChar,
		"format":    evalStringFunctionFormat,
	}
}

func EvalFunction(expr *ast.FuncCallExpr) interface{} {
	if executor, ok := evalFunctionMap[expr.FnName.L]; ok {
		return executor(expr)
	}
	return nil
}

func EvalStringExprNode(node ast.ExprNode) string {
	switch pa := node.(type) {
	case ast.ValueExpr:
		return pa.GetDatumString()
	case *ast.FuncCallExpr:
		return interfaceToString(EvalFunction(pa))
	}
	return ""
}
