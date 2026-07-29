package internal

import (
	"math"
	"testing"
)

func TestJoinSortAndAggregateModels(t *testing.T) {
	settings := DefaultSettings()
	outer := Estimate{Path: PathSeqScan, Status: StatusEvaluable, StartupCost: 0, TotalCost: 20, Rows: 1000}
	inner := Estimate{Path: PathBTreeIndexScan, Status: StatusEvaluable, StartupCost: 0.2, TotalCost: 4.3, Rows: 1}

	nested := CostNestedLoop(settings, JoinInput{Outer: outer, Inner: inner, Selectivity: 0.01, QualOperators: 1})
	hash := CostHashJoin(settings, JoinInput{Outer: outer, Inner: Estimate{Path: PathSeqScan, Status: StatusEvaluable, TotalCost: 10, Rows: 100}, Selectivity: 0.01, QualOperators: 1})
	merge := CostMergeJoin(settings, JoinInput{Outer: outer, Inner: inner, Selectivity: 0.01, QualOperators: 1})
	for name, test := range map[string]struct {
		estimate Estimate
		rows     float64
	}{"nested": {nested, 10}, "hash": {hash, 1000}, "merge": {merge, 10}} {
		estimate := test.estimate
		if estimate.Status != StatusEvaluable || estimate.Rows != test.rows || estimate.TotalCost < estimate.StartupCost || !finiteNonNegative(estimate.TotalCost) {
			t.Errorf("%s=%#v", name, estimate)
		}
	}

	sorted := CostSort(settings, SortInput{Input: outer, Width: 32, KeyCount: 2})
	incremental := CostIncrementalSort(settings, SortInput{Input: outer, Width: 32, KeyCount: 2, PresortedGroups: 10})
	if sorted.Status != StatusEvaluable || incremental.Status != StatusEvaluable || !(incremental.TotalCost < sorted.TotalCost) {
		t.Fatalf("sort=%#v incremental=%#v", sorted, incremental)
	}

	aggregated := CostAggregate(settings, AggregateInput{Input: outer, Strategy: AggregateHash, GroupColumns: 1, Groups: 100, TransitionOperators: 1, Width: 32})
	if aggregated.Status != StatusEvaluable || aggregated.Rows != 100 || aggregated.TotalCost < outer.TotalCost || math.IsNaN(aggregated.TotalCost) {
		t.Fatalf("aggregate=%#v", aggregated)
	}
}

func TestSortMatchesPostgreSQLComparisonAndBoundedHeapShape(t *testing.T) {
	settings := DefaultSettings()
	input := Estimate{Path: PathSeqScan, Status: StatusEvaluable, TotalCost: 100, Rows: 10000, Confidence: "HIGH"}

	full := CostSort(settings, SortInput{Input: input, Width: 32, KeyCount: 1})
	fullComparison := 2 * input.Rows * math.Log2(input.Rows) * settings.CPUOperatorCost
	wantFull := input.TotalCost + fullComparison + input.Rows*settings.CPUOperatorCost
	if full.Status != StatusEvaluable || math.Abs(full.TotalCost-wantFull) > 1e-9 {
		t.Fatalf("full sort=%#v want total=%g", full, wantFull)
	}
	multipleKeys := CostSort(settings, SortInput{Input: input, Width: 32, KeyCount: 3})
	if multipleKeys.Status != StatusEvaluable || multipleKeys.TotalCost != full.TotalCost {
		t.Fatalf("PostgreSQL cost_sort comparison cost must not be multiplied by sort-key count: one=%#v multiple=%#v", full, multipleKeys)
	}

	bounded := CostSort(settings, SortInput{Input: input, Width: 32, KeyCount: 1, LimitRows: 10})
	boundedComparison := 2 * input.Rows * math.Log2(20) * settings.CPUOperatorCost
	wantBounded := input.TotalCost + boundedComparison + input.Rows*settings.CPUOperatorCost
	if bounded.Status != StatusEvaluable || math.Abs(bounded.TotalCost-wantBounded) > 1e-9 || bounded.TotalCost >= full.TotalCost {
		t.Fatalf("bounded sort=%#v want total=%g full=%#v", bounded, wantBounded, full)
	}

	boundary := CostSort(settings, SortInput{Input: input, Width: 32, KeyCount: 1, LimitRows: input.Rows / 2})
	if boundary.Status != StatusEvaluable || boundary.TotalCost != full.TotalCost {
		t.Fatalf("half-input bound should use the full-sort shape: boundary=%#v full=%#v", boundary, full)
	}

	invalid := CostSort(settings, SortInput{Input: input, Width: 32, KeyCount: 1, LimitRows: -1})
	if invalid.Status != StatusNotEvaluableStats || invalid.Reason == "" {
		t.Fatalf("negative sort bound=%#v", invalid)
	}
}

func TestMergeAppendChargesPostgreSQLHeapMaintenance(t *testing.T) {
	settings := DefaultSettings()
	input := Estimate{Path: PathBTreeIndexOnlyScan, Status: StatusEvaluable, StartupCost: 0.4, TotalCost: 100, Rows: 872512, Confidence: "HIGH"}
	got := CostMergeAppend(settings, MergeAppendInput{Input: input, Streams: 2})
	logStreams := math.Log2(2)
	startupOverhead := 2 * settings.CPUOperatorCost * 2 * logStreams
	runOverhead := input.Rows * (2*settings.CPUOperatorCost*logStreams + 0.5*settings.CPUTupleCost)
	want := input.TotalCost + startupOverhead + runOverhead
	if got.Status != StatusEvaluable || got.Path != PathMergeAppend || math.Abs(got.TotalCost-want) > 1e-9 ||
		math.Abs(got.StartupCost-(input.StartupCost+startupOverhead)) > 1e-9 || got.Rows != input.Rows {
		t.Fatalf("merge append=%#v want total=%g startup=%g", got, want, input.StartupCost+startupOverhead)
	}
	if invalid := CostMergeAppend(settings, MergeAppendInput{Input: input}); invalid.Status != StatusNotEvaluableStats {
		t.Fatalf("zero-stream Merge Append was accepted: %#v", invalid)
	}
}

func TestOperatorsPropagateNotEvaluable(t *testing.T) {
	bad := NotEvaluable(PathSeqScan, StatusNotEvaluableStats, "no rows")
	if got := CostSort(DefaultSettings(), SortInput{Input: bad, Width: 8, KeyCount: 1}); got.Status != StatusNotEvaluableStats {
		t.Fatalf("sort did not propagate status: %#v", got)
	}
	if got := CostHashJoin(DefaultSettings(), JoinInput{Outer: bad, Inner: Estimate{Status: StatusEvaluable, Rows: 1}, Selectivity: 1}); got.Status != StatusNotEvaluableStats {
		t.Fatalf("join did not propagate status: %#v", got)
	}
}

func TestJoinKindsPreserveLogicalRowBounds(t *testing.T) {
	settings := DefaultSettings()
	outer := Estimate{Path: PathSeqScan, Status: StatusEvaluable, TotalCost: 20, Rows: 100}
	inner := Estimate{Path: PathSeqScan, Status: StatusEvaluable, TotalCost: 30, Rows: 250}
	tests := []struct {
		name string
		kind JoinKind
		want float64
	}{
		{name: "inner", kind: JoinInner, want: 25},
		{name: "left", kind: JoinLeft, want: 100},
		{name: "right", kind: JoinRight, want: 250},
		{name: "full", kind: JoinFull, want: 250},
		{name: "semi bounded by outer", kind: JoinSemi, want: 25},
		{name: "anti bounded by outer", kind: JoinAnti, want: 25},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := CostHashJoin(settings, JoinInput{Outer: outer, Inner: inner, Selectivity: 0.001, QualOperators: 1, Kind: test.kind})
			if got.Status != StatusEvaluable || got.Rows != test.want {
				t.Fatalf("join=%#v want rows=%g", got, test.want)
			}
		})
	}

	explicit := CostNestedLoop(settings, JoinInput{
		Outer: outer, Inner: inner, Selectivity: 0.5, QualOperators: 1, Kind: JoinLeft, OutputRows: 137,
	})
	if explicit.Status != StatusEvaluable || explicit.Rows != 137 {
		t.Fatalf("native-aligned logical output rows were not retained: %#v", explicit)
	}
}

func TestJoinRejectsInvalidKindAndOutputRows(t *testing.T) {
	base := JoinInput{
		Outer:       Estimate{Status: StatusEvaluable, TotalCost: 1, Rows: 10},
		Inner:       Estimate{Status: StatusEvaluable, TotalCost: 1, Rows: 10},
		Selectivity: 0.1,
	}
	badKind := base
	badKind.Kind = "CROSS_SIDEWAYS"
	if got := CostNestedLoop(DefaultSettings(), badKind); got.Status != StatusNotEvaluableOperator {
		t.Fatalf("invalid join kind=%#v", got)
	}
	badRows := base
	badRows.OutputRows = math.Inf(1)
	if got := CostNestedLoop(DefaultSettings(), badRows); got.Status != StatusNotEvaluableStats {
		t.Fatalf("invalid output rows=%#v", got)
	}
}

func TestNestedLoopUsesMaterializedRescanAndOutputTupleCosts(t *testing.T) {
	settings := DefaultSettings()
	outer := Estimate{Path: PathSeqScan, Status: StatusEvaluable, TotalCost: 20, Rows: 100}
	inner := Estimate{Path: PathMaterialize, Status: StatusEvaluable, StartupCost: 0, TotalCost: 30, Rows: 250}
	input := JoinInput{
		Outer: outer, Inner: inner, Selectivity: 0.2, QualOperators: 1, OutputRows: 5000,
	}

	got := CostNestedLoop(settings, input)
	rescanRunCost := inner.Rows * settings.CPUOperatorCost
	want := outer.TotalCost + inner.TotalCost + (outer.Rows-1)*rescanRunCost
	want += outer.Rows * inner.Rows * settings.CPUOperatorCost
	want += outer.Rows * inner.Rows * settings.CPUTupleCost
	if got.Status != StatusEvaluable || math.Abs(got.TotalCost-want) > 1e-9 {
		t.Fatalf("materialized nested loop=%#v want total=%g", got, want)
	}

	nonMaterialized := inner
	nonMaterialized.Path = PathSeqScan
	normal := CostNestedLoop(settings, JoinInput{Outer: outer, Inner: nonMaterialized, Selectivity: 0.2, QualOperators: 1, OutputRows: 5000})
	if normal.Status != StatusEvaluable || normal.TotalCost <= got.TotalCost {
		t.Fatalf("non-materialized rescan should retain the full inner run cost: normal=%#v materialized=%#v", normal, got)
	}
}
