package explain

import (
	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// DNF (Disjunctive Normal Form) 相关数据结构和转换逻辑
//
// DNF 是析取范式，形如: (A1 AND A2 AND ...) OR (B1 AND B2 AND ...) OR ...
// 每个 AND 组称为一个 Conjunct（合取子句）
//
// MySQL 的 range optimizer 使用类似的方法处理 WHERE 条件：
// 1. 将表达式转换为 DNF
// 2. 对每个 Conjunct 整体匹配复合索引
// 3. 对多个 Conjuncts (OR 连接) 考虑 Index Merge Union

const (
	// MaxConjuncts 防止 DNF 转换导致的组合爆炸
	// 例如: (a OR b) AND (c OR d) AND (e OR f) 会产生 2^3 = 8 个 conjuncts
	MaxConjuncts = 64

	// MaxDNFDepth 最大递归深度
	MaxDNFDepth = 20
)

// Conjunct 合取子句 - AND 连接的条件组
//
// 表示 WHERE 子句中由 AND 连接的一组条件，是复合索引匹配的基本单位
// 例如: a = 1 AND b = 2 AND c > 10 形成一个 Conjunct
type Conjunct struct {
	// Conditions 所有原始条件表达式
	Conditions []parser.ExprNode

	// OtherConditions 其他不可索引的条件
	// 如函数表达式、NOT 表达式等
	OtherConditions *collections.Slice[parser.ExprNode]

	OpConditions *collections.Slice[*OpCondition]
}

func (c *Conjunct) GetEqCondsByCol(tableL, columnL string) []*OpCondition {
	return c.getOpCondition(tableL, columnL, OpConditionCodeEq)
}

func (c *Conjunct) GetEqConds() []*OpCondition {
	return c.getOpCondition("", "", OpConditionCodeEq)
}

func (c *Conjunct) getOpCondition(tableL, columnL string, code OpConditionCode) []*OpCondition {
	var conds []*OpCondition
	for _, cond := range c.OpConditions.Data() {
		if (cond.RealTableL != "" && tableL != "" && cond.RealTableL != tableL) || (columnL != "" && cond.ColumnL != columnL) || cond.Code != code {
			continue
		}
		conds = append(conds, cond)
	}
	return conds
}

func (c *Conjunct) GetRangeCondsByCol(tableL, columnL string) []*OpCondition {
	return c.getOpCondition(tableL, columnL, OpConditionCodeRange)
}

func (c *Conjunct) GetInCondsByCol(tableL, columnL string) []*OpCondition {
	return c.getOpCondition(tableL, columnL, OpConditionCodeIn)
}

func (c *Conjunct) GetLikeCondsByCol(tableL, columnL string) []*OpCondition {
	return c.getOpCondition(tableL, columnL, OpConditionCodeLike)
}

func (c *Conjunct) AppendCondition(cond *OpCondition) {
	c.OpConditions.Append(cond)
}

func (c *Conjunct) Clone() *Conjunct {
	cloned := &Conjunct{
		Conditions:      make([]parser.ExprNode, len(c.Conditions)),
		OtherConditions: collections.NewSlice[parser.ExprNode](),
		OpConditions:    collections.NewSlice[*OpCondition](),
	}

	copy(cloned.Conditions, c.Conditions)
	for _, cond := range c.OpConditions.Data() {
		if cond == nil {
			cloned.OpConditions.Append(nil)
			continue
		}
		cloned.OpConditions.Append(cond.Clone())
	}
	for _, cond := range c.OtherConditions.Data() {
		cloned.OtherConditions.Append(cond)
	}

	return cloned
}

// DNFResult 析取范式结果
type DNFResult struct {
	// Conjuncts OR 连接的多个合取子句（没有包含函数操作的列）
	Conjuncts []*Conjunct

	// IsSimpleAnd 是否为简单 AND 表达式（单一 conjunct）
	// 为 true 时无需考虑 Index Merge
	IsSimpleAnd bool

	// Overflow 是否超出 MaxConjuncts 限制
	// 为 true 时应回退到原有逻辑或全表扫描
	Overflow bool

	// OriginalExpr 原始表达式（用于回退）
	OriginalExpr parser.ExprNode
}

func (dnf *DNFResult) AppendCondition(cond *OpCondition) {
	if len(dnf.Conjuncts) == 0 {
		dnf.Conjuncts = append(dnf.Conjuncts, NewConjunct())
	}
	for _, conj := range dnf.Conjuncts {
		conj.AppendCondition(cond)
	}
}

func (dnf *DNFResult) Clone() *DNFResult {
	cloned := &DNFResult{
		Conjuncts:    make([]*Conjunct, len(dnf.Conjuncts)),
		IsSimpleAnd:  dnf.IsSimpleAnd,
		Overflow:     dnf.Overflow,
		OriginalExpr: dnf.OriginalExpr,
	}
	for i, conj := range dnf.Conjuncts {
		cloned.Conjuncts[i] = conj.Clone()
	}
	return cloned
}

// NewConjunct 创建空的 Conjunct
func NewConjunct() *Conjunct {
	return &Conjunct{
		Conditions:      make([]parser.ExprNode, 0),
		OtherConditions: collections.NewSlice[parser.ExprNode](),
		OpConditions:    collections.NewSlice[*OpCondition](),
	}
}

// OpCondition
type OpCondition struct {
	SchemaL    string
	ColumnL    string
	TableL     string
	RealTableL string // 真实表名（小写），当 TableL 是别名时存储对应的真实表名
	Op         parser.Op
	Code       OpConditionCode
	Value      any
	Expr       parser.ExprNode
	Pushdown   bool
}

type OpConditionCode int

const (
	OpConditionCodeEq OpConditionCode = iota
	OpConditionCodeIn
	OpConditionCodeRange
	OpConditionCodeLike
	OpConditionCodeLikeWild // 前缀通配符 LIKE（如 '%paid%'），无法用于索引前缀扫描
	OpConditionCodeOther
)

func (c *OpCondition) Clone() *OpCondition {
	return &OpCondition{
		SchemaL:    c.SchemaL,
		ColumnL:    c.ColumnL,
		TableL:     c.TableL,
		RealTableL: c.RealTableL,
		Op:         c.Op,
		Code:       c.Code,
		Value:      c.Value,
		Expr:       c.Expr,
		Pushdown:   c.Pushdown,
	}
}

// getAllEqualityConditions extracts all equality conditions from an AND expression tree
// Returns a map of columnL -> equalityCondition
//
// For expression: a = 1 AND b = 2 AND c > 3
// Returns: {a: {ColumnL: "a", Value: 1}, b: {ColumnL: "b", Value: 2}}
//
// This is used to determine how many prefix columns of a composite index can be used.
// 用于确定复合索引能使用多少前缀列
func GetAllEqualityConditions(expr parser.ExprNode) map[string]*OpCondition {
	conditions := make(map[string]*OpCondition)
	getAllEqualityConditionsInternal(expr, conditions)
	return conditions
}

func getAllEqualityConditionsInternal(expr parser.ExprNode, conditions map[string]*OpCondition) {
	if expr == nil {
		return
	}

	switch e := expr.(type) {
	case *parser.BinaryOperationExpr:
		if e.Op == parser.OpEQ {
			// Check left side for column, right side for value
			schemaL, tableL, colNameL := parser.ExtractColumnSchemaTableNameL(e.L)
			if colNameL != "" {
				val := parser.ExtractValueFromExpr(e.R)
				if val != nil {
					conditions[colNameL] = &OpCondition{
						SchemaL: schemaL,
						ColumnL: colNameL,
						TableL:  tableL,
						Value:   val,
						Op:      parser.OpEQ,
					}
					return
				}
			}
			// Check right side for column, left side for value
			schemaL, tableL, colNameL = parser.ExtractColumnSchemaTableNameL(e.R)
			if colNameL != "" {
				val := parser.ExtractValueFromExpr(e.L)
				if val != nil {
					conditions[colNameL] = &OpCondition{
						SchemaL: schemaL,
						ColumnL: colNameL,
						TableL:  tableL,
						Value:   val,
						Op:      parser.OpEQ,
					}
					return
				}
			}
		}
		if e.Op == parser.OpLogicAnd {
			getAllEqualityConditionsInternal(e.L, conditions)
			getAllEqualityConditionsInternal(e.R, conditions)
		}

	case *parser.ParenthesesExpr:
		getAllEqualityConditionsInternal(e.Expr, conditions)
	}
}

// ConvertToDNF 将 WHERE 表达式转换为析取范式 (DNF)
//
// 转换规则：
//   - OR 表达式：合并两边的 conjuncts
//   - AND 表达式：如果子树包含 OR，应用分配律；否则合并到同一 conjunct
//   - 叶子节点：创建单条件的 conjunct
//
// 分配律示例：
//
//	A AND (B OR C) → (A AND B) OR (A AND C)
//
// 限制：
//   - 最多 MaxConjuncts 个 conjuncts，超出则标记 Overflow
//   - 最多 MaxDNFDepth 层递归深度
func ConvertToDNF(expr parser.ExprNode) *DNFResult {
	if expr == nil {
		return &DNFResult{
			Conjuncts:   []*Conjunct{NewConjunct()},
			IsSimpleAnd: true,
		}
	}

	result := convertToDNFInternal(expr, 0)
	result.OriginalExpr = expr

	// 判断是否为简单 AND（单一 conjunct）
	result.IsSimpleAnd = len(result.Conjuncts) == 1

	return result
}

// convertToDNFInternal 递归转换实现
func convertToDNFInternal(expr parser.ExprNode, depth int) *DNFResult {
	// 深度限制检查
	if depth > MaxDNFDepth {
		return &DNFResult{
			Conjuncts: []*Conjunct{singleConditionConjunct(expr)},
			Overflow:  true,
		}
	}

	if expr == nil {
		return &DNFResult{
			Conjuncts: []*Conjunct{NewConjunct()},
		}
	}

	// 处理括号表达式
	if paren, ok := expr.(*parser.ParenthesesExpr); ok {
		return convertToDNFInternal(paren.Expr, depth)
	}

	// 处理二元操作表达式
	if binOp, ok := expr.(*parser.BinaryOperationExpr); ok {
		switch binOp.Op {
		case parser.OpLogicOr:
			return convertOrToDNF(binOp, depth)
		case parser.OpLogicAnd:
			return convertAndToDNF(binOp, depth)
		}
	}

	// 叶子节点：创建单条件 conjunct
	return &DNFResult{
		Conjuncts: []*Conjunct{singleConditionConjunct(expr)},
	}
}

// convertOrToDNF 处理 OR 表达式
// 直接合并左右两边的 conjuncts
func convertOrToDNF(binOp *parser.BinaryOperationExpr, depth int) *DNFResult {
	leftResult := convertToDNFInternal(binOp.L, depth+1)
	rightResult := convertToDNFInternal(binOp.R, depth+1)

	// 检查溢出
	if leftResult.Overflow || rightResult.Overflow {
		return &DNFResult{
			Conjuncts: append(leftResult.Conjuncts, rightResult.Conjuncts...),
			Overflow:  true,
		}
	}

	totalConjuncts := len(leftResult.Conjuncts) + len(rightResult.Conjuncts)
	if totalConjuncts > MaxConjuncts {
		return &DNFResult{
			Conjuncts: append(leftResult.Conjuncts, rightResult.Conjuncts...),
			Overflow:  true,
		}
	}

	return &DNFResult{
		Conjuncts: append(leftResult.Conjuncts, rightResult.Conjuncts...),
	}
}

// convertAndToDNF 处理 AND 表达式
// 如果两边都不包含 OR，直接合并；否则应用分配律
func convertAndToDNF(binOp *parser.BinaryOperationExpr, depth int) *DNFResult {
	leftResult := convertToDNFInternal(binOp.L, depth+1)
	rightResult := convertToDNFInternal(binOp.R, depth+1)

	// 检查溢出
	if leftResult.Overflow || rightResult.Overflow {
		// 简单合并，标记溢出
		merged := mergeConjuncts(leftResult.Conjuncts[0], rightResult.Conjuncts[0])
		return &DNFResult{
			Conjuncts: []*Conjunct{merged},
			Overflow:  true,
		}
	}

	// 如果两边都是单一 conjunct，直接合并
	if len(leftResult.Conjuncts) == 1 && len(rightResult.Conjuncts) == 1 {
		merged := mergeConjuncts(leftResult.Conjuncts[0], rightResult.Conjuncts[0])
		return &DNFResult{
			Conjuncts: []*Conjunct{merged},
		}
	}

	// 应用分配律：(A OR B) AND (C OR D) = (A AND C) OR (A AND D) OR (B AND C) OR (B AND D)
	return distributeAndOverOr(leftResult, rightResult)
}

// distributeAndOverOr 实现分配律
// (A1 OR A2 OR ...) AND (B1 OR B2 OR ...) = (A1 AND B1) OR (A1 AND B2) OR ... OR (A2 AND B1) OR ...
func distributeAndOverOr(left, right *DNFResult) *DNFResult {
	expectedSize := len(left.Conjuncts) * len(right.Conjuncts)

	// 检查组合爆炸
	if expectedSize > MaxConjuncts {
		// 取各自最优的 conjunct 合并（启发式策略）
		bestLeft := left.Conjuncts[0]
		bestRight := right.Conjuncts[0]
		merged := mergeConjuncts(bestLeft, bestRight)
		return &DNFResult{
			Conjuncts: []*Conjunct{merged},
			Overflow:  true,
		}
	}

	// 计算笛卡尔积
	result := make([]*Conjunct, 0, expectedSize)
	for _, leftConj := range left.Conjuncts {
		for _, rightConj := range right.Conjuncts {
			merged := mergeConjuncts(leftConj, rightConj)
			result = append(result, merged)
		}
	}

	return &DNFResult{
		Conjuncts: result,
	}
}

// mergeConjuncts 合并两个 conjuncts（用于 AND 操作）
func mergeConjuncts(a, b *Conjunct) *Conjunct {
	merged := NewConjunct()

	// 合并条件列表
	merged.Conditions = append(merged.Conditions, a.Conditions...)
	merged.Conditions = append(merged.Conditions, b.Conditions...)

	// 合并其他条件
	merged.OtherConditions.AppendSlice(a.OtherConditions)
	merged.OtherConditions.AppendSlice(b.OtherConditions)

	merged.OpConditions.AppendSlice(a.OpConditions)
	merged.OpConditions.AppendSlice(b.OpConditions)

	return merged
}

// singleConditionConjunct 为单个条件创建 conjunct
func singleConditionConjunct(expr parser.ExprNode) *Conjunct {
	conj := NewConjunct()
	classifyCondition(expr, conj)
	return conj
}

func binaryOpConvert(opExpr *parser.BinaryOperationExpr) *OpCondition {
	schemaL, tableL, colL := parser.ExtractColumnSchemaTableNameL(opExpr.L)
	if colL != "" {
		val := parser.ExtractValueFromExpr(opExpr.R)
		return &OpCondition{
			SchemaL: schemaL,
			ColumnL: colL,
			TableL:  tableL,
			Value:   val,
			Op:      opExpr.Op,
			Expr:    opExpr,
		}
	}
	schemaL, tableL, colL = parser.ExtractColumnSchemaTableNameL(opExpr.R)
	if colL != "" {
		val := parser.ExtractValueFromExpr(opExpr.L)
		return &OpCondition{
			SchemaL: schemaL,
			ColumnL: colL,
			TableL:  tableL,
			Value:   val,
			Op:      opExpr.Op,
			Expr:    opExpr,
		}
	}

	return nil
}

// classifyCondition 分类条件并添加到 conjunct
func classifyCondition(expr parser.ExprNode, conj *Conjunct) {
	if expr == nil {
		return
	}

	// 添加到原始条件列表
	conj.Conditions = append(conj.Conditions, expr)

	switch e := expr.(type) {
	case *parser.ParenthesesExpr:
		// 递归处理括号内的表达式，但不重复添加到 Conditions
		conj.Conditions = conj.Conditions[:len(conj.Conditions)-1]
		classifyCondition(e.Expr, conj)

	case *parser.BinaryOperationExpr:
		condition := binaryOpConvert(e)
		if condition == nil {
			// 无法识别的等值条件
			conj.OtherConditions.Append(expr)
			return
		}
		switch e.Op {
		case parser.OpEQ:
			condition.Code = OpConditionCodeEq
			conj.OpConditions.Append(condition)
		case parser.OpGT, parser.OpGE, parser.OpLT, parser.OpLE:
			condition.Code = OpConditionCodeRange
			conj.OpConditions.Append(condition)
		case parser.OpLogicAnd:
			// AND 表达式：递归分类两边
			conj.Conditions = conj.Conditions[:len(conj.Conditions)-1]
			classifyCondition(e.L, conj)
			classifyCondition(e.R, conj)
		default:
			// 其他操作符
			conj.OtherConditions.Append(expr)
		}

	case *parser.PatternInExpr:
		if !e.Not {
			schemaL, tableL, colL := parser.ExtractColumnSchemaTableNameL(e.Expr)
			if colL != "" {
				var values []any
				for _, item := range e.List {
					if val := parser.ExtractValueFromExpr(item); val != nil {
						values = append(values, val)
					}
				}
				opCond := &OpCondition{
					SchemaL: schemaL,
					ColumnL: colL,
					TableL:  tableL,
					Value:   values,
					Op:      parser.OpIn,
					Code:    OpConditionCodeIn,
					Expr:    e,
				}
				conj.OpConditions.Append(opCond)
				return
			}
		}
		conj.OtherConditions.Append(expr)

	case *parser.BetweenExpr:
		if !e.Not {
			schemaL, tableL, colL := parser.ExtractColumnSchemaTableNameL(e.Expr)
			if colL != "" {
				valLeft := parser.ExtractValueFromExpr(e.Left)
				valRight := parser.ExtractValueFromExpr(e.Right)
				if valLeft != nil && valRight != nil {
					opCondL := &OpCondition{
						SchemaL: schemaL,
						ColumnL: colL,
						TableL:  tableL,
						Value:   valLeft,
						Op:      parser.OpGE,
						Code:    OpConditionCodeRange,
						Expr:    e, // @TODO
					}
					conj.OpConditions.Append(opCondL)

					opCondR := &OpCondition{
						SchemaL: schemaL,
						ColumnL: colL,
						TableL:  tableL,
						Value:   valRight,
						Op:      parser.OpLE,
						Code:    OpConditionCodeRange,
						Expr:    e,
					}
					conj.OpConditions.Append(opCondR)
				}
				return
			}
		}
		conj.OtherConditions.Append(expr)

	case *parser.PatternLikeOrIlikeExpr:
		if !e.Not && e.IsLike {
			schemaL, tableL, colL := parser.ExtractColumnSchemaTableNameL(e.Expr)
			if colL != "" {
				// 检查是否是前缀匹配
				if prefix, ok := GetLikePrefixValue(expr, colL); ok && prefix != "" {
					opCond := &OpCondition{
						SchemaL: schemaL,
						ColumnL: colL,
						TableL:  tableL,
						Value:   e,
						Op:      parser.OpLike,
						Code:    OpConditionCodeLike,
						Expr:    e,
					}
					conj.OpConditions.Append(opCond)
					return
				}
			}
		}
		conj.OtherConditions.Append(expr)

	case *parser.IsNullExpr:
		// IS NULL/IS NOT NULL 作为其他条件
		conj.OtherConditions.Append(expr)

	default:
		// 未知类型
		conj.OtherConditions.Append(expr)
	}
}

// GetLikePrefixValue extracts the prefix from LIKE expression (e.g., 'abc%' -> 'abc')
// Returns the prefix string and true if it's a prefix LIKE that can use index
func GetLikePrefixValue(expr parser.ExprNode, column string) (string, bool) {
	if expr == nil {
		return "", false
	}

	switch e := expr.(type) {
	case *parser.PatternLikeOrIlikeExpr:
		// 只处理 LIKE，不处理 NOT LIKE
		if e.Not || !e.IsLike {
			return "", false
		}
		// 检查是否是目标列
		if parser.ExtractColumnNameL(e.Expr) != column {
			return "", false
		}
		// 提取 pattern 值
		patternVal := parser.ExtractValueFromExpr(e.Pattern)
		if patternVal == nil {
			return "", false
		}
		pattern, ok := patternVal.(string)
		if !ok {
			return "", false
		}
		// 检查是否是前缀匹配 (不以 % 或 _ 开头)
		if len(pattern) == 0 || pattern[0] == '%' || pattern[0] == '_' {
			return "", false
		}
		// 提取前缀（% 或 _ 之前的部分）
		prefix := ""
		for i := 0; i < len(pattern); i++ {
			if pattern[i] == '%' || pattern[i] == '_' {
				break
			}
			// 处理转义字符
			if pattern[i] == e.Escape && i+1 < len(pattern) {
				prefix += string(pattern[i+1])
				i++
			} else {
				prefix += string(pattern[i])
			}
		}
		if len(prefix) > 0 {
			return prefix, true
		}

	case *parser.BinaryOperationExpr:
		// WHERE name LIKE 'abc%' AND status = 1 AND age > 20
		if e.Op == parser.OpLogicAnd {
			if prefix, ok := GetLikePrefixValue(e.L, column); ok {
				return prefix, true
			}
			return GetLikePrefixValue(e.R, column)
		}

	case *parser.ParenthesesExpr:
		return GetLikePrefixValue(e.Expr, column)
	}

	return "", false
}

// HasIndexableConditions 检查 conjunct 是否有可索引的条件
func (c *Conjunct) HasIndexableConditions() bool {
	return c.OpConditions.Len() > 0
}
