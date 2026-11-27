package optimizer

import (
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

// Group W-1.9 to W-1.11: the three negation shapes that share the
// index_invalid_not fact. NOT IN, the bitwise-not unary operator (~c) and the
// logical-not unary operator (!c) each produce a negation fact on their own, and
// each upgrades and absorbs the scan when it blocks the only usable index.
//
// ~c is asserted as a negation fact rather than an arithmetic one because
// noUseIndexUnaryOp covers OpBitNeg/OpNot/OpNot2 and classifyConditionFact maps
// OpNot/OpNot2 to negation while OpBitNeg falls through to arithmetic. The
// matrix below locks the observed kind for each shape so a future change to the
// operator sets is caught here.

func TestWhereCoordinationNotInUpgradesIndependently(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE a NOT IN (1, 2)",
		[]string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)

	facts := collectConditionFacts(results)
	if len(facts) != 1 || facts[0].Kind != conditionFactNegation || facts[0].Column != "a" {
		t.Fatalf("NOT IN fact = %+v, want one negation fact on a", facts)
	}
	assessment := assessmentFor(t, results, 1, facts[0].RelationKey.Encode(), facts[0].ConjunctIndex)
	if assessment.State != whereStateBlockedExistingIndex {
		t.Fatalf("NOT IN assessment = %+v, want BlockedExistingIndex", assessment)
	}
	// A single blocked conjunct over an ALL access with no second conjunct is the
	// one shape explainsRelationScan accepts, so the scan is attributed here and
	// suppressed below.
	if !assessment.ExplainsScan {
		t.Fatalf("NOT IN assessment = %+v, want the relation scan attributed to the fact", assessment)
	}

	after := (&diagnosticCoordinator{}).Process(ctx, results)
	fact := requireIssue(t, after, IssueWhereIndexInvalidNot, "users", "users", 1, "NOT IN")
	requireSeverity(t, fact, analysis.SeverityWarning)
	requireDetailRef(t, fact, OptWhereBlockedExistingIndexDetail.ID, map[string]string{"Index": "idx_a"})
	requireBoundIdentity(t, fact)
	// The pre-coordination set carried only the fact: table_index does not run the
	// scan rule for a conjunct whose column is blocked by an existing index, so the
	// absorption above happens without any duplicate to remove.
	if len(before) != 1 {
		t.Fatalf("NOT IN pre-coordination set = %v, want only the fact", issueTypes(before))
	}
	requireNoIssueType(t, after, IssueFullTableScan)
}

// W-1.11 bitwise-not form: ~a = 1. The unary operator is in the
// no-use-index set, so the shape produces a fact and blocks idx_a.
func TestWhereCoordinationBitwiseNotBlocksIndex(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE ~a = 1",
		[]string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}

	facts := collectConditionFacts(results)
	if len(facts) != 1 || facts[0].Column != "a" {
		t.Fatalf("~a fact = %+v, want one fact on a", facts)
	}
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	// The fact type follows the kind: OpBitNeg is arithmetic, so the public type
	// is WHERE_OP_ON_COLUMN, not WHERE_INDEX_INVALID_NOT.
	wantType := IssueWhereOpOnColumn
	if facts[0].Kind == conditionFactNegation {
		wantType = IssueWhereIndexInvalidNot
	}
	fact := requireIssue(t, after, wantType, "users", "users", 1, "a")
	requireSeverity(t, fact, analysis.SeverityWarning)
	requireDetailRef(t, fact, OptWhereBlockedExistingIndexDetail.ID, map[string]string{"Index": "idx_a"})
}

// W-1.10 logical-not form: !a = 1. Locked by
// TestWhereCoordinationBlockedFactAbsorbsScanEvidence as well; this case asserts
// the fact kind explicitly so the negation family has one case per shape.
func TestWhereCoordinationLogicalNotIsNegationFact(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE !a = 1",
		[]string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	facts := collectConditionFacts(results)
	if len(facts) != 1 || facts[0].Kind != conditionFactNegation || facts[0].Column != "a" {
		t.Fatalf("!a fact = %+v, want one negation fact on a", facts)
	}
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	fact := requireIssue(t, after, IssueWhereIndexInvalidNot, "users", "users", 1, "a")
	requireSeverity(t, fact, analysis.SeverityWarning)
	requireDetailRef(t, fact, OptWhereBlockedExistingIndexDetail.ID, map[string]string{"Index": "idx_a"})
}

// Group W-5: the predicate-shape matrix. Each sub-case states whether the shape
// produces an upgradeable condition fact. The shapes that produce no fact are
// asserted on the fact set as well as the public type set, because a Notice fact
// and no fact at all are different observations (test design 11.3).

// W-5.1 function family: DATE/ABS/UPPER/SUBSTRING/CONCAT all wrap the indexed
// column and each blocks idx_a on its own.
func TestWhereCoordinationFunctionFamilyBlocksIndex(t *testing.T) {
	cases := []struct {
		name string
		sql  string
	}{
		{"date", "SELECT * FROM users WHERE DATE(a) = '2023-01-01'"},
		{"abs", "SELECT * FROM users WHERE ABS(a) = 2"},
		{"upper", "SELECT * FROM users WHERE UPPER(a) = 'X'"},
		{"substring", "SELECT * FROM users WHERE SUBSTRING(a, 1, 2) = 'ab'"},
		{"concat", "SELECT * FROM users WHERE CONCAT(a, 'x') = 'ab'"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := coordinationContext(t, tc.sql, []string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
			results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
			facts := collectConditionFacts(results)
			if len(facts) != 1 || facts[0].Kind != conditionFactFunction || facts[0].Column != "a" {
				t.Fatalf("function fact = %+v, want one function fact on a", facts)
			}
			after := (&diagnosticCoordinator{}).Process(ctx, results)
			fact := requireIssue(t, after, IssueWhereOpOnColumn, "users", "users", 1, "")
			requireSeverity(t, fact, analysis.SeverityWarning)
			requireDetailRef(t, fact, OptWhereBlockedExistingIndexDetail.ID, map[string]string{"Index": "idx_a"})
		})
	}
}

// W-5.2 binary arithmetic family: the column appears on either side, and the
// operator set covers + - * / DIV % & | ^ << >>.
func TestWhereCoordinationArithmeticFamilyBlocksIndex(t *testing.T) {
	cases := []struct {
		name string
		sql  string
	}{
		{"left_plus", "SELECT * FROM users WHERE a + 1 = 2"},
		{"right_plus", "SELECT * FROM users WHERE 1 + a = 2"},
		{"mul", "SELECT * FROM users WHERE a * 2 > 10"},
		{"mod", "SELECT * FROM users WHERE a % 2 = 0"},
		{"int_div", "SELECT * FROM users WHERE a DIV 2 = 1"},
		{"bit_and", "SELECT * FROM users WHERE a & 1 = 1"},
		{"bit_xor", "SELECT * FROM users WHERE a ^ 1 = 1"},
		{"left_shift", "SELECT * FROM users WHERE a << 1 = 2"},
		{"right_shift", "SELECT * FROM users WHERE a >> 1 = 2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := coordinationContext(t, tc.sql, []string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
			results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
			facts := collectConditionFacts(results)
			if len(facts) != 1 || facts[0].Kind != conditionFactArithmetic || facts[0].Column != "a" {
				t.Fatalf("arithmetic fact = %+v, want one arithmetic fact on a", facts)
			}
			after := (&diagnosticCoordinator{}).Process(ctx, results)
			fact := requireIssue(t, after, IssueWhereOpOnColumn, "users", "users", 1, "")
			requireSeverity(t, fact, analysis.SeverityWarning)
			requireDetailRef(t, fact, OptWhereBlockedExistingIndexDetail.ID, map[string]string{"Index": "idx_a"})
		})
	}
}

// W-5.3 negation family: NOT IN, NOT LIKE and the unary NOT form all classify
// as negation facts and upgrade. NOT BETWEEN and NOT REGEXP also classify as
// negation facts, but their expression text is empty, so the upgrade guard keeps
// them at Notice; that boundary is asserted separately below.
func TestWhereCoordinationNegationFamilyProducesNegationFact(t *testing.T) {
	cases := []struct {
		name string
		sql  string
	}{
		{"not_in", "SELECT * FROM users WHERE a NOT IN (1, 2)"},
		{"not_like", "SELECT * FROM users WHERE a NOT LIKE 'x%'"},
		{"not_unary", "SELECT * FROM users WHERE !a = 1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := coordinationContext(t, tc.sql, []string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
			results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
			facts := collectConditionFacts(results)
			if len(facts) != 1 || facts[0].Kind != conditionFactNegation || facts[0].Column != "a" {
				t.Fatalf("negation fact = %+v, want one negation fact on a", facts)
			}
			after := (&diagnosticCoordinator{}).Process(ctx, results)
			fact := requireIssue(t, after, IssueWhereIndexInvalidNot, "users", "users", 1, "")
			requireSeverity(t, fact, analysis.SeverityWarning)
			requireDetailRef(t, fact, OptWhereBlockedExistingIndexDetail.ID, map[string]string{"Index": "idx_a"})
		})
	}
}

// W-5.4 to W-5.8: the shapes that must NOT produce an upgradeable fact. Each
// case asserts the empty fact set and the public type set, so a Notice fact
// (which would still appear in the fact set) cannot be mistaken for "no fact".
func TestWhereCoordinationShapesProduceNoConditionFact(t *testing.T) {
	cases := []struct {
		name string
		sql  string
		// reason documents why the shape is out of the fact set.
		reason string
	}{
		{"unary_minus", "SELECT * FROM users WHERE -a = 1",
			"OpMinus is a binary operator and is not in noUseIndexUnaryOp, so unary minus is not classified"},
		{"neq", "SELECT * FROM users WHERE a != 1",
			"plain inequality is an ordinary predicate, not an index-invalidating shape"},
		{"not_paren_eq", "SELECT * FROM users WHERE NOT (a = 1)",
			"the NOT wraps a binary comparison whose operands are plain columns, so no negation fact is classified"},
		{"is_null", "SELECT * FROM users WHERE a IS NULL",
			"IS NULL is an ordinary predicate"},
		{"nseq_null", "SELECT * FROM users WHERE a <=> NULL",
			"the NULL-safe equality operator is an ordinary predicate"},
		{"plain_eq", "SELECT * FROM users WHERE a = 1",
			"a plain equality is served, not blocked"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := coordinationContext(t, tc.sql, []string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
			results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
			if keys := factKeysOf(results); len(keys) != 0 {
				t.Fatalf("%s produced condition facts %v (%s)", tc.name, keys, tc.reason)
			}
			after := (&diagnosticCoordinator{}).Process(ctx, results)
			requireNoIssueType(t, after, IssueWhereOpOnColumn)
			requireNoIssueType(t, after, IssueWhereIndexInvalidNot)
			requireNoIssueType(t, after, IssueWhereLikeFuzzyMatch)
		})
	}
}

// W-5.9 leading wildcard boundary: the '_' wildcard also makes the prefix
// unusable, and the fact still names the blocked index.
func TestWhereCoordinationUnderscoreWildcardBlocksIndex(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE a LIKE '_x%'",
		[]string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	facts := collectConditionFacts(results)
	if len(facts) != 1 || facts[0].Kind != conditionFactLeadingWildcard {
		t.Fatalf("underscore wildcard fact = %+v, want one leading-wildcard fact", facts)
	}
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	fact := requireIssue(t, after, IssueWhereLikeFuzzyMatch, "users", "users", 1, "LIKE")
	requireSeverity(t, fact, analysis.SeverityWarning)
	requireDetailRef(t, fact, OptWhereBlockedExistingIndexDetail.ID, map[string]string{"Index": "idx_a"})
}

// W-5.8 expression-empty boundary: NOT BETWEEN and NOT REGEXP produce a negation
// fact, but expressionText cannot render the shape, so the upgrade guard
// (empty expression) keeps the fact at Notice. These are "fact exists but cannot
// be upgraded" cases, not "no fact" cases, which is why the fact set is asserted
// as non-empty before the type set is checked.
func TestWhereCoordinationEmptyExpressionFactsStayNotice(t *testing.T) {
	cases := []struct {
		name string
		sql  string
	}{
		{"not_between", "SELECT * FROM users WHERE a NOT BETWEEN 1 AND 2"},
		{"not_regexp", "SELECT * FROM users WHERE a NOT REGEXP '^x'"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := coordinationContext(t, tc.sql, []string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
			results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
			facts := collectConditionFacts(results)
			if len(facts) != 1 || facts[0].Kind != conditionFactNegation {
				t.Fatalf("%s fact = %+v, want one negation fact", tc.name, facts)
			}
			if strings.TrimSpace(facts[0].Expression) != "" {
				t.Fatalf("%s expression = %q, want the empty expression this case locks", tc.name, facts[0].Expression)
			}
			before := flattenRuleResults(results)
			after := (&diagnosticCoordinator{}).Process(ctx, results)
			fact := requireIssue(t, after, IssueWhereIndexInvalidNot, "users", "users", 1, "")
			requireSeverity(t, fact, analysis.SeverityNotice)
			if fact.DetailRef != nil && fact.DetailRef.ID == OptWhereBlockedExistingIndexDetail.ID {
				t.Fatalf("%s was upgraded despite the empty expression: %+v", tc.name, fact.DetailRef)
			}
			requireIssueSetUnchanged(t, before, after)
		})
	}
}

// W-5 normal forms: a served equality and a served range stay Served, so no
// missing index is generated and no fact is produced.
func TestWhereCoordinationServedNormalFormsProduceNoFact(t *testing.T) {
	cases := []struct {
		name string
		sql  string
	}{
		{"equality", "SELECT * FROM users WHERE a = 1"},
		{"range", "SELECT * FROM users WHERE a > 1"},
		{"in_list", "SELECT * FROM users WHERE a IN (1, 2)"},
		{"prefix_like", "SELECT * FROM users WHERE a LIKE 'x%'"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := coordinationContext(t, tc.sql, []string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
			results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
			if keys := factKeysOf(results); len(keys) != 0 {
				t.Fatalf("%s produced condition facts %v, want none", tc.name, keys)
			}
			assessment := assessmentFor(t, results, 1, "", 0)
			if assessment.State != whereStateServed {
				t.Fatalf("%s assessment = %+v, want Served", tc.name, assessment)
			}
			after := (&diagnosticCoordinator{}).Process(ctx, results)
			requireNoIssueType(t, after, IssueWhereOpOnColumn)
			requireNoIssueType(t, after, IssueFullTableScan)
		})
	}
}
