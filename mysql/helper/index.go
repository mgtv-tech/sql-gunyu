package helper

import "github.com/pingcap/tidb/pkg/parser/opcode"

func NoUseIndexUnaryOperator(op opcode.Op) bool {
	return op == opcode.Plus || op == opcode.Minus
}

func NoUseIndexBinaryOperator(op opcode.Op) bool {
	return op == opcode.NE ||
		op == opcode.Plus || op == opcode.Minus ||
		op == opcode.Mod ||
		op == opcode.Div || op == opcode.Mul ||
		op == opcode.IntDiv
}
