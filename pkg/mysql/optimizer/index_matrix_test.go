package optimizer

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
)

type indexMatrixRun struct {
	t           *testing.T
	s           indexmatrix.Scenario
	ctx         *AnalyzeContext
	query       *cost.LogicalQuery
	backend     *cost.InternalWhatIfBackend
	design      *cost.PhysicalDesign
	constraints *cost.PlanConstraints
	base        *cost.QueryPlanEstimate
	keys        []*globalIndexCandidate
}

func TestWholeQueryIndexRecommendationMatrix(t *testing.T) {
	for _, s := range indexmatrix.Select(t, os.Getenv("INDEX_CASE"), false) {
		t.Run(s.ID, func(t *testing.T) {
			if s.Review != nil {
				f := indexmatrix.LogReview(t, s, "./pkg/mysql/optimizer", "TestWholeQueryIndexRecommendationMatrix")
				newIndexMatrixRun(t, s).checkReview(f)
				return
			}
			fact := indexmatrix.DataFacts(s)
			t.Logf("profile=%s catalog=%s visible=%s data=%+v keys=%v baseline=%s expect=%s SQL=%s",
				s.Profile, s.CatalogID(), indexmatrix.Visible(s), fact, s.Keys, s.Baseline, s.Expect, s.SQL)
			r := newIndexMatrixRun(t, s)
			r.check(fact)
		})
	}
}

func newIndexMatrixRun(t *testing.T, s indexmatrix.Scenario) *indexMatrixRun {
	t.Helper()
	infos := map[relation.Key]*db.TableInfo{}
	provider := indexmatrix.Provider{Tables: map[string]*db.TableInfo{}}
	for _, i := range indexmatrix.Infos(s) {
		infos[relation.Key{Database: i.Meta.Schema, Table: i.Meta.Name}] = i
		provider.Tables[i.Meta.Name] = i
	}
	parsed, err := parser.ParseOneStmt(s.SQL)
	if err != nil {
		t.Fatal(err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(parsed)
	vt, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).
		WithCanonicalizer(relation.MustCanonicalizer(1)).WithColumnProvider(provider).BuildVirtualTable(stmt)
	if err != nil {
		t.Fatal(err)
	}
	ctx := &AnalyzeContext{SQL: s.SQL, Stmt: stmt, Schema: indexmatrix.Database, Language: "en", VTable: vt, AllPhyTables: vt.AllPhysicalTables(),
		TableInfos: infos, OptimizationConfig: DefaultOptimizationConfig(), EnabledRules: map[string]bool{"table_index": true}}
	logical, err := cost.BuildLogicalQuery(stmt, vt)
	if s.ID == "J11-B" {
		if err == nil || !strings.Contains(err.Error(), "cartesian JOIN without an ON predicate") {
			t.Fatalf("disconnected graph must retain the current explicit Cartesian JOIN limitation: %v", err)
		}
		t.Logf("explicit logical planning limit: %v", err)
		return &indexMatrixRun{t: t, s: s, ctx: ctx}
	}
	if err != nil {
		t.Fatal(err)
	}
	r := &indexMatrixRun{t: t, s: s, ctx: ctx, query: logical, backend: cost.NewInternalWhatIfBackend(nil, infos),
		design: cost.NewPhysicalDesign(infos), constraints: cost.BuildPlanConstraints(vt)}
	for i, k := range s.Keys {
		ref := relation.Key{Database: indexmatrix.Database, Table: k.Table}
		index, err := infos[ref].BuildVirtualIndex(k.Table, k.Columns, false)
		if err != nil {
			t.Fatalf("build %s: %v", k, err)
		}
		r.keys = append(r.keys, &globalIndexCandidate{IssueID: fmt.Sprintf("I%d", i), SuggestionID: fmt.Sprintf("S%d", i),
			Relation: ref, Database: ref.Database, Table: k.Table, Columns: k.Columns, Index: index})
	}
	if s.Review == nil {
		r.base = r.plan("baseline")
	}
	return r
}

func (r *indexMatrixRun) plan(name string, keys ...*globalIndexCandidate) *cost.QueryPlanEstimate {
	r.t.Helper()
	options := cost.RecommendationOptimizeOptions()
	options.PlanConstraints = r.constraints
	p, err := r.backend.Optimize(context.Background(), r.query, designWithCandidates(r.design, keys), options)
	if err != nil || p == nil || !p.Valid || p.Root == nil {
		r.t.Fatalf("%s: invalid model estimate %+v: %v", name, p, err)
	}
	r.t.Logf("%s: %s used=%v warnings=%v; %s", name, p.Root, p.UsedIndexes, p.Warnings, indexMatrixTree(p.Root))
	if math.IsNaN(p.TotalCost) || math.IsInf(p.TotalCost, 0) || p.TotalCost < 0 || p.RowsExamined < 0 || p.OutputRows < 0 {
		r.t.Errorf("%s: invalid physical quantities: %+v", name, p)
	}
	if r.base != nil && r.base.OutputRows != p.OutputRows {
		r.t.Errorf("%s: physical design changed logical output rows from %d to %d", name, r.base.OutputRows, p.OutputRows)
	}
	return p
}

func indexMatrixTree(n *cost.PlanNode) string {
	var children []string
	for _, c := range n.Children {
		children = append(children, indexMatrixTree(c))
	}
	return fmt.Sprintf("%s flow=%v startup=%.4f costRows=%d order=%v details=%v children=[%s]",
		n, n.Pipeline, n.StartupCost, n.CostRows, n.Properties.Ordering, n.Details, strings.Join(children, "; "))
}

func (r *indexMatrixRun) used(p *cost.QueryPlanEstimate, i int, want bool) {
	r.t.Helper()
	c := r.keys[i]
	got := globalCandidateUsedByPlan(c, p)
	access := slices.ContainsFunc(collectStructuredPlanAccesses(p.Root), func(a structuredPlanAccess) bool {
		return a.Database == c.Database && a.Table == c.Table && slices.Contains(a.Indexes, c.Index.Name)
	})
	if got != want || access != want {
		r.t.Errorf("adoption for %s: plan=%v access node=%v want=%v", r.s.Keys[i], got, access, want)
	}
}

func (r *indexMatrixRun) check(f indexmatrix.Facts) {
	t, s := r.t, r.s
	positive := s.Role == "positive"
	if s.Group == 20 {
		r.checkSearch()
		return
	}
	if s.Group == 17 {
		r.checkUnionSources()
		return
	}
	var plans []*cost.QueryPlanEstimate
	for i, k := range r.keys {
		plans = append(plans, r.plan(s.Keys[i].String(), k))
	}
	a := plans[0]
	switch s.Group {
	case 1, 8:
		b := plans[1]
		both := r.plan("A+B", r.keys...)
		r.used(a, 0, true)
		r.used(b, 1, true)
		if !planHasOperator(a.Root, cost.PlanSort) || planHasOperator(b.Root, cost.PlanSort) {
			t.Error("range path must sort; ordered path must provide the full order")
		}
		wantOrdered := s.Group == 8 || positive
		want := a
		winner := 0
		if wantOrdered {
			want = b
			winner = 1
		}
		r.used(both, winner, true)
		r.used(both, 1-winner, false)
		if (b.TotalCost < a.TotalCost) != wantOrdered || both.TotalCost != want.TotalCost || both.TotalCost >= r.base.TotalCost {
			t.Errorf("expected ordered winner=%v; baseline=%g range=%g ordered=%g combined=%g", wantOrdered, r.base.TotalCost, a.TotalCost, b.TotalCost, both.TotalCost)
		}
		if absRows(a.RowsExamined-f.Qualifying) > 1 || a.OutputRows != 20 || b.OutputRows != 20 {
			t.Errorf("range examined=%d, want %d (+/-1); estimated LIMIT output A=%d B=%d, want 20",
				a.RowsExamined, f.Qualifying, a.OutputRows, b.OutputRows)
		}
		if s.Group == 1 {
			if absRows(b.RowsExamined-f.Nth) > max(2, f.Nth/1000) ||
				!slices.ContainsFunc(collectStructuredPlanAccesses(b.Root), func(a structuredPlanAccess) bool {
					return a.Table == "orders" && a.Method == "ref"
				}) {
				t.Errorf("ordered estimate examined %d, want equality-prefix traversal near %d from the known residual rate", b.RowsExamined, f.Nth)
			}
		} else {
			// The independent row order changes, but is outside the
			// fixture's model boundary. Compare on the same inputs with
			// each plan selected independently; no exact distance oracle.
			for _, peer := range indexmatrix.Cases() {
				if peer.Group != 8 || peer.ID == s.ID {
					continue
				}
				compare := newIndexMatrixRun(t, peer)
				other := compare.plan("same visible marginals, different hidden order", compare.keys[1])
				if b.RowsExamined != other.RowsExamined || b.TotalCost != other.TotalCost || b.OutputRows != other.OutputRows ||
					b.PlanDigest != other.PlanDigest {
					t.Errorf("unseen ordering changed the estimate: %s vs %s", b.Root, other.Root)
				}
			}
		}
	case 2, 4:
		b := plans[1]
		r.used(a, 0, true)
		r.used(b, 1, true)
		if sort := findPlanNode(a.Root, cost.PlanSort); sort == nil || sort.Pipeline || len(sort.Children) != 1 ||
			sort.Children[0].OutputRows < f.Qualifying-2 || sort.RowsExamined != sort.Children[0].RowsExamined ||
			sort.TotalCost <= sort.Children[0].TotalCost || sort.StartupCost != sort.TotalCost || a.TotalCost != sort.TotalCost {
			t.Error("filter-only index must sort all qualifying rows and pay blocking startup work before LIMIT")
		}
		streams := s.Group == 2 || positive
		if hasSort := planHasOperator(b.Root, cost.PlanSort); hasSort == streams {
			t.Errorf("ordered design filesort=%v; expected streaming=%v", hasSort, streams)
		}
		limit := int64(20)
		if s.Group == 4 {
			limit = 12
		}
		if positive {
			if b.OutputRows != limit || b.RowsExamined < limit || b.RowsExamined > limit+1 || b.TotalCost >= a.TotalCost {
				t.Error("ordered early LIMIT must emit 20 and cost less than full-input filesort")
			}
		} else {
			wantRows := limit
			if s.ID == "02-beyond" {
				wantRows = 0
			}
			if b.OutputRows != wantRows || b.RowsExamined < f.Prefix-2 || b.RowsExamined > f.Prefix+2 {
				t.Errorf("full work requires %d examined and %d returned", f.Prefix, wantRows)
			}
		}
	case 3:
		r.used(a, 0, true)
		sort := findPlanNode(a.Root, cost.PlanSort)
		if positive {
			order := a.Root.Properties.Ordering
			if sort != nil || a.RowsExamined > 21 || len(order) < 2 || order[0].Column != "created_at" || order[1].Column != "amount" ||
				order[0].Direction != "DESC" || order[1].Direction != "DESC" {
				t.Error("complete reverse order must contain both DESC keys and stop early")
			}
		} else if sort == nil || sort.Pipeline || a.RowsExamined < f.Prefix-2 {
			t.Error("mixed directions cannot use the full ascending key without a blocking sort")
		}
	case 6:
		r.used(a, 0, true)
		if a.TotalCost >= r.base.TotalCost || a.RowsExamined > max(1, f.Qualifying*2) || a.RowsExamined < 1 {
			t.Error("cold path must use the index and evaluate about 1% of each table")
		}
		if (r.base.TotalCost-a.TotalCost > 1000) != positive {
			t.Error("absolute cost saved should exceed 1000 work units only at large scale (over 99k fewer predicate evaluations)")
		}
	case 7:
		r.used(a, 0, true)
		// The production dive combines one sampled selectivity per key
		// column. Joint frequencies are visible in raw rows but are not
		// used for conjunct cardinality; independent margins give 600.
		want := f.Marginals[0] * f.Marginals[1] / f.Rows
		if absRows(a.RowsExamined-want) > 1 || a.TotalCost >= r.base.TotalCost {
			t.Errorf("expected marginal-only sampled estimate near %d, actual logical joint is %d", want, f.Qualifying)
		}
		info := r.ctx.TableInfos[relation.Key{Database: indexmatrix.Database, Table: "customers"}]
		var sampleRows, joint int64
		for _, p := range info.Stats.PageSamples {
			for _, row := range p.Rows {
				sampleRows++
				if row["region"] == "NORTH" && row["tier"] == int64(3) {
					joint++
				}
			}
		}
		if sampleRows == 0 || joint*f.Rows < f.Qualifying*sampleRows/2 || joint*f.Rows > f.Qualifying*sampleRows*2 {
			t.Errorf("raw samples do not carry the independent joint: %d/%d versus %d/%d", joint, sampleRows, f.Qualifying, f.Rows)
		}
	case 9:
		r.used(a, 0, true)
		if a.RowsExamined > f.Qualifying*2 || a.RowsExamined < f.Qualifying/2 {
			t.Error("changing projection must preserve predicate access and its cardinality")
		}
		// The projection delta is checked across independent Agent reports.
		if next := a.TotalCost / float64(a.RowsExamined); (next < 0.15) != positive {
			t.Errorf("covered path should be near per-key CPU charge (.1), lookup path above it; cost/key=%g", next)
		}
	case 10:
		b, c := plans[1], plans[2]
		r.used(b, 1, true)
		r.used(c, 2, true)
		pagesB, pagesC := r.keys[1].Index.GetStatistics().LeafPages, r.keys[2].Index.GetStatistics().LeafPages
		if pagesB >= pagesC || b.TotalCost >= c.TotalCost || b.TotalCost >= a.TotalCost ||
			absRows(b.RowsExamined-f.Qualifying) > 1 || absRows(c.RowsExamined-f.Qualifying) > 1 {
			t.Errorf("narrow cover must save read work against lookup, wide cover (%d vs %d leaf pages), at %d qualifying rows", pagesB, pagesC, f.Qualifying)
		}
		r.used(a, 0, true)
		if absRows(a.RowsExamined-f.Qualifying) > 1 {
			t.Errorf("filter-only candidate should fetch rows at the %d-entry match volume", f.Qualifying)
		}
		widthPenalty := c.TotalCost - b.TotalCost
		// Reading the wider leaf adds page work; per-key CPU is unchanged.
		// A larger matching range must magnify the absolute width penalty.
		if (widthPenalty > 20) == positive {
			t.Errorf("wide covering read overhead %g should be materially larger in the dense range", widthPenalty)
		}
	case 11:
		r.used(a, 0, positive)
		if positive {
			if a.TotalCost >= r.base.TotalCost {
				t.Error("added equivalent key should help without an existing index")
			}
		} else if !slices.ContainsFunc(r.base.UsedIndexes, func(i cost.IndexRef) bool {
			return i.Relation == r.keys[0].Relation && i.Name == "existing_event_type"
		}) || a.TotalCost != r.base.TotalCost {
			t.Error("existing equivalent key must remain the cost baseline with no incremental benefit")
		}
	case 13:
		b := plans[1]
		both := r.plan("bound and range-first", r.keys...)
		// Compare range layouts (the candidate design is fixed in both
		// scenarios); if a layout is ignored its plan remains the baseline.
		r.used(b, 1, true)
		if positive {
			r.used(a, 0, true)
			r.used(both, 0, true)
			if a.RowsExamined >= b.RowsExamined || a.TotalCost >= b.TotalCost {
				t.Error("equality prefix must reduce range work")
			}
		} else {
			r.used(both, 1, true)
			if r.base.RowsExamined != a.RowsExamined {
				t.Error("unbound leading key must not be credited with range pruning")
			}
			if b.RowsExamined >= a.RowsExamined || b.TotalCost >= a.TotalCost {
				t.Error("unfixed leading key cannot narrow the range")
			}
		}
	case 14:
		both := r.plan("both OR keys", r.keys...)
		if positive {
			for i := range r.keys {
				r.used(both, i, true)
			}
			if both.RowsExamined >= a.RowsExamined || both.RowsExamined >= plans[1].RowsExamined || both.TotalCost >= r.base.TotalCost {
				t.Error("legal index merge union must beat incomplete branches")
			}
		} else {
			for i := range r.keys {
				r.used(both, i, false)
			}
			if both.TotalCost != r.base.TotalCost || both.RowsExamined != r.base.RowsExamined {
				t.Error("partial OR must not be evaluated as a safe union")
			}
		}
		r.checkORGeneration(positive)
	case 15:
		r.used(a, 0, true)
		lookup := findPlanNode(a.Root, cost.PlanParameterizedLookup)
		if lookup == nil {
			lookup = findPlanNode(a.Root, cost.PlanMultiRangeRead)
		}
		if lookup == nil || lookup.Details["database"] != indexmatrix.Database || lookup.Details["alias"] != "i" ||
			lookup.Details["table"] != "order_items" || a.TotalCost >= r.base.TotalCost {
			t.Fatalf("join should adopt lookup on the inner order_items occurrence")
		}
		if !slices.ContainsFunc(r.ctx.AllPhyTables, func(v *explain.VirtualTable) bool {
			return v.Alias.L == "i" && v.RealName.L == "order_items" && v.QueryBlockID == 1
		}) {
			t.Error("inner occurrence must bind to query block 1")
		}
		// The average per distinct order is visible, the one hot order
		// frequency is not. In the high profile NDV shrinks fivefold.
		work := lookup.RowsExamined
		if (positive && (work < 1 || work > 3)) || (!positive && (work < 8 || work > 20)) {
			t.Errorf("lookup fanout should track visible order_id NDV; actual data has %d rows, modeled per lookup=%d", f.Qualifying, work)
		}
	case 16:
		want := f.Qualifying + f.Other
		if absRows(r.base.OutputRows-want) > 2 {
			t.Errorf("UNION ALL retains duplicates; unchanged branch histograms imply %d output rows, baseline estimates %d (%d scanned)",
				want, r.base.OutputRows, r.base.RowsExamined)
		}
		r.checkCombined(plans, positive)
	default:
		t.Fatalf("missing component checks for group %d", s.Group)
	}
}

func absRows(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func (r *indexMatrixRun) syntheticRuleEvaluation() (*WhatIfEvaluation, *analysis.AnalyzeResult) {
	return r.syntheticRuleEvaluationForDesign(nil)
}

func (r *indexMatrixRun) syntheticRuleEvaluationForDesign(allow func(*Suggestion) bool) (*WhatIfEvaluation, *analysis.AnalyzeResult) {
	t, ctx := r.t, r.ctx
	t.Helper()
	// Synthetic protocol-shaped evidence is only used to drive rule admission.
	// Its estimates do not select the what-if winner.
	type access map[string]any
	var blocks []any
	for _, pt := range ctx.AllPhyTables {
		rows := ctx.TableInfos[pt.RelationKey()].GetTableRows()
		a := access{"table_name": pt.Name.O, "access_type": "ALL", "rows_examined_per_scan": rows, "rows_produced_per_join": rows / 10, "filtered": "10.00"}
		blocks = append(blocks, access{"query_block": access{"select_id": pt.QueryBlockID, "table": a}})
	}
	wire := blocks[0]
	if len(blocks) > 1 {
		wire = access{"query_block": access{"union_result": access{"query_specifications": blocks}}}
	}
	raw, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	native := parseNativeExplainJSON(t, string(raw))
	ctx.fetchExplainFn = func() (*explain.ExplainResult, error) {
		ctx.VTable.MapToExplain(*native)
		return native, nil
	}
	results := runConnectedRules(ctx, []Rule{&TableIndexRule{}})
	issues := flattenRuleResults(results)
	opportunities := collectRuleOpportunities(results)
	// The connected optimizer resolves issue occurrences before projecting them.
	populateIssueRelations(ctx, issues)
	inputs := collectEvaluationInputs(issues, opportunities)
	if allow != nil {
		inputs = slices.DeleteFunc(inputs, func(input evaluationInput) bool { return !allow(input.Suggestion) })
	}
	whatIf := computeWhatIfEvaluation(ctx, inputs)
	if whatIf == nil || whatIf.CandidateOutcome == nil {
		t.Fatal("missing rule-generated candidate decisions")
	}
	for _, c := range whatIf.CandidateOutcome.Candidates {
		t.Logf("candidate table=%s keys=%v block=%d alias=%s decision=%s independent=%+v used=%+v sources=%+v",
			c.Table, c.Columns, c.QueryBlockID, c.TableAlias, c.DecisionCode, c.IndependentEvaluation, c.BestUsedEvaluation, c.Sources)
	}
	facts := &OptimizeResult{SQL: ctx.SQL, Language: ctx.Language, Database: ctx.Schema, Status: AnalysisStatusComplete,
		Issues: issues, opportunities: opportunities, WhatIf: whatIf, NativeExplain: buildNativeExplainBaseline(ctx),
		TableStructures: buildTableStructures(ctx), TablesAnalyzed: extractRelationRefs(ctx)}
	retainWhatIfSelectedIndexSuggestions(facts.Issues, whatIf)
	report := BuildPublicReport(facts, analysis.AnalysisContext{Mode: "CONNECTED", Language: "en", EngineVersion: indexmatrix.Version},
		analysis.RequestOptions{}, nil)
	if err := report.ValidateReferences(); err != nil {
		t.Errorf("public report references: %v", err)
	}
	return whatIf, report
}

func TestSQ09FrozenIndexPublication(t *testing.T) {
	for _, s := range indexmatrix.Select(t, "SQ09", false) {
		t.Run(s.ID, func(t *testing.T) {
			r := newIndexMatrixRun(t, s)
			order, detail := r.keys[0], r.keys[1]
			if s.ID == "SQ09-B" {
				onlyOrders := r.plan("new order key", order)
				_, independent := r.syntheticRuleEvaluationForDesign(func(s *Suggestion) bool {
					return s != nil && s.Index != nil && s.Index.Table == order.Table && slices.Equal(s.IndexColumns, order.Columns)
				})
				r.checkSQ09PublishedDesign(independent, onlyOrders, order)

				// Both column orders bind the same detail tuple and have the same
				// full-width secondary B-tree column multiset, so the permuted
				// hypothetical index must not invent a lower physical read cost
				// or piggyback into the published SQ09-B design.
				reversed := *detail
				reversed.Columns = []string{"sku_id", "order_id"}
				idx, err := r.ctx.TableInfos[detail.Relation].BuildVirtualIndex(detail.Table, reversed.Columns, false)
				if err != nil {
					t.Fatal(err)
				}
				reversed.Index = idx
				both := r.plan("orders and reverse detail key", order, &reversed)
				if both.OutputRows != onlyOrders.OutputRows || both.RowsExamined != onlyOrders.RowsExamined ||
					math.Abs(both.TotalCost-onlyOrders.TotalCost) > 1e-9 {
					t.Fatalf("permuted same-multiset detail key must have identical logical work and physical read cost: %.8f / %.8f", onlyOrders.TotalCost, both.TotalCost)
				}
				_, report := r.syntheticRuleEvaluation()
				r.checkSQ09PublishedDesign(report, onlyOrders, order)
				return
			}
			_, report := r.syntheticRuleEvaluation()
			reversedDetail := *detail
			reversedDetail.Columns = []string{"sku_id", "order_id"}
			revIdx, err := r.ctx.TableInfos[detail.Relation].BuildVirtualIndex(detail.Table, reversedDetail.Columns, false)
			if err != nil {
				t.Fatal(err)
			}
			reversedDetail.Index = revIdx
			r.checkSQ09PublishedDesign(report, r.plan("both keys with filter-leading detail", order, &reversedDetail), order, &reversedDetail)
			// With buffer-pool-aware refReadCost parity, an in-memory customers table
			// makes leaf-driven DuplicateWeedout (driving_table=i) cheaper than full-
			// scanning orders when only order_items(order_id, sku_id) is added, so the
			// single detail key stays below threshold without DDL. Under a disk-bound
			// buffer pool, orders-driven FirstMatch wins when enabled and is still held
			// to review-only (ADVISE) by the baseline weedout cost interval.
			t.Run("in-memory customers keeps single detail key below threshold", func(t *testing.T) {
				r := newIndexMatrixRun(t, s)
				detail := r.keys[1]
				single := r.plan("new detail key", detail)
				weedout := findPlanNode(single.Root, cost.PlanDuplicateWeedout)
				if weedout == nil || fmt.Sprint(weedout.Details["row_identity"]) != "[c.id]" ||
					weedout.Details["driving_table"] != "i" || findPlanNode(single.Root, cost.PlanLooseScan) != nil {
					t.Fatalf("expected leaf-driven DuplicateWeedout on in-memory customers: %s", indexMatrixTree(single.Root))
				}
				w, report := r.syntheticRuleEvaluationForDesign(func(s *Suggestion) bool {
					return s != nil && s.Index != nil && s.Index.Table == detail.Table && slices.Equal(s.IndexColumns, detail.Columns)
				})
				if w.Status != StatusEvaluatedLowImprovement || len(report.Recommendations) != 0 {
					t.Fatalf("expected below-threshold evaluation without DDL, got status=%s recs=%d", w.Status, len(report.Recommendations))
				}
			})
			for _, enabled := range []bool{true, false} {
				name := "all captured strategies"
				if !enabled {
					name = "inner FirstMatch disabled"
				}
				t.Run(name, func(t *testing.T) {
					r := newIndexMatrixRun(t, s)
					// With fair buffer-pool-aware refReadCost parity, orders-driven
					// FirstMatch genuinely beats leaf-driven covering scan when orders
					// is smaller relative to order_items; keep order_items 490k while
					// scaling orders to 40k so enabled=true tests the orders-driven
					// interval-crossing ADVISE gate and enabled=false flips to leaf i.
					for _, info := range r.ctx.TableInfos {
						if info != nil && info.Meta != nil && info.Meta.Name == "orders" {
							info.Meta.Rows = 195000
							info.Stats.TotalRows = 195000
							info.Stats.TotalPages = 1950
							if info.PageConfig != nil {
								info.PageConfig.TotalRows = 195000
								info.PageConfig.EstimatedPages = 1950
							}
						}
					}
					detail := r.keys[1]
					if !enabled {
						for _, info := range r.ctx.TableInfos {
							info.Stats.OptimizerSwitches = db.ParseOptimizerSwitch(s.SemijoinSwitches() + ",firstmatch=off")
						}
					}
					r.base = nil
					r.base = r.plan("baseline with smaller orders table")
					single := r.plan("new detail key", detail)
					weedout := findPlanNode(single.Root, cost.PlanDuplicateWeedout)
					if weedout == nil || fmt.Sprint(weedout.Details["row_identity"]) != "[c.id]" ||
						findPlanNode(single.Root, cost.PlanLooseScan) != nil {
						t.Fatalf("single detail key must deduplicate customers: %s", indexMatrixTree(single.Root))
					}
					r.used(single, 1, true)
					w, report := r.syntheticRuleEvaluationForDesign(func(s *Suggestion) bool {
						return s != nil && s.Index != nil && s.Index.Table == detail.Table && slices.Equal(s.IndexColumns, detail.Columns)
					})
					if w.Candidate.PlanDigest != single.PlanDigest || w.Candidate.OutputRows != 50 ||
						w.Candidate.TotalCost != single.TotalCost || single.TotalCost >= w.Baseline.TotalCost {
						t.Fatal("the separate detail-key evaluation must use the independently priced plan")
					}
					e := report.Assessment.Evaluations[0]
					if e.Status != "COMPLETE" || !e.Scenario.IndependentEvaluation || !e.Comparable() ||
						*e.Candidate.Plan.Summary.RowsExamined != float64(single.RowsExamined) {
						t.Fatal("the single-index comparison must retain its own work estimates")
					}
					if enabled {
						if w.Status != StatusEvaluatedImproved || e.Decision.ReasonCode != "EVALUATED_IMPROVED" || weedout.Details["driving_table"] != "o" {
							t.Fatalf("expected the above-threshold orders-driven plan, got %s, %s, %v", w.Status, e.Decision.ReasonCode, weedout.Details)
						}
						// Without captured max_heap_table_size, the baseline DuplicateWeedout
						// cost interval lowers baseline below the candidate cost, so conservative
						// publication keeps the comparable evaluation review-only without DDL.
						if !slices.ContainsFunc(e.Limitations, func(n analysis.Notice) bool { return n.Code == costIntervalCrossesThresholdCode }) {
							t.Fatalf("expected %s limitation when baseline weedout interval crosses threshold: %+v", costIntervalCrossesThresholdCode, e.Limitations)
						}
						if len(report.Recommendations) != 1 || report.Recommendations[0].Decision.Outcome != "ADVISE" ||
							report.Recommendations[0].Benefit.Status != "QUALITATIVE" || len(report.Recommendations[0].Benefit.Assessments) != 0 ||
							report.Recommendations[0].Actions[0].Execution.Availability != "ADVISORY_ONLY" ||
							report.Recommendations[0].Actions[0].Execution.SQL != "" {
							t.Fatalf("interval-crossing single detail key must stay review-only without DDL: %+v", report.Recommendations)
						}
					} else if w.Status != StatusEvaluatedLowImprovement || e.Decision.ReasonCode != "EVALUATED_LOW_IMPROVEMENT" ||
						len(report.Recommendations) != 0 || weedout.Details["driving_table"] != "i" {
						t.Fatalf("expected the below-threshold detail scan, got %s, %s, %v", w.Status, e.Decision.ReasonCode, weedout.Details)
					}
				})
			}
		})
	}
}

// With a single EXISTS, the detail key can group by the order identity.
// The singleton frequency establishes qualifying rows but not their distinct keys.
func TestLooseScanIndexPublicationRequiresConditionalKeyEvidence(t *testing.T) {
	s := indexmatrix.Select(t, "SQ09-A", false)[0]
	s.SQL = "SELECT o.id FROM orders o WHERE o.status='PAID' AND EXISTS (SELECT 1 FROM order_items i WHERE i.order_id=o.id AND i.sku_id=9001)"
	r := newIndexMatrixRun(t, s)
	detail := r.keys[1]
	info := r.ctx.TableInfos[detail.Relation]
	// Make the base table wide enough that a covering LooseScan improves over
	// a full-table DuplicateWeedout baseline above the recommendation threshold,
	// so the loose-scan conditional-key publication gate is exercised.
	info.Meta.DataLength = 20000 * 16384
	info.Stats.TotalPages = 20000
	info.Stats.PageSamples = nil
	info.Stats.Histograms["sku_id"] = &db.Histogram{HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(9001), UpperBound: int64(9001), DistinctCount: 1, Frequency: 100 / float64(info.GetTableRows())},
			{LowerBound: int64(9002), UpperBound: int64(9002), DistinctCount: 1, Frequency: 1},
		}}
	idx, err := info.BuildVirtualIndex(detail.Table, detail.Columns, false)
	if err != nil {
		t.Fatal(err)
	}
	detail.Index = idx
	r.base = r.plan("single EXISTS baseline")
	single := r.plan("single EXISTS detail key", detail)
	loose := findPlanNode(single.Root, cost.PlanLooseScan)
	if loose == nil || loose.Details["lookup_estimate_basis"] != "suffix_row_marginal" {
		t.Fatal("the frozen single-index plan must price lookups from the suffix row marginal")
	}
	r.used(single, 1, true)
	w, report := r.syntheticRuleEvaluationForDesign(func(s *Suggestion) bool {
		return s != nil && s.Index != nil && s.Index.Table == detail.Table && slices.Equal(s.IndexColumns, detail.Columns)
	})
	if w.Status != StatusEvaluatedImproved || w.Candidate.TotalCost != single.TotalCost ||
		w.Candidate.OutputRows != r.base.OutputRows || w.Candidate.PlanDigest != single.PlanDigest {
		t.Fatalf("the projection must preserve the independent model result: %+v", w)
	}
	e := report.Assessment.Evaluations[0]
	if e.Status != "COMPLETE" || !e.Scenario.IndependentEvaluation || !e.Comparable() ||
		e.Decision.ReasonCode != "EVALUATED_IMPROVED" || !slices.ContainsFunc(e.Limitations, func(n analysis.Notice) bool {
		return n.Code == looseScanPublicationCode
	}) ||
		e.Candidate.Plan.Summary.TotalCost != single.TotalCost ||
		*e.Candidate.Plan.Summary.RowsExamined != float64(single.RowsExamined) {
		t.Fatalf("the independently evaluated scenario lost its model evidence: %+v", e)
	}
	if len(report.Recommendations) != 1 || len(report.Recommendations[0].Actions) != 1 {
		t.Fatalf("expected one design for review: %+v", report.Recommendations)
	}
	rec := report.Recommendations[0]
	action := rec.Actions[0]
	if rec.Decision.Outcome != "ADVISE" || rec.Decision.Code != looseScanPublicationCode ||
		rec.Benefit.Status == "QUANTIFIED" || len(rec.Benefit.Assessments) != 0 {
		t.Errorf("row marginal must not qualify a benefit: %s, %s, %d assessments",
			rec.Decision.Outcome, rec.Benefit.Status, len(rec.Benefit.Assessments))
	}
	if action.Execution.Availability != "ADVISORY_ONLY" || action.Execution.SQL != "" || action.Statement != nil {
		t.Error("row marginal must not qualify CREATE INDEX SQL")
	}
	for _, issue := range report.Issues {
		if issue.Code == string(IssueIndexDesignImprovement) {
			t.Error("row marginal must not qualify an index design improvement finding")
		}
	}
}

func TestFirstMatchIndexPublicationRequiresConditionalProbeEvidence(t *testing.T) {
	const limitation = "FIRST_MATCH_CONDITIONAL_PROBE_EVIDENCE_MISSING"
	s := indexmatrix.Select(t, "SQ09-A", false)[0]
	// Use different bindings and a row goal from the recorded case. Dropping
	// value-specific detail evidence retains only the average two-part ref
	// fanout. STRAIGHT_JOIN keeps evaluation dependent on the customer.
	s.SQL = strings.NewReplacer("SELECT c.id", "SELECT STRAIGHT_JOIN c.id", " AS i", " AS li", "i.", "li.", "LIMIT 50", "LIMIT 25").Replace(s.SQL)
	r := newIndexMatrixRun(t, s)
	detail := r.keys[1]
	info := r.ctx.TableInfos[detail.Relation]
	delete(info.Stats.Histograms, "sku_id")
	info.Stats.PageSamples = nil
	// Keep the scanned order population small enough that repeated ref probes
	// beat building the inner hash from a full detail scan.
	orders := r.ctx.TableInfos[r.keys[0].Relation]
	orders.Stats.Histograms["status"] = &db.Histogram{HistogramType: "singleton", DataType: "string",
		CharsetName: "utf8mb4", CollationName: "utf8mb4_bin", Buckets: []db.HistogramBucket{
			{LowerBound: "CANCELLED", UpperBound: "CANCELLED", Frequency: 0.9, DistinctCount: 1},
			{LowerBound: "PAID", UpperBound: "PAID", Frequency: 1, DistinctCount: 1},
		}}
	index, err := info.BuildVirtualIndex(detail.Table, detail.Columns, false)
	if err != nil {
		t.Fatal(err)
	}
	detail.Index = index
	base := r.plan("baseline")
	single := r.plan("detail key", detail)
	lookup := findPlanNode(single.Root, cost.PlanParameterizedLookup)
	if lookup == nil || lookup.Details["alias"] != "li" || lookup.Details["matched_prefix"] != 2 ||
		!planHasOperator(single.Root, cost.PlanFirstMatch) || planHasOperator(single.Root, cost.PlanLooseScan) ||
		single.OutputRows != 25 || single.OutputRows != base.OutputRows || single.TotalCost >= base.TotalCost {
		t.Fatal("the test must use a beneficial FirstMatch plan with the detail suffix bound")
	}
	r.used(single, 1, true)
	w, report := r.syntheticRuleEvaluationForDesign(func(s *Suggestion) bool {
		return s != nil && s.Index != nil && s.Index.Table == detail.Table && slices.Equal(s.IndexColumns, detail.Columns)
	})
	if w.Status != StatusEvaluatedImproved || w.Candidate.PlanDigest != single.PlanDigest || len(report.Assessment.Evaluations) != 1 {
		t.Fatal("the independent model result must survive publication")
	}
	e := report.Assessment.Evaluations[0]
	if e.Status != "COMPLETE" || !e.Scenario.IndependentEvaluation || !e.Comparable() ||
		e.Decision.ReasonCode != "EVALUATED_IMPROVED" || e.Candidate.Plan.Summary.TotalCost != single.TotalCost ||
		*e.Candidate.Plan.Summary.RowsExamined != float64(single.RowsExamined) {
		t.Fatalf("independent evaluation lost the plan or its comparison: %+v", e)
	}
	if !slices.ContainsFunc(e.Limitations, func(n analysis.Notice) bool { return n.Code == limitation }) {
		t.Error("the evaluated plan must carry the missing conditional probe evidence notice")
	}
	if len(report.Recommendations) != 1 || len(report.Recommendations[0].Actions) != 1 {
		t.Fatal("the detail index definition must remain available for review")
	}
	rec := report.Recommendations[0]
	action := rec.Actions[0]
	if rec.Decision.Outcome != "ADVISE" || rec.Decision.Code != limitation || rec.Benefit.Status != "QUALITATIVE" ||
		len(rec.Benefit.Assessments) != 0 || action.Execution.Availability != "ADVISORY_ONLY" ||
		action.Execution.SQL != "" || action.Statement != nil || action.Definition.Index == nil {
		t.Errorf("the selected detail key must be review only: %s / %s / %s",
			rec.Decision.Code, rec.Benefit.Status, action.Execution.Availability)
	}
}

func TestSparseNestedExistsPublishesFilterLeadingDetailKey(t *testing.T) {
	scenario := indexmatrix.Select(t, "SQ09-B", false)[0]
	r := newIndexMatrixRun(t, scenario)
	order, detail := r.keys[0], r.keys[1]
	info := r.ctx.TableInfos[detail.Relation]
	const matching = 100
	info.Stats.PageSamples = nil
	info.Stats.Histograms["sku_id"] = &db.Histogram{HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(9001), UpperBound: int64(9001), DistinctCount: 1, Frequency: matching / float64(info.GetTableRows())},
			{LowerBound: int64(9002), UpperBound: int64(9002), DistinctCount: 1, Frequency: 1},
		}}
	r.base = nil
	r.base = r.plan("sparse detail baseline")
	columns := []string{"sku_id", "order_id"}
	idx, err := info.BuildVirtualIndex(detail.Table, columns, false)
	if err != nil {
		t.Fatal(err)
	}
	reversed := *detail
	reversed.Index, reversed.Columns, reversed.SuggestionID = idx, columns, "filtered_detail"
	plan := r.plan("independent filtered detail", &reversed)
	if !planHasOperator(plan.Root, cost.PlanDuplicateWeedout) || plan.TotalCost >= r.base.TotalCost {
		t.Fatalf("filter-leading key did not enable cheaper detail-driven duplicate weedout: %s", plan.Root)
	}
	_, report := r.syntheticRuleEvaluationForDesign(func(s *Suggestion) bool {
		return s != nil && s.Index != nil &&
			(s.Index.Table == order.Table && slices.Equal(s.IndexColumns, order.Columns) ||
				s.Index.Table == detail.Table && slices.Equal(s.IndexColumns, columns))
	})
	r.checkSQ09PublishedDesign(report, plan, &reversed)
}

func TestTwoSidedBenefitPublicationRequiresBothSidesEvidenceAndConservativeGain(t *testing.T) {
	t.Run("baseline missing conditional key evidence blocks quantification even with clean candidate", func(t *testing.T) {
		s := indexmatrix.Select(t, "SQ09-B", false)[0]
		s.SQL = "SELECT o.id FROM orders o WHERE o.status='PAID' AND EXISTS (SELECT 1 FROM order_items i WHERE i.order_id=o.id AND i.sku_id=9001)"
		r := newIndexMatrixRun(t, s)
		detail := r.keys[1]
		info := r.ctx.TableInfos[detail.Relation]
		info.Stats.PageSamples = nil
		info.Stats.Histograms["sku_id"] = &db.Histogram{HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
			Buckets: []db.HistogramBucket{
				{LowerBound: int64(9001), UpperBound: int64(9001), DistinctCount: 1, Frequency: 100 / float64(info.GetTableRows())},
				{LowerBound: int64(9002), UpperBound: int64(9002), DistinctCount: 1, Frequency: 1},
			}}
		// Set max_heap_table_size so candidate's DuplicateWeedout has no storage interval uncertainty.
		for _, ti := range r.ctx.TableInfos {
			ti.Stats.MaxHeapTableSize = 16 * 1024 * 1024
		}
		r.base = nil
		r.base = r.plan("baseline with LooseScan on existing detail key")
		loose := findPlanNode(r.base.Root, cost.PlanLooseScan)
		if loose == nil || loose.Details["lookup_estimate_basis"] != "suffix_row_marginal" {
			t.Fatalf("baseline must use LooseScan with suffix_row_marginal, got %s", indexMatrixTree(r.base.Root))
		}
		columns := []string{"sku_id", "order_id"}
		idx, err := info.BuildVirtualIndex(detail.Table, columns, false)
		if err != nil {
			t.Fatal(err)
		}
		reversed := *detail
		reversed.Index, reversed.Columns = idx, columns
		cand := r.plan("candidate with covering detail driver", &reversed)
		if !planHasOperator(cand.Root, cost.PlanDuplicateWeedout) || planHasOperator(cand.Root, cost.PlanLooseScan) || cand.TotalCost >= r.base.TotalCost {
			t.Fatalf("candidate must switch to cheaper non-LooseScan plan, got %s", indexMatrixTree(cand.Root))
		}
		for _, lang := range []string{"en", "zh"} {
			r.ctx.Language = lang
			var catalog *sqli18n.Catalog
			if lang == "zh" {
				catalog = sqli18n.NewCatalog()
				if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "common", "zh.toml")); err != nil {
					t.Fatal(err)
				}
			}
			type access map[string]any
			var blocks []access
			for _, pt := range r.ctx.VTable.AllPhysicalTables() {
				rows := int64(1000)
				if info := r.ctx.TableInfoOf(pt); info != nil && info.GetTableRows() > 0 {
					rows = info.GetTableRows()
				}
				a := access{"table_name": pt.Name.O, "access_type": "ALL", "rows_examined_per_scan": rows, "rows_produced_per_join": rows / 10, "filtered": "10.00"}
				blocks = append(blocks, access{"query_block": access{"select_id": pt.QueryBlockID, "table": a}})
			}
			wire := access{"query_block": access{"union_result": access{"query_specifications": blocks}}}
			raw, err := json.Marshal(wire)
			if err != nil {
				t.Fatal(err)
			}
			native := parseNativeExplainJSON(t, string(raw))
			r.ctx.fetchExplainFn = func() (*explain.ExplainResult, error) {
				r.ctx.VTable.MapToExplain(*native)
				return native, nil
			}
			results := runConnectedRules(r.ctx, []Rule{&TableIndexRule{}})
			issues := flattenRuleResults(results)
			opportunities := collectRuleOpportunities(results)
			populateIssueRelations(r.ctx, issues)
			inputs := collectEvaluationInputs(issues, opportunities)
			inputs = slices.DeleteFunc(inputs, func(input evaluationInput) bool {
				sg := input.Suggestion
				return !(sg != nil && sg.Index != nil && sg.Index.Table == detail.Table && slices.Equal(sg.IndexColumns, columns))
			})
			w := computeWhatIfEvaluation(r.ctx, inputs)
			facts := &OptimizeResult{SQL: r.ctx.SQL, Language: lang, Database: r.ctx.Schema, Status: AnalysisStatusComplete,
				Issues: issues, opportunities: opportunities, WhatIf: w, TableStructures: buildTableStructures(r.ctx),
				TablesAnalyzed: extractRelationRefs(r.ctx)}
			retainWhatIfSelectedIndexSuggestions(facts.Issues, w)
			report := BuildPublicReport(facts, analysis.AnalysisContext{Mode: "CONNECTED", Language: lang, EngineVersion: indexmatrix.Version},
				analysis.RequestOptions{}, catalog)
			if w.Status != StatusEvaluatedImproved || len(report.Assessment.Evaluations) != 1 {
				t.Fatalf("lang=%s: expected comparable evaluation, got status=%s evals=%d", lang, w.Status, len(report.Assessment.Evaluations))
			}
			e := report.Assessment.Evaluations[0]
			if e.Status != "COMPLETE" || !e.Comparable() {
				t.Fatalf("lang=%s: evaluation must stay comparable for review: %+v", lang, e)
			}
			if !slices.ContainsFunc(e.Limitations, func(n analysis.Notice) bool {
				return n.Code == baselineLooseScanPublicationCode
			}) {
				t.Fatalf("lang=%s: missing baseline LooseScan limitation in %+v", lang, e.Limitations)
			}
			if len(report.Recommendations) != 1 || len(report.Recommendations[0].Actions) != 1 {
				t.Fatalf("lang=%s: expected one review-only recommendation, got %+v", lang, report.Recommendations)
			}
			rec := report.Recommendations[0]
			action := rec.Actions[0]
			if rec.Decision.Outcome != "ADVISE" || rec.Decision.Code != baselineLooseScanPublicationCode ||
				rec.Benefit.Status == "QUANTIFIED" || len(rec.Benefit.Assessments) != 0 {
				t.Fatalf("lang=%s: baseline uncertainty must close quantified benefit: outcome=%s code=%s benefit=%s",
					lang, rec.Decision.Outcome, rec.Decision.Code, rec.Benefit.Status)
			}
			if action.Execution.Availability != "ADVISORY_ONLY" || action.Execution.SQL != "" || action.Statement != nil {
				t.Fatalf("lang=%s: baseline uncertainty must close executable DDL: %+v", lang, action.Execution)
			}
			if lang == "zh" && !strings.Contains(rec.Decision.Message.Text, "基线") {
				t.Fatalf("expected Chinese baseline notice, got %q", rec.Decision.Message.Text)
			}
		}
	})

	t.Run("cost interval crossing threshold closes quantification while both-sided conservative pass keeps it", func(t *testing.T) {
		projectFor := func(base, cand ModelPlanEstimate) *analysis.AnalyzeResult {
			s := indexmatrix.Select(t, "SQ09-B", false)[0]
			r := newIndexMatrixRun(t, s)
			order := r.keys[0]
			// Reuse syntheticRuleEvaluationForDesign's EXPLAIN setup to build valid rule issues + opportunities.
			type access map[string]any
			var blocks []access
			for _, pt := range r.ctx.VTable.AllPhysicalTables() {
				rows := int64(1000)
				if info := r.ctx.TableInfoOf(pt); info != nil && info.GetTableRows() > 0 {
					rows = info.GetTableRows()
				}
				a := access{"table_name": pt.Name.O, "access_type": "ALL", "rows_examined_per_scan": rows, "rows_produced_per_join": rows / 10, "filtered": "10.00"}
				blocks = append(blocks, access{"query_block": access{"select_id": pt.QueryBlockID, "table": a}})
			}
			wire := access{"query_block": access{"union_result": access{"query_specifications": blocks}}}
			raw, err := json.Marshal(wire)
			if err != nil {
				t.Fatal(err)
			}
			native := parseNativeExplainJSON(t, string(raw))
			r.ctx.fetchExplainFn = func() (*explain.ExplainResult, error) {
				r.ctx.VTable.MapToExplain(*native)
				return native, nil
			}
			results := runConnectedRules(r.ctx, []Rule{&TableIndexRule{}})
			issues := flattenRuleResults(results)
			opportunities := collectRuleOpportunities(results)
			populateIssueRelations(r.ctx, issues)
			inputs := collectEvaluationInputs(issues, opportunities)
			inputs = slices.DeleteFunc(inputs, func(input evaluationInput) bool {
				sg := input.Suggestion
				return !(sg != nil && sg.Index != nil && sg.Index.Table == order.Table && slices.Equal(sg.IndexColumns, order.Columns))
			})
			w := computeWhatIfEvaluation(r.ctx, inputs)
			w.Baseline.StartupCost = 0
			w.Baseline.TotalCost = base.TotalCost
			w.Baseline.CostLower = base.CostLower
			w.Baseline.CostUpper = base.CostUpper
			w.Baseline.HasCostInterval = base.HasCostInterval
			w.Baseline.LooseScanUsesRowMarginal = base.LooseScanUsesRowMarginal
			w.Baseline.FirstMatchUsesUnconditionedFanout = base.FirstMatchUsesUnconditionedFanout
			w.Candidate.StartupCost = 0
			w.Candidate.TotalCost = cand.TotalCost
			w.Candidate.CostLower = cand.CostLower
			w.Candidate.CostUpper = cand.CostUpper
			w.Candidate.HasCostInterval = cand.HasCostInterval
			w.Candidate.LooseScanUsesRowMarginal = cand.LooseScanUsesRowMarginal
			w.Candidate.FirstMatchUsesUnconditionedFanout = cand.FirstMatchUsesUnconditionedFanout
			if w.CandidateOutcome != nil && w.CandidateOutcome.SelectedDesign != nil && w.CandidateOutcome.SelectedDesign.Plan != nil {
				w.CandidateOutcome.SelectedDesign.Plan.StartupCost = 0
				w.CandidateOutcome.SelectedDesign.Plan.TotalCost = cand.TotalCost
			}
			facts := &OptimizeResult{SQL: r.ctx.SQL, Language: "en", Database: r.ctx.Schema, Status: AnalysisStatusComplete,
				Issues: issues, opportunities: opportunities, WhatIf: w, TableStructures: buildTableStructures(r.ctx),
				TablesAnalyzed: extractRelationRefs(r.ctx)}
			retainWhatIfSelectedIndexSuggestions(facts.Issues, w)
			return BuildPublicReport(facts, analysis.AnalysisContext{Mode: "CONNECTED", Language: "en", EngineVersion: indexmatrix.Version},
				analysis.RequestOptions{}, nil)
		}

		// Candidate-only missing evidence closes quantification and DDL.
		candMissing := projectFor(
			ModelPlanEstimate{TotalCost: 1000, CostLower: 1000, CostUpper: 1000},
			ModelPlanEstimate{TotalCost: 200, CostLower: 200, CostUpper: 200, LooseScanUsesRowMarginal: true},
		)
		if candMissing.Recommendations[0].Decision.Outcome != "ADVISE" ||
			candMissing.Recommendations[0].Decision.Code != looseScanPublicationCode ||
			candMissing.Recommendations[0].Benefit.Status == "QUANTIFIED" ||
			candMissing.Recommendations[0].Actions[0].Execution.Availability != "ADVISORY_ONLY" {
			t.Fatalf("candidate missing evidence must close quantification and DDL: %+v", candMissing.Recommendations[0])
		}

		// Point efficiency gain is (1000/880 - 1)*100 = 13.64% > 5.26%, but conservative
		// (baseLower/candUpper - 1)*100 = (900/880 - 1)*100 = 2.27% < 5.26%.
		crossing := projectFor(
			ModelPlanEstimate{TotalCost: 1000, CostLower: 900, CostUpper: 1000, HasCostInterval: true},
			ModelPlanEstimate{TotalCost: 880, CostLower: 880, CostUpper: 880, HasCostInterval: true},
		)
		e := crossing.Assessment.Evaluations[0]
		if e.Status != "COMPLETE" || !e.Comparable() {
			t.Fatalf("interval crossing must keep comparable evaluation: %+v", e)
		}
		if !slices.ContainsFunc(e.Limitations, func(n analysis.Notice) bool {
			return n.Code == "MODEL_BENEFIT_INTERVAL_CROSSES_THRESHOLD"
		}) {
			t.Fatalf("missing interval threshold limitation: %+v", e.Limitations)
		}
		rec := crossing.Recommendations[0]
		if rec.Decision.Outcome != "ADVISE" || rec.Benefit.Status == "QUANTIFIED" || len(rec.Benefit.Assessments) != 0 ||
			rec.Actions[0].Execution.Availability != "ADVISORY_ONLY" || rec.Actions[0].Execution.SQL != "" {
			t.Fatalf("interval crossing threshold must close quantification and DDL: %+v", rec)
		}

		// Conservative (baseLower/candUpper - 1)*100 = (900/800 - 1)*100 = 12.50% >= 5.26%.
		passing := projectFor(
			ModelPlanEstimate{TotalCost: 1000, CostLower: 900, CostUpper: 1000, HasCostInterval: true},
			ModelPlanEstimate{TotalCost: 780, CostLower: 780, CostUpper: 800, HasCostInterval: true},
		)
		recPass := passing.Recommendations[0]
		if recPass.Decision.Outcome != "RECOMMEND" || recPass.Benefit.Status != "QUANTIFIED" || len(recPass.Benefit.Assessments) != 1 ||
			recPass.Benefit.Assessments[0].Attribution != "EXACT_ACTION_SET" || recPass.Actions[0].Execution.Availability != "AVAILABLE" ||
			recPass.Actions[0].Execution.SQL == "" {
			t.Fatalf("conservative gain above threshold must publish quantified recommendation and DDL: %+v", recPass)
		}
	})
}

func (r *indexMatrixRun) checkSQ09PublishedDesign(report *analysis.AnalyzeResult, plan *cost.QueryPlanEstimate, keys ...*globalIndexCandidate) {
	t := r.t
	t.Helper()
	if len(report.Recommendations) != 1 {
		t.Fatalf("expected one recommendation, got %d", len(report.Recommendations))
	}
	rec := report.Recommendations[0]
	if rec.Benefit.Status != "QUANTIFIED" || len(rec.Benefit.Assessments) != 1 || len(rec.Actions) != len(keys) {
		t.Fatalf("design lost its exact benefit: status=%s, assessments=%d, actions=%d", rec.Benefit.Status, len(rec.Benefit.Assessments), len(rec.Actions))
	}
	benefit := rec.Benefit.Assessments[0]
	idx := slices.IndexFunc(report.Assessment.Evaluations, func(e analysis.EvaluationReport) bool { return e.ID == benefit.EvaluationID })
	if idx < 0 || benefit.Attribution != "EXACT_ACTION_SET" || len(benefit.ActionIDs) != len(keys) {
		t.Fatalf("missing exact evaluated scenario: %+v", benefit)
	}
	e := report.Assessment.Evaluations[idx]
	summary := e.Candidate.Plan.Summary
	if math.Abs(summary.TotalCost-plan.TotalCost) > 1e-9 || *summary.OutputRows != float64(plan.OutputRows) ||
		*summary.RowsExamined != float64(plan.RowsExamined) || !slices.Equal(benefit.ActionIDs, e.Scenario.ActionIDs) {
		t.Fatalf("benefit is attributed to the wrong model plan: %+v, expected %s", summary, plan.Root)
	}
	for _, key := range keys {
		access := slices.ContainsFunc(e.Candidate.Plan.Accesses, func(a analysis.EstimatedAccess) bool {
			return a.Target.TableID == tableID(key.Database, key.Table) && slices.Contains(a.UsedIndexes, key.Index.Name)
		})
		action := slices.ContainsFunc(rec.Actions, func(a analysis.RecommendedAction) bool {
			if a.Target.TableID != tableID(key.Database, key.Table) || a.Definition.Index == nil ||
				a.Execution.Availability != "AVAILABLE" || !slices.Contains(benefit.ActionIDs, a.ID) {
				return false
			}
			var columns []string
			for _, part := range a.Definition.Index.Keys {
				columns = append(columns, part.Column)
			}
			return slices.Equal(columns, key.Columns)
		})
		if !access || !action {
			t.Errorf("missing adopted index or exact executable action for %s(%v): access=%t action=%t", key.Table, key.Columns, access, action)
		}
	}
}

func (r *indexMatrixRun) checkORGeneration(positive bool) {
	e, _ := r.syntheticRuleEvaluation()
	selected := e.CandidateOutcome.SelectedDesign
	if positive {
		if selected == nil || len(selected.Actions) != 2 || len(selected.UsedCandidateIDs) != 2 ||
			selected.Plan == nil || selected.Plan.TotalCost >= e.Baseline.TotalCost {
			r.t.Errorf("OR needs an adopted two-action comparison; got %+v", selected)
		}
	} else if len(e.SelectedSuggestions) != 0 {
		r.t.Errorf("unsupported OR branch yielded an index action: %+v", e.SelectedSuggestions)
	}
}

func (r *indexMatrixRun) checkUnionSources() {
	t := r.t
	w, _ := r.syntheticRuleEvaluation()
	selected := w.CandidateOutcome.SelectedDesign
	if selected == nil || selected.Plan == nil {
		t.Fatalf("missing UNION candidate plan with occurrence evidence: %+v", selected)
	}
	positive := r.s.Role == "positive"
	wantActions := 2
	if !positive {
		wantActions = 1
	}
	if len(selected.Actions) != wantActions || len(selected.UsedCandidateIDs) != wantActions || len(selected.Plan.Accesses) != 2 ||
		selected.Plan.OutputRows != w.Baseline.OutputRows {
		t.Errorf("UNION affected the logical output or lost action/occurrence evidence: %+v", selected)
	}
	byAlias := map[string]ModelAccessSnapshot{}
	for _, a := range selected.Plan.Accesses {
		byAlias[a.Alias] = a
	}
	left, right := byAlias["e"], byAlias["u"]
	blocks := map[string]int{}
	for _, pt := range r.ctx.AllPhyTables {
		blocks[pt.Alias.L] = pt.QueryBlockID
	}
	if left.Database != indexmatrix.Database || right.Database != indexmatrix.Database || left.PhysicalTable != "events" || right.PhysicalTable != "events" ||
		left.QueryBlockID != blocks["e"] || right.QueryBlockID != blocks["u"] || left.QueryBlockID == right.QueryBlockID || left.PlanPath == right.PlanPath ||
		left.IndexUsed == "" || right.IndexUsed == "" || (left.IndexUsed != right.IndexUsed) != positive {
		t.Errorf("UNION adoption must stay bound separately: want AST blocks %v; e=%+v u=%+v", blocks, left, right)
	}
	if !positive && len(selected.Actions) == 1 {
		a := selected.Actions[0]
		if !slices.ContainsFunc(a.Sources, func(s CandidateSource) bool { return s.QueryBlockID == blocks["e"] && s.TableAlias == "e" }) ||
			!slices.ContainsFunc(a.Sources, func(s CandidateSource) bool { return s.QueryBlockID == blocks["u"] && s.TableAlias == "u" }) {
			t.Errorf("equivalent candidate lacks both originating branches: %+v", a)
		}
	}

}

func (r *indexMatrixRun) search(backend cost.WhatIfBackend, budget int) (globalSearchResult, []CandidateDecisionRecord) {
	cfg := DefaultOptimizationConfig()
	cfg.EnableOptimizationTrace = true
	if budget > 0 {
		cfg.MaxGlobalDesigns = budget
	}
	var groups []globalCandidateGroup
	for _, c := range r.keys {
		groups = append(groups, globalCandidateGroup{IssueID: c.IssueID, Candidates: []*globalIndexCandidate{c}})
	}
	s := searchBestGlobalDesign(context.Background(), backend, r.query, r.design, r.constraints, groups, cfg, r.base)
	records := buildCandidateDecisionRecords(r.ctx, nil, &WhatIfEvaluation{Status: StatusEvaluatedBaselineBest},
		candidateOutcomeState{Groups: groups, Search: &s}, nil)
	r.t.Logf("search: %+v evaluated=%v best=%s selected=%v", s.SearchSummary, s.Evaluated, s.BestPlan.Root, s.Selected)
	for _, rec := range records {
		r.t.Logf("%s.%v decision=%s solo=%+v bestUsed=%+v", rec.Table, rec.Columns, rec.DecisionCode, rec.IndependentEvaluation, rec.BestUsedEvaluation)
	}
	return s, records
}

func (r *indexMatrixRun) checkCombined(singles []*cost.QueryPlanEstimate, positive bool) {
	t := r.t
	both := r.plan("both UNION actions", r.keys...)
	r.used(both, 0, true)
	r.used(both, 1, positive)
	search, _ := r.search(r.backend, 0)
	if len(search.Selected) != 1+btoi(positive) || search.BestPlan.TotalCost != both.TotalCost {
		t.Error("search must select only actions actually adopted by the best design")
	}
	// Inspect the exact submitted two-action scenario as well as independent
	// evidence in the search. The single-action result must never be
	// attributed the cheaper plan achieved by the two-action design.
	e := scenarioEvidence(r.ctx, &globalCandidateSearchEvaluation{Candidates: r.keys, Plan: both, Valid: true})
	if len(e.Actions) != 2 || len(e.UsedCandidateIDs) != 1+btoi(positive) || e.Plan == nil || e.Plan.TotalCost != both.TotalCost {
		t.Errorf("combined report applied/used action sets = %+v", e)
	}
	for i, c := range r.keys {
		ev := searchEvaluationFor(search, c)
		if ev == nil || ev.Independent == nil || ev.Independent.Plan == nil || len(ev.Independent.Candidates) != 1 ||
			ev.Independent.Plan.TotalCost != singles[i].TotalCost {
			t.Errorf("action %s lost independent evaluation", r.s.Keys[i])
		}
	}
	if positive && (both.TotalCost >= singles[0].TotalCost || both.TotalCost >= singles[1].TotalCost) {
		t.Error("combined independent branch savings must exceed each individual action")
	}
	if !positive && (both.TotalCost != singles[0].TotalCost || singles[1].TotalCost != r.base.TotalCost) {
		t.Error("redundant action must not acquire a share of the other action's benefit")
	}
	_, public := r.syntheticRuleEvaluation()
	r.checkPublicCombination(public, both, positive)
}

func (r *indexMatrixRun) checkPublicCombination(report *analysis.AnalyzeResult, both *cost.QueryPlanEstimate, positive bool) {
	t := r.t
	t.Helper()
	want := 1 + btoi(positive)
	var picks []analysis.Recommendation
	for _, rec := range report.Recommendations {
		if slices.ContainsFunc(rec.Actions, func(a analysis.RecommendedAction) bool { return a.Kind == "INDEX" }) {
			picks = append(picks, rec)
		}
	}
	if len(picks) != 1 || len(picks[0].Actions) != want || picks[0].Benefit.Status != "QUANTIFIED" {
		t.Fatalf("wanted one quantified recommendation with %d actions, got %+v", want, picks)
	}
	rec := picks[0]
	var ids []string
	for _, a := range rec.Actions {
		if a.Kind != "INDEX" || a.Definition.Index == nil || a.Execution.Availability != "AVAILABLE" {
			t.Errorf("recommendation action is not executable index advice: %+v", a)
		}
		ids = append(ids, a.ID)
	}
	slices.Sort(ids)
	for _, b := range rec.Benefit.Assessments {
		applied := slices.Clone(b.ActionIDs)
		slices.Sort(applied)
		if b.Attribution != "EXACT_ACTION_SET" || !slices.Equal(applied, ids) {
			continue
		}
		for _, e := range report.Assessment.Evaluations {
			if e.ID != b.EvaluationID || e.Candidate == nil || e.Candidate.Plan == nil || e.Baseline == nil || e.Baseline.Plan == nil {
				continue
			}
			evaluated := slices.Clone(e.Scenario.ActionIDs)
			slices.Sort(evaluated)
			if !slices.Equal(evaluated, ids) || e.Scenario.IndependentEvaluation == positive {
				continue
			}
			if e.Candidate.Plan.Summary.TotalCost >= e.Baseline.Plan.Summary.TotalCost ||
				e.Candidate.Plan.Summary.TotalCost != both.TotalCost {
				t.Errorf("report lost the exact whole-query comparison: baseline=%+v candidate=%+v", e.Baseline.Plan.Summary, e.Candidate.Plan.Summary)
			}
			for _, action := range rec.Actions {
				if action.Definition.Index == nil {
					continue
				}
				if !slices.ContainsFunc(e.Candidate.Plan.Accesses, func(a analysis.EstimatedAccess) bool {
					return a.Target.TableID == action.Target.TableID && slices.Contains(a.UsedIndexes, action.Definition.Index.Name)
				}) {
					t.Errorf("missing adopted access for action %s", action.ID)
				}
			}
			return
		}
	}
	t.Errorf("combined recommendation was not linked to an evaluation of its exact adopted action set: %v", ids)
}

func searchEvaluationFor(s globalSearchResult, c *globalIndexCandidate) *globalCandidateSearchEvaluation {
	for i := range s.CandidateEvaluations {
		if s.CandidateEvaluations[i].Candidate == c {
			return &s.CandidateEvaluations[i]
		}
	}
	return nil
}
func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

type failMatrixIndex struct {
	cost.WhatIfBackend
	key *globalIndexCandidate
}

func (f failMatrixIndex) Optimize(ctx context.Context, q *cost.LogicalQuery, d *cost.PhysicalDesign, o cost.OptimizeOptions) (*cost.QueryPlanEstimate, error) {
	if td := d.Tables[f.key.Relation]; td != nil && slices.ContainsFunc(td.AddedIndexes, func(i *db.VirtualIndex) bool { return i.Name == f.key.Index.Name }) {
		return nil, fmt.Errorf("synthetic candidate evaluation failure for %s", f.key.Index.Name)
	}
	return f.WhatIfBackend.Optimize(ctx, q, d, o)
}

func (r *indexMatrixRun) checkSearch() {
	t, s := r.t, r.s
	a := r.plan("independent A reference", r.keys[0])
	var backend cost.WhatIfBackend = r.backend
	if s.FailKey {
		backend = failMatrixIndex{backend, r.keys[1]}
	}
	result, records := r.search(backend, s.Budget)
	find := func(c *globalIndexCandidate) *CandidateDecisionRecord {
		for i := range records {
			if records[i].Table == c.Table && slices.Equal(records[i].Columns, c.Columns) {
				return &records[i]
			}
		}
		t.Fatalf("decision missing for %s.%v", c.Table, c.Columns)
		return nil
	}
	first, second := find(r.keys[0]), find(r.keys[1])
	if e := first.IndependentEvaluation; e == nil || e.Status != "EVALUATED" || e.Plan == nil || e.Plan.TotalCost != a.TotalCost || len(e.UsedCandidateIDs) != 1 {
		t.Errorf("finished single-action evidence was not preserved: %+v", first)
	}
	e := second.IndependentEvaluation
	switch {
	case s.FailKey:
		if result.SearchSummary.Truncated || result.SearchSummary.DesignsAttempted != 3 || result.SearchSummary.DesignsEvaluated != 1 ||
			second.DecisionCode != "EVALUATION_FAILED" || e == nil || e.Status != "NOT_EVALUABLE" || e.Plan != nil ||
			!slices.ContainsFunc(e.Limitations, func(s string) bool { return strings.Contains(s, "synthetic candidate evaluation failure") }) {
			t.Errorf("attempted failure must preserve its distinct reason without metrics: %+v", second)
		}
	case s.Budget == 1:
		if !result.SearchSummary.Truncated || result.SearchSummary.DesignsAttempted != 1 ||
			second.DecisionCode != "SEARCH_INCOMPLETE" || e == nil || e.Status != "NOT_EVALUATED" || e.Plan != nil {
			t.Errorf("budget-limited candidate must remain unattempted: %+v", second)
		}
	default:
		if result.SearchSummary.Truncated || result.SearchSummary.DesignsAttempted != 3 || result.SearchSummary.DesignsEvaluated != 3 ||
			len(result.Selected) != 2 || e == nil || e.Status != "EVALUATED" || e.Plan == nil || len(e.UsedCandidateIDs) != 1 ||
			result.BestPlan.TotalCost >= a.TotalCost || result.BestPlan.TotalCost >= e.Plan.TotalCost {
			t.Errorf("full search must retain both independent runs and choose the cheaper combination: %+v", second)
		}
	}
}
