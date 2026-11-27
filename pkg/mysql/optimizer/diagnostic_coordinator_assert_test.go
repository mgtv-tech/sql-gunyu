package optimizer

import (
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

// This file holds the shared assertion helpers specified by
// diagnostic_causality_test_design.md §11.2. They are intentionally thin: each
// one asserts one stable semantic field of the public Issue so a failure names
// the identity the design requires instead of only a count.
//
// No helper constructs an expectation from the current time, a random value or
// map iteration order.

// requireIssue locates the single Issue matching a full identity. A missing
// match and a duplicate match both fail: the design requires every case to
// assert rule, relation, alias, query block and expression, so an ambiguous
// identity must not be accepted silently.
func requireIssue(t *testing.T, issues []*Issue, issueType IssueType, relationName, alias string, block int, exprSQL string) *Issue {
	t.Helper()
	var found []*Issue
	for _, issue := range issues {
		if issue == nil || issue.Type != issueType {
			continue
		}
		if relationName != "" && !strings.EqualFold(issue.Table, relationName) {
			continue
		}
		if alias != "" && !strings.EqualFold(issue.TableAlias, alias) {
			continue
		}
		if block > 0 && issue.QueryBlockID != block {
			continue
		}
		if exprSQL != "" && !strings.Contains(issue.ExprSQL, exprSQL) {
			continue
		}
		found = append(found, issue)
	}
	if len(found) != 1 {
		t.Fatalf("%s identity %s/%s qb=%d expr~%q matched %d issues, want exactly 1 (issues=%v)",
			issueType, relationName, alias, block, exprSQL, len(found), issueTypes(issues))
	}
	return found[0]
}

// requireNoIssueType asserts that no Issue of the given type survived
// coordination. It is the negative counterpart of requireIssue and is what
// makes the "no fact was produced" cases assert the type set rather than a
// non-empty result.
func requireNoIssueType(t *testing.T, issues []*Issue, issueType IssueType) {
	t.Helper()
	if got := issuesOfType(issues, issueType); len(got) != 0 {
		t.Fatalf("%s must not be present, found %d (issues=%v)", issueType, len(got), issueTypes(issues))
	}
}

// requireSeverity asserts the issue's severity.
func requireSeverity(t *testing.T, issue *Issue, want analysis.Severity) {
	t.Helper()
	if issue == nil {
		t.Fatalf("nil issue, want severity %s", want)
	}
	if issue.Severity != want {
		t.Fatalf("%s severity = %s, want %s (issue=%+v)", issue.Type, issue.Severity, want, issue)
	}
}

// requireDetailRef asserts the detail reference identity and that every
// expected argument is present with the exact value. Argument keys the case does
// not name are allowed to exist.
func requireDetailRef(t *testing.T, issue *Issue, wantID string, wantArgs map[string]string) {
	t.Helper()
	if issue == nil {
		t.Fatalf("nil issue, want detail %s", wantID)
	}
	if issue.DetailRef == nil {
		t.Fatalf("%s detail ref is nil, want %s", issue.Type, wantID)
	}
	if issue.DetailRef.ID != wantID {
		t.Fatalf("%s detail ref = %s, want %s", issue.Type, issue.DetailRef.ID, wantID)
	}
	for key, want := range wantArgs {
		got, ok := issue.DetailRef.Args[key]
		if !ok {
			t.Fatalf("%s detail args missing %q (args=%v)", issue.Type, key, issue.DetailRef.Args)
		}
		if text, ok := got.(string); !ok || text != want {
			t.Fatalf("%s detail arg %q = %v, want %q", issue.Type, key, got, want)
		}
	}
}

// requireEvidenceTransferred asserts that the plan evidence of a suppressed
// symptom now lives on the surviving issue. The design's evidence set is
// access type, rows, filtered, current key, extra and suggestions.
func requireEvidenceTransferred(t *testing.T, from, to *Issue) {
	t.Helper()
	if from == nil || to == nil {
		t.Fatalf("evidence transfer needs both sides, got from=%v to=%v", from, to)
	}
	if from.AccessType != "" && to.AccessType != from.AccessType {
		t.Fatalf("access type was not transferred: from=%q to=%q", from.AccessType, to.AccessType)
	}
	if from.Rows > to.Rows {
		t.Fatalf("rows were not transferred: from=%d to=%d", from.Rows, to.Rows)
	}
	if from.Filtered > to.Filtered {
		t.Fatalf("filtered was not transferred: from=%v to=%v", from.Filtered, to.Filtered)
	}
	if strings.TrimSpace(from.CurrentKey) != "" && !strings.Contains(to.CurrentKey, from.CurrentKey) {
		t.Fatalf("current key was not transferred: from=%q to=%q", from.CurrentKey, to.CurrentKey)
	}
	if strings.TrimSpace(from.Extra) != "" && !strings.Contains(to.Extra, from.Extra) {
		t.Fatalf("extra was not transferred: from=%q to=%q", from.Extra, to.Extra)
	}
	for _, want := range suggestionIDs(from.Suggestions) {
		if !containsString(suggestionIDs(to.Suggestions), want) {
			t.Fatalf("suggestion %s was not transferred: to=%v", want, suggestionIDs(to.Suggestions))
		}
	}
}

// requireIssueSetUnchanged asserts that coordination did not change any public
// identity, severity, detail or expression of the flattened issue set.
func requireIssueSetUnchanged(t *testing.T, before, after []*Issue) {
	t.Helper()
	beforeFingerprints := issueFingerprints(before)
	afterFingerprints := issueFingerprints(after)
	if strings.Join(beforeFingerprints, "\n") != strings.Join(afterFingerprints, "\n") {
		t.Fatalf("issue set changed under coordination:\nbefore=%v\nafter=%v", beforeFingerprints, afterFingerprints)
	}
}

// requireBoundIdentity asserts that an issue carries the plan-node identity the
// design requires before it may participate in coordination.
func requireBoundIdentity(t *testing.T, issue *Issue) {
	t.Helper()
	if issue == nil {
		t.Fatal("nil issue has no plan-node identity")
	}
	if issue.QueryBlockID <= 0 {
		t.Fatalf("%s has no query block: %+v", issue.Type, issue)
	}
	if issue.relationKey.Empty() {
		t.Fatalf("%s has no relation key: %+v", issue.Type, issue)
	}
	if strings.TrimSpace(issue.TableAlias) == "" {
		t.Fatalf("%s has no table alias: %+v", issue.Type, issue)
	}
}

// factKeysOf lists the coordinator key of every condition fact produced by a
// rule result set. Cases that assert "no fact is produced" must inspect this
// set: a Notice fact and no fact at all render differently here.
func factKeysOf(results []*RuleResult) []string {
	var keys []string
	for _, fact := range collectConditionFacts(results) {
		keys = append(keys, factKey(fact)+"|"+string(fact.Kind)+"|"+fact.Column)
	}
	return keys
}

// assessmentFor returns the table_index access assessment for one conjunct of a
// relation. It fails when the assessment is missing so a case cannot pass by
// silently observing nothing.
func assessmentFor(t *testing.T, results []*RuleResult, block int, relationKey string, conjunctIndex int) accessAssessment {
	t.Helper()
	for _, assessment := range collectAccessAssessments(results) {
		if assessment.QueryBlockID != block || assessment.ConjunctIndex != conjunctIndex {
			continue
		}
		if relationKey != "" && assessment.RelationKey.Encode() != relationKey {
			continue
		}
		return assessment
	}
	t.Fatalf("no assessment for qb=%d relation=%q conjunct=%d (assessments=%+v)", block, relationKey, conjunctIndex, collectAccessAssessments(results))
	return accessAssessment{}
}

// requireNoAssessmentState asserts that no conjunct reached the given WHERE
// access state. It is used for the states the classifier holds by construction.
func requireNoAssessmentState(t *testing.T, results []*RuleResult, state whereConjunctState) {
	t.Helper()
	for _, assessment := range collectAccessAssessments(results) {
		if assessment.State == state {
			t.Fatalf("unexpected assessment state %s: %+v", state, assessment)
		}
	}
}
