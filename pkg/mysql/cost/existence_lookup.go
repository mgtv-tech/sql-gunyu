package cost

import (
	"encoding/json"
	"math"
	"regexp"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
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

// existenceLookupPopulation describes eligible inner rows per parent binding.
// coverage estimates the parent population reachable by this lookup.
type existenceLookupPopulation struct {
	lookup           *PlanNode
	mean             float64
	coverage         float64
	repeatedBindings bool
	exactLeafHit     bool
	childBindings    map[string]int64
}

func (b *InternalWhatIfBackend) parameterizedExistenceLookup(subquery *LogicalSubquery, parent, table *LogicalTable,
	nestedPredicate parser.ExprNode, design *PhysicalDesign, options OptimizeOptions, bindings map[string]int64) *existenceLookupPopulation {
	info, parentInfo := b.tableInfoForLogical(table), b.tableInfoForLogical(parent)
	if info == nil || info.Meta == nil || parentInfo == nil || len(info.Meta.Partitions) != 0 {
		return nil
	}
	var parentKey, innerKey string
	parentSelectivity, selectivity := 1.0, 1.0
	columns := make(map[string]bool)
	childBindings := existenceParentBindings(table)
	countedParentBindings := make(map[string]bool)
	canonical := parent.Node.Canonicalizer()
	parentName := canonical.Identifier(parent.Alias)
	for _, correlation := range subquery.Correlations {
		inner, ref, ok := splitInnerOuterCorrelation(correlation)
		if !ok || correlation.Op != parser.OpEQ || inner.TableID != table.ID || canonical.Identifier(ref.Table) != parentName || columns[inner.Column] {
			return nil
		}
		left, right := info.GetColumn(inner.Column), parentInfo.GetColumn(ref.Column)
		if left == nil || right == nil || left.IsNullable || right.IsNullable ||
			left.DataTypeClass != db.ColumnDataTypeInt || right.DataTypeClass != db.ColumnDataTypeInt ||
			!sameIntegerKeyType(left.ColumnType, right.ColumnType) {
			return nil
		}
		columns[inner.Column] = true
		if value, bound := bindings[ref.Column]; bound {
			frequency, known := existenceEqualityFrequency(info, inner.Column, value)
			if !known {
				return nil
			}
			selectivity *= frequency
			if childBindings == nil {
				childBindings = make(map[string]int64)
			}
			childBindings[inner.Column] = value
			if !countedParentBindings[ref.Column] {
				frequency, known := existenceEqualityFrequency(parentInfo, ref.Column, value)
				if !known {
					return nil
				}
				parentSelectivity *= frequency
				countedParentBindings[ref.Column] = true
			}
			continue
		}
		// A single-column NDV cannot estimate distinct varying tuples.
		if parentKey != "" {
			return nil
		}
		parentKey, innerKey = ref.Column, inner.Column
	}

	dnf := table.Node.GetWhereDNF()
	local, nestedPredicates := 0, 0
	if dnf != nil && len(dnf.Conjuncts) > 0 {
		if dnf.Overflow || len(dnf.Conjuncts) != 1 || dnf.Conjuncts[0] == nil {
			return nil
		}
		conjunct := dnf.Conjuncts[0]
		for _, condition := range conjunct.OtherConditions.Data() {
			if condition != nestedPredicate {
				return nil
			}
			nestedPredicates++
		}
		for _, condition := range conjunct.OpConditions.Data() {
			if condition == nil || condition.Code != explain.OpConditionCodeEq {
				return nil
			}
			if condition.Value == nil && columns[condition.ColumnL] {
				continue
			}
			if columns[condition.ColumnL] || !fixedOrderKeyValue(info, condition.ColumnL, condition.Value) {
				return nil
			}
			frequency, known := existenceEqualityFrequency(info, condition.ColumnL, condition.Value)
			if !known {
				return nil
			}
			local++
			columns[condition.ColumnL] = true
			selectivity *= frequency
		}
	}
	if countConjuncts(subquery.CorrelationExpr) != len(subquery.Correlations)+local+nestedPredicates ||
		!existenceCorrelationsBelongTo(subquery.CorrelationExpr, table, parent) {
		return nil
	}
	lookup, _, _ := b.chooseParameterizedLookup(table, subquery.Correlations, nil, design, &PlanNode{}, options, len(columns), nil)
	if len(lookup.Children) != 0 || lookup.Details["matched_prefix"] != len(columns) {
		return nil
	}
	population := &existenceLookupPopulation{lookup: lookup, childBindings: childBindings, repeatedBindings: parentKey == "", coverage: 1}
	filteredRows := float64(info.GetTableRows()) * selectivity
	if parentSelectivity == 0 || filteredRows == 0 {
		return population
	}
	parentKeys := 1.0
	if parentKey != "" {
		outerNDV, unique := existenceKeyNDV(parentInfo, parentKey)
		innerNDV, _ := existenceKeyNDV(info, innerKey)
		if outerNDV <= 0 || innerNDV <= 0 {
			return nil
		}
		population.repeatedBindings = !unique
		parentKeys = outerNDV
		// Filtering a unique key's table removes one key for each removed row.
		// For a repeated key, a row fraction alone does not prove NDV shrinks.
		if unique {
			parentKeys = math.Max(1, outerNDV*parentSelectivity)
		}
		sharedKeys := math.Min(innerNDV, filteredRows)
		overlap, parentMass, known := completeIntegerDomainOverlap(parentInfo.GetColumnHistogram(parentKey), info.GetColumnHistogram(innerKey))
		if known {
			sharedKeys = math.Min(sharedKeys, float64(overlap))
			// Without another parent filter, the outer buckets describe exactly
			// the rows supplying bindings. The intersection's row mass includes
			// each outer key's multiplicity. Additional inner filters can only
			// remove matches from this common domain.
			where := parent.Node.GetWhereExpr()
			if countConjuncts(where) == 1 && isPositiveExistsConjunct(where, subquery) {
				population.coverage = parentMass
				population.exactLeafHit = local == 0 && len(subquery.Correlations) == 1 && nestedPredicate == nil
				perKey := filteredRows / math.Max(1, float64(overlap))
				population.mean = parentMass * math.Min(perKey, float64(lookup.RowsExamined))
				return population
			}
		}
		population.coverage = math.Min(1, sharedKeys/parentKeys)
	}
	population.mean = math.Min(filteredRows/parentKeys, population.coverage*float64(lookup.RowsExamined))
	return population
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

func sameIntegerKeyType(left, right string) bool {
	if left == right {
		return left != ""
	}
	l := integerKeyDeclaration.FindStringSubmatch(left)
	r := integerKeyDeclaration.FindStringSubmatch(right)
	return l != nil && r != nil && l[1] == r[1] && (l[3] == "") == (r[3] == "")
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

// A partial sample supplies positive value evidence. Only a complete numeric
// singleton histogram can prove that a value is absent; sample extrema cannot.
func existenceEqualityFrequency(info *db.TableInfo, column string, value any) (float64, bool) {
	meta := info.GetColumn(column)
	if meta == nil {
		return 0, false
	}
	if meta.DataTypeClass != db.ColumnDataTypeInt {
		if meta.DataTypeClass != db.ColumnDataTypeString {
			return 0, false
		}
		// The shared marginal estimator understands string collations. Only a
		// positive observation is usable here for noninteger keys.
		f, known := workEqualityMarginal(&explain.OpCondition{ColumnL: column, Value: value}, info)
		return f, known && f > 0
	}
	key, ok := existenceInteger(value)
	if !ok {
		return 0, false
	}
	h := info.GetColumnHistogram(column)
	if validIntegerSingleton(h) {
		previous := 0.0
		for _, bucket := range h.Buckets {
			v, _ := existenceInteger(bucket.LowerBound)
			if v == key {
				return bucket.Frequency - previous, true
			}
			previous = bucket.Frequency
		}
		if h.SamplingRate == 1 {
			return 0, true
		}
	}
	// Compare integer representations directly. Float comparison can merge
	// adjacent BIGINT values even when the page supplies exact integers.
	var matches, observed int64
	for _, page := range info.GetStats().GetPageSamples() {
		if page == nil {
			continue
		}
		for _, row := range page.Rows {
			v, present := row[column]
			if !present {
				for name, value := range row {
					if strings.EqualFold(name, column) {
						v, present = value, true
						break
					}
				}
			}
			if !present {
				return 0, false
			}
			if v != nil {
				sampled, valid := existenceInteger(v)
				if !valid {
					return 0, false
				}
				if sampled == key {
					matches++
				}
			}
			observed++
		}
	}
	if matches == 0 {
		return 0, false
	}
	return float64(matches) / float64(observed), true
}

func existenceInteger(value any) (int64, bool) {
	switch v := value.(type) {
	case json.Number:
		n, err := v.Int64()
		return n, err == nil
	case float64:
		// JSON decoded into any may already have rounded a larger integer.
		return int64(v), math.Abs(v) < 1<<53 && math.Trunc(v) == v
	case float32:
		return int64(v), math.Abs(float64(v)) < 1<<24 && math.Trunc(float64(v)) == float64(v)
	default:
		return integerCostValue(value)
	}
}

func validIntegerSingleton(h *db.Histogram) bool {
	if h == nil || (h.DataType != "numeric" && h.DataType != "int" && h.DataType != "uint") ||
		h.HistogramType != "singleton" || len(h.Buckets) == 0 {
		return false
	}
	var previousKey int64
	var previousFrequency float64
	for i, bucket := range h.Buckets {
		key, valid := existenceInteger(bucket.LowerBound)
		if !valid || (i > 0 && key <= previousKey) || !(bucket.Frequency > previousFrequency && bucket.Frequency <= 1) {
			return false
		}
		previousKey, previousFrequency = key, bucket.Frequency
	}
	return previousFrequency == 1
}

// Ordered singleton buckets let us intersect two complete integer key domains
// without converting BIGINTs to float64 or allocating a second set of keys.
func completeIntegerDomainOverlap(left, right *db.Histogram) (keys int, parentMass float64, known bool) {
	if !validIntegerSingleton(left) || left.SamplingRate != 1 || !validIntegerSingleton(right) || right.SamplingRate != 1 {
		return 0, 0, false
	}
	for i, j := 0, 0; i < len(left.Buckets) && j < len(right.Buckets); {
		a, _ := existenceInteger(left.Buckets[i].LowerBound)
		b, _ := existenceInteger(right.Buckets[j].LowerBound)
		if a == b {
			keys++
			frequency := left.Buckets[i].Frequency
			if i > 0 {
				frequency -= left.Buckets[i-1].Frequency
			}
			parentMass += frequency
		}
		if a <= b {
			i++
		}
		if b <= a {
			j++
		}
	}
	return keys, math.Min(1, parentMass), true
}
