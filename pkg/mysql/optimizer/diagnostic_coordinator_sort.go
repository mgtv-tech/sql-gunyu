package optimizer

import (
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

// orderingFactKind classifies a GROUP BY / ORDER BY shape that is not a plain column.
// It is internal evidence and is not part of the public result contract.
type orderingFactKind string

const (
	orderingFactFunction   orderingFactKind = "function"
	orderingFactArithmetic orderingFactKind = "arithmetic"
)

// orderingFact is one GROUP BY or ORDER BY expression that is not a plain column.
// It only proves the expression shape. It does not prove filesort or temporary table.
type orderingFact struct {
	Issue           *Issue
	QueryBlockID    int
	RelationKey     relation.Key
	Alias           string
	Table           string
	Column          string
	Expression      string
	Clause          string
	Kind            orderingFactKind
	InitialSeverity analysis.Severity
	Bound           bool
}

// sortGroupAssessment is one bound plan-node filesort or temporary-table symptom.
type sortGroupAssessment struct {
	Issue        *Issue
	QueryBlockID int
	RelationKey  relation.Key
	Alias        string
	Table        string
	Symptom      string
	AccessType   string
	Rows         int64
	Extra        string
	CurrentKey   string
	Bound        bool
}

// subqueryFactKind classifies a subquery execution shape.
type subqueryFactKind string

const (
	subqueryFactDependent   subqueryFactKind = "dependent"
	subqueryFactMaterialize subqueryFactKind = "materialize"
)

// subqueryFact is one DEPENDENT_SUBQUERY or EXPENSIVE_MATERIALIZE shape.
// It does not explain a missing index on an outer relation.
type subqueryFact struct {
	Issue             *Issue
	QueryBlockID      int
	OuterQueryBlockID int
	Table             string
	PlanPath          string
	Kind              subqueryFactKind
	InitialSeverity   analysis.Severity
	Bound             bool
}

// sortEvidenceState is the stage-4 coordination decision. Causal attribution is
// not enabled until PredicateID lands, so the only reachable states are
// unknown (identity incomplete or not the same node) and deferred (same bound
// node, but no causal action).
type sortEvidenceState string

const (
	sortEvidenceUnknown  sortEvidenceState = "unknown"
	sortEvidenceDeferred sortEvidenceState = "deferred"
)

// sortGroupLink records whether an ordering fact and a sort/group symptom share
// a bound plan node. Stage 4 never upgrades, merges, or suppresses from this.
type sortGroupLink struct {
	Fact       orderingFact
	Assessment *sortGroupAssessment
	State      sortEvidenceState
}

// subqueryLink records a subquery shape against the current issue set. Stage 4
// never treats the shape as an explanation of an outer-relation scan.
type subqueryLink struct {
	Fact          subqueryFact
	State         sortEvidenceState
	ExplainsOuter bool
}

func collectOrderingFacts(results []*RuleResult) []orderingFact {
	var facts []orderingFact
	for _, result := range results {
		if result == nil || result.Rule != "groupby_orderby" {
			continue
		}
		facts = append(facts, result.orderingFacts...)
	}
	return facts
}

func collectSortGroupAssessments(results []*RuleResult) []sortGroupAssessment {
	var assessments []sortGroupAssessment
	for _, result := range results {
		if result == nil || result.Rule != "sort_group" {
			continue
		}
		assessments = append(assessments, result.sortGroupAssessments...)
	}
	return assessments
}

func collectSubqueryFacts(results []*RuleResult) []subqueryFact {
	var facts []subqueryFact
	for _, result := range results {
		if result == nil || result.Rule != "subquery" {
			continue
		}
		facts = append(facts, result.subqueryFacts...)
	}
	return facts
}

func applySortGroupCoordination(issues []*Issue, facts []orderingFact, assessments []sortGroupAssessment) ([]*Issue, bool) {
	_ = evaluateSortGroupLinks(facts, assessments)
	return issues, false
}

func applySubqueryCoordination(issues []*Issue, facts []subqueryFact) ([]*Issue, bool) {
	_ = evaluateSubqueryLinks(facts, issues)
	return issues, false
}

func evaluateSortGroupLinks(facts []orderingFact, assessments []sortGroupAssessment) []sortGroupLink {
	if len(facts) == 0 {
		return nil
	}
	links := make([]sortGroupLink, 0, len(facts))
	for _, fact := range facts {
		matched := false
		for i := range assessments {
			if !sameOrderingNode(fact, assessments[i]) {
				continue
			}
			assessment := assessments[i]
			links = append(links, sortGroupLink{
				Fact:       fact,
				Assessment: &assessment,
				State:      sortEvidenceDeferred,
			})
			matched = true
		}
		if !matched {
			links = append(links, sortGroupLink{
				Fact:  fact,
				State: sortEvidenceUnknown,
			})
		}
	}
	return links
}

func evaluateSubqueryLinks(facts []subqueryFact, issues []*Issue) []subqueryLink {
	if len(facts) == 0 {
		return nil
	}
	links := make([]subqueryLink, 0, len(facts))
	for _, fact := range facts {
		state := sortEvidenceUnknown
		if fact.Bound {
			state = sortEvidenceDeferred
		}
		links = append(links, subqueryLink{
			Fact:          fact,
			State:         state,
			ExplainsOuter: subqueryFactExplainsOuter(fact, issues),
		})
	}
	return links
}

func sameOrderingNode(fact orderingFact, assessment sortGroupAssessment) bool {
	if !fact.Bound || !assessment.Bound {
		return false
	}
	if fact.QueryBlockID <= 0 || assessment.QueryBlockID <= 0 || fact.QueryBlockID != assessment.QueryBlockID {
		return false
	}
	if fact.RelationKey.Empty() || assessment.RelationKey.Empty() || fact.RelationKey != assessment.RelationKey {
		return false
	}
	if fact.Alias != "" && assessment.Alias != "" && !strings.EqualFold(fact.Alias, assessment.Alias) {
		return false
	}
	return true
}

func subqueryFactExplainsOuter(fact subqueryFact, issues []*Issue) bool {
	// Stage 4 never lets a subquery shape explain an outer-relation scan or
	// missing index. The function exists so the invariant is explicit and tested.
	if fact.Issue == nil {
		return false
	}
	for _, issue := range issues {
		if issue == nil || issue == fact.Issue {
			continue
		}
		switch issue.Type {
		case IssueFullTableScan, IssueOptIndexScan, IssueMissingIndexBlocked, IssueJoinFullScan, IssueJoinNoIndex:
		default:
			continue
		}
		if fact.QueryBlockID > 0 && issue.QueryBlockID > 0 && fact.QueryBlockID == issue.QueryBlockID {
			continue
		}
		return false
	}
	return false
}

func newSubqueryFact(issue *Issue, kind subqueryFactKind, queryBlockID, outerQueryBlockID int, planPath string) subqueryFact {
	fact := subqueryFact{
		Issue:             issue,
		Kind:              kind,
		QueryBlockID:      queryBlockID,
		OuterQueryBlockID: outerQueryBlockID,
		PlanPath:          planPath,
		Bound:             queryBlockID > 0,
	}
	if issue != nil {
		fact.Table = issue.Table
		fact.InitialSeverity = issue.Severity
		if issue.QueryBlockID == 0 && queryBlockID > 0 {
			issue.QueryBlockID = queryBlockID
		}
	}
	return fact
}

func sortGroupAssessmentFromIssue(pt *explain.VirtualTable, issue *Issue) sortGroupAssessment {
	assessment := sortGroupAssessment{
		Issue:        issue,
		QueryBlockID: queryBlockID(pt),
		RelationKey:  relationKeyOf(pt),
		Alias:        relationAlias(pt),
		Bound:        relationBindingComplete(pt),
	}
	if pt != nil {
		assessment.Table = pt.GetRealNameO()
	}
	if issue != nil {
		assessment.Symptom = planSymptom(issue.Type)
		assessment.AccessType = issue.AccessType
		assessment.Rows = issue.Rows
		assessment.Extra = issue.Extra
		assessment.CurrentKey = issue.CurrentKey
		if assessment.QueryBlockID == 0 {
			assessment.QueryBlockID = issue.QueryBlockID
		}
		if assessment.Alias == "" {
			assessment.Alias = issue.TableAlias
		}
		if assessment.Table == "" {
			assessment.Table = issue.Table
		}
	}
	if !assessment.Bound || assessment.QueryBlockID <= 0 || assessment.RelationKey.Empty() || strings.TrimSpace(assessment.Alias) == "" || assessment.AccessType == "" || assessment.Symptom == "" {
		assessment.Bound = false
	}
	return assessment
}

func annotatePlanIssueIdentity(pt *explain.VirtualTable, issues []*Issue) {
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

func orderingFactKindFromExpr(expr parser.ExprNode) orderingFactKind {
	kind, _ := classifyConditionFact(expr)
	switch kind {
	case conditionFactFunction:
		return orderingFactFunction
	case conditionFactArithmetic:
		return orderingFactArithmetic
	default:
		if _, ok := expr.(*parser.FuncCallExpr); ok {
			return orderingFactFunction
		}
		return orderingFactArithmetic
	}
}

func firstColumnName(expr parser.ExprNode) *parser.ColumnName {
	if expr == nil {
		return nil
	}
	if col := parser.ExtractColumn(expr); col != nil {
		return col
	}
	switch node := expr.(type) {
	case *parser.FuncCallExpr:
		for _, arg := range node.Args {
			if col := firstColumnName(arg); col != nil {
				return col
			}
		}
	case *parser.BinaryOperationExpr:
		if col := firstColumnName(node.L); col != nil {
			return col
		}
		return firstColumnName(node.R)
	case *parser.UnaryOperationExpr:
		return firstColumnName(node.V)
	case *parser.ParenthesesExpr:
		return firstColumnName(node.Expr)
	}
	return nil
}

func selectQueryBlockID(sel *parser.SelectStmt) int {
	if sel == nil {
		return 0
	}
	return sel.QueryBlockOffset + 1
}

func bindOrderingFact(ctx *AnalyzeContext, fact *orderingFact, col *parser.ColumnName, fallbackTable string) {
	if fact == nil {
		return
	}
	schema := ""
	table := fallbackTable
	alias := ""
	if col != nil {
		schema = col.GetSchemaNameL()
		alias = col.Table.O
		if alias == "" {
			alias = col.GetOriginalTableNameL()
		}
		table = firstNonEmpty(col.ActualTable().O, col.Table.O, fallbackTable)
		if fact.Column == "" {
			fact.Column = col.GetColumnNameO()
		}
	}
	fact.Table = firstNonEmpty(table, fact.Table, fallbackTable)
	fact.Alias = firstNonEmpty(alias, fact.Alias)
	if ctx == nil {
		return
	}
	pt := physicalTableForJoinName(ctx, schema, firstNonEmpty(alias, table))
	if pt == nil {
		pt = physicalTableForJoinName(ctx, schema, table)
	}
	if pt == nil {
		if key, ok := ctx.relationKeyForName(schema, firstNonEmpty(alias, table, fallbackTable)); ok {
			fact.RelationKey = key
		}
		if fact.QueryBlockID == 0 {
			if sel := getSelectStmt(ctx); sel != nil {
				fact.QueryBlockID = selectQueryBlockID(sel)
			}
		}
		return
	}
	fact.QueryBlockID = queryBlockID(pt)
	fact.RelationKey = relationKeyOf(pt)
	fact.Alias = relationAlias(pt)
	fact.Table = firstNonEmpty(pt.GetRealNameO(), fact.Table)
	fact.Bound = relationBindingComplete(pt)
}

func applyOrderingIdentity(issue *Issue, fact orderingFact) {
	if issue == nil {
		return
	}
	if fact.Table != "" {
		issue.Table = fact.Table
	}
	if fact.Alias != "" {
		issue.TableAlias = fact.Alias
	}
	if fact.QueryBlockID > 0 {
		issue.QueryBlockID = fact.QueryBlockID
	}
	if !fact.RelationKey.Empty() {
		issue.relationKey = fact.RelationKey
	}
	if fact.Expression != "" {
		issue.ExprSQL = fact.Expression
	}
	if fact.Column != "" {
		appendIssueColumn(issue, fact.Column)
	}
}
