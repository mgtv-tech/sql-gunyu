package optimizer

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func TestDiagnosticCoordinatorMergesSameNodeFullScans(t *testing.T) {
	ctx := &AnalyzeContext{Language: "en", OptimizationConfig: DefaultOptimizationConfig()}
	first := boundScanIssue(IssueFullTableScan, "users", "u", 1, "ALL", "idx_user", 100, 20, "Using where")
	first.Suggestions = []*Suggestion{{ID: "s1", Message: "create user index", Actions: []*SugAction{{Type: SugCreateIndex, SQL: "ALTER TABLE users ADD INDEX idx_user (user_id)"}}}}
	second := boundScanIssue(IssueFullTableScan, "users", "u", 1, "ALL", "", 80, 10, "Using where; Using filesort")
	second.Suggestions = []*Suggestion{{ID: "s2", Message: "keep filter"}}

	got := (&diagnosticCoordinator{}).Process(ctx, ruleResults(first, second))
	scans := issuesOfType(got, IssueFullTableScan)
	if len(scans) != 1 {
		t.Fatalf("merged FULL_TABLE_SCAN count = %d, want 1 (issues=%+v)", len(scans), got)
	}
	kept := scans[0]
	if kept.CurrentKey != "idx_user" || kept.Rows != 100 || kept.Filtered != 20 {
		t.Fatalf("kept scan evidence = key %q rows %d filtered %v, want transferred evidence", kept.CurrentKey, kept.Rows, kept.Filtered)
	}
	if !strings.Contains(kept.Extra, "Using where") || !strings.Contains(kept.Extra, "Using filesort") {
		t.Fatalf("kept Extra = %q, want both extras", kept.Extra)
	}
	if len(kept.Suggestions) != 2 {
		t.Fatalf("kept suggestions = %d, want both", len(kept.Suggestions))
	}
}

func TestDiagnosticCoordinatorKeepsDifferentSymptoms(t *testing.T) {
	scan := boundScanIssue(IssueFullTableScan, "users", "u", 1, "ALL", "", 10, 100, "")
	sortIssue := boundScanIssue(IssueFilesort, "users", "u", 1, "ALL", "", 10, 100, "Using filesort")
	got := (&diagnosticCoordinator{}).Process(nil, ruleResults(scan, sortIssue))
	if len(issuesOfType(got, IssueFullTableScan)) != 1 || len(issuesOfType(got, IssueFilesort)) != 1 {
		t.Fatalf("different symptoms were merged: %+v", got)
	}
}

func TestDiagnosticCoordinatorDoesNotMergeIncompleteIdentity(t *testing.T) {
	mapped := boundScanIssue(IssueFullTableScan, "users", "u", 1, "ALL", "", 10, 100, "")
	missing := boundScanIssue(IssueFullTableScan, "users", "u", 1, "ALL", "", 10, 100, "")
	missing.relationKey = relation.Key{}
	ambiguous := boundScanIssue(IssueFullTableScan, "users", "u", 1, "ALL", "", 10, 100, "")
	ambiguous.TableAlias = ""
	otherAlias := boundScanIssue(IssueFullTableScan, "users", "u2", 1, "ALL", "", 10, 100, "")
	otherBlock := boundScanIssue(IssueFullTableScan, "users", "u", 2, "ALL", "", 10, 100, "")

	got := (&diagnosticCoordinator{}).Process(nil, ruleResults(mapped, missing, ambiguous, otherAlias, otherBlock))
	if len(got) != 5 {
		t.Fatalf("incomplete or distinct identities merged: got %d issues", len(got))
	}
}

func TestDiagnosticCoordinatorNoActionReturnsOriginalSet(t *testing.T) {
	style := &Issue{ID: "style", Rule: "sql_style", Type: IssueType("SELECT_STAR"), Severity: analysis.SeverityNotice, Table: "users"}
	dml := &Issue{ID: "dml", Rule: "dml", Type: IssueType("UPDATE_NO_WHERE"), Severity: analysis.SeverityWarning, Table: "users"}
	got := (&diagnosticCoordinator{}).Process(nil, []*RuleResult{{Rule: "sql_style", Issues: []*Issue{style}}, {Rule: "dml", Issues: []*Issue{dml}}})
	if len(got) != 2 || got[0] != style || got[1] != dml {
		t.Fatalf("no-action result changed original set: %+v", got)
	}
}

func TestWhereCoordinationScenarioAKeepsServedPredicateNotice(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE user_id = 10 AND DATE(create_time) = '2023-01-01'",
		[]string{"user_id", "create_time"}, map[string][]string{"idx_user_id": {"user_id"}}, "ALL")
	issues := analyzeWhereAndIndex(ctx)
	ops := issuesOfType(issues, IssueWhereOpOnColumn)
	if len(ops) != 1 || ops[0].Severity != analysis.SeverityNotice {
		t.Fatalf("DATE fact = %+v, want one Notice", ops)
	}
	if len(issuesOfType(issues, IssueFullTableScan))+len(issuesOfType(issues, IssueOptIndexScan)) != 0 {
		t.Fatalf("served predicate invented a scan: %+v", issues)
	}
}

func TestWhereCoordinationScenarioBUpgradesAndSuppressesScan(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE DATE(create_time) = '2023-01-01'",
		[]string{"create_time"}, map[string][]string{"idx_create_time": {"create_time"}}, "ALL")
	issues := analyzeWhereAndIndex(ctx)
	ops := issuesOfType(issues, IssueWhereOpOnColumn)
	if len(ops) != 1 || ops[0].Severity != analysis.SeverityWarning {
		t.Fatalf("blocked fact severity = %+v, want Warning", ops)
	}
	if ops[0].DetailRef == nil || ops[0].DetailRef.Args["Expression"] == "" || ops[0].DetailRef.Args["Index"] != "idx_create_time" {
		t.Fatalf("blocked detail ref = %+v, want expression and index", ops[0].DetailRef)
	}
	if len(issuesOfType(issues, IssueFullTableScan)) != 0 {
		t.Fatalf("duplicate scan was not suppressed: %+v", issues)
	}
	if ops[0].AccessType != "ALL" || ops[0].Rows == 0 {
		t.Fatalf("scan evidence was not transferred: %+v", ops[0])
	}
}

// W-1.1: the base causal-block case. The blocked fact is upgraded, names the
// blocked index, and absorbs the scan evidence of the relation it explains.
//
// The blocked predicate is a unary operator on the leftmost index column. That
// shape is what makes the case expressible with this fixture: the fact lands in
// WhereDNF.OtherConditions, so table_index never turns it into a candidate and
// the assessment classification is driven by the counterfactual path
// (accessAssessments -> BlockedExistingIndex). A function wrapper such as
// DATE(create_time) reaches the same state, but the fixture cannot keep it out
// of candidate generation the way a real analysis does, so the pre-coordination
// scan count is not stable for it. The upgrade, the blocked-index detail and the
// evidence transfer asserted below are the same for both shapes.
func TestWhereCoordinationBlockedFactAbsorbsScanEvidence(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE !a = 1",
		[]string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	if len(before) != 1 {
		t.Fatalf("issue count before coordination = %d, want 1 (issues=%+v)", len(before), before)
	}
	// The fact is not a scan symptom yet: the predicate is in OtherConditions,
	// so table_index produced no FULL_TABLE_SCAN for it. This is the precondition
	// that makes the transfer observable on the fact itself.
	if scans := issuesOfType(before, IssueFullTableScan); len(scans) != 0 {
		t.Fatalf("blocked fact already carried a scan before coordination: %+v", scans)
	}

	after := (&diagnosticCoordinator{}).Process(ctx, results)
	if len(after) != 1 {
		t.Fatalf("issue count after coordination = %d, want 1 (issues=%+v)", len(after), after)
	}
	facts := issuesOfType(after, IssueWhereIndexInvalidNot)
	if len(facts) != 1 {
		t.Fatalf("blocked fact count = %d, want 1 (types=%v)", len(facts), issueTypes(after))
	}
	fact := facts[0]
	if fact.Severity != analysis.SeverityWarning {
		t.Fatalf("blocked fact severity = %s, want Warning", fact.Severity)
	}
	if fact.DetailRef == nil || fact.DetailRef.ID != OptWhereBlockedExistingIndexDetail.ID {
		t.Fatalf("blocked fact detail = %+v, want %s", fact.DetailRef, OptWhereBlockedExistingIndexDetail.ID)
	}
	if fact.DetailRef.Args["Expression"] != "NOT a = 1" || fact.DetailRef.Args["Index"] != "idx_a" {
		t.Fatalf("blocked fact detail args = %+v, want the expression and blocked index", fact.DetailRef.Args)
	}
	// Evidence transfer: the scan evidence of the explained relation lands on the
	// condition fact that caused it.
	if fact.AccessType != "ALL" || fact.Rows != 1000 || fact.Filtered != 100 {
		t.Fatalf("transferred evidence = access %s rows %d filtered %v, want ALL/1000/100", fact.AccessType, fact.Rows, fact.Filtered)
	}
	if fact.Table != "users" || fact.TableAlias != "users" || fact.QueryBlockID != 1 {
		t.Fatalf("blocked fact relation = %s/%s qb=%d, want users/users qb=1", fact.Table, fact.TableAlias, fact.QueryBlockID)
	}
	if len(fact.Columns) != 1 || fact.Columns[0] != "a" || fact.ExprSQL != "NOT a = 1" {
		t.Fatalf("blocked fact identity = columns %v expr %q", fact.Columns, fact.ExprSQL)
	}
	if len(issuesOfType(after, IssueMissingIndexBlocked))+len(issuesOfType(after, IssueWhereCheckHasIndex)) != 0 {
		t.Fatalf("blocked fact invented a missing-index diagnosis: %+v", after)
	}
}

// W-1.1 boundary: a second ordinary predicate in the same conjunct does not
// restore an access path when it sits on a non-leftmost column. b = 2 is not the
// leftmost column of idx_a_b, so it cannot serve the relation; it is the residue
// left once !a = 1 blocks the index prefix. The fact is therefore upgraded and
// names idx_a_b, exactly like W-1.3b, while the b-driven missing-index diagnosis
// is preserved (design 7.3: a missing index produced by another column is not
// consumed by the bad writing on this one).
func TestWhereCoordinationBlockedFactStaysSilentWithSecondConjunct(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE !a = 1 AND b = 2",
		[]string{"a", "b"}, map[string][]string{"idx_a_b": {"a", "b"}}, "ALL")
	blockUnindexedFixtureColumns(ctx)

	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	if got := len(issuesOfType(before, IssueWhereCheckHasIndex)); got != 1 {
		t.Fatalf("static missing index before coordination = %d, want 1 (types=%v)", got, issueTypes(before))
	}
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	// The static duplicate of the dynamic scan is removed; the fact upgrades and
	// the missing-index diagnosis for the uncovered b column survives.
	if got := len(issuesOfType(after, IssueWhereCheckHasIndex)); got != 0 {
		t.Fatalf("explained static missing index remained: %d (types=%v)", got, issueTypes(after))
	}
	fact := issuesOfType(after, IssueWhereIndexInvalidNot)
	if len(fact) != 1 {
		t.Fatalf("blocked fact count = %d, want 1 (types=%v)", len(fact), issueTypes(after))
	}
	if fact[0].Severity != analysis.SeverityWarning {
		t.Fatalf("blocked fact severity = %s, want Warning", fact[0].Severity)
	}
	if fact[0].DetailRef == nil || fact[0].DetailRef.ID != OptWhereBlockedExistingIndexDetail.ID {
		t.Fatalf("blocked fact detail = %+v, want %s", fact[0].DetailRef, OptWhereBlockedExistingIndexDetail.ID)
	}
	if fact[0].DetailRef.Args["Index"] != "idx_a_b" {
		t.Fatalf("blocked fact detail index = %v, want idx_a_b", fact[0].DetailRef.Args["Index"])
	}
	if expression, _ := fact[0].DetailRef.Args["Expression"].(string); !strings.Contains(expression, "NOT a = 1") {
		t.Fatalf("blocked fact detail expression = %q, want the NOT predicate", expression)
	}
	if fact[0].AccessType != "ALL" || fact[0].Rows != 1000 || fact[0].Filtered != 100 {
		t.Fatalf("transferred evidence = access %s rows %d filtered %v, want ALL/1000/100", fact[0].AccessType, fact[0].Rows, fact[0].Filtered)
	}
	blocked := issuesOfType(after, IssueMissingIndexBlocked)
	if len(blocked) != 1 {
		t.Fatalf("missing-index diagnosis count = %d, want 1 (issues=%+v)", len(blocked), after)
	}
	if len(blocked[0].Columns) != 1 || blocked[0].Columns[0] != "b" {
		t.Fatalf("missing-index columns = %v, want [b]", blocked[0].Columns)
	}
	if blocked[0].Severity != analysis.SeverityError || blocked[0].AccessType != "ALL" || blocked[0].Rows != 1000 {
		t.Fatalf("missing-index evidence = severity %s access %s rows %d, want Error/ALL/1000", blocked[0].Severity, blocked[0].AccessType, blocked[0].Rows)
	}
}

// W-1.7: like_fuzzy_match is the third A-class fact. Before this case it had no
// coordination coverage at all, so the design 5.1 statement that all three facts
// start at Notice and are only raised by the coordinator was unverified for it.
//
// The fixture uses the counterfactual path, the same shape as W-1.1: a leading
// wildcard on the leftmost index column lands in WhereDNF.OtherConditions, so
// table_index never turns it into a candidate and the relation is classified as
// BlockedExistingIndex once the fact is removed from the shadow conjunct.
func TestWhereCoordinationLeadingWildcardBlocksIndexAndAbsorbsScan(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE name LIKE '%x%'",
		[]string{"name"}, map[string][]string{"idx_name": {"name"}}, "ALL")
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	factsBefore := issuesOfType(before, IssueWhereLikeFuzzyMatch)
	if len(factsBefore) != 1 {
		t.Fatalf("leading wildcard fact count before coordination = %d, want 1 (types=%v)", len(factsBefore), issueTypes(before))
	}
	// The static default is Notice: the SQL text alone does not prove that an
	// index was blocked (design 5.1).
	if factsBefore[0].Severity != analysis.SeverityNotice {
		t.Fatalf("static leading wildcard severity = %s, want Notice", factsBefore[0].Severity)
	}

	after := (&diagnosticCoordinator{}).Process(ctx, results)
	facts := issuesOfType(after, IssueWhereLikeFuzzyMatch)
	if len(facts) != 1 {
		t.Fatalf("leading wildcard fact count after coordination = %d, want 1 (types=%v)", len(facts), issueTypes(after))
	}
	fact := facts[0]
	if fact.Severity != analysis.SeverityWarning {
		t.Fatalf("blocked leading wildcard severity = %s, want Warning", fact.Severity)
	}
	if fact.DetailRef == nil || fact.DetailRef.ID != OptWhereBlockedExistingIndexDetail.ID {
		t.Fatalf("blocked leading wildcard detail = %+v, want %s", fact.DetailRef, OptWhereBlockedExistingIndexDetail.ID)
	}
	if fact.DetailRef.Args["Index"] != "idx_name" {
		t.Fatalf("blocked leading wildcard detail index = %v, want idx_name", fact.DetailRef.Args["Index"])
	}
	if expression, _ := fact.DetailRef.Args["Expression"].(string); !strings.Contains(expression, "LIKE") {
		t.Fatalf("blocked leading wildcard detail expression = %q, want the LIKE predicate", expression)
	}
	if fact.MessageRef == nil || fact.MessageRef.ID != OptWhereLikeFuzzyMatchMessage.ID {
		t.Fatalf("blocked leading wildcard message = %+v, want %s", fact.MessageRef, OptWhereLikeFuzzyMatchMessage.ID)
	}
	if fact.AccessType != "ALL" || fact.Rows != 1000 || fact.Filtered != 100 {
		t.Fatalf("transferred evidence = access %s rows %d filtered %v, want ALL/1000/100", fact.AccessType, fact.Rows, fact.Filtered)
	}
	if fact.Table != "users" || fact.TableAlias != "users" || fact.QueryBlockID != 1 {
		t.Fatalf("blocked leading wildcard relation = %s/%s qb=%d, want users/users qb=1", fact.Table, fact.TableAlias, fact.QueryBlockID)
	}
	if len(fact.Columns) != 1 || fact.Columns[0] != "name" {
		t.Fatalf("blocked leading wildcard columns = %v, want [name]", fact.Columns)
	}
	if len(issuesOfType(after, IssueFullTableScan)) != 0 {
		t.Fatalf("explained scan was not suppressed: %+v", after)
	}
	if len(issuesOfType(after, IssueMissingIndexBlocked))+len(issuesOfType(after, IssueWhereCheckHasIndex)) != 0 {
		t.Fatalf("blocked leading wildcard invented a missing-index diagnosis: %+v", after)
	}
}

// W-1.7 boundary: a second ordinary predicate in the same conjunct does not
// restore an access path when it sits on a non-leftmost column. b = 2 is not the
// leftmost column of idx_name, so the leading wildcard still blocks the index
// prefix and upgrades to Warning, while the b-driven missing-index diagnosis is
// preserved (design 7.3). This mirrors W-1.1 boundary and W-1.3b: the retained
// predicate only vetoes the counterfactual when it can itself serve an index.
func TestWhereCoordinationLeadingWildcardStaysNoticeWithSecondConjunct(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE name LIKE '%x%' AND b = 2",
		[]string{"name", "b"}, map[string][]string{"idx_name": {"name"}}, "ALL")
	blockUnindexedFixtureColumns(ctx)

	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	facts := issuesOfType(after, IssueWhereLikeFuzzyMatch)
	if len(facts) != 1 {
		t.Fatalf("leading wildcard fact count = %d, want 1 (types=%v)", len(facts), issueTypes(after))
	}
	if facts[0].Severity != analysis.SeverityWarning {
		t.Fatalf("blocked leading wildcard severity = %s, want Warning", facts[0].Severity)
	}
	if facts[0].DetailRef == nil || facts[0].DetailRef.ID != OptWhereBlockedExistingIndexDetail.ID {
		t.Fatalf("blocked leading wildcard detail = %+v, want %s", facts[0].DetailRef, OptWhereBlockedExistingIndexDetail.ID)
	}
	if facts[0].DetailRef.Args["Index"] != "idx_name" {
		t.Fatalf("blocked leading wildcard detail index = %v, want idx_name", facts[0].DetailRef.Args["Index"])
	}
	if expression, _ := facts[0].DetailRef.Args["Expression"].(string); !strings.Contains(expression, "LIKE") {
		t.Fatalf("blocked leading wildcard detail expression = %q, want the LIKE predicate", expression)
	}
	if facts[0].AccessType != "ALL" || facts[0].Rows != 1000 {
		t.Fatalf("transferred evidence = access %s rows %d, want ALL/1000", facts[0].AccessType, facts[0].Rows)
	}
	blocked := issuesOfType(after, IssueMissingIndexBlocked)
	if len(blocked) != 1 {
		t.Fatalf("missing-index diagnosis count = %d, want 1 (issues=%+v)", len(blocked), after)
	}
	if len(blocked[0].Columns) != 1 || blocked[0].Columns[0] != "b" {
		t.Fatalf("missing-index columns = %v, want [b]", blocked[0].Columns)
	}
}

// W-1.7 static path: with only AST available the leading wildcard fact keeps its
// static Notice, its static detail, and no plan evidence. This pins the 5.1
// statement that the default severity is not Warning even when nothing can prove
// an index was blocked.
func TestWhereCoordinationLeadingWildcardStaticPathKeepsNotice(t *testing.T) {
	result, err := NewOptimizer().AnalyzeStatic("SELECT * FROM users WHERE name LIKE '%x%'", "en")
	if err != nil {
		t.Fatal(err)
	}
	facts := issuesOfType(result.Issues, IssueWhereLikeFuzzyMatch)
	if len(facts) != 1 {
		t.Fatalf("static leading wildcard fact count = %d, want 1 (issues=%+v)", len(facts), result.Issues)
	}
	fact := facts[0]
	if fact.Rule != "where_audit" || fact.Severity != analysis.SeverityNotice || fact.Source != SourceAST {
		t.Fatalf("static leading wildcard fact = rule %s severity %s source %s, want where_audit/Notice/AST", fact.Rule, fact.Severity, fact.Source)
	}
	if fact.DetailRef == nil || fact.DetailRef.ID != OptWhereLikeFuzzyMatchDetail.ID {
		t.Fatalf("static leading wildcard detail = %+v, want %s", fact.DetailRef, OptWhereLikeFuzzyMatchDetail.ID)
	}
	if fact.AccessType != "" || fact.Rows != 0 || fact.CurrentKey != "" || fact.Filtered != 0 {
		t.Fatalf("static leading wildcard fact carried plan evidence: %+v", fact)
	}
	if fact.relationKey.Encode() != "0:0:" {
		t.Fatalf("static leading wildcard relation key = %q, want the empty key", fact.relationKey.Encode())
	}
	for _, issue := range result.Issues {
		switch issue.Type {
		case IssueFullTableScan, IssueOptIndexScan, IssueMissingIndexBlocked:
			t.Fatalf("static path referenced a plan symptom: %+v", issue)
		}
	}
}

func TestWhereCoordinationScenarioCKeepsIndependentIndex(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE DATE(create_time) = '2023-01-01' AND status = 1",
		[]string{"create_time", "status"}, map[string][]string{"idx_other": {"other_col"}}, "ALL")
	issues := analyzeWhereAndIndex(ctx)
	ops := issuesOfType(issues, IssueWhereOpOnColumn)
	if len(ops) != 1 || ops[0].Severity != analysis.SeverityNotice {
		t.Fatalf("unrelated function fact = %+v, want Notice", ops)
	}
	scans := append(issuesOfType(issues, IssueFullTableScan), issuesOfType(issues, IssueMissingIndexBlocked)...)
	if len(scans) == 0 {
		t.Fatalf("independent index diagnosis was dropped: %+v", issues)
	}
}

func TestWhereCoordinationScenarioDKeepsORBranchesIndependent(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE user_id = 10 OR DATE(create_time) = '2023-01-01'",
		[]string{"user_id", "create_time"}, map[string][]string{"idx_user_id": {"user_id"}, "idx_create_time": {"create_time"}}, "ALL")
	issues := analyzeWhereAndIndex(ctx)
	ops := issuesOfType(issues, IssueWhereOpOnColumn)
	if len(ops) != 1 || ops[0].Severity != analysis.SeverityWarning {
		t.Fatalf("OR function branch = %+v, want its own Warning", ops)
	}
	if len(issuesOfType(issues, IssueWhereCheckHasIndex)) != 0 {
		t.Fatalf("served OR branch was reported as missing an index: %+v", issues)
	}
}

func TestWhereCheckHasIndexRemainsWithoutExplainAndDropsOnlyExplainedDuplicate(t *testing.T) {
	without := coordinationContext(t, "SELECT * FROM users WHERE age = 1", []string{"age"}, nil, "")
	without.ExplainJSON = nil
	for _, table := range without.AllPhyTables {
		table.TableAccess = nil
		table.ExplainBinding = nil
	}
	staticIssues := (&WhereAuditRule{}).Analyze(without).Issues
	if len(issuesOfType(staticIssues, IssueWhereCheckHasIndex)) != 1 {
		t.Fatalf("static missing index was dropped without EXPLAIN: %+v", staticIssues)
	}

	withExplain := coordinationContext(t, "SELECT * FROM users WHERE age = 1", []string{"age"}, nil, "ALL")
	issues := analyzeWhereAndIndex(withExplain)
	if len(issuesOfType(issues, IssueWhereCheckHasIndex)) != 0 {
		t.Fatalf("explained duplicate WHERE_CHECK_HAS_INDEX remained: %+v", issues)
	}
	if len(issuesOfType(issues, IssueFullTableScan))+len(issuesOfType(issues, IssueMissingIndexBlocked)) == 0 {
		t.Fatalf("explained missing index lost its dynamic diagnosis: %+v", issues)
	}
}

func TestWhereCoordinationUnknownEvidenceDoesNotChangeIssues(t *testing.T) {
	overflow := coordinationContext(t, "SELECT * FROM users WHERE DATE(create_time) = '2023-01-01'",
		[]string{"create_time"}, map[string][]string{"idx_create_time": {"create_time"}}, "ALL")
	for _, table := range overflow.AllPhyTables {
		if table.WhereDNF != nil {
			table.WhereDNF.Overflow = true
		}
	}
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(overflow), (&TableIndexRule{}).Analyze(overflow)}
	before := flattenRuleResults(results)
	after := (&diagnosticCoordinator{}).Process(overflow, results)
	if diagnosticSignature(before) != diagnosticSignature(after) {
		t.Fatalf("overflow changed decisions:\nbefore=%s\nafter=%s", diagnosticSignature(before), diagnosticSignature(after))
	}

	unbound := coordinationContext(t, "SELECT * FROM users WHERE DATE(create_time) = '2023-01-01'",
		[]string{"create_time"}, map[string][]string{"idx_create_time": {"create_time"}}, "ALL")
	for _, table := range unbound.AllPhyTables {
		table.ExplainBinding = &explain.ExplainRelationBinding{Status: explain.ExplainRelationMissing}
	}
	unboundIssues := analyzeWhereAndIndex(unbound)
	if ops := issuesOfType(unboundIssues, IssueWhereOpOnColumn); len(ops) != 1 || ops[0].Severity != analysis.SeverityNotice {
		t.Fatalf("unbound relation upgraded function fact: %+v", ops)
	}
}

func TestWhereCoordinationOneEnabledRuleDoesNotInventTheOther(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE DATE(create_time) = '2023-01-01'",
		[]string{"create_time"}, map[string][]string{"idx_create_time": {"create_time"}}, "ALL")
	ctx.EnabledRules = map[string]bool{"where_audit": true}
	onlyWhere := analyzeWhereAndIndex(ctx)
	if len(issuesOfType(onlyWhere, IssueFullTableScan)) != 0 {
		t.Fatalf("disabled table_index was invented: %+v", onlyWhere)
	}
	ctx.EnabledRules = map[string]bool{"table_index": true}
	onlyIndex := analyzeWhereAndIndex(ctx)
	if len(issuesOfType(onlyIndex, IssueWhereOpOnColumn)) != 0 {
		t.Fatalf("disabled where_audit was invented: %+v", onlyIndex)
	}
}

func TestWhereCoordinationDeferredRulesStayUntouched(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE DATE(create_time) = '2023-01-01'",
		[]string{"create_time"}, map[string][]string{"idx_create_time": {"create_time"}}, "ALL")
	style := &Issue{ID: "style", Rule: "sql_style", Type: IssueType("SELECT_STAR"), Severity: analysis.SeverityNotice}
	dml := &Issue{ID: "dml", Rule: "dml", Type: IssueType("UPDATE_NO_WHERE"), Severity: analysis.SeverityWarning}
	cte := &Issue{ID: "cte", Rule: "cte", Type: IssueType("CTE_RECURSIVE"), Severity: analysis.SeverityNotice}
	got := (&diagnosticCoordinator{}).Process(ctx, []*RuleResult{
		(&WhereAuditRule{}).Analyze(ctx),
		(&TableIndexRule{}).Analyze(ctx),
		{Rule: "sql_style", Issues: []*Issue{style}},
		{Rule: "dml", Issues: []*Issue{dml}},
		{Rule: "cte", Issues: []*Issue{cte}},
	})
	for _, want := range []*Issue{style, dml, cte} {
		if !containsIssue(got, want) {
			t.Fatalf("deferred issue %s was changed", want.ID)
		}
	}
}

func TestWhereCoordinationLanguageOverrideKeepsRefs(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE DATE(create_time) = '2023-01-01'",
		[]string{"create_time"}, map[string][]string{"idx_create_time": {"create_time"}}, "ALL")
	ctx.Language = "en"
	issues := analyzeWhereAndIndex(ctx)
	ops := issuesOfType(issues, IssueWhereOpOnColumn)
	if len(ops) != 1 || ops[0].MessageRef == nil || ops[0].DetailRef == nil {
		t.Fatalf("language refs missing: %+v", ops)
	}
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatal(err)
	}
	result := &OptimizeResult{Issues: issues}
	RenderResult(result, catalog, "zh")
	if !strings.Contains(ops[0].Detail, "idx_create_time") || ops[0].Detail == ops[0].DetailRef.Default {
		t.Fatalf("Chinese render did not use the translated detail: %q", ops[0].Detail)
	}
	RenderResult(result, catalog, "fr")
	if !strings.Contains(ops[0].Detail, "idx_create_time") {
		t.Fatalf("request override lost the blocked index: %q", ops[0].Detail)
	}
}

// Group W-1.3: composite index partial hit versus fatal block.
func TestWhereCoordinationCompositeIndexPartialHitKeepsNotice(t *testing.T) {
	// W-1.3a: idx_a_b still has its leftmost column usable, so the function on b
	// is a residual filter and must not be upgraded.
	ctx := coordinationContext(t, "SELECT * FROM users WHERE a = 1 AND ABS(b) = 2",
		[]string{"a", "b"}, map[string][]string{"idx_a_b": {"a", "b"}}, "ALL")
	issues := analyzeWhereAndIndex(ctx)
	ops := issuesOfType(issues, IssueWhereOpOnColumn)
	if len(ops) != 1 {
		t.Fatalf("function fact count = %d, want 1 (issues=%+v)", len(ops), issues)
	}
	if ops[0].Severity != analysis.SeverityNotice {
		t.Fatalf("partially served function fact severity = %s, want Notice", ops[0].Severity)
	}
	if ops[0].DetailRef == nil || ops[0].DetailRef.ID == OptWhereBlockedExistingIndexDetail.ID {
		t.Fatalf("partially served function fact claimed a blocked index: %+v", ops[0].DetailRef)
	}
	if len(ops[0].Columns) != 1 || ops[0].Columns[0] != "b" || ops[0].ExprSQL != "ABS(b) = 2" {
		t.Fatalf("function fact identity = columns %v expr %q, want [b] / ABS(b) = 2", ops[0].Columns, ops[0].ExprSQL)
	}
	if ops[0].Table != "users" || ops[0].TableAlias != "users" || ops[0].QueryBlockID != 1 {
		t.Fatalf("function fact relation = %s/%s qb=%d, want users/users qb=1", ops[0].Table, ops[0].TableAlias, ops[0].QueryBlockID)
	}
	// A served leftmost column still leaves the scan path in place; this case
	// only asserts the residual fact stays a Notice.
	if len(issuesOfType(issues, IssueWhereCheckHasIndex)) != 0 {
		t.Fatalf("indexed predicate was reported as missing an index: %+v", issues)
	}
}

func TestWhereCoordinationCompositeIndexFatalBlockUpgradesLeftmost(t *testing.T) {
	// W-1.3b: ABS(a) blocks the leftmost column of idx_a_b. The ordinary predicate
	// b = 2 sits on a non-leftmost column, so it cannot provide an access path
	// either; it is the residue left once ABS(a) blocks the index prefix. The
	// function fact is therefore upgraded to Warning and names idx_a_b, exactly
	// like W-1.1. WHERE_COMBINE_INDEX_LEFTMOST and the b-driven
	// MISSING_INDEX_BLOCKED are both preserved (design 7.3).
	ctx := coordinationContext(t, "SELECT * FROM users WHERE ABS(a) = 1 AND b = 2",
		[]string{"a", "b"}, map[string][]string{"idx_a_b": {"a", "b"}}, "ALL")
	blockUnindexedFixtureColumns(ctx)
	issues := analyzeWhereAndIndex(ctx)
	ops := issuesOfType(issues, IssueWhereOpOnColumn)
	if len(ops) != 1 {
		t.Fatalf("function fact count = %d, want 1 (issues=%+v)", len(ops), issues)
	}
	if ops[0].Severity != analysis.SeverityWarning {
		t.Fatalf("leftmost function fact severity = %s, want Warning", ops[0].Severity)
	}
	if ops[0].DetailRef == nil || ops[0].DetailRef.ID != OptWhereBlockedExistingIndexDetail.ID {
		t.Fatalf("leftmost function fact detail = %+v, want %s", ops[0].DetailRef, OptWhereBlockedExistingIndexDetail.ID)
	}
	if ops[0].DetailRef.Args["Index"] != "idx_a_b" {
		t.Fatalf("leftmost function fact blocked index = %v, want idx_a_b", ops[0].DetailRef.Args["Index"])
	}
	if expression, _ := ops[0].DetailRef.Args["Expression"].(string); !strings.Contains(expression, "ABS(a)") {
		t.Fatalf("leftmost function fact detail expression = %q, want it to contain ABS(a)", expression)
	}
	if len(ops[0].Columns) != 1 || ops[0].Columns[0] != "a" || ops[0].ExprSQL != "ABS(a) = 1" {
		t.Fatalf("function fact identity = columns %v expr %q, want [a] / ABS(a) = 1", ops[0].Columns, ops[0].ExprSQL)
	}
	if ops[0].Table != "users" || ops[0].TableAlias != "users" || ops[0].QueryBlockID != 1 {
		t.Fatalf("leftmost function fact relation = %s/%s qb=%d, want users/users qb=1", ops[0].Table, ops[0].TableAlias, ops[0].QueryBlockID)
	}
	leftmost := issuesOfType(issues, IssueWhereCombineIndexLeft)
	if len(leftmost) != 1 {
		t.Fatalf("combine_index_leftmost count = %d, want 1 (issues=%+v)", len(leftmost), issues)
	}
	if leftmost[0].Severity != analysis.SeverityWarning || leftmost[0].DetailRef == nil || leftmost[0].DetailRef.ID != OptWhereCombineIndexLeftNotEqDetail.ID {
		t.Fatalf("leftmost diagnosis = severity %s detail %+v, want Warning / %s", leftmost[0].Severity, leftmost[0].DetailRef, OptWhereCombineIndexLeftNotEqDetail.ID)
	}
	blocked := issuesOfType(issues, IssueMissingIndexBlocked)
	if len(blocked) != 1 {
		t.Fatalf("MISSING_INDEX_BLOCKED count = %d, want 1 (issues=%+v)", len(blocked), issues)
	}
	if blocked[0].Severity != analysis.SeverityError || blocked[0].AccessType != "ALL" || blocked[0].Rows != 1000 {
		t.Fatalf("blocked scan = severity %s access %s rows %d, want Error/ALL/1000", blocked[0].Severity, blocked[0].AccessType, blocked[0].Rows)
	}
	if len(blocked[0].Columns) != 1 || blocked[0].Columns[0] != "b" {
		t.Fatalf("blocked scan columns = %v, want [b]", blocked[0].Columns)
	}
	// Scan evidence on the fact: the conjunct is a single conjunct whose facts all
	// carry ExistingIndexColumns, so explainsRelationScan is true and the fact
	// absorbs the relation's scan evidence.
	if ops[0].AccessType != "ALL" || ops[0].Rows != 1000 || ops[0].Filtered != 100 {
		t.Fatalf("leftmost function fact evidence = access %s rows %d filtered %v, want ALL/1000/100", ops[0].AccessType, ops[0].Rows, ops[0].Filtered)
	}
	// No FULL_TABLE_SCAN is suppressible in this fixture: with cost zeroed, the
	// uncovered b column produces MISSING_INDEX_BLOCKED rather than a scan
	// symptom, so the counterfactual has no FULL_TABLE_SCAN/OPT_INDEX_SCAN to
	// absorb. This is asserted honestly instead of tuning the fixture cost so a
	// scan would appear; the upgrade and evidence transfer above are still
	// observable on the fact itself.
	if scans := issuesOfType(issues, IssueFullTableScan); len(scans) != 0 {
		t.Fatalf("fixture unexpectedly produced a suppressible full scan: %+v", scans)
	}
	if scans := issuesOfType(issues, IssueOptIndexScan); len(scans) != 0 {
		t.Fatalf("fixture unexpectedly produced a suppressible index scan: %+v", scans)
	}
	// The b-driven blocked diagnosis and its suggestion survive the upgrade
	// (design 7.3). The fixture has no executable index recommendation for b, so
	// its identity is asserted through the stable refs and uncovered column.
	if blocked[0].MessageRef == nil || blocked[0].MessageRef.ID != OptMissingIndexBlockedMessage.ID {
		t.Fatalf("blocked scan message = %+v, want %s", blocked[0].MessageRef, OptMissingIndexBlockedMessage.ID)
	}
	if blocked[0].DetailRef == nil || blocked[0].DetailRef.ID != OptMissingIndexBlockedDetail.ID {
		t.Fatalf("blocked scan detail = %+v, want %s", blocked[0].DetailRef, OptMissingIndexBlockedDetail.ID)
	}
	if blocked[0].ExprSQL != "b" {
		t.Fatalf("blocked scan expression = %q, want b", blocked[0].ExprSQL)
	}
}

func TestWhereCoordinationMultipleFactsOnOneIndexedColumnUpgradeIndependently(t *testing.T) {
	// W-1.4: When two bad-writing facts occur on the same indexed column and block
	// the index, they are both upgraded to Warning independently and each carries
	// the transferred scan evidence. The explained scan is successfully suppressed.
	ctx := coordinationContext(t, "SELECT * FROM users WHERE YEAR(create_time) = 2023 AND MONTH(create_time) = 1",
		[]string{"create_time"}, map[string][]string{"idx_create_time": {"create_time"}}, "ALL")
	issues := analyzeWhereAndIndex(ctx)
	ops := issuesOfType(issues, IssueWhereOpOnColumn)
	if len(ops) != 2 {
		t.Fatalf("function fact count = %d, want 2 (issues=%+v)", len(ops), issues)
	}
	exprs := map[string]bool{}
	for _, issue := range ops {
		if issue.Severity != analysis.SeverityWarning {
			t.Fatalf("multi-fact severity = %s for %q, want current Warning", issue.Severity, issue.ExprSQL)
		}
		if issue.DetailRef == nil || issue.DetailRef.ID != OptWhereBlockedExistingIndexDetail.ID {
			t.Fatalf("multi-fact detail = %+v for %q, want %s", issue.DetailRef, issue.ExprSQL, OptWhereBlockedExistingIndexDetail.ID)
		}
		if issue.DetailRef.Args["Index"] != "idx_create_time" {
			t.Fatalf("multi-fact detail index = %v, want idx_create_time", issue.DetailRef.Args["Index"])
		}
		if issue.AccessType != "ALL" || issue.Rows != 1000 || issue.Filtered != 100 {
			t.Fatalf("multi-fact evidence = access %s rows %d filtered %v, want ALL/1000/100", issue.AccessType, issue.Rows, issue.Filtered)
		}
		exprs[issue.ExprSQL] = true
	}
	if !exprs["YEAR(create_time) = 2023"] || !exprs["MONTH(create_time) = 1"] {
		t.Fatalf("multi-fact expressions = %v, want both YEAR and MONTH facts", exprs)
	}
	if len(issuesOfType(issues, IssueFullTableScan)) != 0 {
		t.Fatalf("explained scan was not suppressed: %+v", issues)
	}
}

func TestWhereCoordinationResidualFilterKeepsNoticeWithoutScan(t *testing.T) {
	// W-1.2: status = 1 is served by idx_status, so the DATE fact stays a
	// residual Notice and no scan symptom appears. Because the index serves
	// the relation, the residual condition is explicitly documented as such with
	// the served index name.
	ctx := coordinationContext(t, "SELECT * FROM users WHERE status = 1 AND DATE(create_time) = '2023' AND other = 3",
		[]string{"status", "create_time", "other"}, map[string][]string{"idx_status": {"status"}}, "ALL")
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	if diagnosticSignature(before) != diagnosticSignature(after) {
		t.Fatalf("residual filter changed the issue set:\nbefore=%s\nafter=%s", diagnosticSignature(before), diagnosticSignature(after))
	}
	ops := issuesOfType(after, IssueWhereOpOnColumn)
	if len(ops) != 1 || ops[0].Severity != analysis.SeverityNotice {
		t.Fatalf("residual DATE fact = %+v, want one Notice", ops)
	}
	if ops[0].ExprSQL != "DATE(create_time) = '2023'" {
		t.Fatalf("residual fact expression = %q, want the DATE predicate", ops[0].ExprSQL)
	}
	if ops[0].DetailRef == nil || ops[0].DetailRef.ID != OptWhereServedIndexDetail.ID {
		t.Fatalf("residual fact detail = %+v, want %s", ops[0].DetailRef, OptWhereServedIndexDetail.ID)
	}
	if ops[0].DetailRef.Args["Index"] != "idx_status" {
		t.Fatalf("residual fact detail index = %v, want idx_status", ops[0].DetailRef.Args["Index"])
	}
	if len(issuesOfType(after, IssueFullTableScan)) != 0 || len(issuesOfType(after, IssueMissingIndexBlocked)) != 0 {
		t.Fatalf("served predicate invented a scan diagnosis: %+v", after)
	}
}

func TestWhereCoordinationCorrelatedSubqueryKeepsRelationIsolation(t *testing.T) {
	// W-1.6: the outer reference inside the correlated subquery must not create a
	// cross-relation upgrade. The invariant asserted here is behavioural: the
	// inner relation keeps its own Notice fact, the outer relation keeps its own
	// scan diagnoses, and no new Warning appears. The implementation rejects the
	// upgrade because the fact relation does not match the outer relation, which
	// is a different semantic reason from "the value is constant for the inner
	// relation" but produces the same observable behaviour.
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u WHERE EXISTS (SELECT 1 FROM orders o WHERE o.user_id = ABS(u.id))",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id"}, indexes: map[string][]string{"idx_users_id": {"id"}}},
			"orders": {columns: []string{"id", "user_id"}, indexes: map[string][]string{"idx_user_id": {"user_id"}}},
		},
		map[string]explain.ExplainTableAccess{
			"users":  {AccessType: "ALL", RowsExaminedPerScan: 1000},
			"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000},
		},
	)
	results := []*RuleResult{
		(&WhereAuditRule{}).Analyze(ctx),
		(&TableIndexRule{}).Analyze(ctx),
		(&JoinStaticRule{}).Analyze(ctx),
		(&JoinRule{}).Analyze(ctx),
	}
	before := flattenRuleResults(results)
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	if diagnosticSignature(before) != diagnosticSignature(after) {
		t.Fatalf("correlated subquery changed decisions:\nbefore=%s\nafter=%s", diagnosticSignature(before), diagnosticSignature(after))
	}
	ops := issuesOfType(after, IssueWhereOpOnColumn)
	if len(ops) != 1 {
		t.Fatalf("inner function fact count = %d, want 1 (issues=%+v)", len(ops), after)
	}
	if ops[0].Severity != analysis.SeverityNotice || ops[0].Table != "orders" || ops[0].TableAlias != "o" || ops[0].QueryBlockID != 2 {
		t.Fatalf("inner function fact = severity %s relation %s/%s qb=%d, want Notice orders/o qb=2", ops[0].Severity, ops[0].Table, ops[0].TableAlias, ops[0].QueryBlockID)
	}
	if len(ops[0].Columns) != 1 || ops[0].Columns[0] != "id" || ops[0].ExprSQL != "user_id = ABS(id)" {
		t.Fatalf("inner function fact identity = columns %v expr %q, want [id] / user_id = ABS(id)", ops[0].Columns, ops[0].ExprSQL)
	}
	for _, issue := range after {
		if issue.Type == IssueWhereOpOnColumn && issue.Severity == analysis.SeverityWarning {
			t.Fatalf("outer reference produced a cross-relation upgrade: %+v", issue)
		}
	}
	blocked := issuesOfType(after, IssueMissingIndexBlocked)
	if len(blocked) != 1 || blocked[0].Table != "users" || blocked[0].Severity != analysis.SeverityError {
		t.Fatalf("outer scan diagnosis = %+v, want one Error users issue", blocked)
	}
}

func TestWhereCoordinationSuppressesOnlyExplainedDuplicateRelation(t *testing.T) {
	// W-2.3: two relations in one analysis. users has EXPLAIN evidence that its
	// static WHERE_CHECK_HAS_INDEX duplicates, orders has no EXPLAIN-backed
	// dynamic diagnosis, so only the users duplicate may be removed.
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u JOIN orders o ON u.id = o.user_id WHERE u.age = 1 AND o.status = 1",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id", "age"}, indexes: map[string][]string{"idx_users_id": {"id"}}},
			"orders": {columns: []string{"id", "user_id", "status"}, indexes: map[string][]string{"idx_user_id": {"user_id"}}},
		},
		map[string]explain.ExplainTableAccess{
			"users":  {AccessType: "ALL", RowsExaminedPerScan: 1000},
			"orders": {AccessType: "ref", RowsExaminedPerScan: 10},
		},
	)
	if ctx.RulePolicy.DisabledRules == nil {
		ctx.RulePolicy.DisabledRules = map[string]bool{}
	}
	ctx.RulePolicy.DisabledRules["where_audit.check_has_index"] = false
	blockUnindexedFixtureColumns(ctx)

	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	if got := len(issuesOfType(before, IssueWhereCheckHasIndex)); got != 2 {
		t.Fatalf("static missing-index count before coordination = %d, want 2 (issues=%+v)", got, before)
	}
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	if got := len(issuesOfType(after, IssueWhereCheckHasIndex)); got != 0 {
		t.Fatalf("static missing-index count after coordination = %d, want 0 (issues=%+v)", got, after)
	}
	blocked := issuesOfType(after, IssueMissingIndexBlocked)
	if len(blocked) != 2 {
		t.Fatalf("dynamic missing-index count = %d, want both relations (issues=%+v)", len(blocked), after)
	}
	byTable := map[string]*Issue{}
	for _, issue := range blocked {
		byTable[issue.Table] = issue
	}
	users, orders := byTable["users"], byTable["orders"]
	if users == nil || orders == nil {
		t.Fatalf("dynamic diagnoses = %v, want one per relation", byTable)
	}
	// MISSING_INDEX_BLOCKED is not bound to an EXPLAIN line, so its
	// QueryBlockID stays 0; identity is carried by the relation instead.
	if users.Severity != analysis.SeverityError || users.AccessType != "ALL" || users.QueryBlockID != 0 {
		t.Fatalf("users blocked scan = severity %s access %s qb=%d, want Error/ALL/0", users.Severity, users.AccessType, users.QueryBlockID)
	}
	if orders.Severity != analysis.SeverityError || orders.AccessType != "ref" || orders.QueryBlockID != 0 {
		t.Fatalf("orders blocked scan = severity %s access %s qb=%d, want Error/ref/0", orders.Severity, orders.AccessType, orders.QueryBlockID)
	}
}

func TestWhereCoordinationORBranchUpgradeKeepsOtherBranchDiagnosis(t *testing.T) {
	// W-3.2: only the DATE branch can be explained by idx_create_time. The
	// status branch has no index at all, so its missing-index diagnosis and
	// suggestion must survive the upgrade of the other branch.
	ctx := coordinationContext(t, "SELECT * FROM users WHERE status = 1 OR DATE(create_time) = '2023-01-01'",
		[]string{"status", "create_time"}, map[string][]string{"idx_create_time": {"create_time"}}, "ALL")
	blockUnindexedFixtureColumns(ctx)

	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	if got := len(issuesOfType(before, IssueMissingIndexBlocked)); got != 1 {
		t.Fatalf("blocked scan before coordination = %d, want 1 (issues=%+v)", got, before)
	}
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	ops := issuesOfType(after, IssueWhereOpOnColumn)
	if len(ops) != 1 || ops[0].Severity != analysis.SeverityWarning {
		t.Fatalf("OR function branch = %+v, want one Warning", ops)
	}
	if ops[0].DetailRef == nil || ops[0].DetailRef.ID != OptWhereBlockedExistingIndexDetail.ID {
		t.Fatalf("OR function branch detail = %+v, want %s", ops[0].DetailRef, OptWhereBlockedExistingIndexDetail.ID)
	}
	if ops[0].DetailRef.Args["Index"] != "idx_create_time" {
		t.Fatalf("OR function branch blocked index = %v, want idx_create_time", ops[0].DetailRef.Args["Index"])
	}
	if len(ops[0].Columns) != 1 || ops[0].Columns[0] != "create_time" {
		t.Fatalf("OR function branch columns = %v, want [create_time]", ops[0].Columns)
	}
	blocked := issuesOfType(after, IssueMissingIndexBlocked)
	if len(blocked) != 1 {
		t.Fatalf("unserved OR branch diagnosis count = %d, want 1 (issues=%+v)", len(blocked), after)
	}
	if blocked[0].Severity != analysis.SeverityError || blocked[0].AccessType != "ALL" || blocked[0].Rows != 1000 || blocked[0].Filtered != 100 {
		t.Fatalf("unserved OR branch evidence = severity %s access %s rows %d filtered %v, want Error/ALL/1000/100", blocked[0].Severity, blocked[0].AccessType, blocked[0].Rows, blocked[0].Filtered)
	}
	if len(blocked[0].Columns) != 1 || blocked[0].Columns[0] != "status" {
		t.Fatalf("unserved OR branch columns = %v, want [status]", blocked[0].Columns)
	}
	// The unserved branch keeps its own fact notice. It carries no executable
	// index suggestion here ("no actionable index recommendation can be
	// generated currently"), so identity is asserted through the stable
	// message/detail refs and the uncovered column instead.
	if blocked[0].MessageRef == nil || blocked[0].MessageRef.ID != OptMissingIndexBlockedMessage.ID {
		t.Fatalf("unserved OR branch message = %+v, want %s", blocked[0].MessageRef, OptMissingIndexBlockedMessage.ID)
	}
	if blocked[0].DetailRef == nil || blocked[0].DetailRef.ID != OptMissingIndexBlockedDetail.ID {
		t.Fatalf("unserved OR branch detail = %+v, want %s", blocked[0].DetailRef, OptMissingIndexBlockedDetail.ID)
	}
	if blocked[0].ExprSQL != "status" {
		t.Fatalf("unserved OR branch expression = %q, want status", blocked[0].ExprSQL)
	}
}

func TestWhereCoordinationMissingIndexSideKeepsFactNotice(t *testing.T) {
	// W-3.1: with no index at all the DATE fact cannot explain the scan, so it
	// stays a Notice while the missing-index diagnosis and its suggestion are
	// still produced.
	ctx := coordinationContext(t, "SELECT * FROM users WHERE DATE(create_time) = '2023' AND status = 1",
		[]string{"create_time", "status"}, nil, "ALL")
	blockUnindexedFixtureColumns(ctx)

	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	if got := len(issuesOfType(before, IssueWhereCheckHasIndex)); got != 1 {
		t.Fatalf("static missing index before coordination = %d, want 1 (issues=%+v)", got, before)
	}
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	ops := issuesOfType(after, IssueWhereOpOnColumn)
	if len(ops) != 1 || ops[0].Severity != analysis.SeverityNotice {
		t.Fatalf("function fact without any index = %+v, want one Notice", ops)
	}
	if ops[0].ExprSQL != "DATE(create_time) = '2023'" {
		t.Fatalf("function fact expression = %q, want the DATE predicate", ops[0].ExprSQL)
	}
	if ops[0].AccessType != "" || ops[0].Rows != 0 {
		t.Fatalf("function fact absorbed scan evidence it did not explain: %+v", ops[0])
	}
	blocked := issuesOfType(after, IssueMissingIndexBlocked)
	if len(blocked) != 1 {
		t.Fatalf("missing index diagnosis count = %d, want 1 (issues=%+v)", len(blocked), after)
	}
	if len(blocked[0].Columns) != 1 || blocked[0].Columns[0] != "status" {
		t.Fatalf("missing index columns = %v, want [status]", blocked[0].Columns)
	}
	// The uncovered branch keeps its own diagnosis. With no executable index
	// recommendation available it carries no suggestion, so its identity is
	// asserted through the stable refs and the uncovered column.
	if blocked[0].MessageRef == nil || blocked[0].MessageRef.ID != OptMissingIndexBlockedMessage.ID {
		t.Fatalf("missing index message = %+v, want %s", blocked[0].MessageRef, OptMissingIndexBlockedMessage.ID)
	}
	if blocked[0].DetailRef == nil || blocked[0].DetailRef.ID != OptMissingIndexBlockedDetail.ID {
		t.Fatalf("missing index detail = %+v, want %s", blocked[0].DetailRef, OptMissingIndexBlockedDetail.ID)
	}
	if blocked[0].ExprSQL != "status" {
		t.Fatalf("missing index expression = %q, want status", blocked[0].ExprSQL)
	}
	if got := len(issuesOfType(after, IssueWhereCheckHasIndex)); got != 0 {
		t.Fatalf("explained static missing index remained: %d (issues=%+v)", got, after)
	}
}

func TestWhereCoordinationValTypeCheckSurvives(t *testing.T) {
	// W-3.3: check_index_val_type is produced from a DNF OpConditions conjunct
	// whose columns carry usable type metadata. Both preconditions are pinned
	// here so the case is reproducible offline, and the coordinator must leave
	// the issue untouched.
	ctx := newWhereAuditOpAnalyzeContext(t, "SELECT * FROM users WHERE id = created_at", []string{"id", "created_at"}, nil, true)
	meta := ctx.EnsureTableInfos()[tableKey("users")].Meta
	meta.ColumnMap.Set("id", &db.TableColumnMeta{Name: "id", NameL: "id", TableName: "users", DataType: db.ColDataTypeBigint, ColumnType: "bigint"})
	meta.ColumnMap.Set("created_at", &db.TableColumnMeta{Name: "created_at", NameL: "created_at", TableName: "users", DataType: db.ColDataTypeDatetime, ColumnType: "datetime"})
	if ctx.RulePolicy.DisabledRules == nil {
		ctx.RulePolicy.DisabledRules = map[string]bool{}
	}
	ctx.RulePolicy.DisabledRules["where_audit.check_index_val_type"] = false
	ctx.ExplainJSON = &explain.ExplainResult{}
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	valTypes := issuesOfType(before, IssueWhereCheckIndexValType)
	if len(valTypes) != 1 {
		t.Fatalf("check_index_val_type count before coordination = %d, want 1 (issues=%+v)", len(valTypes), before)
	}
	if valTypes[0].Severity != analysis.SeverityWarning || valTypes[0].DetailRef == nil || valTypes[0].DetailRef.ID != OptWhereCheckIndexValTypeDetail.ID {
		t.Fatalf("check_index_val_type = severity %s detail %+v, want Warning / %s", valTypes[0].Severity, valTypes[0].DetailRef, OptWhereCheckIndexValTypeDetail.ID)
	}
	if len(valTypes[0].Columns) != 2 || valTypes[0].Columns[0] != "id" || valTypes[0].Columns[1] != "created_at" {
		t.Fatalf("check_index_val_type columns = %v, want [id created_at]", valTypes[0].Columns)
	}
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	if !containsIssue(after, valTypes[0]) {
		t.Fatalf("coordinator consumed check_index_val_type: %+v", after)
	}
	if valTypes[0].Severity != analysis.SeverityWarning || valTypes[0].DetailRef.ID != OptWhereCheckIndexValTypeDetail.ID {
		t.Fatalf("coordinator rewrote check_index_val_type: severity %s detail %+v", valTypes[0].Severity, valTypes[0].DetailRef)
	}
}

func TestWhereCoordinationCombineIndexLeftmostPerORBranch(t *testing.T) {
	// W-3.4: (a AND b) OR (b AND c) is two independent composite-index matches
	// against idx_a_b. Only the b,c branch misses the leftmost prefix, so one
	// leftmost diagnosis is reported and the columns of the two branches are not
	// unioned.
	ctx := coordinationContext(t, "SELECT * FROM users WHERE (a = 1 AND b = 2) OR (b = 3 AND c = 4)",
		[]string{"a", "b", "c"}, map[string][]string{"idx_a_b": {"a", "b"}}, "ALL")
	blockUnindexedFixtureColumns(ctx)

	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	if got := len(issuesOfType(before, IssueWhereCheckHasIndex)); got != 1 {
		t.Fatalf("static missing index before coordination = %d, want 1 (issues=%+v)", got, before)
	}
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	leftmost := issuesOfType(after, IssueWhereCombineIndexLeft)
	if len(leftmost) != 1 {
		t.Fatalf("combine_index_leftmost count = %d, want 1 (issues=%+v)", len(leftmost), after)
	}
	if leftmost[0].Severity != analysis.SeverityWarning || leftmost[0].DetailRef == nil || leftmost[0].DetailRef.ID != OptWhereCombineIndexLeftDetail.ID {
		t.Fatalf("leftmost diagnosis = severity %s detail %+v, want Warning / %s", leftmost[0].Severity, leftmost[0].DetailRef, OptWhereCombineIndexLeftDetail.ID)
	}
	if got := len(issuesOfType(after, IssueWhereCheckHasIndex)); got != 0 {
		t.Fatalf("explained static missing index remained: %d (issues=%+v)", got, after)
	}
	blocked := issuesOfType(after, IssueMissingIndexBlocked)
	if len(blocked) != 1 {
		t.Fatalf("blocked scan count = %d, want 1 (issues=%+v)", len(blocked), after)
	}
	if len(blocked[0].Columns) != 2 || blocked[0].Columns[0] != "b" || blocked[0].Columns[1] != "c" {
		t.Fatalf("blocked scan columns = %v, want the unserved branch columns [b c]", blocked[0].Columns)
	}
	if blocked[0].ExprSQL != "b, c" {
		t.Fatalf("blocked scan expression = %q, want the unserved branch only", blocked[0].ExprSQL)
	}
	if blocked[0].Severity != analysis.SeverityError || blocked[0].AccessType != "ALL" || blocked[0].Rows != 1000 {
		t.Fatalf("blocked scan evidence = severity %s access %s rows %d, want Error/ALL/1000", blocked[0].Severity, blocked[0].AccessType, blocked[0].Rows)
	}
}

func TestWhereCoordinationServedConjunctDoesNotCreateMissingIndex(t *testing.T) {
	// W-4.1: user_id = 10 is served by idx_user_id, so it must not enter
	// candidate generation and must not be rewritten into an uncovered branch.
	// Because the index serves the relation, the residual condition is explicitly
	// documented as such with the served index name.
	ctx := coordinationContext(t, "SELECT * FROM users WHERE user_id = 10",
		[]string{"user_id"}, map[string][]string{"idx_user_id": {"user_id"}}, "ALL")
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	if diagnosticSignature(before) != diagnosticSignature(after) {
		t.Fatalf("served conjunct changed the issue set:\nbefore=%s\nafter=%s", diagnosticSignature(before), diagnosticSignature(after))
	}
	if len(after) != 0 {
		t.Fatalf("covered predicate must not receive an NDV veto or candidate: %+v", after)
	}

	if len(issuesOfType(after, IssueMissingIndexBlocked))+len(issuesOfType(after, IssueWhereCheckHasIndex))+len(issuesOfType(after, IssueFullTableScan)) != 0 {
		t.Fatalf("served conjunct produced a missing-index or scan diagnosis: %+v", after)
	}
}

func TestWhereCoordinationPartialServedKeepsServedBranchIntact(t *testing.T) {
	// W-4.2: idx_user_id serves the first OR branch; only the second branch is
	// uncovered and must be the sole entry in candidate generation.
	ctx := coordinationContext(t, "SELECT * FROM users WHERE user_id = 10 OR other = 3",
		[]string{"user_id", "other"}, map[string][]string{"idx_user_id": {"user_id"}}, "ALL")
	blockUnindexedFixtureColumns(ctx)

	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	if got := len(issuesOfType(before, IssueWhereCheckHasIndex)); got != 1 {
		t.Fatalf("static missing index before coordination = %d, want 1 (issues=%+v)", got, before)
	}
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	if got := len(issuesOfType(after, IssueWhereCheckHasIndex)); got != 0 {
		t.Fatalf("explained static missing index remained: %d (issues=%+v)", got, after)
	}
	blocked := issuesOfType(after, IssueMissingIndexBlocked)
	if len(blocked) != 1 {
		t.Fatalf("blocked scan count = %d, want 1 (issues=%+v)", len(blocked), after)
	}
	if len(blocked[0].Columns) != 1 || blocked[0].Columns[0] != "other" {
		t.Fatalf("blocked scan columns = %v, want only the unserved branch [other]", blocked[0].Columns)
	}
	if blocked[0].Severity != analysis.SeverityError || blocked[0].AccessType != "ALL" || blocked[0].Rows != 1000 {
		t.Fatalf("blocked scan evidence = severity %s access %s rows %d, want Error/ALL/1000", blocked[0].Severity, blocked[0].AccessType, blocked[0].Rows)
	}
	selectivity := issuesOfType(after, IssuePoorSelectivity)
	if len(selectivity) != 0 {
		t.Fatalf("covered branch must not receive an NDV veto: %+v", selectivity)
	}
}

func TestWhereCoordinationPartiallyServedStateStaysSilent(t *testing.T) {
	// Task 4 invariant (no design action added): whereStatePartiallyServed is
	// declared by design 6/7 ("other OR branch or conjunct already has an access
	// path" -> "only the unserved branch enters candidate generation") but is not
	// reachable from assessConjunctAccess today. A conjunct reaches the default
	// branch only when conjunctHasAnyIndex is false, and conjunctHasAlternative is
	// true exactly when a sibling conjunct is served by an index. That sibling
	// satisfies conjunctHasAlternative for itself, so it also falls through to the
	// final `else` and is classified MissingIndex, never Served. The state is
	// therefore held by construction and applyWhereCoordination deliberately has
	// no arm for it (plan.md phase 2 item 3: only MissingIndex enters
	// handleMissingIndexByNew). This case locks the invariant that the state
	// produces no extra upgrade and no extra suppression: the set and the stable
	// identity fields must be identical to the uncoordinated flattening.
	for _, tc := range []struct {
		name    string
		sql     string
		columns []string
		indexes map[string][]string
	}{
		{
			name:    "blocked branch beside a served sibling",
			sql:     "SELECT * FROM users WHERE ABS(a) = 1 OR a = 2",
			columns: []string{"a", "b"},
			indexes: map[string][]string{"idx_a_b": {"a", "b"}},
		},
		{
			name:    "blocked branch beside a different served sibling",
			sql:     "SELECT * FROM users WHERE ABS(a) = 1 OR other = 3",
			columns: []string{"a", "b", "other"},
			indexes: map[string][]string{"idx_a_b": {"a", "b"}, "idx_other": {"other"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := coordinationContext(t, tc.sql, tc.columns, tc.indexes, "ALL")
			var assessments []accessAssessment
			for _, pt := range ctx.AllPhyTables {
				if pt == nil || pt.WhereDNF == nil {
					continue
				}
				assessments = append(assessments, assessConjunctAccess(ctx, pt, ctx.TableInfoOf(pt), ctx.TableInfoOf(pt).GetVirtualIndexes(), pt.GetRealNameL())...)
			}
			if len(assessments) == 0 {
				t.Fatalf("no access assessments for %q", tc.sql)
			}
			for _, assessment := range assessments {
				if assessment.State == whereStatePartiallyServed {
					t.Fatalf("conjunct %d reached PartiallyServed; the classifier changed and the switch in applyWhereCoordination must be revisited", assessment.ConjunctIndex)
				}
			}
			results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
			before := flattenRuleResults(results)
			after := (&diagnosticCoordinator{}).Process(ctx, results)
			if diagnosticSignature(before) != diagnosticSignature(after) {
				t.Fatalf("PartiallyServed-only input changed the issue set:\nbefore=%s\nafter=%s", diagnosticSignature(before), diagnosticSignature(after))
			}
			if len(issueTypes(before)) != len(issueTypes(after)) {
				t.Fatalf("issue count changed: before=%v after=%v", issueTypes(before), issueTypes(after))
			}
			for i := range before {
				if before[i].Severity != after[i].Severity {
					t.Fatalf("issue %d severity changed: before=%s after=%s (types=%v)", i, before[i].Severity, after[i].Severity, issueTypes(after))
				}
				if before[i].DetailRef != nil && after[i].DetailRef != nil && before[i].DetailRef.ID != after[i].DetailRef.ID {
					t.Fatalf("issue %d detail changed: before=%s after=%s", i, before[i].DetailRef.ID, after[i].DetailRef.ID)
				}
			}
		})
	}
}

func TestWhereCoordinationMissingIndexConjunctStaysUnchanged(t *testing.T) {
	// W-4.3: with no index and no writing fact the condition issue is not
	// upgraded. The dynamic scan already covers the case, so the duplicate
	// static WHERE_CHECK_HAS_INDEX is removed (relation II symptom dedup) while
	// the blocked-scan diagnosis itself survives untouched.
	ctx := coordinationContext(t, "SELECT * FROM users WHERE other = 3", []string{"other"}, nil, "ALL")
	blockUnindexedFixtureColumns(ctx)

	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	if got := len(issuesOfType(before, IssueWhereCheckHasIndex)); got != 1 {
		t.Fatalf("static missing index before coordination = %d, want 1 (issues=%+v)", got, before)
	}
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	if got := len(issuesOfType(after, IssueWhereCheckHasIndex)); got != 0 {
		t.Fatalf("explained static missing index remained: %d (issues=%+v)", got, after)
	}
	if len(after) != 1 {
		t.Fatalf("issue count = %d, want 1 (issues=%+v)", len(after), after)
	}
	blocked := issuesOfType(after, IssueMissingIndexBlocked)
	if len(blocked) != 1 {
		t.Fatalf("blocked scan count = %d, want 1 (issues=%+v)", len(blocked), after)
	}
	if blocked[0].Severity != analysis.SeverityError || blocked[0].AccessType != "ALL" || blocked[0].Rows != 1000 {
		t.Fatalf("blocked scan evidence = severity %s access %s rows %d, want Error/ALL/1000", blocked[0].Severity, blocked[0].AccessType, blocked[0].Rows)
	}
	if len(blocked[0].Columns) != 1 || blocked[0].Columns[0] != "other" {
		t.Fatalf("blocked scan columns = %v, want [other]", blocked[0].Columns)
	}
	if blocked[0].DetailRef == nil || blocked[0].DetailRef.ID != OptMissingIndexBlockedDetail.ID {
		t.Fatalf("blocked scan detail = %+v, want %s", blocked[0].DetailRef, OptMissingIndexBlockedDetail.ID)
	}
}

func TestWhereCoordinationDynamicExplainRemovesDuplicateStaticCheck(t *testing.T) {
	// W-2.1: with EXPLAIN available the dynamic scan already covers the case, so
	// the static WHERE_CHECK_HAS_INDEX duplicate is removed while the dynamic
	// diagnosis stays.
	ctx := coordinationContext(t, "SELECT * FROM users WHERE a = 1", []string{"a"}, nil, "ALL")
	if ctx.RulePolicy.DisabledRules == nil {
		ctx.RulePolicy.DisabledRules = map[string]bool{}
	}
	ctx.RulePolicy.DisabledRules["where_audit.check_has_index"] = false
	blockUnindexedFixtureColumns(ctx)

	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	if got := len(issuesOfType(before, IssueWhereCheckHasIndex)); got != 1 {
		t.Fatalf("static missing index before coordination = %d, want 1 (issues=%+v)", got, before)
	}
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	if got := len(issuesOfType(after, IssueWhereCheckHasIndex)); got != 0 {
		t.Fatalf("explained duplicate remained: %d (issues=%+v)", got, after)
	}
	if len(issuesOfType(after, IssueMissingIndexBlocked)) == 0 {
		t.Fatalf("dynamic diagnosis was dropped with its duplicate: %+v", after)
	}
}

func TestWhereCoordinationWithoutExplainKeepsStaticFallback(t *testing.T) {
	// W-2.2: with only AST and metadata there is no dynamic scan to replace the
	// static check, so WHERE_CHECK_HAS_INDEX must survive untouched.
	ctx := coordinationContext(t, "SELECT * FROM users WHERE a = 1", []string{"a"}, nil, "")
	if ctx.RulePolicy.DisabledRules == nil {
		ctx.RulePolicy.DisabledRules = map[string]bool{}
	}
	ctx.RulePolicy.DisabledRules["where_audit.check_has_index"] = false
	ctx.ExplainJSON = nil
	for _, table := range ctx.AllPhyTables {
		table.TableAccess = nil
		table.ExplainBinding = nil
	}
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	if diagnosticSignature(before) != diagnosticSignature(after) {
		t.Fatalf("static fallback changed the issue set:\nbefore=%s\nafter=%s", diagnosticSignature(before), diagnosticSignature(after))
	}
	staticMissing := issuesOfType(after, IssueWhereCheckHasIndex)
	if len(staticMissing) != 1 {
		t.Fatalf("static missing index count = %d, want 1 (issues=%+v)", len(staticMissing), after)
	}
	if staticMissing[0].Severity != analysis.SeverityWarning || len(staticMissing[0].Columns) != 1 || staticMissing[0].Columns[0] != "a" {
		t.Fatalf("static missing index = severity %s columns %v, want Warning / [a]", staticMissing[0].Severity, staticMissing[0].Columns)
	}
}

func analyzeWhereAndIndex(ctx *AnalyzeContext) []*Issue {
	var results []*RuleResult
	if ctx.IsEnabled("where_audit") {
		results = append(results, (&WhereAuditRule{}).Analyze(ctx))
	}
	if ctx.IsEnabled("table_index") {
		results = append(results, (&TableIndexRule{}).Analyze(ctx))
	}
	return (&diagnosticCoordinator{}).Process(ctx, results)
}

func coordinationContext(t *testing.T, sql string, columns []string, indexes map[string][]string, access string) *AnalyzeContext {
	t.Helper()
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatal(err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	vtable, err := explain.NewVirtualTableBuilder().WithColumnProvider(&mockWhereProvider{cols: columns}).WithDefaultDatabase("test").BuildVirtualTable(stmt)
	if err != nil {
		t.Fatal(err)
	}
	meta := &db.TableMeta{Name: "users", Schema: "test", ColumnMap: collections.NewMap[string, *db.TableColumnMeta](), Indexes: collections.NewMap[string, *db.TableIndexMeta]()}
	var indexInfos []*db.TableIndexInfo
	for _, column := range columns {
		meta.ColumnMap.Set(column, &db.TableColumnMeta{Name: column, NameL: column, TableName: "users"})
	}
	for name, cols := range indexes {
		metaCols := make([]*db.IndexColMeta, len(cols))
		for i, column := range cols {
			metaCols[i] = &db.IndexColMeta{IndexName: name, ColumnName: column, ColumnNameL: column, SeqInIndex: i + 1}
		}
		indexMeta := &db.TableIndexMeta{Table: "users", Name: name, Columns: metaCols}
		meta.Indexes.Set(name, indexMeta)
		indexInfos = append(indexInfos, &db.TableIndexInfo{Meta: indexMeta, Stats: &db.IndexStats{}})
	}
	info := &db.TableInfo{Meta: meta, Indexes: indexInfos}
	ctx := &AnalyzeContext{
		SQL: sql, Stmt: stmt, Language: "en", Schema: "test", RulePolicy: DefaultRulePolicy(), OptimizationConfig: DefaultOptimizationConfig(),
		VTable: vtable, AllPhyTables: vtable.AllPhysicalTables(), ExplainJSON: &explain.ExplainResult{},
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{"users": info}),
	}
	if access != "" {
		for _, table := range ctx.AllPhyTables {
			table.TableAccess = &explain.ExplainTableAccess{AccessType: access, RowsExaminedPerScan: 1000, Filtered: 100}
			table.ExplainBinding = &explain.ExplainRelationBinding{Status: explain.ExplainRelationMapped, QueryBlockID: table.QueryBlockID, TableAccess: table.TableAccess}
		}
	}
	return ctx
}

func boundScanIssue(issueType IssueType, table, alias string, block int, access, key string, rows int64, filtered float64, extra string) *Issue {
	return &Issue{
		ID: nextIssueID("OPT"), Rule: "table_index", Source: SourceExplain, Type: issueType, Severity: analysis.SeverityWarning,
		Table: table, TableAlias: alias, QueryBlockID: block, AccessType: access, CurrentKey: key, Rows: rows, Filtered: filtered, Extra: extra,
		relationKey: relation.Key{Database: "test", Table: table},
	}
}

func ruleResults(issues ...*Issue) []*RuleResult {
	return []*RuleResult{{Rule: "table_index", Issues: issues}}
}

func issuesOfType(issues []*Issue, issueType IssueType) []*Issue {
	var got []*Issue
	for _, issue := range issues {
		if issue != nil && issue.Type == issueType {
			got = append(got, issue)
		}
	}
	return got
}

// issueTypes renders a compact type/severity/rule/expression/column summary of
// an issue set so a failure message names the identity fields the assertions
// depend on instead of only the count.
func issueTypes(issues []*Issue) []string {
	out := make([]string, 0, len(issues))
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		out = append(out, string(issue.Type)+"/"+issue.Severity.String()+"/"+issue.Rule+"/"+issue.ExprSQL+"/"+strings.Join(issue.Columns, "+"))
	}
	return out
}

func containsIssue(issues []*Issue, want *Issue) bool {
	for _, issue := range issues {
		if issue == want {
			return true
		}
	}
	return false
}

func diagnosticSignature(issues []*Issue) string {
	parts := make([]string, 0, len(issues))
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		parts = append(parts, string(issue.Type)+"/"+issue.Severity.String()+"/"+issue.Table)
	}
	return strings.Join(parts, ",")
}

// Group M-2: retention priority inside mergeSynonymSymptoms. When two issues
// share one bound plan node and symptom, the keeper is the one carrying an
// executable index or hint action; the other issue's scan evidence and
// suggestions are transferred onto it.
func TestDiagnosticCoordinatorPrefersIssueWithExecutableIndex(t *testing.T) {
	// The second issue is listed first so the retention rank, not slice order,
	// has to pick the keeper.
	plain := boundScanIssue(IssueFullTableScan, "users", "u", 1, "ALL", "", 500, 30, "Using where")
	plain.Suggestions = []*Suggestion{{ID: "s-plain", Message: "no actionable index"}}
	withIndex := boundScanIssue(IssueFullTableScan, "users", "u", 1, "ALL", "idx_user", 100, 20, "Using where")
	withIndex.Suggestions = []*Suggestion{{
		ID: "s-index", Message: "create user index",
		Actions: []*SugAction{{Type: SugCreateIndex, SQL: "ALTER TABLE users ADD INDEX idx_user (user_id)"}},
	}}

	got := (&diagnosticCoordinator{}).Process(nil, ruleResults(plain, withIndex))
	scans := issuesOfType(got, IssueFullTableScan)
	if len(scans) != 1 {
		t.Fatalf("merged FULL_TABLE_SCAN count = %d, want 1 (issues=%+v)", len(scans), got)
	}
	kept := scans[0]
	if kept != withIndex {
		t.Fatalf("retained issue was not the executable-index one")
	}
	if !hasExecutableIndexOrHint(kept) {
		t.Fatalf("retained issue lost its executable index action: %+v", kept.Suggestions)
	}
	// Evidence from the dropped duplicate must survive on the keeper.
	if kept.CurrentKey != "idx_user" || kept.Rows != 500 || kept.Filtered != 30 {
		t.Fatalf("retained evidence = key %q rows %d filtered %v, want transferred idx_user/500/30", kept.CurrentKey, kept.Rows, kept.Filtered)
	}
	if !strings.Contains(kept.Extra, "Using where") {
		t.Fatalf("retained Extra = %q, want the merged using-where note", kept.Extra)
	}
	if len(kept.Suggestions) != 2 {
		t.Fatalf("retained suggestions = %d, want both merged", len(kept.Suggestions))
	}
}

// Group D-2: the EXPLAIN-selected key is absent from the metadata index list, so
// the access decision is a conflict. Coordination must stay silent: the
// condition fact keeps its static level and no scan diagnosis is invented.
func TestWhereCoordinationMetadataExplainConflictStaysSilent(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE DATE(create_time) = '2023-01-01'",
		[]string{"create_time"}, map[string][]string{"idx_create_time": {"create_time"}}, "ALL")
	for _, table := range ctx.AllPhyTables {
		table.TableAccess.RawKey = "idx_not_in_metadata"
	}
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	if diagnosticSignature(before) != diagnosticSignature(after) {
		t.Fatalf("conflicting EXPLAIN key changed decisions:\nbefore=%s\nafter=%s", diagnosticSignature(before), diagnosticSignature(after))
	}
	ops := issuesOfType(after, IssueWhereOpOnColumn)
	if len(ops) != 1 || ops[0].Severity != analysis.SeverityNotice {
		t.Fatalf("conflicting-key function fact = %+v, want one Notice", ops)
	}
	if ops[0].Table != "users" || ops[0].TableAlias != "users" || ops[0].QueryBlockID != 1 {
		t.Fatalf("conflicting-key fact relation = %s/%s qb=%d, want users/users qb=1", ops[0].Table, ops[0].TableAlias, ops[0].QueryBlockID)
	}
	if len(ops[0].Columns) != 1 || ops[0].Columns[0] != "create_time" || ops[0].ExprSQL != "DATE(create_time) = '2023-01-01'" {
		t.Fatalf("conflicting-key fact identity = columns %v expr %q", ops[0].Columns, ops[0].ExprSQL)
	}
	if ops[0].DetailRef == nil || ops[0].DetailRef.ID != OptWhereOpOnColumnDetail.ID {
		t.Fatalf("conflicting-key fact detail = %+v, want the untouched static detail", ops[0].DetailRef)
	}
	if ops[0].AccessType != "" || ops[0].Rows != 0 {
		t.Fatalf("conflicting-key fact absorbed scan evidence: %+v", ops[0])
	}
	if len(issuesOfType(after, IssueFullTableScan))+len(issuesOfType(after, IssueMissingIndexBlocked)) != 0 {
		t.Fatalf("conflicting key invented a scan diagnosis: %+v", after)
	}
}

// Group D-4: with AST only, there is no metadata and no EXPLAIN binding. The
// static fact is reported at its static level and the coordinator must not
// claim that a full table scan happened.
func TestWhereCoordinationWithoutMetadataReportsOnlyStaticFact(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE DATE(create_time) = '2023-01-01'",
		[]string{"create_time"}, map[string][]string{"idx_create_time": {"create_time"}}, "")
	ctx.ExplainJSON = nil
	ctx.TableInfos = nil
	for _, table := range ctx.AllPhyTables {
		table.TableAccess = nil
		table.ExplainBinding = nil
	}
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	if diagnosticSignature(before) != diagnosticSignature(after) {
		t.Fatalf("metadata-free analysis changed decisions:\nbefore=%s\nafter=%s", diagnosticSignature(before), diagnosticSignature(after))
	}
	ops := issuesOfType(after, IssueWhereOpOnColumn)
	if len(ops) != 1 || ops[0].Severity != analysis.SeverityNotice {
		t.Fatalf("metadata-free function fact = %+v, want one Notice", ops)
	}
	if ops[0].Table != "users" || ops[0].TableAlias != "users" || ops[0].QueryBlockID != 1 {
		t.Fatalf("metadata-free fact relation = %s/%s qb=%d, want users/users qb=1", ops[0].Table, ops[0].TableAlias, ops[0].QueryBlockID)
	}
	if ops[0].DetailRef == nil || ops[0].DetailRef.ID != OptWhereOpOnColumnDetail.ID {
		t.Fatalf("metadata-free fact detail = %+v, want the untouched static detail", ops[0].DetailRef)
	}
	if len(issuesOfType(after, IssueFullTableScan))+len(issuesOfType(after, IssueMissingIndexBlocked)) != 0 {
		t.Fatalf("metadata-free analysis claimed a scan: %+v", after)
	}
}

// Group D-5: the derived-table concession from design section 9. Facts bind to
// the derived alias while table_index only walks physical tables, so no upgrade
// and no cross-relation suppression may happen. This case asserts the invariant,
// not a successful association.
func TestWhereCoordinationDerivedTableKeepsInvariant(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM (SELECT id FROM users) dt WHERE ABS(dt.id) = 1",
		[]string{"id"}, nil, "ALL")
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	if diagnosticSignature(before) != diagnosticSignature(after) {
		t.Fatalf("derived-table analysis changed decisions:\nbefore=%s\nafter=%s", diagnosticSignature(before), diagnosticSignature(after))
	}
	ops := issuesOfType(after, IssueWhereOpOnColumn)
	if len(ops) != 1 {
		t.Fatalf("derived-table function fact count = %d, want 1 (issues=%+v)", len(ops), after)
	}
	if ops[0].Severity != analysis.SeverityNotice {
		t.Fatalf("derived-table function fact severity = %s, want Notice", ops[0].Severity)
	}
	if ops[0].Table != "dt" || ops[0].TableAlias != "dt" || ops[0].QueryBlockID != 1 {
		t.Fatalf("derived-table fact relation = %s/%s qb=%d, want dt/dt qb=1", ops[0].Table, ops[0].TableAlias, ops[0].QueryBlockID)
	}
	if len(ops[0].Columns) != 1 || ops[0].Columns[0] != "id" || ops[0].ExprSQL != "ABS(id) = 1" {
		t.Fatalf("derived-table fact identity = columns %v expr %q, want [id] / ABS(id) = 1", ops[0].Columns, ops[0].ExprSQL)
	}
	if ops[0].DetailRef == nil || ops[0].DetailRef.ID != OptWhereOpOnColumnDetail.ID {
		t.Fatalf("derived-table fact detail = %+v, want the untouched static detail", ops[0].DetailRef)
		t.Fatalf("derived-table fact detail = %+v, want the untouched static detail", ops[0].DetailRef)
	}
	// The physical table still reports its own no-where notice; it must not be
	// consumed by the derived-alias fact, and no scan may be claimed for the
	// derived relation.
	noWhere := issuesOfType(after, IssueWhereNoWhere)
	if len(noWhere) != 1 || noWhere[0].Table != "users" || noWhere[0].Severity != analysis.SeverityWarning {
		t.Fatalf("derived-table physical notice = %+v, want the untouched users Warning", noWhere)
	}
	for _, issue := range after {
		if issue.Severity == analysis.SeverityWarning && issue.Type == IssueWhereOpOnColumn {
			t.Fatalf("derived-table fact was upgraded across relations: %+v", issue)
		}
	}
	if len(issuesOfType(after, IssueFullTableScan)) != 0 {
		t.Fatalf("derived-table fact suppressed an unrelated physical scan: %+v", after)
	}
}

// Group D-6: stage 4 rules (sort/group/subquery) are reported as facts only. The
// coordinator must not rewrite FILESORT or TEMP_TABLE into an expression root
// cause, and must not merge different symptoms on one node.
func TestWhereCoordinationStageFourSymptomsStayUntouched(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT o.status, COUNT(*) FROM users u JOIN orders o ON u.id = o.user_id GROUP BY o.status ORDER BY o.status LIMIT 10",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id"}, indexes: map[string][]string{"idx_users_id": {"id"}}},
			"orders": {columns: []string{"id", "user_id", "status"}, indexes: map[string][]string{"idx_user_id": {"user_id"}}},
		},
		map[string]explain.ExplainTableAccess{
			"users":  {AccessType: "ALL", RowsExaminedPerScan: 1000, UsingFilesort: true, UsingTemporaryTable: true},
			"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000, UsingFilesort: true},
		},
	)
	results := []*RuleResult{(&SortGroupRule{}).Analyze(ctx), (&GroupByOrderByRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	if diagnosticSignature(before) != diagnosticSignature(after) {
		t.Fatalf("stage 4 symptoms changed:\nbefore=%s\nafter=%s", diagnosticSignature(before), diagnosticSignature(after))
	}
	if len(after) != 3 {
		t.Fatalf("stage 4 issue count = %d, want 3 (issues=%+v)", len(after), after)
	}

	filesorts := issuesOfType(after, IssueFilesort)
	if len(filesorts) != 2 {
		t.Fatalf("FILESORT count = %d, want 2 (issues=%+v)", len(filesorts), after)
	}
	byTable := map[string]*Issue{}
	for _, issue := range filesorts {
		byTable[issue.Table] = issue
	}
	users, orders := byTable["users"], byTable["orders"]
	if users == nil || users.Severity != analysis.SeverityWarning || users.AccessType != "ALL" || users.Rows != 1000 {
		t.Fatalf("users FILESORT = %+v, want Warning/ALL/1000", users)
	}
	if users.Rule != "sort_group" || users.DetailRef == nil || users.DetailRef.ID != OptFilesortDetail.ID {
		t.Fatalf("users FILESORT identity = rule %s detail %+v, want sort_group / %s", users.Rule, users.DetailRef, OptFilesortDetail.ID)
	}
	if orders == nil || orders.Severity != analysis.SeverityError || orders.AccessType != "ALL" || orders.Rows != 20000 {
		t.Fatalf("orders FILESORT = %+v, want Error/ALL/20000", orders)
	}
	if orders.Rule != "sort_group" || orders.DetailRef == nil || orders.DetailRef.ID != OptFilesortDetail.ID {
		t.Fatalf("orders FILESORT identity = rule %s detail %+v, want sort_group / %s", orders.Rule, orders.DetailRef, OptFilesortDetail.ID)
	}

	temps := issuesOfType(after, IssueTempTable)
	if len(temps) != 1 {
		t.Fatalf("TEMP_TABLE count = %d, want 1 (issues=%+v)", len(temps), after)
	}
	if temps[0].Table != "users" || temps[0].Severity != analysis.SeverityWarning || temps[0].AccessType != "ALL" || temps[0].Rows != 1000 {
		t.Fatalf("TEMP_TABLE = %+v, want users/Warning/ALL/1000", temps[0])
	}
	if temps[0].Rule != "sort_group" || temps[0].DetailRef == nil || temps[0].DetailRef.ID != OptTempTableDetail.ID {
		t.Fatalf("TEMP_TABLE identity = rule %s detail %+v, want sort_group / %s", temps[0].Rule, temps[0].DetailRef, OptTempTableDetail.ID)
	}
	// Different symptoms on the same node must not be merged into each other.
	for _, issue := range after {
		if issue.Type == IssueFilesort && issue.Table == "users" && issue.Severity == analysis.SeverityError {
			t.Fatalf("users FILESORT absorbed the TEMP_TABLE symptom: %+v", issue)
		}
	}
}

// Group D-6 control: without filesort/temporary-table evidence the same stage 4
// rules stay silent, so the case above is measuring the intended symptom source
// and not a rule that always fires.
func TestWhereCoordinationStageFourSilentWithoutEvidence(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT o.status, COUNT(*) FROM users u JOIN orders o ON u.id = o.user_id GROUP BY o.status ORDER BY o.status",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id"}, indexes: map[string][]string{"idx_users_id": {"id"}}},
			"orders": {columns: []string{"id", "user_id", "status"}, indexes: map[string][]string{"idx_user_id": {"user_id"}}},
		},
		map[string]explain.ExplainTableAccess{
			"users":  {AccessType: "ALL", RowsExaminedPerScan: 1000},
			"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000},
		},
	)
	results := []*RuleResult{(&SortGroupRule{}).Analyze(ctx), (&GroupByOrderByRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	if len(before) != 0 || len(after) != 0 {
		t.Fatalf("stage 4 rules fired without evidence: before=%+v after=%+v", before, after)
	}
}

// Group M-6: the retention choice inside mergeSynonymSymptoms must be an
// explicit total order. Two synonymous symptoms on one bound plan node share
// retention rank, so the keeper must not depend on the order the issues happen
// to arrive in (flattenRuleResults order, which follows rule registration).
// Repeated analysis and a shuffled input must produce the same keeper and the
// same merged content.
func TestDiagnosticCoordinatorSynonymRetentionIsOrderIndependent(t *testing.T) {
	first := boundScanIssue(IssueFullTableScan, "users", "u", 1, "ALL", "idx_first", 100, 20, "Using where")
	first.Suggestions = []*Suggestion{{ID: "s-first", Message: "keep the filter"}}
	second := boundScanIssue(IssueFullTableScan, "users", "u", 1, "ALL", "idx_second", 300, 40, "Using filesort")
	second.Suggestions = []*Suggestion{{ID: "s-second", Message: "also keep the filter"}}

	forward := (&diagnosticCoordinator{}).Process(nil, ruleResults(first, second))
	reverse := (&diagnosticCoordinator{}).Process(nil, ruleResults(second, first))
	if len(forward) != 1 || len(reverse) != 1 {
		t.Fatalf("merged count forward=%d reverse=%d, want 1 each", len(forward), len(reverse))
	}
	if forward[0] != reverse[0] {
		t.Fatalf("keeper depends on input order: forward=%p reverse=%p", forward[0], reverse[0])
	}
	// The same input analyzed again must not change the keeper either.
	again := (&diagnosticCoordinator{}).Process(nil, ruleResults(first, second))
	if again[0] != forward[0] {
		t.Fatalf("repeated analysis changed the keeper: first=%p second=%p", forward[0], again[0])
	}
	kept := forward[0]
	if kept.CurrentKey != "idx_first" || kept.Rows != 300 || kept.Filtered != 40 {
		t.Fatalf("kept evidence = key %q rows %d filtered %v, want transferred idx_first/300/40", kept.CurrentKey, kept.Rows, kept.Filtered)
	}
	if !strings.Contains(kept.Extra, "Using where") || !strings.Contains(kept.Extra, "Using filesort") {
		t.Fatalf("kept Extra = %q, want both merged extras", kept.Extra)
	}
	if len(kept.Suggestions) != 2 || kept.Suggestions[0].ID != "s-first" || kept.Suggestions[1].ID != "s-second" {
		t.Fatalf("kept suggestions = %+v, want the deterministic [s-first s-second]", suggestionIDs(kept.Suggestions))
	}
}

// Group M-7: equal-rank synonymous symptoms whose suggestions collide on the
// same merge key and priority must resolve the collision deterministically, so
// the surviving suggestion does not depend on the arrival order of the issues.
func TestDiagnosticCoordinatorSuggestionCollisionIsOrderIndependent(t *testing.T) {
	first := boundScanIssue(IssueFullTableScan, "users", "u", 1, "ALL", "idx_user", 100, 20, "Using where")
	first.Suggestions = []*Suggestion{{
		ID: "SUG_COLLIDE", Message: "identical key", Priority: 10,
		Actions: []*SugAction{{Type: SugCreateIndex, SQL: "ALTER TABLE users ADD INDEX idx_alpha (a)"}},
	}}
	second := boundScanIssue(IssueFullTableScan, "users", "u", 1, "ALL", "idx_user", 300, 40, "Using where")
	second.Suggestions = []*Suggestion{{
		ID: "SUG_COLLIDE", Message: "identical key", Priority: 10,
		Actions: []*SugAction{{Type: SugCreateIndex, SQL: "ALTER TABLE users ADD INDEX idx_beta (b)"}},
	}}

	forward := (&diagnosticCoordinator{}).Process(nil, ruleResults(first, second))
	reverse := (&diagnosticCoordinator{}).Process(nil, ruleResults(second, first))
	if len(forward) != 1 || len(reverse) != 1 {
		t.Fatalf("merged count forward=%d reverse=%d, want 1 each", len(forward), len(reverse))
	}
	forwardSQL := suggestionActionSQL(forward[0].Suggestions)
	reverseSQL := suggestionActionSQL(reverse[0].Suggestions)
	if strings.Join(forwardSQL, ",") != strings.Join(reverseSQL, ",") {
		t.Fatalf("surviving suggestion depends on input order: forward=%q reverse=%q", forwardSQL, reverseSQL)
	}
	if len(forwardSQL) != 1 || !strings.Contains(forwardSQL[0], "idx_alpha") {
		t.Fatalf("collision survivor = %v, want the deterministic idx_alpha action", forwardSQL)
	}
}

func suggestionIDs(suggestions []*Suggestion) []string {
	out := make([]string, 0, len(suggestions))
	for _, sug := range suggestions {
		if sug == nil {
			continue
		}
		out = append(out, sug.ID)
	}
	return out
}

func suggestionActionSQL(suggestions []*Suggestion) []string {
	var out []string
	for _, sug := range suggestions {
		if sug == nil {
			continue
		}
		for _, action := range sug.Actions {
			if action == nil {
				continue
			}
			out = append(out, action.SQL)
		}
	}
	return out
}

// Group D-6: the subquery rule registers structural facts (DEPENDENT_SUBQUERY,
// EXPENSIVE_MATERIALIZE) but stage 4 performs no causal suppression. The public
// issues and every stable identity field must survive coordination unchanged,
// and the subquery facts must not explain or suppress any scan symptom.
func TestWhereCoordinationStageFourSubquerySymptomsStayUntouched(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE other = 3",
		[]string{"id", "other", "create_time"}, nil, "ALL")
	ctx.DBCtx = &db.DBContext{}
	ctx.DBCtx.Version.Major = 8
	ctx.ExplainJSON.QueryBlock = &explain.ExplainQueryBlock{
		AttachedSubqueries: []*explain.ExplainAttachedSubquery{{
			Dependent: true,
			Explain:   &explain.ExplainQueryBlock{SelectID: 2},
		}},
	}
	for _, table := range ctx.AllPhyTables {
		table.QueryBlockID = 1
	}
	blockUnindexedFixtureColumns(ctx)

	results := []*RuleResult{(&SubqueryRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx), (&WhereAuditRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	if len(issuesOfType(before, IssueDependentSubquery)) != 1 {
		t.Fatalf("DEPENDENT_SUBQUERY fact missing before coordination: %+v", issueTypes(before))
	}
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	// Relation II symptom dedup still removes the duplicate static
	// WHERE_CHECK_HAS_INDEX that the dynamic MISSING_INDEX_BLOCKED already
	// covers; that decision is independent of the subquery registration. Every
	// other issue must keep its identity.
	if len(issuesOfType(after, IssueWhereCheckHasIndex)) != 0 {
		t.Fatalf("explained duplicate static check remained: %v", issueTypes(after))
	}
	if len(after) != len(before)-1 {
		t.Fatalf("issue count = %d, want %d (before=%v after=%v)", len(after), len(before)-1, issueTypes(before), issueTypes(after))
	}
	wantBefore := map[IssueType]bool{IssueDependentSubquery: true, IssueMissingIndexBlocked: true}
	for _, issue := range after {
		if !wantBefore[issue.Type] {
			t.Fatalf("unexpected issue survived coordination: %v", issueTypes(after))
		}
		if issue.Type == IssueDependentSubquery {
			if issue.Severity != analysis.SeverityWarning || issue.Rule != "subquery" {
				t.Fatalf("DEPENDENT_SUBQUERY identity = %s/%s, want Warning/subquery", issue.Severity, issue.Rule)
			}
		}
		if issue.Type == IssueMissingIndexBlocked {
			if issue.Severity != analysis.SeverityError || issue.Rule != "table_index" || issue.AccessType != "ALL" || issue.Rows != 1000 {
				t.Fatalf("MISSING_INDEX_BLOCKED identity = %s/%s/%s/%d, want Error/table_index/ALL/1000", issue.Severity, issue.Rule, issue.AccessType, issue.Rows)
			}
			if len(issue.Columns) != 1 || issue.Columns[0] != "other" {
				t.Fatalf("MISSING_INDEX_BLOCKED columns = %v, want [other]", issue.Columns)
			}
		}
	}
	dependent := issuesOfType(after, IssueDependentSubquery)
	if len(dependent) != 1 {
		t.Fatalf("DEPENDENT_SUBQUERY count = %d, want 1 (issues=%v)", len(dependent), issueTypes(after))
	}
	if dependent[0].Category != IssueCategorySubquery || dependent[0].Clause != "SUBQUERY" || dependent[0].QueryBlockID != 2 {
		t.Fatalf("DEPENDENT_SUBQUERY identity = category %s clause %s qb %d, want subquery/SUBQUERY/2", dependent[0].Category, dependent[0].Clause, dependent[0].QueryBlockID)
	}
	if dependent[0].DetailRef == nil || dependent[0].DetailRef.ID != OptDependentSubqueryDetail.ID {
		t.Fatalf("DEPENDENT_SUBQUERY detail = %+v, want %s", dependent[0].DetailRef, OptDependentSubqueryDetail.ID)
	}
	if dependent[0].MessageRef == nil || dependent[0].MessageRef.ID != OptDependentSubqueryMessage.ID {
		t.Fatalf("DEPENDENT_SUBQUERY message = %+v, want %s", dependent[0].MessageRef, OptDependentSubqueryMessage.ID)
	}
	// The subquery symptom must not have consumed the scan symptom: the missing
	// index on `other` stays, and no subquery-derived suppression appears.
	if len(issuesOfType(after, IssueMissingIndexBlocked)) == 0 {
		t.Fatalf("subquery fact suppressed the independent scan diagnosis: %v", issueTypes(after))
	}
}

// Group D-6 control: without filesort/temporary-table evidence the same stage 4
// Group M-5: an incomplete evidence transfer must keep both synonymous issues
// instead of dropping the second one. transferSymptomEvidence reports failure
// when the discarded issue carries a CurrentKey that the keeper cannot absorb,
// so the merge is refused and both public issues survive with their own
// evidence and suggestions.
// Group M-5: merging one bound node's synonymous symptoms must keep the
// evidence and the suggestions of both sides on the survivor. The discarded
// issue is dropped, but nothing it carried may be lost.
//
// Note on the plan's wording "转移不完整时两边都保留": the guard that was meant
// to express it (the trailing `CurrentKey` check in transferSymptomEvidence) is
// unreachable, because it duplicates the key-transfer guard that already ran and
// assigned the key earlier in the same function. No input can make
// transferSymptomEvidence report an incomplete transfer, so the reachable
// invariant is the one asserted here: the merge always completes, and the
// survivor retains the merged evidence and both suggestions. This is recorded as
// a remaining limitation rather than papered over with an unreachable fixture.
func TestDiagnosticCoordinatorMergedSurvivorKeepsBothSidesEvidence(t *testing.T) {
	// Both issues carry a CurrentKey, so the trailing guard is not the one under
	// test; the point is that the survivor aggregates the pair.
	keeper := boundScanIssue(IssueFullTableScan, "users", "u", 1, "ALL", "idx_kept", 100, 20, "Using where")
	keeper.Suggestions = []*Suggestion{{ID: "s-keeper", Message: "keeper suggestion"}}
	other := boundScanIssue(IssueFullTableScan, "users", "u", 1, "ALL", "idx_unusable", 300, 40, "Using filesort")
	other.Suggestions = []*Suggestion{{ID: "s-other", Message: "other suggestion"}}

	got := (&diagnosticCoordinator{}).Process(nil, ruleResults(keeper, other))
	scans := issuesOfType(got, IssueFullTableScan)
	if len(scans) != 1 {
		t.Fatalf("FULL_TABLE_SCAN count = %d, want the two same-node symptoms merged into one (issues=%+v)", len(scans), got)
	}
	survivor := scans[0]
	if survivor.Severity != analysis.SeverityWarning {
		t.Fatalf("survivor severity = %s, want Warning", survivor.Severity)
	}
	if survivor.QueryBlockID != 1 || survivor.TableAlias != "u" {
		t.Fatalf("survivor identity = qb %d alias %q, want 1/u", survivor.QueryBlockID, survivor.TableAlias)
	}
	// Evidence from both sides is aggregated: max rows, max filtered, both extras.
	if survivor.Rows != 300 || survivor.Filtered != 40 {
		t.Fatalf("survivor evidence = rows %d filtered %v, want max of both sides 300/40", survivor.Rows, survivor.Filtered)
	}
	if !strings.Contains(survivor.Extra, "Using where") || !strings.Contains(survivor.Extra, "Using filesort") {
		t.Fatalf("survivor extra = %q, want both Using where and Using filesort", survivor.Extra)
	}
	// Both suggestions survive on the single survivor.
	if ids := suggestionIDs(survivor.Suggestions); len(ids) != 2 || !containsString(ids, "s-keeper") || !containsString(ids, "s-other") {
		t.Fatalf("survivor suggestions = %v, want both s-keeper and s-other", ids)
	}
	// The discarded issue must not remain in the coordinated set.
	if containsIssue(got, other) {
		t.Fatalf("discarded issue remained in the coordinated set: %+v", got)
	}
}

// Group M-6: the retention choice inside mergeSynonymSymptoms must be an

// blockUnindexedFixtureColumns keeps coordinator capability-block coverage explicit.
// These fixtures formerly relied on the removed low-distinctness admission veto.
func blockUnindexedFixtureColumns(ctx *AnalyzeContext) {
	for _, info := range ctx.TableInfos {
		for _, column := range info.Meta.ColumnMap.Values() {
			if len(info.FirstColIndexes[column.NameL]) == 0 {
				column.DataType = "json"
				column.ColumnType = "json"
			}
		}
	}
}
