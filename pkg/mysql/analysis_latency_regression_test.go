package mysql

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/internal/reqtrace"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func buildSmallJoinTableInfo(schema, name string, totalRows int64, cols []*db.TableColumnMeta, colStats []*db.ColumnStats, sampleRows []map[string]any) *db.TableInfo {
	pk := &db.TableIndexMeta{
		Table: name, Name: "PRIMARY",
		Columns: []*db.IndexColMeta{{IndexName: "PRIMARY", ColumnName: "id", ColumnNameL: "id", SeqInIndex: 1, IsUnique: true, IsPrimary: true}},
	}
	indexesMap := collections.NewMap[string, *db.TableIndexMeta]()
	indexesMap.Set("PRIMARY", pk)
	colMap := collections.NewMap[string, *db.TableColumnMeta]()
	for _, c := range cols {
		colMap.Set(c.NameL, c)
	}
	meta := &db.TableMeta{
		Schema: schema, Name: name, Engine: "InnoDB",
		Rows: totalRows, AvgRowLength: 96, DataLength: totalRows * 96, IndexLength: 65536,
		Columns:   cols,
		ColumnMap: colMap,
		Indexes:   indexesMap,
	}
	stats := &db.TableStats{
		MySQLVersion:          util.ParseVersion("8.0.46"),
		TotalRows:             totalRows,
		TotalPages:            max(int64(1), totalRows*96/16384),
		BufferPoolSize:        128 * 1024 * 1024,
		EqRangeIndexDiveLimit: 200,
		PageSamples:           []*db.PageSample{{PageNumber: 1, RecordCount: len(sampleRows), Rows: sampleRows}},
		Columns:               colStats,
		Indexes: []*db.IndexStats{
			{Name: "PRIMARY", IsUnique: true, IsPrimary: true, Cardinality: totalRows, Columns: []*db.IndexColumn{{Name: "id", NameL: "id"}}, PrefixCardinalities: []int64{totalRows}},
		},
	}
	stats.InitColumnsMap()
	info := db.NewTableInfo(meta)
	info.Stats = stats
	return info
}

func makeSmallUsersAndOrders(schema string, rows int64, orderUserIDNullable bool) (*db.TableInfo, *db.TableInfo) {
	userSamples := make([]map[string]any, 0, 50)
	orderSamples := make([]map[string]any, 0, 50)
	for i := 1; i <= 50; i++ {
		userSamples = append(userSamples, map[string]any{
			"id":   int64(i),
			"city": fmt.Sprintf("city_%02d", i%10),
		})
		orderSamples = append(orderSamples, map[string]any{
			"id":      int64(i),
			"user_id": int64(1 + (i % 25)),
			"amount":  int64(100 + i),
		})
	}
	users := buildSmallJoinTableInfo(schema, "gc_users", rows,
		[]*db.TableColumnMeta{
			{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true, IsNullable: false},
			{Name: "city", NameL: "city", DataType: "varchar", ColumnType: "varchar(64)", DataTypeClass: db.ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
		},
		[]*db.ColumnStats{
			{Name: "id", DistinctCount: rows},
			{Name: "city", DistinctCount: 10},
		},
		userSamples,
	)
	orders := buildSmallJoinTableInfo(schema, "gc_orders", rows,
		[]*db.TableColumnMeta{
			{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true, IsNullable: false},
			{Name: "user_id", NameL: "user_id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, IsNullable: orderUserIDNullable},
			{Name: "amount", NameL: "amount", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt, IsNullable: false},
		},
		[]*db.ColumnStats{
			{Name: "id", DistinctCount: rows},
			{Name: "user_id", DistinctCount: max(int64(1), rows/2)},
			{Name: "amount", DistinctCount: 100},
		},
		orderSamples,
	)
	return users, orders
}

func runPreparedContinueForParity(t *testing.T, agent *Agent, gdb *gorm.DB, schema, sqlText string, opts ...optimizer.AnalyzeOption) (*optimizer.OptimizeResult, error) {
	t.Helper()
	canon := relation.MustCanonicalizer(1)
	allOpts := append([]optimizer.AnalyzeOption{
		optimizer.WithAnalyzeDefaultDatabase(schema),
		optimizer.WithAnalyzeCanonicalizer(canon),
		optimizer.WithAnalyzeCatalog(agent.catalog),
	}, opts...)
	prepared, err := agent.optimizer.PrepareAnalysis(context.Background(), sqlText, "en", allOpts...)
	require.NoError(t, err)
	var out *optimizer.OptimizeResult
	var runErr error
	connErr := gdb.WithContext(context.Background()).Connection(func(conn *gorm.DB) error {
		conn = conn.Session(&gorm.Session{NewDB: true, Context: context.Background()})
		if err := useDatabase(conn, schema); err != nil {
			return err
		}
		dbCtx, err := agent.newDBContext(context.Background(), conn, analysisRequest{
			language:        "en",
			requestDefault:  schema,
			sessionDatabase: schema,
			canonicalizer:   canon,
		})
		if err != nil {
			return err
		}
		out, runErr = prepared.Continue(dbCtx)
		return nil
	})
	require.NoError(t, connErr)
	return out, runErr
}

// TestCustomCostConstantsSmallTableJoinParity (P1-1):
// Verifies that two 1000-row small tables (below LargeTableRows) joined without
// an index read custom mysql.server_cost / mysql.engine_cost identically on both
// Agent.Analyze and PreparedAnalysis.Continue, producing identical baseline cost,
// candidate cost, and recommendations, while non-costed PK lookups still avoid
// extra cost catalog queries.
func TestCustomCostConstantsSmallTableJoinParity(t *testing.T) {
	const schema = "p1_small_join_cost"
	const joinSQL = "SELECT u.id, o.amount FROM gc_users u JOIN gc_orders o ON o.user_id = u.id"
	users, orders := makeSmallUsersAndOrders(schema, 1000, false)

	joinExplainJSON, err := json.Marshal(map[string]any{
		"query_block": map[string]any{
			"select_id": 1,
			"cost_info": map[string]any{"query_cost": "100500.00"},
			"nested_loop": []map[string]any{
				{"table": map[string]any{"table_name": "u", "access_type": "ALL", "rows_examined_per_scan": 1000, "rows_produced_per_join": 1000, "filtered": "100.00"}},
				{"table": map[string]any{"table_name": "o", "access_type": "ALL", "rows_examined_per_scan": 1000, "rows_produced_per_join": 1000, "filtered": "10.00", "using_join_buffer": "hash join"}},
			},
		},
	})
	require.NoError(t, err)
	joinTabular := []quantifyExplainRow{
		{id: 1, selectType: "SIMPLE", table: "u", accessType: "ALL", extra: ""},
		{id: 1, selectType: "SIMPLE", table: "o", accessType: "ALL", extra: "Using where; Using join buffer (hash join)"},
	}

	customServerCost := [][]driver.Value{
		{"row_evaluate_cost", 10.0, 0.1},
		{"key_compare_cost", 2.0, 0.05},
		{"disk_temptable_create_cost", nil, 20.0},
		{"disk_temptable_row_cost", nil, 0.5},
		{"memory_temptable_create_cost", nil, 1.0},
		{"memory_temptable_row_cost", nil, 0.1},
	}
	customEngineCost := [][]driver.Value{
		{"default", "memory_block_read_cost", 1.5, 0.25},
		{"default", "io_block_read_cost", 4.0, 1.0},
	}

	runWithCosts := func(serverRows, engineRows [][]driver.Value) (*analysis.AnalyzeResult, *analysis.AnalyzeResult, *optimizer.OptimizeResult, *quantifyDriverState) {
		state := &quantifyDriverState{
			version:        "8.0.46",
			schema:         schema,
			explainJSON:    string(joinExplainJSON),
			explainTabular: joinTabular,
			serverCostRows: serverRows,
			engineCostRows: engineRows,
			tables:         map[string]*db.TableInfo{"gc_users": users, "gc_orders": orders},
		}
		gdb, _ := state.openGormDB(t, 4)
		cfg := db.DefaultTableInfoCacheConfig()
		cfg.SweepInterval = 0
		cache := db.NewTableInfoLayeredCache(cfg)
		t.Cleanup(cache.Close)
		cache.SetTableInfo(schema, "gc_users", users)
		cache.SetTableInfo(schema, "gc_orders", orders)

		catalog, catErr := buildLocaleCatalog(nil)
		require.NoError(t, catErr)
		agent := &Agent{
			opts:             &agentOptions{language: "en", schema: schema},
			db:               gdb,
			optimizer:        optimizer.NewOptimizer(),
			catalog:          catalog,
			defaultDatabase:  schema,
			canonicalizer:    relation.MustCanonicalizer(1),
			canonicalizerSet: true,
			tableCache:       cache,
		}
		agent.initializeServerVersion(context.Background())

		report, analyzeErr := agent.Analyze(context.Background(), joinSQL, analysis.WithDiagnosticDetails(true), analysis.WithOptimizationTrace(true))
		require.NoError(t, analyzeErr)
		require.NotNil(t, report)

		contRes, contErr := runPreparedContinueForParity(t, agent, gdb, schema, joinSQL)
		require.NoError(t, contErr)
		require.NotNil(t, contRes)
		contReport := optimizer.BuildPublicReport(contRes, analysis.AnalysisContext{
			EngineVersion: agent.ServerVersion().Raw,
			Profile:       agent.VersionProfile(),
			Capabilities:  agent.Capabilities(),
			Mode:          "CONNECTED",
		}, analysis.ResolveRequestOptions(analysis.WithDiagnosticDetails(true), analysis.WithOptimizationTrace(true)), agent.catalog)
		require.NotNil(t, contReport)
		return report, contReport, contRes, state
	}

	customReport, customContReport, customContinue, customState := runWithCosts(customServerCost, customEngineCost)
	defaultReport, _, _, _ := runWithCosts(nil, nil)

	// Each of Agent.Analyze and Continue should read server_cost & engine_cost once (total 2).
	require.Equal(t, int64(2), atomic.LoadInt64(&customState.serverCostQueries))
	require.Equal(t, int64(2), atomic.LoadInt64(&customState.engineCostQueries))

	require.NotNil(t, customContinue.WhatIf)
	require.NotEmpty(t, customReport.Assessment.Evaluations, "small-table JOIN without index must produce evaluated what-if candidates")
	require.NotEmpty(t, defaultReport.Assessment.Evaluations)
	require.Equal(t, len(customContReport.Assessment.Evaluations), len(customReport.Assessment.Evaluations))

	for i := range customReport.Assessment.Evaluations {
		agentEv := customReport.Assessment.Evaluations[i]
		contEv := customContReport.Assessment.Evaluations[i]
		require.InDelta(t, contEv.Baseline.Plan.Summary.TotalCost, agentEv.Baseline.Plan.Summary.TotalCost, 1e-6,
			"eval[%d] baseline cost must match between Agent.Analyze and Continue", i)
		require.InDelta(t, contEv.Candidate.Plan.Summary.TotalCost, agentEv.Candidate.Plan.Summary.TotalCost, 1e-6,
			"eval[%d] candidate cost must match between Agent.Analyze and Continue", i)
		require.Equal(t, contEv.Decision.Outcome, agentEv.Decision.Outcome)
		require.Equal(t, contEv.Decision.ReasonCode, agentEv.Decision.ReasonCode)
	}
	agentBaselineCost := customReport.Assessment.Evaluations[0].Baseline.Plan.Summary.TotalCost
	defaultBaselineCost := defaultReport.Assessment.Evaluations[0].Baseline.Plan.Summary.TotalCost
	require.Greater(t, agentBaselineCost, defaultBaselineCost*5,
		"custom row_evaluate_cost=10 must materially raise baseline cost vs default 0.1")
	require.Equal(t, len(customContReport.Recommendations), len(customReport.Recommendations))
	require.NotEmpty(t, customReport.Recommendations, "small-table JOIN without index must emit index recommendation")

	// Counterexample: a PK point lookup does not evaluate cost and must not query mysql.server_cost/engine_cost.
	t.Run("pk_point_lookup_skips_cost_catalog_queries", func(t *testing.T) {
		pkExplain, _ := json.Marshal(map[string]any{
			"query_block": map[string]any{
				"select_id": 1,
				"cost_info": map[string]any{"query_cost": "1.00"},
				"table": map[string]any{
					"table_name": "u", "access_type": "const", "key": "PRIMARY",
					"rows_examined_per_scan": 1, "rows_produced_per_join": 1, "filtered": "100.00",
				},
			},
		})
		state := &quantifyDriverState{
			version:        "8.0.46",
			schema:         schema,
			explainJSON:    string(pkExplain),
			explainTabular: []quantifyExplainRow{{id: 1, selectType: "SIMPLE", table: "u", accessType: "const"}},
		}
		gdb, _ := state.openGormDB(t, 2)
		cfg := db.DefaultTableInfoCacheConfig()
		cfg.SweepInterval = 0
		cache := db.NewTableInfoLayeredCache(cfg)
		t.Cleanup(cache.Close)
		cache.SetTableInfo(schema, "gc_users", users)
		catalog, catErr := buildLocaleCatalog(nil)
		require.NoError(t, catErr)
		agent := &Agent{
			opts:             &agentOptions{language: "en", schema: schema},
			db:               gdb,
			optimizer:        optimizer.NewOptimizer(),
			catalog:          catalog,
			defaultDatabase:  schema,
			canonicalizer:    relation.MustCanonicalizer(1),
			canonicalizerSet: true,
			tableCache:       cache,
		}
		agent.initializeServerVersion(context.Background())
		rep, err := agent.Analyze(context.Background(), "SELECT u.id FROM gc_users u WHERE u.id = 1")
		require.NoError(t, err)
		require.NotNil(t, rep)
		require.Zero(t, atomic.LoadInt64(&state.serverCostQueries), "non-costed PK lookup must not query mysql.server_cost")
		require.Zero(t, atomic.LoadInt64(&state.engineCostQueries), "non-costed PK lookup must not query mysql.engine_cost")
	})
}

// TestNotInBothSidesNonNullUsesLiveSessionSwitchesNotCached (P1-2):
// Verifies:
//  1. When shared cache holds semijoin=on but the live session has semijoin=off,
//     a MySQL 8.0.17+ NOT IN subquery with both sides NOT NULL prefetches the live
//     session switches and matches PreparedAnalysis.Continue (no AntiJoin).
//  2. When a live online session fails to load optimizer_switch (or is detached
//     without snapshotting), cost evaluation NEVER falls back to another session's
//     cached TableInfo.Stats.OptimizerSwitches.
func TestNotInBothSidesNonNullUsesLiveSessionSwitchesNotCached(t *testing.T) {
	const schema = "p1_notin_switches"
	const notInSQL = "SELECT u.id FROM gc_users u WHERE u.city = 'city_0042' AND u.id NOT IN (SELECT o.user_id FROM gc_orders o)"

	users := buildSyntheticSoakUsersTable(schema, 4, 50)
	orders := buildSyntheticSoakOrdersTable(schema, 4, 50)
	// Shared cache was populated by another session where semijoin=on.
	cachedOn := db.ParseOptimizerSwitch("semijoin=on,firstmatch=on,loosescan=on,duplicateweedout=on,materialization=on,block_nested_loop=on")
	users.Stats.OptimizerSwitches = cachedOn
	orders.Stats.OptimizerSwitches = cachedOn

	notInExplain, err := json.Marshal(map[string]any{
		"query_block": map[string]any{
			"select_id": 1,
			"cost_info": map[string]any{"query_cost": "90500.00"},
			"table":     map[string]any{"table_name": "u", "access_type": "ALL", "rows_examined_per_scan": 200000, "rows_produced_per_join": 1000, "filtered": "0.50"},
			"attached_subqueries": []map[string]any{{
				"dependent": true, "cacheable": false,
				"query_block": map[string]any{
					"select_id": 2,
					"cost_info": map[string]any{"query_cost": "50000.00"},
					"table":     map[string]any{"table_name": "o", "access_type": "ALL", "rows_examined_per_scan": 500000, "rows_produced_per_join": 500000, "filtered": "100.00"},
				},
			}},
		},
	})
	require.NoError(t, err)
	notInTabular := []quantifyExplainRow{
		{id: 1, selectType: "PRIMARY", table: "u", accessType: "ALL", extra: "Using where"},
		{id: 2, selectType: "DEPENDENT SUBQUERY", table: "o", accessType: "ALL", extra: "Using where"},
	}

	state := &quantifyDriverState{
		version:         "8.0.46",
		schema:          schema,
		explainJSON:     string(notInExplain),
		explainTabular:  notInTabular,
		optimizerSwitch: "semijoin=off,firstmatch=off,loosescan=off,duplicateweedout=off,materialization=off,block_nested_loop=off",
		tables:          map[string]*db.TableInfo{"gc_users": users, "gc_orders": orders},
	}
	gdb, _ := state.openGormDB(t, 4)
	cfg := db.DefaultTableInfoCacheConfig()
	cfg.SweepInterval = 0
	cache := db.NewTableInfoLayeredCache(cfg)
	t.Cleanup(cache.Close)
	cache.SetTableInfo(schema, "gc_users", users)
	cache.SetTableInfo(schema, "gc_orders", orders)

	catalog, err := buildLocaleCatalog(nil)
	require.NoError(t, err)
	agent := &Agent{
		opts:             &agentOptions{language: "en", schema: schema},
		db:               gdb,
		optimizer:        optimizer.NewOptimizer(),
		catalog:          catalog,
		defaultDatabase:  schema,
		canonicalizer:    relation.MustCanonicalizer(1),
		canonicalizerSet: true,
		tableCache:       cache,
	}
	agent.initializeServerVersion(context.Background())

	report, err := agent.Analyze(context.Background(), notInSQL, analysis.WithDiagnosticDetails(true), analysis.WithOptimizationTrace(true))
	require.NoError(t, err)
	require.NotNil(t, report)
	require.Equal(t, int64(1), atomic.LoadInt64(&state.optimizerSwitchQueries),
		"NOT IN with both sides NOT NULL on MySQL 8.0.17+ must read live session @@optimizer_switch")

	contRes, contErr := runPreparedContinueForParity(t, agent, gdb, schema, notInSQL)
	require.NoError(t, contErr)
	require.NotNil(t, contRes)
	require.NotNil(t, contRes.WhatIf)
	require.NotEmpty(t, report.Assessment.Evaluations)
	require.InDelta(t, contRes.WhatIf.Baseline.TotalCost, report.Assessment.Evaluations[0].Baseline.Plan.Summary.TotalCost, 1e-6,
		"Agent.Analyze and Continue must agree on NOT IN baseline cost under live semijoin=off")

	// Cross-session isolation: when an online session fails to read @@optimizer_switch
	// (or was detached without prefetching), it MUST NOT fall back to cached
	// TableInfo.Stats.OptimizerSwitches from another session.
	t.Run("online_session_never_falls_back_to_cached_table_switches", func(t *testing.T) {
		canon := relation.MustCanonicalizer(1)
		failState := &quantifyDriverState{
			version:            "8.0.46",
			schema:             schema,
			optimizerSwitchErr: errors.New("permission denied"),
		}
		failGDB, _ := failState.openGormDB(t, 2)

		// Put semijoin=off in cached TableInfo stats (from another session),
		// while live session fails to read switches.
		cachedOff := db.ParseOptimizerSwitch("semijoin=off,firstmatch=off,loosescan=off,duplicateweedout=off,materialization=off,block_nested_loop=off")
		uCopy := buildSyntheticSoakUsersTable(schema, 2, 50)
		oCopy := buildSyntheticSoakOrdersTable(schema, 2, 50)
		uCopy.Stats.OptimizerSwitches = cachedOff
		oCopy.Stats.OptimizerSwitches = cachedOff
		infos := map[relation.Key]*db.TableInfo{
			canon.Key(schema, "gc_users"):  uCopy,
			canon.Key(schema, "gc_orders"): oCopy,
		}

		// Detached online context whose optimizer session was never loaded.
		dbCtx := db.NewDBContextForRequestWithVersion(context.Background(), failGDB, schema, canon, nil, util.ParseVersion("8.0.46"))
		dbCtx.DetachPinnedConnection()
		require.True(t, dbCtx.HasOnlineSession())
		sw, live := dbCtx.SessionSemijoinSwitches()
		require.True(t, live, "detached online session must still report live=true")
		require.Zero(t, sw.SemijoinKnown, "unloaded online session switches must remain unknown")

		// Verify EXISTS does not substitute cached TableInfo switches (semijoin=on).
		uCopy.Stats.OptimizerSwitches = cachedOn
		oCopy.Stats.OptimizerSwitches = cachedOn
		parsed, parseErr := parser.ParseOneStmt("SELECT u.id FROM gc_users u WHERE EXISTS (SELECT 1 FROM gc_orders o WHERE o.user_id = u.id)")
		require.NoError(t, parseErr)
		stmt := parser.ConvertTiDBStmtToCustom(parsed)
		vt, vtErr := explain.NewVirtualTableBuilder().WithDefaultDatabase(schema).WithCanonicalizer(canon).BuildVirtualTable(stmt)
		require.NoError(t, vtErr)
		lq, lqErr := cost.BuildLogicalQuery(stmt, vt)
		require.NoError(t, lqErr)
		lq.Statement.SetText("SELECT u.id FROM gc_users u WHERE EXISTS (SELECT 1 FROM gc_orders o WHERE o.user_id = u.id)")

		backend := cost.NewInternalWhatIfBackend(dbCtx, infos)
		plan, optErr := backend.Optimize(context.Background(), lq, cost.NewPhysicalDesign(infos), cost.RecommendationOptimizeOptions())
		require.NoError(t, optErr)
		require.True(t, plan.Valid)
		// Because live session switches are unknown, EXISTS must NOT adopt cached semijoin=on
		// strategies (like HASH_SEMI_JOIN) and must emit the incomplete-session warning.
		require.NotEqual(t, "HASH_SEMI_JOIN", plan.Root.Details["strategy"],
			"online session with unloaded switches must never adopt another session's cached semijoin=on")
		require.NotEmpty(t, plan.Warnings, "missing live session switches for EXISTS must produce warning")
	})
}

// TestSingleDynamicRuleColdCacheParity (P1-3):
// Verifies that on a completely cold tableCache, enabling only a single dynamic
// or metadata-dependent rule (join.no_index, subquery.not_in_null,
// subquery.dependent, sort_group.filesort) collects table metadata before
// freezing and matches PreparedAnalysis.Continue in execution status, issues,
// TableStructures, and WhatIf status. Also verifies SubqueryRule AST checks stay
// executable offline under AnalyzeStatic.
func TestSingleDynamicRuleColdCacheParity(t *testing.T) {
	const schema = "p1_single_rule_cold"
	users, ordersNullable := makeSmallUsersAndOrders(schema, 200000, true)

	joinExplain, _ := json.Marshal(map[string]any{
		"query_block": map[string]any{
			"select_id": 1,
			"cost_info": map[string]any{"query_cost": "80500.00"},
			"nested_loop": []map[string]any{
				{"table": map[string]any{"table_name": "u", "access_type": "ALL", "rows_examined_per_scan": 200000, "rows_produced_per_join": 200000, "filtered": "100.00"}},
				{"table": map[string]any{"table_name": "o", "access_type": "ALL", "rows_examined_per_scan": 200000, "rows_produced_per_join": 20000, "filtered": "10.00", "using_join_buffer": "hash join"}},
			},
		},
	})
	subqExplain, _ := json.Marshal(map[string]any{
		"query_block": map[string]any{
			"select_id": 1,
			"cost_info": map[string]any{"query_cost": "90500.00"},
			"table":     map[string]any{"table_name": "u", "access_type": "ALL", "rows_examined_per_scan": 200000, "rows_produced_per_join": 200000, "filtered": "100.00"},
			"attached_subqueries": []map[string]any{{
				"dependent": true, "cacheable": false,
				"query_block": map[string]any{
					"select_id": 2,
					"cost_info": map[string]any{"query_cost": "50000.00"},
					"table":     map[string]any{"table_name": "o", "access_type": "ALL", "rows_examined_per_scan": 200000, "rows_produced_per_join": 1000, "filtered": "0.50"},
				},
			}},
		},
	})
	filesortExplainRaw, _ := json.Marshal(map[string]any{
		"query_block": map[string]any{
			"select_id": 1,
			"cost_info": map[string]any{"query_cost": "20500.00"},
			"ordering_operation": map[string]any{
				"using_filesort": true,
				"table": map[string]any{
					"table_name":             "u",
					"access_type":            "ALL",
					"rows_examined_per_scan": 200000,
					"rows_produced_per_join": 1000,
					"filtered":               "0.50",
					"using_filesort":         true,
				},
			},
		},
	})
	filesortExplain := string(filesortExplainRaw)

	cases := []struct {
		name           string
		rule           string
		sql            string
		explainJSON    string
		tabular        []quantifyExplainRow
		wantIssueCodes []string
	}{
		{
			name:        "join.no_index",
			rule:        "join.no_index",
			sql:         "SELECT u.id, o.amount FROM gc_users u JOIN gc_orders o ON o.user_id = u.id",
			explainJSON: string(joinExplain),
			tabular: []quantifyExplainRow{
				{id: 1, selectType: "SIMPLE", table: "u", accessType: "ALL"},
				{id: 1, selectType: "SIMPLE", table: "o", accessType: "ALL", extra: "Using where; Using join buffer"},
			},
			wantIssueCodes: []string{string(optimizer.IssueJoinNoIndex)},
		},
		{
			name:        "subquery.not_in_null",
			rule:        "subquery.not_in_null",
			sql:         "SELECT u.id FROM gc_users u WHERE u.id NOT IN (SELECT o.user_id FROM gc_orders o)",
			explainJSON: string(subqExplain),
			tabular: []quantifyExplainRow{
				{id: 1, selectType: "PRIMARY", table: "u", accessType: "ALL"},
				{id: 2, selectType: "DEPENDENT SUBQUERY", table: "o", accessType: "ALL"},
			},
			wantIssueCodes: []string{string(optimizer.IssueNotInNullableColumn)},
		},
		{
			name:        "subquery.dependent",
			rule:        "subquery.dependent",
			sql:         "SELECT u.id FROM gc_users u WHERE EXISTS (SELECT 1 FROM gc_orders o WHERE o.user_id = u.id)",
			explainJSON: string(subqExplain),
			tabular: []quantifyExplainRow{
				{id: 1, selectType: "PRIMARY", table: "u", accessType: "ALL"},
				{id: 2, selectType: "DEPENDENT SUBQUERY", table: "o", accessType: "ALL"},
			},
			wantIssueCodes: []string{string(optimizer.IssueDependentSubquery)},
		},
		{
			name:           "sort_group.filesort",
			rule:           "sort_group.filesort",
			sql:            "SELECT u.id FROM gc_users u WHERE u.city = 'city_01' ORDER BY u.city",
			explainJSON:    filesortExplain,
			tabular:        []quantifyExplainRow{{id: 1, selectType: "SIMPLE", table: "u", accessType: "ALL", extra: "Using where; Using filesort"}},
			wantIssueCodes: []string{string(optimizer.IssueFilesort)},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rs, err := optimizer.NewRuleSet("single", tc.rule)
			require.NoError(t, err)

			newColdAgent := func() (*Agent, *gorm.DB) {
				state := &quantifyDriverState{
					version:        "8.0.46",
					schema:         schema,
					explainJSON:    tc.explainJSON,
					explainTabular: tc.tabular,
					tables:         map[string]*db.TableInfo{"gc_users": users, "gc_orders": ordersNullable},
				}
				gdb, _ := state.openGormDB(t, 4)
				cfg := db.DefaultTableInfoCacheConfig()
				cfg.SweepInterval = 0
				cache := db.NewTableInfoLayeredCache(cfg)
				t.Cleanup(cache.Close)
				catalog, catErr := buildLocaleCatalog(nil)
				require.NoError(t, catErr)
				agent := &Agent{
					opts:             &agentOptions{language: "en", schema: schema},
					db:               gdb,
					optimizer:        optimizer.NewOptimizer(),
					catalog:          catalog,
					defaultDatabase:  schema,
					canonicalizer:    relation.MustCanonicalizer(1),
					canonicalizerSet: true,
					tableCache:       cache,
				}
				agent.initializeServerVersion(context.Background())
				return agent, gdb
			}

			// Cold Agent.Analyze
			agentA, _ := newColdAgent()
			report, err := agentA.Analyze(context.Background(), tc.sql, WithRequestRuleSet(rs), analysis.WithDiagnosticDetails(true))
			require.NoError(t, err)
			require.NotNil(t, report)

			// Cold PreparedAnalysis.Continue
			agentC, gdbC := newColdAgent()
			contRes, contErr := runPreparedContinueForParity(t, agentC, gdbC, schema, tc.sql, optimizer.WithAnalyzeRuleSet(rs))
			require.NoError(t, contErr)
			require.NotNil(t, contRes)

			// Project Continue's OptimizeResult with the same public report projector
			// so rule-subset coverage qualification is compared apples-to-apples.
			contReport := optimizer.BuildPublicReport(contRes, analysis.AnalysisContext{
				EngineVersion: agentC.ServerVersion().Raw,
				Profile:       agentC.VersionProfile(),
				Capabilities:  agentC.Capabilities(),
				Mode:          "CONNECTED",
			}, analysis.ResolveRequestOptions(analysis.WithDiagnosticDetails(true)), agentC.catalog)
			require.NotNil(t, contReport)

			// Must match Continue and must not degrade with METADATA_UNAVAILABLE.
			require.Equal(t, contReport.Summary.Status, report.Summary.Status, "Agent.Analyze and Continue public summary status must match")
			require.Equal(t, optimizer.AnalysisStatusComplete, contRes.Status)
			for _, lim := range report.Assessment.Limitations {
				require.NotEqual(t, "METADATA_UNAVAILABLE", lim.Code, "cold single-rule Analyze must not degrade with METADATA_UNAVAILABLE")
			}
			require.NotEmpty(t, report.Tables, "cold single-rule Analyze must populate table snapshots")
			for _, tbl := range report.Tables {
				require.NotEqual(t, "UNAVAILABLE", tbl.Structure.Status, "table %s metadata must not be UNAVAILABLE", tbl.Identity.Name)
			}
			for _, st := range report.Assessment.Coverage.Stages {
				if st.Stage == "METADATA" {
					require.Equal(t, analysis.ExecutionStatusCompleted, st.Status)
				}
			}
			// Expected issue codes must appear in both Agent.Analyze and Continue.
			for _, code := range tc.wantIssueCodes {
				foundAgent := false
				for _, iss := range report.Issues {
					if iss.Code == code {
						foundAgent = true
						break
					}
				}
				require.True(t, foundAgent, "Agent.Analyze missing issue %s", code)
				foundCont := false
				for _, iss := range contRes.Issues {
					if string(iss.Type) == code {
						foundCont = true
						break
					}
				}
				require.True(t, foundCont, "Continue missing issue %s", code)
			}
			// What-If status must match (e.g. join.no_index must NOT degrade to NOT_EVALUABLE_STATS).
			if contRes.WhatIf != nil && tc.rule == "join.no_index" {
				require.NotEqual(t, optimizer.StatusNotEvaluableStats, contRes.WhatIf.Status)
				require.NotEmpty(t, report.Assessment.Evaluations, "cold join.no_index must evaluate index candidates")
			}
		})
	}

	// Verify SubqueryRule pure AST checks remain executable offline under AnalyzeStatic.
	t.Run("subquery_ast_checks_work_under_AnalyzeStatic", func(t *testing.T) {
		catalog, err := buildLocaleCatalog(nil)
		require.NoError(t, err)
		agent := &Agent{
			canonicalizerSet: true,
			opts:             &agentOptions{language: "en"},
			optimizer:        optimizer.NewOptimizer(),
			catalog:          catalog,
		}
		rep, err := agent.AnalyzeStatic(context.Background(), "SELECT u.id, (SELECT COUNT(*) FROM gc_orders o WHERE o.user_id = u.id) FROM gc_users u")
		require.NoError(t, err)
		require.NotNil(t, findIssueByType(rep, optimizer.IssueSelectScalarSubquery),
			"AnalyzeStatic must preserve offline execution of subquery.no_scalar_subquery")
	})
}

// TestUnrelatedRequestDoesNotWaitOnInFlightSampleLeader (P1-5):
// While a slow cold sampling leader is blocked on gc_users, requests that do
// not need full samples (AST-only rule set, Explain, or cached Base metadata)
// must complete immediately with zero singleflight wait.
func TestUnrelatedRequestDoesNotWaitOnInFlightSampleLeader(t *testing.T) {
	const schema = "p1_no_prewait"
	const coldSQL = "SELECT a.id, a.name FROM gc_users a WHERE a.city = 'city_0042' ORDER BY a.created_at LIMIT 20"
	const fastSQL = "SELECT a.id FROM gc_users a WHERE a.id = 1"

	leaderStarted := make(chan struct{})
	releaseLeader := make(chan struct{})
	var leaderOnce sync.Once

	state := &quantifyDriverState{
		version:        "8.0.46",
		schema:         schema,
		explainJSON:    makeUsersAllExplainJSON("a", true),
		explainTabular: []quantifyExplainRow{{id: 1, selectType: "SIMPLE", table: "a", accessType: "ALL", extra: "Using where"}},
		onMinMax: func(ctx context.Context) {
			leaderOnce.Do(func() { close(leaderStarted) })
			select {
			case <-releaseLeader:
			case <-ctx.Done():
			}
		},
	}
	gdb, sqlDB := state.openGormDB(t, 4)
	cfg := db.DefaultTableInfoCacheConfig()
	cfg.SweepInterval = 0
	cache := db.NewTableInfoLayeredCache(cfg)
	t.Cleanup(cache.Close)

	catalog, err := buildLocaleCatalog(nil)
	require.NoError(t, err)
	agent := &Agent{
		opts:             &agentOptions{language: "en", schema: schema},
		db:               gdb,
		optimizer:        optimizer.NewOptimizer(),
		catalog:          catalog,
		defaultDatabase:  schema,
		canonicalizer:    relation.MustCanonicalizer(1),
		canonicalizerSet: true,
		tableCache:       cache,
	}
	agent.initializeServerVersion(context.Background())

	leaderDone := make(chan error, 1)
	go func() {
		_, aErr := agent.Analyze(context.Background(), coldSQL)
		leaderDone <- aErr
	}()

	select {
	case <-leaderStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not reach MIN/MAX sampling barrier")
	}

	astOnlyRS, err := optimizer.NewRuleSet("ast_only", "sql_style.select_star")
	require.NoError(t, err)

	// 1. AST-only Analyze on the same table must NOT wait on the in-flight sample leader.
	tr1 := reqtrace.New("unrelated-ast-only", "Analyze")
	ctx1, cancel1 := context.WithTimeout(reqtrace.WithTrace(context.Background(), tr1), 300*time.Millisecond)
	defer cancel1()
	rep1, err1 := agent.Analyze(ctx1, fastSQL, WithRequestRuleSet(astOnlyRS))
	require.NoError(t, err1, "AST-only Analyze must not block on in-flight sample leader")
	require.NotNil(t, rep1)
	s1 := tr1.Snapshot()
	require.Zero(t, s1.SingleflightWait)
	require.Empty(t, s1.SingleflightRole)

	// 2. Explain on the same table must NOT wait on the in-flight sample leader.
	tr2 := reqtrace.New("unrelated-explain", "Explain")
	ctx2, cancel2 := context.WithTimeout(reqtrace.WithTrace(context.Background(), tr2), 300*time.Millisecond)
	defer cancel2()
	exp2, err2 := agent.Explain(ctx2, fastSQL)
	require.NoError(t, err2)
	require.NotNil(t, exp2)
	require.Zero(t, tr2.Snapshot().SingleflightWait)

	// 3. SELECT * with AST-only rule when Base metadata is already cached must NOT wait on samples leader.
	baseOnly := buildSyntheticSoakUsersTable(schema, 1, 1)
	baseOnly.Stats = nil
	cache.SetTableInfo(schema, "gc_users", baseOnly)
	tr3 := reqtrace.New("unrelated-cached-base", "Analyze")
	ctx3, cancel3 := context.WithTimeout(reqtrace.WithTrace(context.Background(), tr3), 300*time.Millisecond)
	defer cancel3()
	rep3, err3 := agent.Analyze(ctx3, "SELECT * FROM gc_users a WHERE a.id = 1", WithRequestRuleSet(astOnlyRS))
	require.NoError(t, err3, "cached-base AST-only Analyze must not block on in-flight sample leader")
	require.NotNil(t, rep3)
	require.Zero(t, tr3.Snapshot().SingleflightWait)

	close(releaseLeader)
	require.NoError(t, <-leaderDone)
	require.Equal(t, 0, sqlDB.Stats().InUse)
}

// TestSimultaneousColdBurstDoesNotExhaustPool (P1-6):
// Under MaxOpenConns(5), 5 simultaneous cold Analyze requests finish EXPLAIN
// together and enter EnsureTableInfos() via a deterministic channel barrier.
// While the sole sampling leader is blocked in MIN/MAX, all 4 followers wait on
// singleflight holding ZERO DB connections (sqlDB.Stats().InUse == 1), and a
// 6th concurrent Explain immediately acquires a free pool connection.
func TestSimultaneousColdBurstDoesNotExhaustPool(t *testing.T) {
	const schema = "p1_cold_burst_pool"
	const sqlText = "SELECT a.id, a.name FROM gc_users a WHERE a.city = 'city_0042' ORDER BY a.created_at LIMIT 20"

	leaderInSampling := make(chan struct{})
	releaseLeader := make(chan struct{})
	var leaderOnce sync.Once

	state := &quantifyDriverState{
		version:        "8.0.46",
		schema:         schema,
		explainJSON:    makeUsersAllExplainJSON("a", true),
		explainTabular: []quantifyExplainRow{{id: 1, selectType: "SIMPLE", table: "a", accessType: "ALL", extra: "Using where; Using filesort"}},
		onMinMax: func(ctx context.Context) {
			leaderOnce.Do(func() { close(leaderInSampling) })
			select {
			case <-releaseLeader:
			case <-ctx.Done():
			}
		},
	}
	gdb, sqlDB := state.openGormDB(t, 5)
	cfg := db.DefaultTableInfoCacheConfig()
	cfg.SweepInterval = 0
	cache := db.NewTableInfoLayeredCache(cfg)
	t.Cleanup(cache.Close)

	const burst = 5
	var arrived atomic.Int64
	allAtMetadata := make(chan struct{})

	catalog, err := buildLocaleCatalog(nil)
	require.NoError(t, err)
	agent := &Agent{
		opts:             &agentOptions{language: "en", schema: schema},
		db:               gdb,
		optimizer:        optimizer.NewOptimizer(),
		catalog:          catalog,
		defaultDatabase:  schema,
		canonicalizer:    relation.MustCanonicalizer(1),
		canonicalizerSet: true,
		tableCache:       cache,
		onBeforeMetadata: func(ctx context.Context) {
			if arrived.Add(1) == burst {
				close(allAtMetadata)
			}
			select {
			case <-allAtMetadata:
			case <-ctx.Done():
			}
		},
	}
	agent.initializeServerVersion(context.Background())

	var wg sync.WaitGroup
	traces := make([]*reqtrace.Trace, burst)
	errs := make([]error, burst)
	for i := 0; i < burst; i++ {
		wg.Add(1)
		traces[i] = reqtrace.New(fmt.Sprintf("burst-%d", i), "Analyze")
		go func(idx int) {
			defer wg.Done()
			_, errs[idx] = agent.Analyze(reqtrace.WithTrace(context.Background(), traces[idx]), sqlText)
		}(i)
	}

	select {
	case <-leaderInSampling:
	case <-time.After(3 * time.Second):
		t.Fatal("cold burst leader did not enter MIN/MAX sampling")
	}

	// Wait briefly for the 4 followers to finish GetSchemaMeta and park on <-existing.done.
	require.Eventually(t, func() bool {
		return sqlDB.Stats().InUse == 1
	}, 2*time.Second, 5*time.Millisecond, "only the 1 sampling leader may hold a pool connection; all 4 followers must hold 0 connections")

	// 6th concurrent Explain request MUST acquire an idle connection immediately.
	expCtx, expCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer expCancel()
	expRes, expErr := agent.Explain(expCtx, sqlText)
	require.NoError(t, expErr, "6th concurrent Explain must succeed immediately while 4 followers wait on singleflight")
	require.NotNil(t, expRes)

	close(releaseLeader)
	wg.Wait()

	var leaders, followers int
	for i := 0; i < burst; i++ {
		require.NoError(t, errs[i], "burst worker %d failed", i)
		s := traces[i].Snapshot()
		switch s.SingleflightRole {
		case "leader":
			leaders++
		case "follower":
			followers++
		}
	}
	require.Equal(t, 1, leaders, "exactly one request must be singleflight leader")
	require.Equal(t, burst-1, followers, "all remaining cold burst requests must be singleflight followers")
	require.Equal(t, 0, sqlDB.Stats().InUse)
}

// TestReqtraceSingleflightWaitAndPoolWaitNotDoubleCounted (P2-1):
// Verifies:
// 1. A ~45ms singleflight wait is recorded strictly once (not doubled to ~90ms).
// 2. A USE failure after ~40ms does not double-count execution time into PoolWait.
func TestReqtraceSingleflightWaitAndPoolWaitNotDoubleCounted(t *testing.T) {
	const schema = "p2_reqtrace"
	const sqlText = "SELECT a.id, a.name FROM gc_users a WHERE a.city = 'city_0042' ORDER BY a.created_at LIMIT 20"

	t.Run("singleflight_wait_recorded_once", func(t *testing.T) {
		leaderInSampling := make(chan struct{})
		releaseLeader := make(chan struct{})
		var leaderOnce sync.Once
		smallUsers, _ := makeSmallUsersAndOrders(schema, 100, false)

		state := &quantifyDriverState{
			version:        "8.0.46",
			schema:         schema,
			explainJSON:    makeUsersAllExplainJSON("a", true),
			explainTabular: []quantifyExplainRow{{id: 1, selectType: "SIMPLE", table: "a", accessType: "ALL"}},
			tables:         map[string]*db.TableInfo{"gc_users": smallUsers},
			onMinMax: func(ctx context.Context) {
				leaderOnce.Do(func() { close(leaderInSampling) })
				select {
				case <-releaseLeader:
				case <-ctx.Done():
				}
			},
		}
		gdb, _ := state.openGormDB(t, 4)
		cfg := db.DefaultTableInfoCacheConfig()
		cfg.SweepInterval = 0
		cache := db.NewTableInfoLayeredCache(cfg)
		t.Cleanup(cache.Close)
		catalog, err := buildLocaleCatalog(nil)
		require.NoError(t, err)
		agent := &Agent{
			opts:             &agentOptions{language: "en", schema: schema},
			db:               gdb,
			optimizer:        optimizer.NewOptimizer(),
			catalog:          catalog,
			defaultDatabase:  schema,
			canonicalizer:    relation.MustCanonicalizer(1),
			canonicalizerSet: true,
			tableCache:       cache,
		}
		agent.initializeServerVersion(context.Background())

		leaderDone := make(chan error, 1)
		go func() {
			_, aErr := agent.Analyze(context.Background(), sqlText)
			leaderDone <- aErr
		}()
		<-leaderInSampling

		followerTrace := reqtrace.New("sf-follower-once", "Analyze")
		followerStart := time.Now()
		followerDone := make(chan time.Duration, 1)
		go func() {
			t0 := time.Now()
			_, aErr := agent.Analyze(reqtrace.WithTrace(context.Background(), followerTrace), sqlText)
			require.NoError(t, aErr)
			followerDone <- time.Since(t0)
		}()

		// Hold leader for 60ms so singleflight wait dominates request wall time:
		// if SingleflightWait were double-counted, 2*wait would strictly exceed
		// both totalElapsed and the measured leader window regardless of CPU load.
		time.Sleep(60 * time.Millisecond)
		close(releaseLeader)

		require.NoError(t, <-leaderDone)
		leaderWindow := time.Since(followerStart)
		totalElapsed := <-followerDone
		snap := followerTrace.Snapshot()
		require.Equal(t, "follower", snap.SingleflightRole)
		require.Greater(t, snap.SingleflightWait, 30*time.Millisecond)
		require.LessOrEqual(t, snap.SingleflightWait, totalElapsed,
			"SingleflightWait (%v) must never exceed total request wall time (%v)", snap.SingleflightWait, totalElapsed)
		require.LessOrEqual(t, snap.SingleflightWait, leaderWindow,
			"SingleflightWait (%v) must not exceed leader completion window (%v) (double-counting guard)", snap.SingleflightWait, leaderWindow)
	})

	t.Run("use_failure_does_not_double_count_pool_wait", func(t *testing.T) {
		state := &quantifyDriverState{
			version:  "8.0.46",
			schema:   schema,
			useDelay: 40 * time.Millisecond,
			useErr:   errors.New("access denied for database"),
		}
		gdb, _ := state.openGormDB(t, 2)
		catalog, err := buildLocaleCatalog(nil)
		require.NoError(t, err)
		agent := &Agent{
			opts:             &agentOptions{language: "en", schema: schema},
			db:               gdb,
			optimizer:        optimizer.NewOptimizer(),
			catalog:          catalog,
			defaultDatabase:  schema,
			canonicalizer:    relation.MustCanonicalizer(1),
			canonicalizerSet: true,
		}
		agent.initializeServerVersion(context.Background())

		tr := reqtrace.New("use-fail-pool-wait", "Analyze")
		_, err = agent.Analyze(reqtrace.WithTrace(context.Background(), tr), sqlText)
		require.Error(t, err)
		snap := tr.Snapshot()
		require.GreaterOrEqual(t, snap.ConnHold, 35*time.Millisecond, "USE duration belongs in ConnHold")
		require.Less(t, snap.PoolWait, 25*time.Millisecond, "USE error must not double-count ConnHold into PoolWait")
	})
}

// TestDeterministicFaultStormLeaderCancelAndFollowerRecovery deterministically
// verifies via channel barriers that cancelling an in-flight sampling leader
// immediately wakes waiting followers, allowing a surviving follower to take
// over as the new leader, populate the cache, and return all pool connections.
func TestDeterministicFaultStormLeaderCancelAndFollowerRecovery(t *testing.T) {
	const schema = "p2_det_storm"
	const sqlText = "SELECT a.id, a.name FROM gc_users a WHERE a.city = 'city_0042' ORDER BY a.created_at LIMIT 20"

	var attempt atomic.Int64
	leader1Blocked := make(chan struct{})
	leader2Completed := make(chan struct{})

	state := &quantifyDriverState{
		version:        "8.0.46",
		schema:         schema,
		explainJSON:    makeUsersAllExplainJSON("a", true),
		explainTabular: []quantifyExplainRow{{id: 1, selectType: "SIMPLE", table: "a", accessType: "ALL"}},
		onMinMax: func(ctx context.Context) {
			if attempt.Add(1) == 1 {
				close(leader1Blocked)
				<-ctx.Done()
				return
			}
			close(leader2Completed)
		},
	}
	gdb, sqlDB := state.openGormDB(t, 4)
	cfg := db.DefaultTableInfoCacheConfig()
	cfg.SweepInterval = 0
	cache := db.NewTableInfoLayeredCache(cfg)
	t.Cleanup(cache.Close)
	catalog, err := buildLocaleCatalog(nil)
	require.NoError(t, err)
	agent := &Agent{
		opts:             &agentOptions{language: "en", schema: schema},
		db:               gdb,
		optimizer:        optimizer.NewOptimizer(),
		catalog:          catalog,
		defaultDatabase:  schema,
		canonicalizer:    relation.MustCanonicalizer(1),
		canonicalizerSet: true,
		tableCache:       cache,
	}
	agent.initializeServerVersion(context.Background())

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderDone := make(chan error, 1)
	go func() {
		_, aErr := agent.Analyze(leaderCtx, sqlText)
		leaderDone <- aErr
	}()

	<-leader1Blocked

	followerDone := make(chan error, 1)
	go func() {
		_, aErr := agent.Analyze(context.Background(), sqlText)
		followerDone <- aErr
	}()

	// Wait until follower has parked in singleflight (only leader1 holds 1 conn).
	require.Eventually(t, func() bool {
		return sqlDB.Stats().InUse == 1
	}, 2*time.Second, 5*time.Millisecond)

	// Cancel leader 1: follower must wake up, become leader 2, and succeed.
	cancelLeader()
	require.ErrorIs(t, <-leaderDone, context.Canceled)

	select {
	case <-leader2Completed:
	case <-time.After(2 * time.Second):
		t.Fatal("surviving follower did not take over after leader cancellation")
	}
	require.NoError(t, <-followerDone)
	require.Equal(t, 0, sqlDB.Stats().InUse)
}
