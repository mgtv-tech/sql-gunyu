package cost

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

func buildDeterminismTableInfo(table string, cols []string, rows int64, switches *db.OptimizerSwitches, joinBuf, rndBuf int64) *db.TableInfo {
	meta := &db.TableMeta{
		Schema:    "app",
		Name:      table,
		Engine:    "InnoDB",
		Rows:      rows,
		ColumnMap: collections.NewMap[string, *db.TableColumnMeta](),
		Indexes:   collections.NewMap[string, *db.TableIndexMeta](),
	}
	stats := &db.TableStats{
		Database:          "app",
		Table:             table,
		TotalRows:         rows,
		TotalPages:        max(rows/100, 1),
		RowsPerPage:       100,
		BufferPoolSize:    128 * 1024 * 1024,
		JoinBufferSize:    joinBuf,
		ReadRndBufferSize: rndBuf,
		MySQLVersion:      util.ParseVersion("8.0.32"),
		OptimizerSwitches: switches,
		MaxHeapTableSize:  16 * 1024 * 1024,
	}
	info := db.NewTableInfo(meta)
	info.Stats = stats
	for i, col := range cols {
		cm := &db.TableColumnMeta{
			TableSchema:     "app",
			TableName:       table,
			Name:            col,
			NameL:           strings.ToLower(col),
			OrdinalPosition: uint64(i + 1),
			DataType:        "bigint",
			ColumnType:      "bigint(20)",
			IsNullable:      false,
			PrimaryKey:      col == "id",
		}
		meta.Columns = append(meta.Columns, cm)
		meta.ColumnMap.Set(cm.NameL, cm)
		cs := &db.ColumnStats{Name: col, DistinctCount: max(rows/10, 1)}
		stats.Columns = append(stats.Columns, cs)
		info.Columns = append(info.Columns, &db.TableColumnInfo{Meta: cm, Stats: cs})
	}
	pkMeta := &db.TableIndexMeta{
		Table: table,
		Name:  "PRIMARY",
		Columns: []*db.IndexColMeta{{
			IndexName:   "PRIMARY",
			ColumnName:  "id",
			ColumnNameL: "id",
			IsPrimary:   true,
			IsUnique:    true,
			SeqInIndex:  1,
			Cardinality: rows,
		}},
	}
	pkStats := &db.IndexStats{
		Name:                "PRIMARY",
		Columns:             []*db.IndexColumn{{Name: "id", Position: 1}},
		IsPrimary:           true,
		IsUnique:            true,
		Cardinality:         rows,
		PrefixCardinalities: []int64{rows},
		LeafPages:           max(rows/100, 1),
		IndexPages:          max(rows/100, 1),
		TreeHeight:          2,
	}
	meta.Indexes.Set("PRIMARY", pkMeta)
	stats.Indexes = []*db.IndexStats{pkStats}
	info.Indexes = []*db.TableIndexInfo{{Meta: pkMeta, Stats: pkStats}}
	return info
}

func TestSharedLogicalQueryConcurrentOptimizeIsRaceFree(t *testing.T) {
	sql := "SELECT a + b AS s FROM t1 WHERE EXISTS (SELECT 1 FROM t2 WHERE t2.id = t1.id) ORDER BY t1.id"
	stmt, err := parser.ParseOneStmt(sql)
	require.NoError(t, err)
	custom := parser.ConvertTiDBStmtToCustom(stmt)
	root, err := explain.NewVirtualTableBuilder().BuildVirtualTable(custom)
	require.NoError(t, err)
	query, err := BuildLogicalQuery(custom, root)
	require.NoError(t, err)

	switches := db.ParseOptimizerSwitch("semijoin=on,firstmatch=on,duplicateweedout=on,materialization=on,loosescan=on")
	t1Info := buildDeterminismTableInfo("t1", []string{"id", "a", "b"}, 10000, switches, 256*1024, 256*1024)
	t2Info := buildDeterminismTableInfo("t2", []string{"id", "v"}, 10000, switches, 256*1024, 256*1024)
	t1Key := relation.Key{Table: "t1"}
	t2Key := relation.Key{Table: "t2"}
	tableInfos := map[relation.Key]*db.TableInfo{
		t1Key: t1Info,
		t2Key: t2Info,
	}
	opts := RecommendationOptimizeOptions()

	const workers = 8
	const iters = 25
	var wg sync.WaitGroup
	errs := make(chan error, workers*iters)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				backend := NewInternalWhatIfBackend(nil, tableInfos)
				design := NewPhysicalDesign(tableInfos)
				if (workerID+i)%2 == 1 {
					idx, err := t1Info.BuildVirtualIndex("t1", []string{"a", "b"}, false)
					if err != nil {
						errs <- err
						return
					}
					design.Tables[t1Key].AddedIndexes = append(design.Tables[t1Key].AddedIndexes, idx)
				}
				plan, err := backend.Optimize(context.Background(), query, design, opts)
				if err != nil {
					errs <- err
					return
				}
				if plan == nil || !plan.Valid {
					errs <- context.Canceled
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
}

func TestExpressionContainsSubqueryReadOnlyVariants(t *testing.T) {
	cases := []struct {
		name string
		sql  string
		want bool
	}{
		{
			name: "plain_binary_arithmetic_counterexample",
			sql:  "SELECT a + b AS s FROM t1 ORDER BY s",
			want: false,
		},
		{
			name: "binary_with_scalar_subquery",
			sql:  "SELECT a + (SELECT MAX(v) FROM t2 WHERE t2.id = t1.id) AS s FROM t1 ORDER BY s",
			want: true,
		},
		{
			name: "func_call_wrapping_subquery",
			sql:  "SELECT COALESCE((SELECT MIN(v) FROM t2 WHERE t2.id = t1.id), 0) AS s FROM t1 ORDER BY s",
			want: true,
		},
		{
			name: "case_when_subquery",
			sql:  "SELECT CASE WHEN a > 0 THEN (SELECT COUNT(*) FROM t2 WHERE t2.id = t1.id) ELSE 0 END AS s FROM t1 ORDER BY s",
			want: true,
		},
		{
			name: "exists_in_select_list",
			sql:  "SELECT EXISTS (SELECT 1 FROM t2 WHERE t2.id = t1.id) AS s FROM t1 ORDER BY s",
			want: true,
		},
		{
			name: "in_subquery_in_select_list",
			sql:  "SELECT (a IN (SELECT id FROM t2)) AS s FROM t1 ORDER BY s",
			want: true,
		},
		{
			name: "between_with_subquery",
			sql:  "SELECT (a BETWEEN 1 AND (SELECT MAX(id) FROM t2)) AS s FROM t1 ORDER BY s",
			want: true,
		},
		{
			name: "cast_wrapping_subquery",
			sql:  "SELECT CAST((SELECT MAX(v) FROM t2) AS SIGNED) AS s FROM t1 ORDER BY s",
			want: true,
		},
		{
			name: "window_function_without_subquery_counterexample",
			sql:  "SELECT SUM(a + b) OVER (PARTITION BY a ORDER BY b) AS s FROM t1 ORDER BY s",
			want: false,
		},
		{
			name: "window_function_with_subquery_arg",
			sql:  "SELECT SUM(a + (SELECT MAX(v) FROM t2)) OVER (PARTITION BY a ORDER BY b) AS s FROM t1 ORDER BY s",
			want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stmt, err := parser.ParseOneStmt(tc.sql)
			require.NoError(t, err)
			custom := parser.ConvertTiDBStmtToCustom(stmt)
			require.Equal(t, tc.want, orderByUsesSelectSubqueryAlias(custom))
			selectStmt := custom.(*parser.SelectStmt)
			require.Equal(t, tc.want, expressionContainsSubquery(selectStmt.Fields.Fields[0].Expr))
		})
	}
}

func TestBuildLogicalQueryCTEsAndWeedoutFingerprintDeterministic(t *testing.T) {
	cteSQLs := []struct {
		name      string
		sql       string
		wantNames []string
	}{
		{
			name: "two_ctes_join",
			sql: `WITH
				z_exists AS (SELECT t1.id FROM t1 WHERE EXISTS (SELECT 1 FROM t2 WHERE t2.id = t1.id)),
				a_in AS (SELECT t3.id FROM t3 WHERE t3.id IN (SELECT t2.id FROM t2))
			SELECT z_exists.id FROM z_exists JOIN a_in ON z_exists.id = a_in.id`,
			wantNames: []string{"a_in", "z_exists"},
		},
		{
			name: "derived_with_two_ctes",
			sql: `WITH
				z_exists AS (SELECT t1.id FROM t1 WHERE EXISTS (SELECT 1 FROM t2 WHERE t2.id = t1.id)),
				a_in AS (SELECT t3.id FROM t3 WHERE t3.id IN (SELECT t2.id FROM t2))
			SELECT z_exists.id
			FROM z_exists
			JOIN a_in ON z_exists.id = a_in.id
			JOIN (SELECT id FROM t1) d ON d.id = z_exists.id`,
			wantNames: []string{"a_in", "z_exists"},
		},
	}

	switches := db.ParseOptimizerSwitch("semijoin=on,duplicateweedout=on,materialization=on")
	tableInfos := map[relation.Key]*db.TableInfo{
		{Table: "t1"}: buildDeterminismTableInfo("t1", []string{"id", "a"}, 10000, switches, 256*1024, 256*1024),
		{Table: "t2"}: buildDeterminismTableInfo("t2", []string{"id", "v"}, 10000, switches, 256*1024, 256*1024),
		{Table: "t3"}: buildDeterminismTableInfo("t3", []string{"id", "v"}, 10000, switches, 256*1024, 256*1024),
	}
	backend := NewInternalWhatIfBackend(nil, tableInfos)
	design := NewPhysicalDesign(tableInfos)

	for _, tc := range cteSQLs {
		t.Run(tc.name, func(t *testing.T) {
			var baselineFP string
			for iter := 0; iter < 50; iter++ {
				stmt, err := parser.ParseOneStmt(tc.sql)
				require.NoError(t, err)
				custom := parser.ConvertTiDBStmtToCustom(stmt)
				root, err := explain.NewVirtualTableBuilder().BuildVirtualTable(custom)
				require.NoError(t, err)
				query, err := BuildLogicalQuery(custom, root)
				require.NoError(t, err)

				gotNames := make([]string, len(query.CTEs))
				for i, cte := range query.CTEs {
					gotNames[i] = cte.Name
				}
				require.Equal(t, tc.wantNames, gotNames, "iter %d", iter)

				fp := backend.weedoutInputFingerprint(query, design)
				require.NotEmpty(t, fp)
				if iter == 0 {
					baselineFP = fp
				} else {
					require.Equal(t, baselineFP, fp, "iter %d", iter)
				}
			}
		})
	}

	// Direct LogicalQuery with reversed CTEs slice (unreferenced in Tables) must
	// still produce an identical weedoutInputFingerprint.
	stmtExists, err := parser.ParseOneStmt("SELECT t1.id FROM t1 WHERE EXISTS (SELECT 1 FROM t2 WHERE t2.id = t1.id)")
	require.NoError(t, err)
	customExists := parser.ConvertTiDBStmtToCustom(stmtExists)
	rootExists, err := explain.NewVirtualTableBuilder().BuildVirtualTable(customExists)
	require.NoError(t, err)
	qExists, err := BuildLogicalQuery(customExists, rootExists)
	require.NoError(t, err)

	stmtIn, err := parser.ParseOneStmt("SELECT t3.id FROM t3 WHERE t3.id IN (SELECT t2.id FROM t2)")
	require.NoError(t, err)
	customIn := parser.ConvertTiDBStmtToCustom(stmtIn)
	rootIn, err := explain.NewVirtualTableBuilder().BuildVirtualTable(customIn)
	require.NoError(t, err)
	qIn, err := BuildLogicalQuery(customIn, rootIn)
	require.NoError(t, err)

	qForward := &LogicalQuery{CTEs: []*LogicalCTE{{Name: "a_in", Definition: qIn}, {Name: "z_exists", Definition: qExists}}}
	qReversed := &LogicalQuery{CTEs: []*LogicalCTE{{Name: "z_exists", Definition: qExists}, {Name: "a_in", Definition: qIn}}}
	fpForward := backend.weedoutInputFingerprint(qForward, design)
	fpReversed := backend.weedoutInputFingerprint(qReversed, design)
	require.NotEmpty(t, fpForward)
	require.Equal(t, fpForward, fpReversed)
}

func TestApplyOptimizerSwitchesDeterministicOrder(t *testing.T) {
	swOn := &db.OptimizerSwitches{BatchedKeyAccess: true, MRR: true}
	swOff := &db.OptimizerSwitches{BatchedKeyAccess: false, MRR: false}

	t.Run("picks_first_sorted_relation_with_switches", func(t *testing.T) {
		infos := map[relation.Key]*db.TableInfo{
			{Database: "app", Table: "orders"}:    buildDeterminismTableInfo("orders", []string{"id"}, 1000, swOff, 512*1024, 128*1024),
			{Database: "app", Table: "customers"}: buildDeterminismTableInfo("customers", []string{"id"}, 1000, swOn, 1024*1024, 256*1024),
			{Database: "app", Table: "users"}:     buildDeterminismTableInfo("users", []string{"id"}, 1000, swOff, 64*1024, 64*1024),
		}
		backend := NewInternalWhatIfBackend(nil, infos)
		for iter := 0; iter < 50; iter++ {
			got := backend.applyOptimizerSwitches(OptimizeOptions{})
			require.False(t, got.DisableBKA, "iter %d", iter)
			require.False(t, got.DisableMRR, "iter %d", iter)
			require.Equal(t, int64(1024*1024), got.BKAJoinBufferBytes, "iter %d", iter)
			require.Equal(t, int64(256*1024), got.MRRBufferBytes, "iter %d", iter)
		}
	})

	t.Run("skips_nil_switches_on_earlier_sorted_relation", func(t *testing.T) {
		infos := map[relation.Key]*db.TableInfo{
			{Database: "app", Table: "alpha"}: buildDeterminismTableInfo("alpha", []string{"id"}, 1000, nil, 0, 0),
			{Database: "app", Table: "beta"}:  buildDeterminismTableInfo("beta", []string{"id"}, 1000, swOff, 512*1024, 128*1024),
			{Database: "app", Table: "gamma"}: buildDeterminismTableInfo("gamma", []string{"id"}, 1000, swOn, 2048*1024, 512*1024),
		}
		backend := NewInternalWhatIfBackend(nil, infos)
		for iter := 0; iter < 50; iter++ {
			got := backend.applyOptimizerSwitches(OptimizeOptions{})
			require.True(t, got.DisableBKA, "iter %d", iter)
			require.True(t, got.DisableMRR, "iter %d", iter)
			require.Equal(t, int64(512*1024), got.BKAJoinBufferBytes, "iter %d", iter)
			require.Equal(t, int64(128*1024), got.MRRBufferBytes, "iter %d", iter)
		}
	})
}
