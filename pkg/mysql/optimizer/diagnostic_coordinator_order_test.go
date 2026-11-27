package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
)

// Group C-5 and C-11: cross-cutting contract. C-5 pins the dynamic execution
// order (flatten, coordinate, identity fill, dedup, what-if) and C-11 pins the
// user's severity override as the outer boundary of every coordination upgrade.

// C-5 execution order: the coordinator runs on the flattened rule results, before
// relation identity is filled, so a plan symptom that carries only the physical
// table name is still coordinated, and the issue the caller receives afterwards
// has its relation key filled. This is the observable half of the fixed pipeline.
func TestDiagnosticCoordinatorRunsBeforeRelationIdentityFill(t *testing.T) {
	// The scan symptom and the duplicate static check must both exist before
	// coordination for the ordering claim to be observable, so this case uses the
	// EXPLAIN-backed fixture: table_index only reports a full scan once the
	// predicate is not served by any existing index, and the coordinator only
	// removes the duplicate static check when the request actually carries a plan.
	ctx := joinCoordinationContext(t, "SELECT * FROM users u WHERE u.a > 1",
		map[string]joinCoordTable{
			"users": {columns: []string{"id", "a"}, indexes: map[string][]string{}},
		},
		map[string]explain.ExplainTableAccess{
			"users": {AccessType: "ALL", RowsExaminedPerScan: 5000, Filtered: 100},
		},
	)
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}

	// The scan symptom produced by table_index carries only the physical table
	// name: no alias and no query block yet. Only step 5 fills those.
	var scan *Issue
	for _, issue := range flattenRuleResults(results) {
		if issue != nil && issue.Type == IssueFullTableScan {
			scan = issue
		}
	}
	if scan == nil {
		t.Fatalf("no full scan symptom to coordinate: %v", issueTypes(flattenRuleResults(results)))
	}
	if scan.TableAlias != "" || scan.QueryBlockID != 0 {
		t.Fatalf("scan symptom already carried a filled identity: alias=%q qb=%d", scan.TableAlias, scan.QueryBlockID)
	}
	if len(issuesOfType(flattenRuleResults(results), IssueWhereCheckHasIndex)) != 1 {
		t.Fatalf("expected the duplicate static check before coordination: %v", issueTypes(flattenRuleResults(results)))
	}

	coordinated := (&diagnosticCoordinator{}).Process(ctx, results)
	// The coordinator matched the static check against the dynamic scan on the
	// relation key the rules attached, not on an alias that is still empty.
	if len(issuesOfType(coordinated, IssueWhereCheckHasIndex)) != 0 {
		t.Fatalf("coordinator ran after identity fill and missed the duplicate static check: %v", issueTypes(coordinated))
	}
	// Step 5 fills the identity the coordinator already relied on: the scan the
	// coordinator matched on carries the physical table name but no relation key
	// or query block yet, which is exactly the gap the coordinator must not
	// depend on.
	populateIssueLocations(ctx.SQL, coordinated)
	populateIssueRelations(ctx, coordinated)
	if scan.relationKey.Empty() {
		t.Fatalf("table_index did not bind the scan to a relation key: %+v", scan)
	}
	if scan.Database == "" {
		t.Fatalf("relation identity fill left the database empty: %+v", scan)
	}
}

// C-11 upper boundary: the upgrade guard refuses any issue already above the
// Warning ceiling, so a fact the user escalated to Error must keep Error and
// must not gain a blocked-index DetailRef. The design states the guard in terms
// of the issue's current severity, and this case pins it without depending on
// which rule applied the severity.
//
// Implementation note: DiagnosticPolicy severity overrides are deliberately
// applied after coordination. The case therefore sets the severity directly on
// the issue the rule produced, which is exactly the state the guard inspects.
func TestDiagnosticCoordinatorRespectsSeverityOverrideOnFact(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE DATE(a) = '2023-01-01'",
		[]string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	fact := requireIssue(t, before, IssueWhereOpOnColumn, "users", "users", 1, "DATE(a)")
	requireSeverity(t, fact, analysis.SeverityNotice)
	// The user raised the A-class fact above the coordination ceiling.
	fact.Severity = analysis.SeverityError

	after := (&diagnosticCoordinator{}).Process(ctx, results)
	kept := requireIssue(t, after, IssueWhereOpOnColumn, "users", "users", 1, "DATE(a)")
	requireSeverity(t, kept, analysis.SeverityError)
	if kept.DetailRef != nil && kept.DetailRef.ID == OptWhereBlockedExistingIndexDetail.ID {
		t.Fatalf("an issue above the Warning ceiling was still upgraded: %+v", kept.DetailRef)
	}
	requireIssueSetUnchanged(t, before, after)
}

// C-11 also covers the other direction: a user override that lowers the plan
// symptom to Notice still lets the coordinator raise the condition fact to
// Warning, because Warning is the documented ceiling of a proven blocked index
// and the upgrade guard only refuses issues above that ceiling. The overridden
// symptom keeps the user's severity, and the suppressed duplicate disappears
// regardless of that severity.
func TestDiagnosticSeverityOverrideRunsAfterCoordination(t *testing.T) {
	ctx := coordinationContext(t,
		"SELECT * FROM users WHERE !a = 1",
		[]string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
	results := analyzeNamedRules(t, ctx, "where_audit", "table_index")
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	fact := requireIssue(t, after, IssueWhereIndexInvalidNot, "users", "users", 1, "NOT a = 1")
	requireSeverity(t, fact, analysis.SeverityWarning)
	requireDetailRef(t, fact, OptWhereBlockedExistingIndexDetail.ID, map[string]string{"Index": "idx_a"})

	// Second shape: a missing-index scan is the overridden issue, and the
	// coordinator leaves its user severity untouched when it suppresses the
	// duplicate static check instead.
	scanCtx := coordinationContext(t,
		"SELECT * FROM users WHERE a > 1",
		[]string{"a"}, map[string][]string{}, "ALL")
	scanResults := analyzeNamedRules(t, scanCtx, "where_audit", "table_index")
	scan := requireIssue(t, flattenRuleResults(scanResults), IssueFullTableScan, "users", "", 0, "")
	if scan.Severity == analysis.SeverityInfo {
		t.Fatalf("rule applied final severity override before coordination: %+v", scan)
	}
	scanAfter := (&diagnosticCoordinator{}).Process(scanCtx, scanResults)
	keptScan := requireIssue(t, scanAfter, IssueFullTableScan, "users", "", 0, "")
	applyDiagnosticSeverityPolicy(scanAfter, analysis.SeverityPolicy{Overrides: map[string]analysis.Severity{string(IssueFullTableScan): analysis.SeverityInfo}})
	if keptScan.Severity != analysis.SeverityInfo {
		t.Fatalf("final severity on the surviving scan = %s, want %s", keptScan.Severity, analysis.SeverityInfo)
	}
}

// C-11 also covers the other direction: a user override that lowers the fact to
// Notice still lets the coordinator raise it to Warning, because Warning is the
// documented ceiling of a proven blocked index and the guard only refuses issues
// above that ceiling.
func TestDiagnosticSeverityOverrideWinsAfterCoordinatorUpgrade(t *testing.T) {
	ctx := coordinationContext(t,
		"SELECT * FROM users WHERE DATE(a) = '2023-01-01'",
		[]string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
	results := analyzeNamedRules(t, ctx, "where_audit", "table_index")
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	fact := requireIssue(t, after, IssueWhereOpOnColumn, "users", "users", 1, "DATE(a)")
	requireSeverity(t, fact, analysis.SeverityWarning)
	requireDetailRef(t, fact, OptWhereBlockedExistingIndexDetail.ID, map[string]string{"Index": "idx_a"})
	applyDiagnosticSeverityPolicy(after, analysis.SeverityPolicy{Overrides: map[string]analysis.Severity{string(IssueWhereOpOnColumn): analysis.SeverityInfo}})
	requireSeverity(t, fact, analysis.SeverityInfo)
}

func TestPriorityAndSeverityOverridesRunAfterDeduplication(t *testing.T) {
	first := &Issue{
		Rule: "sql_style", Type: IssueSelectStar, Severity: analysis.SeverityNotice,
		Suggestions: []*Suggestion{{Priority: 1}},
	}
	duplicate := &Issue{
		Rule: "sql_style", Type: IssueSelectStar, Severity: analysis.SeverityWarning,
		Suggestions: []*Suggestion{{Priority: 2}},
	}
	issues := deduplicateIssues([]*Issue{first, duplicate})
	applyRulePriorityOverrides(issues, map[IssueType]int{IssueSelectStar: 9})
	applyDiagnosticSeverityPolicy(issues, analysis.SeverityPolicy{Overrides: map[string]analysis.Severity{
		string(IssueSelectStar): analysis.SeverityCritical,
	}})
	if len(issues) != 1 || len(issues[0].Suggestions) != 1 || issues[0].Suggestions[0].Priority != 9 || issues[0].Severity != analysis.SeverityCritical {
		t.Fatalf("post-dedup overrides = %#v", issues)
	}
}

func analyzeNamedRules(t *testing.T, ctx *AnalyzeContext, names ...string) []*RuleResult {
	t.Helper()
	want := map[string]bool{}
	for _, name := range names {
		want[name] = true
	}
	var results []*RuleResult
	for _, rule := range DefaultRegistry().Rules() {
		if !want[rule.Name()] {
			continue
		}
		results = append(results, rule.Analyze(ctx))
	}
	if len(results) != len(names) {
		t.Fatalf("analyzed %d rules, want %d", len(results), len(names))
	}
	return results
}
