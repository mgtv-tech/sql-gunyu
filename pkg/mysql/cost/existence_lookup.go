package cost

import (
	"encoding/json"
	"math"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// EvidenceTier classifies the statistical provenance of a semi-join population
// estimate. EvidenceHeuristic allows constructing physical FirstMatch
// candidates while strictly forbidding outer LIMIT early-stop discounting.
type EvidenceTier uint8

const (
	evidenceTierUnset EvidenceTier = iota
	EvidenceHeuristic
	EvidenceStatistical
	EvidenceObserved
)

func minEvidenceTier(a, b EvidenceTier) EvidenceTier {
	if a == evidenceTierUnset {
		return b
	}
	if b == evidenceTierUnset {
		return a
	}
	if a < b {
		return a
	}
	return b
}

// SemiJoinLogicalPop physically separates outer non-nullability, parent key
// domain coverage, qualified witness mean, and final outer survival probability
// (OuterHitRate) so downstream operators never apply double Poisson discounting.
type SemiJoinLogicalPop struct {
	NonNullOuterFrac float64
	DomainCoverage   float64
	QualifiedMean    float64
	OuterHitRate     float64
	RepeatedOuterKey bool
	ExactLeafHit     bool
	HasNullableSide  bool
	Tier             EvidenceTier
}

// existenceLookupPopulation describes eligible inner rows per parent binding.
// coverage estimates the parent population reachable by this lookup.
type existenceLookupPopulation struct {
	lookup              *PlanNode
	binding             *ParameterizedIndexBinding
	fanout              refFanout
	parentKeys          float64
	ndvQualUpper        float64
	mean                float64
	coverage            float64
	domainCoverage      float64
	nonNullOuterFrac    float64
	innerNonNullFrac    float64
	repeatedBindings    bool
	exactLeafHit        bool
	hasNullableSide     bool
	unconditionedFanout bool
	useThreeStageWork   bool
	tier                EvidenceTier
	logicalPop          SemiJoinLogicalPop
	childBindings       map[string]int64
	typedChildBindings  map[string]TypedConstant
}

type existenceLookupRequest struct {
	subquery         *LogicalSubquery
	parent, table    *LogicalTable
	info, parentInfo *db.TableInfo
	allowedNested    map[parser.ExprNode]bool
	parentRedundant  map[parser.ExprNode]bool
	singleOuterTable bool
	design           *PhysicalDesign
	options          OptimizeOptions
	bindings         map[string]int64
	typedBindings    map[string]TypedConstant
	sampleCache      *db.SampleMatchCache
}

type existenceLookupSpec struct {
	parentKey              string
	innerKey               string
	varyingParentCols      []string
	varyingInnerCols       []string
	corrInnerCols          map[string]bool
	sortedCorrInnerCols    []string
	corrOuterByInner       map[string]string
	localEqCols            map[string]bool
	sortedLocalEqCols      []string
	localEqConds           map[string]*explain.OpCondition
	localEqSel             map[string]float64
	localRangeByCol        map[string][]*explain.OpCondition
	sortedLocalRangeCols   []string
	localRangeSelByCol     map[string]float64
	localInByCol           map[string][]*explain.OpCondition
	sortedLocalInCols      []string
	localInSelByCol        map[string]float64
	otherLocalConds        []*explain.OpCondition
	otherLocalExprs        []parser.ExprNode
	parentSelectivity      float64
	innerSelectivity       float64
	eqOnlyInnerSelectivity float64
	nonNullOuterFrac       float64
	nonNullOuterSet        bool
	innerNonNullFrac       float64
	innerNonNullSet        bool
	hasNullableSide        bool
	hasGeneralizedFeatures bool
	tier                   EvidenceTier
	tierSet                bool
	columns                map[string]bool
	childBindings          map[string]int64
	typedChildBindings     map[string]TypedConstant
	countedParentBindings  map[string]bool
	localPredicates        int
	nestedPredicates       int
}

func (b *InternalWhatIfBackend) parameterizedExistenceLookup(subquery *LogicalSubquery, parent, table *LogicalTable,
	nestedPredicate parser.ExprNode, design *PhysicalDesign, options OptimizeOptions, bindings map[string]int64) *existenceLookupPopulation {
	var allowed map[parser.ExprNode]bool
	if nestedPredicate != nil {
		allowed = map[parser.ExprNode]bool{nestedPredicate: true}
	}
	return b.parameterizedExistenceLookupWithNested(subquery, parent, table, allowed, nil, true, design, options, bindings)
}

func (b *InternalWhatIfBackend) parameterizedExistenceLookupWithNested(subquery *LogicalSubquery, parent, table *LogicalTable,
	allowedNested, parentRedundant map[parser.ExprNode]bool, singleOuterTable bool,
	design *PhysicalDesign, options OptimizeOptions, bindings map[string]int64) *existenceLookupPopulation {
	return b.parameterizedExistenceLookupTyped(subquery, parent, table, allowedNested, parentRedundant, singleOuterTable, design, options, bindings, nil)
}

func (b *InternalWhatIfBackend) parameterizedExistenceLookupTyped(subquery *LogicalSubquery, parent, table *LogicalTable,
	allowedNested, parentRedundant map[parser.ExprNode]bool, singleOuterTable bool,
	design *PhysicalDesign, options OptimizeOptions, bindings map[string]int64, typedBindings map[string]TypedConstant) *existenceLookupPopulation {
	return b.parameterizedExistenceLookupWithChildHit(subquery, parent, table, allowedNested, parentRedundant, singleOuterTable, design, options, bindings, typedBindings, 1.0, false)
}

func (b *InternalWhatIfBackend) parameterizedExistenceLookupWithChildHit(subquery *LogicalSubquery, parent, table *LogicalTable,
	allowedNested, parentRedundant map[parser.ExprNode]bool, singleOuterTable bool,
	design *PhysicalDesign, options OptimizeOptions, bindings map[string]int64, typedBindings map[string]TypedConstant,
	childHit float64, hasChildren bool) *existenceLookupPopulation {
	parentInfo := b.tableInfoForLogical(parent)
	if typedBindings == nil && len(bindings) > 0 {
		typedBindings = make(map[string]TypedConstant, len(bindings))
		for col, val := range bindings {
			typedBindings[col] = TypedConstant{Kind: TypedConstInt, IntVal: val, RawVal: val}
		}
	}
	req := existenceLookupRequest{
		subquery:         subquery,
		parent:           parent,
		table:            table,
		sampleCache:      b.SampleMatchCache(),
		info:             b.tableInfoForLogical(table),
		parentInfo:       parentInfo,
		allowedNested:    allowedNested,
		parentRedundant:  parentRedundant,
		singleOuterTable: singleOuterTable,
		design:           design,
		options:          options,
		bindings:         bindings,
		typedBindings:    typedBindings,
	}
	spec, ok := extractExistenceLookupSpec(req)
	if !ok {
		return nil
	}
	// Preserve exact legacy fast-path when all predicates are pure statistical
	// equalities and an exact full-width index covers every bound column.
	if !spec.hasGeneralizedFeatures && !spec.hasNullableSide && len(spec.varyingParentCols) <= 1 && spec.tier == EvidenceStatistical {
		if lookup, unconditioned, exactOK := b.chooseExactExistenceRef(req, spec); exactOK {
			pop := estimateExistencePopulation(req, spec, lookup, unconditioned)
			if pop != nil {
				return pop
			}
		}
	}
	return b.chooseFourStageExistencePopulation(req, spec, childHit, hasChildren)
}

func extractExistenceLookupSpec(req existenceLookupRequest) (*existenceLookupSpec, bool) {
	if req.info == nil || req.info.Meta == nil || req.parentInfo == nil || len(req.info.Meta.Partitions) != 0 {
		return nil, false
	}
	spec := &existenceLookupSpec{
		corrInnerCols:          make(map[string]bool),
		corrOuterByInner:       make(map[string]string),
		localEqCols:            make(map[string]bool),
		localEqConds:           make(map[string]*explain.OpCondition),
		localEqSel:             make(map[string]float64),
		localRangeByCol:        make(map[string][]*explain.OpCondition),
		localRangeSelByCol:     make(map[string]float64),
		localInByCol:           make(map[string][]*explain.OpCondition),
		localInSelByCol:        make(map[string]float64),
		parentSelectivity:      1,
		innerSelectivity:       1,
		eqOnlyInnerSelectivity: 1,
		nonNullOuterFrac:       1,
		nonNullOuterSet:        true,
		innerNonNullFrac:       1,
		innerNonNullSet:        true,
		tier:                   EvidenceStatistical,
		tierSet:                true,
		columns:                make(map[string]bool),
		childBindings:          existenceParentBindings(req.table),
		typedChildBindings:     existenceParentTypedBindings(req.table, req.info),
		countedParentBindings:  make(map[string]bool),
	}
	if !extractExistenceCorrelations(req, spec) {
		return nil, false
	}
	if !extractExistenceLocalPredicates(req, spec) {
		return nil, false
	}
	if countConjuncts(req.subquery.CorrelationExpr) != len(req.subquery.Correlations)+spec.localPredicates+spec.nestedPredicates ||
		!existenceCorrelationsBelongTo(req.subquery.CorrelationExpr, req.table, req.parent) {
		return nil, false
	}
	return spec, true
}

func extractExistenceCorrelations(req existenceLookupRequest, spec *existenceLookupSpec) bool {
	canonical := req.parent.Node.Canonicalizer()
	parentName := canonical.Identifier(req.parent.Alias)
	for _, correlation := range req.subquery.Correlations {
		inner, ref, ok := splitInnerOuterCorrelation(correlation)
		if !ok || inner.TableID != req.table.ID ||
			canonical.Identifier(ref.Table) != parentName || spec.columns[inner.Column] {
			return false
		}
		left, right := req.info.GetColumn(inner.Column), req.parentInfo.GetColumn(ref.Column)
		compat := CheckCorrelationCompatibility(left, right, correlation.Op)
		if !compat.IndexRefUsable {
			return false
		}
		// Null-safe <=> on any nullable column must never eliminate outer NULLs
		// or be treated as a unique single-row equality lookup.
		if compat.NullSafeMatch && compat.HasNullableSide {
			return false
		}
		if compat.HasNullableSide {
			outerNullable := right.IsNullable && !tableColumnRejectsNull(req.parent, ref.Column)
			innerNullable := left.IsNullable && !tableColumnRejectsNull(req.table, inner.Column)
			if outerNullable {
				frac, _ := columnNonNullFraction(req.parentInfo, ref.Column)
				spec.nonNullOuterFrac *= frac
				spec.hasNullableSide = true
			}
			if innerNullable {
				frac, _ := columnNonNullFraction(req.info, inner.Column)
				spec.innerNonNullFrac *= frac
				spec.hasNullableSide = true
			}
			if spec.hasNullableSide {
				spec.tier = EvidenceHeuristic
			}
		}
		spec.columns[inner.Column] = true
		spec.corrInnerCols[inner.Column] = true
		spec.corrOuterByInner[inner.Column] = ref.Column
		if tc, bound := req.typedBindings[ref.Column]; bound {
			if applyBoundCorrelationTypedConstant(req, spec, inner.Column, ref.Column, tc) {
				continue
			}
			if left.DataTypeClass == db.ColumnDataTypeInt {
				return false
			}
			// Non-integer propagated constant without histogram/sample observation:
			// fall through as a varying correlation column under heuristic tier.
			spec.tier = EvidenceHeuristic
			spec.hasGeneralizedFeatures = true
		}
		spec.varyingParentCols = append(spec.varyingParentCols, ref.Column)
		spec.varyingInnerCols = append(spec.varyingInnerCols, inner.Column)
		if len(spec.varyingParentCols) == 1 {
			spec.parentKey, spec.innerKey = ref.Column, inner.Column
		} else {
			spec.parentKey, spec.innerKey = "", ""
			spec.tier = EvidenceHeuristic
			spec.hasGeneralizedFeatures = true
		}
	}
	spec.sortedCorrInnerCols = make([]string, 0, len(spec.corrInnerCols))
	for col := range spec.corrInnerCols {
		spec.sortedCorrInnerCols = append(spec.sortedCorrInnerCols, col)
	}
	sort.Strings(spec.sortedCorrInnerCols)
	return len(spec.corrInnerCols) > 0
}

func applyBoundCorrelationTypedConstant(req existenceLookupRequest, spec *existenceLookupSpec, innerCol, parentCol string, tc TypedConstant) bool {
	frequency, known := existenceEqualityFrequencyWithCache(req.info, innerCol, tc.RawVal, req.sampleCache)
	if !known {
		return false
	}
	spec.innerSelectivity *= frequency
	spec.eqOnlyInnerSelectivity *= frequency
	if spec.typedChildBindings == nil {
		spec.typedChildBindings = make(map[string]TypedConstant)
	}
	spec.typedChildBindings[innerCol] = tc
	if tc.Kind == TypedConstInt {
		if spec.childBindings == nil {
			spec.childBindings = make(map[string]int64)
		}
		spec.childBindings[innerCol] = tc.IntVal
	}
	if !spec.countedParentBindings[parentCol] {
		parentFreq, known := existenceEqualityFrequencyWithCache(req.parentInfo, parentCol, tc.RawVal, req.sampleCache)
		if !known {
			return false
		}
		spec.parentSelectivity *= parentFreq
		spec.countedParentBindings[parentCol] = true
	}
	return true
}

func stableLocalPredicateExpr(expr parser.ExprNode, table *LogicalTable) bool {
	if expr == nil || table == nil || table.Node == nil {
		return false
	}
	var walk func(parser.ExprNode) bool
	walk = func(e parser.ExprNode) bool {
		switch node := e.(type) {
		case nil, *parser.ValueExpr:
			return true
		case *parser.ColumnNameExpr:
			return existenceColumnBelongsTo(node.Name, table)
		case *parser.ParenthesesExpr:
			return walk(node.Expr)
		case *parser.BinaryOperationExpr:
			return walk(node.L) && walk(node.R)
		case *parser.UnaryOperationExpr:
			return walk(node.V)
		case *parser.IsNullExpr:
			return walk(node.Expr)
		case *parser.IsTruthExpr:
			return walk(node.Expr)
		case *parser.BetweenExpr:
			return walk(node.Expr) && walk(node.Left) && walk(node.Right)
		case *parser.PatternInExpr:
			if node.Sel != nil || !walk(node.Expr) {
				return false
			}
			for _, item := range node.List {
				if !walk(item) {
					return false
				}
			}
			return true
		case *parser.PatternLikeOrIlikeExpr:
			return walk(node.Expr) && walk(node.Pattern)
		case *parser.CaseExpr:
			if !walk(node.Value) || !walk(node.ElseClause) {
				return false
			}
			for _, wc := range node.WhenClauses {
				if wc == nil || !walk(wc.Expr) || !walk(wc.Result) {
					return false
				}
			}
			return true
		default:
			return false
		}
	}
	return walk(expr)
}

func extractExistenceLocalPredicates(req existenceLookupRequest, spec *existenceLookupSpec) bool {
	dnf := req.table.Node.GetWhereDNF()
	if dnf == nil || len(dnf.Conjuncts) == 0 {
		return true
	}
	if dnf.Overflow || len(dnf.Conjuncts) != 1 || dnf.Conjuncts[0] == nil {
		return false
	}
	conjunct := dnf.Conjuncts[0]
	seenLocalExpr := make(map[parser.ExprNode]bool)
	recordLocalExpr := func(expr parser.ExprNode) {
		if expr == nil {
			spec.localPredicates++
			return
		}
		if !seenLocalExpr[expr] {
			seenLocalExpr[expr] = true
			spec.localPredicates++
		}
	}

	for _, condition := range conjunct.OtherConditions.Data() {
		if req.allowedNested[condition] {
			spec.nestedPredicates++
			continue
		}
		if expressionContainsSubquery(condition) ||
			expressionReferencesTables(condition, req.subquery.OuterTableNames) ||
			!stableLocalPredicateExpr(condition, req.table) {
			return false
		}
		spec.otherLocalExprs = append(spec.otherLocalExprs, condition)
		recordLocalExpr(condition)
		spec.innerSelectivity *= clamp01(estimateExprTreeSelectivityWithCache(condition, req.info, req.sampleCache))
		spec.tier = EvidenceHeuristic
		spec.hasGeneralizedFeatures = true
	}

	for _, condition := range conjunct.OpConditions.Data() {
		if condition == nil {
			return false
		}
		switch condition.Code {
		case explain.OpConditionCodeEq:
			if condition.Value == nil {
				if isKnownCorrelationEquality(condition.Expr, req.table, req.parent, spec.corrInnerCols) {
					continue
				}
				if condition.Expr != nil && !expressionReferencesTables(condition.Expr, req.subquery.OuterTableNames) &&
					stableLocalPredicateExpr(condition.Expr, req.table) {
					spec.otherLocalExprs = append(spec.otherLocalExprs, condition.Expr)
					recordLocalExpr(condition.Expr)
					spec.innerSelectivity *= COND_FILTER_EQUALITY
					spec.tier = EvidenceHeuristic
					spec.hasGeneralizedFeatures = true
					continue
				}
				return false
			}
			if spec.corrInnerCols[condition.ColumnL] || spec.localEqCols[condition.ColumnL] ||
				!fixedOrderKeyValue(req.info, condition.ColumnL, condition.Value) {
				return false
			}
			frequency, known := existenceLocalEqualityFrequencyWithCache(req.info, condition, req.sampleCache)
			if !known {
				// Enforce statistical provenance: if page samples were collected
				// and failed to observe the value (or contained corrupt/unsupported
				// data), never silently override with 1/NDV. Likewise reject when
				// column NDV is missing (0) or string collation metadata is absent.
				if len(req.info.GetStats().GetPageSamples()) > 0 {
					return false
				}
				meta := req.info.GetColumn(condition.ColumnL)
				if meta != nil && meta.DataTypeClass == db.ColumnDataTypeString {
					if meta.CharacterSetName == "" || meta.CollationName == "" {
						return false
					}
				}
				colStats := req.info.GetColumnStats(condition.ColumnL)
				if colStats == nil || colStats.DistinctCount <= 0 {
					return false
				}
				frequency = clamp01(1.0 / float64(colStats.DistinctCount))
				spec.tier = EvidenceHeuristic
				spec.hasGeneralizedFeatures = true
			}
			recordLocalExpr(condition.Expr)
			spec.columns[condition.ColumnL] = true
			spec.localEqCols[condition.ColumnL] = true
			spec.localEqConds[condition.ColumnL] = condition
			spec.localEqSel[condition.ColumnL] = frequency
			spec.innerSelectivity *= frequency
			spec.eqOnlyInnerSelectivity *= frequency

		case explain.OpConditionCodeRange:
			if condition.Expr == nil || expressionReferencesTables(condition.Expr, req.subquery.OuterTableNames) ||
				!stableLocalPredicateExpr(condition.Expr, req.table) {
				return false
			}
			lower, upper, _, _ := rangeBoundsForOpCondition(condition, condition.ColumnL)
			if numericComparisonOnStringKey(req.info, condition.ColumnL, lower) ||
				numericComparisonOnStringKey(req.info, condition.ColumnL, upper) {
				return false
			}
			spec.localRangeByCol[condition.ColumnL] = append(spec.localRangeByCol[condition.ColumnL], condition)
			recordLocalExpr(condition.Expr)
			spec.tier = EvidenceHeuristic
			spec.hasGeneralizedFeatures = true

		case explain.OpConditionCodeIn:
			if condition.Expr == nil || expressionReferencesTables(condition.Expr, req.subquery.OuterTableNames) ||
				!stableLocalPredicateExpr(condition.Expr, req.table) {
				return false
			}
			inExpr, ok := unwrapParenExpr(condition.Expr).(*parser.PatternInExpr)
			if !ok || inExpr == nil || inExpr.Not || inExpr.Sel != nil {
				return false
			}
			spec.localInByCol[condition.ColumnL] = append(spec.localInByCol[condition.ColumnL], condition)
			recordLocalExpr(condition.Expr)
			spec.tier = EvidenceHeuristic
			spec.hasGeneralizedFeatures = true

		case explain.OpConditionCodeLike, explain.OpConditionCodeLikeWild, explain.OpConditionCodeOther:
			if condition.Expr != nil && (expressionReferencesTables(condition.Expr, req.subquery.OuterTableNames) ||
				!stableLocalPredicateExpr(condition.Expr, req.table)) {
				return false
			}
			spec.otherLocalConds = append(spec.otherLocalConds, condition)
			recordLocalExpr(condition.Expr)
			spec.innerSelectivity *= estimateOpConditionLocalSelectivity(condition, req.info)
			spec.tier = EvidenceHeuristic
			spec.hasGeneralizedFeatures = true

		default:
			return false
		}
	}

	// Deterministic sorted column lists and selectivity aggregation for range / IN.
	spec.sortedLocalEqCols = make([]string, 0, len(spec.localEqCols))
	for col := range spec.localEqCols {
		spec.sortedLocalEqCols = append(spec.sortedLocalEqCols, col)
	}
	sort.Strings(spec.sortedLocalEqCols)

	spec.sortedLocalRangeCols = make([]string, 0, len(spec.localRangeByCol))
	for col := range spec.localRangeByCol {
		spec.sortedLocalRangeCols = append(spec.sortedLocalRangeCols, col)
	}
	sort.Strings(spec.sortedLocalRangeCols)
	for _, col := range spec.sortedLocalRangeCols {
		sel := clamp01(estimateRangeSelectivityForIndexConjunctWithCache(conjunct, col, req.info, nil, req.sampleCache))
		spec.localRangeSelByCol[col] = sel
		spec.innerSelectivity *= sel
	}

	spec.sortedLocalInCols = make([]string, 0, len(spec.localInByCol))
	for col := range spec.localInByCol {
		spec.sortedLocalInCols = append(spec.sortedLocalInCols, col)
	}
	sort.Strings(spec.sortedLocalInCols)
	for _, col := range spec.sortedLocalInCols {
		sel := 1.0
		seenExpr := make(map[parser.ExprNode]bool)
		for _, c := range spec.localInByCol[col] {
			if c == nil || c.Expr == nil || seenExpr[c.Expr] {
				continue
			}
			seenExpr[c.Expr] = true
			if inExpr, ok := unwrapParenExpr(c.Expr).(*parser.PatternInExpr); ok && inExpr != nil {
				if countDistinctNonNullInValues(inExpr, req.info.GetColumn(col)) == 0 {
					sel = 0
					break
				}
				sel *= clamp01(estimateInSelectivityWithCache(inExpr, req.info, req.sampleCache))
			} else {
				sel *= clamp01(estimateExprTreeSelectivityWithCache(c.Expr, req.info, req.sampleCache))
			}
		}
		sel = clamp01(sel)
		spec.localInSelByCol[col] = sel
		spec.innerSelectivity *= sel
	}
	return true
}

// chooseFourStageExistencePopulation evaluates every visible candidate index on
// req.table using BindParameterizedIndexAccess and three-stage FirstMatchProbeWork,
// picking the cheapest physical probe while preserving physical-design-invariant
// logical population metrics (DomainCoverage and OuterHitRate).
func (b *InternalWhatIfBackend) chooseFourStageExistencePopulation(req existenceLookupRequest,
	spec *existenceLookupSpec, childHit float64, hasChildren bool) *existenceLookupPopulation {
	tableKey := logicalRelationKey(req.table)
	_, tableDesign := req.design.tableDesign(tableKey)
	resolved, err := resolveLogicalTableIndexes(req.design, req.table, IndexScopeJoin, req.options.PlanConstraints)
	if err != nil {
		return nil
	}
	supplied := b.suppliedRefRows(req.subquery, req.parent, req.bindings)
	costCtx := NewCostContext(b.DBCtx)
	costCtx.wholeQueryCost = req.options.WholeQueryCost

	// Compute index-independent logical population first.
	basePop := estimateGeneralizedLogicalPopulation(req, spec)
	if basePop == nil {
		return nil
	}
	parameterizedBy := make([]string, 0, len(req.subquery.Correlations))
	for _, pred := range req.subquery.Correlations {
		if !isEquiJoinPredicate(pred) {
			continue
		}
		_, outer := pred.Left, pred.Right
		if pred.Right.TableID == req.table.ID {
			_, outer = pred.Right, pred.Left
		}
		parameterizedBy = append(parameterizedBy, outer.Table+"."+outer.Column)
	}

	var bestPop *existenceLookupPopulation
	var bestIndex *db.VirtualIndex
	bestScore := math.Inf(1)

	for _, index := range resolved.Indexes {
		binding := BindParameterizedIndexAccess(req.table, req.info, index, spec)
		if binding == nil {
			continue
		}
		prefixLen := len(binding.EqPrefixParts)
		fanout := refPrefixFanout(req.info, index, prefixLen)
		if tableDesign != nil {
			fanout = equivalentRefFanout(req.info, index, prefixLen, tableDesign, fanout)
		}
		if n, known := supplied[index.ColumnsL[0]]; known && prefixLen == 1 && fanout.basis != "unique_equality" && req.info.IndexPartCoversValue(index, 0) {
			fanout = refFanout{n, 1, "bound_value_histogram"}
		}

		// Compute c_span and F_span for this specific candidate index.
		cSpan, fSpan := computeCandidateSpanGeometry(req, spec, binding, fanout, basePop)
		ndvQualUpper := basePop.ndvQualUpper
		work := computeFirstMatchProbeWork(
			costCtx, req.info, binding,
			cSpan, fSpan, binding.IndexFilterSel, binding.TableResidualSel, childHit, ndvQualUpper, hasChildren,
		)

		accessMethod := AccessMethodIndexRef
		if fanout.basis == "unique_equality" && binding.RangeSpanPart == nil {
			accessMethod = AccessMethodIndexEqRef
		}
		matchedPrefix := prefixLen
		if binding.RangeSpanPart != nil {
			matchedPrefix++
		}
		localCovered := len(binding.TableResidualPreds) == 0 && len(binding.IndexFilterPreds) == 0 &&
			(binding.RangeSpanPart == nil || binding.CoveringProbe)
		if binding.FullPrefixBound {
			localCovered = true
		}
		rowsExamined := clampRows(math.Max(1, work.ExpectedIndexReads))
		if work.SpanNonEmptyProb == 0 {
			rowsExamined = 1
		}
		if binding.RangeSpanPart != nil && binding.RangeSpanPart.SpanCount == 0 {
			rowsExamined = 0
		}
		outRows := int64(1)
		if work.QualHitProb <= 0 {
			outRows = 0
		}
		unconditioned := req.options.WholeQueryCost &&
			accessMethod == AccessMethodIndexRef &&
			fanout.basis != "bound_value_histogram"

		lookup := &PlanNode{
			Operator:     PlanParameterizedLookup,
			StartupCost:  math.Min(work.Stage1EmptyCost, work.LocalCost),
			RunCost:      math.Max(0, work.LocalCost-math.Min(work.Stage1EmptyCost, work.LocalCost)),
			TotalCost:    work.LocalCost,
			OutputRows:   outRows,
			CostRows:     outRows,
			RowsExamined: rowsExamined,
			Properties:   PhysicalProperties{ParameterizedBy: append([]string(nil), parameterizedBy...)},
			UsedIndexes:  []IndexRef{{Relation: req.table.Relation, Table: req.table.RealName, Name: index.Name}},
			Details: boundAccessDetails(map[string]any{
				"database":                  tableKey.Database,
				"table":                     req.table.RealName,
				"alias":                     req.table.Alias,
				"index_used":                index.Name,
				"access_method":             string(accessMethod),
				"matched_prefix":            matchedPrefix,
				"eq_prefix_parts":           prefixLen,
				"local_predicates_covered":  localCovered,
				"covering_probe":            binding.CoveringProbe,
				"rows_per_lookup":           roundedRefRows(math.Max(1, fSpan)),
				"ref_fanout_basis":          fanout.basis,
				"index_filter_predicates":   len(binding.IndexFilterPreds),
				"table_residual_predicates": len(binding.TableResidualPreds),
			}, req.table.Node),
			Pipeline: true,
		}
		if binding.RangeSpanPart != nil {
			lookup.Details["range_span_column"] = binding.RangeSpanPart.Column
			lookup.Details["range_span_count"] = binding.RangeSpanPart.SpanCount
			lookup.Details["range_span_is_in"] = binding.RangeSpanPart.IsInList
		}
		if unconditioned {
			lookup.Details["lookup_estimate_basis"] = "unconditioned_ref_fanout"
		}

		// Downgrade to EvidenceHeuristic whenever predicates remain outside the
		// exact full-width equality prefix (partial prefix / residual / range / IN).
		candTier := basePop.tier
		if !binding.FullPrefixBound {
			candTier = EvidenceHeuristic
		}
		cand := *basePop
		cand.lookup = lookup
		cand.binding = binding
		cand.fanout = fanout
		cand.unconditionedFanout = unconditioned
		cand.useThreeStageWork = true
		cand.tier = candTier
		cand.logicalPop.Tier = candTier
		// Cap mean by unique equality if this index proves unique_equality.
		if fanout.basis == "unique_equality" {
			cand.mean = math.Min(cand.mean, cand.coverage)
			cand.logicalPop.QualifiedMean = cand.mean
			hit, _ := cand.firstMatch(1.0)
			cand.logicalPop.OuterHitRate = hit
		}

		score := work.LocalCost
		if bestPop == nil || score < bestScore || (score == bestScore && preferEqualCostLookup(index, bestIndex)) {
			bestPop = &cand
			bestIndex = index
			bestScore = score
		}
	}
	return bestPop
}

func computeCandidateSpanGeometry(req existenceLookupRequest, spec *existenceLookupSpec,
	binding *ParameterizedIndexBinding, fanout refFanout, pop *existenceLookupPopulation) (cSpan, fSpan float64) {
	domainCov := clamp01(pop.domainCoverage)
	if domainCov <= 0 {
		return 0, 0
	}
	prefixMean := math.Max(1.0, fanout.mean)
	tableRows := float64(req.info.GetTableRows())
	parentKeys := math.Max(1.0, pop.parentKeys)

	// Probability a non-NULL outer key lands in a non-empty EqPrefixParts interval.
	cPrefix := domainCov
	if binding.PrefixLocalSel <= 0 {
		return 0, 0
	}
	if binding.PrefixLocalSel < 1 {
		prefixFilteredRows := tableRows * pop.innerNonNullFrac * binding.PrefixLocalSel
		meanPrefixPerParent := prefixFilteredRows / parentKeys
		cPrefix = domainCov * -math.Expm1(-meanPrefixPerParent/math.Max(domainCov, 1e-12))
		cPrefix = math.Min(domainCov, math.Min(cPrefix, prefixFilteredRows/parentKeys))
	}
	if cPrefix <= 0 {
		return 0, 0
	}
	if binding.RangeSpanPart == nil {
		return clamp01(cPrefix), prefixMean
	}
	if binding.RangeSpanPart.SpanCount <= 0 || binding.RangeSpanPart.Selectivity <= 0 {
		return 0, 0
	}
	meanSpan := prefixMean * binding.RangeSpanPart.Selectivity
	pSpanNonEmpty := -math.Expm1(-meanSpan)
	if pSpanNonEmpty <= 0 {
		return 0, 0
	}
	cSpan = clamp01(cPrefix * pSpanNonEmpty)
	fSpan = math.Max(1.0, meanSpan/pSpanNonEmpty)
	return cSpan, fSpan
}

// estimateGeneralizedLogicalPopulation computes the physical-design-invariant
// logical population (NonNullOuterFrac, DomainCoverage, QualifiedMean, OuterHitRate)
// supporting both single-column and multi-column varying correlations.
func estimateGeneralizedLogicalPopulation(req existenceLookupRequest, spec *existenceLookupSpec) *existenceLookupPopulation {
	nonNullOuter := 1.0
	if spec.nonNullOuterSet {
		nonNullOuter = spec.nonNullOuterFrac
	}
	innerNonNull := 1.0
	if spec.innerNonNullSet {
		innerNonNull = spec.innerNonNullFrac
	}
	tier := EvidenceStatistical
	if spec.tierSet {
		tier = spec.tier
	}
	if spec.hasNullableSide || len(spec.varyingParentCols) > 1 {
		tier = EvidenceHeuristic
	}
	pop := &existenceLookupPopulation{
		nonNullOuterFrac:   nonNullOuter,
		innerNonNullFrac:   innerNonNull,
		hasNullableSide:    spec.hasNullableSide,
		tier:               tier,
		childBindings:      spec.childBindings,
		typedChildBindings: spec.typedChildBindings,
		repeatedBindings:   len(spec.varyingParentCols) == 0,
		coverage:           1,
		domainCoverage:     1,
		parentKeys:         1,
	}
	finalize := func(p *existenceLookupPopulation) *existenceLookupPopulation {
		hit, _ := p.firstMatch(1.0)
		p.logicalPop = SemiJoinLogicalPop{
			NonNullOuterFrac: p.nonNullOuterFrac,
			DomainCoverage:   p.domainCoverage,
			QualifiedMean:    p.mean,
			OuterHitRate:     hit,
			RepeatedOuterKey: p.repeatedBindings,
			ExactLeafHit:     p.exactLeafHit,
			HasNullableSide:  p.hasNullableSide,
			Tier:             p.tier,
		}
		return p
	}
	filteredRows := float64(req.info.GetTableRows()) * spec.innerSelectivity * innerNonNull
	if spec.parentSelectivity == 0 || nonNullOuter == 0 {
		pop.coverage = 0
		pop.domainCoverage = 0
		return finalize(pop)
	}
	if len(spec.varyingParentCols) == 1 {
		innerNDV, _ := existenceKeyNDV(req.info, spec.innerKey)
		parentKeys, repeated, ok := estimateEffectiveParentKeys(req, spec)
		if innerNDV <= 0 || !ok {
			return nil
		}
		pop.parentKeys = parentKeys
		pop.repeatedBindings = repeated
		// Unfiltered domain coverage: fraction of non-NULL parent keys reachable
		// by the inner correlation key domain (before non-key local filters).
		innerDomainRows := float64(req.info.GetTableRows()) * innerNonNull
		pop.domainCoverage = math.Min(1, math.Min(innerNDV, innerDomainRows)/parentKeys)

		if filteredRows <= 0 {
			pop.mean = 0
			return finalize(pop)
		}
		effectiveInnerRows, sharedKeys, exact := applyIntegerHistogramDomainOverlap(req, spec, nil, innerNDV, filteredRows, pop)
		if exact {
			pop.domainCoverage = pop.coverage
			return finalize(pop)
		}
		pop.coverage = math.Min(1, sharedKeys/parentKeys)
		pop.ndvQualUpper = pop.coverage
		pop.mean = math.Min(effectiveInnerRows/parentKeys, pop.coverage*effectiveInnerRows)
		return finalize(pop)
	}
	if len(spec.varyingParentCols) > 1 {
		parentKeys, repeated, ok := estimateMultiColumnParentKeys(req, spec)
		if !ok {
			return nil
		}
		innerNDV := estimateMultiColumnKeyNDV(req.info, spec.varyingInnerCols)
		if innerNDV <= 0 {
			return nil
		}
		pop.parentKeys = parentKeys
		pop.repeatedBindings = repeated
		innerDomainRows := float64(req.info.GetTableRows()) * innerNonNull
		pop.domainCoverage = math.Min(1, math.Min(innerNDV, innerDomainRows)/parentKeys)
		if filteredRows <= 0 {
			pop.mean = 0
			return finalize(pop)
		}
		sharedKeys := math.Min(innerNDV, filteredRows)
		pop.coverage = math.Min(1, sharedKeys/parentKeys)
		pop.ndvQualUpper = pop.coverage
		pop.mean = math.Min(filteredRows/parentKeys, pop.coverage*filteredRows)
		return finalize(pop)
	}
	// All correlation columns bound by constants.
	if filteredRows <= 0 {
		pop.mean = 0
		return finalize(pop)
	}
	pop.mean = filteredRows
	return finalize(pop)
}

func estimateMultiColumnParentKeys(req existenceLookupRequest, spec *existenceLookupSpec) (parentKeys float64, repeated bool, ok bool) {
	parentRows := float64(req.parentInfo.GetTableRows())
	if parentRows <= 0 {
		return 0, true, false
	}
	unique, extraSel, extraKnown := tableUniqueAfterBindingsWithCache(
		req.parent, req.parentInfo, spec.varyingParentCols, req.typedBindings, spec.countedParentBindings, req.sampleCache,
	)
	ndv := estimateMultiColumnKeyNDV(req.parentInfo, spec.varyingParentCols)
	if unique {
		filtered := parentRows * spec.parentSelectivity
		if extraKnown {
			filtered *= extraSel
		}
		if ndv > 0 {
			return math.Max(1, math.Min(ndv, filtered)), false, true
		}
		return math.Max(1, filtered), false, true
	}
	if ndv <= 0 {
		return 0, true, false
	}
	return math.Max(1, math.Min(parentRows, ndv)), true, true
}

func estimateMultiColumnKeyNDV(info *db.TableInfo, cols []string) float64 {
	if info == nil || len(cols) == 0 {
		return 0
	}
	rows := float64(info.GetTableRows())
	if rows <= 0 {
		return 0
	}
	colSet := make(map[string]bool, len(cols))
	for _, c := range cols {
		colSet[c] = true
	}
	// Prefer a catalog index whose leading prefix matches the exact column set.
	for _, idx := range info.Indexes {
		if idx == nil || idx.Meta == nil || len(idx.Meta.Columns) < len(cols) {
			continue
		}
		matched := true
		for i := 0; i < len(cols); i++ {
			if idx.Meta.Columns[i] == nil || !colSet[idx.Meta.Columns[i].ColumnNameL] {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		if len(idx.Meta.Columns) == len(cols) && idx.Meta.Columns[0] != nil && (idx.Meta.Columns[0].IsUnique || idx.Meta.Columns[0].IsPrimary) {
			return rows
		}
		if idx.Stats != nil {
			if len(idx.Stats.PrefixCardinalities) >= len(cols) && idx.Stats.PrefixCardinalities[len(cols)-1] > 0 {
				return math.Min(rows, float64(idx.Stats.PrefixCardinalities[len(cols)-1]))
			}
			if len(idx.Meta.Columns) == len(cols) && idx.Stats.Cardinality > 0 {
				return math.Min(rows, float64(idx.Stats.Cardinality))
			}
		}
	}
	// Fallback: product of available column NDVs capped at table rows (with
	// conservative lower bound of max individual column NDV).
	prod := 1.0
	anyKnown := false
	for _, c := range cols {
		ndv, unique := existenceKeyNDV(info, c)
		if unique {
			return rows
		}
		if ndv > 0 {
			anyKnown = true
			prod *= ndv
			if prod >= rows {
				return rows
			}
		}
	}
	if !anyKnown {
		return 0
	}
	return math.Min(rows, prod)
}

func (b *InternalWhatIfBackend) chooseExactExistenceRef(req existenceLookupRequest, spec *existenceLookupSpec) (*PlanNode, bool, bool) {
	lookup, _, _, unconditioned := b.chooseBoundRefWithWidth(
		req.table, req.subquery.Correlations, nil, req.design, &PlanNode{}, req.options,
		len(spec.columns), nil, b.suppliedRefRows(req.subquery, req.parent, req.bindings), true,
	)
	if len(lookup.Children) != 0 || lookup.Details["matched_prefix"] != len(spec.columns) {
		return nil, false, false
	}
	if unconditioned && lookup != nil {
		if lookup.Details == nil {
			lookup.Details = make(map[string]any)
		}
		lookup.Details["lookup_estimate_basis"] = "unconditioned_ref_fanout"
	}
	return lookup, unconditioned, true
}

func estimateExistencePopulation(req existenceLookupRequest, spec *existenceLookupSpec, lookup *PlanNode, unconditioned bool) *existenceLookupPopulation {
	nonNullOuter := 1.0
	if spec.nonNullOuterSet {
		nonNullOuter = spec.nonNullOuterFrac
	}
	innerNonNull := 1.0
	if spec.innerNonNullSet {
		innerNonNull = spec.innerNonNullFrac
	}
	tier := EvidenceStatistical
	if spec.tierSet {
		tier = spec.tier
	}
	if spec.hasNullableSide {
		tier = EvidenceHeuristic
	}
	population := &existenceLookupPopulation{
		lookup:              lookup,
		nonNullOuterFrac:    nonNullOuter,
		unconditionedFanout: unconditioned,
		hasNullableSide:     spec.hasNullableSide,
		tier:                tier,
		childBindings:       spec.childBindings,
		typedChildBindings:  spec.typedChildBindings,
		repeatedBindings:    spec.parentKey == "",
		coverage:            1,
	}
	finalizePop := func(pop *existenceLookupPopulation) *existenceLookupPopulation {
		hit, _ := pop.firstMatch(1.0)
		pop.logicalPop = SemiJoinLogicalPop{
			NonNullOuterFrac: pop.nonNullOuterFrac,
			DomainCoverage:   pop.coverage,
			QualifiedMean:    pop.mean,
			OuterHitRate:     hit,
			RepeatedOuterKey: pop.repeatedBindings,
			ExactLeafHit:     pop.exactLeafHit,
			HasNullableSide:  pop.hasNullableSide,
			Tier:             pop.tier,
		}
		return pop
	}
	filteredRows := float64(req.info.GetTableRows()) * spec.innerSelectivity * innerNonNull
	if spec.parentSelectivity == 0 || filteredRows == 0 || nonNullOuter == 0 {
		return finalizePop(population)
	}
	parentKeys := 1.0
	effectiveInnerRows := filteredRows
	if spec.parentKey != "" {
		innerNDV, _ := existenceKeyNDV(req.info, spec.innerKey)
		estimatedParentKeys, repeated, ok := estimateEffectiveParentKeys(req, spec)
		if innerNDV <= 0 || !ok {
			return nil
		}
		parentKeys = estimatedParentKeys
		population.repeatedBindings = repeated

		var sharedKeys float64
		var exact bool
		effectiveInnerRows, sharedKeys, exact = applyIntegerHistogramDomainOverlap(req, spec, lookup, innerNDV, filteredRows, population)
		if exact {
			return finalizePop(population)
		}
		population.coverage = math.Min(1, sharedKeys/parentKeys)
	}
	// A mean over all stored key tuples is not an upper bound for these
	// filtered supplier keys. Uniqueness, or the filtered row population
	// itself, can bound the estimated number of rows per covered binding.
	perKeyBound := effectiveInnerRows
	if lookup != nil && lookup.Details["ref_fanout_basis"] == "unique_equality" {
		perKeyBound = 1
	}
	population.mean = math.Min(effectiveInnerRows/parentKeys, population.coverage*perKeyBound)
	return finalizePop(population)
}

func estimateEffectiveParentKeys(req existenceLookupRequest, spec *existenceLookupSpec) (parentKeys float64, repeated bool, ok bool) {
	outerNDV, singleUnique := existenceKeyNDV(req.parentInfo, spec.parentKey)
	if singleUnique {
		if meta := req.parentInfo.GetColumn(spec.parentKey); meta != nil && meta.IsNullable && !meta.PrimaryKey && !tableColumnRejectsNull(req.parent, spec.parentKey) {
			singleUnique = false
		}
	}
	compositeUnique, extraSelectivity, extraKnown := false, 1.0, false
	if !singleUnique {
		typed := req.typedBindings
		if typed == nil && len(req.bindings) > 0 {
			typed = make(map[string]TypedConstant, len(req.bindings))
			for col, val := range req.bindings {
				typed[col] = TypedConstant{Kind: TypedConstInt, IntVal: val, RawVal: val}
			}
		}
		compositeUnique, extraSelectivity, extraKnown = tableUniqueAfterBindingsWithCache(
			req.parent, req.parentInfo, []string{spec.parentKey}, typed, spec.countedParentBindings, req.sampleCache,
		)
	}
	if outerNDV <= 0 && (!compositeUnique || !extraKnown) {
		return 0, false, false
	}
	// Filtering a unique key's table removes one key for each removed row.
	// For a repeated key, a row fraction alone does not prove NDV shrinks.
	if singleUnique {
		return math.Max(1, outerNDV*spec.parentSelectivity), false, true
	}
	if compositeUnique {
		parentRows := float64(req.parentInfo.GetTableRows())
		if !extraKnown {
			return math.Max(1, math.Min(outerNDV, parentRows*spec.parentSelectivity)), false, true
		}
		filteredUniqueRows := parentRows * spec.parentSelectivity * extraSelectivity
		if outerNDV > 0 {
			return math.Max(1, math.Min(outerNDV, filteredUniqueRows)), false, true
		}
		return math.Max(1, filteredUniqueRows), false, true
	}
	return outerNDV, true, true
}

func applyIntegerHistogramDomainOverlap(req existenceLookupRequest, spec *existenceLookupSpec, lookup *PlanNode,
	innerNDV, filteredRows float64, population *existenceLookupPopulation) (effectiveInnerRows, sharedKeys float64, exact bool) {
	effectiveInnerRows = filteredRows
	sharedKeys = math.Min(innerNDV, filteredRows)
	overlap, parentMass, innerMass, known := completeIntegerDomainOverlap(
		req.parentInfo.GetColumnHistogram(spec.parentKey),
		req.info.GetColumnHistogram(spec.innerKey),
	)
	if !known {
		return effectiveInnerRows, sharedKeys, false
	}
	effectiveInnerRows = filteredRows * innerMass
	sharedKeys = math.Min(math.Min(innerNDV, effectiveInnerRows), float64(overlap))
	// Without another parent filter, the outer buckets describe exactly
	// the rows supplying bindings. The intersection's row mass includes
	// each outer key's multiplicity. Inner rows outside the shared
	// domain cannot match any outer key, so scale filteredRows by
	// innerMass. Additional inner filters can only remove matches from
	// this common domain.
	if req.singleOuterTable && req.parent != nil && req.parent.Node != nil &&
		onlyPositiveExistsConjunct(req.parent.Node.GetWhereExpr(), req.subquery, req.parentRedundant) {
		population.coverage = parentMass
		population.exactLeafHit = spec.localPredicates == 0 && len(req.subquery.Correlations) == 1 && len(req.subquery.Query.Subqueries) == 0
		perKey := effectiveInnerRows / math.Max(1, float64(overlap))
		population.mean = parentMass * perKey
		if lookup != nil && lookup.Details["ref_fanout_basis"] == "unique_equality" {
			population.mean = math.Min(population.mean, parentMass)
		}
		return effectiveInnerRows, sharedKeys, true
	}
	return effectiveInnerRows, sharedKeys, false
}

// A partial sample supplies positive value evidence. Only a complete numeric
// singleton histogram can prove that a value is absent; sample extrema cannot.
func existenceEqualityFrequency(info *db.TableInfo, column string, value any) (float64, bool) {
	return existenceEqualityFrequencyWithCache(info, column, value, nil)
}

func existenceEqualityFrequencyWithCache(info *db.TableInfo, column string, value any, cache *db.SampleMatchCache) (float64, bool) {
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
	return cache.LookupOrComputeExistenceInt(info, column, key, func() (float64, bool, int64) {
		return existenceSampleFrequencyTracked(info, column, func(value any) (bool, bool) {
			sampled, valid := existenceInteger(value)
			return sampled == key, valid
		})
	})
}

func isPrintableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca == cb {
			continue
		}
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

func existenceLocalEqualityFrequency(info *db.TableInfo, condition *explain.OpCondition) (float64, bool) {
	return existenceLocalEqualityFrequencyWithCache(info, condition, nil)
}

func existenceLocalEqualityFrequencyWithCache(info *db.TableInfo, condition *explain.OpCondition, cache *db.SampleMatchCache) (float64, bool) {
	value, isString := condition.Value.(string)
	if !isString {
		return existenceEqualityFrequencyWithCache(info, condition.ColumnL, condition.Value, cache)
	}
	if histogram := info.GetColumnHistogram(condition.ColumnL); histogram != nil && histogram.HistogramType == "singleton" {
		return existenceEqualityFrequencyWithCache(info, condition.ColumnL, condition.Value, cache)
	}
	meta := info.GetColumn(condition.ColumnL)
	dataTypeL := ""
	if meta != nil {
		dataTypeL = strings.ToLower(meta.DataType)
	}
	if meta == nil || (dataTypeL != "varchar" && dataTypeL != "char") ||
		meta.CharacterSetName != "utf8mb4" || !utf8.ValidString(value) {
		return 0, false
	}
	// The literal must inherit the column's comparison rules. COLLATE, casts
	// and binary or differently encoded literals do not establish that here.
	eq, ok := condition.Expr.(*parser.BinaryOperationExpr)
	if !ok || eq.Op != parser.OpEQ {
		return 0, false
	}
	literal := eq.R
	switch {
	case parser.ExtractColumn(eq.L) != nil:
	case parser.ExtractColumn(eq.R) != nil:
		literal = eq.L
	default:
		return 0, false
	}
	for {
		parentheses, ok := literal.(*parser.ParenthesesExpr)
		if !ok {
			break
		}
		literal = parentheses.Expr
	}
	text, ok := literal.(*parser.ValueExpr)
	if !ok || text.GetType() == nil || text.GetType().Charset != meta.CharacterSetName {
		return 0, false
	}
	// Supported collations with provable exact equality semantics:
	// - utf8mb4_bin: PAD SPACE binary equality (ignores trailing U+0020; safe for VARCHAR and CHAR).
	// - utf8mb4_0900_bin: NO PAD binary equality (preserves trailing U+0020; VARCHAR only).
	// - utf8mb4_0900_ai_ci: NO PAD UCA 9.0.0 AI/CI equality (MySQL 8.0 default; VARCHAR only).
	//   On printable ASCII (0x20..0x7E), UCA 9.0.0 primary weights are provably equivalent to
	//   NO PAD ASCII case-insensitive equality; any non-printable-ASCII literal or sampled value
	//   falls back conservatively because accents, ligatures, and ignorable control chars require
	//   full UCA primary weight tables.
	padSpace := meta.CollationName == "utf8mb4_bin"
	asciiUCA900 := meta.CollationName == "utf8mb4_0900_ai_ci"
	if !padSpace && meta.CollationName != "utf8mb4_0900_bin" && !asciiUCA900 {
		return 0, false
	}
	if dataTypeL == "char" && !padSpace {
		return 0, false
	}
	if asciiUCA900 && !isPrintableASCII(value) {
		return 0, false
	}
	if padSpace {
		value = strings.TrimRight(value, " ")
	}
	normalizedCacheValue := value
	if asciiUCA900 {
		normalizedCacheValue = strings.ToLower(value)
	}
	return cache.LookupOrComputeExistenceString(info, condition.ColumnL, meta.CollationName, normalizedCacheValue, func() (float64, bool, int64) {
		return existenceSampleFrequencyTracked(info, condition.ColumnL, func(sample any) (bool, bool) {
			var sampled string
			switch v := sample.(type) {
			case string:
				sampled = v
			case []byte:
				if v == nil {
					return false, false
				}
				sampled = string(v)
			default:
				return false, false
			}
			if !utf8.ValidString(sampled) {
				return false, false
			}
			if asciiUCA900 {
				if !isPrintableASCII(sampled) {
					return false, false
				}
				return asciiEqualFold(sampled, value), true
			}
			if padSpace {
				sampled = strings.TrimRight(sampled, " ")
			}
			return sampled == value, true
		})
	})
}

// The estimate uses all observed rows, including SQL NULLs. A missing column
// leaves the denominator unknown, and zero observed matches cannot prove absence.
func existenceSampleFrequency(info *db.TableInfo, column string, equal func(any) (match, valid bool)) (float64, bool) {
	freq, ok, _ := existenceSampleFrequencyTracked(info, column, equal)
	return freq, ok
}

func existenceSampleFrequencyTracked(info *db.TableInfo, column string, equal func(any) (match, valid bool)) (float64, bool, int64) {
	var matches, observed, visited int64
	resolvedKey := ""
	for _, page := range info.GetStats().GetPageSamples() {
		if page == nil {
			continue
		}
		for _, row := range page.Rows {
			visited++
			v, present := row[column]
			if !present {
				if resolvedKey != "" {
					v, present = row[resolvedKey]
				}
				if !present {
					for name, value := range row {
						if strings.EqualFold(name, column) {
							resolvedKey = name
							v, present = value, true
							break
						}
					}
				}
			}
			if !present {
				return 0, false, visited
			}
			if v != nil {
				match, valid := equal(v)
				if !valid {
					return 0, false, visited
				}
				if match {
					matches++
				}
			}
			observed++
		}
	}
	if matches == 0 {
		return 0, false, visited
	}
	return float64(matches) / float64(observed), true, visited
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

func completeIntegerSingletonForColumn(h *db.Histogram, name string) bool {
	return h != nil && h.SamplingRate == 1 && (h.ColumnName == "" || strings.EqualFold(h.ColumnName, name)) && validIntegerSingleton(h)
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
		if bucket.DistinctCount < 0 || bucket.DistinctCount > 1 {
			return false
		}
		if bucket.UpperBound != nil {
			upper, ok := existenceInteger(bucket.UpperBound)
			if !ok || upper != key {
				return false
			}
		}
		previousKey, previousFrequency = key, bucket.Frequency
	}
	return h.HasCompleteMass()
}

// Ordered singleton buckets let us intersect two complete integer key domains
// without converting BIGINTs to float64 or allocating a second set of keys.
func completeIntegerDomainOverlap(left, right *db.Histogram) (keys int, parentMass, innerMass float64, known bool) {
	if !validIntegerSingleton(left) || left.SamplingRate != 1 || !validIntegerSingleton(right) || right.SamplingRate != 1 {
		return 0, 0, 0, false
	}
	for i, j := 0, 0; i < len(left.Buckets) && j < len(right.Buckets); {
		a, _ := existenceInteger(left.Buckets[i].LowerBound)
		b, _ := existenceInteger(right.Buckets[j].LowerBound)
		if a == b {
			keys++
			leftFreq := left.Buckets[i].Frequency
			if i > 0 {
				leftFreq -= left.Buckets[i-1].Frequency
			}
			parentMass += leftFreq
			rightFreq := right.Buckets[j].Frequency
			if j > 0 {
				rightFreq -= right.Buckets[j-1].Frequency
			}
			innerMass += rightFreq
		}
		if a <= b {
			i++
		}
		if b <= a {
			j++
		}
	}
	return keys, math.Min(1, parentMass), math.Min(1, innerMass), true
}
