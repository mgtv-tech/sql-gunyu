package cost

import (
	"context"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/stretchr/testify/require"
)

const enabledExistsStrategies = "semijoin=on,loosescan=on,firstmatch=on,duplicateweedout=on,materialization=on,block_nested_loop=on"

func TestExistsNativeStrategyEligibility(t *testing.T) {
	for _, tc := range []struct {
		name, version, settings string
		straight                bool
		loose, hash             bool
	}{
		{"legacy", "5.7.44", enabledExistsStrategies, false, false, false},
		{"before exists semijoin", "8.0.15", enabledExistsStrategies, false, false, false},
		{"exists semijoin without hash", "8.0.16", enabledExistsStrategies, false, true, false},
		{"modern", "8.0.36", enabledExistsStrategies, false, true, true},
		{"disabled general", "8.0.36", enabledExistsStrategies + ",semijoin=off", false, false, false},
		{"disabled loose", "8.0.36", enabledExistsStrategies + ",loosescan=off", false, false, true},
		{"disabled hash", "8.0.36", enabledExistsStrategies + ",block_nested_loop=off", false, true, false},
		{"outer STRAIGHT_JOIN", "8.0.36", enabledExistsStrategies, true, false, false},
		{"uncaptured", "8.0.36", "", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, _, d, _ := looseScanFixture(t, "", "d.age = 2", 50, true)
			info := b.TableInfos[tableKey("users")]
			info.Stats.MySQLVersion = util.ParseVersion(tc.version)
			info.Stats.OptimizerSwitches = db.ParseOptimizerSwitch(tc.settings)
			sql := "SELECT p.id FROM users p WHERE EXISTS (SELECT 1 FROM users d WHERE 2 = d.age AND p.id = d.city)"
			if tc.straight {
				sql = strings.Replace(sql, "SELECT", "SELECT STRAIGHT_JOIN", 1)
			}
			stmt := testParseSQLToNode(t, sql)
			root, err := explain.NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
			require.NoError(t, err)
			q, err := BuildLogicalQuery(stmt, root)
			require.NoError(t, err)
			opts := RecommendationOptimizeOptions()
			sub := q.Subqueries[0]
			input := &PlanNode{Operator: PlanTableScan, OutputRows: 1000, CostRows: 1000, TotalCost: 300, RowsExamined: 1000}
			plan, err := b.Optimize(context.Background(), q, d, opts)
			require.NoError(t, err)
			require.True(t, plan.Valid)
			if tc.name == "uncaptured" {
				require.Contains(t, plan.Warnings, existsSessionWarning)
			} else {
				require.NotContains(t, plan.Warnings, existsSessionWarning)
			}
			if !tc.loose && !tc.hash {
				require.NotEqual(t, PlanOperator(PlanLooseScan), plan.Root.Operator)
				require.NotEqual(t, "HASH_SEMI_JOIN", plan.Root.Details["strategy"])
				require.Equal(t, "DEPENDENT_EXISTS", plan.Root.Details["strategy"])
			}
			loose := b.buildCorrelatedLooseScanSubqueryPlan(q, input, sub, d, opts)
			require.Equal(t, tc.loose, loose != nil)
			hash := b.buildSemiJoinSubqueryPlan(q, input, input, sub, opts)
			require.Equal(t, tc.hash, hash != nil)
		})
	}
}

func TestExistsStrategyCacheAndIndependentSwitches(t *testing.T) {
	b, q, design, _ := looseScanFixture(t, "", "d.age = 2", 50, true)
	q.Statement.SetText("select p.id from users p where exists (select 1 from users d where d.city=p.id and d.age=2)")
	opts := RecommendationOptimizeOptions()
	_, _, opts.hasWhereExists = wholeQueryWorkScope(q)
	sub := q.Subqueries[0]
	stats := b.TableInfos[tableKey("users")].Stats
	stats.MySQLVersion = util.ParseVersion("8.0.36")
	seen := make(map[string]string)
	var census string
	for _, tc := range []struct {
		settings                    string
		materialize, weedout, first bool
	}{
		{enabledExistsStrategies, true, true, true},
		{enabledExistsStrategies + ",semijoin=off", false, false, false},
		{enabledExistsStrategies + ",materialization=off", false, true, true},
		{enabledExistsStrategies + ",firstmatch=off", true, true, false},
		{enabledExistsStrategies + ",duplicateweedout=off", true, false, true},
		{enabledExistsStrategies + ",duplicateweedout=off,firstmatch=off,materialization=off,loosescan=off", false, true, false},
		{"semijoin=on", false, false, false},
		{"", false, false, false},
	} {
		stats.OptimizerSwitches = db.ParseOptimizerSwitch(tc.settings)
		require.Equal(t, tc.materialize, b.allowsExistsStrategy(q, sub, db.SemijoinMaterialize), tc.settings)
		require.Equal(t, tc.weedout, b.allowsExistsStrategy(q, sub, db.SemijoinWeedout), tc.settings)
		require.Equal(t, tc.first, b.allowsExistsStrategy(q, sub, db.SemijoinFirstMatch), tc.settings)
		key := b.optimizationCacheKey(q, design, opts)
		require.NotEmpty(t, key)
		require.NotContains(t, seen, key, tc.settings)
		seen[key] = tc.settings
		identity := OrderedProbeStatisticsIdentity(b.TableInfos)
		if census == "" {
			census = identity
		}
		require.Equal(t, census, identity)
	}
}

func TestExistsStrategiesRespectQueryBlockBoundaries(t *testing.T) {
	b, _, d, _ := looseScanFixture(t, "", "d.age=2", 50, true)
	for _, tc := range []struct {
		name, outerWhere, child string
		allow                   bool
	}{
		{"conjunct order", "p.id>0 AND %s", "SELECT 1 FROM users d WHERE d.city=p.id AND d.age=2", true},
		{"within disjunction", "p.id>0 OR %s", "SELECT 1 FROM users d WHERE d.city=p.id AND d.age=2", false},
		{"child forbids reordering", "%s", "SELECT STRAIGHT_JOIN 1 FROM users d WHERE d.city=p.id AND d.age=2", false},
		{"aggregate preserves empty input", "%s", "SELECT COUNT(*) FROM users d WHERE d.city=p.id AND d.age=2", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stmt := testParseSQLToNode(t, "SELECT p.id FROM users p WHERE "+strings.Replace(tc.outerWhere, "%s", "EXISTS ("+tc.child+")", 1))
			root, err := explain.NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
			require.NoError(t, err)
			q, err := BuildLogicalQuery(stmt, root)
			require.NoError(t, err)
			opts := RecommendationOptimizeOptions()
			sub := q.Subqueries[0]
			plan, err := b.Optimize(context.Background(), q, d, opts)
			require.NoError(t, err)
			require.True(t, plan.Valid || plan.UnsupportedScope)
			require.Equal(t, tc.allow, b.allowsExistsStrategy(q, sub, db.SemijoinFirstMatch|db.SemijoinBuffer))
			if tc.name == "within disjunction" {
				require.True(t, plan.UnsupportedScope, "independent EXISTS filtering loses rows satisfying the other arm of OR")
			}
			if tc.name == "aggregate preserves empty input" {
				require.True(t, plan.Valid)
				require.EqualValues(t, 1000, plan.OutputRows)
				require.Nil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanCorrelatedSubquery))
			}
			if !tc.allow && plan.Valid {
				require.Nil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanLooseScan))
				require.Nil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanSemiJoin))
			}
		})
	}
}

func TestNotExistsNativeVersionBoundaries(t *testing.T) {
	b, _, _, _ := looseScanFixture(t, "", "d.age=2", 50, true)
	stmt := testParseSQLToNode(t, "SELECT p.id FROM users p WHERE NOT EXISTS (SELECT 1 FROM users d WHERE d.city=p.id)")
	root, err := explain.NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
	require.NoError(t, err)
	query, err := BuildLogicalQuery(stmt, root)
	require.NoError(t, err)
	sub := query.Subqueries[0]
	require.Equal(t, SubqueryTypeNotExists, sub.Type)
	input := &PlanNode{Operator: PlanTableScan, TotalCost: 30, RowsExamined: 100, OutputRows: 100}
	for _, tc := range []struct {
		version    string
		anti, hash bool
	}{{"8.0.16", false, false}, {"8.0.17", true, false}, {"8.0.19", true, false}, {"8.0.20", true, true}} {
		b.TableInfos[tableKey("users")].Stats.MySQLVersion = util.ParseVersion(tc.version)
		require.Equal(t, tc.anti, b.allowsExistsStrategy(query, sub, 0), tc.version)
		plan := b.buildSemiJoinSubqueryPlan(query, input, input, sub, RecommendationOptimizeOptions())
		require.Equal(t, tc.hash, plan != nil, tc.version)
		if plan != nil {
			require.Equal(t, "HASH_ANTI_JOIN", plan.Details["strategy"])
		}
	}
}

func TestUncorrelatedExistsEvaluationScope(t *testing.T) {
	b, _, design, _ := looseScanFixture(t, "", "d.age=2", 50, true)
	b.TableInfos[tableKey("users")].Stats.OptimizerSwitches = db.ParseOptimizerSwitch("semijoin=off,materialization=off")
	for _, tc := range []struct {
		name, sql, strategy string
		once                bool
	}{
		{"deterministic", "EXISTS (SELECT 1 FROM users d WHERE d.age=2)", "EXISTS_ONCE", true},
		{"other expression and polarity", "NOT EXISTS (SELECT d.city FROM users d WHERE (d.age>3 OR d.age<1) LIMIT 1)", "EXISTS_ONCE", true},
		{"volatile predicate", "EXISTS (SELECT 1 FROM users d WHERE RAND() < 0.5)", "REEVALUATE_EXISTS", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := buildExistsLimitQuery(t, "SELECT p.id FROM users p WHERE "+tc.sql)
			plan, err := b.Optimize(context.Background(), q, design, RecommendationOptimizeOptions())
			require.NoError(t, err)
			require.True(t, plan.Valid)
			require.Equal(t, tc.strategy, plan.Root.Details["strategy"])
			outer, inner := plan.Root.Children[0], plan.Root.Children[1]
			execs := planCostRows(outer)
			if tc.once {
				execs = 1
			}
			require.Equal(t, execs, plan.Root.Details["executions"])
			require.Equal(t, outer.RowsExamined+inner.RowsExamined*execs, plan.RowsExamined)
			require.InDelta(t, outer.TotalCost+inner.TotalCost*float64(execs), plan.TotalCost, 1e-8)
			if strings.Contains(tc.sql, "LIMIT 1") {
				require.Equal(t, PlanLimit, inner.Operator)
			}
		})
	}
}
