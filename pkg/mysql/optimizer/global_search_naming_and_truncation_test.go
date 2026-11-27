package optimizer

import (
	"context"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

type truncatingMarginalBackend struct {
	costs     map[string]float64
	truncated map[string]bool
	calls     int
}

func (b *truncatingMarginalBackend) Optimize(_ context.Context, _ *cost.LogicalQuery, d *cost.PhysicalDesign, _ cost.OptimizeOptions) (*cost.QueryPlanEstimate, error) {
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
		Valid:           true,
		TotalCost:       total,
		PlanDigest:      "plan:" + key,
		UsedIndexes:     used,
		SearchTruncated: b.truncated[key],
	}, nil
}

func (b *truncatingMarginalBackend) Name() string { return "truncating-marginal-fixture" }

// Single-plan internal SearchTruncated must not abort outer global design search.
func TestGlobalSearchDoesNotAbortOnSinglePlanSearchTruncated(t *testing.T) {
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
			c := marginalCandidate("C", "customers", "c")
			backend := &truncatingMarginalBackend{
				costs: map[string]float64{
					"":            10000,
					"idx_a":       9000,
					"idx_b":       5000,
					"idx_c":       4000,
					"idx_b+idx_c": 1000,
				},
				truncated: map[string]bool{
					"idx_a": true, // First evaluated candidate hits internal plan depth cap.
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

			if !slices.Equal(selectedIDs(r.Selected), []string{"B", "C"}) || r.BestPlan.TotalCost != 1000 {
				t.Fatalf("single-plan SearchTruncated aborted combination search: selected=%v cost=%.2f calls=%d",
					selectedIDs(r.Selected), r.BestPlan.TotalCost, backend.calls)
			}
			for _, w := range r.Warnings {
				if strings.Contains(w, "candidate search incomplete") {
					t.Fatalf("must not emit global budget exhaustion warning when only a single plan hit internal budget: %v", r.Warnings)
				}
			}
		})
	}
}

// Single-plan depth truncation must set PlanSearchTruncated without setting
// global SearchSummary.Truncated or stamping SEARCH_INCOMPLETE on completed searches.
func TestPlanSearchTruncatedDoesNotMarkGlobalSearchIncomplete(t *testing.T) {
	a := marginalCandidate("A", "orders", "a")
	b := marginalCandidate("B", "order_items", "b")
	backend := &truncatingMarginalBackend{
		costs: map[string]float64{
			"":            10000,
			"idx_a":       9000,
			"idx_b":       5000,
			"idx_a+idx_b": 4000,
		},
		truncated: map[string]bool{
			"idx_a": true,
		},
	}
	cfg := DefaultOptimizationConfig()
	cfg.MaxGlobalCandidates = 8
	groups := []globalCandidateGroup{
		{IssueID: a.IssueID, Candidates: []*globalIndexCandidate{a}},
		{IssueID: b.IssueID, Candidates: []*globalIndexCandidate{b}},
	}
	before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 10000, PlanDigest: "plan:"}
	res := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, groups, cfg, before)

	if res.SearchSummary.Truncated {
		t.Fatalf("completed global search must not set SearchSummary.Truncated when only one plan hit internal depth budget")
	}
	if !res.SearchSummary.PlanSearchTruncated {
		t.Fatalf("expected SearchSummary.PlanSearchTruncated=true when a candidate plan reported SearchTruncated")
	}

	// Counterexample: exhausting MaxGlobalDesigns sets SearchSummary.Truncated=true.
	cfgSmall := DefaultOptimizationConfig()
	cfgSmall.MaxGlobalDesigns = 1
	aborted := searchBestGlobalDesign(context.Background(), backend, nil, cost.NewPhysicalDesign(nil), nil, groups, cfgSmall, before)
	if !aborted.SearchSummary.Truncated {
		t.Fatalf("budget-aborted global search must set SearchSummary.Truncated=true")
	}
}

// Disambiguated candidate index names must stay <= 64 chars and sync back to
// Suggestion.Index.Name and CREATE INDEX DDL so combined designs never collide.
func TestDisambiguatedCandidateIndexNameStaysUnder64CharsAndSyncsDDL(t *testing.T) {
	tableName := "very_long_subscription_events_table_name"
	col1 := "customer_account_identifier"
	col2 := "billing_period_start_date"
	col3 := "billing_period_end_date"
	info := &db.TableInfo{
		Meta: &db.TableMeta{
			Schema: "app",
			Name:   tableName,
			Rows:   100000,
			Columns: []*db.TableColumnMeta{
				{Name: col1, NameL: col1, DataType: "bigint"},
				{Name: col2, NameL: col2, DataType: "datetime"},
				{Name: col3, NameL: col3, DataType: "datetime"},
			},
		},
		Stats: &db.TableStats{TotalRows: 100000},
	}
	key := relation.Key{Database: "app", Table: tableName}
	ctx := &AnalyzeContext{
		Schema:     "app",
		TableInfos: map[relation.Key]*db.TableInfo{key: info},
		DBCtx:      &db.DBContext{},
	}
	collidingName := strings.Repeat("a", 64)
	makeInput := func(id string, cols []string) evaluationInput {
		identity := relation.MustCanonicalizer(1).Identity("app", tableName)
		sqlText, err := renderCreateIndexSQL(identity, collidingName, cols)
		if err != nil {
			t.Fatal(err)
		}
		return evaluationInput{
			Origin: evaluationOrigin{Kind: evaluationOriginIssue, ID: "ISS_" + id, Rule: "table_index"},
			Suggestion: &Suggestion{
				ID:           id,
				Database:     "app",
				Table:        tableName,
				IndexColumns: cols,
				Index:        newIndexSpec(identity, collidingName, cols, nil),
				Actions:      []*SugAction{{Type: SugCreateIndex, SQL: sqlText}},
			},
		}
	}

	inputs := []evaluationInput{
		makeInput("SUG_1", []string{col1, col2}),
		makeInput("SUG_2", []string{col1, col3}),
	}
	groups, _, _ := collectGlobalIndexCandidates(ctx, inputs, nil)
	if len(groups) != 2 {
		t.Fatalf("expected 2 candidate groups, got %d", len(groups))
	}
	name1 := groups[0].Candidates[0].Index.Name
	name2 := groups[1].Candidates[0].Index.Name
	if strings.EqualFold(name1, name2) {
		t.Fatalf("colliding candidate index names were not disambiguated: %q vs %q", name1, name2)
	}
	if len(name1) > 64 || len(name2) > 64 {
		t.Fatalf("disambiguated index names exceeded MySQL 64-char limit: len(%q)=%d len(%q)=%d", name1, len(name1), name2, len(name2))
	}
	ddlName1 := inputs[0].Suggestion.Index.Name
	ddlName2 := inputs[1].Suggestion.Index.Name
	if strings.EqualFold(ddlName1, ddlName2) {
		t.Fatalf("colliding suggestion DDL names were not disambiguated: %q vs %q", ddlName1, ddlName2)
	}
	if len(ddlName1) > 64 || len(ddlName2) > 64 {
		t.Fatalf("disambiguated DDL names exceeded MySQL 64-char limit: len(%q)=%d len(%q)=%d", ddlName1, len(ddlName1), ddlName2, len(ddlName2))
	}
	if !strings.Contains(inputs[1].Suggestion.Actions[0].SQL, "`"+ddlName2+"`") {
		t.Fatalf("CREATE INDEX DDL %q does not use disambiguated index name %q", inputs[1].Suggestion.Actions[0].SQL, ddlName2)
	}
}
