//go:build postgresql_integration

package postgresql

import (
	"context"
	"database/sql"
	"testing"
	"time"

	pgtestenv "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestenv"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestPostgreSQLConnectedRequestIndexSelection(t *testing.T) {
	const schema = "sql_gunyu_request_selection"
	dsn, _ := pgtestenv.IntegrationDSN()
	if dsn == "" {
		t.Skipf("set %s for connected request selection", pgtestenv.IntegrationDSNEnv)
	}
	if err := pgtestenv.ValidateMutationTarget(dsn, schema, pgtestenv.AllowRemoteDDL()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	database, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open connected request selection database failed")
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error("close connected request selection database failed")
		}
	})
	var versionNum, existing int
	if err := database.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&versionNum); err != nil {
		t.Fatal("read connected request selection version failed")
	}
	if err := pgtestenv.ValidateServerMajor(versionNum / 10000); err != nil {
		t.Fatal(err)
	}
	if err := database.QueryRowContext(ctx, `SELECT count(*) FROM pg_catalog.pg_namespace WHERE nspname=$1`, schema).Scan(&existing); err != nil || existing != 0 {
		t.Fatal("connected request selection schema must be absent")
	}
	if _, err := database.ExecContext(ctx, `CREATE SCHEMA sql_gunyu_request_selection`); err != nil {
		t.Fatal("create connected request selection schema failed")
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		if _, err := database.ExecContext(cleanupCtx, `DROP SCHEMA sql_gunyu_request_selection CASCADE`); err != nil {
			t.Error("drop connected request selection schema failed")
		}
		var remaining int
		if err := database.QueryRowContext(cleanupCtx, `SELECT count(*) FROM pg_catalog.pg_namespace WHERE nspname=$1`, schema).Scan(&remaining); err != nil || remaining != 0 {
			t.Error("connected request selection leftover audit failed")
		}
	})
	for i, query := range []string{
		`CREATE TABLE sql_gunyu_request_selection.items (id integer PRIMARY KEY, city text COLLATE "C" NOT NULL, payload text NOT NULL)`,
		`INSERT INTO sql_gunyu_request_selection.items SELECT g, CASE WHEN g=42 THEN 'North' ELSE 'South' END, repeat('x',32) FROM generate_series(1,10000) g`,
		`ANALYZE sql_gunyu_request_selection.items`,
	} {
		if _, err := database.ExecContext(ctx, query); err != nil {
			t.Fatalf("connected request selection setup %d failed", i)
		}
	}
	var rows, matching int
	if err := database.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE city='North') FROM sql_gunyu_request_selection.items`).Scan(&rows, &matching); err != nil || rows != 10000 || matching != 1 {
		t.Fatalf("connected request selection seed rows=%d matches=%d", rows, matching)
	}
	for _, tc := range []struct {
		name      string
		selection []string
		disabled  bool
		index     bool
		star      bool
	}{
		{name: "default_positive", index: true, star: true},
		{name: "empty_selection", selection: []string{}},
		{name: "only_select_star", selection: []string{"PG.SELECT_STAR"}, star: true},
		{name: "disabled_index", disabled: true, star: true},
		{name: "explicit_index", selection: []string{"PG.INDEX_RECOMMENDATION"}, index: true},
		{name: "index_and_parent", selection: []string{"PG.INDEX_RECOMMENDATION", "PG.SELECT_STAR"}, index: true, star: true},
		{name: "explicit_disabled_index", selection: []string{"PG.INDEX_RECOMMENDATION"}, disabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := testAgentConfigWithOptimization(HypoPGRequired)
			config.RulePolicy.DisabledRules["PG.INDEX_RECOMMENDATION"] = tc.disabled
			agent, err := NewAnalysisAgent(ctx, dsn, WithAgentConfig(config))
			if err != nil {
				t.Fatal("create connected request selection agent failed")
			}
			t.Cleanup(agent.Close)
			calls := 0
			report, err := agent.Analyze(ctx, `SELECT * FROM sql_gunyu_request_selection.items WHERE city='North'`, func(request *analysis.RequestOptions) {
				calls++
				request.RuleNames = tc.selection
			})
			if err != nil {
				t.Fatalf("connected selection failed: %v", err)
			}
			if calls != 1 || report.Assessment.NativePlan == nil || len(report.Tables) != 1 || report.Tables[0].Identity.Schema != schema || report.Tables[0].Identity.Name != "items" || report.Tables[0].Statistics.EstimatedRows.Value == nil || *report.Tables[0].Statistics.EstimatedRows.Value != 10000 {
				t.Fatal("selection lost baseline native/table evidence or reevaluated the request")
			}
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			star, index, candidates := 0, 0, 0
			for _, issue := range report.Issues {
				if issue.Rule == "PG.SELECT_STAR" {
					star++
				}
				for _, suggestion := range issue.Suggestions {
					if suggestion.Type == analysis.SuggestionIndex {
						index++
					}
				}
			}
			for _, candidate := range report.Assessment.Candidates {
				if candidate.Kind == "INDEX" {
					candidates++
				}
			}
			if (star == 1) != tc.star || (index > 0) != tc.index || (candidates > 0) != tc.index || (len(report.Assessment.Evaluations) > 0) != tc.index {
				t.Fatalf("star=%d index_advice=%d index_candidates=%d evaluations=%d expected index=%t star=%t", star, index, candidates, len(report.Assessment.Evaluations), tc.index, tc.star)
			}
			if tc.index {
				evaluation := report.Assessment.Evaluations[0]
				if evaluation.Candidate == nil || evaluation.Candidate.Context.Provider != analysis.CostProviderPostgreSQLNativeHypoPG || len(evaluation.Candidate.UsedActionIDs) != 1 {
					t.Fatalf("enabled index selection did not reach HypoPG adoption: %+v", evaluation)
				}
			}
			if tc.selection != nil && len(tc.selection) == 0 && len(report.Issues) != 0 {
				t.Fatalf("empty selection created %d findings", len(report.Issues))
			}
		})
	}
}
