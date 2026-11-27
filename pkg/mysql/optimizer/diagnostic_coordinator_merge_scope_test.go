package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

// Group M-6, M-7 and M-9: the merge boundary. Stage 1 may only merge symptoms
// that share one fully bound plan node, so the cases below lock the two ways an
// issue stays out of a group (a different relation and a different plan node)
// and the case where a plan symptom has no dynamic rule at all.

// M-6 cross-relation: two relations in one query block with the same symptom on
// the same access path must stay separate. Both relation key and alias differ, so
// boundPlanNodeKey must not group them.
func TestDiagnosticCoordinatorSynonymDoesNotMergeAcrossRelations(t *testing.T) {
	users := boundScanIssue(IssueFullTableScan, "users", "u", 1, "ALL", "", 1000, 100, "")
	orders := boundScanIssue(IssueFullTableScan, "orders", "o", 1, "ALL", "", 20000, 100, "")
	users.Suggestions = []*Suggestion{{ID: "s-users", Message: "users filter"}}
	orders.Suggestions = []*Suggestion{{ID: "s-orders", Message: "orders filter"}}

	got := (&diagnosticCoordinator{}).Process(nil, ruleResults(users, orders))
	scans := issuesOfType(got, IssueFullTableScan)
	if len(scans) != 2 {
		t.Fatalf("cross-relation scan count = %d, want 2 (issues=%v)", len(scans), issueTypes(got))
	}
	if !containsIssue(got, users) || !containsIssue(got, orders) {
		t.Fatalf("a cross-relation scan was consumed: %+v", got)
	}
	// Neither side may absorb the other's evidence or suggestion.
	for _, scan := range scans {
		wantID := "s-users"
		wantRows := int64(1000)
		if scan.Table == "orders" {
			wantID, wantRows = "s-orders", 20000
		}
		if scan.Rows != wantRows || !containsString(suggestionIDs(scan.Suggestions), wantID) {
			t.Fatalf("%s scan absorbed the other relation's evidence: rows=%d suggestions=%v", scan.Table, scan.Rows, suggestionIDs(scan.Suggestions))
		}
	}
}

// M-7 order independence on distinct relations: because the two symptoms are in
// different groups, reversing the input must leave both the set and the keeper
// pointers identical. This is the counter-case to the same-node merge, which does
// pick a keeper.
func TestDiagnosticCoordinatorCrossRelationMergeIsOrderIndependent(t *testing.T) {
	users := boundScanIssue(IssueFullTableScan, "users", "u", 1, "ALL", "", 1000, 100, "")
	orders := boundScanIssue(IssueFullTableScan, "orders", "o", 1, "ALL", "", 20000, 100, "")

	forward := (&diagnosticCoordinator{}).Process(nil, ruleResults(users, orders))
	reverse := (&diagnosticCoordinator{}).Process(nil, ruleResults(orders, users))
	if len(forward) != 2 || len(reverse) != 2 {
		t.Fatalf("distinct-relation count forward=%d reverse=%d, want 2 each", len(forward), len(reverse))
	}
	// The result keeps the caller's issue order, so compare as a set: the design
	// requires the same issues with the same evidence, not a re-sorted slice. Both
	// inputs are the same two issues, so a differing multiset would mean a merge
	// leaked evidence across relations.
	if !sameMultiset(issueFingerprints(forward), issueFingerprints(reverse)) {
		t.Fatalf("distinct-relation issues are not a permutation of each other:\nforward=%v\nreverse=%v", issueFingerprints(forward), issueFingerprints(reverse))
	}
	if !sameIssueSet(forward, reverse) {
		t.Fatalf("distinct-relation keeper pointers differ:\nforward=%v\nreverse=%v", issueFingerprints(forward), issueFingerprints(reverse))
	}
	for _, want := range []*Issue{users, orders} {
		if !containsIssue(forward, want) || !containsIssue(reverse, want) {
			t.Fatalf("%s was changed by the reversed input", want.Table)
		}
	}
}

// M-9 covering index and index-condition pushdown: a plan symptom that no
// dynamic rule models keeps its own issue. The covering-index case below carries
// no relation key, so it cannot bind to a plan node and must never be pulled into
// the full-scan group that shares its table alias and access path.
func TestDiagnosticCoordinatorCoveringIndexStaysOutOfScanGroup(t *testing.T) {
	covering := &Issue{
		ID: "covering", Rule: "table_index", Type: IssueOptIndexScan, Severity: analysis.SeverityNotice,
		Table: "users", TableAlias: "u", QueryBlockID: 1, AccessType: "index", Extra: "Using index",
	}
	scan := boundScanIssue(IssueFullTableScan, "users", "u", 1, "index", "idx_a", 1000, 100, "Using where")
	scan.Suggestions = []*Suggestion{{ID: "s-scan", Message: "narrow the filter"}}

	got := (&diagnosticCoordinator{}).Process(nil, ruleResults(covering, scan))
	if !containsIssue(got, covering) {
		t.Fatalf("covering-index symptom was merged away: %+v", got)
	}
	if !containsIssue(got, scan) {
		t.Fatalf("index scan symptom was changed: %+v", got)
	}
	if covering.Rows != 0 || len(covering.Suggestions) != 0 {
		t.Fatalf("covering-index symptom absorbed scan evidence: %+v", covering)
	}
	if !containsString(suggestionIDs(scan.Suggestions), "s-scan") {
		t.Fatalf("index scan lost its own suggestion: %v", suggestionIDs(scan.Suggestions))
	}
}

// M-9 covering index with a bound identity: the covering symptom is its own plan
// node because its access path differs from the full scan, so both survive with
// their own evidence even though they share relation, alias and query block.
func TestDiagnosticCoordinatorBoundCoveringIndexDoesNotJoinFullScanGroup(t *testing.T) {
	covering := boundScanIssue(IssueOptIndexScan, "users", "u", 1, "index", "idx_a", 500, 100, "Using where; Using index")
	covering.Severity = analysis.SeverityNotice
	covering.Suggestions = []*Suggestion{{ID: "s-covering", Message: "consider the covering index"}}
	scan := boundScanIssue(IssueFullTableScan, "users", "u", 1, "ALL", "", 20000, 100, "")

	got := (&diagnosticCoordinator{}).Process(nil, ruleResults(covering, scan))
	if !containsIssue(got, covering) || !containsIssue(got, scan) {
		t.Fatalf("covering index was merged into the full-scan group: %v", issueTypes(got))
	}
	if covering.Rows != 500 || !containsString(suggestionIDs(covering.Suggestions), "s-covering") {
		t.Fatalf("covering-index evidence was overwritten: rows=%d suggestions=%v", covering.Rows, suggestionIDs(covering.Suggestions))
	}
}

// M-6 also covers the alias dimension: one physical table under two aliases is
// two plan nodes, so the same symptom on each alias is retained independently.
func TestDiagnosticCoordinatorSameTableAliasesDoNotMergeSymptoms(t *testing.T) {
	first := boundScanIssue(IssueFullTableScan, "users", "u1", 1, "ALL", "", 1000, 100, "")
	first.relationKey = relation.Key{Database: "test", Table: "users"}
	second := boundScanIssue(IssueFullTableScan, "users", "u2", 1, "ALL", "", 1000, 100, "")
	second.relationKey = relation.Key{Database: "test", Table: "users"}

	got := (&diagnosticCoordinator{}).Process(nil, ruleResults(first, second))
	if len(issuesOfType(got, IssueFullTableScan)) != 2 {
		t.Fatalf("same-table aliases were merged: %+v", got)
	}
}

// sameIssueSet reports whether two results carry the same issue pointers. It is
// the order-insensitive companion to containsIssue for cases where the caller's
// slice order is allowed to differ.
func sameIssueSet(left, right []*Issue) bool {
	if len(left) != len(right) {
		return false
	}
	for _, issue := range left {
		if !containsIssue(right, issue) {
			return false
		}
	}
	return true
}

// sameMultiset reports whether two fingerprint lists contain the same entries,
// ignoring order. It is used where the caller's slice order is allowed to differ
// but a differing multiset would mean an issue lost or gained evidence.
func sameMultiset(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	counts := map[string]int{}
	for _, value := range left {
		counts[value]++
	}
	for _, value := range right {
		counts[value]--
	}
	for _, count := range counts {
		if count != 0 {
			return false
		}
	}
	return true
}
