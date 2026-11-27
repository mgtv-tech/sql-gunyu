//go:build postgresql_integration

package postgresql

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgnative "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/cost/native_hypopg"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestAgentHypoPGComplexIndexCandidates(t *testing.T) {
	const schema = "sql_gunyu_index_complex"
	const other = "sql_gunyu_index_complex_other"
	ctx, dsn, extension := setupAgentHypoPGLive(t, true, schema, other)
	agent := connectAgentHypoPGLive(t, ctx, dsn, HypoPGRequired)
	pool := agent.store.SQLDB()
	const entries = schema + ".entries"
	const budget = schema + ".budget"
	keyNames := []string{"k01", "k02", "k03", "k04", "k05", "k06", "k07", "k08", "k09"}
	for _, sql := range []string{
		"CREATE TABLE " + entries + " (id bigint, bucket bigint, payload text)",
		"INSERT INTO " + entries + " SELECT g, g%113, repeat('x',96) FROM generate_series(1,24000) g",
		"VACUUM (ANALYZE) " + entries,
		"CREATE TABLE " + budget + " (" + strings.Join(keyNames, " int, ") + " int)",
		"INSERT INTO " + budget + " SELECT g,g,g,g,g,g,g,g,g FROM generate_series(1,2000) g",
		"ANALYZE " + budget,
	} {
		if _, err := pool.ExecContext(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		check, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var count int
		err := pool.QueryRowContext(check, "SELECT count(*) FROM pg_catalog.pg_indexes WHERE schemaname IN ($1,$2)", schema, other).Scan(&count)
		if err != nil || count != 0 {
			t.Errorf("physical index residue: count=%d err=%v", count, err)
		}
	})
	analyze := func(t *testing.T, sql string) (*analysis.AnalyzeResult, *pgCandidatePlanObserver) {
		t.Helper()
		observer := &pgCandidatePlanObserver{Factory: pgnative.NewSQLFactory(pool)}
		original := agent.hypoPGProvider
		agent.hypoPGProvider = pgnative.NewProvider(observer)
		defer func() { agent.hypoPGProvider = original }()
		pid := agentHypoPGLivePID(t, ctx, pool)
		report, err := agent.Analyze(ctx, sql)
		if err != nil {
			t.Fatal(err)
		}
		assertAgentHypoPGLiveClean(t, ctx, pool, extension.Schema, pid)
		encoded, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		var decoded analysis.AnalyzeResult
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatal(err)
		}
		if err := decoded.ValidateResult(); err != nil {
			t.Fatal(err)
		}
		baseline := decoded.Assessment.NativePlan
		if baseline == nil || baseline.Summary.TotalCost == nil || *baseline.Summary.TotalCost <= 0 {
			t.Fatal("original SQL lost its native planning evidence")
		}
		requirePgObservedCandidatePlans(t, &decoded, observer)
		return &decoded, observer
	}

	type design struct {
		schema, table, key, alias string
		include, consumers        []string
	}
	for _, tc := range []struct {
		name           string
		queries        []string
		designs        []design
		pairs          int
		adoptedSingles bool
	}{
		{
			name: "simple_cte_retains_the_direct_design",
			queries: []string{
				"SELECT i.id FROM " + entries + " i WHERE i.id=4242",
				"WITH c AS (SELECT i.id,i.payload FROM " + entries + " i WHERE i.id=4243) SELECT c.id FROM c",
			},
			designs:        []design{{schema, "entries", "id", "i", nil, nil}},
			adoptedSingles: true,
		},
		{
			name: "cte_consumers_keep_different_leading_keys",
			queries: []string{"WITH c AS NOT MATERIALIZED (SELECT e.id,e.bucket,e.payload FROM " + entries + " e) " +
				"SELECT (SELECT l.payload FROM c l WHERE l.id=4242 LIMIT 1),(SELECT r.bucket FROM c r WHERE r.bucket=42 LIMIT 1)"},
			designs: []design{
				{schema, "entries", "id", "e", nil, []string{"l"}},
				{schema, "entries", "id", "e", []string{"payload"}, []string{"l"}},
				{schema, "entries", "bucket", "e", nil, []string{"r"}},
			},
			pairs: 2,
		},
		{
			name: "duplicate_cte_design_submitted_once",
			queries: []string{"WITH c AS NOT MATERIALIZED (SELECT e.id,e.payload FROM " + entries + " e) " +
				"SELECT l.id FROM c l WHERE l.id=4242 UNION ALL SELECT r.id FROM c r WHERE r.id=4243"},
			designs:        []design{{schema, "entries", "id", "e", nil, []string{"l", "r"}}},
			adoptedSingles: true,
		},
		{
			name:    "derived_projection_keeps_covering_layout",
			queries: []string{"SELECT d.payload FROM (SELECT e.id AS item_id,e.payload FROM " + entries + " e) d WHERE d.item_id=4242"},
			designs: []design{
				{schema, "entries", "id", "e", nil, nil},
				{schema, "entries", "id", "e", []string{"payload"}, nil},
			},
			adoptedSingles: true,
		},
		{
			name: "same_table_union_branches_and_permutations",
			queries: []string{
				"SELECT a.id FROM " + entries + " a WHERE a.id=4242 UNION ALL SELECT b.id FROM " + entries + " b WHERE b.bucket=42",
				"SELECT b.id FROM " + entries + " b WHERE b.bucket=47 UNION ALL SELECT a.id FROM " + entries + " a WHERE a.id=4247",
			},
			designs: []design{
				{schema, "entries", "id", "a", nil, nil},
				{schema, "entries", "bucket", "b", nil, nil},
				{schema, "entries", "bucket", "b", []string{"id"}, nil},
			},
			pairs:          2,
			adoptedSingles: true,
		},
		{
			name:    "same_name_in_distinct_schemas",
			queries: []string{"SELECT l.id FROM " + schema + ".items l WHERE l.id=4242 UNION ALL SELECT r.id FROM " + other + ".items r WHERE r.id=3"},
			designs: []design{{schema, "items", "id", "l", nil, nil}, {other, "items", "id", "r", nil, nil}},
			pairs:   1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var firstNames []string
			for _, sql := range tc.queries {
				report, native := analyze(t, sql)
				singles := len(tc.designs)
				indexCount := countPgIndexCandidates(report)
				if report.Execution.Stages[5].Status != analysis.ExecutionStatusCompleted ||
					indexCount != singles || len(report.Assessment.Evaluations) != singles+tc.pairs ||
					len(native.plans) != 1+singles+tc.pairs || len(native.indexDDL) != singles+2*tc.pairs {
					t.Fatalf("unexpected search: stage=%+v index candidates=%d evaluations=%d explains=%d submissions=%d",
						report.Execution.Stages[5], indexCount, len(report.Assessment.Evaluations), len(native.plans), len(native.indexDDL))
				}
				var names []string
				for _, want := range tc.designs {
					action := requirePgIndexAction(t, report, want.schema, want.table, pgAscendingKeys(want.key), want.include)
					names = append(names, action.Index.Name)
					consumers := want.consumers
					if tc.name == "simple_cte_retains_the_direct_design" && strings.HasPrefix(sql, "WITH") {
						consumers = []string{"c"}
					}
					requirePgComplexSources(t, report, action, sql, want.alias, consumers)
					prefix := fmt.Sprintf(`CREATE INDEX "%s" ON "%s"."%s" `, action.Index.Name, want.schema, want.table)
					count := 0
					for _, ddl := range native.indexDDL[:singles] {
						if strings.HasPrefix(ddl, prefix) {
							count++
						}
					}
					if count != 1 {
						t.Fatalf("candidate %s had %d independent submissions", action.Index.Name, count)
					}
					if tc.adoptedSingles {
						root, nativeName := requirePgObservedSingle(t, report, native, action, singles)
						if tc.pairs == 0 && len(consumers) < 2 {
							requirePgHypotheticalAccess(t, root, want.alias, want.schema, want.table, nativeName)
						}
					}
				}
				for _, e := range report.Assessment.Evaluations {
					for _, access := range e.Candidate.NativeAccesses {
						switch tc.name {
						case "same_table_union_branches_and_permutations", "same_name_in_distinct_schemas":
							if access.Target.BindingStatus != "BOUND" || access.SetBranchQueryBlockID != access.Target.QueryBlockID ||
								!slices.Contains([]string{"qb:1", "qb:2"}, access.SetBranchQueryBlockID) {
								t.Fatalf("UNION access did not retain its proven branch: %+v", access)
							}
						}
					}
				}
				if tc.name == "same_name_in_distinct_schemas" {
					left := requirePgIndexAction(t, report, schema, "items", pgAscendingKeys("id"), nil)
					right := requirePgIndexAction(t, report, other, "items", pgAscendingKeys("id"), nil)
					for _, e := range report.Assessment.Evaluations {
						if len(e.Scenario.ActionIDs) == 2 {
							checkPgScenario(t, e, []string{left.ID, right.ID}, []string{left.ID})
						}
					}
				}
				if firstNames != nil && !slices.Equal(names, firstNames) {
					t.Fatalf("equivalent designs changed names from %v to %v", firstNames, names)
				}
				firstNames = names
			}
		})
	}

	t.Run("pruned_union_branch_does_not_resolve_duplicate_alias", func(t *testing.T) {
		query := "SELECT e.id FROM " + entries + " e WHERE false UNION ALL SELECT e.id FROM " + entries + " e WHERE e.id=4242"
		report, native := analyze(t, query)
		action := requirePgIndexAction(t, report, schema, "entries", pgAscendingKeys("id"), nil)
		if len(native.plans) != 2 || len(native.indexNames) != 1 || len(report.Assessment.Evaluations) != 1 {
			t.Fatalf("expected one submitted design after pruning: explains=%d submissions=%d", len(native.plans), len(native.indexNames))
		}
		var adopted int
		for _, access := range report.Assessment.Evaluations[0].Candidate.NativeAccesses {
			if access.ActionID == action.ID {
				adopted++
				if access.BindingReason != "AMBIGUOUS_SOURCE" || access.SetBranchQueryBlockID != "" || access.Target.ReferenceID != "" {
					t.Fatalf("pruned branch made duplicate alias appear bound: %+v", access)
				}
			}
		}
		if adopted != 1 {
			t.Fatalf("expected one adopted index node, got %d", adopted)
		}
	})

	t.Run("unproven_outer_keys_preserve_native_plan", func(t *testing.T) {
		for _, sql := range []string{
			"WITH c AS MATERIALIZED (SELECT e.id FROM " + entries + " e) SELECT c.id FROM c WHERE c.id=4242",
			"SELECT d.id FROM (SELECT e.id FROM " + entries + " e LIMIT 5) d WHERE d.id=4242",
			"SELECT d.id FROM (SELECT e.id FROM " + entries + " e GROUP BY e.id) d WHERE d.id=4242",
			"SELECT d.id FROM (SELECT e.id+1 AS id FROM " + entries + " e) d WHERE d.id=4242",
			"SELECT id FROM (SELECT e.id FROM " + entries + " e) d CROSS JOIN (SELECT 1 AS marker) x WHERE id=4242",
		} {
			report, native := analyze(t, sql)
			if report.Execution.Stages[5].ReasonCode != "NO_CANDIDATES" || countPgIndexCandidates(report) != 0 ||
				len(report.Assessment.Evaluations) != 0 || len(native.indexDDL) != 0 || len(native.plans) != 0 {
				t.Fatalf("unproven key for %s: candidates=%+v", sql, report.Assessment.Candidates)
			}
		}
	})

	t.Run("same_table_branch_budget", func(t *testing.T) {
		var branches []string
		for _, key := range keyNames {
			branches = append(branches, fmt.Sprintf("SELECT b.%s FROM %s b WHERE b.%s=42", key, budget, key))
		}
		query := strings.Join(branches, " UNION ALL ")
		report, native := analyze(t, query)
		stage := report.Execution.Stages[5]
		if stage.Status != analysis.ExecutionStatusPartial || stage.ReasonCode != "SEARCH_INCOMPLETE" ||
			len(report.Assessment.Candidates) != 9 || len(report.Assessment.Evaluations) != 10 ||
			len(native.plans) != 11 || len(native.indexDDL) != 12 {
			t.Fatalf("branch alternatives exceeded the budget: stage=%+v candidates=%d evaluations=%d explains=%d submissions=%d",
				stage, len(report.Assessment.Candidates), len(report.Assessment.Evaluations), len(native.plans), len(native.indexDDL))
		}
		var keys []string
		for _, c := range report.Assessment.Candidates {
			if len(c.Actions) != 1 || c.Actions[0].Index == nil || len(c.Actions[0].Index.Keys) != 1 || len(c.Actions[0].Index.Include) != 0 ||
				len(c.Targets) != 1 || c.Targets[0].Location == nil || c.Targets[0].ReferenceID == "" {
				t.Fatalf("lost an exact branch design or source: %+v", c)
			}
			key := c.Actions[0].Index.Keys[0].Column
			keys = append(keys, key)
			if c.Targets[0].Location.StartOffset != strings.Index(query, "FROM "+budget+" b WHERE b."+key)+len("FROM ") {
				t.Fatalf("key %s attached to the wrong branch: %+v", key, c.Targets[0])
			}
			if key == "k09" {
				if c.Disposition != "NOT_EVALUATED" || c.FinalDecision.ReasonCode != "SEARCH_INCOMPLETE" || len(c.EvaluationIDs) != 0 {
					t.Fatalf("omitted design lost its budget decision: %+v", c)
				}
			} else if c.Disposition != "ADVISORY_ONLY" || len(c.EvaluationIDs) == 0 {
				t.Fatalf("searched design lost its evaluation: %+v", c)
			}
		}
		slices.Sort(keys)
		if !slices.Equal(keys, keyNames) {
			t.Fatalf("wrong branch keys: %v", keys)
		}
	})
}

func countPgIndexCandidates(report *analysis.AnalyzeResult) int {
	count := 0
	for _, candidate := range report.Assessment.Candidates {
		if candidate.Kind == "INDEX" {
			count++
		}
	}
	return count
}

func requirePgComplexSources(t *testing.T, report *analysis.AnalyzeResult, action analysis.ActionDefinition, sql, alias string, consumers []string) {
	t.Helper()
	statement, err := parser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	var wantPaths []string
	var physical parser.RelationRef
	for i, definition := range parser.ResolveCTEReferences(statement) {
		ref := statement.Relations[i]
		if definition < 0 && ref.Alias.Value == alias {
			physical = ref
		}
		label := ref.Alias.Value
		if label == "" {
			label = ref.Name.Value
		}
		if definition >= 0 && slices.Contains(consumers, label) {
			wantPaths = append(wantPaths, fmt.Sprintf("/%d@%d", ref.QueryBlockID, ref.Location.StartOffset))
		}
	}
	if len(consumers) == 0 {
		wantPaths = []string{""}
	} else if len(wantPaths) != len(consumers) {
		t.Fatalf("expected SQL references for %v, found %v", consumers, wantPaths)
	}
	for _, candidate := range report.Assessment.Candidates {
		if len(candidate.Actions) != 1 || candidate.Actions[0].ID != action.ID {
			continue
		}
		var gotPaths []string
		want := postgreSQLReferenceTarget(action.Target.TableID, physical)
		for _, source := range candidate.Targets {
			if source.TableID != want.TableID || source.ReferenceID != want.ReferenceID || source.QueryBlockID != want.QueryBlockID ||
				source.Alias != want.Alias || source.Location == nil || *source.Location != *want.Location {
				t.Fatalf("lost proven physical reference: got %+v, want %+v", source, want)
			}
			gotPaths = append(gotPaths, source.OccurrencePath)
		}
		slices.Sort(gotPaths)
		slices.Sort(wantPaths)
		if !slices.Equal(gotPaths, wantPaths) {
			t.Fatalf("source CTE paths = %v, want %v", gotPaths, wantPaths)
		}
		return
	}
	t.Fatalf("missing candidate for action %s", action.ID)
}
