package main

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/stretchr/testify/require"
)

func TestRecordedLooseScanRetainsOuterLookupWithoutDoubleCounting(t *testing.T) {
	for _, tc := range []struct {
		id    string
		index string
	}{
		{"GC-Q2-01", "idx_gc_q2_01_user_id_status"},
		{"GCX-ANTI-01", "idx_gc_x_anti_01_user_status_amount"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			fixture, err := loadReplayFixture("../workloads/fixtures/mysql-8.0.45/" + tc.id + ".json")
			require.NoError(t, err)
			before, after, err := optimizeReplayPlans(context.Background(), fixture)
			require.NoError(t, err)
			require.Equal(t, fixture.Expected.BeforePlanDigest, before.PlanDigest)
			require.InDelta(t, fixture.Expected.InternalBeforeCost, before.TotalCost, 1e-8)
			require.InDelta(t, fixture.Expected.InternalAfterCost, after.TotalCost, 1e-8)
			require.Equal(t, fixture.Expected.BeforeOutputRows, before.OutputRows)
			require.Equal(t, fixture.Expected.AfterOutputRows, after.OutputRows)
			seen := 0
			visitReplayPlan(after.Root, func(node *cost.PlanNode) {
				if node.Operator != cost.PlanLooseScan {
					return
				}
				seen++
				require.Len(t, node.Children, 2)
				scan, lookup := node.Children[0], node.Children[1]
				require.Equal(t, cost.PlanIndexScan, scan.Operator)
				require.Equal(t, "gc_orders", scan.Details["table"])
				require.Equal(t, "o", scan.Details["alias"])
				require.Len(t, scan.UsedIndexes, 1)
				require.Equal(t, tc.index, scan.UsedIndexes[0].Name)
				require.Equal(t, cost.PlanOperator(cost.PlanParameterizedLookup), lookup.Operator)
				require.Equal(t, "gc_users", lookup.Details["table"])
				require.Equal(t, "u", lookup.Details["alias"])
				require.Equal(t, string(cost.AccessMethodIndexEqRef), lookup.Details["access_method"])
				require.Equal(t, []string{"o.user_id"}, lookup.Properties.ParameterizedBy)
				require.Len(t, lookup.UsedIndexes, 1)
				require.Equal(t, "PRIMARY", lookup.UsedIndexes[0].Name)
				require.Equal(t, "gc_users", lookup.UsedIndexes[0].Relation.Table)
				require.Equal(t, int64(1), lookup.OutputRows)
				require.Equal(t, int64(1), lookup.CostRows)
				require.Equal(t, int64(1), lookup.RowsExamined)
				// The lookup child represents one probe, already charged by its parent.
				require.InDelta(t, lookup.StartupCost+lookup.RunCost, lookup.TotalCost, 1e-8)
				require.InDelta(t, scan.TotalCost+float64(scan.OutputRows)*lookup.TotalCost, node.TotalCost, 1e-8)
				require.Equal(t, scan.RowsExamined+scan.OutputRows, node.RowsExamined)
			})
			require.Equal(t, 1, seen)
		})
	}
}
