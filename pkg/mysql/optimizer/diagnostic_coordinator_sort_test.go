package optimizer

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
)

func TestGroupByOrderByRegistersOrderingFacts(t *testing.T) {
	ctx := newGroupByOrderByTestContext(t, "SELECT DATE(a), SUM(c) FROM t GROUP BY DATE(a) ORDER BY a + 1", nil)
	result := (&GroupByOrderByRule{}).Analyze(ctx)
	if len(result.orderingFacts) != 2 {
		t.Fatalf("ordering facts = %d, want 2 (issues=%v)", len(result.orderingFacts), issueTypes(result.Issues))
	}

	group := issuesOfType(result.Issues, IssueGroupByOpOnItem)
	if len(group) != 1 {
		t.Fatalf("GROUPBY_OP_ON_ITEM count = %d, want 1 (issues=%v)", len(group), issueTypes(result.Issues))
	}
	if group[0].Severity != analysis.SeverityWarning || group[0].Clause != "GROUP_BY" || group[0].QueryBlockID != 1 {
		t.Fatalf("GROUPBY_OP_ON_ITEM identity = %+v, want Warning/GROUP_BY/qb=1", group[0])
	}
	if group[0].Table != "t" || !strings.Contains(group[0].ExprSQL, "DATE") {
		t.Fatalf("GROUPBY_OP_ON_ITEM table/expr = %s/%q, want t and DATE(...)", group[0].Table, group[0].ExprSQL)
	}
	if group[0].DetailRef == nil || group[0].DetailRef.ID != OptGroupByOpOnItemDetail.ID {
		t.Fatalf("GROUPBY_OP_ON_ITEM detail = %+v, want %s", group[0].DetailRef, OptGroupByOpOnItemDetail.ID)
	}

	order := issuesOfType(result.Issues, IssueOrderByOpOnItem)
	if len(order) != 1 {
		t.Fatalf("ORDERBY_OP_ON_ITEM count = %d, want 1 (issues=%v)", len(order), issueTypes(result.Issues))
	}
	if order[0].Severity != analysis.SeverityWarning || order[0].Clause != "ORDER_BY" || order[0].QueryBlockID != 1 {
		t.Fatalf("ORDERBY_OP_ON_ITEM identity = %+v, want Warning/ORDER_BY/qb=1", order[0])
	}

	var groupFact, orderFact *orderingFact
	for i := range result.orderingFacts {
		fact := result.orderingFacts[i]
		switch fact.Clause {
		case "GROUP_BY":
			groupFact = &result.orderingFacts[i]
		case "ORDER_BY":
			orderFact = &result.orderingFacts[i]
		}
	}
	if groupFact == nil || groupFact.Issue != group[0] || groupFact.Kind != orderingFactFunction || groupFact.Bound {
		t.Fatalf("GROUP BY fact = %+v, want unbound function fact pointing at the public issue", groupFact)
	}
	if orderFact == nil || orderFact.Issue != order[0] || orderFact.Kind != orderingFactArithmetic || orderFact.Bound {
		t.Fatalf("ORDER BY fact = %+v, want unbound arithmetic fact pointing at the public issue", orderFact)
	}
}

func TestGroupByOrderByDoesNotRegisterPlainColumnFacts(t *testing.T) {
	ctx := newGroupByOrderByTestContext(t, "SELECT a, SUM(c) FROM t GROUP BY a ORDER BY a", nil)
	result := (&GroupByOrderByRule{}).Analyze(ctx)
	if len(result.orderingFacts) != 0 {
		t.Fatalf("plain columns registered ordering facts: %+v", result.orderingFacts)
	}
	if hasIssue(result.Issues, IssueGroupByOpOnItem) || hasIssue(result.Issues, IssueOrderByOpOnItem) {
		t.Fatalf("plain columns produced op-on-item issues: %v", issueTypes(result.Issues))
	}
}

func TestGroupByOrderByOpOnItemCanBeDisabled(t *testing.T) {
	ctx := newGroupByOrderByTestContext(t, "SELECT DATE(a) FROM t GROUP BY DATE(a) ORDER BY a + 1", map[string]bool{
		"groupby_orderby.groupby_op_on_item": true,
		"groupby_orderby.orderby_op_on_item": true,
	})
	result := (&GroupByOrderByRule{}).Analyze(ctx)
	if len(result.orderingFacts) != 0 || hasIssue(result.Issues, IssueGroupByOpOnItem) || hasIssue(result.Issues, IssueOrderByOpOnItem) {
		t.Fatalf("disabled op-on-item still produced facts or issues: facts=%d issues=%v", len(result.orderingFacts), issueTypes(result.Issues))
	}
}

func TestGroupByOrderByIndependentIssuesAreNotOrderingFacts(t *testing.T) {
	ctx := newGroupByOrderByTestContext(t, "SELECT a, b, c, d FROM t GROUP BY 1, a, b, c, d", nil)
	result := (&GroupByOrderByRule{}).Analyze(ctx)
	if len(result.orderingFacts) != 0 {
		t.Fatalf("const/too-many/no-order issues were registered as ordering facts: %+v", result.orderingFacts)
	}
	if !hasIssue(result.Issues, IssueGroupByConstOrOrdinal) {
		t.Fatalf("expected %s to remain as a public issue", IssueGroupByConstOrOrdinal)
	}
	if !hasIssue(result.Issues, IssueGroupByTooManyItems) {
		t.Fatalf("expected %s to remain as a public issue", IssueGroupByTooManyItems)
	}
	if !hasIssue(result.Issues, IssueGroupByNoOrderBy) {
		t.Fatalf("expected %s to remain as a public issue", IssueGroupByNoOrderBy)
	}
}

func TestSortGroupRegistersBoundPlanAssessments(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT o.status, COUNT(*) FROM users u JOIN orders o ON u.id = o.user_id GROUP BY o.status ORDER BY o.status",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id"}, indexes: map[string][]string{"idx_users_id": {"id"}}},
			"orders": {columns: []string{"id", "user_id", "status"}, indexes: map[string][]string{"idx_user_id": {"user_id"}}},
		},
		map[string]explain.ExplainTableAccess{
			"users":  {AccessType: "ALL", RowsExaminedPerScan: 1000, UsingFilesort: true, UsingTemporaryTable: true},
			"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000, UsingFilesort: true},
		},
	)
	result := (&SortGroupRule{}).Analyze(ctx)
	if len(result.sortGroupAssessments) != 3 {
		t.Fatalf("sort_group assessments = %d, want 3 (issues=%v)", len(result.sortGroupAssessments), issueTypes(result.Issues))
	}
	byType := map[IssueType][]sortGroupAssessment{}
	for _, assessment := range result.sortGroupAssessments {
		if assessment.Issue == nil {
			t.Fatalf("assessment has no issue: %+v", assessment)
		}
		if !assessment.Bound {
			t.Fatalf("assessment was unbound: %+v", assessment)
		}
		if assessment.QueryBlockID != 1 || assessment.AccessType != "ALL" || assessment.RelationKey.Empty() || assessment.Alias == "" {
			t.Fatalf("assessment identity incomplete: %+v", assessment)
		}
		byType[assessment.Issue.Type] = append(byType[assessment.Issue.Type], assessment)
	}
	if len(byType[IssueFilesort]) != 2 || len(byType[IssueTempTable]) != 1 {
		t.Fatalf("assessment types = filesort %d temp %d, want 2/1", len(byType[IssueFilesort]), len(byType[IssueTempTable]))
	}
	for _, issue := range result.Issues {
		if issue.TableAlias == "" || issue.QueryBlockID != 1 || issue.relationKey.Empty() {
			t.Fatalf("sort_group issue missing plan-node identity: %+v", issue)
		}
	}
}

// TestGroupByOrderByStructuralIssuesAreNotOrderingFacts locks S-5: the
// structural GROUP BY / ORDER BY diagnostics are public issues only. They must
// not enter the ordering-fact set, otherwise the deferred stage-4 links would
// start attributing plan symptoms to them.
func TestGroupByOrderByStructuralIssuesAreNotOrderingFacts(t *testing.T) {
	cases := []struct {
		name     string
		sql      string
		wantType IssueType
	}{
		{"group by too many items", "SELECT a, b, c, d, e FROM t GROUP BY a, b, c, d, e", IssueGroupByTooManyItems},
		{"group by const or ordinal", "SELECT a FROM t GROUP BY a, 'x'", IssueGroupByConstOrOrdinal},
		{"group by different tables", "SELECT u.a FROM users u JOIN orders o ON u.id = o.user_id GROUP BY u.a, o.b", IssueGroupByDiffTable},
		{"order by too many items", "SELECT a, b, c, d, e FROM t ORDER BY a, b, c, d, e", IssueOrderByTooManyItems},
		{"order by const item", "SELECT a FROM t ORDER BY 'x', a", IssueOrderByConstItem},
		{"order by mixed asc desc", "SELECT a, b FROM t ORDER BY a ASC, b DESC", IssueOrderByMixedAscDesc},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := newGroupByOrderByTestContext(t, tc.sql, nil)
			result := (&GroupByOrderByRule{}).Analyze(ctx)
			if len(result.orderingFacts) != 0 {
				t.Fatalf("structural issue was registered as an ordering fact: %+v", result.orderingFacts)
			}
			if !hasIssue(result.Issues, tc.wantType) {
				t.Fatalf("expected %s to remain a public issue (issues=%v)", tc.wantType, issueTypes(result.Issues))
			}
		})
	}
}

// TestGroupByOrderBySemanticsAndStyleIssuesAreNotOrderingFacts locks S-15: the
// semantics and style findings of the rule (cross-relation grouping, item count,
// constant or ordinal items, a missing ORDER BY, a nondeterministic sort) are
// not causal evidence for a plan symptom. Only an operation or function on an
// item registers a fact, so the fact set stays empty for every shape here.
func TestGroupByOrderBySemanticsAndStyleIssuesAreNotOrderingFacts(t *testing.T) {
	cases := []struct {
		name string
		sql  string
	}{
		{"too many group items", "SELECT a, b, c, d, e FROM t GROUP BY a, b, c, d, e ORDER BY a, b, c, d, e"},
		{"constant group item", "SELECT a FROM t GROUP BY a, 'x'"},
		{"ordinal group item", "SELECT a FROM t GROUP BY 1, a"},
		{"cross relation grouping", "SELECT u.a FROM users u JOIN orders o ON u.id = o.user_id GROUP BY u.a, o.b"},
		{"missing order by", "SELECT a FROM t GROUP BY a"},
		{"nondeterministic sort", "SELECT RAND(), a FROM t GROUP BY a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := newGroupByOrderByTestContext(t, tc.sql, nil)
			result := (&GroupByOrderByRule{}).Analyze(ctx)
			if len(result.orderingFacts) != 0 {
				t.Fatalf("semantics/style issue was registered as an ordering fact: %+v", result.orderingFacts)
			}
			if len(result.Issues) == 0 {
				t.Fatalf("expected the shape to stay visible as public issues: %v", tc.sql)
			}
		})
	}
}

func TestStageFourOrderingFactsDoNotRewritePlanSymptoms(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT DATE(o.status), COUNT(*) FROM users u JOIN orders o ON u.id = o.user_id WHERE u.age = 1 GROUP BY DATE(o.status) ORDER BY YEAR(o.status)",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id", "age"}, indexes: map[string][]string{"idx_users_id": {"id"}}},
			"orders": {columns: []string{"id", "user_id", "status"}, indexes: map[string][]string{"idx_user_id": {"user_id"}}},
		},
		map[string]explain.ExplainTableAccess{
			"users":  {AccessType: "ALL", RowsExaminedPerScan: 1000, UsingFilesort: true, UsingTemporaryTable: true},
			"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000, UsingFilesort: true},
		},
	)
	blockUnindexedFixtureColumns(ctx)

	results := []*RuleResult{
		(&GroupByOrderByRule{}).Analyze(ctx),
		(&SortGroupRule{}).Analyze(ctx),
		(&WhereAuditRule{}).Analyze(ctx),
		(&TableIndexRule{}).Analyze(ctx),
		{Rule: "sql_style", Issues: []*Issue{{ID: "style", Rule: "sql_style", Type: IssueType("SELECT_STAR"), Severity: analysis.SeverityNotice, Table: "users"}}},
		{Rule: "dml", Issues: []*Issue{{ID: "dml", Rule: "dml", Type: IssueType("UPDATE_NO_WHERE"), Severity: analysis.SeverityWarning, Table: "users"}}},
		{Rule: "cte", Issues: []*Issue{{ID: "cte", Rule: "cte", Type: IssueCTERecursiveNoLimit, Severity: analysis.SeverityNotice, Table: "users"}}},
	}
	if len(collectOrderingFacts(results)) == 0 {
		t.Fatalf("GROUP BY / ORDER BY function facts were not registered: %+v", results[0].Issues)
	}
	if len(collectSortGroupAssessments(results)) == 0 {
		t.Fatalf("sort_group assessments were not registered")
	}
	if len(collectOrderingFacts([]*RuleResult{results[4], results[5], results[6]})) != 0 {
		t.Fatalf("sql_style/dml/cte entered ordering-fact collection")
	}

	before := flattenRuleResults(results)
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	if stageFourSignature(before) != stageFourSignature(after) {
		t.Fatalf("stage 4 public issues changed:\nbefore=%s\nafter=%s", stageFourSignature(before), stageFourSignature(after))
	}
	if len(issuesOfType(after, IssueGroupByOpOnItem)) != 1 {
		t.Fatalf("GROUPBY_OP_ON_ITEM count = %d, want 1 (issues=%v)", len(issuesOfType(after, IssueGroupByOpOnItem)), issueTypes(after))
	}
	if len(issuesOfType(after, IssueOrderByOpOnItem)) != 1 {
		t.Fatalf("ORDERBY_OP_ON_ITEM count = %d, want 1 (issues=%v)", len(issuesOfType(after, IssueOrderByOpOnItem)), issueTypes(after))
	}
	if len(issuesOfType(after, IssueFilesort)) != 2 {
		t.Fatalf("FILESORT count = %d, want 2 (issues=%v)", len(issuesOfType(after, IssueFilesort)), issueTypes(after))
	}
	if len(issuesOfType(after, IssueTempTable)) != 1 {
		t.Fatalf("TEMP_TABLE count = %d, want 1 (issues=%v)", len(issuesOfType(after, IssueTempTable)), issueTypes(after))
	}
	if len(issuesOfType(after, IssueMissingIndexBlocked)) == 0 {
		t.Fatalf("independent WHERE missing-index diagnosis was suppressed: %v", issueTypes(after))
	}
	for _, wantID := range []string{"style", "dml", "cte"} {
		found := false
		for _, issue := range after {
			if issue != nil && issue.ID == wantID {
				found = true
				if issue.DetailRef != nil && (issue.Type == IssueFilesort || issue.Type == IssueTempTable) {
					t.Fatalf("excluded rule %s was rewritten into a plan symptom: %+v", wantID, issue)
				}
			}
		}
		if !found {
			t.Fatalf("excluded rule %s was dropped from the coordinated set", wantID)
		}
	}

	group := issuesOfType(after, IssueGroupByOpOnItem)[0]
	if group.Severity != analysis.SeverityWarning || group.Rule != "groupby_orderby" || group.DetailRef == nil || group.DetailRef.ID != OptGroupByOpOnItemDetail.ID {
		t.Fatalf("GROUPBY_OP_ON_ITEM was rewritten: %+v", group)
	}
	if group.AccessType != "" || group.Rows != 0 {
		t.Fatalf("GROUPBY_OP_ON_ITEM absorbed plan evidence: access=%s rows=%d", group.AccessType, group.Rows)
	}
	for _, issue := range after {
		if issue.Type == IssueFilesort && issue.DetailRef != nil && issue.DetailRef.ID == OptGroupByOpOnItemDetail.ID {
			t.Fatalf("FILESORT was rewritten into an expression root cause: %+v", issue)
		}
		if issue.Type == IssueTempTable && issue.DetailRef != nil && issue.DetailRef.ID != OptTempTableDetail.ID {
			t.Fatalf("TEMP_TABLE was rewritten into an expression root cause: %+v", issue)
		}
	}

	links := evaluateSortGroupLinks(collectOrderingFacts(results), collectSortGroupAssessments(results))
	if len(links) == 0 {
		t.Fatal("coordinator did not record sort/group evidence")
	}
	for _, link := range links {
		if link.State != sortEvidenceUnknown && link.State != sortEvidenceDeferred {
			t.Fatalf("unexpected sort/group evidence state %q", link.State)
		}
	}
}

func TestStageFourBoundOrderingFactIsDeferredWithoutSuppression(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT DATE(o.status) FROM users u JOIN orders o ON u.id = o.user_id GROUP BY DATE(o.status) ORDER BY DATE(o.status)",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id"}, indexes: map[string][]string{"idx_users_id": {"id"}}},
			"orders": {columns: []string{"id", "user_id", "status"}, indexes: map[string][]string{"idx_user_id": {"user_id"}}},
		},
		map[string]explain.ExplainTableAccess{
			"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000, UsingFilesort: true},
		},
	)
	results := []*RuleResult{(&GroupByOrderByRule{}).Analyze(ctx), (&SortGroupRule{}).Analyze(ctx)}
	facts := collectOrderingFacts(results)
	assessments := collectSortGroupAssessments(results)
	if len(facts) == 0 || len(assessments) == 0 {
		t.Fatalf("expected bound ordering facts and sort assessments, got facts=%d assessments=%d", len(facts), len(assessments))
	}
	var deferred int
	for _, link := range evaluateSortGroupLinks(facts, assessments) {
		if !link.Fact.Bound {
			continue
		}
		if link.State != sortEvidenceDeferred || link.Assessment == nil {
			t.Fatalf("bound same-node fact was not deferred: %+v", link)
		}
		if link.Assessment.Issue == nil || (link.Assessment.Issue.Type != IssueFilesort && link.Assessment.Issue.Type != IssueTempTable) {
			t.Fatalf("deferred link did not point at a sort_group symptom: %+v", link.Assessment)
		}
		deferred++
	}
	if deferred == 0 {
		t.Fatalf("no bound ordering fact was matched as deferred; facts=%+v assessments=%+v", facts, assessments)
	}
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	if len(issuesOfType(after, IssueFilesort)) == 0 {
		t.Fatalf("deferred attribution suppressed FILESORT: %v", issueTypes(after))
	}
	if len(issuesOfType(after, IssueGroupByOpOnItem))+len(issuesOfType(after, IssueOrderByOpOnItem)) == 0 {
		t.Fatalf("deferred attribution dropped the expression facts: %v", issueTypes(after))
	}
}

func TestStageFourUnboundOrderingFactRecordsUnknownEvidence(t *testing.T) {
	ctx := newGroupByOrderByTestContext(t, "SELECT DATE(a) FROM t GROUP BY DATE(a) ORDER BY DATE(a)", nil)
	groupResult := (&GroupByOrderByRule{}).Analyze(ctx)
	links := evaluateSortGroupLinks(groupResult.orderingFacts, nil)
	if len(links) != 2 {
		t.Fatalf("unbound links = %d, want 2", len(links))
	}
	for _, link := range links {
		if link.State != sortEvidenceUnknown || link.Assessment != nil {
			t.Fatalf("unbound fact was treated as a causal match: %+v", link)
		}
		if link.Fact.Bound {
			t.Fatalf("AST-only fact was marked bound: %+v", link.Fact)
		}
	}
	after := (&diagnosticCoordinator{}).Process(ctx, []*RuleResult{groupResult})
	if diagnosticSignature(flattenRuleResults([]*RuleResult{groupResult})) != diagnosticSignature(after) {
		t.Fatalf("unbound ordering facts changed public issues: %v", issueTypes(after))
	}
}

func TestStageFourSameNodeFilesortMergeStillApplies(t *testing.T) {
	first := boundScanIssue(IssueFilesort, "users", "u", 1, "ALL", "idx_kept", 100, 20, "Using filesort")
	first.Rule = "sort_group"
	first.Suggestions = []*Suggestion{{ID: "s-first", Message: "keep filesort evidence"}}
	second := boundScanIssue(IssueFilesort, "users", "u", 1, "ALL", "", 300, 40, "Using filesort; extra")
	second.Rule = "sort_group"
	second.Suggestions = []*Suggestion{{ID: "s-second", Message: "also keep filesort evidence"}}
	expr := &Issue{
		ID: "expr", Rule: "groupby_orderby", Type: IssueOrderByOpOnItem, Severity: analysis.SeverityWarning,
		Table: "users", TableAlias: "u", QueryBlockID: 1, Clause: "ORDER_BY", ExprSQL: "DATE(create_time)",
		DetailRef: NewMessageRef(OptOrderByOpOnItemDetail, nil),
	}
	got := (&diagnosticCoordinator{}).Process(nil, []*RuleResult{
		{Rule: "sort_group", Issues: []*Issue{first, second}},
		{Rule: "groupby_orderby", Issues: []*Issue{expr}, orderingFacts: []orderingFact{{
			Issue: expr, QueryBlockID: 1, Alias: "u", Table: "users", Expression: "DATE(create_time)",
			Clause: "ORDER_BY", Kind: orderingFactFunction, Bound: true,
		}}},
	})
	filesorts := issuesOfType(got, IssueFilesort)
	if len(filesorts) != 1 {
		t.Fatalf("same-node FILESORT count = %d, want 1 after synonym merge (issues=%v)", len(filesorts), issueTypes(got))
	}
	if filesorts[0].Rows != 300 || !strings.Contains(filesorts[0].Extra, "Using filesort") {
		t.Fatalf("merged FILESORT lost evidence: %+v", filesorts[0])
	}
	if len(issuesOfType(got, IssueOrderByOpOnItem)) != 1 {
		t.Fatalf("ORDERBY_OP_ON_ITEM was merged into FILESORT: %v", issueTypes(got))
	}
	if filesorts[0].DetailRef != nil && filesorts[0].DetailRef.ID == OptOrderByOpOnItemDetail.ID {
		t.Fatalf("FILESORT was rewritten as the expression root cause: %+v", filesorts[0])
	}
}

func TestStageFourRuleSetIsolationDoesNotInventIssues(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT DATE(o.status) FROM users u JOIN orders o ON u.id = o.user_id GROUP BY DATE(o.status) ORDER BY DATE(o.status)",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id"}, indexes: map[string][]string{"idx_users_id": {"id"}}},
			"orders": {columns: []string{"id", "user_id", "status"}, indexes: map[string][]string{"idx_user_id": {"user_id"}}},
		},
		map[string]explain.ExplainTableAccess{
			"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000, UsingFilesort: true},
		},
	)
	onlyGroup := (&diagnosticCoordinator{}).Process(ctx, []*RuleResult{(&GroupByOrderByRule{}).Analyze(ctx)})
	if len(issuesOfType(onlyGroup, IssueFilesort)) != 0 || len(issuesOfType(onlyGroup, IssueTempTable)) != 0 {
		t.Fatalf("groupby_orderby invented sort_group symptoms: %v", issueTypes(onlyGroup))
	}
	onlySort := (&diagnosticCoordinator{}).Process(ctx, []*RuleResult{(&SortGroupRule{}).Analyze(ctx)})
	if len(issuesOfType(onlySort, IssueGroupByOpOnItem)) != 0 || len(issuesOfType(onlySort, IssueOrderByOpOnItem)) != 0 {
		t.Fatalf("sort_group invented groupby_orderby facts: %v", issueTypes(onlySort))
	}
}

func TestStageFourSubqueryFactsDoNotExplainOuterScans(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE other = 3",
		[]string{"id", "other", "create_time"}, nil, "ALL")
	ctx.DBCtx = &db.DBContext{}
	ctx.DBCtx.Version.Major = 8
	ctx.ExplainJSON.QueryBlock = &explain.ExplainQueryBlock{
		SelectID: 1,
		AttachedSubqueries: []*explain.ExplainAttachedSubquery{{
			Dependent: true,
			Cacheable: true,
			Explain: &explain.ExplainQueryBlock{
				SelectID: 2,
				CostInfo: &explain.ExplainCostInfo{QueryCost: 2500},
				Table:    &explain.ExplainTableAccess{TableName: "orders"},
			},
		}},
	}
	for _, table := range ctx.AllPhyTables {
		table.QueryBlockID = 1
	}
	subResult := (&SubqueryRule{}).Analyze(ctx)
	if len(subResult.subqueryFacts) != 2 {
		t.Fatalf("subquery facts = %d, want dependent + materialize (issues=%v facts=%d)", len(subResult.subqueryFacts), issueTypes(subResult.Issues), len(subResult.subqueryFacts))
	}
	kinds := map[subqueryFactKind]int{}
	for _, fact := range subResult.subqueryFacts {
		if !fact.Bound || fact.QueryBlockID != 2 || fact.Issue == nil {
			t.Fatalf("subquery fact identity = %+v, want bound qb=2", fact)
		}
		kinds[fact.Kind]++
	}
	if kinds[subqueryFactDependent] != 1 || kinds[subqueryFactMaterialize] != 1 {
		t.Fatalf("subquery fact kinds = %+v, want one dependent and one materialize", kinds)
	}

	blockUnindexedFixtureColumns(ctx)

	results := []*RuleResult{subResult, (&TableIndexRule{}).Analyze(ctx), (&WhereAuditRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	if len(issuesOfType(after, IssueDependentSubquery)) != 1 {
		t.Fatalf("DEPENDENT_SUBQUERY count = %d, want 1 (issues=%v)", len(issuesOfType(after, IssueDependentSubquery)), issueTypes(after))
	}
	if len(issuesOfType(after, IssueExpensiveMaterialize)) != 1 {
		t.Fatalf("EXPENSIVE_MATERIALIZE count = %d, want 1 (issues=%v)", len(issuesOfType(after, IssueExpensiveMaterialize)), issueTypes(after))
	}
	if len(issuesOfType(after, IssueMissingIndexBlocked)) == 0 {
		t.Fatalf("subquery facts suppressed the outer missing-index diagnosis: %v", issueTypes(after))
	}
	if len(issuesOfType(after, IssueWhereCheckHasIndex)) != 0 {
		t.Fatalf("explained static check remained after subquery registration: %v", issueTypes(after))
	}
	if len(after) != len(before)-1 {
		t.Fatalf("issue count = %d, want %d (before=%v after=%v)", len(after), len(before)-1, issueTypes(before), issueTypes(after))
	}

	links := evaluateSubqueryLinks(collectSubqueryFacts(results), after)
	if len(links) != 2 {
		t.Fatalf("subquery links = %d, want 2", len(links))
	}
	for _, link := range links {
		if link.ExplainsOuter {
			t.Fatalf("subquery fact explained an outer scan: %+v", link)
		}
		if link.State != sortEvidenceDeferred {
			t.Fatalf("bound subquery fact state = %s, want deferred", link.State)
		}
	}
}

func TestStageFourSubqueryUnboundFactRecordsUnknownEvidence(t *testing.T) {
	issue := &Issue{
		ID: "dep", Rule: "subquery", Type: IssueDependentSubquery, Severity: analysis.SeverityWarning,
		Category: IssueCategorySubquery, Clause: "SUBQUERY",
	}
	fact := newSubqueryFact(issue, subqueryFactDependent, 0, 0, "query_block.attached_subqueries")
	if fact.Bound {
		t.Fatalf("zero query-block subquery fact was marked bound")
	}
	links := evaluateSubqueryLinks([]subqueryFact{fact}, []*Issue{issue, boundScanIssue(IssueFullTableScan, "users", "u", 1, "ALL", "", 100, 100, "")})
	if len(links) != 1 || links[0].State != sortEvidenceUnknown || links[0].ExplainsOuter {
		t.Fatalf("unbound subquery link = %+v, want unknown and not explaining outer", links)
	}
}

func TestStageFourLanguageOverrideKeepsRefs(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT DATE(o.status) FROM users u JOIN orders o ON u.id = o.user_id GROUP BY DATE(o.status) ORDER BY DATE(o.status)",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id"}, indexes: map[string][]string{"idx_users_id": {"id"}}},
			"orders": {columns: []string{"id", "user_id", "status"}, indexes: map[string][]string{"idx_user_id": {"user_id"}}},
		},
		map[string]explain.ExplainTableAccess{
			"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000, UsingFilesort: true},
		},
	)
	ctx.Language = "en"
	results := []*RuleResult{(&GroupByOrderByRule{}).Analyze(ctx), (&SortGroupRule{}).Analyze(ctx)}
	issues := (&diagnosticCoordinator{}).Process(ctx, results)
	group := issuesOfType(issues, IssueGroupByOpOnItem)
	sorts := issuesOfType(issues, IssueFilesort)
	if len(group) != 1 || group[0].MessageRef == nil || group[0].DetailRef == nil {
		t.Fatalf("GROUPBY_OP_ON_ITEM refs missing: %+v", group)
	}
	if len(sorts) == 0 || sorts[0].MessageRef == nil || sorts[0].DetailRef == nil {
		t.Fatalf("FILESORT refs missing: %+v", sorts)
	}
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatal(err)
	}
	result := &OptimizeResult{Issues: issues}
	RenderResult(result, catalog, "zh")
	if !strings.Contains(group[0].Detail, "函数") || group[0].Detail == group[0].DetailRef.Default {
		t.Fatalf("Chinese render did not translate GROUPBY_OP_ON_ITEM: %q", group[0].Detail)
	}
	if group[0].MessageRef.ID != OptGroupByOpOnItemMessage.ID || group[0].DetailRef.ID != OptGroupByOpOnItemDetail.ID {
		t.Fatalf("Chinese render dropped GROUPBY_OP_ON_ITEM refs: %+v %+v", group[0].MessageRef, group[0].DetailRef)
	}
	RenderResult(result, catalog, "fr")
	if group[0].DetailRef.ID != OptGroupByOpOnItemDetail.ID || sorts[0].DetailRef.ID != OptFilesortDetail.ID {
		t.Fatalf("request override lost stage 4 refs: group=%+v sort=%+v", group[0].DetailRef, sorts[0].DetailRef)
	}
}

func stageFourSignature(issues []*Issue) string {
	parts := make([]string, 0, len(issues))
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		switch issue.Type {
		case IssueGroupByOpOnItem, IssueOrderByOpOnItem, IssueFilesort, IssueTempTable,
			IssueDependentSubquery, IssueExpensiveMaterialize,
			IssueGroupByNoOrderBy, IssueGroupByTooManyItems, IssueGroupByConstOrOrdinal, IssueGroupByDiffTable,
			IssueOrderByTooManyItems, IssueOrderByConstItem, IssueOrderByNotColumn:
			parts = append(parts, string(issue.Type)+"/"+issue.Severity.String()+"/"+issue.Rule+"/"+issue.Table+"/"+issue.ExprSQL)
		}
	}
	return strings.Join(parts, ",")
}
