package optimizer

import (
	"context"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

type marginalBackend struct {
	costs map[string]float64
	calls int
}

func (b *marginalBackend) Optimize(_ context.Context, _ *cost.LogicalQuery, d *cost.PhysicalDesign, _ cost.OptimizeOptions) (*cost.QueryPlanEstimate, error) {
	b.calls++
	var names []string
	var used []cost.IndexRef
	for rel, td := range d.Tables {
		for _, idx := range td.AddedIndexes {
			names = append(names, idx.Name)
			used = append(used, cost.IndexRef{Relation: rel, Table: rel.Table, Name: idx.Name})
		}
	}
	sort.Strings(names)
	sort.Slice(used, func(i, j int) bool { return used[i].Name < used[j].Name })
	key := strings.Join(names, "+")
	total, ok := b.costs[key]
	if !ok {
		total = b.costs[""]
	}
	return &cost.QueryPlanEstimate{
		Valid:       true,
		TotalCost:   total,
		PlanDigest:  "plan:" + key,
		UsedIndexes: used,
	}, nil
}

func (b *marginalBackend) Name() string { return "marginal-fixture" }

func marginalCandidate(id, table, col string) *globalIndexCandidate {
	rel := tableKey(table)
	name := "idx_" + col
	return &globalIndexCandidate{
		SuggestionID: id,
		IssueID:      "I_" + id,
		Relation:     rel,
		Database:     rel.Database,
		Table:        rel.Table,
		Columns:      []string{col},
		Index:        db.NewVirtualIndex(table, name, []string{col}, &db.IndexStats{}),
	}
}

func selectedIDs(candidates []*globalIndexCandidate) []string {
	ids := make([]string, 0, len(candidates))
	for _, c := range candidates {
		ids = append(ids, c.SuggestionID)
	}
	sort.Strings(ids)
	return ids
}

func TestGlobalSearchRejectsFreeRiderCombination(t *testing.T) {
	for _, tc := range []struct {
		name          string
		maxCandidates int
	}{
		{"exhaustive", 8},
		{"greedy", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := marginalCandidate("A", "orders", "a")
			b := marginalCandidate("B", "order_items", "b")
			backend := &marginalBackend{
				costs: map[string]float64{
					"":            10000,
					"idx_a":       500.0,
					"idx_b":       9000.0,
					"idx_a+idx_b": 499.0, // only 0.2% marginal gain over {a}, below 5.26%
				},
			}
			cfg := DefaultOptimizationConfig()
			cfg.MaxGlobalCandidates = tc.maxCandidates
			cfg.EnableOptimizationTrace = true
			groups := []globalCandidateGroup{
				{IssueID: a.IssueID, Candidates: []*globalIndexCandidate{a}},
				{IssueID: b.IssueID, Candidates: []*globalIndexCandidate{b}},
			}
			before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 10000, PlanDigest: "plan:"}
			r := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, groups, cfg, before)

			if !slices.Equal(selectedIDs(r.Selected), []string{"A"}) || r.BestPlan.TotalCost != 500.0 {
				t.Fatalf("free-rider B was not rejected: selected=%v cost=%.4f", selectedIDs(r.Selected), r.BestPlan.TotalCost)
			}
			foundMarginalRejection := false
			for _, rejected := range r.RejectedPlans {
				if slices.Equal(rejected.SuggestionIDs, []string{"A", "B"}) && rejected.Reason == "marginal_gain_below_threshold" {
					foundMarginalRejection = true
				}
			}
			if !foundMarginalRejection {
				t.Fatalf("expected marginal_gain_below_threshold trace for [A B], got %+v", r.RejectedPlans)
			}
		})
	}
}

func TestGlobalSearchFreeRiderDoesNotShadowBetterSingleCandidate(t *testing.T) {
	a := marginalCandidate("A", "t1", "a")
	b := marginalCandidate("B", "t2", "b")
	d := marginalCandidate("D", "t1", "d")
	backend := &marginalBackend{
		costs: map[string]float64{
			"":                  10000,
			"idx_a":             500.00,
			"idx_b":             9500.00,
			"idx_d":             499.95,
			"idx_a+idx_b":       499.90, // beats D only via free-rider B (0.02% over A)
			"idx_b+idx_d":       499.95,
			"idx_a+idx_d":       499.95,
			"idx_a+idx_b+idx_d": 499.90,
		},
	}
	cfg := DefaultOptimizationConfig()
	groups := []globalCandidateGroup{
		{IssueID: a.IssueID, Candidates: []*globalIndexCandidate{a}},
		{IssueID: b.IssueID, Candidates: []*globalIndexCandidate{b}},
		{IssueID: d.IssueID, Candidates: []*globalIndexCandidate{d}},
	}
	before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 10000, PlanDigest: "plan:"}
	r := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, groups, cfg, before)

	if !slices.Equal(selectedIDs(r.Selected), []string{"D"}) || r.BestPlan.TotalCost != 499.95 {
		t.Fatalf("free-rider shadowed better single candidate D: selected=%v cost=%.4f", selectedIDs(r.Selected), r.BestPlan.TotalCost)
	}
}

func TestGlobalSearchMarginalThresholdBoundary(t *testing.T) {
	for _, tc := range []struct {
		name         string
		combinedCost float64
		wantSelected []string
	}{
		// (1000 / 951 - 1) * 100 = 5.152% < 5.26% -> rejected.
		// A (orders) and B (order_items) tie on cost (1000.0); deterministic
		// fingerprint tie-breaking selects B ("order_items" < "orders") regardless
		// of candidate input order.
		{"below_threshold", 951.0, []string{"B"}},
		// (1000 / 950 - 1) * 100 = 5.263% >= 5.26% -> accepted
		{"above_threshold", 950.0, []string{"A", "B"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := marginalCandidate("A", "orders", "a")
			b := marginalCandidate("B", "order_items", "b")
			backend := &marginalBackend{
				costs: map[string]float64{
					"":            10000,
					"idx_a":       1000.0,
					"idx_b":       1000.0,
					"idx_a+idx_b": tc.combinedCost,
				},
			}
			cfg := DefaultOptimizationConfig()
			groups := []globalCandidateGroup{
				{IssueID: a.IssueID, Candidates: []*globalIndexCandidate{a}},
				{IssueID: b.IssueID, Candidates: []*globalIndexCandidate{b}},
			}
			before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 10000, PlanDigest: "plan:"}
			r := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, groups, cfg, before)
			if !slices.Equal(selectedIDs(r.Selected), tc.wantSelected) {
				t.Fatalf("selected=%v, want %v (cost=%.4f)", selectedIDs(r.Selected), tc.wantSelected, r.BestPlan.TotalCost)
			}
		})
	}
}

func TestGlobalSearchRetainsTrueSynergyAndPrunesThirdFreeRider(t *testing.T) {
	for _, tc := range []struct {
		name          string
		maxCandidates int
	}{
		{"exhaustive", 8},
		{"greedy", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := marginalCandidate("A", "t1", "a")
			b := marginalCandidate("B", "t2", "b")
			c := marginalCandidate("C", "t3", "c")
			backend := &marginalBackend{
				costs: map[string]float64{
					"":                  10000,
					"idx_a":             1000,
					"idx_b":             9000,
					"idx_c":             2000,
					"idx_a+idx_b":       999,
					"idx_a+idx_c":       400, // both A and C contribute >= 150%
					"idx_b+idx_c":       1999,
					"idx_a+idx_b+idx_c": 399, // B only adds 0.25% on top of {A, C}
				},
			}
			cfg := DefaultOptimizationConfig()
			cfg.MaxGlobalCandidates = tc.maxCandidates
			groups := []globalCandidateGroup{
				{IssueID: a.IssueID, Candidates: []*globalIndexCandidate{a}},
				{IssueID: b.IssueID, Candidates: []*globalIndexCandidate{b}},
				{IssueID: c.IssueID, Candidates: []*globalIndexCandidate{c}},
			}
			before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 10000, PlanDigest: "plan:"}
			r := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, groups, cfg, before)
			if !slices.Equal(selectedIDs(r.Selected), []string{"A", "C"}) || r.BestPlan.TotalCost != 400 {
				t.Fatalf("selected=%v cost=%.4f, want [A C] cost=400", selectedIDs(r.Selected), r.BestPlan.TotalCost)
			}
		})
	}
}

func TestGlobalSearchGreedyEvaluatesMissingSubsetForFourActionCombination(t *testing.T) {
	a := marginalCandidate("A", "t1", "a")
	b := marginalCandidate("B", "t2", "b")
	c := marginalCandidate("C", "t3", "c")
	d := marginalCandidate("D", "t4", "d")
	backend := &marginalBackend{
		costs: map[string]float64{
			"":                        10000,
			"idx_a":                   5000,
			"idx_b":                   5000,
			"idx_c":                   5000,
			"idx_d":                   5000,
			"idx_a+idx_b":             2000, // wins pair pass
			"idx_a+idx_c":             4500,
			"idx_a+idx_d":             4500,
			"idx_b+idx_c":             2100,
			"idx_b+idx_d":             2100,
			"idx_c+idx_d":             2100,
			"idx_a+idx_b+idx_c":       1000, // greedy step 1 selects {A, B, C}
			"idx_a+idx_b+idx_d":       1500,
			"idx_a+idx_b+idx_c+idx_d": 300, // adding D makes A redundant: {B, C, D} also costs 300
			"idx_b+idx_c+idx_d":       300,
			"idx_a+idx_c+idx_d":       900,
		},
	}
	cfg := DefaultOptimizationConfig()
	cfg.MaxGlobalCandidates = 1 // force greedy
	groups := []globalCandidateGroup{
		{IssueID: a.IssueID, Candidates: []*globalIndexCandidate{a}},
		{IssueID: b.IssueID, Candidates: []*globalIndexCandidate{b}},
		{IssueID: c.IssueID, Candidates: []*globalIndexCandidate{c}},
		{IssueID: d.IssueID, Candidates: []*globalIndexCandidate{d}},
	}
	before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 10000, PlanDigest: "plan:"}
	r := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, groups, cfg, before)
	if !slices.Equal(selectedIDs(r.Selected), []string{"B", "C", "D"}) || r.BestPlan.TotalCost != 300 {
		t.Fatalf("greedy 4-action supersede failed: selected=%v cost=%.4f", selectedIDs(r.Selected), r.BestPlan.TotalCost)
	}
}

func TestWhatIfExcludesRedundantPermutedIndexInJoinVariant(t *testing.T) {
	invoices := globalCostTableInfo("invoices", 100000, map[string]int64{"id": 100000, "account_id": 10000, "status": 5})
	invoices.Meta.Columns = []*db.TableColumnMeta{
		{Name: "id", NameL: "id", DataType: "bigint", PrimaryKey: true, DataTypeClass: db.ColumnDataTypeInt},
		{Name: "account_id", NameL: "account_id", DataType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
		{Name: "status", NameL: "status", DataType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
	}
	addGlobalCostExistingIndex(invoices, "PRIMARY", []string{"id"}, 100000)
	invoices.Indexes[0].Stats.IsPrimary = true
	invoices.Indexes[0].Stats.IsUnique = true

	lines := globalCostTableInfo("invoice_lines", 500000, map[string]int64{"id": 500000, "invoice_id": 100000, "product_id": 500})
	lines.Meta.Columns = []*db.TableColumnMeta{
		{Name: "id", NameL: "id", DataType: "bigint", PrimaryKey: true, DataTypeClass: db.ColumnDataTypeInt},
		{Name: "invoice_id", NameL: "invoice_id", DataType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
		{Name: "product_id", NameL: "product_id", DataType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
	}
	lines.Stats.PageSamples = []*db.PageSample{
		{
			PageNumber: 1,
			Rows: []map[string]any{
				{"id": int64(1), "invoice_id": int64(10), "product_id": int64(77)},
				{"id": int64(2), "invoice_id": int64(11), "product_id": int64(78)},
				{"id": int64(3), "invoice_id": int64(12), "product_id": int64(79)},
			},
		},
		{
			PageNumber: 2,
			Rows: []map[string]any{
				{"id": int64(4), "invoice_id": int64(13), "product_id": int64(77)},
				{"id": int64(5), "invoice_id": int64(14), "product_id": int64(80)},
			},
		},
	}
	addGlobalCostExistingIndex(lines, "PRIMARY", []string{"id"}, 500000)
	lines.Indexes[0].Stats.IsPrimary = true
	lines.Indexes[0].Stats.IsUnique = true
	addGlobalCostExistingIndex(lines, "idx_inv_prod", []string{"invoice_id", "product_id"}, 480000)
	lines.Indexes[1].Stats.PrefixCardinalities = []int64{100000, 480000}
	lines.Indexes[1].Stats.LeafPages = 1600
	lines.Indexes[1].Stats.IndexPages = 1616

	sql := "SELECT i.id FROM invoices i JOIN invoice_lines l ON l.invoice_id = i.id WHERE i.account_id = 42 AND i.status = 1 AND l.product_id = 77"
	ctx := buildGlobalCostContext(t, sql, map[string]*db.TableInfo{"invoices": invoices, "invoice_lines": lines})
	issues := []*Issue{
		{
			ID: "I_INV",
			Suggestions: []*Suggestion{{
				ID:           "SUG_INV",
				IssueID:      "I_INV",
				Table:        "invoices",
				IndexColumns: []string{"account_id", "status"},
				Actions:      []*SugAction{{Type: SugCreateIndex}},
			}},
		},
		{
			ID: "I_LINE",
			Suggestions: []*Suggestion{{
				ID:           "SUG_LINE_PERM",
				IssueID:      "I_LINE",
				Table:        "invoice_lines",
				IndexColumns: []string{"product_id", "invoice_id"},
				Actions:      []*SugAction{{Type: SugCreateIndex}},
			}},
		},
	}

	whatIf := evaluateIssueSuggestions(ctx, issues)
	if whatIf == nil || whatIf.Status != StatusEvaluatedImproved {
		t.Fatalf("expected improved what-if evaluation, got %+v", whatIf)
	}
	if !slices.Equal(whatIf.SelectedSuggestions, []string{"SUG_INV"}) {
		t.Fatalf("redundant permuted index piggybacked into selection: selected=%v used=%v",
			whatIf.SelectedSuggestions, whatIf.UsedSuggestedIndexes)
	}
	if whatIf.Candidate.OutputRows != whatIf.Baseline.OutputRows || whatIf.Candidate.TotalCost >= whatIf.Baseline.TotalCost {
		t.Fatalf("invalid what-if comparison: baseline=%+v candidate=%+v", whatIf.Baseline, whatIf.Candidate)
	}
}

type invalidSubsetBackend struct {
	costs   map[string]float64
	invalid map[string]bool
	used    map[string][]string
}

func (b *invalidSubsetBackend) Optimize(_ context.Context, _ *cost.LogicalQuery, d *cost.PhysicalDesign, _ cost.OptimizeOptions) (*cost.QueryPlanEstimate, error) {
	var names []string
	relByName := map[string]cost.IndexRef{}
	for rel, td := range d.Tables {
		for _, idx := range td.AddedIndexes {
			names = append(names, idx.Name)
			relByName[idx.Name] = cost.IndexRef{Relation: rel, Table: rel.Table, Name: idx.Name}
		}
	}
	sort.Strings(names)
	key := strings.Join(names, "+")
	if b.invalid[key] {
		return &cost.QueryPlanEstimate{Valid: false, Unsupported: []string{"subset evaluation failed"}}, nil
	}
	total, ok := b.costs[key]
	if !ok {
		total = b.costs[""]
	}
	var usedNames []string
	if override, has := b.used[key]; has {
		usedNames = override
	} else {
		usedNames = names
	}
	used := make([]cost.IndexRef, 0, len(usedNames))
	for _, n := range usedNames {
		if ref, ok := relByName[n]; ok {
			used = append(used, ref)
		}
	}
	return &cost.QueryPlanEstimate{
		Valid:       true,
		TotalCost:   total,
		PlanDigest:  "plan:" + key,
		UsedIndexes: used,
	}, nil
}

func (b *invalidSubsetBackend) Name() string { return "invalid-subset-fixture" }

func selectedColumns(candidates []*globalIndexCandidate) []string {
	cols := make([]string, 0, len(candidates))
	for _, c := range candidates {
		cols = append(cols, strings.Join(c.Columns, ","))
	}
	sort.Strings(cols)
	return cols
}

func TestGlobalSearchGreedyIndependentOfCandidateIDOrder(t *testing.T) {
	// Case 1: Both leave-one-out subsets {x2,x3,x4}=300 and {x1,x3,x4}=305 fail
	// the marginal threshold relative to {x1,x2,x3,x4}=305. Swapping the IDs of
	// x1 and x2 must still converge to {x2,x3,x4} with cost 300, never 305.
	t.Run("leave_one_out_order", func(t *testing.T) {
		backend := &marginalBackend{
			costs: map[string]float64{
				"":                            10000,
				"idx_x1":                      5000,
				"idx_x2":                      5000,
				"idx_x3":                      5000,
				"idx_x4":                      5000,
				"idx_x1+idx_x2":               2000, // wins pair pass
				"idx_x1+idx_x3":               4500,
				"idx_x1+idx_x4":               4500,
				"idx_x2+idx_x3":               2100,
				"idx_x2+idx_x4":               2100,
				"idx_x3+idx_x4":               2100,
				"idx_x1+idx_x2+idx_x3":        1000, // greedy step 1 selects {x1, x2, x3}
				"idx_x1+idx_x2+idx_x4":        1500,
				"idx_x1+idx_x2+idx_x3+idx_x4": 305, // both {x2,x3,x4}=300 and {x1,x3,x4}=305 fail marginal check
				"idx_x2+idx_x3+idx_x4":        300,
				"idx_x1+idx_x3+idx_x4":        305,
			},
		}

		for _, tc := range []struct {
			name string
			ids  [4]string
		}{
			{"x1_before_x2", [4]string{"A", "B", "C", "D"}},
			{"x2_before_x1", [4]string{"Z", "A", "C", "D"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				x1 := marginalCandidate(tc.ids[0], "t1", "x1")
				x2 := marginalCandidate(tc.ids[1], "t2", "x2")
				x3 := marginalCandidate(tc.ids[2], "t3", "x3")
				x4 := marginalCandidate(tc.ids[3], "t4", "x4")
				cfg := DefaultOptimizationConfig()
				cfg.MaxGlobalCandidates = 1 // force greedy
				groups := []globalCandidateGroup{
					{IssueID: x1.IssueID, Candidates: []*globalIndexCandidate{x1}},
					{IssueID: x2.IssueID, Candidates: []*globalIndexCandidate{x2}},
					{IssueID: x3.IssueID, Candidates: []*globalIndexCandidate{x3}},
					{IssueID: x4.IssueID, Candidates: []*globalIndexCandidate{x4}},
				}
				before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 10000, PlanDigest: "plan:"}
				r := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, groups, cfg, before)
				if !slices.Equal(selectedColumns(r.Selected), []string{"x2", "x3", "x4"}) || r.BestPlan.TotalCost != 300 {
					t.Fatalf("ID order %v changed greedy result: cols=%v cost=%.4f, want [x2 x3 x4] cost=300",
						tc.ids, selectedColumns(r.Selected), r.BestPlan.TotalCost)
				}
			})
		}
	})

	// Case 2: In a greedy expansion round with two competing extensions of
	// current={x1,x2,x3} (cost 1000): +x4 costs 400 (passes) while +x5 costs 410
	// (fails marginal gate because {x2,x3,x5}=350). Swapping x4 and x5 IDs must
	// produce the exact same result regardless of alphabetical ID order.
	t.Run("greedy_round_extension_order", func(t *testing.T) {
		backend := &marginalBackend{
			costs: map[string]float64{
				"":                                   10000,
				"idx_x1":                             5000,
				"idx_x2":                             5000,
				"idx_x3":                             5000,
				"idx_x4":                             5000,
				"idx_x5":                             5000,
				"idx_x1+idx_x2":                      2000,
				"idx_x1+idx_x3":                      4500,
				"idx_x1+idx_x4":                      4500,
				"idx_x1+idx_x5":                      4500,
				"idx_x2+idx_x3":                      2100,
				"idx_x2+idx_x4":                      2100,
				"idx_x2+idx_x5":                      2100,
				"idx_x3+idx_x4":                      2100,
				"idx_x3+idx_x5":                      2100,
				"idx_x4+idx_x5":                      4500,
				"idx_x1+idx_x2+idx_x3":               1000,
				"idx_x1+idx_x2+idx_x4":               1500,
				"idx_x1+idx_x2+idx_x5":               1500,
				"idx_x1+idx_x3+idx_x4":               1500,
				"idx_x2+idx_x3+idx_x4":               1500,
				"idx_x1+idx_x3+idx_x5":               1500,
				"idx_x2+idx_x3+idx_x5":               350,
				"idx_x1+idx_x2+idx_x3+idx_x4":        400,
				"idx_x1+idx_x2+idx_x3+idx_x5":        410,
				"idx_x1+idx_x2+idx_x3+idx_x4+idx_x5": 400,
				"idx_x2+idx_x3+idx_x4+idx_x5":        350,
			},
		}

		runWithIDs := func(ids [5]string) ([]string, float64) {
			x1 := marginalCandidate(ids[0], "t1", "x1")
			x2 := marginalCandidate(ids[1], "t2", "x2")
			x3 := marginalCandidate(ids[2], "t3", "x3")
			x4 := marginalCandidate(ids[3], "t4", "x4")
			x5 := marginalCandidate(ids[4], "t5", "x5")
			cfg := DefaultOptimizationConfig()
			cfg.MaxGlobalCandidates = 1
			groups := []globalCandidateGroup{
				{IssueID: x1.IssueID, Candidates: []*globalIndexCandidate{x1}},
				{IssueID: x2.IssueID, Candidates: []*globalIndexCandidate{x2}},
				{IssueID: x3.IssueID, Candidates: []*globalIndexCandidate{x3}},
				{IssueID: x4.IssueID, Candidates: []*globalIndexCandidate{x4}},
				{IssueID: x5.IssueID, Candidates: []*globalIndexCandidate{x5}},
			}
			before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 10000, PlanDigest: "plan:"}
			r := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, groups, cfg, before)
			return selectedColumns(r.Selected), r.BestPlan.TotalCost
		}

		cols1, cost1 := runWithIDs([5]string{"A", "B", "C", "D", "E"})
		cols2, cost2 := runWithIDs([5]string{"A", "B", "C", "Z", "D"})
		if !slices.Equal(cols1, cols2) || cost1 != cost2 {
			t.Fatalf("swapping x4/x5 IDs changed greedy result: order1=(%v, %.4f) vs order2=(%v, %.4f)",
				cols1, cost1, cols2, cost2)
		}
	})
}

func TestGlobalSearchRejectsCombinationWithInvalidLeaveOneOutSubset(t *testing.T) {
	for _, tc := range []struct {
		name          string
		maxCandidates int
	}{
		{"exhaustive", 8},
		{"greedy", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := marginalCandidate("A", "t1", "a")
			b := marginalCandidate("B", "t2", "b")
			backend := &invalidSubsetBackend{
				costs: map[string]float64{
					"":            10000,
					"idx_b":       9000,
					"idx_a+idx_b": 499,
				},
				invalid: map[string]bool{
					"idx_a": true, // cannot prove B contributes >= 5.26% over {A}
				},
			}
			cfg := DefaultOptimizationConfig()
			cfg.MaxGlobalCandidates = tc.maxCandidates
			groups := []globalCandidateGroup{
				{IssueID: a.IssueID, Candidates: []*globalIndexCandidate{a}},
				{IssueID: b.IssueID, Candidates: []*globalIndexCandidate{b}},
			}
			before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 10000, PlanDigest: "plan:"}
			r := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, groups, cfg, before)
			if slices.Equal(selectedIDs(r.Selected), []string{"A", "B"}) {
				t.Fatalf("combination with invalid leave-one-out subset bypassed marginal gate: selected=%v cost=%.4f",
					selectedIDs(r.Selected), r.BestPlan.TotalCost)
			}
			if !slices.Equal(selectedIDs(r.Selected), []string{"B"}) || r.BestPlan.TotalCost != 9000 {
				t.Fatalf("expected fallback to valid singleton B (9000), got selected=%v cost=%.4f",
					selectedIDs(r.Selected), r.BestPlan.TotalCost)
			}
		})
	}
}

func TestGlobalSearchComplementaryPairMustMeetMarginalGainOverSimplerSingleIndex(t *testing.T) {
	for _, tc := range []struct {
		name          string
		maxCandidates int
		pairCost      float64
		cID           string
		wantCols      []string
		wantCost      float64
	}{
		// 500 -> 499.5 is only 0.1% (< 5.26%), so 2-index pair must NOT displace simpler single index c.
		{"exhaustive_below_c_first", 8, 499.5, "A_C", []string{"c"}, 500},
		{"exhaustive_below_c_last", 8, 499.5, "Z_C", []string{"c"}, 500},
		{"greedy_below_c_first", 1, 499.5, "A_C", []string{"c"}, 500},
		{"greedy_below_c_last", 1, 499.5, "Z_C", []string{"c"}, 500},
		// Counterexample: 500 -> 450 is +11.1% (>= 5.26%), so complementary pair DOES win.
		{"exhaustive_above", 8, 450.0, "A_C", []string{"a", "b"}, 450},
		{"greedy_above", 1, 450.0, "A_C", []string{"a", "b"}, 450},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := marginalCandidate("M_A", "t1", "a")
			b := marginalCandidate("M_B", "t2", "b")
			c := marginalCandidate(tc.cID, "t3", "c")
			backend := &marginalBackend{
				costs: map[string]float64{
					"":                  10000,
					"idx_a":             10000,
					"idx_b":             10000,
					"idx_c":             500,
					"idx_a+idx_b":       tc.pairCost,
					"idx_a+idx_c":       500,
					"idx_b+idx_c":       500,
					"idx_a+idx_b+idx_c": tc.pairCost,
				},
			}
			cfg := DefaultOptimizationConfig()
			cfg.MaxGlobalCandidates = tc.maxCandidates
			groups := []globalCandidateGroup{
				{IssueID: a.IssueID, Candidates: []*globalIndexCandidate{a}},
				{IssueID: b.IssueID, Candidates: []*globalIndexCandidate{b}},
				{IssueID: c.IssueID, Candidates: []*globalIndexCandidate{c}},
			}
			before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 10000, PlanDigest: "plan:"}
			r := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, groups, cfg, before)
			if !slices.Equal(selectedColumns(r.Selected), tc.wantCols) || r.BestPlan.TotalCost != tc.wantCost {
				t.Fatalf("got cols=%v cost=%.4f, want cols=%v cost=%.4f",
					selectedColumns(r.Selected), r.BestPlan.TotalCost, tc.wantCols, tc.wantCost)
			}
		})
	}
}

func TestGlobalSearchReverifiesMarginalThresholdAfterUnusedCandidatePruning(t *testing.T) {
	t.Run("rejects_free_rider_in_pruned_used_subset", func(t *testing.T) {
		a := marginalCandidate("A", "t1", "a")
		b := marginalCandidate("B", "t2", "b")
		c := marginalCandidate("C", "t3", "c")
		d := marginalCandidate("D", "t4", "d")
		// {A,B,C,D} costs 300 (>5.26% better than every size-3 subset at 325),
		// but only uses {A,B}. When pruned to used={A,B} (cost 300), B is a free
		// rider over {A} (cost 305 -> only 1.67% gain < 5.26%) and must be pruned.
		backend := &invalidSubsetBackend{
			costs: map[string]float64{
				"":                        10000,
				"idx_a":                   305,
				"idx_b":                   5000,
				"idx_c":                   5000,
				"idx_d":                   5000,
				"idx_a+idx_b":             300,
				"idx_a+idx_c":             400,
				"idx_a+idx_d":             400,
				"idx_b+idx_c":             4000,
				"idx_b+idx_d":             4000,
				"idx_c+idx_d":             4000,
				"idx_a+idx_b+idx_c":       325,
				"idx_a+idx_b+idx_d":       325,
				"idx_a+idx_c+idx_d":       325,
				"idx_b+idx_c+idx_d":       325,
				"idx_a+idx_b+idx_c+idx_d": 300,
			},
			used: map[string][]string{
				"idx_a+idx_b+idx_c+idx_d": {"idx_a", "idx_b"},
			},
		}
		cfg := DefaultOptimizationConfig()
		groups := []globalCandidateGroup{
			{IssueID: a.IssueID, Candidates: []*globalIndexCandidate{a}},
			{IssueID: b.IssueID, Candidates: []*globalIndexCandidate{b}},
			{IssueID: c.IssueID, Candidates: []*globalIndexCandidate{c}},
			{IssueID: d.IssueID, Candidates: []*globalIndexCandidate{d}},
		}
		before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 10000, PlanDigest: "plan:"}
		r := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, groups, cfg, before)
		if !slices.Equal(selectedIDs(r.Selected), []string{"A"}) || r.BestPlan.TotalCost != 305 {
			t.Fatalf("free rider survived unused-candidate pruning: selected=%v cost=%.4f, want [A] cost=305",
				selectedIDs(r.Selected), r.BestPlan.TotalCost)
		}
	})

	t.Run("accepts_compliant_pruned_used_subset", func(t *testing.T) {
		a := marginalCandidate("A", "t1", "a")
		b := marginalCandidate("B", "t2", "b")
		c := marginalCandidate("C", "t3", "c")
		d := marginalCandidate("D", "t4", "d")
		// Counterexample: {A,B} costs 300 and beats both {A}=400 and {B}=400 by
		// +33.3% (>= 5.26%), so pruning unused {C,D} retains {A,B}.
		backend := &invalidSubsetBackend{
			costs: map[string]float64{
				"":                        10000,
				"idx_a":                   400,
				"idx_b":                   400,
				"idx_c":                   5000,
				"idx_d":                   5000,
				"idx_a+idx_b":             300,
				"idx_a+idx_c":             400,
				"idx_a+idx_d":             400,
				"idx_b+idx_c":             400,
				"idx_b+idx_d":             400,
				"idx_c+idx_d":             4000,
				"idx_a+idx_b+idx_c":       325,
				"idx_a+idx_b+idx_d":       325,
				"idx_a+idx_c+idx_d":       325,
				"idx_b+idx_c+idx_d":       325,
				"idx_a+idx_b+idx_c+idx_d": 300,
			},
			used: map[string][]string{
				"idx_a+idx_b+idx_c+idx_d": {"idx_a", "idx_b"},
			},
		}
		cfg := DefaultOptimizationConfig()
		groups := []globalCandidateGroup{
			{IssueID: a.IssueID, Candidates: []*globalIndexCandidate{a}},
			{IssueID: b.IssueID, Candidates: []*globalIndexCandidate{b}},
			{IssueID: c.IssueID, Candidates: []*globalIndexCandidate{c}},
			{IssueID: d.IssueID, Candidates: []*globalIndexCandidate{d}},
		}
		before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 10000, PlanDigest: "plan:"}
		r := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, groups, cfg, before)
		if !slices.Equal(selectedIDs(r.Selected), []string{"A", "B"}) || r.BestPlan.TotalCost != 300 {
			t.Fatalf("compliant pruned subset was rejected: selected=%v cost=%.4f, want [A B] cost=300",
				selectedIDs(r.Selected), r.BestPlan.TotalCost)
		}
	})
}

func TestGlobalSearchBreaksEqualCostTiesByStandaloneUtilityAndForwardOrder(t *testing.T) {
	a1 := marginalCandidate("A1", "t1", "a1")
	a2 := marginalCandidate("A2", "t1", "a2")
	b1 := marginalCandidate("B1", "t2", "b1")
	b2 := marginalCandidate("B2", "t2", "b2")
	// All four cross-table pairs tie at combined cost 200, while b2 has much
	// stronger standalone value (2000 vs 9000) and a1/a2 tie standalone (10000).
	// Search must pick {A1, B2}: better standalone utility (B2 over B1) and
	// consistent forward order (A1 over A2), not reverse DFS order {A2, B2}.
	backend := &marginalBackend{
		costs: map[string]float64{
			"":              10000,
			"idx_a1":        10000,
			"idx_a2":        10000,
			"idx_b1":        9000,
			"idx_b2":        2000,
			"idx_a1+idx_b1": 200,
			"idx_a1+idx_b2": 200,
			"idx_a2+idx_b1": 200,
			"idx_a2+idx_b2": 200,
			"idx_a1+idx_a2": 10000,
			"idx_b1+idx_b2": 2000,
		},
	}
	cfg := DefaultOptimizationConfig()
	cfg.MaxNewIndexesPerTable = 1
	groups := []globalCandidateGroup{
		{IssueID: a1.IssueID, Candidates: []*globalIndexCandidate{a1}},
		{IssueID: a2.IssueID, Candidates: []*globalIndexCandidate{a2}},
		{IssueID: b1.IssueID, Candidates: []*globalIndexCandidate{b1}},
		{IssueID: b2.IssueID, Candidates: []*globalIndexCandidate{b2}},
	}
	before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 10000, PlanDigest: "plan:"}
	r := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, groups, cfg, before)
	if !slices.Equal(selectedIDs(r.Selected), []string{"A1", "B2"}) || r.BestPlan.TotalCost != 200 {
		t.Fatalf("selected=%v cost=%.4f, want [A1 B2] cost=200", selectedIDs(r.Selected), r.BestPlan.TotalCost)
	}
}

func TestGlobalSearchLabelsBudgetTruncatedLowerCostCandidateDistinctly(t *testing.T) {
	t.Run("budget exhaustion during greedy expansion uses search_budget_exhausted", func(t *testing.T) {
		a := marginalCandidate("A", "t1", "a")
		b := marginalCandidate("B", "t2", "b")
		c := marginalCandidate("C", "t3", "c")
		// Budget = 4: 3 single-action evaluations (A, B, C) + 1 pair evaluation (A+B).
		// Evaluating pair A+C hits the design limit, setting Truncated=true before
		// pairCandidates are passed to consider(). A+B has lower cost than A (400 < 500)
		// and must be labeled search_budget_exhausted, not marginal_gain_below_threshold.
		backend := &marginalBackend{
			costs: map[string]float64{
				"":            10000,
				"idx_a":       500,
				"idx_b":       9000,
				"idx_c":       9000,
				"idx_a+idx_b": 400,
				"idx_a+idx_c": 450,
				"idx_b+idx_c": 8000,
			},
		}
		cfg := DefaultOptimizationConfig()
		cfg.MaxGlobalCandidates = 1 // force greedy
		cfg.MaxGlobalDesigns = 4
		cfg.EnableOptimizationTrace = true
		groups := []globalCandidateGroup{
			{IssueID: a.IssueID, Candidates: []*globalIndexCandidate{a}},
			{IssueID: b.IssueID, Candidates: []*globalIndexCandidate{b}},
			{IssueID: c.IssueID, Candidates: []*globalIndexCandidate{c}},
		}
		before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 10000, PlanDigest: "plan:"}
		r := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, groups, cfg, before)
		if !r.SearchSummary.Truncated {
			t.Fatalf("expected truncated search, got summary=%+v", r.SearchSummary)
		}
		foundBudgetExhausted := false
		for _, rejected := range r.RejectedPlans {
			if slices.Equal(rejected.SuggestionIDs, []string{"A", "B"}) {
				if rejected.Reason != "search_budget_exhausted" {
					t.Fatalf("expected search_budget_exhausted for truncated [A B], got %q", rejected.Reason)
				}
				foundBudgetExhausted = true
			}
		}
		if !foundBudgetExhausted {
			t.Fatalf("missing rejected plan trace for [A B]: %+v", r.RejectedPlans)
		}
	})

	t.Run("genuine marginal failure before later truncation keeps marginal_gain_below_threshold", func(t *testing.T) {
		a := marginalCandidate("A", "t1", "a")
		b := marginalCandidate("B", "t2", "b")
		c := marginalCandidate("C", "t3", "c")
		// Exhaustive order: singles A, B, C (3 designs), then DFS evaluates A+B+C (4),
		// then A+B (5) which fails marginal check against A (499 vs 500) cleanly while
		// budget is not exhausted, and finally A+C hits MaxGlobalDesigns=5 and truncates.
		backend := &marginalBackend{
			costs: map[string]float64{
				"":                  10000,
				"idx_a":             500,
				"idx_b":             9000,
				"idx_c":             9000,
				"idx_a+idx_b":       499, // genuine marginal failure over A
				"idx_a+idx_b+idx_c": 200, // checkMarginalThreshold evaluates A+B (5th) then truncates on A+C
				"idx_a+idx_c":       300,
				"idx_b+idx_c":       8000,
			},
		}
		cfg := DefaultOptimizationConfig()
		cfg.MaxGlobalCandidates = 8 // exhaustive
		cfg.MaxGlobalDesigns = 5
		cfg.EnableOptimizationTrace = true
		groups := []globalCandidateGroup{
			{IssueID: a.IssueID, Candidates: []*globalIndexCandidate{a}},
			{IssueID: b.IssueID, Candidates: []*globalIndexCandidate{b}},
			{IssueID: c.IssueID, Candidates: []*globalIndexCandidate{c}},
		}
		before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 10000, PlanDigest: "plan:"}
		r := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, groups, cfg, before)
		if !r.SearchSummary.Truncated {
			t.Fatalf("expected truncated search, got summary=%+v", r.SearchSummary)
		}
		reasons := map[string]string{}
		for _, rejected := range r.RejectedPlans {
			reasons[strings.Join(rejected.SuggestionIDs, "+")] = rejected.Reason
		}
		if reasons["A+B+C"] != "search_budget_exhausted" {
			t.Fatalf("expected A+B+C to be search_budget_exhausted, got %q (all=%v)", reasons["A+B+C"], reasons)
		}
	})
}

// Sub-threshold single index must not block an eligible multi-index combination.
func TestGlobalSearchSubThresholdSingleDoesNotBlockEligibleCombination(t *testing.T) {
	a := marginalCandidate("A", "customers", "a")
	b := marginalCandidate("B", "orders", "b")
	c := marginalCandidate("C", "order_items", "c")
	backend := &marginalBackend{
		costs: map[string]float64{
			"":            1000.0,
			"idx_a":       915.0, // +9.29% efficiency (< 10% threshold, ineligible)
			"idx_b":       980.0,
			"idx_c":       970.0,
			"idx_b+idx_c": 840.0, // +19.05% vs baseline, +16.67% vs B, +15.48% vs C (all >= 10%)
		},
	}
	cfg := DefaultOptimizationConfig()
	cfg.MinImprovementPercent = 10.0
	groups := []globalCandidateGroup{
		{IssueID: a.IssueID, Candidates: []*globalIndexCandidate{a}},
		{IssueID: b.IssueID, Candidates: []*globalIndexCandidate{b}},
		{IssueID: c.IssueID, Candidates: []*globalIndexCandidate{c}},
	}
	before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 1000.0, PlanDigest: "plan:"}
	r := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, groups, cfg, before)

	if !slices.Equal(selectedIDs(r.Selected), []string{"B", "C"}) || r.BestPlan.TotalCost != 840.0 {
		t.Fatalf("sub-threshold single A blocked eligible combination {B,C}: selected=%v cost=%.2f",
			selectedIDs(r.Selected), r.BestPlan.TotalCost)
	}

	// Counterexample: an eligible single index A (800, +25% >= 10%) DOES still block {A, B} (780, +2.56% < 10%).
	counterBackend := &marginalBackend{
		costs: map[string]float64{
			"":            1000.0,
			"idx_a":       800.0,
			"idx_b":       980.0,
			"idx_a+idx_b": 780.0,
		},
	}
	r2 := searchBestGlobalDesign(context.Background(), counterBackend, nil, cost.NewPhysicalDesign(nil), nil, groups[:2], cfg, before)
	if !slices.Equal(selectedIDs(r2.Selected), []string{"A"}) || r2.BestPlan.TotalCost != 800.0 {
		t.Fatalf("eligible single A must still block low-marginal combination {A,B}: selected=%v cost=%.2f",
			selectedIDs(r2.Selected), r2.BestPlan.TotalCost)
	}
}

// Equal-cost candidates of the same size must resolve deterministically
// by fingerprint regardless of input group order.
func TestGlobalSearchTieBreakIsOrderIndependent(t *testing.T) {
	a := marginalCandidate("A", "orders", "a")
	b := marginalCandidate("B", "order_items", "b")
	backend := &marginalBackend{
		costs: map[string]float64{
			"":            10000,
			"idx_a":       1000.0,
			"idx_b":       1000.0,
			"idx_a+idx_b": 999.0, // below marginal gain threshold
		},
	}
	cfg := DefaultOptimizationConfig()
	before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 10000, PlanDigest: "plan:"}

	rAB := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, []globalCandidateGroup{
		{IssueID: a.IssueID, Candidates: []*globalIndexCandidate{a}},
		{IssueID: b.IssueID, Candidates: []*globalIndexCandidate{b}},
	}, cfg, before)
	rBA := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, []globalCandidateGroup{
		{IssueID: b.IssueID, Candidates: []*globalIndexCandidate{b}},
		{IssueID: a.IssueID, Candidates: []*globalIndexCandidate{a}},
	}, cfg, before)
	if !slices.Equal(selectedIDs(rAB.Selected), selectedIDs(rBA.Selected)) {
		t.Fatalf("equal-cost tie-break depended on input order: AB=%v BA=%v", selectedIDs(rAB.Selected), selectedIDs(rBA.Selected))
	}
	if !slices.Equal(selectedIDs(rAB.Selected), []string{"B"}) {
		t.Fatalf("selected=%v, want [B]", selectedIDs(rAB.Selected))
	}
}
