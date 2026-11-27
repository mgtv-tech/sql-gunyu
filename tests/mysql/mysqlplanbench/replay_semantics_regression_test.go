package main

import (
	"context"
	"math"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/stretchr/testify/require"
)

func TestRecordedBaselineScansRetainPredicateDependencies(t *testing.T) {
	for _, tc := range []struct {
		id      string
		aliases []string
	}{
		{"GC-J1-02", []string{"o"}},
		{"GC-J2-01", []string{"l", "o"}},
		{"GC-J3-01", []string{"u", "o"}},
		{"GCX-JS-02", []string{"l"}},
		{"GCX-JS-03", []string{"l"}},
		{"GCX-RJ-01", []string{"u", "o"}},
		{"GCX-SELF-01", []string{"recent", "previous"}},
		{"GCX-RCTE-01", []string{"e"}},
		{"GCX-UNION-01", []string{"o", "l"}},
	} {
		t.Run(tc.id, func(t *testing.T) {
			fixture, err := loadReplayFixture("../workloads/fixtures/mysql-8.0.45/" + tc.id + ".json")
			require.NoError(t, err)
			before, after, err := optimizeReplayPlans(context.Background(), fixture)
			require.NoError(t, err)
			require.Equal(t, before.OutputRows, after.OutputRows)
			seen := make(map[string]bool)
			visitReplayPlan(before.Root, func(node *cost.PlanNode) {
				if node.Operator != cost.PlanTableScan {
					return
				}
				alias, _ := node.Details["alias"].(string)
				name, _ := node.Details["table"].(string)
				stats := fixture.Tables[name].Stats
				require.NotNil(t, stats)
				// These recorded tables fit in the declared buffer pool. Charge
				// full relation pages, not a narrow key-only index projection.
				want := float64(stats.TotalPages)*0.25 + float64(stats.TotalRows)*0.1
				require.InDelta(t, want, node.TotalCost, 1e-8)
				require.Empty(t, node.UsedIndexes)
				seen[alias] = true
			})
			for _, alias := range tc.aliases {
				require.True(t, seen[alias], "missing full-row scan for occurrence %s", alias)
			}
		})
	}
}

func TestRecordedSelfJoinUsesProvenOrder(t *testing.T) {
	fixture, err := loadReplayFixture("../workloads/fixtures/mysql-8.0.45/GCX-SELF-01.json")
	require.NoError(t, err)
	before, after, err := optimizeReplayPlans(context.Background(), fixture)
	require.NoError(t, err)
	require.Equal(t, before.OutputRows, after.OutputRows)
	require.Equal(t, int64(1), after.OutputRows)
	// The siblings receive different predicates. The display-cost model
	// assigns one equality to previous and equality plus a range to recent.
	baseScanRows := make(map[string]int64)
	visitReplayPlan(before.Root, func(node *cost.PlanNode) {
		if node.Operator == cost.PlanTableScan {
			baseScanRows[node.Details["alias"].(string)] = node.CostRows
		}
	})
	require.Equal(t, map[string]int64{"previous": 19_924, "recent": 6_640}, baseScanRows)
	require.Equal(t, cost.PlanLimit, after.Root.Operator)
	join := after.Root.Children[0]
	require.Equal(t, cost.PlanOperator(cost.PlanNestedLoopJoin), join.Operator)
	driver := join.Children[0]
	require.Equal(t, "recent", driver.Details["alias"])
	require.Equal(t, "BACKWARD", driver.Details["scan_direction"])
	require.InDelta(t, 1.2, driver.TotalCost, 1e-12)
	require.Len(t, driver.UsedIndexes, 1)
	require.Equal(t, "idx_gc_x_self_01_status_created_user", driver.UsedIndexes[0].Name)
	lookup := join.Children[1]
	require.Equal(t, cost.PlanOperator(cost.PlanParameterizedLookup), lookup.Operator)
	require.Equal(t, "previous", lookup.Details["alias"])
	require.Equal(t, []string{"status"}, lookup.Details["constant_keys"])
	// previous.created_at < recent.created_at is a join residual, not a
	// constant range on the third key part. The probe reads four rows.
	require.Equal(t, 2, lookup.Details["matched_prefix"])
	require.Equal(t, int64(4), lookup.RowsExamined)
	require.Len(t, lookup.UsedIndexes, 1)
	require.Equal(t, "idx_gc_x_self_01_user_status_created", lookup.UsedIndexes[0].Name)
	require.InDelta(t, 1.4, lookup.TotalCost, 1e-12)
	require.InDelta(t, driver.TotalCost+lookup.TotalCost, after.TotalCost, 1e-12)
	visitReplayPlan(after.Root, func(node *cost.PlanNode) {
		require.NotEqual(t, cost.PlanSort, node.Operator)
	})
}

func TestRecordedUpdateSeparatesReadAndWriteCost(t *testing.T) {
	fixture, err := loadReplayFixture("../workloads/fixtures/mysql-8.0.45/GCX-DML-01.json")
	require.NoError(t, err)
	before, after, err := optimizeReplayPlans(context.Background(), fixture)
	require.NoError(t, err)
	require.Equal(t, before.OutputRows, after.OutputRows)
	// The display-cost range formula charges one resident row lookup and
	// row evaluation separately from the existing write-maintenance estimate.
	require.InDelta(t, 0.7, after.Root.Details["read_cost"], 1e-12)
	require.InDelta(t, 1.25, after.Root.Details["write_cost"], 1e-12)
	require.InDelta(t, 1.95, after.TotalCost, 1e-12)
	require.Equal(t, int64(1), after.OutputRows)
}

func TestRecordedPartitionRowsUseGapMassAndExplicitFallback(t *testing.T) {
	fixture, err := loadReplayFixture("../workloads/fixtures/mysql-8.0.45/GCX-PART-01.json")
	require.NoError(t, err)
	stats := fixture.Tables["gc_events"].Stats
	// ERROR is absent from the sampled histogram. The existing model falls
	// back to NDV=5 with its low-NDV factor; this is not a measured row count.
	for _, bucket := range stats.Histograms["event_type"].Buckets {
		require.NotEqual(t, "ERROR", bucket.LowerBound)
	}
	require.InDelta(t, 0.71, stats.Histograms["created_at"].Buckets[70].Frequency, 1e-12)
	const fallbackEquality = 2.0 / 5.0
	const lowerBoundSelectivity = (1.0 - 0.71) + 1.0/198720.0
	want := int64(float64(stats.TotalRows) * fallbackEquality * lowerBoundSelectivity)
	require.Equal(t, int64(23043), want)
	before, after, err := optimizeReplayPlans(context.Background(), fixture)
	require.NoError(t, err)
	require.Equal(t, want, before.OutputRows)
	require.Equal(t, want, after.OutputRows)
	require.False(t, math.IsNaN(before.TotalCost) || math.IsNaN(after.TotalCost))
}

func visitReplayPlan(node *cost.PlanNode, visit func(*cost.PlanNode)) {
	if node == nil {
		return
	}
	visit(node)
	for _, child := range node.Children {
		visitReplayPlan(child, visit)
	}
}
