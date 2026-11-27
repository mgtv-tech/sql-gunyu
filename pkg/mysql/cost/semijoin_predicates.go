package cost

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func simpleExistsSelect(query *LogicalQuery) (*parser.SelectStmt, bool) {
	if query == nil {
		return nil, false
	}
	stmt, ok := query.Statement.(*parser.SelectStmt)
	return stmt, ok && len(query.Tables) == 1 && query.Tables[0].Node != nil && query.Tables[0].Node.IsPhysical() &&
		stmt.GroupBy == nil && stmt.Having == nil && !stmt.Distinct && stmt.LockInfo == nil &&
		len(query.Windows) == 0 && queryAggregateCount(query) == 0
}

func isPositiveExistsConjunct(where parser.ExprNode, subquery *LogicalSubquery) bool {
	if subquery == nil || subquery.Location != "WHERE" || subquery.Type != SubqueryTypeExists ||
		!subquery.Correlated || subquery.HasResidualCorrelation || len(subquery.Correlations) == 0 {
		return false
	}
	switch expr := where.(type) {
	case *parser.ParenthesesExpr:
		return isPositiveExistsConjunct(expr.Expr, subquery)
	case *parser.BinaryOperationExpr:
		return expr.Op == parser.OpLogicAnd &&
			(isPositiveExistsConjunct(expr.L, subquery) || isPositiveExistsConjunct(expr.R, subquery))
	case *parser.ExistsSubqueryExpr:
		return !expr.Not && expr == subquery.PredicateExpr
	}
	return false
}

// onlyPositiveExistsConjunct checks whether where consists solely of subquery's
// positive EXISTS predicate plus any idempotent duplicates removed in redundant.
func onlyPositiveExistsConjunct(where parser.ExprNode, subquery *LogicalSubquery, redundant map[parser.ExprNode]bool) bool {
	if subquery == nil || subquery.Location != "WHERE" || subquery.Type != SubqueryTypeExists ||
		!subquery.Correlated || subquery.HasResidualCorrelation || len(subquery.Correlations) == 0 {
		return false
	}
	found := false
	var visit func(parser.ExprNode) bool
	visit = func(expr parser.ExprNode) bool {
		if expr == nil {
			return false
		}
		if redundant[expr] {
			return true
		}
		switch e := expr.(type) {
		case *parser.ParenthesesExpr:
			return visit(e.Expr)
		case *parser.BinaryOperationExpr:
			return e.Op == parser.OpLogicAnd && visit(e.L) && visit(e.R)
		case *parser.ExistsSubqueryExpr:
			if !e.Not && e == subquery.PredicateExpr && !found {
				found = true
				return true
			}
			return false
		}
		return false
	}
	return visit(where) && found
}

func countConjuncts(expr parser.ExprNode) int {
	switch item := expr.(type) {
	case nil:
		return 0
	case *parser.ParenthesesExpr:
		return countConjuncts(item.Expr)
	case *parser.BinaryOperationExpr:
		if item.Op == parser.OpLogicAnd {
			return countConjuncts(item.L) + countConjuncts(item.R)
		}
	}
	return 1
}

func splitInnerOuterCorrelation(predicate LogicalJoinPredicate) (ColumnRef, ColumnRef, bool) {
	if predicate.Left.TableID >= 0 && predicate.Right.TableID < 0 {
		return predicate.Left, predicate.Right, true
	}
	if predicate.Right.TableID >= 0 && predicate.Left.TableID < 0 {
		return predicate.Right, predicate.Left, true
	}
	return ColumnRef{}, ColumnRef{}, false
}

// isKnownCorrelationEquality checks whether an unvalued DNF equality condition
// corresponds to an already-validated correlation predicate between table and
// parent (DNF may record the parent column on the left when written in reverse).
func isKnownCorrelationEquality(expr parser.ExprNode, table, parent *LogicalTable, columns map[string]bool) bool {
	eq, ok := expr.(*parser.BinaryOperationExpr)
	if !ok || eq.Op != parser.OpEQ {
		return false
	}
	left, right := parser.ExtractColumn(eq.L), parser.ExtractColumn(eq.R)
	return (existenceColumnBelongsTo(left, table) && columns[left.Name.L] && existenceColumnBelongsTo(right, parent)) ||
		(existenceColumnBelongsTo(right, table) && columns[right.Name.L] && existenceColumnBelongsTo(left, parent))
}

// A full composite cardinality cannot stand in for the leading key's NDV.
func existenceKeyNDV(info *db.TableInfo, name string) (ndv float64, unique bool) {
	rows := float64(info.GetTableRows())
	if stats := info.GetColumnStats(name); stats != nil {
		ndv = float64(stats.DistinctCount)
	}
	for _, index := range info.Indexes {
		if index == nil || index.Meta == nil || len(index.Meta.Columns) == 0 {
			continue
		}
		first := index.Meta.Columns[0]
		if first == nil || first.ColumnNameL != name {
			continue
		}
		if len(index.Meta.Columns) == 1 && (first.IsUnique || first.IsPrimary) {
			return rows, true
		}
		if ndv <= 0 && index.Stats != nil {
			if len(index.Stats.PrefixCardinalities) > 0 {
				ndv = float64(index.Stats.PrefixCardinalities[0])
			} else if len(index.Meta.Columns) == 1 {
				ndv = float64(index.Stats.Cardinality)
			}
		}
	}
	return math.Min(ndv, rows), false
}

// existenceKeyUniqueAfterConstants reports whether a composite PRIMARY/UNIQUE
// index on parentInfo proves that parentKey cannot repeat once outer equality
// constants (from parent's WHERE or propagated ancestor bindings) are folded.
func existenceKeyUniqueAfterConstants(parent *LogicalTable, parentInfo *db.TableInfo, parentKey string,
	bindings map[string]int64, countedParentBindings map[string]bool) (unique bool, extraSelectivity float64, extraKnown bool) {
	var typed map[string]TypedConstant
	if len(bindings) > 0 {
		typed = make(map[string]TypedConstant, len(bindings))
		for col, val := range bindings {
			typed[col] = TypedConstant{Kind: TypedConstInt, IntVal: val, RawVal: val}
		}
	}
	return TableUniqueAfterBindings(parent, parentInfo, []string{parentKey}, typed, countedParentBindings)
}

// TableUniqueAfterBindings reports whether any PRIMARY or non-null UNIQUE index
// on info proves that the targetCols tuple cannot repeat once local equality
// constants and propagated ancestor TypedConstant bindings are folded.
func TableUniqueAfterBindings(table *LogicalTable, info *db.TableInfo, targetCols []string,
	bindings map[string]TypedConstant, countedBindings map[string]bool) (unique bool, extraSelectivity float64, extraKnown bool) {
	return tableUniqueAfterBindingsWithCache(table, info, targetCols, bindings, countedBindings, nil)
}

func tableUniqueAfterBindingsWithCache(table *LogicalTable, info *db.TableInfo, targetCols []string,
	bindings map[string]TypedConstant, countedBindings map[string]bool, cache *db.SampleMatchCache) (unique bool, extraSelectivity float64, extraKnown bool) {
	if table == nil || table.Node == nil || info == nil || len(targetCols) == 0 {
		return false, 1, false
	}
	targetSet := make(map[string]bool, len(targetCols))
	for _, col := range targetCols {
		if col == "" {
			return false, 1, false
		}
		targetSet[col] = true
	}
	fixed := fixedOrderColumns(table.Node, info)
	localConds := existenceFixedEqualityConditions(table.Node, info)
	for _, index := range info.Indexes {
		if index == nil || index.Meta == nil || len(index.Meta.Columns) == 0 {
			continue
		}
		isUnique := index.Meta.Columns[0] != nil && (index.Meta.Columns[0].IsUnique || index.Meta.Columns[0].IsPrimary)
		if !isUnique && index.Stats != nil {
			isUnique = index.Stats.IsUnique || index.Stats.IsPrimary
		}
		if !isUnique {
			continue
		}
		isPrimary := index.Meta.Columns[0] != nil && index.Meta.Columns[0].IsPrimary
		if !isPrimary && index.Stats != nil {
			isPrimary = index.Stats.IsPrimary
		}
		hasTarget := false
		allCovered := true
		sel := 1.0
		selKnown := true
		for _, col := range index.Meta.Columns {
			if col == nil || col.ColumnNameL == "" {
				allCovered = false
				break
			}
			// A nullable column in a non-PRIMARY UNIQUE index allows duplicate
			// NULLs in MySQL unless proven non-null by WHERE or fixed constant.
			meta := info.GetColumn(col.ColumnNameL)
			if targetSet[col.ColumnNameL] {
				if !isPrimary && meta != nil && meta.IsNullable && !tableColumnRejectsNull(table, col.ColumnNameL) {
					allCovered = false
					break
				}
				hasTarget = true
				continue
			}
			if val, ok := bindings[col.ColumnNameL]; ok {
				if !countedBindings[col.ColumnNameL] {
					if f, known := existenceEqualityFrequencyWithCache(info, col.ColumnNameL, val.RawVal, cache); known {
						sel *= f
					} else {
						selKnown = false
					}
				}
				continue
			}
			if fixed[col.ColumnNameL] {
				if !countedBindings[col.ColumnNameL] {
					if cond, ok := localConds[col.ColumnNameL]; ok {
						if f, known := existenceLocalEqualityFrequencyWithCache(info, cond, cache); known {
							sel *= f
						} else {
							selKnown = false
						}
					} else {
						selKnown = false
					}
				}
				continue
			}
			allCovered = false
			break
		}
		if hasTarget && allCovered {
			if !unique || (!extraKnown && selKnown) || (extraKnown && selKnown && sel < extraSelectivity) {
				unique, extraSelectivity, extraKnown = true, sel, selKnown
			}
		}
	}
	return unique, extraSelectivity, extraKnown
}

func existenceFixedEqualityConditions(table *explain.VirtualTable, info *db.TableInfo) map[string]*explain.OpCondition {
	if table == nil || info == nil {
		return nil
	}
	dnf := table.GetWhereDNF()
	if dnf == nil || dnf.Overflow || len(dnf.Conjuncts) != 1 || dnf.Conjuncts[0] == nil {
		return nil
	}
	var conds map[string]*explain.OpCondition
	for _, condition := range dnf.Conjuncts[0].OpConditions.Data() {
		if condition == nil || condition.Code != explain.OpConditionCodeEq || condition.Value == nil {
			continue
		}
		if !fixedOrderKeyValue(info, condition.ColumnL, condition.Value) {
			continue
		}
		if conds == nil {
			conds = make(map[string]*explain.OpCondition)
		}
		conds[condition.ColumnL] = condition
	}
	return conds
}

// ColumnRef retains an alias but not a schema or outer query-block ID. Check
// the original equality before supplying its outer value from this parent.
func existenceCorrelationsBelongTo(expr parser.ExprNode, inner, parent *LogicalTable) bool {
	switch e := expr.(type) {
	case *parser.ParenthesesExpr:
		return existenceCorrelationsBelongTo(e.Expr, inner, parent)
	case *parser.BinaryOperationExpr:
		if e.Op == parser.OpLogicAnd {
			return existenceCorrelationsBelongTo(e.L, inner, parent) && existenceCorrelationsBelongTo(e.R, inner, parent)
		}
		left, lOK := e.L.(*parser.ColumnNameExpr)
		right, rOK := e.R.(*parser.ColumnNameExpr)
		if lOK && rOK {
			return (existenceColumnBelongsTo(left.Name, inner) && existenceColumnBelongsTo(right.Name, parent)) ||
				(existenceColumnBelongsTo(right.Name, inner) && existenceColumnBelongsTo(left.Name, parent))
		}
	}
	return true
}

func existenceColumnBelongsTo(column *parser.ColumnName, table *LogicalTable) bool {
	if column == nil {
		return false
	}
	canonical := table.Node.Canonicalizer()
	if column.Schema.O != "" && canonical.Identifier(column.Schema.O) != logicalRelationKey(table).Database {
		return false
	}
	if column.Table.O != "" && canonical.Identifier(column.Table.O) != canonical.Identifier(table.Alias) {
		return false
	}
	if column.CachedTableRef != nil {
		return column.CachedTableRef.Source == table.Node.GetTable()
	}
	return column.Table.O != ""
}

// MySQL COLUMN_TYPE includes an optional integer display width. Both UNSIGNED
// and ZEROFILL imply an unsigned value domain.
var integerKeyDeclaration = regexp.MustCompile(`^(tinyint|smallint|mediumint|int|bigint)(\([0-9]+\))?( unsigned| zerofill| unsigned zerofill)?$`)
var decimalKeyDeclaration = regexp.MustCompile(`^(decimal|numeric)(?:\(([0-9]+)(?:,([0-9]+))?\))?( unsigned| zerofill| unsigned zerofill)?$`)

// CorrelationCompatibility summarizes MySQL equality domain compatibility
// between two correlation columns under a given comparison operator.
type CorrelationCompatibility struct {
	IndexRefUsable     bool
	NullSafeMatch      bool
	IndexEqRefUnique   bool
	HasNullableSide    bool
	IntegerDomainExact bool
}

// CheckCorrelationCompatibility validates whether left <op> right compares in an
// exact MySQL equality domain without implicit type, signedness, scale, charset,
// or collation conversion. It explicitly tracks nullability and null-safe (<=>)
// semantics so callers never eliminate NULL rows or assume unique single-row
// matches when <=> touches a nullable column.
func CheckCorrelationCompatibility(left, right *db.TableColumnMeta, op parser.Op) CorrelationCompatibility {
	if left == nil || right == nil || (op != parser.OpEQ && op != parser.OpNullEQ) {
		return CorrelationCompatibility{}
	}
	hasNullable := left.IsNullable || right.IsNullable
	nullSafe := op == parser.OpNullEQ
	compatible := false
	intExact := false

	switch {
	case left.DataTypeClass == db.ColumnDataTypeInt && right.DataTypeClass == db.ColumnDataTypeInt:
		if sameIntegerKeyType(columnTypeOrDataType(left), columnTypeOrDataType(right)) {
			compatible = true
			intExact = true
		}
	case left.DataTypeClass == db.ColumnDataTypeString && right.DataTypeClass == db.ColumnDataTypeString:
		compatible = sameStringKeyType(left, right)
	case sameTemporalKeyType(left, right):
		compatible = true
	case sameDecimalKeyType(left, right):
		compatible = true
	}

	if !compatible {
		return CorrelationCompatibility{}
	}
	return CorrelationCompatibility{
		IndexRefUsable:     true,
		NullSafeMatch:      nullSafe,
		IndexEqRefUnique:   !(nullSafe && hasNullable),
		HasNullableSide:    hasNullable,
		IntegerDomainExact: intExact,
	}
}

func columnTypeOrDataType(col *db.TableColumnMeta) string {
	if col == nil {
		return ""
	}
	if strings.TrimSpace(col.ColumnType) != "" {
		return strings.ToLower(strings.TrimSpace(col.ColumnType))
	}
	return strings.ToLower(strings.TrimSpace(col.DataType))
}

func sameIntegerKeyType(left, right string) bool {
	left = strings.ToLower(strings.TrimSpace(left))
	right = strings.ToLower(strings.TrimSpace(right))
	if left == right {
		return left != ""
	}
	l := integerKeyDeclaration.FindStringSubmatch(left)
	r := integerKeyDeclaration.FindStringSubmatch(right)
	return l != nil && r != nil && l[1] == r[1] && (l[3] == "") == (r[3] == "")
}

// compatibleExistenceCorrelationColumns reports whether two non-nullable
// columns share an exact MySQL equality domain suitable for a full-width index
// ref lookup without implicit type, charset, or collation conversion.
func compatibleExistenceCorrelationColumns(left, right *db.TableColumnMeta) bool {
	compat := CheckCorrelationCompatibility(left, right, parser.OpEQ)
	return compat.IndexRefUsable && !compat.HasNullableSide
}

func sameStringKeyType(left, right *db.TableColumnMeta) bool {
	leftType := strings.ToLower(left.DataType)
	rightType := strings.ToLower(right.DataType)
	if leftType != rightType || (leftType != "varchar" && leftType != "char") {
		return false
	}
	return left.CharacterSetName != "" && strings.EqualFold(left.CharacterSetName, right.CharacterSetName) &&
		left.CollationName != "" && strings.EqualFold(left.CollationName, right.CollationName)
}

func sameTemporalKeyType(left, right *db.TableColumnMeta) bool {
	if left == nil || right == nil {
		return false
	}
	lt := strings.ToLower(strings.TrimSpace(left.DataType))
	rt := strings.ToLower(strings.TrimSpace(right.DataType))
	if lt != rt {
		return false
	}
	switch lt {
	case "date", "datetime", "timestamp":
		return true
	default:
		return false
	}
}

func sameDecimalKeyType(left, right *db.TableColumnMeta) bool {
	if left == nil || right == nil {
		return false
	}
	lt := strings.ToLower(strings.TrimSpace(left.DataType))
	rt := strings.ToLower(strings.TrimSpace(right.DataType))
	if (lt != "decimal" && lt != "numeric") || (rt != "decimal" && rt != "numeric") {
		return false
	}
	l := decimalKeyDeclaration.FindStringSubmatch(columnTypeOrDataType(left))
	r := decimalKeyDeclaration.FindStringSubmatch(columnTypeOrDataType(right))
	if l == nil || r == nil {
		return false
	}
	// Require matching signedness and identical fractional scale D.
	if (l[4] == "") != (r[4] == "") {
		return false
	}
	lScale, _ := strconv.Atoi(l[3])
	rScale, _ := strconv.Atoi(r[3])
	return lScale == rScale
}

// TypedConstantKind classifies a propagated constant equality binding.
type TypedConstantKind uint8

const (
	TypedConstUnknown TypedConstantKind = iota
	TypedConstInt
	TypedConstString
	TypedConstDecimal
	TypedConstTemporal
)

// TypedConstant carries a type-checked constant equality value propagated
// across correlation equivalence classes.
type TypedConstant struct {
	Kind      TypedConstantKind
	IntVal    int64
	StrVal    string
	RawVal    any
	DataType  string
	Charset   string
	Collation string
}

// Equal reports whether two typed constants represent the same value under
// their respective MySQL comparison domain.
func (c TypedConstant) Equal(other TypedConstant) bool {
	if c.Kind == TypedConstUnknown || c.Kind != other.Kind {
		return false
	}
	switch c.Kind {
	case TypedConstInt:
		return c.IntVal == other.IntVal
	case TypedConstString:
		if c.Charset == "" || !strings.EqualFold(c.Charset, other.Charset) ||
			c.Collation == "" || !strings.EqualFold(c.Collation, other.Collation) {
			return false
		}
		if strings.EqualFold(c.Collation, "utf8mb4_bin") {
			return strings.TrimRight(c.StrVal, " ") == strings.TrimRight(other.StrVal, " ")
		}
		if strings.EqualFold(c.Collation, "utf8mb4_0900_ai_ci") && isPrintableASCII(c.StrVal) && isPrintableASCII(other.StrVal) {
			return asciiEqualFold(c.StrVal, other.StrVal)
		}
		return c.StrVal == other.StrVal
	case TypedConstDecimal, TypedConstTemporal:
		return strings.EqualFold(c.DataType, other.DataType) && c.StrVal == other.StrVal
	default:
		return false
	}
}

func extractTypedConstant(meta *db.TableColumnMeta, value any) (TypedConstant, bool) {
	if meta == nil || value == nil {
		return TypedConstant{}, false
	}
	dt := strings.ToLower(strings.TrimSpace(meta.DataType))
	switch {
	case meta.DataTypeClass == db.ColumnDataTypeInt:
		switch value.(type) {
		case string, []byte:
			return TypedConstant{}, false
		}
		v, ok := integerCostValue(value)
		if !ok {
			return TypedConstant{}, false
		}
		return TypedConstant{Kind: TypedConstInt, IntVal: v, RawVal: v, DataType: dt}, true
	case meta.DataTypeClass == db.ColumnDataTypeString && (dt == "varchar" || dt == "char"):
		s, ok := value.(string)
		if !ok || meta.CharacterSetName == "" || meta.CollationName == "" {
			return TypedConstant{}, false
		}
		return TypedConstant{
			Kind: TypedConstString, StrVal: s, RawVal: s,
			DataType: dt, Charset: meta.CharacterSetName, Collation: meta.CollationName,
		}, true
	case dt == "date" || dt == "datetime" || dt == "timestamp":
		switch v := value.(type) {
		case string:
			return TypedConstant{Kind: TypedConstTemporal, StrVal: strings.TrimSpace(v), RawVal: v, DataType: dt}, true
		case time.Time:
			s := v.UTC().Format(time.RFC3339Nano)
			return TypedConstant{Kind: TypedConstTemporal, StrVal: s, RawVal: v, DataType: dt}, true
		default:
			return TypedConstant{}, false
		}
	case dt == "decimal" || dt == "numeric":
		switch v := value.(type) {
		case string:
			return TypedConstant{Kind: TypedConstDecimal, StrVal: strings.TrimSpace(v), RawVal: v, DataType: dt}, true
		case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
			s := fmt.Sprint(v)
			return TypedConstant{Kind: TypedConstDecimal, StrVal: s, RawVal: v, DataType: dt}, true
		default:
			return TypedConstant{}, false
		}
	default:
		return TypedConstant{}, false
	}
}

func existenceParentTypedBindings(table *LogicalTable, info *db.TableInfo) map[string]TypedConstant {
	if table == nil || table.Node == nil {
		return nil
	}
	dnf := table.Node.GetWhereDNF()
	if dnf == nil || dnf.Overflow || len(dnf.Conjuncts) != 1 || dnf.Conjuncts[0] == nil {
		return nil
	}
	bindings := make(map[string]TypedConstant)
	for _, condition := range dnf.Conjuncts[0].OpConditions.Data() {
		if condition == nil || condition.Code != explain.OpConditionCodeEq || condition.Value == nil {
			continue
		}
		eq, ok := condition.Expr.(*parser.BinaryOperationExpr)
		if !ok || eq.Op != parser.OpEQ ||
			(!existenceColumnBelongsTo(parser.ExtractColumn(eq.L), table) && !existenceColumnBelongsTo(parser.ExtractColumn(eq.R), table)) {
			continue
		}
		if info == nil {
			switch condition.Value.(type) {
			case string, []byte:
				continue
			}
			v, ok := integerCostValue(condition.Value)
			if !ok {
				continue
			}
			tc := TypedConstant{Kind: TypedConstInt, IntVal: v, RawVal: v}
			if prev, exists := bindings[condition.ColumnL]; exists && !prev.Equal(tc) {
				return nil
			}
			bindings[condition.ColumnL] = tc
			continue
		}
		if !fixedOrderKeyValue(info, condition.ColumnL, condition.Value) {
			continue
		}
		tc, ok := extractTypedConstant(info.GetColumn(condition.ColumnL), condition.Value)
		if !ok {
			continue
		}
		if prev, exists := bindings[condition.ColumnL]; exists && !prev.Equal(tc) {
			return nil
		}
		bindings[condition.ColumnL] = tc
	}
	return bindings
}

// columnNonNullFraction returns the estimated non-NULL fraction of column in
// info, along with whether that fraction is backed by metadata/statistics.
func columnNonNullFraction(info *db.TableInfo, col string) (frac float64, known bool) {
	if info == nil || col == "" {
		return 1, false
	}
	meta := info.GetColumn(col)
	if meta != nil && !meta.IsNullable {
		return 1, true
	}
	if hist := info.GetColumnHistogram(col); hist != nil && (hist.NullValuesFraction > 0 || len(hist.Buckets) > 0) {
		f := 1.0 - hist.NullValuesFraction
		if f < 0 {
			f = 0
		} else if f > 1 {
			f = 1
		}
		return f, true
	}
	if stats := info.GetColumnStats(col); stats != nil && info.GetTableRows() > 0 {
		nullFrac := float64(stats.NullCount) / float64(info.GetTableRows())
		if nullFrac < 0 {
			nullFrac = 0
		} else if nullFrac > 1 {
			nullFrac = 1
		}
		return 1.0 - nullFrac, true
	}
	return 1, false
}

// tableColumnRejectsNull reports whether a single-conjunct WHERE on table
// already rejects NULL values for col (via IS NOT NULL or a null-rejecting
// comparison predicate).
func tableColumnRejectsNull(table *LogicalTable, col string) bool {
	if table == nil || table.Node == nil || col == "" {
		return false
	}
	where := table.Node.GetWhereExpr()
	if where == nil {
		return false
	}
	var rejects func(parser.ExprNode) bool
	rejects = func(expr parser.ExprNode) bool {
		switch node := expr.(type) {
		case nil:
			return false
		case *parser.ParenthesesExpr:
			return rejects(node.Expr)
		case *parser.BinaryOperationExpr:
			if node.Op == parser.OpLogicAnd {
				return rejects(node.L) || rejects(node.R)
			}
			switch node.Op {
			case parser.OpEQ, parser.OpNE, parser.OpLT, parser.OpLE, parser.OpGT, parser.OpGE:
				// Only a local non-null literal (not a cross-table correlation
				// comparison) proves col is non-null before correlation binding.
				if left := parser.ExtractColumn(node.L); left != nil && existenceColumnBelongsTo(left, table) && strings.EqualFold(left.Name.L, col) {
					_, isLit := node.R.(*parser.ValueExpr)
					return isLit && !isNullValue(node.R)
				}
				if right := parser.ExtractColumn(node.R); right != nil && existenceColumnBelongsTo(right, table) && strings.EqualFold(right.Name.L, col) {
					_, isLit := node.L.(*parser.ValueExpr)
					return isLit && !isNullValue(node.L)
				}
			}
		case *parser.IsNullExpr:
			if node.Not {
				if c := parser.ExtractColumn(node.Expr); c != nil && existenceColumnBelongsTo(c, table) && strings.EqualFold(c.Name.L, col) {
					return true
				}
			}
		case *parser.BetweenExpr:
			if !node.Not {
				if c := parser.ExtractColumn(node.Expr); c != nil && existenceColumnBelongsTo(c, table) && strings.EqualFold(c.Name.L, col) {
					return true
				}
			}
		case *parser.PatternInExpr:
			if !node.Not && node.Sel == nil {
				if c := parser.ExtractColumn(node.Expr); c != nil && existenceColumnBelongsTo(c, table) && strings.EqualFold(c.Name.L, col) {
					return true
				}
			}
		}
		return false
	}
	return rejects(where)
}

// notInBothSidesNonNull reports whether both the outer left-hand operand and
// the subquery output column of a NOT IN predicate are provably non-null.
// When false, NOT IN must NEVER enter pure AntiJoin and must preserve
// applyNotInNullSemantics three-valued logic.
func (b *InternalWhatIfBackend) notInBothSidesNonNull(query *LogicalQuery, subquery *LogicalSubquery) bool {
	if query == nil || subquery == nil || subquery.Type != SubqueryTypeNotIn || subquery.Query == nil {
		return false
	}
	if subquery.OutputTableID < 0 || subquery.OutputTableID >= len(subquery.Query.Tables) || subquery.OutputColumn == "" {
		return false
	}
	innerTable := subquery.Query.Tables[subquery.OutputTableID]
	innerInfo := b.tableInfoForLogical(innerTable)
	if innerInfo == nil {
		return false
	}
	if !subqueryOutputRejectsNull(subquery) {
		col := innerInfo.GetColumn(subquery.OutputColumn)
		if col == nil || col.IsNullable {
			return false
		}
		if stats := innerInfo.GetColumnStats(subquery.OutputColumn); stats != nil && stats.NullCount > 0 {
			return false
		}
	}
	inExpr, ok := subquery.PredicateExpr.(*parser.PatternInExpr)
	if !ok || inExpr == nil {
		return false
	}
	outerCol := parser.ExtractColumn(inExpr.Expr)
	if outerCol == nil {
		return false
	}
	for _, tbl := range query.Tables {
		if tbl == nil || !existenceColumnBelongsTo(outerCol, tbl) {
			continue
		}
		outerInfo := b.tableInfoForLogical(tbl)
		if outerInfo == nil {
			return false
		}
		if tableColumnRejectsNull(tbl, outerCol.Name.L) {
			return true
		}
		meta := outerInfo.GetColumn(outerCol.Name.L)
		if meta == nil || meta.IsNullable {
			return false
		}
		if stats := outerInfo.GetColumnStats(outerCol.Name.L); stats != nil && stats.NullCount > 0 {
			return false
		}
		return true
	}
	return false
}

func existenceParentBindings(table *LogicalTable) map[string]int64 {
	dnf := table.Node.GetWhereDNF()
	if dnf == nil || dnf.Overflow || len(dnf.Conjuncts) != 1 || dnf.Conjuncts[0] == nil {
		return nil
	}
	bindings := make(map[string]int64)
	for _, condition := range dnf.Conjuncts[0].OpConditions.Data() {
		if condition == nil || condition.Code != explain.OpConditionCodeEq {
			continue
		}
		eq, ok := condition.Expr.(*parser.BinaryOperationExpr)
		if !ok || eq.Op != parser.OpEQ ||
			!existenceColumnBelongsTo(parser.ExtractColumn(eq.L), table) && !existenceColumnBelongsTo(parser.ExtractColumn(eq.R), table) {
			continue
		}
		switch condition.Value.(type) {
		case string, []byte:
			continue // A cross-type comparison cannot prove a fixed integer key.
		}
		value, ok := integerCostValue(condition.Value)
		if !ok {
			continue
		}
		if previous, exists := bindings[condition.ColumnL]; exists && previous != value {
			return nil
		}
		bindings[condition.ColumnL] = value
	}
	return bindings
}

func exactSignedIntValue(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int8:
		return int64(x), true
	case int16:
		return int64(x), true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case uint:
		if uint64(x) > 1<<63-1 {
			return 0, false
		}
		return int64(x), true
	case uint8:
		return int64(x), true
	case uint16:
		return int64(x), true
	case uint32:
		return int64(x), true
	case uint64:
		if x > 1<<63-1 {
			return 0, false
		}
		return int64(x), true
	default:
		return 0, false
	}
}

// IndexRangeSpan describes Stage 2 of BindParameterizedIndexAccess: a range
// predicate (>, >=, <, <=, BETWEEN) or positive constant IN (...) immediately
// following EqPrefixParts on an ordered, full-width index key part.
type IndexRangeSpan struct {
	Column      string
	IndexPos    int
	IsInList    bool
	SpanCount   int     // 1 for range; deduplicated non-NULL constant count for IN; 0 for empty/all-NULL IN
	Selectivity float64 // [0, 1]
	Conditions  []*explain.OpCondition
}

// IndexFilterPredicate describes Stage 3 of BindParameterizedIndexAccess: a
// remaining local or unmatched-correlation predicate whose referenced columns
// are fully covered by the index (including InnoDB's appended primary key) and
// thus evaluated during index leaf scanning (ICP / covering filter) without
// extra clustered page reads.
type IndexFilterPredicate struct {
	Column        string
	IndexPos      int
	Selectivity   float64
	Condition     *explain.OpCondition
	Expr          parser.ExprNode
	SuffixEndSkew bool
}

// TableResidualPredicate describes Stage 4 of BindParameterizedIndexAccess: a
// predicate referencing at least one column not covered by the index, requiring
// a clustered table fetch and Server-layer row evaluation.
type TableResidualPredicate struct {
	Selectivity float64
	Condition   *explain.OpCondition
	Expr        parser.ExprNode
}

// ParameterizedIndexBinding represents the 4-stage physical binding of a
// correlated EXISTS inner query block against one candidate VirtualIndex.
type ParameterizedIndexBinding struct {
	Index              *db.VirtualIndex
	EqPrefixParts      []string
	EqPrefixCorrCount  int
	RangeSpanPart      *IndexRangeSpan
	IndexFilterPreds   []IndexFilterPredicate
	TableResidualPreds []TableResidualPredicate
	PrefixLocalSel     float64
	IndexFilterSel     float64
	TableResidualSel   float64
	CoveringProbe      bool
	SuffixEndSkew      bool
	SuffixEndSkewSel   float64
	FullPrefixBound    bool
}

// FirstMatchProbeWork records the three-stage per-binding physical work of a
// FirstMatch probe for one non-NULL outer key binding:
//   - Stage 1 (prob 1 - c_span): empty interval seek(s) only; 0 index/table rows
//   - Stage 2 (prob c_span - c_qual): non-empty interval where all entries fail
//     residual/child checks; MUST scan all F_span index entries and fetch
//     F_span * s_idx clustered rows (when non-covering and s_post < 1)
//   - Stage 3 (prob c_qual): short-circuit at first qualifying witness (1 row
//     for pure interval; order-statistic + suffix end-skew guard when filtered)
type FirstMatchProbeWork struct {
	SpanNonEmptyProb    float64
	QualHitProb         float64
	SpanIndexEntries    float64
	ExpectedIndexReads  float64
	ExpectedTableFetch  float64
	ExpectedChildProbes float64
	LocalCost           float64
	Stage1EmptyCost     float64
	Stage2FailCost      float64
	Stage3HitCost       float64
	Stage2FailIndexRows float64
	Stage3HitIndexRows  float64
}

// BindParameterizedIndexAccess partitions all correlation and local predicates
// of spec against a specific candidate VirtualIndex in key-column order into
// four physical stages: EqPrefixParts, RangeSpanPart, IndexFilterPreds, and
// TableResidualPreds. Returns nil if the index cannot bind a valid leading
// full-width equality prefix containing at least one correlation column.
func BindParameterizedIndexAccess(table *LogicalTable, info *db.TableInfo,
	index *db.VirtualIndex, spec *existenceLookupSpec) *ParameterizedIndexBinding {
	if table == nil || info == nil || index == nil || len(index.ColumnsL) == 0 || spec == nil {
		return nil
	}
	// Stage 1: consecutive full-width equality prefix from index pos 0.
	eqBound := make(map[string]bool, len(spec.corrInnerCols)+len(spec.localEqCols))
	for col := range spec.corrInnerCols {
		eqBound[col] = true
	}
	for col := range spec.localEqCols {
		eqBound[col] = true
	}
	prefix := make([]string, 0, len(index.ColumnsL))
	prefixSet := make(map[string]bool)
	corrCount := 0
	prefixLocalSel := 1.0
	for i, col := range index.ColumnsL {
		if !eqBound[col] || !info.IndexPartCoversValue(index, i) {
			break
		}
		prefix = append(prefix, col)
		prefixSet[col] = true
		if spec.corrInnerCols[col] {
			corrCount++
		} else if sel, ok := spec.localEqSel[col]; ok {
			prefixLocalSel *= sel
		}
	}
	if len(prefix) == 0 || corrCount == 0 {
		return nil
	}

	binding := &ParameterizedIndexBinding{
		Index:             index,
		EqPrefixParts:     prefix,
		EqPrefixCorrCount: corrCount,
		PrefixLocalSel:    clamp01(prefixLocalSel),
		IndexFilterSel:    1,
		TableResidualSel:  1,
		SuffixEndSkewSel:  1,
	}

	// Stage 2: optional ordered full-width range or IN span immediately at k.
	consumedRangeCol := ""
	consumedInCol := ""
	k := len(prefix)
	if k < len(index.ColumnsL) && !index.PartOrder(k).Unordered && info.IndexPartCoversValue(index, k) {
		col := index.ColumnsL[k]
		if conds := spec.localRangeByCol[col]; len(conds) > 0 {
			sel := clamp01(spec.localRangeSelByCol[col])
			binding.RangeSpanPart = &IndexRangeSpan{
				Column:      col,
				IndexPos:    k,
				IsInList:    false,
				SpanCount:   1,
				Selectivity: sel,
				Conditions:  conds,
			}
			consumedRangeCol = col
		} else if conds := spec.localInByCol[col]; len(conds) > 0 {
			spanCount := countDistinctInSpan(conds, info.GetColumn(col))
			sel := clamp01(spec.localInSelByCol[col])
			if spanCount == 0 {
				sel = 0
			}
			binding.RangeSpanPart = &IndexRangeSpan{
				Column:      col,
				IndexPos:    k,
				IsInList:    true,
				SpanCount:   spanCount,
				Selectivity: sel,
				Conditions:  conds,
			}
			consumedInCol = col
		}
	}

	// Build covered column set (full-width index parts + InnoDB clustered PK suffix).
	coveredCols := make(map[string]bool, len(index.ColumnsL)+4)
	colIndexPos := make(map[string]int, len(index.ColumnsL))
	for i, col := range index.ColumnsL {
		if info.IndexPartCoversValue(index, i) {
			coveredCols[col] = true
			if _, exists := colIndexPos[col]; !exists {
				colIndexPos[col] = i
			}
		}
	}
	if !index.IsPrimary && info.Meta != nil && strings.EqualFold(info.Meta.Engine, "InnoDB") {
		for _, pkCol := range info.GetPrimaryKeyColumns("", "") {
			if pkCol != "" {
				coveredCols[strings.ToLower(pkCol)] = true
			}
		}
	}

	addFilterOrResidual := func(col string, cond *explain.OpCondition, expr parser.ExprNode, sel float64, allCovered bool) {
		sel = clamp01(sel)
		if allCovered {
			pos := -1
			if p, ok := colIndexPos[col]; ok {
				pos = p
			}
			skew := false
			if pos >= k && col != "" && expr != nil {
				order := index.PartOrder(pos)
				if !order.Unordered {
					isDesc := strings.EqualFold(order.Direction, "DESC")
					if isEndSkewedIndexFilterOp(expr, table, col, isDesc) {
						skew = true
						binding.SuffixEndSkew = true
						if sel < binding.SuffixEndSkewSel {
							binding.SuffixEndSkewSel = sel
						}
					}
				}
			}
			binding.IndexFilterPreds = append(binding.IndexFilterPreds, IndexFilterPredicate{
				Column:        col,
				IndexPos:      pos,
				Selectivity:   sel,
				Condition:     cond,
				Expr:          expr,
				SuffixEndSkew: skew,
			})
			binding.IndexFilterSel *= sel
		} else {
			binding.TableResidualPreds = append(binding.TableResidualPreds, TableResidualPredicate{
				Selectivity: sel,
				Condition:   cond,
				Expr:        expr,
			})
			binding.TableResidualSel *= sel
		}
	}

	// Stage 3 & 4: classify every remaining correlation and local predicate.
	for _, innerCol := range spec.sortedCorrInnerCols {
		if prefixSet[innerCol] {
			continue
		}
		ndv, _ := existenceKeyNDV(info, innerCol)
		sel := COND_FILTER_EQUALITY
		if ndv > 0 {
			sel = clamp01(1.0 / ndv)
		}
		addFilterOrResidual(innerCol, nil, nil, sel, coveredCols[innerCol])
	}
	for _, col := range spec.sortedLocalEqCols {
		if prefixSet[col] {
			continue
		}
		cond := spec.localEqConds[col]
		sel := spec.localEqSel[col]
		var expr parser.ExprNode
		if cond != nil {
			expr = cond.Expr
		}
		addFilterOrResidual(col, cond, expr, sel, coveredCols[col])
	}
	for _, col := range spec.sortedLocalRangeCols {
		if col == consumedRangeCol {
			continue
		}
		conds := spec.localRangeByCol[col]
		sel := spec.localRangeSelByCol[col]
		var firstCond *explain.OpCondition
		var firstExpr parser.ExprNode
		if len(conds) > 0 {
			firstCond = conds[0]
			firstExpr = conds[0].Expr
		}
		// Check each range condition for end-skew when multiple bounds exist on col.
		if len(conds) == 1 {
			addFilterOrResidual(col, firstCond, firstExpr, sel, coveredCols[col])
		} else {
			// Combined two-sided range on suffix column: still covered if col in coveredCols.
			for i, c := range conds {
				cSel := sel
				if i > 0 {
					cSel = 1.0 // selectivity already accounted on first entry
				}
				addFilterOrResidual(col, c, c.Expr, cSel, coveredCols[col])
			}
		}
	}
	for _, col := range spec.sortedLocalInCols {
		if col == consumedInCol {
			continue
		}
		conds := spec.localInByCol[col]
		sel := spec.localInSelByCol[col]
		var firstCond *explain.OpCondition
		var firstExpr parser.ExprNode
		if len(conds) > 0 {
			firstCond = conds[0]
			firstExpr = conds[0].Expr
		}
		addFilterOrResidual(col, firstCond, firstExpr, sel, coveredCols[col])
	}
	for _, cond := range spec.otherLocalConds {
		if cond == nil {
			continue
		}
		sel := estimateOpConditionLocalSelectivity(cond, info)
		addFilterOrResidual(cond.ColumnL, cond, cond.Expr, sel, coveredCols[cond.ColumnL])
	}
	for _, expr := range spec.otherLocalExprs {
		if expr == nil {
			continue
		}
		cols, ok := extractLocalExprColumns(expr, table)
		allCovered := ok && len(cols) > 0
		for _, c := range cols {
			if !coveredCols[c] {
				allCovered = false
				break
			}
		}
		col := ""
		if len(cols) == 1 {
			col = cols[0]
		}
		sel := clamp01(estimateExprTreeSelectivity(expr, info))
		addFilterOrResidual(col, nil, expr, sel, allCovered)
	}

	binding.CoveringProbe = len(binding.TableResidualPreds) == 0 &&
		table.Node != nil && coveringIndexColumns(table.Node, index, info, true)
	binding.FullPrefixBound = binding.RangeSpanPart == nil &&
		len(binding.IndexFilterPreds) == 0 &&
		len(binding.TableResidualPreds) == 0 &&
		len(binding.EqPrefixParts) == len(spec.corrInnerCols)+len(spec.localEqCols)
	return binding
}

func clamp01(v float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func countDistinctInSpan(conds []*explain.OpCondition, meta *db.TableColumnMeta) int {
	// If multiple IN conditions exist on the same column, use the first valid
	// list's deduplicated non-NULL constant count as the seek span count.
	for _, cond := range conds {
		if cond == nil || cond.Expr == nil {
			continue
		}
		inExpr, ok := unwrapParenExpr(cond.Expr).(*parser.PatternInExpr)
		if !ok || inExpr == nil || inExpr.Not || inExpr.Sel != nil {
			continue
		}
		return countDistinctNonNullInValues(inExpr, meta)
	}
	return 1
}

func unwrapParenExpr(expr parser.ExprNode) parser.ExprNode {
	for {
		p, ok := expr.(*parser.ParenthesesExpr)
		if !ok || p == nil {
			return expr
		}
		expr = p.Expr
	}
}

func countDistinctNonNullInValues(inExpr *parser.PatternInExpr, meta *db.TableColumnMeta) int {
	if inExpr == nil || len(inExpr.List) == 0 {
		return 0
	}
	seen := make(map[string]bool, len(inExpr.List))
	for _, item := range inExpr.List {
		item = unwrapParenExpr(item)
		if item == nil || isNullValue(item) {
			continue
		}
		val := parser.ExtractValueFromExpr(item)
		if val == nil {
			continue
		}
		key := fmt.Sprintf("%T:%v", val, val)
		if meta != nil {
			if tc, ok := extractTypedConstant(meta, val); ok {
				switch tc.Kind {
				case TypedConstInt:
					key = "int:" + strconv.FormatInt(tc.IntVal, 10)
				case TypedConstString:
					s := tc.StrVal
					if strings.EqualFold(tc.Collation, "utf8mb4_bin") {
						s = strings.TrimRight(s, " ")
					} else if strings.EqualFold(tc.Collation, "utf8mb4_0900_ai_ci") && isPrintableASCII(s) {
						s = strings.ToLower(s)
					}
					key = "str:" + s
				default:
					key = fmt.Sprintf("%d:%s", tc.Kind, tc.StrVal)
				}
			}
		}
		seen[key] = true
	}
	return len(seen)
}

func isEndSkewedIndexFilterOp(expr parser.ExprNode, table *LogicalTable, col string, isDesc bool) bool {
	bin, ok := unwrapParenExpr(expr).(*parser.BinaryOperationExpr)
	if !ok || bin == nil {
		return false
	}
	op := bin.Op
	leftCol := parser.ExtractColumn(bin.L)
	rightCol := parser.ExtractColumn(bin.R)
	colOnLeft := leftCol != nil && existenceColumnBelongsTo(leftCol, table) && strings.EqualFold(leftCol.Name.L, col)
	colOnRight := rightCol != nil && existenceColumnBelongsTo(rightCol, table) && strings.EqualFold(rightCol.Name.L, col)
	if colOnLeft == colOnRight {
		return false
	}
	if colOnRight {
		switch op {
		case parser.OpGT:
			op = parser.OpLT
		case parser.OpGE:
			op = parser.OpLE
		case parser.OpLT:
			op = parser.OpGT
		case parser.OpLE:
			op = parser.OpGE
		}
	}
	if !isDesc {
		return op == parser.OpGT || op == parser.OpGE
	}
	return op == parser.OpLT || op == parser.OpLE
}

func extractLocalExprColumns(expr parser.ExprNode, table *LogicalTable) ([]string, bool) {
	if expr == nil || table == nil || table.Node == nil {
		return nil, false
	}
	seen := make(map[string]bool)
	var cols []string
	allLocal := true
	parser.WalkExprColumnsScopedReadOnly(expr, func(col *parser.ColumnName, inNested bool) {
		if !allLocal || col == nil || col.Name.L == "" {
			return
		}
		if inNested || !existenceColumnBelongsTo(col, table) {
			allLocal = false
			return
		}
		if !seen[col.Name.L] {
			seen[col.Name.L] = true
			cols = append(cols, col.Name.L)
		}
	})
	return cols, allLocal
}

func estimateOpConditionLocalSelectivity(cond *explain.OpCondition, info *db.TableInfo) float64 {
	if cond == nil {
		return 1
	}
	if cond.Expr != nil {
		return clamp01(estimateExprTreeSelectivity(cond.Expr, info))
	}
	switch cond.Code {
	case explain.OpConditionCodeEq:
		return clamp01(estimateEqualitySelectivityWithIndex(cond.ColumnL, cond.Value, info))
	case explain.OpConditionCodeRange:
		return COND_FILTER_INEQUALITY
	case explain.OpConditionCodeLike, explain.OpConditionCodeLikeWild:
		return COND_FILTER_INEQUALITY
	default:
		return COND_FILTER_INEQUALITY
	}
}

// computeFirstMatchProbeWork prices a single non-NULL outer binding's FirstMatch
// probe against a 4-stage bound index using the three-stage cost model:
//  1. Empty interval (1 - c_span): SpanCount leaf seeks, 0 index/table rows
//  2. Non-empty interval with all witnesses failing (c_span - c_qual): full
//     F_span index scan + F_span * s_idx clustered fetches (when non-covering
//     and s_post < 1)
//  3. Hit first qualifying witness (c_qual): pure-interval reads 1 row; filtered
//     reads order-statistic R_hit with suffix monotone end-skew protection.
func computeFirstMatchProbeWork(costCtx *CostContext, info *db.TableInfo, binding *ParameterizedIndexBinding,
	cSpan, fSpan, sIdx, sTbl, hChild, ndvQualUpper float64, hasChildren bool) FirstMatchProbeWork {
	if costCtx == nil || info == nil || binding == nil || binding.Index == nil {
		return FirstMatchProbeWork{}
	}
	spanCount := 1
	if binding.RangeSpanPart != nil {
		spanCount = binding.RangeSpanPart.SpanCount
	}
	if spanCount <= 0 {
		return FirstMatchProbeWork{}
	}
	cSpan = clamp01(cSpan)
	sIdx = clamp01(sIdx)
	sTbl = clamp01(sTbl)
	hChild = clamp01(hChild)
	if fSpan < 0 || math.IsNaN(fSpan) || math.IsInf(fSpan, 0) {
		fSpan = 0
	}
	if cSpan > 0 && fSpan < 1 {
		fSpan = 1
	}

	sPost := clamp01(sTbl * hChild)
	sAll := clamp01(sIdx * sPost)
	pureInterval := sIdx >= 1 && sTbl >= 1 && hChild >= 1

	var cQual float64
	switch {
	case cSpan <= 0 || fSpan <= 0 || sAll <= 0:
		cQual = 0
	case pureInterval:
		cQual = cSpan
	default:
		cQual = cSpan * -math.Expm1(-fSpan*sAll)
		if ndvQualUpper > 0 && cQual > ndvQualUpper {
			cQual = math.Min(cSpan, ndvQualUpper)
		}
	}
	cQual = math.Max(0, math.Min(cSpan, cQual))

	model := costCtx.Cost
	isPrimary := binding.Index.IsPrimary
	covered := binding.CoveringProbe

	priceReadAndCPU := func(entries, fetches float64) float64 {
		if entries <= 0 {
			return 0
		}
		var idxRead, tblRead float64
		perSpan := math.Max(1.0, entries/float64(spanCount))
		if isPrimary {
			idxRead = float64(spanCount) * refReadCost(costCtx, info, binding.Index, perSpan, false)
		} else {
			idxRead = float64(spanCount) * refReadCost(costCtx, info, binding.Index, perSpan, true)
			if !covered && fetches > 0 {
				tblRead = refReadCost(costCtx, info, binding.Index, fetches, false)
			}
		}
		idxCPU := entries * model.RowEvaluateCost
		if len(binding.IndexFilterPreds) > 0 {
			idxCPU += entries * float64(len(binding.IndexFilterPreds)) * model.KeyCompareCost
		}
		tblCPU := 0.0
		if !covered && fetches > 0 && len(binding.TableResidualPreds) > 0 {
			tblCPU = fetches * float64(len(binding.TableResidualPreds)) * model.RowEvaluateCost
		}
		return idxRead + tblRead + idxCPU + tblCPU
	}

	// Stage 1: empty interval seek(s).
	stage1Cost := float64(spanCount) * refReadCost(costCtx, info, binding.Index, 1, true)

	// Stage 2: non-empty interval, all entries fail residual/child checks.
	stage2IdxRows := fSpan
	var stage2TblFetch, stage2Child float64
	if sPost < 1 {
		passedIdx := fSpan * sIdx
		if !covered && !isPrimary {
			stage2TblFetch = passedIdx
		}
		if hasChildren {
			stage2Child = passedIdx * sTbl
		}
	}
	stage2Cost := priceReadAndCPU(stage2IdxRows, stage2TblFetch)

	// Stage 3: hit first qualifying witness and short-circuit.
	var rHit, tHit, stage3Child float64
	if cQual > 0 {
		if pureInterval {
			rHit = 1.0
			if !covered && !isPrimary {
				tHit = 1.0
			}
			if hasChildren {
				stage3Child = 1.0
			}
		} else {
			mHit := math.Max(1.0, (fSpan*sAll*cSpan)/math.Max(cQual, 1e-12))
			rHit = math.Min(fSpan, math.Max(1.0, (fSpan+1.0)/(mHit+1.0)))
			if binding.SuffixEndSkew && binding.SuffixEndSkewSel > 0 && binding.SuffixEndSkewSel < 1 {
				sSkew := binding.SuffixEndSkewSel
				rHit = math.Min(fSpan, (1.0-sSkew)*fSpan+(sSkew*fSpan+1.0)/(mHit+1.0))
			}
			if !covered && !isPrimary {
				if sPost >= 1 {
					tHit = 1.0
				} else {
					tHit = math.Min(fSpan*sIdx, math.Max(1.0, (rHit-1.0)*sIdx+1.0))
				}
			}
			if hasChildren {
				stage3Child = math.Min(fSpan*sIdx*sTbl, math.Max(1.0, (rHit-1.0)*sIdx*sTbl+1.0))
			}
		}
	}
	stage3Cost := priceReadAndCPU(rHit, tHit)

	p1 := math.Max(0, 1.0-cSpan)
	p2 := math.Max(0, cSpan-cQual)
	p3 := math.Max(0, cQual)

	localCost := p1*stage1Cost + p2*stage2Cost + p3*stage3Cost
	if math.IsNaN(localCost) || math.IsInf(localCost, 0) || localCost < 0 {
		localCost = 0
	}
	return FirstMatchProbeWork{
		SpanNonEmptyProb:    cSpan,
		QualHitProb:         cQual,
		SpanIndexEntries:    fSpan,
		ExpectedIndexReads:  p2*stage2IdxRows + p3*rHit,
		ExpectedTableFetch:  p2*stage2TblFetch + p3*tHit,
		ExpectedChildProbes: p2*stage2Child + p3*stage3Child,
		LocalCost:           localCost,
		Stage1EmptyCost:     stage1Cost,
		Stage2FailCost:      stage2Cost,
		Stage3HitCost:       stage3Cost,
		Stage2FailIndexRows: stage2IdxRows,
		Stage3HitIndexRows:  rHit,
	}
}
