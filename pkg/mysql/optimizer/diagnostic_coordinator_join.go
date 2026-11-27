package optimizer

import (
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

// joinOnFactKind classifies a JOIN ON shape that may affect index use.
// It is internal evidence and is not part of the public result contract.
type joinOnFactKind string

const (
	joinFactFunction        joinOnFactKind = "function"
	joinFactArithmetic      joinOnFactKind = "arithmetic"
	joinFactTypeMismatch    joinOnFactKind = "type_mismatch"
	joinFactCharsetMismatch joinOnFactKind = "charset_mismatch"
)

// joinOnFact is one JOIN ON expression attached to a single JOIN side.
type joinOnFact struct {
	Issue                *Issue
	QueryBlockID         int
	RelationKey          relation.Key
	Alias                string
	Table                string
	Column               string
	Expression           string
	Kind                 joinOnFactKind
	InitialSeverity      analysis.Severity
	ExistingIndexColumns []string
	Bound                bool
	// CandidateOnly marks facts produced from type/charset-mismatch Issues
	// (JOIN_ON_COL_TYPE_MISMATCH, JOIN_ON_COL_CHARSET_MISMATCH). These facts
	// are currently skipped by applyJoinCoordination because a type or charset
	// difference alone does not prove that the existing index is completely
	// blocked — that requires the index-matching rules to confirm it. The field
	// is reserved for future use once PredicateID or an equivalent stable
	// predicate identity is available to close the attribution gap described in
	// diagnostic_causality_design.md §8.3.
	CandidateOnly bool
}

// joinAccessAssessment is one JOIN side's path decision before coordination.
type joinAccessAssessment struct {
	QueryBlockID   int
	RelationKey    relation.Key
	Alias          string
	Table          string
	State          impactState
	JoinColumns    []string
	ServingIndexes []string
	ServingColumns []string
	CTE            bool
	Evidence       string
	AccessType     string
	Rows           int64
	Filtered       float64
	Extra          string
	CurrentKey     string
}

func collectJoinOnFacts(results []*RuleResult) []joinOnFact {
	var facts []joinOnFact
	for _, result := range results {
		if result == nil || result.Rule != "join_static" {
			continue
		}
		facts = append(facts, result.joinOnFacts...)
	}
	return facts
}

func collectJoinAssessments(results []*RuleResult) []joinAccessAssessment {
	var assessments []joinAccessAssessment
	for _, result := range results {
		if result == nil || result.Rule != "join" {
			continue
		}
		assessments = append(assessments, result.joinAssessments...)
	}
	return assessments
}

func applyJoinCoordination(ctx *AnalyzeContext, issues []*Issue, facts []joinOnFact, assessments []joinAccessAssessment) ([]*Issue, bool) {
	if len(issues) == 0 {
		return issues, false
	}
	drop := map[*Issue]bool{}
	changed := suppressJoinFullScanBySameSide(issues, drop)

	assessmentByFact := matchJoinAssessments(facts, assessments)
	for _, fact := range facts {
		if fact.Issue == nil || drop[fact.Issue] || fact.CandidateOnly || !joinFactCanBlockIndex(fact.Kind) {
			continue
		}
		if !fact.Bound || len(fact.ExistingIndexColumns) == 0 {
			continue
		}
		assessment, ok := assessmentByFact[joinFactKey(fact)]
		if !ok || assessment.CTE || assessment.Evidence == "conflict" || assessment.State == impactUnknown {
			continue
		}
		if !joinColumnOnSide(assessment, fact.Column) {
			continue
		}
		if joinSideHasUnblockedIndex(assessment, fact) {
			continue
		}
		if key := strings.TrimSpace(assessment.CurrentKey); key != "" && !strings.EqualFold(key, "NULL") {
			continue
		}
		if upgradeBlockedJoinOn(ctx, fact.Issue, fact) {
			changed = true
		}
		if joinFactExplainsSide(issues, fact, assessment) {
			if suppressExplainedJoinSymptoms(issues, fact, assessment, drop) {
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

func suppressJoinFullScanBySameSide(issues []*Issue, drop map[*Issue]bool) bool {
	changed := false
	for _, issue := range issues {
		if issue == nil || issue.Type != IssueJoinFullScan || drop[issue] {
			continue
		}
		if !joinSideHasFullScanSuppressor(issues, issue) {
			continue
		}
		drop[issue] = true
		changed = true
	}
	return changed
}

func joinSideHasFullScanSuppressor(issues []*Issue, fullScan *Issue) bool {
	for _, issue := range issues {
		if issue == nil || issue == fullScan {
			continue
		}
		switch issue.Type {
		case IssueJoinNoIndex, IssueJoinCTEFullScan, IssueJoinBufferUsed:
			if sameJoinInput(issue, fullScan) {
				return true
			}
		}
	}
	return false
}

func joinFactCanBlockIndex(kind joinOnFactKind) bool {
	return kind == joinFactFunction || kind == joinFactArithmetic
}

func matchJoinAssessments(facts []joinOnFact, assessments []joinAccessAssessment) map[string]joinAccessAssessment {
	out := map[string]joinAccessAssessment{}
	for _, fact := range facts {
		for _, assessment := range assessments {
			if sameJoinFactAssessment(fact, assessment) {
				out[joinFactKey(fact)] = assessment
				break
			}
		}
	}
	return out
}

func sameJoinFactAssessment(fact joinOnFact, assessment joinAccessAssessment) bool {
	if assessment.CTE {
		return false
	}
	if fact.QueryBlockID > 0 && assessment.QueryBlockID > 0 && fact.QueryBlockID != assessment.QueryBlockID {
		return false
	}
	if !fact.RelationKey.Empty() && !assessment.RelationKey.Empty() {
		if fact.RelationKey != assessment.RelationKey {
			return false
		}
		if fact.Alias != "" && assessment.Alias != "" && !strings.EqualFold(fact.Alias, assessment.Alias) {
			return false
		}
		return true
	}
	return false
}

func joinFactKey(fact joinOnFact) string {
	return strings.Join([]string{
		fact.RelationKey.Encode(),
		strings.ToLower(strings.TrimSpace(fact.Alias)),
		strings.ToLower(strings.TrimSpace(fact.Column)),
		string(fact.Kind),
		fact.Expression,
	}, "|")
}

func joinColumnOnSide(assessment joinAccessAssessment, column string) bool {
	column = strings.ToLower(strings.TrimSpace(column))
	if column == "" {
		return false
	}
	for _, joinCol := range assessment.JoinColumns {
		if strings.EqualFold(strings.TrimSpace(joinCol), column) {
			return true
		}
	}
	return false
}

func joinSideHasUnblockedIndex(assessment joinAccessAssessment, fact joinOnFact) bool {
	blocked := strings.ToLower(strings.TrimSpace(fact.Column))
	for _, joinCol := range assessment.ServingColumns {
		if strings.EqualFold(strings.TrimSpace(joinCol), blocked) {
			continue
		}
		return true
	}
	return false
}

func joinFactExplainsSide(issues []*Issue, fact joinOnFact, assessment joinAccessAssessment) bool {
	if assessment.CTE || assessment.State == impactMissingPath {
		return false
	}
	if !joinColumnOnSide(assessment, fact.Column) || joinSideHasUnblockedIndex(assessment, fact) {
		return false
	}
	if joinSideHasIssue(issues, fact, IssueJoinNoIndex) {
		return false
	}
	access := strings.ToLower(strings.TrimSpace(firstNonEmpty(assessment.AccessType, fact.Issue.AccessType)))
	if access != "all" && access != "index" {
		return false
	}
	if key := strings.TrimSpace(assessment.CurrentKey); key != "" && !strings.EqualFold(key, "NULL") {
		return false
	}
	return true
}

func joinSideHasIssue(issues []*Issue, fact joinOnFact, issueType IssueType) bool {
	for _, issue := range issues {
		if issue == nil || issue == fact.Issue || issue.Type != issueType {
			continue
		}
		if sameJoinInput(issue, fact.Issue) {
			return true
		}
	}
	return false
}

func upgradeBlockedJoinOn(ctx *AnalyzeContext, issue *Issue, fact joinOnFact) bool {
	if issue == nil {
		return false
	}
	indexName := strings.Join(fact.ExistingIndexColumns, ", ")
	expr := strings.TrimSpace(fact.Expression)
	if expr == "" {
		expr = strings.TrimSpace(issue.ExprSQL)
	}
	if indexName == "" || expr == "" {
		return false
	}
	args := map[string]any{"Expression": expr, "Index": indexName}
	detail, detailRef := localized(ctx, OptJoinBlockedExistingIndexDetail, args)
	changed := false
	if issue.Severity < analysis.SeverityWarning {
		issue.Severity = analysis.SeverityWarning
		changed = true
	}
	if issue.DetailRef == nil || issue.DetailRef.ID != OptJoinBlockedExistingIndexDetail.ID {
		issue.Detail = detail
		issue.DetailRef = detailRef
		changed = true
	}
	return changed
}

func suppressExplainedJoinSymptoms(issues []*Issue, fact joinOnFact, assessment joinAccessAssessment, drop map[*Issue]bool) bool {
	changed := transferJoinAssessmentEvidence(fact.Issue, assessment)
	for _, issue := range issues {
		if issue == nil || issue == fact.Issue || drop[issue] {
			continue
		}
		if issue.Type != IssueJoinFullScan && issue.Type != IssueJoinBufferUsed {
			continue
		}
		if !sameJoinInput(issue, fact.Issue) {
			continue
		}
		if !transferScanOntoCondition(fact.Issue, issue) {
			continue
		}
		drop[issue] = true
		changed = true
	}
	return changed
}

func transferJoinAssessmentEvidence(keep *Issue, assessment joinAccessAssessment) bool {
	if keep == nil {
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
	if strings.TrimSpace(assessment.CurrentKey) != "" && strings.TrimSpace(keep.CurrentKey) == "" {
		keep.CurrentKey = assessment.CurrentKey
		changed = true
	}
	return changed
}

func sameJoinInput(left, right *Issue) bool {
	if left == nil || right == nil {
		return false
	}
	if left.Type == IssueBadDriverTable || right.Type == IssueBadDriverTable {
		return false
	}
	if left.QueryBlockID > 0 && right.QueryBlockID > 0 && left.QueryBlockID != right.QueryBlockID {
		return false
	}
	if !left.relationKey.Empty() && !right.relationKey.Empty() {
		if left.relationKey != right.relationKey {
			return false
		}
		if left.TableAlias != "" && right.TableAlias != "" && !strings.EqualFold(left.TableAlias, right.TableAlias) {
			return false
		}
		return true
	}
	if !left.relationKey.Empty() || !right.relationKey.Empty() {
		return false
	}
	leftTable := strings.ToLower(strings.TrimSpace(firstNonEmpty(left.TableAlias, left.Table)))
	rightTable := strings.ToLower(strings.TrimSpace(firstNonEmpty(right.TableAlias, right.Table)))
	return leftTable != "" && leftTable == rightTable
}

func annotateJoinIssueIdentity(pt *explain.VirtualTable, issues []*Issue) {
	if pt == nil {
		return
	}
	alias := relationAlias(pt)
	block := queryBlockID(pt)
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		if issue.TableAlias == "" {
			issue.TableAlias = alias
		}
		if issue.QueryBlockID == 0 && block > 0 {
			issue.QueryBlockID = block
		}
	}
}

func assessJoinInput(ctx *AnalyzeContext, pt *explain.VirtualTable, indexIssues []*Issue) joinAccessAssessment {
	assessment := joinAccessAssessment{
		QueryBlockID: queryBlockID(pt),
		RelationKey:  relationKeyOf(pt),
		Alias:        relationAlias(pt),
		Table:        joinSideTableName(pt),
	}
	if pt != nil && pt.IsCTERef() {
		assessment.CTE = true
		assessment.RelationKey = relation.Key{}
		assessment.State = impactSymptomObserved
		fillJoinAccessFromTable(pt, &assessment)
		return assessment
	}
	var info *db.TableInfo
	if ctx != nil {
		info = ctx.TableInfoOf(pt)
	}
	evidence, conflict := accessEvidence(ctx, pt, info)
	assessment.Evidence = evidence
	if conflict {
		assessment.Evidence = "conflict"
		assessment.State = impactUnknown
		fillJoinAccessFromTable(pt, &assessment)
		return assessment
	}
	assessment.JoinColumns = joinColumnsForSide(ctx, pt)
	if info != nil {
		for _, column := range assessment.JoinColumns {
			names := existingIndexNamesForColumn(info, column)
			if len(names) == 0 {
				continue
			}
			assessment.ServingColumns = appendUniqueFold(assessment.ServingColumns, column)
			assessment.ServingIndexes = appendUniqueFold(assessment.ServingIndexes, names...)
		}
	}
	if hasJoinIssueType(indexIssues, IssueJoinNoIndex) {
		assessment.State = impactMissingPath
	} else if pt != nil && pt.TableAccess != nil && !pt.TableAccess.AccessIsAll() && !pt.TableAccess.AccessIsIndex() && len(assessment.ServingIndexes) > 0 {
		assessment.State = impactServed
	} else {
		assessment.State = impactSymptomObserved
	}
	fillJoinAccessFromTable(pt, &assessment)
	return assessment
}

func fillJoinAccessFromTable(pt *explain.VirtualTable, assessment *joinAccessAssessment) {
	if pt == nil || pt.TableAccess == nil || assessment == nil {
		return
	}
	assessment.AccessType = pt.TableAccess.AccessType
	assessment.Rows = pt.TableAccess.RowsExaminedPerScan
	assessment.Filtered = pt.TableAccess.Filtered
	if pt.TableAccess.UsingJoinBuffer != "" {
		assessment.Extra = "Using join buffer (" + pt.TableAccess.UsingJoinBuffer + ")"
	}
	assessment.CurrentKey = strings.TrimSpace(pt.TableAccess.RawKey)
}

func joinSideTableName(pt *explain.VirtualTable) string {
	if pt == nil {
		return ""
	}
	return firstNonEmpty(pt.GetRealNameO(), pt.GetNameO())
}

func joinColumnsForSide(ctx *AnalyzeContext, pt *explain.VirtualTable) []string {
	if pt == nil || pt.JoinFields == nil {
		return nil
	}
	var cols []string
	seen := map[string]bool{}
	rule := JoinRule{}
	for _, field := range pt.JoinFields.All() {
		if field == nil || field.Column == nil || !joinFieldBelongsToVirtualTable(pt, field.Column) {
			continue
		}
		column := strings.ToLower(field.Column.GetColumnNameL())
		if resolved := rule.resolveJoinTarget(ctx, pt, field.Column); resolved != nil && resolved.columnNameL != "" {
			column = resolved.columnNameL
		}
		if column == "" || seen[column] {
			continue
		}
		seen[column] = true
		cols = append(cols, column)
	}
	return cols
}

func hasJoinIssueType(issues []*Issue, issueType IssueType) bool {
	for _, issue := range issues {
		if issue != nil && issue.Type == issueType {
			return true
		}
	}
	return false
}

func appendUniqueFold(dst []string, values ...string) []string {
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || containsStringFold(dst, value) {
			continue
		}
		dst = append(dst, value)
	}
	return dst
}

func containsStringFold(values []string, want string) bool {
	for _, value := range values {
		if strings.EqualFold(strings.TrimSpace(value), strings.TrimSpace(want)) {
			return true
		}
	}
	return false
}

func joinOnFactKindFromExpr(expr parser.ExprNode) joinOnFactKind {
	kind, _ := classifyConditionFact(expr)
	switch kind {
	case conditionFactFunction:
		return joinFactFunction
	case conditionFactArithmetic:
		return joinFactArithmetic
	default:
		if _, ok := expr.(*parser.FuncCallExpr); ok {
			return joinFactFunction
		}
		return joinFactArithmetic
	}
}

func bindJoinOnFact(ctx *AnalyzeContext, fact *joinOnFact, schema, table, alias, column string) {
	if fact == nil {
		return
	}
	fact.Column = column
	fact.Table = firstNonEmpty(table, fact.Table)
	fact.Alias = firstNonEmpty(alias, fact.Alias)
	if ctx == nil {
		return
	}
	pt := physicalTableForJoinName(ctx, schema, firstNonEmpty(alias, table))
	if pt == nil {
		pt = physicalTableForJoinName(ctx, schema, table)
	}
	if pt == nil {
		if key, ok := ctx.relationKeyForName(schema, firstNonEmpty(alias, table)); ok {
			fact.RelationKey = key
			if info := ctx.TableInfo(key); info != nil && column != "" {
				fact.ExistingIndexColumns = existingIndexNamesForColumn(info, column)
			}
		}
		return
	}
	fact.QueryBlockID = queryBlockID(pt)
	fact.RelationKey = relationKeyOf(pt)
	fact.Alias = relationAlias(pt)
	if fact.Table == "" {
		fact.Table = joinSideTableName(pt)
	}
	fact.Bound = relationBindingComplete(pt)
	if info := ctx.TableInfoOf(pt); info != nil && column != "" {
		fact.ExistingIndexColumns = existingIndexNamesForColumn(info, column)
	}
}

func physicalTableForJoinName(ctx *AnalyzeContext, schema, name string) *explain.VirtualTable {
	name = strings.TrimSpace(name)
	if ctx == nil || name == "" {
		return nil
	}
	var matched []*explain.VirtualTable
	for _, table := range ctx.physicalTables() {
		if table == nil {
			continue
		}
		if schema != "" {
			identity := table.RelationIdentity()
			if !strings.EqualFold(relationKeyOf(table).Database, schema) && !strings.EqualFold(identity.DisplayDatabase, schema) {
				continue
			}
		}
		for _, candidate := range []string{relationAlias(table), table.GetAsNameL(), table.GetNameO(), table.GetRealNameO(), table.GetRealNameL()} {
			if candidate != "" && strings.EqualFold(candidate, name) {
				matched = append(matched, table)
				break
			}
		}
	}
	if len(matched) != 1 {
		return nil
	}
	return matched[0]
}

func joinTypeCharsetFacts(issues []*Issue) []joinOnFact {
	var facts []joinOnFact
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		kind := joinOnFactKind("")
		switch issue.Type {
		case IssueJoinOnColTypeMismatch:
			kind = joinFactTypeMismatch
		case IssueJoinOnColCharsetMismatch:
			kind = joinFactCharsetMismatch
		default:
			continue
		}
		facts = append(facts, joinOnFact{
			Issue:           issue,
			Kind:            kind,
			Table:           issue.Table,
			Alias:           issue.TableAlias,
			InitialSeverity: issue.Severity,
			CandidateOnly:   true,
		})
	}
	return facts
}
