package cost

import (
	"fmt"
	"math"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// groupCardinality separates the statistical estimate from the semantic
// upper bound. Neither a possible key nor a sampled NDV proves a match.
type groupCardinality struct {
	ndv           int64
	limit         int64
	missing       bool
	estimated     bool
	usesHistogram bool
}

func groupedCardinality(table *explain.VirtualTable, tinfo *db.TableInfo) groupCardinality {
	result := groupCardinality{limit: math.MaxInt64}
	if table.GroupFields.Len() == 0 {
		return result
	}
	dnf := table.GetWhereDNF()
	if statement, ok := table.StmtNode.(*parser.SelectStmt); ok && statement.GroupBy != nil && statement.GroupBy.Rollup {
		dnf = nil // Subtotal rows can add grouping keys absent from WHERE.
	}
	var product int64 = 1
	var upper int64 = 1
	hasNDV := false
	for _, field := range table.GroupFields.All() {
		name := field.Name()
		bound := int64(math.MaxInt64)
		support := int64(-1)
		nullable := false
		if meta := tinfo.GetColumn(name); meta != nil && !field.IsExpr && field.Column != nil {
			key := newGroupColumn(table, meta, name)
			bound, support, nullable = key.boundWithNullable(dnf, tinfo.GetColumnHistogram(name))
		}
		upper = multiplyDomainSizes(upper, bound)
		if support >= 0 {
			result.usesHistogram = true
			product = multiplyDomainSizes(product, support)
			hasNDV = true
		} else if stat := tinfo.GetColumnStats(name); stat != nil && stat.GetDistinctCount() >= 1 {
			ndv := stat.GetDistinctCount()
			if nullable && stat.NullCount > 0 {
				ndv = addDomainSizes(ndv, 1)
			}
			product = multiplyDomainSizes(product, min(ndv, bound))
			hasNDV = true
		} else if bound > 1 {
			result.missing = true
		}
	}
	if hasNDV {
		result.ndv = product
		result.estimated = true
	}
	result.limit = upper
	return result
}

func (g groupCardinality) rows(input int64) int64 {
	if input <= 0 {
		return 0
	}
	estimate := g.ndv
	if g.estimated && estimate == 0 {
		return 0
	}
	if !g.estimated || g.missing {
		estimate = max(estimate, int64(math.Sqrt(float64(input))))
	}
	return min(input, estimate, g.limit)
}

// Record the SQL bound independently from any statistical refinement.
func (g groupCardinality) describe(group *PlanNode) {
	if g.limit != math.MaxInt64 {
		group.Details["predicate_group_upper_bound"] = g.limit
	}
	if g.usesHistogram {
		group.Details["group_ndv_uses_complete_singleton_support"] = true
	}
}

// A WHERE conjunction restricts a grouping column to an interval of integer
// ranks, a maximum number of non-NULL values, and possibly SQL NULL. The rank
// preserves native integer order without converting a BIGINT to float64.
type groupKeyDomain struct {
	lo, hi  uint64
	values  int64
	members map[any]struct{} // Exact literal IN set; repeated conjunctions intersect.
	null    bool
}

func (d groupKeyDomain) size() int64 {
	if d.hi < d.lo {
		return 0
	}
	if span := d.hi - d.lo; span < math.MaxInt64 {
		return min(d.values, int64(span)+1)
	}
	return d.values
}

func addDomainSizes(a, b int64) int64 {
	return a + min(b, math.MaxInt64-a)
}

func multiplyDomainSizes(a, b int64) int64 {
	if a != 0 && b > math.MaxInt64/a {
		return math.MaxInt64
	}
	return a * b
}

type groupColumn struct {
	table             *explain.VirtualTable
	meta              *db.TableColumnMeta
	name              string
	integer, unsigned bool
	join              bool
}

func newGroupColumn(table *explain.VirtualTable, meta *db.TableColumnMeta, name string) groupColumn {
	decl := strings.ToLower(meta.ColumnType)
	c := groupColumn{table: table, meta: meta, name: name}
	switch strings.ToLower(meta.DataType) {
	case "tinyint", "smallint", "mediumint", "int", "integer", "bigint":
		c.integer = integerKeyDeclaration.MatchString(decl)
		c.unsigned = strings.Contains(decl, "unsigned") || strings.Contains(decl, "zerofill")
	}
	return c
}

// CachedTableRef retains the actual FROM occurrence for self-joins. A single
// physical query block can also resolve its own unqualified catalog column.
func (c groupColumn) matches(expr parser.ExprNode) bool {
	ref := parser.ExtractColumn(expr)
	if ref == nil || ref.GetColumnNameL() != c.name {
		return false
	}
	canonical := c.table.Canonicalizer()
	if ref.Table.O != "" && canonical.Identifier(ref.Table.O) != canonical.Identifier(c.table.GetNameO()) ||
		ref.Schema.O != "" && canonical.Identifier(ref.Schema.O) != physicalRelationKey(c.table).Database {
		return false
	}
	if ref.CachedTableRef != nil {
		return ref.CachedTableRef.Source == c.table.GetTable()
	}
	return !c.join || ref.Table.O != ""
}

// Each OR branch may contribute its own non-NULL population; SQL GROUP BY
// combines any surviving NULLs into one group. A branch with no usable key
// predicate contributes an unbounded population, even if a sibling is fixed.
func (c groupColumn) bound(dnf *explain.DNFResult, hist *db.Histogram) (bound, support int64) {
	bound, support, _ = c.boundWithNullable(dnf, hist)
	return bound, support
}

func (c groupColumn) boundWithNullable(dnf *explain.DNFResult, hist *db.Histogram) (bound, support int64, nullable bool) {
	if dnf == nil || dnf.Overflow || len(dnf.Conjuncts) == 0 {
		return math.MaxInt64, -1, c.meta.IsNullable || c.join
	}
	var values int64
	var branches []groupKeyDomain
	// Only a complete, validated singleton histogram enumerates the values
	// present. A sampled histogram cannot prove a value absent.
	full := c.integer && completeIntegerSingletonForColumn(hist, c.name)
	for _, conj := range dnf.Conjuncts {
		if conj == nil {
			return math.MaxInt64, -1, c.meta.IsNullable || c.join
		}
		d := groupKeyDomain{hi: math.MaxUint64, values: math.MaxInt64, null: c.meta.IsNullable || c.join}
		for _, condition := range conj.Conditions {
			c.restrict(&d, condition)
		}
		values = addDomainSizes(values, d.size())
		nullable = nullable || d.null
		if full {
			branches = append(branches, d)
		}
	}
	support = -1
	if full {
		if count, ok := c.matchingHistogramKeys(hist, branches); ok {
			support = min(values, count)
			if nullable {
				support = addDomainSizes(support, 1)
			}
		}
	}
	if nullable {
		values = addDomainSizes(values, 1)
	}
	return values, support, nullable
}

func (c groupColumn) matchingHistogramKeys(hist *db.Histogram, branches []groupKeyDomain) (int64, bool) {
	var count int64
	for _, bucket := range hist.Buckets {
		key, _ := existenceInteger(bucket.LowerBound) // validated in validIntegerSingleton
		magnitude := uint64(key)
		if key < 0 {
			magnitude = -magnitude
		}
		rank, ok := c.integerOrdinal(key < 0, magnitude)
		if !ok {
			return 0, false
		}
		for _, d := range branches {
			_, in := d.members[rank]
			if d.values > 0 && rank >= d.lo && rank <= d.hi && (d.members == nil || in) {
				count++
				break
			}
		}
	}
	// Extra WHERE predicates can eliminate additional keys. This is the
	// domain satisfying the modeled key predicates, not a joint sample.
	return count, true
}

func (c groupColumn) restrict(d *groupKeyDomain, expr parser.ExprNode) {
	switch e := expr.(type) {
	case *parser.IsNullExpr:
		if c.matches(e.Expr) {
			if e.Not {
				d.null = false
			} else {
				d.values = 0
			}
		}
	case *parser.BinaryOperationExpr:
		op, val := e.Op, e.R
		if !c.matches(e.L) {
			if !c.matches(e.R) {
				return
			}
			val = e.L
			switch op {
			case parser.OpLT:
				op = parser.OpGT
			case parser.OpLE:
				op = parser.OpGE
			case parser.OpGT:
				op = parser.OpLT
			case parser.OpGE:
				op = parser.OpLE
			}
		}
		c.comparison(d, op, val)
	case *parser.BetweenExpr:
		if e.Not || !c.matches(e.Expr) {
			return
		}
		// BETWEEN uses a common comparison type for all three operands.
		// A string/float operand can coerce the whole integer comparison.
		if _, ok := c.integerRank(e.Left); !ok {
			return
		}
		if _, ok := c.integerRank(e.Right); !ok {
			return
		}
		c.comparison(d, parser.OpGE, e.Left)
		c.comparison(d, parser.OpLE, e.Right)
	case *parser.PatternInExpr:
		if e.Not || e.Sel != nil || !c.matches(e.Expr) {
			return
		}
		distinct := make(map[any]struct{}, len(e.List))
		ranked := c.integer
		for _, item := range e.List {
			if parser.IsNullValue(item) {
				continue
			}
			if rank, ok := c.integerRank(item); ok {
				distinct[rank] = struct{}{}
				continue
			}
			if text, ok := c.textLiteral(item); ok {
				distinct[text] = struct{}{}
				continue
			}
			if key, ok := c.exactNumericPointKey(item); ok {
				// Each literal can match at most one value. Its decimal
				// representation is not an integer rank for histogram lookup.
				distinct[key] = struct{}{}
				ranked = false
				continue
			}
			return
		}
		if ranked && d.members != nil {
			for value := range distinct {
				if _, ok := d.members[value]; !ok {
					delete(distinct, value)
				}
			}
		}
		if ranked {
			d.members = distinct
		} // Text equality follows the SQL collation.
		d.values = min(d.values, int64(len(distinct)))
		d.null = false
	}
}

func (c groupColumn) comparison(d *groupKeyDomain, op parser.Op, literal parser.ExprNode) {
	switch op {
	case parser.OpEQ, parser.OpNullEQ, parser.OpGE, parser.OpGT, parser.OpLE, parser.OpLT:
	default:
		return
	}
	if parser.IsNullValue(literal) {
		d.values = 0
		if op != parser.OpNullEQ {
			d.null = false
		}
		return
	}
	rank, ok := c.integerRank(literal)
	if !ok {
		if _, text := c.textLiteral(literal); (text || c.exactNumericPoint(literal)) && (op == parser.OpEQ || op == parser.OpNullEQ) {
			d.values = min(d.values, 1)
			d.null = false
		}
		return
	}
	d.null = false
	switch op {
	case parser.OpEQ, parser.OpNullEQ:
		d.lo = max(d.lo, rank)
		d.hi = min(d.hi, rank)
	case parser.OpLE:
		d.hi = min(d.hi, rank)
	case parser.OpGE:
		d.lo = max(d.lo, rank)
	case parser.OpLT:
		if rank == 0 {
			d.values = 0
		} else {
			d.hi = min(d.hi, rank-1)
		}
	case parser.OpGT:
		if rank == math.MaxUint64 {
			d.values = 0
		} else {
			d.lo = max(d.lo, rank+1)
		}
	}
}

func groupLiteral(expr parser.ExprNode) *parser.ValueExpr {
	for {
		switch e := expr.(type) {
		case *parser.ParenthesesExpr:
			expr = e.Expr
		case *parser.ValueExpr:
			if e.GetFlag()&parser.FlagHasParamMarker == 0 {
				return e
			}
			return nil
		default:
			return nil
		}
	}
}

func (c groupColumn) textLiteral(expr parser.ExprNode) (string, bool) {
	switch strings.ToLower(c.meta.DataType) {
	case "char", "varchar", "text", "tinytext", "mediumtext", "longtext":
		literal := groupLiteral(expr)
		if literal == nil {
			return "", false
		}
		if typ := literal.GetType(); typ != nil && typ.Tp != parser.TypeString && typ.Tp != parser.TypeVarString && typ.Tp != parser.TypeVarchar {
			return "", false
		}
		value, ok := literal.GetValue().(string)
		return value, ok
	}
	return "", false
}

// MySQL compares integer/DECIMAL operands exactly; a floating operand can
// coerce many distinct BIGINTs or DECIMALs to the same DOUBLE, so it supplies
// no singleton proof. An exact equality does not imply a discrete range.
func (c groupColumn) exactNumericPoint(expr parser.ExprNode) bool {
	_, ok := c.exactNumericPointKey(expr)
	return ok
}

func (c groupColumn) exactNumericPointKey(expr parser.ExprNode) (string, bool) {
	dataType := strings.ToLower(c.meta.DataType)
	if !c.integer && dataType != "decimal" && dataType != "numeric" {
		return "", false
	}
	neg := false
	for {
		if paren, ok := expr.(*parser.ParenthesesExpr); ok {
			expr = paren.Expr
			continue
		}
		if unary, ok := expr.(*parser.UnaryOperationExpr); ok && (unary.Op == parser.OpMinus || unary.Op == parser.OpPlus) {
			if unary.Op == parser.OpMinus {
				neg = !neg
			}
			expr = unary.V
			continue
		}
		break
	}
	literal := groupLiteral(expr)
	if literal == nil {
		return "", false
	}
	switch {
	case literal.Kind() == parser.KindInt64:
		raw := fmt.Sprint(literal.GetValue())
		return canonicalDecimalKey(raw, neg), true
	case literal.Kind() == parser.KindUint64:
		raw := fmt.Sprint(literal.GetValue())
		return canonicalDecimalKey(raw, neg), true
	case literal.GetType() != nil && literal.GetType().Tp == parser.TypeNewDecimal:
		raw := fmt.Sprint(literal.GetValue())
		return canonicalDecimalKey(raw, neg), true
	default:
		return "", false
	}
}

func canonicalDecimalKey(raw string, neg bool) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "-") {
		neg = !neg
		s = s[1:]
	} else if strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	intPart, fracPart, hasDot := strings.Cut(s, ".")
	intPart = strings.TrimLeft(intPart, "0")
	if intPart == "" {
		intPart = "0"
	}
	if hasDot {
		fracPart = strings.TrimRight(fracPart, "0")
	}
	if intPart == "0" && fracPart == "" {
		return "0"
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	b.WriteString(intPart)
	if fracPart != "" {
		b.WriteByte('.')
		b.WriteString(fracPart)
	}
	return b.String()
}

func (c groupColumn) integerRank(expr parser.ExprNode) (uint64, bool) {
	if !c.integer || expr == nil || expr.GetFlag()&parser.FlagHasParamMarker != 0 {
		return 0, false
	}
	for {
		if paren, ok := expr.(*parser.ParenthesesExpr); ok {
			expr = paren.Expr
			continue
		}
		break
	}
	negative := false
	if unary, ok := expr.(*parser.UnaryOperationExpr); ok {
		if unary.Op != parser.OpMinus && unary.Op != parser.OpPlus {
			return 0, false
		}
		negative = unary.Op == parser.OpMinus
		expr = unary.V
	}
	var magnitude uint64
	switch n := parser.ExtractValueFromExpr(expr).(type) {
	case int64:
		if n < 0 {
			negative = !negative
			magnitude = -uint64(n)
		} else {
			magnitude = uint64(n)
		}
	case uint64:
		magnitude = n
	default:
		return 0, false
	}
	return c.integerOrdinal(negative, magnitude)
}

func (c groupColumn) integerOrdinal(negative bool, magnitude uint64) (uint64, bool) {
	if c.unsigned {
		return magnitude, !negative || magnitude == 0
	}
	const sign = uint64(1) << 63
	if negative {
		return sign - magnitude, magnitude <= sign
	}
	return sign + magnitude, magnitude < sign
}

// A join can add duplicates and NULL-extended rows. Only the enclosing WHERE
// applies to every output row; an ON predicate on a preserved side does not.
func (b *InternalWhatIfBackend) joinGroupBound(query *LogicalQuery) int64 {
	stmt, ok := query.Statement.(*parser.SelectStmt)
	if !ok || stmt.GroupBy == nil || stmt.GroupBy.Rollup || stmt.Where == nil {
		return math.MaxInt64
	}
	upper := int64(1)
	for _, field := range query.Root.GroupFields.All() {
		bound := int64(math.MaxInt64)
		if field.Column != nil && !field.IsExpr {
			for _, source := range query.Tables {
				if source.Node == nil || !source.Node.IsPhysical() || !existenceColumnBelongsTo(field.Column, source) {
					continue
				}
				info := b.tableInfoForLogical(source)
				if info != nil {
					name := field.Name()
					if meta := info.GetColumn(name); meta != nil {
						column := newGroupColumn(source.Node, meta, name)
						column.join = true
						bound, _ = column.bound(query.Root.GetWhereDNF(), nil)
					}
				}
				break
			}
		}
		upper = multiplyDomainSizes(upper, bound)
	}
	return upper
}
