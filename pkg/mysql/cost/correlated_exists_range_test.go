package cost

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestCorrelatedExistsKeepsFilteredDetailDriver(t *testing.T) {
	for _, tc := range []struct {
		name, local string
		matching    int
		columns     []string
		wantRange   bool
	}{
		{"covered filter", "d.age = 2", 50, []string{"age", "city"}, true},
		{"different frequency and predicate order", "2 = d.age", 25, []string{"age", "city"}, true},
		{"repeated local equality", "d.age = 2 AND d.age = 2", 50, []string{"age", "city"}, true},
		{"covering key with trailing column", "d.age = 2", 50, []string{"age", "city", "id"}, true},
		{"single-column non-covering filter key", "d.age = 2", 50, []string{"age"}, true},
		{"contradictory local equalities", "d.age = 2 AND d.age = 3", 50, []string{"age", "city"}, false},
		{"unrelated filter key", "d.age = 2", 50, []string{"id"}, false},
		{"disjunction", "(d.age = 2 OR d.age = 3)", 50, []string{"age", "city"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend, query, baseline, _ := looseScanFixture(t, "", tc.local, tc.matching, true)
			info := backend.TableInfos[tableKey("users")]
			pk := info.GetColumn("id")
			pk.PrimaryKey = true
			info.Columns = []*db.TableColumnInfo{{Meta: pk}}
			info.Stats.MySQLVersion = util.ParseVersion("8.0.36")
			withKey := baseline.Clone()
			index, err := info.BuildVirtualIndex("users", tc.columns, false)
			require.NoError(t, err)
			withKey.Tables[tableKey("users")].AddedIndexes = append(withKey.Tables[tableKey("users")].AddedIndexes, index)
			options := RecommendationOptimizeOptions()
			ctx := context.Background()
			parent := &PlanNode{OutputRows: 1000, CostRows: 1000, TotalCost: 300, RowsExamined: 1000}
			subquery := query.Subqueries[0]
			before, _, _, err := backend.attachOneSubqueryPlan(ctx, query, baseline, parent, subquery, options)
			require.NoError(t, err)
			after, _, _, err := backend.attachOneSubqueryPlan(ctx, query, withKey, parent, subquery, options)
			require.NoError(t, err)
			if !tc.wantRange {
				require.NotEqual(t, PlanOperator(PlanDuplicateWeedout), after.Operator)
				return
			}
			require.EqualValues(t, PlanLooseScan, before.Operator)
			require.EqualValues(t, PlanDuplicateWeedout, after.Operator)
			require.Equal(t, before.OutputRows, after.OutputRows)
			join := after.Children[0]
			require.EqualValues(t, PlanNestedLoopJoin, join.Operator)
			detail, parentLookup := join.Children[0], join.Children[1]
			require.Equal(t, index.Name, detail.UsedIndexes[0].Name)
			require.Equal(t, "parent_key", parentLookup.UsedIndexes[0].Name)
			require.Equal(t, string(AccessMethodIndexEqRef), parentLookup.Details["access_method"])
			require.EqualValues(t, tc.matching, detail.RowsExamined)
			require.EqualValues(t, 2*tc.matching, after.RowsExamined, "price one parent lookup per qualifying detail row, including duplicates")
			require.Less(t, after.TotalCost, before.TotalCost)
		})
	}
}

func TestCorrelatedExistsRangeNonCoveringAndImplicitPK(t *testing.T) {
	t.Run("non-covering single-column index is priced above covering index", func(t *testing.T) {
		backend, query, baseline, _ := looseScanFixture(t, "", "d.age = 2", 20, true)
		info := backend.TableInfos[tableKey("users")]
		pk := info.GetColumn("id")
		pk.PrimaryKey = true
		info.Columns = []*db.TableColumnInfo{{Meta: pk}}
		info.Stats.MySQLVersion = util.ParseVersion("8.0.36")

		buildWith := func(cols []string) *PlanNode {
			design := baseline.Clone()
			idx, err := info.BuildVirtualIndex("users", cols, false)
			require.NoError(t, err)
			design.Tables[tableKey("users")].AddedIndexes = append(design.Tables[tableKey("users")].AddedIndexes, idx)
			parent := &PlanNode{OutputRows: 1000, CostRows: 1000, TotalCost: 300, RowsExamined: 1000}
			plan, _, _, err := backend.attachOneSubqueryPlan(context.Background(), query, design, parent, query.Subqueries[0], RecommendationOptimizeOptions())
			require.NoError(t, err)
			require.EqualValues(t, PlanDuplicateWeedout, plan.Operator)
			require.Equal(t, "d", plan.Details["driving_table"])
			return plan
		}

		nonCovering := buildWith([]string{"age"})
		covering := buildWith([]string{"age", "city"})
		require.Greater(t, nonCovering.Children[0].Children[0].TotalCost, covering.Children[0].Children[0].TotalCost,
			"non-covering single-column detail index must charge clustered fetch cost")
		require.Greater(t, nonCovering.TotalCost, covering.TotalCost)
	})

	t.Run("single-column index covers InnoDB implicit PK correlation", func(t *testing.T) {
		backend, _, baseline, _ := looseScanFixture(t, "", "d.age = 2", 20, true)
		info := backend.TableInfos[tableKey("users")]
		pk := info.GetColumn("id")
		pk.PrimaryKey = true
		info.Columns = []*db.TableColumnInfo{{Meta: pk}}
		info.Stats.MySQLVersion = util.ParseVersion("8.0.36")

		stmt := testParseSQLToNode(t, "SELECT p.id FROM users p WHERE EXISTS (SELECT 1 FROM users d WHERE d.id = p.id AND d.age = 2)")
		root, err := explain.NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
		require.NoError(t, err)
		query, err := BuildLogicalQuery(stmt, root)
		require.NoError(t, err)

		design := baseline.Clone()
		idx, err := info.BuildVirtualIndex("users", []string{"age"}, false)
		require.NoError(t, err)
		design.Tables[tableKey("users")].AddedIndexes = append(design.Tables[tableKey("users")].AddedIndexes, idx)
		parent := &PlanNode{OutputRows: 1000, CostRows: 1000, TotalCost: 300, RowsExamined: 1000}
		plan, _, _, err := backend.attachOneSubqueryPlan(context.Background(), query, design, parent, query.Subqueries[0], RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.EqualValues(t, PlanDuplicateWeedout, plan.Operator)
		require.True(t, isCoveringIndex(query.Subqueries[0].Query.Tables[0].Node, idx, info),
			"InnoDB secondary index implicitly appends primary key column id")
	})
}
