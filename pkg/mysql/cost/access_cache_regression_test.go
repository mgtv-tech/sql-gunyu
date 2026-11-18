package cost

import (
	"context"
	"math"
	"sync"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	"github.com/stretchr/testify/require"
)

func TestPlanCacheSeparatesIdenticalSQLInDifferentQueryBlocks(t *testing.T) {
	const branchSQL = "SELECT u.id FROM users AS u"
	query := buildDerivedTestLogicalQuery(t, branchSQL+" UNION ALL "+branchSQL)
	left, right := query.SetOp.Branches[0], query.SetOp.Branches[1]
	require.Positive(t, left.Table.QueryBlockID)
	require.Positive(t, right.Table.QueryBlockID)
	require.NotEqual(t, left.Table.QueryBlockID, right.Table.QueryBlockID)
	// Give both branches the same nonempty text so each takes the cached path.
	left.Statement.SetText(branchSQL)
	right.Statement.SetText(branchSQL)

	info := createTestTableInfo("users", 10000)
	infos := keyedTableInfos(map[string]*db.TableInfo{"users": info})
	backend := NewInternalWhatIfBackend(nil, infos)
	design := NewPhysicalDesign(infos)
	options := DefaultGlobalOptimizeOptions()
	for _, branch := range []*LogicalQuery{left, right, left, right} {
		plan, err := backend.Optimize(context.Background(), branch, design, options)
		require.NoError(t, err)
		require.True(t, plan.Valid)
		require.Equal(t, branch.Table.QueryBlockID, plan.Root.Details["query_block_id"])
	}
	require.Equal(t, int64(2), backend.CacheStats().PlanHits)
}

func TestCacheSeparatesAccessInputsAndCopiesPlans(t *testing.T) {
	info := createTestTableInfo("users", 10000)
	infos := keyedTableInfos(map[string]*db.TableInfo{"users": info})
	backend := NewInternalWhatIfBackend(nil, infos)
	design := NewPhysicalDesign(infos)
	makeTable := func(predicate string) *LogicalTable {
		node := buildAccessPathTestTable(t, "SELECT age FROM users WHERE "+predicate)
		// JOIN leaves carry pushed DNF without their own WhereExpr or statement.
		node.WhereExpr, node.StmtNode = nil, nil
		return &LogicalTable{ID: 0, Alias: "u", RealName: "users", Node: node}
	}
	first, second := makeTable("age = 25"), makeTable("age = 30")
	key := backend.joinAccessPathCacheKey(first, design, nil)
	require.NotEqual(t, key, backend.joinAccessPathCacheKey(second, design, nil))
	second.Node = makeTable("age = 25").Node
	require.Equal(t, key, backend.joinAccessPathCacheKey(second, design, nil))
	second.Node.AllColumns.Add("name")
	require.NotEqual(t, key, backend.joinAccessPathCacheKey(second, design, nil))
	second.Node = makeTable("age = 25").Node
	second.Node.WhereDNF.Overflow = true
	require.NotEqual(t, key, backend.joinAccessPathCacheKey(second, design, nil))
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				entry, err := backend.estimateJoinBaseTable(context.Background(), first, design, nil, DefaultGlobalOptimizeOptions())
				if err != nil || entry == nil || entry.plan == nil {
					t.Errorf("access evaluation failed: %v", err)
					return
				}
				if entry.plan.TotalCost <= 0 || math.IsNaN(entry.plan.TotalCost) {
					t.Error("invalid cached access cost")
				}
				entry.plan.TotalCost = -1
				entry.plan.Details["mutated"] = true
			}
		}()
	}
	wg.Wait()
	entry, err := backend.estimateJoinBaseTable(context.Background(), first, design, nil, DefaultGlobalOptimizeOptions())
	require.NoError(t, err)
	require.Greater(t, entry.plan.TotalCost, 0.0)
	require.NotContains(t, entry.plan.Details, "mutated")
	require.Equal(t, key, backend.joinAccessPathCacheKey(first, design, nil))
	unknown := makeTable("CAST(age AS CHAR) = '25'")
	require.Empty(t, backend.joinAccessPathCacheKey(unknown, design, nil), "unsupported fingerprint syntax must bypass caching")
	deep := parser.ExprNode(parser.NewValueExpr(1))
	for i := 0; i < 300; i++ {
		deep = &parser.ParenthesesExpr{Expr: deep}
	}
	unknown.Node.WhereExpr = deep
	require.Empty(t, backend.joinAccessPathCacheKey(unknown, design, nil), "fingerprint traversal must remain bounded")
}
