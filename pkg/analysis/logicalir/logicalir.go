// Package logicalir contains the experimental logical SQL IR and rewrite
// evaluation API. It is intentionally independent from the current optimizer.
package logicalir

import (
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

type QueryBlockID string
type RelationID string
type BindingID string
type PredicateID string
type AttemptID string

type SchemaKnowledge uint8

const (
	SchemaUnknown SchemaKnowledge = iota
	SchemaPartial
	SchemaComplete
)

type OutputColumn struct {
	Name    string
	Binding BindingID
}
type OutputSchema struct {
	Knowledge SchemaKnowledge
	Columns   []OutputColumn
}

type ExprKind uint8

const (
	ExprUnknown ExprKind = iota
	ExprColumn
	ExprLiteral
	ExprCall
	ExprUnary
	ExprBinary
	ExprAnd
	ExprOr
)

type Expr struct {
	Kind       ExprKind
	Name       string
	Binding    *BindingID
	Children   []Expr
	SourceSpan SourceSpan
}

// FoldConstants folds boolean and simple numeric literal expressions when the
// result is fully determined by the IR. Unknown expressions are preserved.
func FoldConstants(e Expr) (Expr, bool) {
	changed := false
	for i := range e.Children {
		var c Expr
		c, _ = FoldConstants(e.Children[i])
		if !reflect.DeepEqual(c, e.Children[i]) {
			changed = true
		}
		e.Children[i] = c
	}
	if e.Kind != ExprBinary && e.Kind != ExprAnd && e.Kind != ExprOr {
		return e, changed
	}
	if len(e.Children) != 2 || e.Children[0].Kind != ExprLiteral || e.Children[1].Kind != ExprLiteral {
		return e, changed
	}
	if e.Children[0].Name == "true" || e.Children[0].Name == "false" {
		a := e.Children[0].Name == "true"
		b := e.Children[1].Name == "true"
		var v bool
		if e.Kind == ExprAnd {
			v = a && b
		} else if e.Kind == ExprOr {
			v = a || b
		} else {
			return e, changed
		}
		return Expr{Kind: ExprLiteral, Name: fmt.Sprintf("%t", v), SourceSpan: e.SourceSpan}, true
	}
	return e, changed
}

// ConstantFoldingRule is a concrete logical rewrite rule for predicate
// expressions. It only changes predicate expressions with a provable result.
type ConstantFoldingRule struct{}

func (ConstantFoldingRule) Name() string               { return "constant_folding/v1" }
func (ConstantFoldingRule) Match(q *LogicalQuery) bool { return q != nil && len(q.Predicates) > 0 }
func (ConstantFoldingRule) Apply(q *LogicalQuery) (*RewriteResult, error) {
	c := q.CloneForRewrite()
	changed := false
	for id, p := range c.Predicates {
		e, ok := FoldConstants(p.Expr)
		if ok {
			p.Expr = e
			changed = true
			_ = id
		}
	}
	status := AttemptComplete
	if !changed {
		status = AttemptDegraded
	}
	return &RewriteResult{Strategy: "constant_folding/v1", Base: q, Candidate: c, Status: status, Safety: SafetyAssessment{Status: ProvenSafe}, Heuristic: HeuristicAssessment{Completeness: "complete"}}, nil
}

type ProjectionPruningOptions struct{ Required []BindingID }
type ProjectionPruningRule struct{ Options ProjectionPruningOptions }

func (ProjectionPruningRule) Name() string                 { return "projection_pruning/v1" }
func (r ProjectionPruningRule) Match(q *LogicalQuery) bool { _, ok := q.Root.(*Project); return ok }
func (r ProjectionPruningRule) Apply(q *LogicalQuery) (*RewriteResult, error) {
	c := q.CloneForRewrite()
	p := c.Root.(*Project)
	keep := map[BindingID]bool{}
	for _, id := range r.Options.Required {
		keep[id] = true
	}
	if len(keep) == 0 {
		return &RewriteResult{Strategy: r.Name(), Base: q, Candidate: c, Status: AttemptDegraded, Safety: SafetyAssessment{Status: Unknown}}, nil
	}
	out := p.Items[:0]
	for _, it := range p.Items {
		if it.Expr.Binding == nil || keep[*it.Expr.Binding] {
			out = append(out, it)
		}
	}
	p.Items = out
	return &RewriteResult{Strategy: r.Name(), Base: q, Candidate: c, Status: AttemptComplete, Safety: SafetyAssessment{Status: ProvenSafe}}, nil
}

type SourceSpan struct{ Start, End int }
type Knowledge uint8

const (
	KnowledgeUnknown Knowledge = iota
	KnowledgeFalse
	KnowledgeTrue
)

type TypeInfo struct{ Name string }
type Determinism uint8

const (
	DeterminismUnknown Determinism = iota
	Deterministic
	NonDeterministic
)

type NullBehavior uint8

const (
	NullBehaviorUnknown NullBehavior = iota
	NullPropagating
	NullRejecting
)

type ColumnBinding struct {
	ID            BindingID
	QueryBlock    QueryBlockID
	Relation      RelationID
	Column, Alias string
	Type          TypeInfo
	Nullable      Knowledge
}

type PredicateOrigin uint8

const (
	PredicateFromWhere PredicateOrigin = iota
	PredicateFromJoinOn
	PredicateFromHaving
	PredicateGenerated
)

type Predicate struct {
	ID          PredicateID
	Expr        Expr
	Origin      PredicateOrigin
	Scope       QueryBlockID
	References  []BindingID
	Nullability NullBehavior
	Determinism Determinism
	SourceSpan  SourceSpan
}
type PredicateAnalysis struct {
	Original     PredicateID
	References   []BindingID
	Pushable     bool
	Overflow     bool
	Completeness AnalysisCompleteness
}

func AnalyzePredicate(p *Predicate, maxRefs int) PredicateAnalysis {
	a := PredicateAnalysis{Completeness: CompletenessComplete}
	if p == nil {
		return a
	}
	a.Original = p.ID
	a.References = append([]BindingID(nil), p.References...)
	if len(a.References) > maxRefs && maxRefs > 0 {
		a.Overflow = true
		a.Completeness = CompletenessOverflow
	}
	a.Pushable = len(a.References) == 1 && !a.Overflow
	return a
}

type RelationNode interface {
	relationNode()
	ID() RelationID
	OutputSchema() OutputSchema
	clone() RelationNode
}

type ProjectionExpr struct {
	Expr  Expr
	Alias string
}
type OrderItem struct {
	Expr Expr
	Desc bool
}
type LimitSpec struct{ Count, Offset Expr }
type Aggregate struct {
	Relation RelationID
	Input    RelationNode
	GroupBy  []Expr
	Items    []ProjectionExpr
}

func (*Aggregate) relationNode()                {}
func (a *Aggregate) ID() RelationID             { return a.Relation }
func (a *Aggregate) OutputSchema() OutputSchema { return OutputSchema{Knowledge: SchemaPartial} }
func (a *Aggregate) clone() RelationNode {
	x := *a
	if a.Input != nil {
		x.Input = a.Input.clone()
	}
	x.GroupBy = cloneExprs(a.GroupBy)
	x.Items = cloneProjections(a.Items)
	return &x
}

type Project struct {
	Relation RelationID
	Input    RelationNode
	Items    []ProjectionExpr
}

func (*Project) relationNode()                {}
func (p *Project) ID() RelationID             { return p.Relation }
func (p *Project) OutputSchema() OutputSchema { return OutputSchema{Knowledge: SchemaPartial} }
func (p *Project) clone() RelationNode {
	x := *p
	if p.Input != nil {
		x.Input = p.Input.clone()
	}
	x.Items = cloneProjections(p.Items)
	return &x
}

type Sort struct {
	Relation RelationID
	Input    RelationNode
	Items    []OrderItem
}

func (*Sort) relationNode()                {}
func (s *Sort) ID() RelationID             { return s.Relation }
func (s *Sort) OutputSchema() OutputSchema { return s.Input.OutputSchema() }
func (s *Sort) clone() RelationNode {
	x := *s
	if s.Input != nil {
		x.Input = s.Input.clone()
	}
	x.Items = cloneOrderItems(s.Items)
	return &x
}

type Limit struct {
	Relation RelationID
	Input    RelationNode
	Spec     LimitSpec
}

func (*Limit) relationNode()                {}
func (l *Limit) ID() RelationID             { return l.Relation }
func (l *Limit) OutputSchema() OutputSchema { return l.Input.OutputSchema() }
func (l *Limit) clone() RelationNode {
	x := *l
	if l.Input != nil {
		x.Input = l.Input.clone()
	}
	return &x
}

type SetOpType uint8

const (
	SetUnion SetOpType = iota
	SetIntersect
	SetExcept
)

type SetOp struct {
	Relation RelationID
	Op       SetOpType
	Inputs   []RelationNode
}

func (*SetOp) relationNode()                {}
func (s *SetOp) ID() RelationID             { return s.Relation }
func (s *SetOp) OutputSchema() OutputSchema { return OutputSchema{Knowledge: SchemaPartial} }
func (s *SetOp) clone() RelationNode {
	x := *s
	x.Inputs = make([]RelationNode, len(s.Inputs))
	for i, n := range s.Inputs {
		if n != nil {
			x.Inputs[i] = n.clone()
		}
	}
	return &x
}

type TableScan struct {
	Relation             RelationID
	Schema, Table, Alias string
	Output               OutputSchema
}

func (*TableScan) relationNode()                {}
func (t *TableScan) ID() RelationID             { return t.Relation }
func (t *TableScan) OutputSchema() OutputSchema { return t.Output }
func (t *TableScan) clone() RelationNode {
	x := *t
	x.Output.Columns = append([]OutputColumn(nil), t.Output.Columns...)
	return &x
}

type Filter struct {
	Relation   RelationID
	Input      RelationNode
	Predicates []PredicateID
}

func (*Filter) relationNode()                {}
func (f *Filter) ID() RelationID             { return f.Relation }
func (f *Filter) OutputSchema() OutputSchema { return f.Input.OutputSchema() }
func (f *Filter) clone() RelationNode {
	x := *f
	if f.Input != nil {
		x.Input = f.Input.clone()
	}
	x.Predicates = append([]PredicateID(nil), f.Predicates...)
	return &x
}

type JoinType uint8

const (
	InnerJoin JoinType = iota
	LeftJoin
	RightJoin
	FullJoin
)

type Join struct {
	Relation    RelationID
	Left, Right RelationNode
	JoinType    JoinType
	Conditions  []PredicateID
}

func (*Join) relationNode()                {}
func (j *Join) ID() RelationID             { return j.Relation }
func (j *Join) OutputSchema() OutputSchema { return OutputSchema{Knowledge: SchemaPartial} }
func (j *Join) clone() RelationNode {
	x := *j
	if j.Left != nil {
		x.Left = j.Left.clone()
	}
	if j.Right != nil {
		x.Right = j.Right.clone()
	}
	x.Conditions = append([]PredicateID(nil), j.Conditions...)
	return &x
}

type QueryBlock struct {
	ID         QueryBlockID
	From       RelationNode
	Projection []ProjectionExpr
	Predicates []PredicateID
	GroupBy    []Expr
	Having     []Expr
	OrderBy    []OrderItem
	Limit      *LimitSpec
	Distinct   bool
	SourceSpan SourceSpan
}
type LogicalQuery struct {
	Root       RelationNode
	Blocks     map[QueryBlockID]*QueryBlock
	Predicates map[PredicateID]*Predicate
	Bindings   map[BindingID]*ColumnBinding
	Schema     OutputSchema
}

func (q *LogicalQuery) CloneForRewrite() *LogicalQuery {
	if q == nil {
		return nil
	}
	var root RelationNode
	if q.Root != nil {
		root = q.Root.clone()
	}
	n := &LogicalQuery{Root: root, Blocks: map[QueryBlockID]*QueryBlock{}, Predicates: map[PredicateID]*Predicate{}, Bindings: map[BindingID]*ColumnBinding{}, Schema: q.Schema}
	for id, b := range q.Blocks {
		if b == nil {
			continue
		}
		x := *b
		x.Predicates = append([]PredicateID(nil), b.Predicates...)
		if b.From == q.Root {
			x.From = n.Root
		} else if b.From != nil {
			x.From = b.From.clone()
		}
		x.Projection = cloneProjections(b.Projection)
		x.GroupBy = cloneExprs(b.GroupBy)
		x.Having = cloneExprs(b.Having)
		x.OrderBy = cloneOrderItems(b.OrderBy)
		if b.Limit != nil {
			lim := *b.Limit
			x.Limit = &lim
		}
		n.Blocks[id] = &x
	}
	for id, p := range q.Predicates {
		if p == nil {
			continue
		}
		x := *p
		x.Expr = cloneExpr(p.Expr)
		x.References = append([]BindingID(nil), p.References...)
		n.Predicates[id] = &x
	}
	for id, b := range q.Bindings {
		x := *b
		n.Bindings[id] = &x
	}
	return n
}

func cloneExpr(e Expr) Expr {
	e.Children = append([]Expr(nil), e.Children...)
	for i := range e.Children {
		e.Children[i] = cloneExpr(e.Children[i])
	}
	return e
}

func cloneExprs(in []Expr) []Expr {
	out := make([]Expr, len(in))
	for i := range in {
		out[i] = cloneExpr(in[i])
	}
	return out
}
func cloneProjections(in []ProjectionExpr) []ProjectionExpr {
	out := make([]ProjectionExpr, len(in))
	for i := range in {
		out[i] = in[i]
		out[i].Expr = cloneExpr(in[i].Expr)
	}
	return out
}
func cloneOrderItems(in []OrderItem) []OrderItem {
	out := make([]OrderItem, len(in))
	for i := range in {
		out[i] = in[i]
		out[i].Expr = cloneExpr(in[i].Expr)
	}
	return out
}

type PushdownAction uint8

const (
	PushdownKept PushdownAction = iota
	PushdownCopied
	PushdownMoved
	PushdownPartiallyCopied
	PushdownRejected
	PushdownUnknown
)

type PushdownReason string

const (
	ReasonSingleInput      PushdownReason = "single_input"
	ReasonOuterJoinBarrier PushdownReason = "outer_join_barrier"
	ReasonCrossRelation    PushdownReason = "cross_relation"
	ReasonUnsupported      PushdownReason = "unsupported"
)

type RecheckPolicy uint8

const (
	RecheckNotRequired RecheckPolicy = iota
	RecheckRequired
)

type SafetyStatus uint8

const (
	ProvenSafe SafetyStatus = iota
	ConditionallySafe
	HeuristicOnly
	Unsafe
	Unknown
)

type PushdownDecision struct {
	PredicateID        PredicateID
	FromNode, ToNode   RelationID
	Action             PushdownAction
	Reason             PushdownReason
	Proof              string
	Confidence         float64
	Recheck            RecheckPolicy
	DerivedPredicateID *PredicateID
}
type PredicateMove struct {
	PredicateID PredicateID
	From, To    RelationID
	Recheck     RecheckPolicy
}
type PredicateCopy struct {
	PredicateID PredicateID
	From, To    RelationID
	Recheck     RecheckPolicy
}
type FilterDiff struct {
	Relation   RelationID
	Predicates []PredicateID
}
type QueryDiff struct {
	AddedFilters       []FilterDiff
	RemovedFilters     []FilterDiff
	MovedPredicates    []PredicateMove
	CopiedPredicates   []PredicateCopy
	Residuals          []PredicateID
	ChangedExpressions []ExpressionChange
}
type ExpressionChange struct {
	PredicateID   PredicateID
	Before, After Expr
}

// DiffLogicalQueries computes the structural filter differences used by
// rewrite consumers. It intentionally compares logical predicate identities,
// leaving expression equivalence to the rule that produced the candidate.
func DiffLogicalQueries(base, candidate *LogicalQuery) QueryDiff {
	var d QueryDiff
	collect := func(root RelationNode) map[RelationID][]PredicateID {
		out := map[RelationID][]PredicateID{}
		var walk func(RelationNode)
		walk = func(n RelationNode) {
			switch x := n.(type) {
			case *Filter:
				out[x.Relation] = append([]PredicateID(nil), x.Predicates...)
				walk(x.Input)
			case *Join:
				walk(x.Left)
				walk(x.Right)
			case *Project:
				walk(x.Input)
			case *Aggregate:
				walk(x.Input)
			case *Sort:
				walk(x.Input)
			case *Limit:
				walk(x.Input)
			case *SetOp:
				for _, i := range x.Inputs {
					walk(i)
				}
			}
		}
		if root != nil {
			walk(root)
		}
		return out
	}
	b, c := collect(base.Root), collect(candidate.Root)
	for id, ps := range c {
		if _, ok := b[id]; !ok {
			d.AddedFilters = append(d.AddedFilters, FilterDiff{Relation: id, Predicates: ps})
		}
	}
	for id, ps := range b {
		if _, ok := c[id]; !ok {
			d.RemovedFilters = append(d.RemovedFilters, FilterDiff{Relation: id, Predicates: ps})
		}
	}
	return d
}

type SafetyAssessment struct {
	Status       SafetyStatus
	Proofs       []SafetyProof
	Missing      []string
	SemanticRisk []string
}
type SafetyProof struct {
	PredicateID  PredicateID
	Rule, Detail string
}
type AnalysisCompleteness uint8

const (
	CompletenessComplete AnalysisCompleteness = iota
	CompletenessPartial
	CompletenessOverflow
)

type HeuristicAssessment struct {
	IsHeuristic  bool
	Completeness string
	Reasons      []string
}
type AttemptStatus uint8

const (
	AttemptComplete AttemptStatus = iota
	AttemptDegraded
	AttemptFailed
)

type PushdownAttempt struct {
	ID              AttemptID
	Strategy        string
	Base, Candidate *LogicalQuery
	Decisions       []PushdownDecision
	Diff            QueryDiff
	Safety          SafetyAssessment
	Heuristic       HeuristicAssessment
	Cost            *CostComparison
	Status          AttemptStatus
}
type CatalogSnapshot struct {
	Identity  string
	Relations map[RelationID]OutputSchema
}
type StatisticsSnapshot struct {
	Identity  string
	RowCounts map[RelationID]float64
}
type ExplainSnapshot struct {
	Identity    string
	Annotations map[RelationID]string
}
type CostComparison struct {
	Baseline, Candidate float64
	Unit, Model         string
}
type CostSnapshot struct {
	Identity    string
	Comparisons []CostComparison
}
type AnalysisSnapshot struct {
	Query      *LogicalQuery
	Rewrites   *RewriteEvaluation
	Catalog    *CatalogSnapshot
	Statistics *StatisticsSnapshot
	Explain    *ExplainSnapshot
	Cost       *CostSnapshot
}

func (s *AnalysisSnapshot) Clone() *AnalysisSnapshot {
	if s == nil {
		return nil
	}
	c := *s
	if s.Catalog != nil {
		x := *s.Catalog
		x.Relations = map[RelationID]OutputSchema{}
		for k, v := range s.Catalog.Relations {
			x.Relations[k] = v
		}
		c.Catalog = &x
	}
	if s.Statistics != nil {
		x := *s.Statistics
		x.RowCounts = map[RelationID]float64{}
		for k, v := range s.Statistics.RowCounts {
			x.RowCounts[k] = v
		}
		c.Statistics = &x
	}
	if s.Explain != nil {
		x := *s.Explain
		x.Annotations = map[RelationID]string{}
		for k, v := range s.Explain.Annotations {
			x.Annotations[k] = v
		}
		c.Explain = &x
	}
	return &c
}
func (s *AnalysisSnapshot) Validate() error {
	if s == nil || s.Query == nil {
		return errors.New("logicalir: snapshot missing query")
	}
	if s.Cost != nil {
		for _, c := range s.Cost.Comparisons {
			if c.Model == "" || c.Unit == "" {
				return errors.New("logicalir: cost identity incomplete")
			}
		}
	}
	return nil
}

// AssessRewriteSafety applies the common conservative gate for executable
// rewrites. Unknown placements cannot be emitted without an explicit proof.
func AssessRewriteSafety(decisions []PushdownDecision) SafetyAssessment {
	s := SafetyAssessment{Status: ProvenSafe}
	for _, d := range decisions {
		switch d.Action {
		case PushdownUnknown:
			s.Status = Unknown
			s.Missing = append(s.Missing, "predicate placement proof")
		case PushdownRejected:
			if s.Status == ProvenSafe {
				s.Status = Unsafe
			}
		case PushdownCopied, PushdownPartiallyCopied:
			if s.Status == ProvenSafe {
				s.Status = ConditionallySafe
			}
			if d.Recheck == RecheckRequired {
				s.Proofs = append(s.Proofs, SafetyProof{d.PredicateID, "residual_recheck", "original predicate retained"})
			}
		}
	}
	return s
}

type PushdownOptions struct {
	ID       AttemptID
	Strategy string
}

// RewriteRule describes a semantic transformation over a logical query. Rules
// produce candidates; selection and execution are deliberately outside this API.
type RewriteRule interface {
	Name() string
	Match(*LogicalQuery) bool
	Apply(*LogicalQuery) (*RewriteResult, error)
}

// RewriteResult is the common result returned by any logical rewrite rule.
type RewriteResult struct {
	Strategy  string
	Base      *LogicalQuery
	Candidate *LogicalQuery
	Decisions []PushdownDecision
	Diff      QueryDiff
	Safety    SafetyAssessment
	Heuristic HeuristicAssessment
	Status    AttemptStatus
}

// RewriteEvaluation keeps multiple independent candidates for one immutable
// logical baseline. Selected is only an internal model choice.
type RewriteEvaluation struct {
	Base     *LogicalQuery
	Attempts []*RewriteResult
	Selected *RewriteResult
}

// EvaluateRewriteRules evaluates each matching rule against the same base.
func EvaluateRewriteRules(base *LogicalQuery, rules []RewriteRule) (*RewriteEvaluation, error) {
	if err := ValidateLogicalQuery(base); err != nil {
		return nil, err
	}
	e := &RewriteEvaluation{Base: base}
	for _, rule := range rules {
		if rule == nil || !rule.Match(base) {
			continue
		}
		result, err := rule.Apply(base)
		if err != nil {
			return nil, fmt.Errorf("apply rewrite %q: %w", rule.Name(), err)
		}
		if result == nil || result.Base != base {
			return nil, fmt.Errorf("rewrite %q returned invalid base", rule.Name())
		}
		e.Attempts = append(e.Attempts, result)
	}
	return e, nil
}

// PredicatePushdownRule adapts the initial pushdown implementation to the
// general rewrite interface.
type PredicatePushdownRule struct{ Options PushdownOptions }

func (r PredicatePushdownRule) Name() string {
	if r.Options.Strategy != "" {
		return r.Options.Strategy
	}
	return "predicate_pushdown/v1/conjunct_only"
}
func (r PredicatePushdownRule) Match(q *LogicalQuery) bool { return q != nil && len(q.Predicates) != 0 }
func (r PredicatePushdownRule) Apply(q *LogicalQuery) (*RewriteResult, error) {
	a, err := TryPredicatePushdown(q, r.Options)
	if err != nil {
		return nil, err
	}
	return &RewriteResult{Strategy: a.Strategy, Base: a.Base, Candidate: a.Candidate, Decisions: a.Decisions, Diff: a.Diff, Safety: a.Safety, Heuristic: a.Heuristic, Status: a.Status}, nil
}

func TryPredicatePushdown(base *LogicalQuery, opts PushdownOptions) (*PushdownAttempt, error) {
	if base == nil || base.Root == nil {
		return nil, errors.New("logicalir: nil base query")
	}
	if opts.Strategy == "" {
		opts.Strategy = "predicate_pushdown/v1/conjunct_only"
	}
	c := base.CloneForRewrite()
	a := &PushdownAttempt{ID: opts.ID, Strategy: opts.Strategy, Base: base, Candidate: c, Safety: SafetyAssessment{Status: HeuristicOnly}, Heuristic: HeuristicAssessment{IsHeuristic: true, Completeness: "partial"}}
	ids := make([]PredicateID, 0, len(base.Predicates))
	for id := range base.Predicates {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		p := base.Predicates[id]
		if p == nil {
			continue
		}
		refs := predicateReferences(p)
		from := base.Root.ID()
		d := PushdownDecision{PredicateID: id, FromNode: from, Action: PushdownUnknown, Reason: ReasonUnsupported, Recheck: RecheckRequired}
		if hasUnsafeBooleanForm(p.Expr) {
			d.Reason = ReasonUnsupported
		} else if j, target, ok := findInnerJoinTarget(c.Root, bindingRelations(base, refs)); ok {
			if j.JoinType != InnerJoin {
				// Outer joins preserve NULL-extended rows. Only an explicitly
				// NULL-rejecting predicate may be considered, and it remains a
				// residual because this rule does not prove join elimination.
				if !isNullRejected(p) {
					d.Reason = ReasonOuterJoinBarrier
				} else {
					d.Reason = ReasonUnsupported
				}
				a.Safety.SemanticRisk = append(a.Safety.SemanticRisk, "outer_join")
			} else {
				if hasSemanticBarrier(j, target) {
					d.Reason = ReasonUnsupported
					a.Decisions = append(a.Decisions, d)
					continue
				}
				d.ToNode = target
				d.Action = PushdownCopied
				d.Reason = ReasonSingleInput
				d.Confidence = 1
				d.Proof = "predicate references one inner-join input"
				d.Recheck = RecheckRequired
				c.Root = addFilterToRelation(c.Root, j.Relation, target, id)
				a.Diff.CopiedPredicates = append(a.Diff.CopiedPredicates, PredicateCopy{id, from, target, RecheckRequired})
			}
		} else {
			d.Reason = ReasonCrossRelation
		}
		a.Decisions = append(a.Decisions, d)
	}
	a.Status = AttemptComplete
	return a, nil
}

func predicateReferences(p *Predicate) []BindingID {
	if len(p.References) != 0 {
		return append([]BindingID(nil), p.References...)
	}
	seen := map[BindingID]bool{}
	var walk func(Expr)
	walk = func(e Expr) {
		if e.Binding != nil && !seen[*e.Binding] {
			seen[*e.Binding] = true
		}
		for _, c := range e.Children {
			walk(c)
		}
	}
	walk(p.Expr)
	out := make([]BindingID, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// bindingRelations resolves both table-qualified references (alias.column) and
// output-column aliases to the stable source relation identity. Builders should
// normally populate Predicate.References with BindingIDs; the fallback keeps
// alias-aware behavior for callers that only provide expression bindings.
func bindingRelations(q *LogicalQuery, refs []BindingID) []RelationID {
	seen := map[RelationID]bool{}
	for _, ref := range refs {
		if b, ok := q.Bindings[ref]; ok && b != nil && b.Relation != "" {
			seen[b.Relation] = true
			continue
		}
		name := string(ref)
		if i := strings.IndexByte(name, '.'); i > 0 {
			name = name[:i]
		}
		found := false
		for _, b := range q.Bindings {
			if b != nil && (b.Alias == string(ref) || b.Alias == name || b.Relation == RelationID(name)) {
				if b.Relation != "" {
					seen[b.Relation] = true
					found = true
				}
			}
		}
		if !found {
			seen[RelationID(ref)] = true
		}
	}
	out := make([]RelationID, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func hasUnsafeBooleanForm(e Expr) bool {
	if e.Kind == ExprOr || e.Kind == ExprUnary || e.Kind == ExprCall {
		return true
	}
	for _, c := range e.Children {
		if hasUnsafeBooleanForm(c) {
			return true
		}
	}
	return false
}

func isNullRejected(p *Predicate) bool {
	if p == nil {
		return false
	}
	if p.Nullability == NullRejecting {
		return true
	}
	if p.Nullability == NullPropagating {
		return true
	}
	return false
}

// hasSemanticBarrier prevents placement below operators that can change the
// observable row set or expression meaning. The logical IR intentionally
// reports an unknown decision until a dedicated proof rule handles them.
func hasSemanticBarrier(j *Join, target RelationID) bool {
	var n RelationNode
	if j != nil && j.Left != nil && containsRelation(j.Left, string(target)) {
		n = j.Left
	}
	if n == nil && j != nil {
		n = j.Right
	}
	var walk func(RelationNode) bool
	walk = func(x RelationNode) bool {
		switch x.(type) {
		case *Aggregate, *Limit, *SetOp:
			return true
		case *Filter:
			return walk(x.(*Filter).Input)
		case *Project:
			return walk(x.(*Project).Input)
		case *Sort:
			return walk(x.(*Sort).Input)
		}
		return false
	}
	return walk(n)
}

// findInnerJoinTarget locates the innermost join whose one input contains all
// referenced relations. A predicate referencing both inputs is left at its
// original scope.
func findInnerJoinTarget(root RelationNode, refs []RelationID) (*Join, RelationID, bool) {
	if len(refs) != 1 {
		return nil, "", false
	}
	want := string(refs[0])
	var walk func(RelationNode) (*Join, RelationID, bool)
	walk = func(n RelationNode) (*Join, RelationID, bool) {
		j, ok := n.(*Join)
		if !ok {
			return nil, "", false
		}
		if containsRelation(j.Left, want) {
			return j, j.Left.ID(), true
		}
		if containsRelation(j.Right, want) {
			return j, j.Right.ID(), true
		}
		if x, id, ok := walk(j.Left); ok {
			return x, id, true
		}
		return walk(j.Right)
	}
	return walk(root)
}

func containsRelation(n RelationNode, want string) bool {
	if n == nil {
		return false
	}
	nid := string(n.ID())
	if nid == want || strings.HasPrefix(want, nid+".") {
		return true
	}
	switch x := n.(type) {
	case *Join:
		return containsRelation(x.Left, want) || containsRelation(x.Right, want)
	case *Filter:
		return containsRelation(x.Input, want)
	case *Project:
		return containsRelation(x.Input, want)
	case *Aggregate:
		return containsRelation(x.Input, want)
	case *Sort:
		return containsRelation(x.Input, want)
	case *Limit:
		return containsRelation(x.Input, want)
	}
	return false
}

func addFilterToRelation(root RelationNode, joinID, target RelationID, predicate PredicateID) RelationNode {
	if j, ok := root.(*Join); ok && j.Relation == joinID {
		x := *j
		if j.Left.ID() == target {
			x.Left = &Filter{Relation: RelationID(string(target) + "/filter"), Input: j.Left, Predicates: []PredicateID{predicate}}
		} else if j.Right.ID() == target {
			x.Right = &Filter{Relation: RelationID(string(target) + "/filter"), Input: j.Right, Predicates: []PredicateID{predicate}}
		}
		return &x
	}
	switch x := root.(type) {
	case *Join:
		y := *x
		y.Left = addFilterToRelation(x.Left, joinID, target, predicate)
		y.Right = addFilterToRelation(x.Right, joinID, target, predicate)
		return &y
	case *Filter:
		y := *x
		y.Input = addFilterToRelation(x.Input, joinID, target, predicate)
		return &y
	case *Project:
		y := *x
		y.Input = addFilterToRelation(x.Input, joinID, target, predicate)
		return &y
	case *Aggregate:
		y := *x
		y.Input = addFilterToRelation(x.Input, joinID, target, predicate)
		return &y
	case *Sort:
		y := *x
		y.Input = addFilterToRelation(x.Input, joinID, target, predicate)
		return &y
	case *Limit:
		y := *x
		y.Input = addFilterToRelation(x.Input, joinID, target, predicate)
		return &y
	case *SetOp:
		y := *x
		y.Inputs = append([]RelationNode(nil), x.Inputs...)
		for i := range y.Inputs {
			y.Inputs[i] = addFilterToRelation(x.Inputs[i], joinID, target, predicate)
		}
		return &y
	}
	return root
}

func ValidateLogicalQuery(q *LogicalQuery) error {
	if q == nil || q.Root == nil {
		return errors.New("logicalir: query has no root")
	}
	if q.Root.ID() == "" {
		return errors.New("logicalir: root has no relation id")
	}
	for id := range q.Predicates {
		if id == "" {
			return fmt.Errorf("logicalir: empty predicate id")
		}
	}
	for id, p := range q.Predicates {
		if p == nil || p.ID != id {
			return fmt.Errorf("logicalir: predicate %q identity mismatch", id)
		}
	}
	for id, b := range q.Bindings {
		if b == nil || b.ID != id {
			return fmt.Errorf("logicalir: binding %q identity mismatch", id)
		}
	}
	for id, b := range q.Blocks {
		if b == nil || b.ID != id {
			return fmt.Errorf("logicalir: query block %q identity mismatch", id)
		}
	}
	return nil
}
