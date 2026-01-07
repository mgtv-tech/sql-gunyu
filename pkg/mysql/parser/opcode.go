package parser

import (
	"io"
)

// Op is opcode type.
type Op int

// List operators.
const (
	OpLogicAnd Op = iota + 1
	OpLeftShift
	OpRightShift
	OpLogicOr
	OpGE
	OpLE
	OpEQ
	OpNE
	OpLT
	OpGT
	OpPlus
	OpMinus
	OpAnd
	OpOr
	OpMod
	OpXor
	OpDiv
	OpMul
	OpNot
	OpNot2
	OpBitNeg
	OpIntDiv
	OpLogicXor
	OpNullEQ
	OpIn
	OpLike
	OpCase
	OpRegexp
	OpIsNull
	OpIsTruth
	OpIsFalsity
)

var ops = [...]struct {
	name      string
	literal   string
	isKeyword bool
}{
	OpLogicAnd: {
		name:      "and",
		literal:   "AND",
		isKeyword: true,
	},
	OpLogicOr: {
		name:      "or",
		literal:   "OR",
		isKeyword: true,
	},
	OpLogicXor: {
		name:      "xor",
		literal:   "XOR",
		isKeyword: true,
	},
	OpLeftShift: {
		name:      "leftshift",
		literal:   "<<",
		isKeyword: false,
	},
	OpRightShift: {
		name:      "rightshift",
		literal:   ">>",
		isKeyword: false,
	},
	OpGE: {
		name:      "ge",
		literal:   ">=",
		isKeyword: false,
	},
	OpLE: {
		name:      "le",
		literal:   "<=",
		isKeyword: false,
	},
	OpEQ: {
		name:      "eq",
		literal:   "=",
		isKeyword: false,
	},
	OpNE: {
		name:      "ne",
		literal:   "!=",
		isKeyword: false,
	},
	OpLT: {
		name:      "lt",
		literal:   "<",
		isKeyword: false,
	},
	OpGT: {
		name:      "gt",
		literal:   ">",
		isKeyword: false,
	},
	OpPlus: {
		name:      "plus",
		literal:   "+",
		isKeyword: false,
	},
	OpMinus: {
		name:      "minus",
		literal:   "-",
		isKeyword: false,
	},
	OpAnd: {
		name:      "bitand",
		literal:   "&",
		isKeyword: false,
	},
	OpOr: {
		name:      "bitor",
		literal:   "|",
		isKeyword: false,
	},
	OpMod: {
		name:      "mod",
		literal:   "%",
		isKeyword: false,
	},
	OpXor: {
		name:      "bitxor",
		literal:   "^",
		isKeyword: false,
	},
	OpDiv: {
		name:      "div",
		literal:   "/",
		isKeyword: false,
	},
	OpMul: {
		name:      "mul",
		literal:   "*",
		isKeyword: false,
	},
	OpNot: {
		name:      "not",
		literal:   "not ",
		isKeyword: true,
	},
	OpNot2: {
		name:      "!",
		literal:   "!",
		isKeyword: false,
	},
	OpBitNeg: {
		name:      "bitneg",
		literal:   "~",
		isKeyword: false,
	},
	OpIntDiv: {
		name:      "intdiv",
		literal:   "DIV",
		isKeyword: true,
	},
	OpNullEQ: {
		name:      "nulleq",
		literal:   "<=>",
		isKeyword: false,
	},
	OpIn: {
		name:      "in",
		literal:   "IN",
		isKeyword: true,
	},
	OpLike: {
		name:      "like",
		literal:   "LIKE",
		isKeyword: true,
	},
	OpCase: {
		name:      "case",
		literal:   "CASE",
		isKeyword: true,
	},
	OpRegexp: {
		name:      "regexp",
		literal:   "REGEXP",
		isKeyword: true,
	},
	OpIsNull: {
		name:      "isnull",
		literal:   "IS NULL",
		isKeyword: true,
	},
	OpIsTruth: {
		name:      "istrue",
		literal:   "IS TRUE",
		isKeyword: true,
	},
	OpIsFalsity: {
		name:      "isfalse",
		literal:   "IS FALSE",
		isKeyword: true,
	},
}

// String implements Stringer interface.
func (o Op) String() string {
	if int(o) >= len(ops) {
		return ""
	}
	return ops[o].name
}

// Format the Op into a Writer.
func (o Op) Format(w io.Writer) {
	if int(o) >= len(ops) {
		return
	}
	io.WriteString(w, ops[o].literal)
}

// IsKeyword returns whether the operator is a keyword.
func (o Op) IsKeyword() bool {
	if int(o) >= len(ops) {
		return false
	}
	return ops[o].isKeyword
}

// Literal returns the literal string of the operator.
func (o Op) Literal() string {
	if int(o) >= len(ops) {
		return ""
	}
	return ops[o].literal
}
