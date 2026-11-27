package optimizer

import (
	"sort"
	"strconv"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// dnfCondition is one pushed-down WHERE predicate with a stable conjunct identity.
// where_audit and table_index walk the same WhereDNF so coordinator keys match.
type dnfCondition struct {
	Table          *explain.VirtualTable
	Info           *db.TableInfo
	Conjunct       *explain.Conjunct
	ConjunctIndex  int
	ConditionSet   string
	ConditionIndex int
	Expr           parser.ExprNode
	Op             *explain.OpCondition
	Kind           conditionFactKind
	Column         string
}

func hasPhysicalWhereDNF(vt *explain.VirtualTable) bool {
	found := false
	walkPhysicalWhereDNF(vt, func(table *explain.VirtualTable) bool {
		if table.WhereDNF != nil && len(table.WhereDNF.Conjuncts) > 0 {
			found = true
			return false
		}
		return true
	})
	return found
}

func walkPhysicalWhereDNF(vt *explain.VirtualTable, fn func(*explain.VirtualTable) bool) {
	if vt == nil || fn == nil {
		return
	}
	vt.Walk(func(table *explain.VirtualTable) bool {
		if table == nil || !table.IsPhysical() {
			return true
		}
		return fn(table)
	})
}

func tableHasWhereDNF(table *explain.VirtualTable) bool {
	return table != nil && table.WhereDNF != nil && len(table.WhereDNF.Conjuncts) > 0
}

// walkAuditWhereDNF prefers pushed physical WhereDNF so coordinator keys match
// table_index. When pushdown could not attach DNF to a physical table, it walks
// residual query-block DNF so static predicate facts are not lost.
func walkAuditWhereDNF(vt *explain.VirtualTable, fn func(*explain.VirtualTable) bool) {
	if vt == nil || fn == nil {
		return
	}
	if hasPhysicalWhereDNF(vt) {
		walkPhysicalWhereDNF(vt, fn)
		return
	}
	vt.Walk(func(table *explain.VirtualTable) bool {
		if !tableHasWhereDNF(table) {
			return true
		}
		return fn(table)
	})
}

func walkConjunctConditions(pt *explain.VirtualTable, info *db.TableInfo, conjunctIndex int, conj *explain.Conjunct, fn func(dnfCondition)) {
	if conj == nil || fn == nil {
		return
	}
	if conj.OpConditions != nil {
		for conditionIndex, cond := range conj.OpConditions.Data() {
			if cond == nil || cond.Expr == nil {
				continue
			}
			kind, column := classifyDNFExpr(cond.Expr, cond)
			if column == "" {
				column = cond.ColumnL
			}
			fn(dnfCondition{
				Table:          pt,
				Info:           info,
				Conjunct:       conj,
				ConjunctIndex:  conjunctIndex,
				ConditionSet:   "OpConditions",
				ConditionIndex: conditionIndex,
				Expr:           cond.Expr,
				Op:             cond,
				Kind:           kind,
				Column:         column,
			})
		}
	}
	if conj.OtherConditions != nil {
		for conditionIndex, expr := range conj.OtherConditions.Data() {
			if expr == nil {
				continue
			}
			kind, column := classifyConditionFact(expr)
			fn(dnfCondition{
				Table:          pt,
				Info:           info,
				Conjunct:       conj,
				ConjunctIndex:  conjunctIndex,
				ConditionSet:   "OtherConditions",
				ConditionIndex: conditionIndex,
				Expr:           expr,
				Kind:           kind,
				Column:         column,
			})
		}
	}
}

func classifyDNFExpr(expr parser.ExprNode, op *explain.OpCondition) (conditionFactKind, string) {
	kind, column := classifyConditionFact(expr)
	if kind == "" && op != nil && op.Code == explain.OpConditionCodeLikeWild {
		return conditionFactLeadingWildcard, firstNonEmpty(op.ColumnL)
	}
	return kind, column
}

func classifyConditionFact(expr parser.ExprNode) (conditionFactKind, string) {
	switch node := expr.(type) {
	case *parser.BinaryOperationExpr:
		if noUseIndexBinaryOp(node.Op) {
			if col := columnFromBinary(node); col != nil && col.Name != nil {
				return conditionFactArithmetic, col.Name.GetColumnNameO()
			}
		}
		if kind, column := classifyOperandCondition(node.L); kind != "" {
			return kind, column
		}
		if kind, column := classifyOperandCondition(node.R); kind != "" {
			return kind, column
		}
	case *parser.FuncCallExpr:
		for _, arg := range node.Args {
			if col, ok := arg.(*parser.ColumnNameExpr); ok && col.Name != nil {
				return conditionFactFunction, col.Name.GetColumnNameO()
			}
		}
	case *parser.UnaryOperationExpr:
		if noUseIndexUnaryOp(node.Op) {
			if col, ok := node.V.(*parser.ColumnNameExpr); ok && col.Name != nil {
				kind := conditionFactArithmetic
				if node.Op == parser.OpNot || node.Op == parser.OpNot2 {
					kind = conditionFactNegation
				}
				return kind, col.Name.GetColumnNameO()
			}
		}
	case *parser.PatternLikeOrIlikeExpr:
		pattern := evalStringFromExpr(node.Pattern)
		if pattern != "" && (pattern[0] == '%' || pattern[0] == '_') {
			if col, ok := node.Expr.(*parser.ColumnNameExpr); ok && col.Name != nil {
				return conditionFactLeadingWildcard, col.Name.GetColumnNameO()
			}
		}
		if node.Not {
			if col, ok := node.Expr.(*parser.ColumnNameExpr); ok && col.Name != nil {
				return conditionFactNegation, col.Name.GetColumnNameO()
			}
		}
	case *parser.PatternInExpr:
		if node.Not {
			if col, ok := node.Expr.(*parser.ColumnNameExpr); ok && col.Name != nil {
				return conditionFactNegation, col.Name.GetColumnNameO()
			}
		}
	case *parser.BetweenExpr:
		if node.Not {
			if col, ok := node.Expr.(*parser.ColumnNameExpr); ok && col.Name != nil {
				return conditionFactNegation, col.Name.GetColumnNameO()
			}
		}
	case *parser.PatternRegexpExpr:
		if node.Not {
			if col, ok := node.Expr.(*parser.ColumnNameExpr); ok && col.Name != nil {
				return conditionFactNegation, col.Name.GetColumnNameO()
			}
		}
	case *parser.ExistsSubqueryExpr:
		if node.Not {
			return conditionFactNegation, ""
		}
	}
	return "", ""
}

func classifyOperandCondition(expr parser.ExprNode) (conditionFactKind, string) {
	switch node := expr.(type) {
	case *parser.FuncCallExpr:
		for _, arg := range node.Args {
			if col, ok := arg.(*parser.ColumnNameExpr); ok && col.Name != nil {
				return conditionFactFunction, col.Name.GetColumnNameO()
			}
		}
	case *parser.BinaryOperationExpr:
		if noUseIndexBinaryOp(node.Op) {
			if col := columnFromBinary(node); col != nil && col.Name != nil {
				return conditionFactArithmetic, col.Name.GetColumnNameO()
			}
		}
	case *parser.UnaryOperationExpr:
		if noUseIndexUnaryOp(node.Op) {
			if col, ok := node.V.(*parser.ColumnNameExpr); ok && col.Name != nil {
				kind := conditionFactArithmetic
				if node.Op == parser.OpNot || node.Op == parser.OpNot2 {
					kind = conditionFactNegation
				}
				return kind, col.Name.GetColumnNameO()
			}
		}
	}
	return "", ""
}

func columnFromBinary(node *parser.BinaryOperationExpr) *parser.ColumnNameExpr {
	if node == nil {
		return nil
	}
	if col, ok := node.L.(*parser.ColumnNameExpr); ok {
		return col
	}
	if col, ok := node.R.(*parser.ColumnNameExpr); ok {
		return col
	}
	return nil
}

func issueTypeForConditionKind(kind conditionFactKind) IssueType {
	switch kind {
	case conditionFactLeadingWildcard:
		return IssueWhereLikeFuzzyMatch
	case conditionFactNegation:
		return IssueWhereIndexInvalidNot
	default:
		return IssueWhereOpOnColumn
	}
}
func (r *WhereAuditRule) analyzePushedWhereDNF(ctx *AnalyzeContext, result *RuleResult) {
	if ctx == nil || result == nil || ctx.VTable == nil {
		return
	}
	seen := map[string]*Issue{}
	walkAuditWhereDNF(ctx.VTable, func(vt *explain.VirtualTable) bool {
		if !tableHasWhereDNF(vt) {
			return true
		}
		info := ctx.TableInfoOf(vt)
		indexAdviceAllowed := tableSupportsIndexDDL(info) && virtualTableSupportsIndexDDL(ctx, vt)
		for conjunctIndex, conj := range vt.WhereDNF.Conjuncts {
			if conj == nil {
				continue
			}
			walkConjunctConditions(vt, info, conjunctIndex, conj, func(cond dnfCondition) {
				if indexAdviceAllowed {
					r.emitWhereConditionFact(ctx, result, cond, seen)
				}
				if indexAdviceAllowed && ctx.IsEnabled("where_audit.check_index_val_type") && cond.ConditionSet == "OpConditions" {
					if issue := r.issueIndexValTypeFromExpr(ctx, cond.Expr); issue != nil {
						bindWhereIssue(issue, vt)
						result.Issues = append(result.Issues, issue)
					}
				}
			})
		}
		if indexAdviceAllowed && ctx.IsEnabled("where_audit.check_has_index") {
			if issue := r.hasIndexIssueFromDNF(ctx, vt, info); issue != nil {
				result.Issues = append(result.Issues, issue)
			}
		}
		if indexAdviceAllowed && ctx.IsEnabled("where_audit.combine_index_leftmost") {
			if issue := r.combineIndexLeftmostFromDNF(ctx, vt, info); issue != nil {
				result.Issues = append(result.Issues, issue)
			}
		}
		return true
	})
}

func (r *WhereAuditRule) emitWhereConditionFact(ctx *AnalyzeContext, result *RuleResult, cond dnfCondition, seen map[string]*Issue) {
	if result == nil || cond.Kind == "" {
		return
	}
	issueType := issueTypeForConditionKind(cond.Kind)
	switch issueType {
	case IssueWhereLikeFuzzyMatch:
		if !ctx.IsEnabled("where_audit.like_fuzzy_match") {
			return
		}
	case IssueWhereIndexInvalidNot:
		if !ctx.IsEnabled("where_audit.index_invalid_not") {
			return
		}
	default:
		if !ctx.IsEnabled("where_audit.op_on_column") {
			return
		}
	}
	expr := expressionText(cond.Expr)
	key := conditionIssueKey(cond, issueType, expr)
	issue := seen[key]
	if issue == nil {
		issue = r.newWhereConditionIssue(ctx, cond, issueType, expr)
		seen[key] = issue
		result.Issues = append(result.Issues, issue)
	}
	result.conditionFacts = append(result.conditionFacts, newWhereConditionFact(cond, issue))
}

func (r *WhereAuditRule) newWhereConditionIssue(ctx *AnalyzeContext, cond dnfCondition, issueType IssueType, expr string) *Issue {
	column := strings.TrimSpace(cond.Column)
	args := map[string]any{"Column": column}
	issue := &Issue{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategorySQLStyle,
		Type:        issueType,
		Clause:      "WHERE",
		ExplainLine: -1,
		ExprSQL:     expr,
	}
	switch issueType {
	case IssueWhereLikeFuzzyMatch:
		// A leading wildcard is a shape that invalidates an index prefix scan, but
		// the SQL text alone does not prove that an index was actually blocked.
		// Start at Notice like the other A-class facts; the coordinator raises it
		// to Warning only once metadata and EXPLAIN show the blocked index
		// (design 5.1 / 7.2).
		issue.Severity = analysis.SeverityNotice
		issue.Message, issue.MessageRef = localized(ctx, OptWhereLikeFuzzyMatchMessage, nil)
		issue.Detail, issue.DetailRef = localized(ctx, OptWhereLikeFuzzyMatchDetail, nil)
	case IssueWhereIndexInvalidNot:
		issue.Severity = analysis.SeverityNotice
		issue.Message, issue.MessageRef = localized(ctx, OptWhereIndexInvalidNotMessage, nil)
		issue.Detail, issue.DetailRef = localized(ctx, OptWhereIndexInvalidNotDetail, nil)
	default:
		issue.Severity = analysis.SeverityNotice
		issue.Message, issue.MessageRef = localized(ctx, OptWhereOpOnColumnMessage, args)
		issue.Detail, issue.DetailRef = localized(ctx, OptWhereOpOnColumnDetail, args)
	}
	applyIssueFromExpr(issue, cond.Expr, "WHERE")
	if column != "" {
		appendIssueColumn(issue, column)
	}
	bindWhereIssue(issue, cond.Table)
	return issue
}

func newWhereConditionFact(cond dnfCondition, issue *Issue) conditionFact {
	vt := cond.Table
	fact := conditionFact{
		Issue:           issue,
		QueryBlockID:    queryBlockID(vt),
		RelationKey:     relationKeyOf(vt),
		Alias:           relationAlias(vt),
		ConjunctIndex:   cond.ConjunctIndex,
		ConditionSet:    cond.ConditionSet,
		ConditionIndex:  cond.ConditionIndex,
		Expression:      expressionText(cond.Expr),
		Kind:            cond.Kind,
		Column:          cond.Column,
		InitialSeverity: analysis.SeverityNotice,
		DNFOverflow:     vt != nil && vt.WhereDNF != nil && vt.WhereDNF.Overflow,
		Bound:           relationBindingComplete(vt),
	}
	if issue != nil {
		fact.InitialSeverity = issue.Severity
	}
	if cond.Column != "" && isIndexColumn(cond.Info, strings.ToLower(cond.Column)) {
		fact.ExistingIndexColumns = existingIndexNamesForColumn(cond.Info, cond.Column)
	}
	return fact
}

func conditionIssueKey(cond dnfCondition, issueType IssueType, expr string) string {
	return strings.Join([]string{
		strconv.Itoa(queryBlockID(cond.Table)),
		relationKeyOf(cond.Table).Encode(),
		string(issueType),
		strings.ToLower(strings.TrimSpace(cond.Column)),
		expr,
	}, "|")
}

func bindWhereIssue(issue *Issue, vt *explain.VirtualTable) {
	if issue == nil || vt == nil {
		return
	}
	bindIssuesToVirtualTable([]*Issue{issue}, vt)
	if issue.Table == "" {
		issue.Table = vt.GetRealNameO()
	}
	if issue.TableAlias == "" {
		issue.TableAlias = relationAlias(vt)
	}
	if issue.QueryBlockID == 0 {
		issue.QueryBlockID = queryBlockID(vt)
	}
}

func conjunctHasFirstColIndex(conj *explain.Conjunct, info *db.TableInfo, tableNameL string) bool {
	if info == nil || conj == nil || conj.OpConditions == nil {
		return false
	}
	for _, op := range conj.OpConditions.Data() {
		if op == nil || op.ColumnL == "" || !opBelongsToTable(op, tableNameL) {
			continue
		}
		if len(info.GetIndexMetasByFirstCol(op.ColumnL)) > 0 {
			return true
		}
	}
	return false
}

func opBelongsToTable(op *explain.OpCondition, tableNameL string) bool {
	if op == nil || tableNameL == "" {
		return false
	}
	if op.RealTableL != "" {
		return op.RealTableL == tableNameL
	}
	if op.TableL == "" {
		return true
	}
	return op.TableL == tableNameL
}

func conjunctHasOwnOpConditions(conj *explain.Conjunct, tableNameL string) bool {
	if conj == nil || conj.OpConditions == nil {
		return false
	}
	for _, op := range conj.OpConditions.Data() {
		if op != nil && op.ColumnL != "" && opBelongsToTable(op, tableNameL) {
			return true
		}
	}
	return false
}
func (r *WhereAuditRule) hasIndexIssueFromDNF(ctx *AnalyzeContext, vt *explain.VirtualTable, info *db.TableInfo) *Issue {
	if vt == nil || !vt.IsPhysical() || info == nil || vt.WhereDNF == nil || vt.WhereDNF.Overflow {
		return nil
	}
	if !tableSupportsIndexDDL(info) {
		return nil
	}
	tableNameL := vt.GetRealNameL()
	var missing []string
	hasConjunct := false
	unserved := false
	for _, conj := range vt.WhereDNF.Conjuncts {
		if !conjunctHasOwnOpConditions(conj, tableNameL) {
			continue
		}
		hasConjunct = true
		if conjunctHasFirstColIndex(conj, info, tableNameL) {
			continue
		}
		unserved = true
		for _, op := range conj.OpConditions.Data() {
			if op == nil || op.ColumnL == "" || !opBelongsToTable(op, tableNameL) {
				continue
			}
			missing = append(missing, op.ColumnL)
		}
	}
	if !hasConjunct || !unserved {
		return nil
	}
	unique := uniqueSorted(missing)
	args := map[string]any{"Table": tableNameL, "Columns": strings.Join(unique, ", ")}
	issue := &Issue{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Clause:      "WHERE",
		Table:       firstNonEmpty(vt.GetRealNameO(), tableNameL),
		Columns:     unique,
		Category:    IssueCategoryIndex,
		Type:        IssueWhereCheckHasIndex,
		Severity:    analysis.SeverityWarning,
		ExplainLine: -1,
		Message:     ctx.Localize(OptWhereCheckHasIndexMessage, args),
		MessageRef:  NewMessageRef(OptWhereCheckHasIndexMessage, args),
		Detail:      ctx.Localize(OptWhereCheckHasIndexDetail, args),
		DetailRef:   NewMessageRef(OptWhereCheckHasIndexDetail, args),
	}
	bindWhereIssue(issue, vt)
	return issue
}

// combineIndexLeftmostFromDNF checks each DNF conjunct independently.
// (A AND B) OR (C AND D) is two composite-index matches; a violation on either
// branch is reported once. Columns from different OR branches are not unioned.
func (r *WhereAuditRule) combineIndexLeftmostFromDNF(ctx *AnalyzeContext, vt *explain.VirtualTable, info *db.TableInfo) *Issue {
	if vt == nil || info == nil || vt.WhereDNF == nil || vt.WhereDNF.Overflow {
		return nil
	}
	if !tableSupportsIndexDDL(info) {
		return nil
	}
	var missing, notEq bool
	for conjunctIndex, conj := range vt.WhereDNF.Conjuncts {
		switch classifyCombineIndexLeftmost(vt, info, conjunctIndex, conj) {
		case combineIndexLeftmostMissingPrefix:
			missing = true
		case combineIndexLeftmostPrefixNotEq:
			notEq = true
		}
	}
	if missing {
		return r.combineIndexLeftmostIssue(ctx, vt, false)
	}
	if notEq {
		return r.combineIndexLeftmostIssue(ctx, vt, true)
	}
	return nil
}

type combineIndexLeftmostKind int

const (
	combineIndexLeftmostNone combineIndexLeftmostKind = iota
	combineIndexLeftmostMissingPrefix
	combineIndexLeftmostPrefixNotEq
)

// classifyCombineIndexLeftmost scores one DNF conjunct. OR branches must not
// share a matched-column set: (A AND B) OR (C AND D) is two independent
// composite-index matches, not one union of A,B,C,D.
func classifyCombineIndexLeftmost(vt *explain.VirtualTable, info *db.TableInfo, conjunctIndex int, conj *explain.Conjunct) combineIndexLeftmostKind {
	if conj == nil || info == nil {
		return combineIndexLeftmostNone
	}
	type matchCol struct {
		Pos   int
		Col   string
		Match bool
	}
	type matchIndex struct {
		Name string
		Cols []*matchCol
	}
	matched := map[string]*matchIndex{}
	add := func(idx *db.TableIndexMeta, pos int, colName string, match bool) {
		infoMatch, ok := matched[idx.Name]
		if !ok {
			infoMatch = &matchIndex{Name: idx.Name}
			matched[idx.Name] = infoMatch
		}
		infoMatch.Cols = append(infoMatch.Cols, &matchCol{Pos: pos, Col: colName, Match: match})
	}
	process := func(colName string, match bool) {
		colL := strings.ToLower(colName)
		if colL == "" {
			return
		}
		for _, idx := range getCompositeIndexes(info, colL) {
			for i, col := range idx.Columns {
				if strings.EqualFold(col.ColumnNameL, colL) || strings.EqualFold(col.ColumnName, colL) {
					add(idx, i, colName, match)
					break
				}
			}
		}
	}
	walkConjunctConditions(vt, info, conjunctIndex, conj, func(cond dnfCondition) {
		if cond.Column == "" {
			return
		}
		match := cond.Kind == ""
		if cond.Op != nil && cond.Op.Code == explain.OpConditionCodeLikeWild {
			match = false
		}
		if cond.Kind == conditionFactLeadingWildcard || cond.Kind == conditionFactNegation {
			match = false
		}
		process(cond.Column, match)
	})
	if len(matched) == 0 {
		return combineIndexLeftmostNone
	}
	var matchPos0, matchPosNot0, matchPos0NotEq int
	for _, idx := range matched {
		sort.Slice(idx.Cols, func(i, j int) bool { return idx.Cols[i].Pos < idx.Cols[j].Pos })
		if idx.Cols[0].Pos != 0 {
			matchPosNot0++
			continue
		}
		matchPos0++
		if !idx.Cols[0].Match {
			matchPos0NotEq++
		}
	}
	if matchPos0NotEq > 0 && matchPos0NotEq == matchPos0 {
		return combineIndexLeftmostPrefixNotEq
	}
	if matchPosNot0 > 0 && matchPos0 == 0 {
		return combineIndexLeftmostMissingPrefix
	}
	return combineIndexLeftmostNone
}

func (r *WhereAuditRule) combineIndexLeftmostIssue(ctx *AnalyzeContext, vt *explain.VirtualTable, notEq bool) *Issue {
	message, detail := OptWhereCombineIndexLeftMessage, OptWhereCombineIndexLeftDetail
	if notEq {
		message, detail = OptWhereCombineIndexLeftNotEqMessage, OptWhereCombineIndexLeftNotEqDetail
	}
	issue := &Issue{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategoryIndex,
		Type:        IssueWhereCombineIndexLeft,
		Severity:    analysis.SeverityWarning,
		Clause:      "WHERE",
		ExplainLine: -1,
		Message:     ctx.Localize(message, nil),
		MessageRef:  NewMessageRef(message, nil),
		Detail:      ctx.Localize(detail, nil),
		DetailRef:   NewMessageRef(detail, nil),
	}
	bindWhereIssue(issue, vt)
	return issue
}

func (r *WhereAuditRule) issueIndexValTypeFromExpr(ctx *AnalyzeContext, expr parser.ExprNode) *Issue {
	bin, ok := expr.(*parser.BinaryOperationExpr)
	if !ok || bin == nil {
		return nil
	}
	switch bin.Op {
	case parser.OpLogicAnd, parser.OpLogicOr:
		return nil
	}
	if col, ok := bin.L.(*parser.ColumnNameExpr); ok {
		if issue := r.issueIndexValType(ctx, col, bin.R); issue != nil {
			return issue
		}
	}
	if col, ok := bin.R.(*parser.ColumnNameExpr); ok {
		return r.issueIndexValType(ctx, col, bin.L)
	}
	return nil
}

func uniqueSorted(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := values[:0]
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, dup := seen[value]; dup {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}
