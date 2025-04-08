package helper

import (
	"strconv"
	"strings"

	"github.com/pingcap/tidb/pkg/parser/ast"
)

func evalStringFunctionConcat(expr *ast.FuncCallExpr) interface{} {
	var result string
	for _, arg := range expr.Args {
		result += interfaceToString(EvalStringExprNode(arg))
	}
	return result
}

func evalStringFunctionLower(expr *ast.FuncCallExpr) interface{} {
	if len(expr.Args) != 1 {
		return ""
	}

	return strings.ToLower(interfaceToString(EvalStringExprNode(expr.Args[0])))
}

func evalStringFunctionUpper(expr *ast.FuncCallExpr) interface{} {
	if len(expr.Args) != 1 {
		return ""
	}

	return strings.ToUpper(interfaceToString(EvalStringExprNode(expr.Args[0])))
}

func evalStringFunctionSubStr(expr *ast.FuncCallExpr) interface{} {
	if len(expr.Args) < 2 {
		return ""
	}

	var length int64
	str := interfaceToString(EvalStringExprNode(expr.Args[0]))
	if str == "" {
		return ""
	}

	pos := interfaceToInt64(EvalStringExprNode(expr.Args[1]), 0)

	if len(expr.Args) == 3 {
		length = interfaceToInt64(EvalStringExprNode(expr.Args[2]), 0)
	} else {
		length = int64(len(str))
	}
	return MysqlSubstring(str, pos, length)
}

func evalStringFunctionLength(expr *ast.FuncCallExpr) interface{} {
	if len(expr.Args) != 1 {
		return 0
	}
	return int64(len(interfaceToString(EvalStringExprNode(expr.Args[0]))))
}

func evalStringFunctionLeft(expr *ast.FuncCallExpr) interface{} {
	if len(expr.Args) != 2 {
		return ""
	}

	str := interfaceToString(EvalStringExprNode(expr.Args[0]))
	if str == "" {
		return ""
	}
	left := interfaceToInt64(EvalStringExprNode(expr.Args[1]), 0)
	if left > int64(len(str)) {
		return ""
	}

	leftLength := int(left)
	if strLength := len(str); leftLength > strLength {
		leftLength = strLength
	} else if leftLength < 0 {
		leftLength = 0
	}

	return str[:leftLength]
}

func evalIntFunction(expr *ast.FuncCallExpr) interface{} {
	switch expr.FnName.L {
	case "abs":
		if len(expr.Args) != 1 {
			return 0
		}
		switch pa := expr.Args[0].(type) {
		case ast.ValueExpr:
			return interfaceToInt64(pa.GetDatumString(), 0)
		case *ast.FuncCallExpr:
			return evalIntFunction(pa)
		}
	}
	return 0
}

func MysqlSubstring(str string, pos int64, length int64) string {
	byteLen := int64(len(str))
	if pos < 0 {
		pos += byteLen
	} else {
		pos--
	}
	if pos > byteLen || pos < 0 {
		pos = byteLen
	}
	end := pos + length
	if end < pos {
		return ""
	} else if end < byteLen {
		return str[pos:end]
	}
	return str[pos:]
}

func interfaceToString(res interface{}) string {
	if res == nil {
		return ""
	}
	switch res.(type) {
	case string:
		return res.(string)
	case []byte:
		return string(res.([]byte))
	case int64:
		return strconv.FormatInt(res.(int64), 10)
	}
	return ""
}

func evalStringFunctionReverse(expr *ast.FuncCallExpr) interface{} {
	if len(expr.Args) != 1 {
		return ""
	}
	return reverseBytes([]byte(interfaceToString(EvalStringExprNode(expr.Args[0]))))
}

func reverseBytes(origin []byte) []byte {
	for i, length := 0, len(origin); i < length/2; i++ {
		origin[i], origin[length-i-1] = origin[length-i-1], origin[i]
	}
	return origin
}

func evalStringFunctionReplace(expr *ast.FuncCallExpr) interface{} {
	if len(expr.Args) != 3 {
		return ""
	}

	str := interfaceToString(EvalStringExprNode(expr.Args[0]))
	old := interfaceToString(EvalStringExprNode(expr.Args[1]))
	new := interfaceToString(EvalStringExprNode(expr.Args[2]))

	if str == "" || old == "" || new == "" {
		return ""
	}
	return strings.ReplaceAll(str, old, new)
}

func evalStringFunctionLocate(expr *ast.FuncCallExpr) interface{} {
	if len(expr.Args) < 2 {
		return 0
	}

	subStr := interfaceToString(EvalStringExprNode(expr.Args[0]))
	str := interfaceToString(EvalStringExprNode(expr.Args[1]))

	var pos int64
	if len(expr.Args) == 3 {
		pos = interfaceToInt64(EvalStringExprNode(expr.Args[2]), 0)
		pos--
	}

	subStrLen := len(subStr)
	if pos < 0 || pos > int64(len(str)-subStrLen) {
		return 0
	} else if subStrLen == 0 {
		return pos + 1
	}
	slice := str[pos:]
	idx := strings.Index(slice, subStr)
	if idx != -1 {
		return pos + int64(idx) + 1
	}
	return 0
}

func evalStringFunctionTrim(expr *ast.FuncCallExpr) interface{} {
	// @TODO
	return ""
}

func evalStringFunctionPad(expr *ast.FuncCallExpr) interface{} {
	// @TODO
	return ""
}

func evalStringFunctionChar(expr *ast.FuncCallExpr) interface{} {
	// @TODO
	return ""
}

func evalStringFunctionFormat(expr *ast.FuncCallExpr) interface{} {
	// @TODO
	return ""
}

///
///
///
///

func interfaceToInt64(res interface{}, defaultValue int64) int64 {
	if res == nil {
		return defaultValue
	}
	switch res.(type) {
	case int64:
		return res.(int64)
	case string:
		if i, err := strconv.ParseInt(res.(string), 10, 64); err == nil {
			return i
		}
	}
	return defaultValue
}
