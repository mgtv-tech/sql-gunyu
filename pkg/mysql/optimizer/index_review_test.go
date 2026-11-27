package optimizer

import (
	"context"
	"math"
	"math/bits"
	"slices"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
)

type reviewDesign struct {
	name string
	keys []*globalIndexCandidate
}

func (r *indexMatrixRun) checkReview(f indexmatrix.ReviewFacts) {
	t, s := r.t, r.s
	if r.query == nil {
		return // An explicit pre-existing logical boundary was already checked.
	}
	r.checkReviewLogical()
	options := cost.RecommendationOptimizeOptions()
	options.PlanConstraints = r.constraints
	designs := []reviewDesign{{name: "D0"}}
	review := s.Review
	// These physical properties cannot be projected as different designs.
	// P18 lacks the applicable total key-width constraint.
	if !slices.Contains([]string{"P14", "P15", "P16", "P18"}, review.Group) {
		for i, k := range r.keys {
			if reviewHasExisting(s, s.Keys[i]) {
				continue
			}
			designs = append(designs, reviewDesign{s.Keys[i].String(), []*globalIndexCandidate{k}})
		}
		singles := slices.Clone(designs[1:])
		for mask := 1; mask < 1<<len(singles); mask++ {
			var design reviewDesign
			var names []string
			tables := map[string]bool{}
			for i, d := range singles {
				if mask&(1<<i) == 0 {
					continue
				}
				key := d.keys[0]
				if tables[key.Table] && review.Group != "J10" {
					break
				}
				tables[key.Table] = true
				design.keys = append(design.keys, key)
				names = append(names, d.name)
			}
			if len(design.keys) > 1 && len(design.keys) == bits.OnesCount(uint(mask)) {
				design.name = strings.Join(names, "+")
				designs = append(designs, design)
			}
		}
	}
	estimate := func(r *indexMatrixRun, d reviewDesign) (*cost.QueryPlanEstimate, error) {
		opts := options
		opts.PlanConstraints = r.constraints
		return r.backend.Optimize(context.Background(), r.query, designWithCandidates(r.design, d.keys), opts)
	}
	for _, d := range designs {
		t.Run(d.name, func(t *testing.T) {
			p, err := estimate(r, d)
			if err != nil || p == nil {
				t.Fatalf("model=%s revision=%s scope=WHOLE_QUERY unit=INTERNAL_COST_UNIT estimate unavailable: %+v %v", r.backend.Name(), cost.RecommendationModelVersion, p, err)
			}
			t.Logf("estimate_status valid=%v unsupported_scope=%v unsupported=%v", p.Valid, p.UnsupportedScope, p.Unsupported)
			if review.Unsupported != "" {
				if !p.UnsupportedScope || p.Valid || p.Root != nil || !slices.ContainsFunc(p.Unsupported, func(reason string) bool { return strings.Contains(reason, review.Unsupported) }) {
					t.Errorf("expected unsupported scope %q and no numerical plan, got %+v", review.Unsupported, p)
				}
				return
			}
			if s.Review.Group == "P16" || s.ID == "P14-prefix-like" {
				if p.Valid || !p.UnsupportedScope || p.Root != nil || !slices.ContainsFunc(p.Unsupported, func(w string) bool {
					return strings.Contains(w, "existing index key directions or prefix lengths")
				}) {
					t.Errorf("expected an explicit ordering boundary for unavailable physical key metadata: %+v", p)
				}
				return
			}
			if !p.Valid || p.Root == nil {
				t.Fatalf("invalid whole-query estimate; unsupported=%v warnings=%v", p.Unsupported, p.Warnings)
			}
			t.Logf("model=%s revision=%s scope=WHOLE_QUERY unit=INTERNAL_COST_UNIT design=%s indexes=%v accesses=%+v output=%d examined=%d cost=%g warnings=%v tree=%s",
				r.backend.Name(), cost.RecommendationModelVersion, d.name, p.UsedIndexes, collectStructuredPlanAccesses(p.Root), p.OutputRows, p.RowsExamined, p.TotalCost, p.Warnings, indexMatrixTree(p.Root))
			if d.name == "D0" {
				r.base = p
			} else if r.base != nil && r.base.OutputRows != p.OutputRows {
				t.Errorf("physical design changed logical output rows: D0=%d %s=%d", r.base.OutputRows, d.name, p.OutputRows)
			}
			if r.base != nil && r.base.PlanDigest == p.PlanDigest && math.Abs(p.TotalCost-r.base.TotalCost) > 1e-8 {
				t.Errorf("identical plan changed cost across physical designs: D0=%g %s=%g", r.base.TotalCost, d.name, p.TotalCost)
			}
			checkReviewWork(t, p.Root)
			for _, k := range d.keys {
				if globalCandidateUsedByPlan(k, p) && !slices.ContainsFunc(collectStructuredPlanAccesses(p.Root), func(a structuredPlanAccess) bool {
					return a.Database == k.Database && a.Table == k.Table && slices.Contains(a.Indexes, k.Index.Name)
				}) {
					t.Errorf("physical design key %s is marked used without an adopted access on %s.%s", k.Index.Name, k.Database, k.Table)
				}
			}
			r.checkReviewPlan(t, p, d, f)
		})
	}
	if s.Role != "positive" || r.base == nil && review.Group != "P16" {
		return
	}
	switch review.Group {
	case "P02", "P05", "P07", "J01", "SQ01", "SQ06", "P14", "P15", "P16":
		peer := newIndexMatrixRun(t, indexmatrix.ReviewPeer(s))
		for _, d := range designs {
			var other reviewDesign
			for _, k := range d.keys {
				i := slices.Index(r.keys, k)
				other.keys = append(other.keys, peer.keys[i])
			}
			a, errA := estimate(r, d)
			b, errB := estimate(peer, other)
			if review.Group == "P16" && errA == nil && errB == nil && a != nil && b != nil && a.UnsupportedScope && b.UnsupportedScope {
				if !slices.Equal(a.Unsupported, b.Unsupported) {
					t.Errorf("identical projected ordering inputs gave different limitations: %v vs %v", a.Unsupported, b.Unsupported)
				}
				continue
			}
			if errA != nil || errB != nil || a == nil || b == nil || !a.Valid || !b.Valid {
				t.Errorf("paired cost comparison %s unavailable: %v vs %v", d.name, errA, errB)
				continue
			}
			switch review.Group {
			case "P02":
				if a.OutputRows != b.OutputRows {
					t.Errorf("%s NULL changed positive IN output: A=%d B=%d", d.name, a.OutputRows, b.OutputRows)
				}
			case "P05":
				if b.OutputRows >= a.OutputRows {
					t.Errorf("%s overlapping union must admit fewer rows than the two disjoint uniform ranges: A=%d B=%d", d.name, a.OutputRows, b.OutputRows)
				}
			case "P07":
				if a.OutputRows <= 0 || b.OutputRows <= a.OutputRows {
					t.Errorf("%s null-safe equality must use NULL mass 10%% and non-NULL value mass 1%%: A=%d B=%d", d.name, a.OutputRows, b.OutputRows)
				}
			case "SQ06":
				if b.OutputRows != 100 || a.OutputRows != 1 || b.RowsExamined <= a.RowsExamined {
					t.Errorf("%s larger outer LIMIT must preserve additional dependent work: output=%d/%d examined=%d/%d", d.name, a.OutputRows, b.OutputRows, a.RowsExamined, b.RowsExamined)
				}
			case "J01", "SQ01":
				// Compare the same physical strategy only when it is actually chosen.
				x, y := reviewRepeatedWork(a.Root), reviewRepeatedWork(b.Root)
				t.Logf("paired %s repeated work A=%+v B=%+v", d.name, x, y)
				if x.alias != "" && x.alias == y.alias && x.op == y.op && x.scanned == y.scanned {
					t.Errorf("same dependent strategy did not change repeated work as driver cardinality changed: %+v vs %+v", x, y)
				}
			default:
				if a.PlanDigest != b.PlanDigest || a.OutputRows != b.OutputRows || a.TotalCost != b.TotalCost || a.RowsExamined != b.RowsExamined {
					t.Errorf("unavailable physical attribute changed identical projected inputs: %s vs %s", a.Root, b.Root)
				}
			}
		}
	}
}

func reviewHasExisting(s indexmatrix.Scenario, k indexmatrix.Key) bool {
	return strings.Contains(s.Baseline, ":"+k.String())
}

func checkReviewWork(t *testing.T, n *cost.PlanNode) {
	t.Helper()
	if n == nil {
		t.Fatal("missing work node")
	}
	if math.IsInf(n.TotalCost, 0) || math.IsNaN(n.TotalCost) || n.TotalCost < 0 || n.StartupCost < 0 || n.OutputRows < 0 || n.RowsExamined < 0 {
		t.Errorf("invalid physical quantities in %+v", n)
	}
	if n.Operator == cost.PlanSort && (len(n.Children) != 1 || n.Pipeline || n.TotalCost < n.Children[0].TotalCost || n.RowsExamined < n.Children[0].RowsExamined) {
		t.Errorf("blocking sort fails to account for its input: %s", indexMatrixTree(n))
	}
	if n.Operator == cost.PlanNestedLoopJoin && len(n.Children) == 2 && n.Children[1].Operator == cost.PlanParameterizedLookup {
		outer, probe := n.Children[0], n.Children[1]
		if probe.OutputRows > 0 && outer.OutputRows > 1 && n.RowsExamined < outer.RowsExamined+outer.OutputRows*probe.RowsExamined {
			t.Errorf("dependent JOIN undercounts repeated probes: child output=%d times per-invocation rows=%d, total examined=%d", outer.OutputRows, probe.RowsExamined, n.RowsExamined)
		}
	}
	for _, child := range n.Children {
		checkReviewWork(t, child)
	}
}

type repeatWork struct {
	op      cost.PlanOperator
	alias   string
	scanned int64
}

func reviewRepeatedWork(n *cost.PlanNode) repeatWork {
	if len(n.Children) == 2 {
		switch n.Operator {
		case cost.PlanNestedLoopJoin, cost.PlanBatchedKeyAccess, cost.PlanFirstMatch, cost.PlanCorrelatedSubquery:
			alias, _ := n.Children[1].Details["alias"].(string)
			return repeatWork{n.Operator, alias, n.RowsExamined - n.Children[0].RowsExamined}
		}
	}
	for _, child := range n.Children {
		if found := reviewRepeatedWork(child); found.alias != "" {
			return found
		}
	}
	return repeatWork{}
}

func (r *indexMatrixRun) checkReviewLogical() {
	t, s, q := r.t, r.s, r.query
	b := s.Review.Alternate
	switch s.Review.Group {
	case "J04", "J11", "J12":
		want := 1
		if s.ID == "J04-A" {
			want = 2
		}
		if s.ID == "J11-B" {
			want = 0
		}
		var got int
		for _, p := range q.Joins {
			if p.Op == parser.OpEQ {
				got++
			}
		}
		// An outer JOIN stores its edge on the preserved join node.
		if q.OuterJoin != nil {
			got = 0
			for _, p := range q.OuterJoin.Predicates {
				if p.Op == parser.OpEQ {
					got++
				}
			}
		}
		if s.ID == "J12-B" {
			want = 0
		}
		if got != want {
			t.Errorf("bound equality joins=%d, want %d: %+v", got, want, q.Joins)
		}
	case "J05":
		if stmt, ok := q.Statement.(*parser.SelectStmt); !ok || stmt.Where == nil {
			t.Error("missing outer predicate")
		} else if where := stmt.Where; where != nil {
			_, and := where.(*parser.BinaryOperationExpr)
			if !and || q.OuterJoin == nil {
				t.Error("expected WHERE and preserved LEFT JOIN")
			} else if b && len(q.OuterJoin.Residuals) > 0 || !b && len(q.OuterJoin.Residuals) == 0 {
				t.Errorf("PAID ON predicate moved to wrong join scope: %+v", q.OuterJoin)
			}
		}
	case "J06":
		want := parser.LeftJoin
		if b {
			want = parser.CrossJoin
		}
		if q.JoinTree == nil || q.JoinTree.JoinType != want || q.JoinTree.Left == nil || q.JoinTree.Right == nil {
			t.Errorf("join parentheses lost from logical tree: %+v", q.JoinTree)
		} else if b && q.JoinTree.Left.JoinType != parser.LeftJoin || !b && q.JoinTree.Right.JoinType != parser.CrossJoin {
			t.Errorf("nested join moved outside its parenthesized side: %+v", q.JoinTree)
		}
	case "SQ01", "SQ02", "SQ03", "SQ04", "SQ05", "SQ06", "SQ07", "SQ08", "SQ09", "SQ10", "SQ11":
		want := s.Review.Group != "SQ03" && s.Review.Group != "SQ04" && s.Review.Group != "SQ10" && s.ID != "SQ05-A" && s.ID != "SQ11-B"
		if len(q.Subqueries) != 1 {
			t.Errorf("missing distinct subquery block: %+v", q.Subqueries)
		} else if sub := q.Subqueries[0]; sub.Query == nil || sub.Correlated != want {
			t.Errorf("subquery correlation=%v want %v; %+v", sub.Correlated, want, sub)
		} else if s.Review.Group == "SQ02" && sub.Type != cost.SubqueryTypeNotExists || s.Review.Group == "SQ04" && sub.Type != cost.SubqueryTypeNotIn {
			t.Errorf("wrong negative subquery operator: %s", sub.Type)
		}
	case "G07":
		stmt, ok := q.Statement.(*parser.SelectStmt)
		if !ok || len(stmt.Fields.Fields) != 4 {
			t.Error("both frame projections must remain")
			return
		}
		rows, rok := stmt.Fields.Fields[2].Expr.(*parser.WindowFuncExpr)
		ranges, ook := stmt.Fields.Fields[3].Expr.(*parser.WindowFuncExpr)
		if !rok || !ook || rows.Spec.Frame == nil || ranges.Spec.Frame == nil || rows.Spec.Frame.Type == ranges.Spec.Frame.Type {
			t.Errorf("ROWS and RANGE frames were lost or merged: rows=%+v range=%+v", rows, ranges)
		}
	case "P05":
		dnf := q.Table.GetWhereDNF()
		if dnf == nil || len(dnf.Conjuncts) != 2 {
			t.Errorf("tenant conjunction and both OR range arms must remain bound: %+v", dnf)
		} else {
			for _, arm := range dnf.Conjuncts {
				if len(arm.GetEqCondsByCol("orders", "tenant_id")) != 1 || len(arm.GetRangeCondsByCol("orders", "priority")) != 2 {
					t.Errorf("OR arm lost tenant or priority evidence: %+v", arm)
				}
			}
		}
	case "P10":
		stmt, ok := q.Statement.(*parser.SelectStmt)
		if !ok {
			t.Error("expected SELECT")
			return
		}
		and, ok := stmt.Where.(*parser.BinaryOperationExpr)
		if !ok || and.Op != parser.OpLogicAnd {
			t.Error("tuple predicate missing outer AND")
			return
		}
		tuple, ok := and.R.(*parser.BinaryOperationExpr)
		if !ok || tuple.Op != parser.OpGT {
			t.Error("tuple comparison lost from AST")
			return
		}
		row, ok := tuple.L.(*parser.RowExpr)
		if !ok || len(row.Values) != 2 {
			t.Error("tuple comparison replaced the two-column row constructor")
			return
		}
		c1, k1 := row.Values[0].(*parser.ColumnNameExpr)
		c2, k2 := row.Values[1].(*parser.ColumnNameExpr)
		if !k1 || !k2 || c1.Name.Name.L != "created_at" || c2.Name.Name.L != "id" {
			t.Errorf("row constructor columns reordered: %v", row.Values)
		}
	}
}

func (r *indexMatrixRun) checkReviewPlan(t *testing.T, p *cost.QueryPlanEstimate, d reviewDesign, f indexmatrix.ReviewFacts) {
	t.Helper()
	s := r.s
	has := func(op cost.PlanOperator) bool { return planHasOperator(p.Root, op) }
	b := s.Review.Alternate
	use := func(index string) bool {
		return slices.ContainsFunc(p.UsedIndexes, func(k cost.IndexRef) bool { return strings.EqualFold(index, k.Name) })
	}
	switch s.Review.Group {
	case "J03":
		if has(cost.PlanSemiJoin) || has(cost.PlanFirstMatch) {
			t.Error("ordinary JOIN must preserve event and item multiplicity")
		}
	case "J04", "J11", "J12":
		var visit func(*cost.PlanNode)
		visit = func(n *cost.PlanNode) {
			if b && n.Details["alias"] == "o" && n.Operator == cost.PlanParameterizedLookup {
				if s.Review.Group != "J04" {
					method, _ := n.Details["access_method"].(string)
					if method == "ref" || method == "eq_ref" {
						t.Errorf("missing equality edge cannot license an equality lookup: %s", n)
					}
				} else if prefix, _ := globalDetailInt64(n.Details["matched_prefix"]); prefix >= 2 {
					t.Errorf("orders tenant/customer equality prefix was invented: %v", n.Details)
				}
			}
			for _, c := range n.Children {
				visit(c)
			}
		}
		visit(p.Root)
		if s.ID == "J12-B" && (has(cost.PlanHashJoin) || !slices.ContainsFunc(p.Warnings, func(w string) bool { return strings.Contains(strings.ToLower(w), "non-equality") })) {
			t.Errorf("theta join requires a non-equality limitation without an equi-hash path: %v", p.Warnings)
		}
	case "J05", "J06":
		if !b && !has(cost.PlanLeftOuterJoin) {
			t.Error("lost preserved side of LEFT JOIN")
		}
		if s.ID == "J06-B" && (!has(cost.PlanLeftOuterJoin) || p.Root.Operator == cost.PlanLeftOuterJoin) {
			t.Error("the parent INNER JOIN must consume the nested LEFT JOIN")
		}
	case "J07", "J08":
		if p.OutputRows > 20 {
			t.Error("LIMIT applied to wrong output scope")
		}
		if !has(cost.PlanSort) {
			order := p.Root.Properties.Ordering
			require := []cost.OrderKey{{Table: "o", Column: "created_at", Direction: "DESC"}, {Table: "o", Column: "id", Direction: "DESC"}}
			if s.ID == "J07-B" {
				require[0] = cost.OrderKey{Table: "c", Column: "tier", Direction: "DESC"}
			}
			if s.ID == "J07-detail-order" {
				require = append([]cost.OrderKey{{Table: "i", Column: "price", Direction: "DESC"}}, require[1])
			}
			if s.Review.Group == "J08" || s.ID == "J07-detail-order" {
				require = append(require, cost.OrderKey{Table: "i", Column: "id", Direction: "DESC"})
			}
			for i := range require {
				for _, table := range r.query.Tables {
					if require[i].Table == table.Alias {
						require[i].Table = cost.VirtualRelationKey(table.Node)
						break
					}
				}
			}
			if len(order) < len(require) || !slices.Equal(order[:len(require)], require) {
				t.Errorf("LIMIT has no proof of full order %v (has %v)", require, order)
			}
		}
	case "J09":
		for _, a := range collectStructuredPlanAccesses(p.Root) {
			if a.Table != "order_items" {
				continue
			}
			for _, k := range d.keys {
				if k.Table == "order_items" && slices.Contains(a.Indexes, k.Index.Name) && a.Alias != "i" {
					t.Errorf("item lookup attributed to the wrong occurrence: %+v", a)
				}
			}
		}
	case "J10":
		for _, a := range collectStructuredPlanAccesses(p.Root) {
			if a.Table == "events" && (a.Alias != "p" && a.Alias != "v") {
				t.Errorf("unbound self-join occurrence: %+v", a)
			}
		}
		if lookup := findReviewNode(p.Root, func(n *cost.PlanNode) bool {
			keys, _ := n.Details["constant_keys"].([]string)
			return n.Details["alias"] == "v" && slices.Contains(keys, "event_type")
		}); lookup != nil {
			t.Errorf("v lookup used the p-only event_type predicate: %s", lookup)
		}
	case "SQ01", "SQ02", "SQ03", "SQ04", "SQ09", "SQ10":
		if p.OutputRows > 10000 {
			t.Errorf("membership multiplied customers, output=%d", p.OutputRows)
		}
		if s.Review.Group == "SQ02" {
			if p.OutputRows == 0 {
				t.Error("NOT EXISTS incorrectly applied NULL poisoning")
			}
			if findReviewNode(p.Root, func(n *cost.PlanNode) bool { return n.Details["null_aware"] == true }) != nil {
				t.Error("NOT EXISTS has NOT IN null-aware annotation")
			}
		}
		if s.Review.Group == "SQ04" && findReviewNode(p.Root, func(n *cost.PlanNode) bool { return n.Details["null_aware"] == true }) == nil {
			t.Error("nullable NOT IN lacks null-aware evidence")
		}
		if s.Review.Group == "SQ10" && b {
			for _, a := range collectStructuredPlanAccesses(p.Root) {
				if a.Table == "order_items" && a.Method == "range" && slices.ContainsFunc(d.keys, func(k *globalIndexCandidate) bool {
					return k.Table == "order_items" && k.Columns[0] == "price" && slices.Contains(a.Indexes, k.Index.Name)
				}) {
					t.Errorf("ordinary price key treated as ABS(price) range: %+v", a)
				}
			}
		}
		if s.Review.Group == "SQ04" && (p.OutputRows == 0) != b {
			t.Errorf("NOT IN result does not reflect the presence of NULL: output=%d NULLs=%d", p.OutputRows, f["inner_NULL"])
		}
		if s.Review.Group == "SQ09" && p.OutputRows > 50 {
			t.Error("outer LIMIT must apply to distinct customers")
		}
	case "SQ05":
		if has(cost.PlanScalarSubqueryOnce) == b {
			t.Errorf("scalar ONCE incorrectly classified: correlated=%v", b)
		}
	case "SQ06", "SQ08":
		n := findPlanNode(p.Root, cost.PlanCorrelatedSubquery)
		if n == nil || len(n.Children) != 2 {
			t.Error("select-list scalar's dependent producer missing from work plan")
		} else {
			a, i := n.Children[0], n.Children[1]
			if i.RowsExamined > 0 && (n.RowsExamined <= a.RowsExamined || n.TotalCost <= a.TotalCost) {
				t.Errorf("select-list producer work omitted: parent=%s outer=%s inner=%s", n, a, i)
			}
			if executions, ok := n.Details["executions"].(int64); !ok || executions != a.OutputRows || n.OutputRows != a.OutputRows {
				t.Errorf("projection must run once per emitted outer row: executions=%v outer=%d output=%d", n.Details["executions"], a.OutputRows, n.OutputRows)
			}
			wantRows := a.RowsExamined + a.OutputRows*i.RowsExamined
			wantCost := a.TotalCost + float64(a.OutputRows)*i.TotalCost
			if n.RowsExamined != wantRows || math.Abs(n.TotalCost-wantCost) > 1e-9*wantCost {
				t.Errorf("projection work must include every probe: analyzed rows/cost=%d/%g, want %d/%g", n.RowsExamined, n.TotalCost, wantRows, wantCost)
			}
			if s.Review.Group == "SQ06" && (i.Operator != cost.PlanGroup || i.OutputRows != 1) {
				t.Errorf("a SUM probe must preserve its scalar aggregation: %s", i)
			}
			if s.Review.Group == "SQ08" && d.name == s.Keys[1].String() {
				sorted := findPlanNode(i, cost.PlanSort) != nil
				if i.Operator != cost.PlanLimit || i.OutputRows != 1 || sorted != b || (i.RowsExamined > 1) != b {
					t.Errorf("complete key must stop after one row only for the matching order: %s", i)
				}
			}
		}
		if s.ID == "SQ08-B" && !has(cost.PlanSort) {
			t.Error("plain ascending key cannot supply inner DESC/ASC order")
		}
	case "SQ07":
		for _, a := range collectStructuredPlanAccesses(p.Root) {
			if a.Alias == "o" && a.Method == "range" && len(d.keys) == 1 && (slices.Equal(d.keys[0].Columns, []string{"amount"}) || b && slices.Equal(d.keys[0].Columns, []string{"tenant_id"})) {
				t.Errorf("unsafe partial range for scalar predicate: %+v", a)
			}
		}
	case "SQ12":
		if b && (!has(cost.PlanDerivedScan) || !has(cost.PlanLimit)) {
			t.Error("lost derived producer LIMIT boundary")
		}
		if b && len(d.keys) == 1 && slices.Equal(d.keys[0].Columns, []string{"tenant_id", "priority"}) {
			for _, a := range collectStructuredPlanAccesses(p.Root) {
				if slices.Contains(a.Indexes, d.keys[0].Index.Name) && a.Method == "range" {
					t.Errorf("consumer priority crossed LIMIT: %+v", a)
				}
			}
		}
	case "SQ13":
		if !has(cost.PlanGroup) {
			t.Error("nested aggregation work omitted")
		}
	case "SQ14":
		if b && !has(cost.PlanAppend) {
			t.Error("second CTE consumer absent from plan")
		}
	case "G01", "G02", "G08":
		g := findPlanNode(p.Root, cost.PlanGroup)
		if g == nil || (s.Review.Group == "G02" && g.OutputRows != 1) {
			t.Errorf("aggregation output semantics missing: %+v", g)
		}
		if s.ID == "G01-B" && use("existing_group_interrupted") && !has(cost.PlanSort) && g != nil && g.Pipeline {
			t.Error("unfixed status breaks streaming customer_id grouping for the existing index")
		}
		if s.Review.Group == "G08" && !has(cost.PlanSort) {
			t.Error("SUM alias ordering has no sort")
		}
		if s.ID == "G02-B" && g != nil && len(g.Children) > 0 && g.Children[0].OutputRows > 0 {
			t.Errorf("empty tenant produced aggregate input rows: %d", g.Children[0].OutputRows)
		}
	case "G03":
		n := findPlanNode(p.Root, cost.PlanDistinct)
		if n == nil || len(n.Children) != 1 || n.OutputRows > n.Children[0].OutputRows {
			t.Errorf("DISTINCT work or output boundary missing: %+v", n)
		}
	case "G04":
		want := cost.PlanOperator(cost.PlanAppend)
		if b {
			want = cost.PlanUnionDistinct
		}
		n := findPlanNode(p.Root, want)
		if n == nil || len(n.Children) != 2 {
			t.Errorf("expected both branches under %s", want)
		} else if input := n.Children[0].OutputRows + n.Children[1].OutputRows; n.OutputRows > input || !b && n.OutputRows != input || b && n.TotalCost <= n.Children[0].TotalCost+n.Children[1].TotalCost {
			t.Errorf("set operator did not account for branch cardinalities or deduplication work: %s", indexMatrixTree(n))
		}
	case "G05":
		if p.OutputRows != f["output_rows"] || b && !has(cost.PlanLimit) {
			t.Errorf("expected branch/global Top-N output %d, got %d", f["output_rows"], p.OutputRows)
		}
		if !b && len(p.Root.Properties.Ordering) != 0 {
			t.Error("unordered append inherited global order from a single branch")
		}
		if b && (p.Root.Operator != cost.PlanLimit || len(p.Root.Children) != 1 ||
			(p.Root.Children[0].Operator != cost.PlanSort && len(p.Root.Children[0].Properties.Ordering) < 2)) {
			t.Error("global Top-N lacks full combined ordering proof")
		}
	case "G06":
		n := findPlanNode(p.Root, cost.PlanWindow)
		if n == nil || p.OutputRows > 20 || !has(cost.PlanSort) {
			t.Error("missing window and final ORDER BY/LIMIT work")
		}
		if n != nil {
			if len(n.Children) != 1 || n.OutputRows != n.Children[0].OutputRows || p.RowsExamined < n.RowsExamined ||
				findReviewNode(n, func(node *cost.PlanNode) bool { return node.Operator == cost.PlanLimit }) != nil {
				t.Error("final LIMIT pruned the window input or lost its work")
			}
			if use("existing_window_interleaved") && n.Details["sort_reused"] == true {
				t.Error("interleaved event time cannot supply contiguous user partitions")
			}
			if sort := findPlanNode(p.Root, cost.PlanSort); sort != nil && !planHasOperator(sort, cost.PlanWindow) {
				t.Error("final order cannot be satisfied by a sort strictly below window numbering")
			}
		}
	case "G07":
		if !has(cost.PlanWindow) {
			t.Error("lost window computation")
		}
	case "P01":
		if p.OutputRows != 20 {
			t.Errorf("Top-N output=%d, want 20", p.OutputRows)
		}
		if len(d.keys) == 0 {
			if !has(cost.PlanSort) {
				t.Error("Top-N baseline should sort")
			}
		} else if slices.Equal(d.keys[0].Columns, s.Keys[0].Columns) && (b && !has(cost.PlanSort) || !b && (!use(d.keys[0].Index.Name) || has(cost.PlanSort))) {
			t.Error("status-prefix IN cardinality does not match suffix ordering")
		} else if slices.Equal(d.keys[0].Columns, s.Keys[1].Columns) {
			if !use(d.keys[0].Index.Name) || has(cost.PlanSort) {
				t.Error("order-first index should be used and supply order without a sort")
			}
			if r.base != nil && (p.RowsExamined >= r.base.RowsExamined || p.TotalCost >= r.base.TotalCost) {
				t.Error("ordered Top-N should reduce examined rows and whole-query cost compared with the baseline")
			}
		}
	case "P04", "P09", "P13":
		for _, a := range collectStructuredPlanAccesses(p.Root) {
			if b && slices.ContainsFunc(a.Indexes, func(name string) bool {
				return slices.ContainsFunc(d.keys, func(k *globalIndexCandidate) bool {
					return k.Index.Name == name && (k.Columns[0] == "email" || s.Review.Group == "P04" && k.Columns[len(k.Columns)-1] == "email" && a.Method == "range")
				})
			}) && (a.Method == "range" || a.Method == "ref" || a.Method == "eq_ref") {
				t.Errorf("predicate without compatible string-prefix evidence produced a point/range lookup: %+v", a)
			}
		}
	case "P06", "P08":
		if b && p.OutputRows != 0 {
			t.Errorf("logically empty predicate estimated %d rows", p.OutputRows)
		}
	case "P11":
		if ((!b && s.Role != "boundary") && p.OutputRows > 1) || ((b || s.Role == "boundary") && p.OutputRows <= 1) {
			t.Errorf("nullable UNIQUE single-row bound misapplied, output=%d", p.OutputRows)
		}
	case "P12":
		if b && use("idx_tenant_status_created") {
			t.Error("IGNORE INDEX changed neither baseline nor candidate availability")
		}
		if !b && d.name == "D0" && !use("idx_tenant_status_created") {
			t.Error("baseline did not adopt existing complete serving design")
		}
	case "P17":
		if s.ID == "P17-direct-column" && !use("existing_generated_date") {
			t.Error("direct generated-column predicate did not adopt existing key")
		}
		if s.Role != "boundary" {
			for _, a := range collectStructuredPlanAccesses(p.Root) {
				if a.Method == "eq_ref" && use("existing_generated_date") {
					t.Error("general DATE wrapper represented as a proven generated-column point lookup")
				}
			}
		}
	}
}

func findReviewNode(n *cost.PlanNode, matches func(*cost.PlanNode) bool) *cost.PlanNode {
	if n == nil || matches(n) {
		return n
	}
	for _, child := range n.Children {
		if found := findReviewNode(child, matches); found != nil {
			return found
		}
	}
	return nil
}
