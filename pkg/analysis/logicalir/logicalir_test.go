package logicalir

import "testing"

func TestPushdownKeepsBaseAndCopiesPredicate(t *testing.T) {
	a := &TableScan{Relation: "a", Table: "a"}
	b := &TableScan{Relation: "b", Table: "b"}
	q := &LogicalQuery{Root: &Join{Relation: "j", Left: a, Right: b, JoinType: InnerJoin}, Predicates: map[PredicateID]*Predicate{"p1": {ID: "p1", References: []BindingID{"a.x"}}}}
	attempt, err := TryPredicatePushdown(q, PushdownOptions{ID: "attempt-1"})
	if err != nil {
		t.Fatal(err)
	}
	if q.Root.(*Join).Left != a {
		t.Fatal("base query was mutated")
	}
	if len(attempt.Diff.CopiedPredicates) != 1 || attempt.Decisions[0].Action != PushdownCopied {
		t.Fatalf("unexpected attempt: %#v", attempt)
	}
	if _, ok := attempt.Candidate.Root.(*Join).Left.(*Filter); !ok {
		t.Fatal("candidate did not receive filter")
	}
	if attempt.Decisions[0].Recheck != RecheckRequired {
		t.Fatal("copy must retain residual recheck")
	}
}

func TestPushdownOuterJoinIsConservative(t *testing.T) {
	q := &LogicalQuery{Root: &Join{Relation: "j", Left: &TableScan{Relation: "a"}, Right: &TableScan{Relation: "b"}, JoinType: LeftJoin}, Predicates: map[PredicateID]*Predicate{"p": {ID: "p", References: []BindingID{"b.x"}}}}
	a, err := TryPredicatePushdown(q, PushdownOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if a.Decisions[0].Action != PushdownUnknown || a.Safety.Status != HeuristicOnly {
		t.Fatalf("unexpected conservative result: %#v", a)
	}
}

type noopRule struct{}

func (noopRule) Name() string             { return "constant_folding/v1" }
func (noopRule) Match(*LogicalQuery) bool { return true }
func (noopRule) Apply(q *LogicalQuery) (*RewriteResult, error) {
	return &RewriteResult{Strategy: "constant_folding/v1", Base: q, Candidate: q.CloneForRewrite(), Status: AttemptComplete}, nil
}

func TestEvaluateRewriteRulesSharesImmutableBase(t *testing.T) {
	q := &LogicalQuery{Root: &TableScan{Relation: "t"}}
	e, err := EvaluateRewriteRules(q, []RewriteRule{noopRule{}})
	if err != nil || len(e.Attempts) != 1 {
		t.Fatalf("unexpected evaluation: %#v %v", e, err)
	}
	if e.Base != q || e.Attempts[0].Base != q {
		t.Fatal("rewrite did not preserve shared baseline")
	}
	if e.Attempts[0].Candidate == q || e.Attempts[0].Candidate.Root == q.Root {
		t.Fatal("candidate was not isolated")
	}
}

func TestProjectionPruningAndSnapshotIsolation(t *testing.T) {
	x, y := BindingID("x"), BindingID("y")
	q := &LogicalQuery{Root: &Project{Relation: "p", Input: &TableScan{Relation: "t"}, Items: []ProjectionExpr{{Expr: Expr{Kind: ExprColumn, Binding: &x}}, {Expr: Expr{Kind: ExprColumn, Binding: &y}}}}}
	r, err := ProjectionPruningRule{Options: ProjectionPruningOptions{Required: []BindingID{x}}}.Apply(q)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Candidate.Root.(*Project).Items) != 1 || len(q.Root.(*Project).Items) != 2 {
		t.Fatal("projection rewrite isolation failed")
	}
	s := &AnalysisSnapshot{Query: q, Catalog: &CatalogSnapshot{Relations: map[RelationID]OutputSchema{"t": {}}}}
	c := s.Clone()
	c.Catalog.Relations["x"] = OutputSchema{}
	if _, ok := s.Catalog.Relations["x"]; ok {
		t.Fatal("snapshot clone shares catalog")
	}
}
