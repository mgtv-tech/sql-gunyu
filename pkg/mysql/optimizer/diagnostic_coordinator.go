package optimizer

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

// conditionFactKind classifies a WHERE shape that may affect index use.
// It is internal evidence and is not part of the public result contract.
type conditionFactKind string

const (
	conditionFactFunction        conditionFactKind = "function"
	conditionFactArithmetic      conditionFactKind = "arithmetic"
	conditionFactLeadingWildcard conditionFactKind = "leading_wildcard"
	conditionFactNegation        conditionFactKind = "negation"
	conditionFactOther           conditionFactKind = "other"
)

// whereConjunctState is the WHERE-specific access state of one conjunct.
type whereConjunctState string

const (
	whereStateServed               whereConjunctState = "Served"
	whereStateBlockedExistingIndex whereConjunctState = "BlockedExistingIndex"
	whereStateMissingIndex         whereConjunctState = "MissingIndex"
	// whereStatePartiallyServed is declared by the design (design 6/7 state table:
	// "other OR branch or conjunct already has an access path" -> "only the
	// unserved branch enters candidate generation") but is not produced by the
	// current classifier. In assessConjunctAccess a conjunct only reaches the
	// default branch when conjunctHasAnyIndex is false, and conjunctHasAlternative
	// is true exactly when a sibling conjunct is served by an index. Such a
	// sibling satisfies conjunctHasAlternative for itself, so it also falls
	// through to the final `else` and is classified MissingIndex, never Served.
	// The state therefore stays held by construction, and the switch in
	// applyWhereCoordination deliberately leaves it silent (plan.md phase 2 item 3:
	// only MissingIndex enters handleMissingIndexByNew). Do not add a
	// coordination action for it without first making the classifier able to emit
	// it; the invariant is locked by
	// TestWhereCoordinationPartiallyServedStateStaysSilent.
	whereStatePartiallyServed whereConjunctState = "PartiallyServed"
	whereStateUnknown         whereConjunctState = "Unknown"
)

// impactState is the generic coordination decision. WHERE states map into it
// without relaxing the WHERE counterfactual conditions.
type impactState string

const (
	impactServed              impactState = "Served"
	impactBlockedExistingPath impactState = "BlockedExistingPath"
	impactMissingPath         impactState = "MissingPath"
	impactPartiallyServed     impactState = "PartiallyServed"
	impactSymptomObserved     impactState = "SymptomObserved"
	impactUnknown             impactState = "Unknown"
)

// conditionFact is one pushed-down WHERE expression that may block an index.
// Identity is the query block, relation, conjunct, condition set, and index.
type conditionFact struct {
	Issue                *Issue
	QueryBlockID         int
	RelationKey          relation.Key
	Alias                string
	ConjunctIndex        int
	ConditionSet         string
	ConditionIndex       int
	Expression           string
	Kind                 conditionFactKind
	Column               string
	InitialSeverity      analysis.Severity
	ExistingIndexColumns []string
	DNFOverflow          bool
	Bound                bool
}

// accessAssessment is one conjunct's access decision before candidate generation.
type accessAssessment struct {
	QueryBlockID   int
	RelationKey    relation.Key
	ConjunctIndex  int
	State          whereConjunctState
	ServingIndexes []string
	BlockedIndexes []string
	FactKeys       []string
	// HasAlternative records the design-required evidence "another conjunct, OR
	// branch or existing index can serve this relation" (design 6). It is
	// recorded on every Served and BlockedExistingIndex assessment for diagnosis
	// and future coordination, but no current case in applyWhereCoordination
	// consumes it: Served only notes the serving index and BlockedExistingIndex
	// only upgrades the condition fact, while whereStatePartiallyServed (the one
	// state whose design action would use this evidence) is never emitted by
	// assessConjunctAccess. Keeping it write-only is intentional; wiring it into a
	// new suppression or upgrade without a design requirement would change public
	// behavior.
	HasAlternative bool
	// UncoveredOrdinary reports that a conjunct classified as
	// BlockedExistingIndex still carries ordinary predicates that no index can
	// serve. Those predicates keep their independent missing-index diagnosis
	// (design 7.3: the bad writing on one column does not consume a missing
	// index produced by another column).
	UncoveredOrdinary bool
	Evidence          string
	DNFOverflow       bool
	ExplainsScan      bool
	AccessType        string
	Rows              int64
	Filtered          float64
	Extra             string
}

type planNodeKey struct {
	QueryBlockID int
	Relation     string
	Alias        string
	AccessPath   string
	Symptom      string
}

func (k planNodeKey) complete() bool {
	return k.Relation != "" && k.Alias != "" && k.AccessPath != "" && k.Symptom != "" && k.QueryBlockID > 0
}

func (k planNodeKey) String() string {
	return strings.Join([]string{
		strconv.Itoa(k.QueryBlockID),
		k.Relation,
		k.Alias,
		k.AccessPath,
		k.Symptom,
	}, "|")
}

// diagnosticCoordinator replaces the flattened dynamic issue set. It merges
// synonymous symptoms on one bound plan node and applies WHERE access decisions.
// Static analysis does not register or call it.
type diagnosticCoordinator struct{}

func (c *diagnosticCoordinator) Name() string { return "diagnostic_coordinator" }

func (c *diagnosticCoordinator) Process(ctx *AnalyzeContext, results []*RuleResult) []*Issue {
	original := flattenRuleResults(results)
	if len(original) == 0 {
		return original
	}

	facts := collectConditionFacts(results)
	assessments := collectAccessAssessments(results)
	merged, changed := mergeSynonymSymptoms(original)
	coordinated, whereChanged := applyWhereCoordination(ctx, merged, facts, assessments)
	coordinated, joinChanged := applyJoinCoordination(ctx, coordinated, collectJoinOnFacts(results), collectJoinAssessments(results))
	// Stage 4 registers ordering and subquery facts, then records insufficient
	// or deferred evidence. Causal attribution is not enabled until PredicateID
	// lands, so these steps never change the public issue set.
	coordinated, _ = applySortGroupCoordination(coordinated, collectOrderingFacts(results), collectSortGroupAssessments(results))
	coordinated, _ = applySubqueryCoordination(coordinated, collectSubqueryFacts(results))
	if !changed && !whereChanged && !joinChanged {
		return original
	}
	return coordinated
}

func mergeSynonymSymptoms(issues []*Issue) ([]*Issue, bool) {
	type group struct {
		indexes []int
	}
	groups := map[string]*group{}
	order := make([]string, 0)
	for i, issue := range issues {
		key, ok := boundPlanNodeKey(issue)
		if !ok {
			continue
		}
		id := key.String()
		if groups[id] == nil {
			groups[id] = &group{}
			order = append(order, id)
		}
		groups[id].indexes = append(groups[id].indexes, i)
	}

	drop := map[int]bool{}
	changed := false
	for _, id := range order {
		indexes := groups[id].indexes
		if len(indexes) < 2 {
			continue
		}
		keep := selectSynonymKeeper(issues, indexes)
		keeper := issues[keep]
		for _, idx := range indexes {
			if idx == keep {
				continue
			}
			if !transferSymptomEvidence(keeper, issues[idx]) {
				continue
			}
			drop[idx] = true
			changed = true
		}
	}
	if !changed {
		return issues, false
	}
	out := make([]*Issue, 0, len(issues))
	for i, issue := range issues {
		if !drop[i] {
			out = append(out, issue)
		}
	}
	return out, true
}

func boundPlanNodeKey(issue *Issue) (planNodeKey, bool) {
	if issue == nil || issue.relationKey.Empty() || strings.TrimSpace(issue.TableAlias) == "" || issue.QueryBlockID <= 0 {
		return planNodeKey{}, false
	}
	symptom := planSymptom(issue.Type)
	access := strings.TrimSpace(issue.AccessType)
	if symptom == "" || access == "" {
		return planNodeKey{}, false
	}
	return planNodeKey{
		QueryBlockID: issue.QueryBlockID,
		Relation:     issue.relationKey.Encode(),
		Alias:        strings.ToLower(strings.TrimSpace(issue.TableAlias)),
		AccessPath:   strings.ToLower(access),
		Symptom:      symptom,
	}, true
}

// selectSynonymKeeper chooses the issue that survives a synonym merge. The
// retention rank from plan.md phase 1 item 5 is the primary key. Ties are
// resolved by stable semantic fields rather than by the position the issue
// happened to occupy in the flattened rule results, so repeated analysis and a
// shuffled rule order produce the same keeper.
func selectSynonymKeeper(issues []*Issue, indexes []int) int {
	keep := indexes[0]
	for _, idx := range indexes[1:] {
		if synonymKeeperLess(issues[idx], issues[keep]) {
			keep = idx
		}
	}
	return keep
}

// synonymKeeperLess reports whether candidate should be preferred over current.
// It is a strict total order over the compared fields: a candidate only wins
// when it is strictly better, so the first of two fully equal issues stays.
func synonymKeeperLess(candidate, current *Issue) bool {
	candRank, curRank := symptomRetentionRank(candidate), symptomRetentionRank(current)
	if candRank != curRank {
		return candRank < curRank
	}
	candKey, curKey := synonymIssueKey(candidate), synonymIssueKey(current)
	return candKey < curKey
}

// synonymIssueKey renders the deterministic identity of an issue for tie
// breaking. It uses only semantic fields and never the slice position, so the
// comparison is stable across runs.
func synonymIssueKey(issue *Issue) string {
	if issue == nil {
		return ""
	}
	return strings.Join([]string{
		issue.relationKey.Encode(),
		strconv.Itoa(issue.QueryBlockID),
		strings.ToLower(strings.TrimSpace(issue.TableAlias)),
		string(issue.Type),
		strings.TrimSpace(issue.CurrentKey),
		strings.TrimSpace(issue.PossibleKeys),
		strings.TrimSpace(issue.AccessType),
		strings.TrimSpace(issue.ExprSQL),
		issue.LocationSignature(),
		strings.TrimSpace(issue.ID),
	}, "|")
}

func planSymptom(issueType IssueType) string {
	switch issueType {
	case IssueFullTableScan, IssueJoinFullScan:
		return "full_scan"
	case IssueOptIndexScan:
		return "index_scan"
	case IssueFilesort:
		return "filesort"
	case IssueTempTable:
		return "temp_table"
	default:
		return ""
	}
}

func symptomRetentionRank(issue *Issue) int {
	if issue == nil {
		return 3
	}
	if hasExecutableIndexOrHint(issue) {
		return 0
	}
	if describesJoinOrSortNeed(issue) {
		return 1
	}
	return 2
}

func hasExecutableIndexOrHint(issue *Issue) bool {
	for _, suggestion := range issue.Suggestions {
		if suggestion == nil {
			continue
		}
		if len(suggestion.HintChanges) > 0 || len(suggestion.IndexColumns) > 0 || suggestion.Index != nil {
			return true
		}
		for _, action := range suggestion.Actions {
			if action == nil {
				continue
			}
			switch action.Type {
			case SugCreateIndex, SugModifyIndex, SugDropIndex, SugCoveringIndex,
				SugRemoveForce, SugRemoveIgnore, SugChangeForce:
				if strings.TrimSpace(action.SQL) != "" {
					return true
				}
			}
		}
	}
	return false
}

func describesJoinOrSortNeed(issue *Issue) bool {
	switch issue.Type {
	case IssueJoinFullScan, IssueFilesort, IssueTempTable:
		return true
	default:
		return false
	}
}

func transferSymptomEvidence(keep, other *Issue) bool {
	if keep == nil || other == nil {
		return false
	}
	if strings.TrimSpace(other.CurrentKey) != "" && strings.TrimSpace(keep.CurrentKey) == "" {
		keep.CurrentKey = other.CurrentKey
	}
	if other.Rows > keep.Rows {
		keep.Rows = other.Rows
	}
	if other.Filtered > keep.Filtered {
		keep.Filtered = other.Filtered
	}
	if strings.TrimSpace(other.PossibleKeys) != "" && !strings.Contains(keep.PossibleKeys, other.PossibleKeys) {
		if strings.TrimSpace(keep.PossibleKeys) == "" {
			keep.PossibleKeys = other.PossibleKeys
		} else {
			keep.PossibleKeys = keep.PossibleKeys + "," + other.PossibleKeys
		}
	}
	keep.Extra = mergeDistinctText(keep.Extra, other.Extra)
	keep.Suggestions = mergeSuggestions(keep.Suggestions, other.Suggestions)
	// All transferable evidence has been copied to keep; always report success.
	// (There is no partial-transfer state: we copy what we can and keep the
	// caller's decision about whether to drop the merged issue.)
	return true
}

func mergeDistinctText(base, extra string) string {
	base = strings.TrimSpace(base)
	extra = strings.TrimSpace(extra)
	if extra == "" || strings.Contains(base, extra) {
		return base
	}
	if base == "" {
		return extra
	}
	return base + "; " + extra
}

func collectConditionFacts(results []*RuleResult) []conditionFact {
	var facts []conditionFact
	for _, result := range results {
		if result == nil || result.Rule != "where_audit" {
			continue
		}
		for _, fact := range result.conditionFacts {
			if fact.Issue == nil {
				continue
			}
			facts = append(facts, fact)
		}
	}
	return facts
}

func collectAccessAssessments(results []*RuleResult) []accessAssessment {
	var assessments []accessAssessment
	for _, result := range results {
		if result == nil || result.Rule != "table_index" {
			continue
		}
		assessments = append(assessments, result.accessAssessments...)
	}
	return assessments
}

func applyWhereCoordination(ctx *AnalyzeContext, issues []*Issue, facts []conditionFact, assessments []accessAssessment) ([]*Issue, bool) {
	if len(facts) == 0 && len(assessments) == 0 {
		return issues, false
	}
	for i := range facts {
		if !facts[i].Bound {
			rebindConditionFact(ctx, &facts[i])
		}
	}
	changed := false
	assessmentByFact := matchAssessments(facts, assessments)
	drop := map[*Issue]bool{}

	for _, fact := range facts {
		assessment, ok := assessmentByFact[factKey(fact)]
		if !ok || !fact.Bound || fact.DNFOverflow || assessment.State == whereStateUnknown || assessment.Evidence == "conflict" {
			continue
		}
		issue := fact.Issue
		if issue == nil {
			continue
		}
		switch assessment.State {
		case whereStateBlockedExistingIndex:
			if upgradeBlockedCondition(ctx, issue, fact, assessment) {
				changed = true
			}
			if assessment.ExplainsScan {
				// suppressExplainedScans transfers assessment evidence to the keeper
				// as its first action, so no separate transferAssessmentEvidence call
				// is needed here.
				if suppressExplainedScans(issues, fact, assessment, issue, drop) {
					changed = true
				}
			}
		case whereStateServed:
			if noteServedIndex(ctx, issue, assessment) {
				changed = true
			}
		}
		// whereStatePartiallyServed and whereStateUnknown intentionally have no
		// arm: the design action for PartiallyServed ("only the unserved branch
		// enters candidate generation", design 7) is already carried out inside
		// table_index before candidate generation, and the state is not reachable
		// from assessConjunctAccess today (see whereStatePartiallyServed). Adding an
		// arm here would silently invent a coordination action. The invariant that
		// neither state produces an extra upgrade or suppression is locked by
		// TestWhereCoordinationPartiallyServedStateStaysSilent.
	}

	if ctx != nil && ctx.HasExplain() {
		for _, issue := range issues {
			if issue == nil || issue.Type != IssueWhereCheckHasIndex || drop[issue] {
				continue
			}
			if explainedByDynamicScan(issues, issue) {
				drop[issue] = true
				changed = true
			}
		}
	}

	if !changed {
		return issues, false
	}
	out := make([]*Issue, 0, len(issues))
	for _, issue := range issues {
		if issue != nil && !drop[issue] {
			out = append(out, issue)
		}
	}
	return out, true
}

func matchAssessments(facts []conditionFact, assessments []accessAssessment) map[string]accessAssessment {
	out := map[string]accessAssessment{}
	for _, fact := range facts {
		for _, assessment := range assessments {
			if assessment.QueryBlockID == fact.QueryBlockID &&
				assessment.RelationKey == fact.RelationKey &&
				assessment.ConjunctIndex == fact.ConjunctIndex &&
				containsString(assessment.FactKeys, factKey(fact)) {
				out[factKey(fact)] = assessment
				break
			}
		}
	}
	return out
}

// rebindConditionFact refreshes a static where_audit condition fact against the
// online EXPLAIN-mapped physical table when where_audit ran before schema or
// EXPLAIN binding completed. Ambiguous or unmapped relations stay unbound.
func rebindConditionFact(ctx *AnalyzeContext, fact *conditionFact) {
	if ctx == nil || fact == nil || fact.QueryBlockID <= 0 || len(ctx.AllPhyTables) == 0 {
		return
	}
	factTable := strings.TrimSpace(fact.RelationKey.Table)
	if factTable == "" && fact.Issue != nil {
		factTable = strings.TrimSpace(fact.Issue.Table)
	}
	factAlias := strings.TrimSpace(fact.Alias)
	var matched *explain.VirtualTable
	for _, pt := range ctx.AllPhyTables {
		if pt == nil || queryBlockID(pt) != fact.QueryBlockID {
			continue
		}
		if factAlias != "" && !strings.EqualFold(relationAlias(pt), factAlias) {
			continue
		}
		ptKey := relationKeyOf(pt)
		if ptKey.Empty() {
			continue
		}
		if fact.RelationKey == ptKey || (fact.RelationKey.Database == "" && factTable != "" && strings.EqualFold(factTable, ptKey.Table)) {
			if matched != nil {
				return
			}
			matched = pt
		}
	}
	if matched == nil {
		return
	}
	fact.RelationKey = relationKeyOf(matched)
	fact.Bound = relationBindingComplete(matched)
	if info := ctx.TableInfoOf(matched); info != nil && fact.Column != "" && isIndexColumn(info, strings.ToLower(fact.Column)) {
		fact.ExistingIndexColumns = existingIndexNamesForColumn(info, fact.Column)
	}
	if fact.Issue != nil {
		bindWhereIssue(fact.Issue, matched)
	}
}

func factKey(fact conditionFact) string {
	return strings.Join([]string{
		strconv.Itoa(fact.QueryBlockID),
		fact.RelationKey.Encode(),
		strconv.Itoa(fact.ConjunctIndex),
		fact.ConditionSet,
		strconv.Itoa(fact.ConditionIndex),
	}, "|")
}

func upgradeBlockedCondition(ctx *AnalyzeContext, issue *Issue, fact conditionFact, assessment accessAssessment) bool {
	if issue.Severity > analysis.SeverityWarning {
		return false
	}
	indexName := firstNonEmpty(strings.Join(assessment.BlockedIndexes, ", "), strings.Join(fact.ExistingIndexColumns, ", "))
	expr := strings.TrimSpace(fact.Expression)
	if expr == "" {
		expr = strings.TrimSpace(issue.ExprSQL)
	}
	if indexName == "" || expr == "" {
		return false
	}
	args := map[string]any{"Expression": expr, "Index": indexName}
	detail, detailRef := localized(ctx, OptWhereBlockedExistingIndexDetail, args)
	changed := false
	if issue.Severity < analysis.SeverityWarning {
		issue.Severity = analysis.SeverityWarning
		changed = true
	}
	if issue.DetailRef == nil || issue.DetailRef.ID != OptWhereBlockedExistingIndexDetail.ID {
		issue.Detail = detail
		issue.DetailRef = detailRef
		changed = true
	}
	return changed
}

func noteServedIndex(ctx *AnalyzeContext, issue *Issue, assessment accessAssessment) bool {
	if issue.Severity > analysis.SeverityNotice {
		return false
	}
	indexName := strings.Join(assessment.ServingIndexes, ", ")
	if indexName == "" {
		return false
	}
	args := map[string]any{"Index": indexName}
	detail, detailRef := localized(ctx, OptWhereServedIndexDetail, args)
	if issue.DetailRef == nil || issue.DetailRef.ID != OptWhereServedIndexDetail.ID {
		issue.Detail = detail
		issue.DetailRef = detailRef
		return true
	}
	return false
}

func suppressExplainedScans(issues []*Issue, fact conditionFact, assessment accessAssessment, keeper *Issue, drop map[*Issue]bool) bool {
	changed := false
	if transferAssessmentEvidence(keeper, assessment) {
		changed = true
	}
	for _, issue := range issues {
		if issue == nil || issue == keeper || drop[issue] {
			continue
		}
		if issue.Type != IssueFullTableScan && issue.Type != IssueOptIndexScan {
			continue
		}
		if !sameBoundRelation(issue, fact) {
			continue
		}
		transferScanOntoCondition(keeper, issue)
		drop[issue] = true
		changed = true
	}
	return changed
}

func transferAssessmentEvidence(keep *Issue, assessment accessAssessment) bool {
	if keep == nil || !assessment.ExplainsScan {
		return false
	}
	changed := false
	if assessment.AccessType != "" && keep.AccessType == "" {
		keep.AccessType = assessment.AccessType
		changed = true
	}
	if assessment.Rows > keep.Rows {
		keep.Rows = assessment.Rows
		changed = true
	}
	if assessment.Filtered > keep.Filtered {
		keep.Filtered = assessment.Filtered
		changed = true
	}
	if extra := mergeDistinctText(keep.Extra, assessment.Extra); extra != keep.Extra {
		keep.Extra = extra
		changed = true
	}
	return changed
}

func sameBoundRelation(issue *Issue, fact conditionFact) bool {
	if !issue.relationKey.Empty() && !fact.RelationKey.Empty() && issue.relationKey != fact.RelationKey {
		return false
	}
	if issue.relationKey.Empty() && !sameRelationAlias(issue, fact) {
		return false
	}
	if issue.QueryBlockID > 0 && fact.QueryBlockID > 0 && issue.QueryBlockID != fact.QueryBlockID {
		return false
	}
	return !fact.RelationKey.Empty()
}

func sameRelationAlias(issue *Issue, fact conditionFact) bool {
	alias := strings.ToLower(strings.TrimSpace(fact.Alias))
	if alias == "" {
		return false
	}
	for _, name := range []string{issue.TableAlias, issue.Table} {
		if strings.EqualFold(strings.TrimSpace(name), alias) {
			return true
		}
	}
	return false
}

func transferScanOntoCondition(keep, scan *Issue) bool {
	if keep == nil || scan == nil {
		return false
	}
	if scan.AccessType != "" {
		keep.AccessType = scan.AccessType
	}
	if scan.Rows > keep.Rows {
		keep.Rows = scan.Rows
	}
	if scan.Filtered > keep.Filtered {
		keep.Filtered = scan.Filtered
	}
	if strings.TrimSpace(scan.CurrentKey) != "" && strings.TrimSpace(keep.CurrentKey) == "" {
		keep.CurrentKey = scan.CurrentKey
	}
	keep.Extra = mergeDistinctText(keep.Extra, scan.Extra)
	keep.Suggestions = mergeSuggestions(keep.Suggestions, scan.Suggestions)
	if keep.QueryBlockID == 0 {
		keep.QueryBlockID = scan.QueryBlockID
	}
	if keep.relationKey.Empty() {
		keep.relationKey = scan.relationKey
	}
	return keep.AccessType != "" || keep.Rows > 0
}

func explainedByDynamicScan(issues []*Issue, staticIssue *Issue) bool {
	for _, issue := range issues {
		if issue == nil || issue == staticIssue {
			continue
		}
		switch issue.Type {
		case IssueFullTableScan, IssueOptIndexScan, IssueMissingIndexBlocked:
		default:
			continue
		}
		if staticIssue.relationKey.Empty() || issue.relationKey.Empty() {
			if !strings.EqualFold(staticIssue.Table, issue.Table) {
				continue
			}
		} else if staticIssue.relationKey != issue.relationKey {
			continue
		}
		if staticIssue.QueryBlockID > 0 && issue.QueryBlockID > 0 && staticIssue.QueryBlockID != issue.QueryBlockID {
			continue
		}
		return true
	}
	return false
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func expressionText(expr parser.ExprNode) string {
	if expr == nil {
		return ""
	}
	if text := strings.TrimSpace(expr.OriginalText()); text != "" {
		return text
	}
	if text := strings.TrimSpace(expr.Text()); text != "" {
		return text
	}
	switch node := expr.(type) {
	case *parser.FuncCallExpr:
		args := make([]string, 0, len(node.Args))
		for _, arg := range node.Args {
			if text := expressionText(arg); text != "" {
				args = append(args, text)
			}
		}
		name := strings.TrimSpace(node.FnName.O)
		if name == "" {
			name = node.FnName.L
		}
		if name == "" {
			return ""
		}
		return name + "(" + strings.Join(args, ", ") + ")"
	case *parser.BinaryOperationExpr:
		left := expressionText(node.L)
		right := expressionText(node.R)
		if left == "" {
			return right
		}
		if right == "" {
			return left
		}
		return left + " " + node.Op.Literal() + " " + right
	case *parser.ParenthesesExpr:
		return expressionText(node.Expr)
	case *parser.ValueExpr:
		if text := evalStringFromExpr(node); text != "" {
			return "'" + text + "'"
		}
		if node.GetValue() == nil {
			return ""
		}
		return strings.TrimSpace(fmt.Sprintf("%v", node.GetValue()))
	case *parser.PatternLikeOrIlikeExpr:
		left := expressionText(node.Expr)
		pattern := evalStringFromExpr(node.Pattern)
		if left == "" || pattern == "" {
			return ""
		}
		op := "LIKE"
		if node.Not {
			op = "NOT LIKE"
		}
		return left + " " + op + " '" + pattern + "'"
	case *parser.PatternInExpr:
		left := expressionText(node.Expr)
		if left == "" {
			return ""
		}
		op := "IN"
		if node.Not {
			op = "NOT IN"
		}
		return left + " " + op
	case *parser.UnaryOperationExpr:
		inner := expressionText(node.V)
		if inner == "" {
			return ""
		}
		if node.Op == parser.OpNot || node.Op == parser.OpNot2 {
			return "NOT " + inner
		}
		return inner
	case *parser.ColumnNameExpr:
		if node.Name == nil {
			return ""
		}
		return node.Name.GetColumnNameO()
	default:
		return ""
	}
}

func existingIndexNamesForColumn(info *db.TableInfo, column string) []string {
	if info == nil || info.Meta == nil || info.Meta.Indexes == nil || column == "" {
		return nil
	}
	metas := info.GetIndexMetasByFirstCol(strings.ToLower(column))
	if len(metas) == 0 {
		return nil
	}
	names := make([]string, 0, len(metas))
	seen := map[string]bool{}
	for _, meta := range metas {
		if meta == nil || meta.Name == "" || seen[meta.Name] {
			continue
		}
		seen[meta.Name] = true
		names = append(names, meta.Name)
	}
	return names
}
