//go:build postgresql_integration

package postgresql

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgnative "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/cost/native_hypopg"
)

func TestAgentHypoPGPredicateAttribution(t *testing.T) {
	const schema = "sql_gunyu_predicate_attribution"
	ctx, dsn, extension := setupAgentHypoPGLive(t, true, schema)
	agent := connectAgentHypoPGLive(t, ctx, dsn, HypoPGRequired)
	pool := agent.store.SQLDB()
	for _, sql := range []string{
		"CREATE TABLE " + schema + ".users (id int PRIMARY KEY, age int NOT NULL, kind int NOT NULL, payload text NOT NULL)",
		"INSERT INTO " + schema + ".users SELECT g,g,g%7,repeat('p',96) FROM generate_series(1,24000) g",
		"CREATE INDEX idx_users_age ON " + schema + ".users(age)",
		"VACUUM (ANALYZE) " + schema + ".users",
	} {
		if _, err := pool.ExecContext(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		check, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var indexes string
		err := pool.QueryRowContext(check, `SELECT string_agg(indexname,',' ORDER BY indexname) FROM pg_catalog.pg_indexes WHERE schemaname=$1`, schema).Scan(&indexes)
		if err != nil || indexes != "idx_users_age,users_pkey" {
			t.Errorf("physical index residue: %q err=%v", indexes, err)
		}
	})
	table := schema + ".users"
	for _, tc := range []struct {
		name, sql string
		aliases   []string
		scans     int
	}{
		{"self_join_one_expression", "SELECT a.payload,b.payload FROM " + table + " a JOIN " + table + " b ON abs(b.age)=a.age", []string{"b"}, 1},
		{"self_join_both_operands", "SELECT a.payload,b.payload FROM " + table + " a JOIN " + table + " b ON abs(a.age)=abs(b.age)", []string{"a", "b"}, 0},
		{"or_branch_keeps_scan", "SELECT b.payload FROM " + table + " b WHERE abs(b.age)=1 OR b.kind=2", []string{"b"}, 1},
		{"served_same_key_keeps_syntax", "SELECT b.payload FROM " + table + " b WHERE abs(b.age)=1 AND b.age>0", nil, 1},
		{"ambiguous_set_alias", "SELECT b.payload FROM " + table + " b WHERE abs(b.age)=1 UNION ALL SELECT b.payload FROM " + table + " b WHERE abs(b.age)=2", nil, 2},
		{"shadowed_alias", "SELECT b.payload,(SELECT sum(length(b.payload)) FROM " + table + " b WHERE abs(b.age)=2) FROM " + table + " b WHERE abs(b.age)=1", nil, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, lang := range []string{"en", "zh-CN"} {
				factory := &pgCandidatePlanObserver{Factory: pgnative.NewSQLFactory(pool)}
				agent.hypoPGProvider = pgnative.NewProvider(factory)
				pid := agentHypoPGLivePID(t, ctx, pool)
				report, err := agent.Analyze(ctx, tc.sql, analysis.WithLanguage(lang))
				if err != nil {
					t.Fatal(err)
				}
				assertAgentHypoPGLiveClean(t, ctx, pool, extension.Schema, pid)
				data, err := json.Marshal(report)
				if err != nil {
					t.Fatal(err)
				}
				var decoded analysis.AnalyzeResult
				if err := json.Unmarshal(data, &decoded); err != nil {
					t.Fatal(err)
				}
				if err := decoded.ValidateResult(); err != nil {
					t.Fatal(err)
				}
				got := map[string]bool{}
				scans := 0
				expressions := 0
				for _, issue := range decoded.Issues {
					if issue.Rule == "PG.SEQUENTIAL_SCAN" {
						scans++
					}
					if issue.Rule != "PG.PREDICATE_EXPRESSION" {
						continue
					}
					expressions++
					if len(issue.Targets) != 1 || len(issue.Targets[0].PredicateSources) == 0 {
						t.Fatalf("missing predicate provenance: %+v", issue)
					}
					target := issue.Targets[0]
					for _, source := range target.PredicateSources {
						if source.QueryBlockID == "" || !strings.Contains(tc.sql[source.Location.StartOffset:source.Location.EndOffset], ".age") {
							t.Fatalf("source=%+v", source)
						}
					}
					if issue.Description.Ref.ID != "PGPredicateObservedScanDescription" {
						if target.PlanPath != "" {
							t.Fatalf("ambiguous predicate borrowed a plan path: %+v", issue)
						}
						continue
					}
					got[target.Alias] = true
					if issue.Source != analysis.IssueSourceCombined || target.PlanPath == "" || issue.Description.Ref.Args["Index"] != "idx_users_age" {
						t.Fatalf("wrong blocked-index attribution: %+v", issue)
					}
					found := false
					for _, access := range decoded.Assessment.NativePlan.Accesses {
						if access.PlanPath == target.PlanPath && access.RelationLabel == target.Alias && access.NativeMethod == "Seq Scan" {
							found = true
						}
					}
					if !found {
						t.Fatalf("no native scan for target: %+v", target)
					}
					if lang == "zh-CN" && !strings.Contains(issue.Description.Text, "表达式") {
						t.Fatal("request language was ignored")
					}
				}
				if expressions == 0 || scans != tc.scans || len(got) != len(tc.aliases) {
					t.Fatalf("expressions=%d explained=%v scans=%d want aliases=%v scans=%d native=%+v", expressions, got, scans, tc.aliases, tc.scans, decoded.Assessment.NativePlan)
				}
				for _, alias := range tc.aliases {
					if !got[alias] {
						t.Fatalf("missing alias %s", alias)
					}
				}
				wantPlans, wantCreates := 0, 0
				switch tc.name {
				case "or_branch_keeps_scan":
					wantPlans, wantCreates = 3, 2
				case "served_same_key_keeps_syntax":
					wantPlans, wantCreates = 2, 1
				}
				if len(factory.plans) != wantPlans || len(factory.indexNames) != wantCreates {
					t.Fatalf("unexpected HypoPG requests: plans=%d creates=%d", len(factory.plans), len(factory.indexNames))
				}
				t.Logf("%s: HypoPG_EXPLAIN=%d hypothetical_creates=%d expressions=%d scans=%d", lang, len(factory.plans), len(factory.indexNames), expressions, scans)
			}
		})
	}
	t.Run("candidate_three_predicate_branches", func(t *testing.T) {
		query := "SELECT b.kind FROM " + table + " b WHERE b.kind=1 OR b.kind=2 OR b.kind=3"
		factory := &pgCandidatePlanObserver{Factory: pgnative.NewSQLFactory(pool)}
		agent.hypoPGProvider = pgnative.NewProvider(factory)
		pid := agentHypoPGLivePID(t, ctx, pool)
		report, err := agent.Analyze(ctx, query)
		if err != nil {
			t.Fatal(err)
		}
		assertAgentHypoPGLiveClean(t, ctx, pool, extension.Schema, pid)
		wire, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		var restored analysis.AnalyzeResult
		if err := json.Unmarshal(wire, &restored); err != nil {
			t.Fatal(err)
		}
		if err := restored.ValidateResult(); err != nil {
			t.Fatal(err)
		}
		report = &restored
		if len(factory.plans) != 2 || len(factory.indexNames) != 1 {
			t.Fatalf("three branches must share one single evaluation: plans=%d creates=%d", len(factory.plans), len(factory.indexNames))
		}
		found := false
		for _, candidate := range report.Assessment.Candidates {
			if candidate.Kind != "INDEX" || len(candidate.Actions) != 1 || candidate.Actions[0].Index == nil || candidate.Actions[0].Index.Keys[0].Column != "kind" {
				continue
			}
			if len(candidate.Targets) != 1 || len(candidate.Targets[0].PredicateSources) != 3 {
				t.Fatalf("lost merged branches: %+v", candidate.Targets)
			}
			for i, source := range candidate.Targets[0].PredicateSources {
				if source.BranchOrdinal != i || query[source.Location.StartOffset:source.Location.EndOffset] != "b.kind" {
					t.Fatalf("branch=%+v", source)
				}
			}
			found = true
		}
		if !found {
			t.Fatal("missing kind candidate")
		}
	})
}
