package optimizer

import (
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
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
// Implementation note: the built-in WHERE audit rule reads a RuleConfig only
// when the rule instance carries one, so a SeverityOverrides entry alone does
// not raise WHERE_OP_ON_COLUMN. The case therefore sets the severity on the
// issue the rule produced, which is exactly the state the guard inspects.
func TestDiagnosticCoordinatorRespectsSeverityOverrideOnFact(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE DATE(a) = '2023-01-01'",
		[]string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	fact := requireIssue(t, before, IssueWhereOpOnColumn, "users", "users", 1, "DATE(a)")
	requireSeverity(t, fact, SeverityNotice)
	// The user raised the A-class fact above the coordination ceiling.
	fact.Severity = SeverityError

	after := (&diagnosticCoordinator{}).Process(ctx, results)
	kept := requireIssue(t, after, IssueWhereOpOnColumn, "users", "users", 1, "DATE(a)")
	requireSeverity(t, kept, SeverityError)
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
func TestDiagnosticCoordinatorKeepsUserSeverityOnSuppressedSymptom(t *testing.T) {
	rc := &RuleConfig{SeverityOverrides: map[IssueType]Severity{IssueFullTableScan: SeverityInfo}}
	ctx := coordinationContextWithConfig(t, rc,
		"SELECT * FROM users WHERE !a = 1",
		[]string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
	results := analyzeWithConfig(t, rc, ctx, "where_audit", "table_index")
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	fact := requireIssue(t, after, IssueWhereIndexInvalidNot, "users", "users", 1, "NOT a = 1")
	requireSeverity(t, fact, SeverityWarning)
	requireDetailRef(t, fact, OptWhereBlockedExistingIndexDetail.ID, map[string]string{"Index": "idx_a"})

	// Second shape: a missing-index scan is the overridden issue, and the
	// coordinator leaves its user severity untouched when it suppresses the
	// duplicate static check instead.
	scanCtx := coordinationContextWithConfig(t, rc,
		"SELECT * FROM users WHERE a > 1",
		[]string{"a"}, map[string][]string{}, "ALL")
	scanResults := analyzeWithConfig(t, rc, scanCtx, "where_audit", "table_index")
	scan := requireIssue(t, flattenRuleResults(scanResults), IssueFullTableScan, "users", "", 0, "")
	requireSeverity(t, scan, SeverityInfo)
	scanAfter := (&diagnosticCoordinator{}).Process(scanCtx, scanResults)
	keptScan := requireIssue(t, scanAfter, IssueFullTableScan, "users", "", 0, "")
	if keptScan.Severity != SeverityInfo {
		t.Fatalf("user severity on the surviving scan = %s, want %s", keptScan.Severity, SeverityInfo)
	}
}

// C-11 also covers the other direction: a user override that lowers the fact to
// Notice still lets the coordinator raise it to Warning, because Warning is the
// documented ceiling of a proven blocked index and the guard only refuses issues
// above that ceiling.
func TestDiagnosticCoordinatorUpgradesFactBelowWarningCeiling(t *testing.T) {
	rc := &RuleConfig{SeverityOverrides: map[IssueType]Severity{IssueWhereOpOnColumn: SeverityInfo}}
	ctx := coordinationContextWithConfig(t, rc,
		"SELECT * FROM users WHERE DATE(a) = '2023-01-01'",
		[]string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
	results := analyzeWithConfig(t, rc, ctx, "where_audit", "table_index")
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	fact := requireIssue(t, after, IssueWhereOpOnColumn, "users", "users", 1, "DATE(a)")
	requireSeverity(t, fact, SeverityWarning)
	requireDetailRef(t, fact, OptWhereBlockedExistingIndexDetail.ID, map[string]string{"Index": "idx_a"})
}

// coordinationContextWithConfig mirrors coordinationContext but injects a
// RuleConfig into the built-in rules through DefaultRegistryWithConfig, so the
// rules under test apply the same severity and priority overrides they would in
// production.
func coordinationContextWithConfig(t *testing.T, rc *RuleConfig, sql string, columns []string, indexes map[string][]string, access string) *AnalyzeContext {
	t.Helper()
	ctx := coordinationContext(t, sql, columns, indexes, access)
	registry := DefaultRegistryWithConfig(rc)
	ctx.EnabledRules = map[string]bool{}
	for _, rule := range registry.Rules() {
		ctx.EnabledRules[rule.Name()] = true
	}
	return ctx
}

// analyzeWithConfig runs the named rules from a configured registry. It exists so
// the override cases exercise the same rule instances the optimizer would use.
func analyzeWithConfig(t *testing.T, rc *RuleConfig, ctx *AnalyzeContext, names ...string) []*RuleResult {
	t.Helper()
	want := map[string]bool{}
	for _, name := range names {
		want[name] = true
	}
	var results []*RuleResult
	for _, rule := range DefaultRegistryWithConfig(rc).Rules() {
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
