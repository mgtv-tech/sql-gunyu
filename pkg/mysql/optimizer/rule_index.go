package optimizer

import (
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// TableIndexRule 动态索引规则
type TableIndexRule struct{}

func (r *TableIndexRule) Name() string       { return "table_index" }
func (r *TableIndexRule) SubRules() []string { return checkNames(r.Checks()) }

// Checks declares execution dependencies for each selectable check.
func (r *TableIndexRule) Checks() []RuleCheck {
	return []RuleCheck{
		{Name: "full_scan", Requires: RequiresExplain | RequiresMetadata},
		{Name: "poor_selectivity", Requires: RequiresExplain | RequiresMetadata},
		{Name: "force_index", Requires: RequiresExplain | RequiresMetadata},
		{Name: "implicit_conversion", Requires: RequiresExplain | RequiresMetadata},
	}
}
func (r *TableIndexRule) Requires() AnalyzerRequires { return RequiresExplain }

func (r *TableIndexRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	if ctx.VTable == nil {
		return &RuleResult{Rule: r.Name()}
	}

	result := &RuleResult{Rule: r.Name()}
	tables := ctx.AllPhyTables
	thresholds := diagnosticThresholds(ctx)
	for _, pt := range tables {
		ta := pt.TableAccess
		if ta == nil {
			continue
		}

		tableNameL := pt.GetRealNameL()
		tableNameO := pt.GetRealNameO()
		tableInfo := ctx.TableInfoOf(pt)
		if tableInfo == nil {
			continue
		}
		if !virtualTableSupportsIndexDDL(ctx, pt) {
			continue
		}

		// 小表不做优化，但如果是全表扫描则提示。表规模由 Agent 级
		// DiagnosticPolicy 统一定义，避免与其他动态定级路径使用不同阈值。
		if tableInfo.GetTableRows() > 0 && tableInfo.GetTableRows() < thresholds.LargeTableRows {
			// 如果是全表扫描才进行提示
			if ta.AccessIsAll() || ta.NoPossibleIndex() {
				issueID := nextIssueID("OPT")
				issue := &Issue{
					ID:       issueID,
					Source:   SourceExplain,
					Category: IssueCategoryIndex,
					Type:     IssueFullTableScan,
					Severity: analysis.SeverityInfo,
					Clause:   "PLAN",
					Table:    tableNameO,
					Message: ctx.Localize(OptSmallTableWarning, map[string]any{
						"Table": tableNameO, "Rows": tableInfo.GetTableRows(),
					}),
					MessageRef: NewMessageRef(OptSmallTableWarning, map[string]any{
						"Table": tableNameO, "Rows": tableInfo.GetTableRows(),
					}),
				}
				issue.Suggestions = append(issue.Suggestions, &Suggestion{
					ID:      nextSuggestionID(),
					IssueID: issueID,
					Table:   tableNameO,
					Message: ctx.Localize(OptSmallTableWarning, map[string]any{
						"Table": tableNameO, "Rows": tableInfo.GetTableRows(),
					}),
					MessageRef: NewMessageRef(OptSmallTableWarning, map[string]any{
						"Table": tableNameO, "Rows": tableInfo.GetTableRows(),
					}),
					Priority: 1,
				})
				result.Issues = append(result.Issues, bindIssuesToVirtualTable([]*Issue{issue}, pt)...)
			}
			continue
		}

		existingIndexes := tableInfo.GetVirtualIndexes()

		hints := collectIndexHintsFromVTable(ctx.VTable, tableNameL)
		if len(hints) > 0 {
			result.Issues = append(result.Issues, bindIssuesToVirtualTable(handleHintScenario(&AdvisorContext{AnalyzeContext: ctx}, pt, tableInfo, hints, existingIndexes), pt)...)
			continue
		}

		// vtable 中的CNF是没有包含函数操作的列的

		// 如果
		// - 没有用索引：
		//    - 有没有覆盖的CNF？
		//    - 索引不佳
		// - 用了索引：索引不佳，或者SQL不佳

		// 按现有索引将 WHERE 条件的 conjuncts 分为无覆盖和有覆盖两组。
		// covered 只表示索引首列出现在普通 OpConditions，不能单独证明索引完全可用。
		_, covered := classifyCNFs(pt, tableInfo, existingIndexes, tableNameL)
		assessments := assessConjunctAccess(ctx, pt, tableInfo, existingIndexes, tableNameL)
		result.accessAssessments = append(result.accessAssessments, assessments...)
		missing := missingIndexConjuncts(pt, assessments)
		if len(missing) > 0 {
			result.Issues = append(result.Issues, bindIssuesToVirtualTable(handleMissingIndexByNew(&AdvisorContext{AnalyzeContext: ctx}, pt, tableInfo, missing, existingIndexes), pt)...)
		}
		if len(covered) > 0 || (len(missing) == 0 && (pt.OrderFields.Len() > 0 || pt.GroupFields.Len() > 0)) {
			// 已有索引覆盖，或没有缺失索引时，继续检查排序和分组。
			exploration := handleOptimizationScenario(&AdvisorContext{AnalyzeContext: ctx}, pt, tableInfo, covered, existingIndexes)
			result.Issues = append(result.Issues, bindIssuesToVirtualTable(exploration.Issues, pt)...)
			result.Opportunities = append(result.Opportunities, exploration.Opportunities...)
		}
	}

	return result
}

// classifyCNFs 将 WhereDNF 的 conjuncts 分为有索引覆盖和无索引覆盖两组
func classifyCNFs(pt *explain.VirtualTable, tableInfo *db.TableInfo,
	existingIndexes []*db.VirtualIndex, tableNameL string) (uncovered, covered []*explain.Conjunct) {
	if pt.WhereDNF == nil || len(pt.WhereDNF.Conjuncts) == 0 {
		return nil, nil
	}

	for _, conj := range pt.WhereDNF.Conjuncts {
		if conj.OpConditions == nil || conj.OpConditions.Len() == 0 {
			continue
		}
		if conjunctHasAnyIndex(conj, existingIndexes, tableNameL) {
			covered = append(covered, conj)
		} else {
			uncovered = append(uncovered, conj)
		}
	}
	return
}

// assessConjunctAccess classifies each conjunct before candidate generation.
// Only MissingIndex conjuncts are forwarded to the existing missing-index path.
func assessConjunctAccess(ctx *AnalyzeContext, pt *explain.VirtualTable, tableInfo *db.TableInfo,
	existingIndexes []*db.VirtualIndex, tableNameL string) []accessAssessment {
	if pt == nil || pt.WhereDNF == nil {
		return nil
	}
	overflow := pt.WhereDNF.Overflow
	bound := relationBindingComplete(pt)
	evidence, conflict := accessEvidence(ctx, pt, tableInfo)
	var assessments []accessAssessment
	for conjunctIndex, conj := range pt.WhereDNF.Conjuncts {
		if conj == nil {
			continue
		}
		facts := conditionFactsForConjunct(pt, tableInfo, conjunctIndex, conj)
		assessment := accessAssessment{
			QueryBlockID:  queryBlockID(pt),
			RelationKey:   relationKeyOf(pt),
			ConjunctIndex: conjunctIndex,
			FactKeys:      factKeys(facts),
			DNFOverflow:   overflow,
			Evidence:      evidence,
		}
		switch {
		case !bound || tableInfo == nil || overflow || conflict:
			assessment.State = whereStateUnknown
			if conflict {
				assessment.Evidence = "conflict"
			}
		case conjunctHasAnyIndex(conj, existingIndexes, tableNameL):
			assessment.State = whereStateServed
			assessment.ServingIndexes = servingIndexNames(conj, existingIndexes, tableNameL)
			assessment.HasAlternative = conjunctHasAlternative(pt, existingIndexes, tableNameL, conjunctIndex)
		default:
			blocked := blockedIndexNames(facts)
			alternative := conjunctHasAlternative(pt, existingIndexes, tableNameL, conjunctIndex)
			if len(facts) > 0 && len(blocked) > 0 && counterfactualServes(conj, facts, existingIndexes, tableNameL) {
				assessment.State = whereStateBlockedExistingIndex
				assessment.BlockedIndexes = blocked
				assessment.HasAlternative = alternative
				assessment.UncoveredOrdinary = conjunctHasUncoveredOrdinary(conj, existingIndexes, tableNameL)
				assessment.ExplainsScan = explainsRelationScan(pt, facts)
				if assessment.ExplainsScan && pt.TableAccess != nil {
					assessment.AccessType = pt.TableAccess.AccessType
					assessment.Rows = pt.TableAccess.RowsExaminedPerScan
					assessment.Filtered = pt.TableAccess.Filtered
				}
			} else if len(facts) > 0 && alternative {
				assessment.State = whereStatePartiallyServed
				assessment.HasAlternative = true
			} else {
				assessment.State = whereStateMissingIndex
			}
		}
		assessments = append(assessments, assessment)
	}
	return assessments
}

func missingIndexConjuncts(pt *explain.VirtualTable, assessments []accessAssessment) []*explain.Conjunct {
	if pt == nil || pt.WhereDNF == nil {
		return nil
	}
	var missing []*explain.Conjunct
	seen := map[int]bool{}
	for _, assessment := range assessments {
		// A conjunct classified as BlockedExistingIndex is normally excluded from
		// candidate generation. When it still carries ordinary predicates that no
		// index can serve (for example b = 2 against idx_a_b while ABS(a) blocks
		// the prefix), those predicates keep their own missing-index diagnosis
		// (design 7.3). The bad-writing fact is still upgraded by the coordinator.
		forwards := assessment.State == whereStateMissingIndex ||
			(assessment.State == whereStateBlockedExistingIndex && assessment.UncoveredOrdinary)
		if !forwards || seen[assessment.ConjunctIndex] {
			continue
		}
		if assessment.ConjunctIndex < 0 || assessment.ConjunctIndex >= len(pt.WhereDNF.Conjuncts) {
			continue
		}
		conj := pt.WhereDNF.Conjuncts[assessment.ConjunctIndex]
		if conj == nil {
			continue
		}
		seen[assessment.ConjunctIndex] = true
		missing = append(missing, conj)
	}
	return missing
}

func conditionFactsForConjunct(pt *explain.VirtualTable, info *db.TableInfo, conjunctIndex int, conj *explain.Conjunct) []conditionFact {
	if conj == nil {
		return nil
	}
	var facts []conditionFact
	walkConjunctConditions(pt, info, conjunctIndex, conj, func(cond dnfCondition) {
		if fact, ok := newAccessFact(pt, info, conjunctIndex, cond.ConditionSet, cond.ConditionIndex, cond.Expr, cond.Kind, cond.Column); ok {
			facts = append(facts, fact)
		}
	})
	return facts
}

func newAccessFact(pt *explain.VirtualTable, info *db.TableInfo, conjunctIndex int, setName string, conditionIndex int, expr parser.ExprNode, kind conditionFactKind, column string) (conditionFact, bool) {
	if kind == "" {
		return conditionFact{}, false
	}
	fact := conditionFact{
		QueryBlockID:   queryBlockID(pt),
		RelationKey:    relationKeyOf(pt),
		ConjunctIndex:  conjunctIndex,
		ConditionSet:   setName,
		ConditionIndex: conditionIndex,
		Expression:     expressionText(expr),
		Kind:           kind,
		Column:         column,
		DNFOverflow:    pt != nil && pt.WhereDNF != nil && pt.WhereDNF.Overflow,
		Bound:          relationBindingComplete(pt),
	}
	if column != "" && isIndexColumn(info, strings.ToLower(column)) {
		fact.ExistingIndexColumns = existingIndexNamesForColumn(info, column)
	}
	return fact, true
}

func counterfactualServes(conj *explain.Conjunct, facts []conditionFact, indexes []*db.VirtualIndex, tableNameL string) bool {
	if conj == nil || len(facts) == 0 {
		return false
	}
	removedOp := map[int]bool{}
	removedOther := map[int]bool{}
	for _, fact := range facts {
		if len(fact.ExistingIndexColumns) == 0 {
			continue
		}
		switch fact.ConditionSet {
		case "OpConditions":
			removedOp[fact.ConditionIndex] = true
		case "OtherConditions":
			removedOther[fact.ConditionIndex] = true
		}
	}
	if len(removedOp) == 0 && len(removedOther) == 0 {
		return false
	}
	shadow := explain.NewConjunct()
	if conj.OpConditions != nil {
		for i, cond := range conj.OpConditions.Data() {
			if cond == nil || removedOp[i] {
				continue
			}
			if classifyConditionFactKind(cond) != "" {
				continue
			}
			shadow.OpConditions.Append(cond)
		}
	}
	if conj.OtherConditions != nil {
		for i, expr := range conj.OtherConditions.Data() {
			if expr == nil || removedOther[i] {
				continue
			}
			if kind, _ := classifyConditionFact(expr); kind != "" {
				continue
			}
			shadow.OtherConditions.Append(expr)
		}
	}
	// OtherConditions holds expressions that could not be parsed as structured
	// OpConditions (complex predicates, subqueries, etc.). We require the shadow
	// conjunct to have no remaining OtherConditions before claiming the counterfactual
	// succeeds, because an unstructured residual expression may itself prevent index
	// use in ways we cannot evaluate statically. This is a conservative choice: it
	// may miss some BlockedExistingIndex cases when the residual is a pure filter
	// that does not affect the access path, but avoids false upgrades.
	if conjunctHasAnyIndex(shadow, indexes, tableNameL) && shadow.OtherConditions.Len() == 0 {
		return true
	}
	return blockedColumnWouldServe(facts, indexes, tableNameL) && shadow.OtherConditions.Len() == 0 && !shadowOrdinaryPredicateServesIndex(conj, removedOp, indexes, tableNameL)
}

// shadowOrdinaryPredicateServesIndex reports whether a remaining ordinary
// predicate can still provide an access path for the relation. Only a predicate
// on a leftmost column of one of the relation's indexes can do that; a predicate
// on a non-leftmost column (for example b = 2 against idx_a_b) is a residual
// filter once the prefix is blocked and must not veto the counterfactual.
func shadowOrdinaryPredicateServesIndex(conj *explain.Conjunct, removedOp map[int]bool, indexes []*db.VirtualIndex, tableNameL string) bool {
	if conj == nil || conj.OpConditions == nil {
		return false
	}
	for i, cond := range conj.OpConditions.Data() {
		if cond == nil || removedOp[i] || classifyConditionFactKind(cond) != "" {
			continue
		}
		if !opBelongsToTable(cond, tableNameL) {
			continue
		}
		for _, idx := range indexes {
			if idx == nil || idx.TableL != tableNameL || len(idx.ColumnsL) == 0 {
				continue
			}
			if idx.ColumnsL[0] == cond.ColumnL {
				return true
			}
		}
	}
	return false
}

// conjunctHasUncoveredOrdinary reports whether a conjunct still holds ordinary
// predicates that no existing index can serve as a leftmost prefix column. Such
// predicates need their own missing-index diagnosis even when a sibling bad
// writing already blocks a different index (design 7.3).
func conjunctHasUncoveredOrdinary(conj *explain.Conjunct, indexes []*db.VirtualIndex, tableNameL string) bool {
	if conj == nil || conj.OpConditions == nil {
		return false
	}
	for _, cond := range conj.OpConditions.Data() {
		if cond == nil || cond.ColumnL == "" || classifyConditionFactKind(cond) != "" {
			continue
		}
		if !opBelongsToTable(cond, tableNameL) {
			continue
		}
		served := false
		for _, idx := range indexes {
			if idx == nil || idx.TableL != tableNameL || len(idx.ColumnsL) == 0 {
				continue
			}
			if idx.ColumnsL[0] == cond.ColumnL {
				served = true
				break
			}
		}
		if !served {
			return true
		}
	}
	return false
}

func blockedColumnWouldServe(facts []conditionFact, indexes []*db.VirtualIndex, tableNameL string) bool {
	for _, fact := range facts {
		if len(fact.ExistingIndexColumns) == 0 {
			continue
		}
		column := strings.TrimSpace(fact.Column)
		if column == "" {
			continue
		}
		shadow := explain.NewConjunct()
		shadow.OpConditions.Append(&explain.OpCondition{
			ColumnL:    strings.ToLower(column),
			RealTableL: tableNameL,
			Code:       explain.OpConditionCodeEq,
		})
		if conjunctHasAnyIndex(shadow, indexes, tableNameL) {
			return true
		}
	}
	return false
}

func classifyConditionFactKind(cond *explain.OpCondition) conditionFactKind {
	if cond == nil || cond.Expr == nil {
		return ""
	}
	kind, _ := classifyDNFExpr(cond.Expr, cond)
	return kind
}

func conjunctHasAlternative(pt *explain.VirtualTable, indexes []*db.VirtualIndex, tableNameL string, conjunctIndex int) bool {
	if pt == nil || pt.WhereDNF == nil {
		return false
	}
	for i, conj := range pt.WhereDNF.Conjuncts {
		if i == conjunctIndex || conj == nil {
			continue
		}
		if conjunctHasAnyIndex(conj, indexes, tableNameL) {
			return true
		}
	}
	return false
}

func explainsRelationScan(pt *explain.VirtualTable, facts []conditionFact) bool {
	if pt == nil || pt.TableAccess == nil || len(facts) == 0 {
		return false
	}
	if !(pt.TableAccess.AccessIsAll() || pt.TableAccess.AccessIsIndex()) {
		return false
	}
	// Require exactly one OR-branch (conjunct). If there are multiple OR branches,
	// blocking one branch does not fully explain why the whole table is scanned:
	// the other branches could each be served by an index. Without a definitive
	// single-branch explanation we leave the scan issue unsuppressed.
	if pt.WhereDNF == nil || len(pt.WhereDNF.Conjuncts) != 1 {
		return false
	}
	for _, fact := range facts {
		if len(fact.ExistingIndexColumns) == 0 {
			return false
		}
	}
	return true
}

func servingIndexNames(conj *explain.Conjunct, indexes []*db.VirtualIndex, tableNameL string) []string {
	var names []string
	seen := map[string]bool{}
	for _, idx := range indexes {
		if idx == nil || idx.TableL != tableNameL || idx.Name == "" || seen[idx.Name] {
			continue
		}
		if indexCoversConjunct(idx, conj, tableNameL) {
			seen[idx.Name] = true
			names = append(names, idx.Name)
		}
	}
	return names
}

func blockedIndexNames(facts []conditionFact) []string {
	var names []string
	seen := map[string]bool{}
	for _, fact := range facts {
		for _, name := range fact.ExistingIndexColumns {
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			names = append(names, name)
		}
	}
	return names
}

func factKeys(facts []conditionFact) []string {
	keys := make([]string, 0, len(facts))
	for _, fact := range facts {
		keys = append(keys, factKey(fact))
	}
	return keys
}

func accessEvidence(ctx *AnalyzeContext, pt *explain.VirtualTable, info *db.TableInfo) (string, bool) {
	hasMeta := info != nil
	hasExplain := ctx != nil && ctx.HasExplain() && pt != nil && pt.TableAccess != nil
	switch {
	case hasMeta && hasExplain:
		if metadataExplainConflict(pt, info) {
			return "conflict", true
		}
		return "both", false
	case hasExplain:
		return "explain", false
	case hasMeta:
		return "metadata", false
	default:
		return "", false
	}
}

func metadataExplainConflict(pt *explain.VirtualTable, info *db.TableInfo) bool {
	if pt == nil || pt.TableAccess == nil || info == nil {
		return false
	}
	key := strings.TrimSpace(pt.TableAccess.RawKey)
	if key == "" || strings.EqualFold(key, "NULL") {
		return false
	}
	for _, idx := range info.GetVirtualIndexes() {
		if idx != nil && strings.EqualFold(idx.Name, key) {
			return false
		}
	}
	return len(info.GetVirtualIndexes()) > 0
}

func queryBlockID(vt *explain.VirtualTable) int {
	if vt == nil {
		return 0
	}
	return vt.QueryBlockID
}

// handleHintScenario 处理索引提示场景
// 对每个 hint 做三路代价比较: costWithHint / costWithoutHint / costWithNewIndex
// 决策结果生成结构化候选，由整查询 what-if 统一量化 hint 对查询代价的影响
func handleHintScenario(ctx *AdvisorContext, pt *explain.VirtualTable,
	tableInfo *db.TableInfo, hints []*indexHintInfo, allIndexes []*db.VirtualIndex) []*Issue {

	if tableInfo == nil || !tableInfo.HasStats() {
		return nil
	}

	var issues []*Issue
	for _, hint := range hints {

		// Step 1: costWithHint — 模拟 hint 生效时的索引集合
		hintIndexes := filterIndexes(allIndexes, hint, hint.HintType == parser.IndexHintForce)
		var costWithHint *cost.QueryCost
		if len(hintIndexes) > 0 {
			costWithHint = evaluateCostWithIndexes(ctx, hintIndexes, pt, tableInfo,
				hint.HintType == parser.IndexHintForce)
		}

		// Step 2: costWithoutHint — 用全部索引（优化器自由选择）
		costWithoutHint := evaluateCostWithIndexes(ctx, allIndexes, pt, tableInfo, false)

		// Step 3: 生成新候选并计算 costWithNewIndex
		// @TODO

		// Step 4: 决策
		issues = append(issues, makeHintDecision(ctx, pt, hint, costWithHint, costWithoutHint, nil, nil, tableInfo)...)
	}

	return issues
}
