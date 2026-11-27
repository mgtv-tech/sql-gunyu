package optimizer

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

// Group E-1 and E-2: a DNF that overflowed MaxConjuncts is incomplete evidence,
// so no conjunct may be classified and no condition fact may drive an upgrade or
// a suppression. Earlier cases locked this by hand-setting WhereDNF.Overflow;
// these two cases trigger the overflow from real SQL so the production limit is
// exercised rather than simulated.
//
// The fixture is built from a fixed constant count, never from time, randomness
// or map iteration order, and the expectation is the overflow flag itself rather
// than a hard-coded conjunct count so the case keeps its meaning if the limit
// moves.

// overflowOrConditionCount is deliberately larger than explain.MaxConjuncts (64)
// so ConvertToDNF reports Overflow instead of a complete conjunct list.
const overflowOrConditionCount = 70

// overflowOrWhere builds an OR chain of one equality per term.
func overflowOrWhere(term func(int) string) string {
	terms := make([]string, 0, overflowOrConditionCount)
	for i := 0; i < overflowOrConditionCount; i++ {
		terms = append(terms, term(i))
	}
	return strings.Join(terms, " OR ")
}

// overflowContext analyses one overflowed WHERE clause over a single indexed
// column with an ALL access path.
func overflowContext(t *testing.T, where string) (*AnalyzeContext, []*RuleResult) {
	t.Helper()
	ctx := coordinationContext(t, "SELECT * FROM users WHERE "+where,
		[]string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	for _, table := range ctx.AllPhyTables {
		if table.WhereDNF == nil || !table.WhereDNF.Overflow {
			t.Fatalf("%d OR terms did not overflow the DNF limit: %+v", overflowOrConditionCount, table.WhereDNF)
		}
	}
	return ctx, results
}

// E-1/E-2 real DNF overflow without a bad-writing predicate: the equality chain
// produces no condition fact at all, every conjunct is Unknown, and coordination
// leaves the issue set untouched.
func TestWhereCoordinationRealDNFOverflowProducesNoFacts(t *testing.T) {
	ctx, results := overflowContext(t, overflowOrWhere(func(i int) string { return fmt.Sprintf("a = %d", i) }))
	if keys := factKeysOf(results); len(keys) != 0 {
		t.Fatalf("overflowed DNF produced condition facts: %v", keys)
	}
	assessments := collectAccessAssessments(results)
	if len(assessments) == 0 {
		t.Fatal("overflowed DNF produced no access assessments to assert against")
	}
	for _, assessment := range assessments {
		if assessment.State != whereStateUnknown {
			t.Fatalf("overflowed conjunct reached state %s, want %s: %+v", assessment.State, whereStateUnknown, assessment)
		}
		if !assessment.DNFOverflow {
			t.Fatalf("assessment did not record the overflow: %+v", assessment)
		}
	}
	before := flattenRuleResults(results)
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	requireIssueSetUnchanged(t, before, after)
	requireNoIssueType(t, after, IssueWhereOpOnColumn)
}

// E-1/E-2 with a bad-writing predicate: the function facts are still registered
// (they come from the pushed-down AST), but the overflow marks every assessment
// Unknown, so the facts keep their static Notice level, no blocked index is
// named and no scan is suppressed.
func TestWhereCoordinationRealDNFOverflowKeepsFactsNotice(t *testing.T) {
	ctx, results := overflowContext(t, overflowOrWhere(func(i int) string { return fmt.Sprintf("DATE(a) = '%d'", i) }))
	facts := collectConditionFacts(results)
	if len(facts) == 0 {
		t.Fatal("overflowed DNF dropped the function facts entirely")
	}
	for _, fact := range facts {
		if fact.Kind != conditionFactFunction {
			t.Fatalf("fact kind = %s, want %s: %+v", fact.Kind, conditionFactFunction, fact)
		}
		if !fact.DNFOverflow {
			t.Fatalf("fact did not record the overflow: %+v", fact)
		}
	}
	for _, assessment := range collectAccessAssessments(results) {
		if assessment.State != whereStateUnknown {
			t.Fatalf("overflowed conjunct reached state %s, want %s", assessment.State, whereStateUnknown)
		}
	}
	before := flattenRuleResults(results)
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	requireIssueSetUnchanged(t, before, after)
	op := issuesOfType(after, IssueWhereOpOnColumn)
	if len(op) != len(facts) {
		t.Fatalf("overflowed WHERE_OP_ON_COLUMN count = %d, want %d", len(op), len(facts))
	}
	for _, issue := range op {
		requireSeverity(t, issue, analysis.SeverityNotice)
		if issue.DetailRef != nil && issue.DetailRef.ID == OptWhereBlockedExistingIndexDetail.ID {
			t.Fatalf("overflowed fact was upgraded to a blocked index: %+v", issue.DetailRef)
		}
	}
}
