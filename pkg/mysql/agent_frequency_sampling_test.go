package mysql

import (
	"context"
	"database/sql/driver"
	"slices"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/mysqlfixture"
)

const sq09SampleWindows = 20

func TestAgentSQ09BUsesOrdinaryWindowsWhenValuesAreMissing(t *testing.T) {
	s := indexmatrix.Select(t, "SQ09-B", true)[0]
	infos := indexmatrix.Infos(s)
	for _, info := range infos {
		info.Stats.MySQLVersion = util.ParseVersion("5.7.44")
		info.Stats.Histograms = nil
	}
	io := mysqlfixture.NewIO(t)
	expectIndexReviewExplain(t, io, s, infos, "5.7.44")
	io.Mock.ExpectQuery("SELECT CATALOG_NAME, SCHEMA_NAME, DEFAULT_CHARACTER_SET_NAME, DEFAULT_COLLATION_NAME, SQL_PATH FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?").
		WithArgs(indexmatrix.Database).WillReturnRows(sqlmock.NewRows([]string{"catalog_name", "schema_name", "default_character_set_name", "default_collation_name", "sql_path"}).
		AddRow("def", indexmatrix.Database, "utf8mb4", "utf8mb4_bin", nil)).RowsWillBeClosed()

	cache := db.NewTableInfoLayeredCache(nil)
	t.Cleanup(cache.Close)
	for _, info := range infos {
		switch info.Meta.Name {
		case "orders", "order_items":
			base := *info
			base.Stats = nil
			cache.SetTableInfo(info.Meta.Schema, info.Meta.Name, &base)
			expectSQ09Miss(io.Mock, info)
		default:
			cache.SetTableInfo(info.Meta.Schema, info.Meta.Name, info)
		}
	}
	coldEval := checkSQ09MissingFrequencyEvaluation(t, s, analyzeSQ09Sampling(t, io, s, cache))
	for _, table := range []string{"orders", "order_items"} {
		info, ok := cache.GetTableInfo(indexmatrix.Database, table)
		require.True(t, ok)
		require.NotNil(t, info.Stats)
		require.Len(t, info.Stats.PageSamples, sq09SampleWindows, table)
	}

	warm := mysqlfixture.NewIO(t)
	expectIndexReviewExplain(t, warm, s, infos, "5.7.44")
	warmEval := checkSQ09MissingFrequencyEvaluation(t, s, analyzeSQ09Sampling(t, warm, s, cache))
	require.Equal(t, coldEval.Baseline.Context.StatisticsIdentity, warmEval.Baseline.Context.StatisticsIdentity)
	require.Equal(t, coldEval.Baseline.Plan.Summary, warmEval.Baseline.Plan.Summary)
	require.Equal(t, coldEval.Candidate.Plan.Summary, warmEval.Candidate.Plan.Summary)
}

func analyzeSQ09Sampling(t *testing.T, io *mysqlfixture.IO, s indexmatrix.Scenario, cache *db.TableInfoLayeredCache) *analysis.AnalyzeResult {
	t.Helper()
	catalog, err := buildLocaleCatalog(nil)
	require.NoError(t, err)
	agent := &Agent{opts: &agentOptions{language: "en", schema: indexmatrix.Database}, db: io.DB,
		optimizer: optimizer.NewOptimizer(), catalog: catalog, defaultDatabase: indexmatrix.Database,
		canonicalizer: relation.MustCanonicalizer(1), canonicalizerSet: true, tableCache: cache}
	agent.initializeServerVersion(context.Background())
	report, err := agent.Analyze(context.Background(), s.SQL, analysis.WithDiagnosticDetails(true),
		analysis.WithOptimizationTrace(true))
	require.NoError(t, io.Verify(), "sampling I/O (%d calls)", io.Calls())
	require.NoError(t, err)
	require.NotNil(t, report)
	require.NoError(t, mysqlfixture.CheckPublicReferences(report))
	return report
}

func checkSQ09MissingFrequencyEvaluation(t *testing.T, s indexmatrix.Scenario, report *analysis.AnalyzeResult) *analysis.EvaluationReport {
	t.Helper()
	var orderAction string
	var evaluation *analysis.EvaluationReport
	for _, candidate := range report.Assessment.Candidates {
		for _, action := range candidate.Actions {
			if action.Index == nil || reviewReportTable(report, action.Target) != "orders" ||
				!reviewHasKey(action.Index, s.Keys[0].Columns...) {
				continue
			}
			e := independentMatrixEvaluation(report, &candidate, action.ID)
			require.NotNil(t, e, "the order action retains an independent comparison")
			require.NotNil(t, e.Comparison)
			require.NotNil(t, e.Baseline)
			require.NotNil(t, e.Candidate)
			require.NotNil(t, e.Baseline.Plan)
			require.NotNil(t, e.Candidate.Plan)
			require.Equal(t, "COMPARABLE", e.Comparison.Status)
			require.Equal(t, e.Baseline.Context.StatisticsIdentity, e.Candidate.Context.StatisticsIdentity)
			before, after := e.Baseline.Plan.Summary, e.Candidate.Plan.Summary
			require.NotNil(t, after.OutputRows)
			require.NotNil(t, before.RowsExamined)
			require.NotNil(t, after.RowsExamined)
			require.Equal(t, before.OutputRows, after.OutputRows)
			require.Equal(t, 50.0, *after.OutputRows)
			require.Equal(t, "EVALUATED_IMPROVED", e.Decision.ReasonCode)
			require.Equal(t, before.RowsExamined, after.RowsExamined)
			require.Less(t, after.TotalCost, before.TotalCost)
			// MySQL 5.7 evaluates this EXISTS for each of the 1,004 outer
			// bindings. Each invocation scans 240,000 orders and pays for its
			// detail probes. Switching to a covering scan saves 9,877.75 per
			// invocation; the frozen input supplies no conditional probe sample.
			const bindings = 1004
			require.InDelta(t, bindings*(58000.0-48122.25), before.TotalCost-after.TotalCost, 1e-6)
			require.GreaterOrEqual(t, *before.RowsExamined, float64(bindings*240000))
			require.Greater(t, (before.TotalCost/after.TotalCost-1)*100, optimizer.DefaultOptimizationConfig().MinImprovementPercent)
			require.Equal(t, "ADVISORY_ONLY", candidate.FinalDecision.Outcome)
			require.Equal(t, "FIRST_MATCH_CONDITIONAL_PROBE_EVIDENCE_MISSING", candidate.FinalDecision.ReasonCode)
			require.True(t, slices.ContainsFunc(e.Limitations, func(n analysis.Notice) bool {
				return n.Code == "FIRST_MATCH_CONDITIONAL_PROBE_EVIDENCE_MISSING"
			}))
			// The full order scan is the only changed access. No sampled
			// tenant or SKU frequency establishes an ordered parameterized probe.
			for _, side := range []*analysis.EvaluationAlternative{e.Baseline, e.Candidate} {
				accesses := side.Plan.Accesses
				require.Len(t, accesses, 3)
				require.Equal(t, "customers", reviewReportTable(report, accesses[0].Target))
				require.Equal(t, "ref", accesses[0].Method)
				require.NotNil(t, accesses[0].RowsExamined)
				require.Equal(t, float64(bindings), *accesses[0].RowsExamined)
				require.Equal(t, []string{"existing_customer_tenant"}, accesses[0].UsedIndexes)
				require.Equal(t, "orders", reviewReportTable(report, accesses[1].Target))
				require.Equal(t, action.Target.QueryBlockID, accesses[1].Target.QueryBlockID)
				require.NotNil(t, accesses[1].RowsExamined)
				require.Equal(t, 240000.0, *accesses[1].RowsExamined)
				require.Equal(t, "order_items", reviewReportTable(report, accesses[2].Target))
				require.Equal(t, "ref", accesses[2].Method)
				require.Equal(t, []string{"existing_item_order_sku"}, accesses[2].UsedIndexes)
			}
			baseScan, candidateScan := e.Baseline.Plan.Accesses[1], e.Candidate.Plan.Accesses[1]
			require.Equal(t, "ALL", baseScan.Method)
			require.Empty(t, baseScan.UsedIndexes)
			require.Equal(t, "index", candidateScan.Method)
			require.Equal(t, []string{"idx_orders_" + strings.Join(s.Keys[0].Columns, "_")}, candidateScan.UsedIndexes)
			t.Logf("order action model comparison %s: cost %.2f → %.2f, examined %.0f → %.0f, output %.0f",
				e.Decision.ReasonCode, before.TotalCost, after.TotalCost, *before.RowsExamined, *after.RowsExamined, *after.OutputRows)
			orderAction, evaluation = action.ID, e
		}
	}
	require.NotEmpty(t, orderAction)
	require.NotEmpty(t, report.Recommendations)
	var foundOrder bool
	for _, rec := range report.Recommendations {
		require.Equal(t, "ADVISE", rec.Decision.Outcome)
		require.Equal(t, "FIRST_MATCH_CONDITIONAL_PROBE_EVIDENCE_MISSING", rec.Decision.Code)
		require.Equal(t, "QUALITATIVE", rec.Benefit.Status)
		require.Empty(t, rec.Benefit.Assessments)
		for _, action := range rec.Actions {
			require.Equal(t, "ADVISORY_ONLY", action.Execution.Availability)
			require.Empty(t, action.Execution.SQL)
			require.Nil(t, action.Statement)
			foundOrder = foundOrder || action.ID == orderAction
		}
	}
	require.True(t, foundOrder, "the independently evaluated order index remains available for review")
	for _, issue := range report.Issues {
		require.NotEqual(t, string(optimizer.IssueIndexDesignImprovement), issue.Code)
	}
	return evaluation
}

func expectSQ09Miss(mock sqlmock.Sqlmock, info *db.TableInfo) {
	table := "`" + info.Meta.Schema + "`.`" + info.Meta.Name + "`"
	mock.ExpectQuery("SELECT MIN(`id`) as min_val, MAX(`id`) as max_val FROM " + table).
		WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(1, info.Meta.Rows)).RowsWillBeClosed()
	names := info.GetColumnNames()
	for page := 0; page < sq09SampleWindows; page++ {
		rows := sqlmock.NewRows(names)
		// Twenty windows of 501 rows stay within the 20,000-row sample cache limit.
		for i := 0; i < 501; i++ {
			row := make([]driver.Value, len(names))
			id := int64(page*1000+i)%info.Meta.Rows + 1
			for c, name := range names {
				switch name {
				case "id":
					row[c] = id
				case "order_id":
					row[c] = (id + 1) / 2
				case "customer_id":
					row[c] = int64(1 + (id-1)%10000)
				case "tenant_id":
					row[c] = int64(1002 + i%50)
				case "status":
					row[c] = "PAID"
					if i%12 == 0 {
						row[c] = "UNPAID"
					}
				case "sku_id":
					row[c] = int64(9002 + i%300)
				default:
					row[c] = int64(1)
				}
			}
			rows.AddRow(row...)
		}
		mock.ExpectQuery("SELECT * FROM "+table+" WHERE `id` >= ? AND `id` <= ? LIMIT ?").
			WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), 1000).WillReturnRows(rows).RowsWillBeClosed()
	}
	mock.ExpectQuery("SELECT @@innodb_buffer_pool_size").WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(134217728)).RowsWillBeClosed()
	mock.ExpectQuery("SELECT @@join_buffer_size AS join_buffer_size, @@read_rnd_buffer_size AS read_rnd_buffer_size").
		WillReturnRows(sqlmock.NewRows([]string{"join_buffer_size", "read_rnd_buffer_size"}).AddRow(262144, 262144)).RowsWillBeClosed()
	mock.ExpectQuery("SELECT @@eq_range_index_dive_limit").WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(200)).RowsWillBeClosed()
	mock.ExpectQuery("SELECT @@optimizer_switch AS optimizer_switch, @@SESSION.max_heap_table_size AS max_heap_table_size").WillReturnRows(sqlmock.NewRows([]string{"optimizer_switch", "max_heap_table_size"}).AddRow("use_index_extensions=on", 16777216)).RowsWillBeClosed()
}
