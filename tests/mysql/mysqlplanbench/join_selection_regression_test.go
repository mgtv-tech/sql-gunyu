package main

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
)

func TestCorrelatedJoinCandidateSelectionUsesConsistentRows(t *testing.T) {
	fixture, err := loadReplayFixture("../workloads/fixtures/mysql-8.0.45/GCX-JS-01.json")
	if err != nil {
		t.Fatal(err)
	}
	before, after, err := optimizeReplayPlans(context.Background(), fixture)
	if err != nil {
		t.Fatal(err)
	}
	used := internalUsedCandidateIndexes(after.UsedIndexes, fixture.Case.CandidateIndexes)
	if !equalStrings(used, fixture.Expected.InternalUsedCandidates) {
		t.Fatalf("selected candidates = %v, want %v", used, fixture.Expected.InternalUsedCandidates)
	}
	if drift := ratioError(after.TotalCost, fixture.Expected.InternalAfterCost); drift > fixture.Expected.MaxModelCostDriftPct {
		t.Fatalf("candidate cost drift=%f%% exceeds recorded tolerance=%f%%", drift, fixture.Expected.MaxModelCostDriftPct)
	}
	if before.OutputRows != after.OutputRows || after.TotalCost >= before.TotalCost {
		t.Fatalf("inconsistent comparison: before=%+v after=%+v", before, after)
	}
	if after.OutputRows != 300 {
		t.Fatalf("histogram gaps must not collapse this LIMIT 300 query to %d rows", after.OutputRows)
	}
	backward := false
	var visit func(*cost.PlanNode)
	visit = func(node *cost.PlanNode) {
		if node == nil {
			return
		}
		if node.Operator == cost.PlanSort {
			t.Error("the ordered driver and FirstMatch must not require a filesort")
		}
		if node.Details["table"] == "gc_orders" && node.Operator == cost.PlanIndexScan {
			backward = node.Details["scan_direction"] == "BACKWARD"
			// PAID occupies 20% and 63% of the date histogram lies after the gap.
			want := int64(float64(fixture.Tables["gc_orders"].Stats.TotalRows) * .2 * .63)
			if node.OutputRows != want {
				t.Errorf("orders filter cardinality=%d, want recorded histogram mass %d", node.OutputRows, want)
			}
		}
		if node.Operator == cost.PlanNestedLoopJoin {
			outer, inner := node.Children[0], node.Children[1]
			if outer.CostRows != 42559 {
				t.Errorf("native JOIN probe estimate=%d, want range-reference calibration 42559", outer.CostRows)
			}
			if inner.OutputRows == 1 && node.CostRows > outer.CostRows {
				t.Errorf("unique lookup expands cost rows from %d to %d", outer.CostRows, node.CostRows)
			}
		}
		for _, child := range node.Children {
			visit(child)
		}
	}
	visit(after.Root)
	if !backward {
		t.Error("expected a backward scan of the orders candidate")
	}
	for left, right := 0, len(fixture.Candidates)-1; left < right; left, right = left+1, right-1 {
		fixture.Candidates[left], fixture.Candidates[right] = fixture.Candidates[right], fixture.Candidates[left]
	}
	_, reversed, err := optimizeReplayPlans(context.Background(), fixture)
	if err != nil {
		t.Fatal(err)
	}
	if after.PlanDigest != reversed.PlanDigest || after.TotalCost != reversed.TotalCost {
		t.Fatal("candidate enumeration order changed the plan")
	}
	t.Logf("baseline cost=%.4f candidate cost=%.4f rows=%d/%d digest=%s indexes=%v", before.TotalCost, after.TotalCost, before.OutputRows, after.OutputRows, after.PlanDigest, used)
}

func BenchmarkCorrelatedJoinCandidateSelection(b *testing.B) {
	fixture, err := loadReplayFixture("../workloads/fixtures/mysql-8.0.45/GCX-JS-01.json")
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := optimizeReplayPlans(context.Background(), fixture); err != nil {
			b.Fatal(err)
		}
	}
}
