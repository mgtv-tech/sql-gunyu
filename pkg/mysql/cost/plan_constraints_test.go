package cost

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func TestPlanConstraintsResolveForceAndIgnoreByScope(t *testing.T) {
	table := buildAccessPathTestTable(t,
		"SELECT id FROM users FORCE INDEX (idx_age) IGNORE INDEX FOR ORDER BY (idx_city) WHERE age = 25 ORDER BY city")
	constraints := BuildPlanConstraints(table)
	require.Len(t, constraints.IndexHints, 2)

	idxAge := db.NewVirtualIndex("users", "idx_age", []string{"age"}, &db.IndexStats{Name: "idx_age"})
	idxCity := db.NewVirtualIndex("users", "idx_city", []string{"city"}, &db.IndexStats{Name: "idx_city"})
	indexes := []*db.VirtualIndex{idxAge, idxCity}

	join, err := constraints.ResolveIndexes(table, IndexScopeJoin, indexes)
	require.NoError(t, err)
	require.True(t, join.Force)
	require.Len(t, join.Indexes, 1)
	require.Equal(t, "idx_age", join.Indexes[0].Name)

	order, err := constraints.ResolveIndexes(table, IndexScopeOrderBy, indexes)
	require.NoError(t, err)
	require.True(t, order.Force, "unscoped FORCE applies to ORDER BY as well")
	require.Len(t, order.Indexes, 1)
	require.Equal(t, "idx_age", order.Indexes[0].Name)

	withoutForce := constraints.WithoutHints(constraints.IndexHints[0].ID)
	join, err = withoutForce.ResolveIndexes(table, IndexScopeJoin, indexes)
	require.NoError(t, err)
	require.False(t, join.Force)
	require.Len(t, join.Indexes, 2)

	order, err = withoutForce.ResolveIndexes(table, IndexScopeOrderBy, indexes)
	require.NoError(t, err)
	require.Len(t, order.Indexes, 1)
	require.Equal(t, "idx_age", order.Indexes[0].Name)
}

func TestPlanConstraintsUseEmptyDisablesIndexes(t *testing.T) {
	table := buildAccessPathTestTable(t, "SELECT id FROM users USE INDEX () WHERE age = 25")
	constraints := BuildPlanConstraints(table)
	require.Len(t, constraints.IndexHints, 1)

	idxAge := db.NewVirtualIndex("users", "idx_age", []string{"age"}, &db.IndexStats{Name: "idx_age"})
	resolved, err := constraints.ResolveIndexes(table, IndexScopeJoin, []*db.VirtualIndex{idxAge})
	require.NoError(t, err)
	require.Empty(t, resolved.Indexes)
	require.False(t, resolved.Force)
}

func TestPlanConstraintsRejectAmbiguousIndexPrefix(t *testing.T) {
	table := buildAccessPathTestTable(t, "SELECT id FROM users FORCE INDEX (idx_a) WHERE age = 25")
	constraints := BuildPlanConstraints(table)
	indexes := []*db.VirtualIndex{
		db.NewVirtualIndex("users", "idx_age", []string{"age"}, &db.IndexStats{Name: "idx_age"}),
		db.NewVirtualIndex("users", "idx_active", []string{"age"}, &db.IndexStats{Name: "idx_active"}),
	}
	_, err := constraints.ResolveIndexes(table, IndexScopeJoin, indexes)
	require.ErrorContains(t, err, "ambiguous")
}

func TestInternalOptimizerPreservesIndexNameIdentityForHints(t *testing.T) {
	table := buildAccessPathTestTable(t,
		"SELECT id FROM users FORCE INDEX (idx_age_copy) WHERE age = 25")
	info := createTestTableInfo("users", 10000)
	info.PageConfig = &db.PageConfig{PageSize: 16 * 1024, RowsPerPage: 100, EstimatedPages: 100}
	info.Meta.DataLength = 1_000_000

	idxAge := db.NewVirtualIndex("users", "idx_age", []string{"age"}, &db.IndexStats{
		Name: "idx_age", Cardinality: 100, PrefixCardinalities: []int64{100}, TreeHeight: 2, LeafPages: 20,
	})
	idxAgeCopy := db.NewVirtualIndex("users", "idx_age_copy", []string{"age"}, &db.IndexStats{
		Name: "idx_age_copy", Cardinality: 100, PrefixCardinalities: []int64{100}, TreeHeight: 2, LeafPages: 20,
	})
	design := &PhysicalDesign{Tables: map[relation.Key]*TablePhysicalDesign{
		tableKey("users"): {
			ExistingIndexes: []*db.VirtualIndex{idxAge, idxAgeCopy},
			RemovedIndexes:  map[string]bool{},
		},
	}}
	require.Len(t, design.AvailableIndexes(tableKey("users")), 2,
		"same-column indexes with different names remain distinct hint targets")

	logical, err := BuildLogicalQuery(table.StmtNode, table)
	require.NoError(t, err)
	options := DefaultGlobalOptimizeOptions()
	options.PlanConstraints = BuildPlanConstraints(table)
	plan, err := NewInternalWhatIfBackend(nil, keyedTableInfos(map[string]*db.TableInfo{"users": info})).Optimize(
		context.Background(), logical, design, options)
	require.NoError(t, err)
	require.True(t, plan.Valid, "unsupported=%v", plan.Unsupported)
	require.Len(t, plan.UsedIndexes, 1)
	require.Equal(t, "idx_age_copy", plan.UsedIndexes[0].Name)
}

func TestInternalOptimizerHonorsForceIndexForOrderBy(t *testing.T) {
	table := buildAccessPathTestTable(t,
		"SELECT id FROM users FORCE INDEX FOR ORDER BY (idx_age) ORDER BY age")
	info := createTestTableInfo("users", 10000)
	info.PageConfig = &db.PageConfig{PageSize: 16 * 1024, RowsPerPage: 100, EstimatedPages: 100}
	info.Meta.DataLength = 1_000_000

	idxCity := db.NewVirtualIndex("users", "idx_city", []string{"city"}, &db.IndexStats{
		Name: "idx_city", Cardinality: 100, PrefixCardinalities: []int64{100}, TreeHeight: 2, LeafPages: 20,
	})
	idxAge := db.NewVirtualIndex("users", "idx_age", []string{"age"}, &db.IndexStats{
		Name: "idx_age", Cardinality: 100, PrefixCardinalities: []int64{100}, TreeHeight: 2, LeafPages: 20,
	})
	design := &PhysicalDesign{Tables: map[relation.Key]*TablePhysicalDesign{
		tableKey("users"): {AddedIndexes: []*db.VirtualIndex{idxCity, idxAge}, RemovedIndexes: map[string]bool{}},
	}}
	logical, err := BuildLogicalQuery(table.StmtNode, table)
	require.NoError(t, err)
	options := DefaultGlobalOptimizeOptions()
	options.PlanConstraints = BuildPlanConstraints(table)
	plan, err := NewInternalWhatIfBackend(nil, keyedTableInfos(map[string]*db.TableInfo{"users": info})).Optimize(
		context.Background(), logical, design, options)
	require.NoError(t, err)
	require.NotNil(t, plan)
	require.True(t, plan.Valid, "unsupported=%v warnings=%v", plan.Unsupported, plan.Warnings)
	require.Len(t, plan.UsedIndexes, 1)
	require.Equal(t, "idx_age", plan.UsedIndexes[0].Name)
}

func TestInternalOptimizerCacheSeparatesConstraintScenarios(t *testing.T) {
	table := buildAccessPathTestTable(t,
		"SELECT id FROM users FORCE INDEX (idx_city) WHERE age = 25")
	info := createTestTableInfo("users", 10000)
	info.PageConfig = &db.PageConfig{PageSize: 16 * 1024, RowsPerPage: 100, EstimatedPages: 100}
	info.Meta.DataLength = 1_000_000

	idxCity := db.NewVirtualIndex("users", "idx_city", []string{"city"}, &db.IndexStats{
		Name: "idx_city", Cardinality: 100, PrefixCardinalities: []int64{100}, TreeHeight: 2, LeafPages: 20,
	})
	idxAge := db.NewVirtualIndex("users", "idx_age", []string{"age"}, &db.IndexStats{
		Name: "idx_age", Cardinality: 100, PrefixCardinalities: []int64{100}, TreeHeight: 2, LeafPages: 20,
	})
	design := &PhysicalDesign{Tables: map[relation.Key]*TablePhysicalDesign{
		tableKey("users"): {AddedIndexes: []*db.VirtualIndex{idxCity, idxAge}, RemovedIndexes: map[string]bool{}},
	}}
	logical, err := BuildLogicalQuery(table.StmtNode, table)
	require.NoError(t, err)
	backend := NewInternalWhatIfBackend(nil, keyedTableInfos(map[string]*db.TableInfo{"users": info}))

	constraints := BuildPlanConstraints(table)
	require.Len(t, constraints.IndexHints, 1)
	withForce := DefaultGlobalOptimizeOptions()
	withForce.PlanConstraints = constraints
	forcedPlan, err := backend.Optimize(context.Background(), logical, design, withForce)
	require.NoError(t, err)
	require.True(t, forcedPlan.Valid, "unsupported=%v", forcedPlan.Unsupported)
	require.Len(t, forcedPlan.UsedIndexes, 1)
	require.Equal(t, "idx_city", forcedPlan.UsedIndexes[0].Name)
	require.Equal(t, int64(1), backend.CacheStats().PlanMisses)

	withoutForce := DefaultGlobalOptimizeOptions()
	withoutForce.PlanConstraints = constraints.WithoutHints(constraints.IndexHints[0].ID)
	freePlan, err := backend.Optimize(context.Background(), logical, design, withoutForce)
	require.NoError(t, err)
	require.True(t, freePlan.Valid, "unsupported=%v", freePlan.Unsupported)
	require.Len(t, freePlan.UsedIndexes, 1)
	require.Equal(t, "idx_age", freePlan.UsedIndexes[0].Name)
	require.Equal(t, int64(2), backend.CacheStats().PlanMisses,
		"constraint fingerprint must participate in the plan-cache key")

	_, err = backend.Optimize(context.Background(), logical, design, withoutForce)
	require.NoError(t, err)
	require.Equal(t, int64(1), backend.CacheStats().PlanHits)
}
