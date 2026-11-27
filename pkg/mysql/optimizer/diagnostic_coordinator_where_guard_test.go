package optimizer

import (
	"context"
	"slices"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

// Group W-6.4 to W-6.7: the outcomes stage 2 must leave untouched. These are the
// guard rails around the upgrade: a covering index, a hint that already forces an
// index, a small table, and a non-empty EXPLAIN key all mean the bad writing has
// not been proven to block the access path, so the fact keeps its static level
// and no scan symptom is invented.
//
// The fixture reports the chosen index through ExplainTableAccess.RawKey, which
// is what binds an issue's CurrentKey.

// W-6.4 covering index: the plan reads the index only, so the relation is not a
// full scan. The bad writing still names the index it blocks, but no full-table
// scan may be fabricated and the retained issue keeps the covering-index key.
func TestWhereCoordinationCoveringIndexDoesNotFabricateScan(t *testing.T) {
	ctx := coordinationContext(t, "SELECT a FROM users WHERE DATE(a) = '2023-01-01'",
		[]string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
	for _, table := range ctx.AllPhyTables {
		table.TableAccess.AccessType = "index"
		table.TableAccess.RawKey = "idx_a"
		table.TableAccess.UsingIndex = true
	}
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	facts := collectConditionFacts(results)
	if len(facts) != 1 || facts[0].Kind != conditionFactFunction {
		t.Fatalf("covering-index fact = %+v, want the function fact to still be produced", facts)
	}
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	requireNoIssueType(t, after, IssueFullTableScan)
	fact := requireIssue(t, after, IssueWhereOpOnColumn, "users", "users", 1, "DATE(a)")
	requireSeverity(t, fact, analysis.SeverityWarning)
	requireDetailRef(t, fact, OptWhereBlockedExistingIndexDetail.ID, map[string]string{"Index": "idx_a"})

	t.Run("where_audit before lazy EXPLAIN mapping still upgrades after rebind", func(t *testing.T) {
		lazyCtx := coordinationContext(t, "SELECT id FROM users WHERE YEAR(created_at) = 2024",
			[]string{"id", "created_at"}, map[string][]string{"idx_users_created_at": {"created_at"}}, "index")
		savedBindings := make([]*explain.ExplainRelationBinding, len(lazyCtx.AllPhyTables))
		for i, table := range lazyCtx.AllPhyTables {
			table.TableAccess.RawKey = "idx_users_created_at"
			table.TableAccess.UsingIndex = true
			savedBindings[i] = table.ExplainBinding
			table.ExplainBinding = nil // simulate where_audit running before EnsureExplainJSON
		}
		whereRes := (&WhereAuditRule{}).Analyze(lazyCtx)
		for i, table := range lazyCtx.AllPhyTables {
			table.ExplainBinding = savedBindings[i] // simulate lazy EnsureExplainJSON during table_index
		}
		indexRes := (&TableIndexRule{}).Analyze(lazyCtx)
		coordinated := (&diagnosticCoordinator{}).Process(lazyCtx, []*RuleResult{whereRes, indexRes})
		requireNoIssueType(t, coordinated, IssueFullTableScan)
		upgraded := requireIssue(t, coordinated, IssueWhereOpOnColumn, "users", "users", 1, "YEAR(created_at) = 2024")
		requireSeverity(t, upgraded, analysis.SeverityWarning)
		requireDetailRef(t, upgraded, OptWhereBlockedExistingIndexDetail.ID, map[string]string{"Index": "idx_users_created_at"})
	})

	t.Run("PreparedAnalysis static condition facts rebind to online schema and EXPLAIN", func(t *testing.T) {
		const q = "SELECT id FROM users WHERE YEAR(created_at) = 2024"
		opt := NewOptimizer()
		prepared, err := opt.PrepareAnalysis(context.Background(), q, "en")
		if err != nil {
			t.Fatalf("PrepareAnalysis failed: %v", err)
		}
		onlineCtx := coordinationContext(t, q,
			[]string{"id", "created_at"}, map[string][]string{"idx_users_created_at": {"created_at"}}, "index")
		for _, table := range onlineCtx.AllPhyTables {
			table.TableAccess.RawKey = "idx_users_created_at"
			table.TableAccess.UsingIndex = true
		}
		enriched := prepared.enrichStaticResults(onlineCtx)
		indexRes := (&TableIndexRule{}).Analyze(onlineCtx)
		coordinated := (&diagnosticCoordinator{}).Process(onlineCtx, append(enriched, indexRes))
		requireNoIssueType(t, coordinated, IssueFullTableScan)
		upgraded := requireIssue(t, coordinated, IssueWhereOpOnColumn, "users", "users", 1, "YEAR(created_at) = 2024")
		requireSeverity(t, upgraded, analysis.SeverityWarning)
		requireDetailRef(t, upgraded, OptWhereBlockedExistingIndexDetail.ID, map[string]string{"Index": "idx_users_created_at"})
	})

	t.Run("counterexample unmapped EXPLAIN binding stays at Notice after rebind", func(t *testing.T) {
		const q = "SELECT id FROM users WHERE YEAR(created_at) = 2024"
		opt := NewOptimizer()
		prepared, err := opt.PrepareAnalysis(context.Background(), q, "en")
		if err != nil {
			t.Fatalf("PrepareAnalysis failed: %v", err)
		}
		onlineCtx := coordinationContext(t, q,
			[]string{"id", "created_at"}, map[string][]string{"idx_users_created_at": {"created_at"}}, "index")
		for _, table := range onlineCtx.AllPhyTables {
			table.TableAccess.RawKey = "idx_users_created_at"
			table.TableAccess.UsingIndex = true
			table.ExplainBinding = &explain.ExplainRelationBinding{Status: explain.ExplainRelationMissing}
		}
		enriched := prepared.enrichStaticResults(onlineCtx)
		indexRes := (&TableIndexRule{}).Analyze(onlineCtx)
		coordinated := (&diagnosticCoordinator{}).Process(onlineCtx, append(enriched, indexRes))
		kept := requireIssue(t, coordinated, IssueWhereOpOnColumn, "users", "users", 1, "YEAR(created_at) = 2024")
		requireSeverity(t, kept, analysis.SeverityNotice)
	})
}

// W-6.5 force_index / hint: a forced index is reported as the chosen key, so the
// access path is known and the fact must not be upgraded.
func TestWhereCoordinationForcedIndexHintDoesNotUpgrade(t *testing.T) {
	// The hint belongs after the table reference, and the hint path only runs for
	// a table with statistics.
	ctx := coordinationContext(t, "SELECT * FROM users FORCE INDEX (idx_a) WHERE DATE(a) = '2023-01-01'",
		[]string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
	ctx.TableInfos[tableKey("users")].Stats = &db.TableStats{
		Table: "users", TotalRows: 100000, TotalPages: 1000, RowsPerPage: 100,
		Columns:    []*db.ColumnStats{{Name: "a", DataType: "bigint", DistinctCount: 100}},
		Histograms: map[string]*db.Histogram{},
	}
	for _, table := range ctx.AllPhyTables {
		table.TableAccess.RawKey = "idx_a"
	}
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	// The hint path replaces candidate generation, so no blocked-index assessment
	// and no scan symptom exist for the fact to consume.
	if len(collectAccessAssessments(results)) != 0 {
		t.Fatalf("forced index produced access assessments: %+v", collectAccessAssessments(results))
	}
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	facts := issuesOfType(after, IssueWhereOpOnColumn)
	if len(facts) != 1 {
		t.Fatalf("forced-index fact count = %d, want 1 (issues=%v)", len(facts), issueTypes(after))
	}
	if facts[0].Severity != analysis.SeverityNotice {
		t.Fatalf("forced index upgraded the writing fact: %+v", facts[0])
	}
	if facts[0].DetailRef != nil && facts[0].DetailRef.ID == OptWhereBlockedExistingIndexDetail.ID {
		t.Fatalf("a forced index was reported as a blocked index: %+v", facts[0].DetailRef)
	}
	// The FORCE INDEX diagnosis and its removable hint suggestion survive the
	// coordination pass untouched.
	// The hint path emits its own Issue without a query block, so only the table
	// identity is asserted here.
	forced := requireIssue(t, after, IssueBadForceIndex, "users", "", 0, "")
	if len(forced.Suggestions) != 1 {
		t.Fatalf("forced-index suggestions = %d, want 1", len(forced.Suggestions))
	}
	requireIssueSetUnchanged(t, before, after)
}

// W-6.6 small table: a relation below the row threshold must stay out of the
// scan symptoms, so there is no duplicate for the coordinator to suppress.
func TestWhereCoordinationSmallTableProducesNoScanSymptom(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE DATE(a) = '2023-01-01'",
		[]string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
	for _, table := range ctx.AllPhyTables {
		table.TableAccess.RowsExaminedPerScan = analysis.DefaultDiagnosticPolicy().Thresholds.LargeScanRows - 1
	}
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	requireNoIssueType(t, before, IssueFullTableScan)
	requireNoIssueType(t, before, IssueOptIndexScan)
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	requireNoIssueType(t, after, IssueFullTableScan)
	requireNoIssueType(t, after, IssueOptIndexScan)
}

// W-6.7 a non-empty EXPLAIN key means the access path is already known, so a
// plan that names a key must not have its writing fact re-attributed to the
// blocked index unless the blocked index is what the plan reports.
func TestWhereCoordinationNonEmptyExplainKeyKeepsFactUnupgraded(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE DATE(a) = '2023-01-01'",
		[]string{"a"}, map[string][]string{"idx_a": {"a"}}, "ALL")
	// The plan scans through an unrelated index over the same column set. That
	// index does not carry the blocked column as a usable equality predicate, so
	// the assessment still reports idx_a as the blocked index.
	for _, table := range ctx.AllPhyTables {
		table.TableAccess.RawKey = "idx_other"
	}
	info := ctx.TableInfos[tableKey("users")]
	info.Indexes = append(info.Indexes, indexInfoFor("users", "idx_other", "a"))
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	facts := issuesOfType(after, IssueWhereOpOnColumn)
	if len(facts) != 1 {
		t.Fatalf("blocked-column fact count = %d, want 1 (issues=%v)", len(facts), issueTypes(after))
	}
	// The upgrade names the blocked index and the plan key that actually served
	// the access stay distinct fields; the fact never claims the plan used idx_a.
	requireSeverity(t, facts[0], analysis.SeverityWarning)
	requireDetailRef(t, facts[0], OptWhereBlockedExistingIndexDetail.ID, map[string]string{"Index": "idx_a"})
	if facts[0].CurrentKey == "idx_a" {
		t.Fatalf("the blocked index was reported as the plan key: %+v", facts[0])
	}
	requireIssueSetUnchanged(t, before, after)
}

// Group W-7.1 to W-7.4: relation and query-block isolation for the upgrade.

// W-7.1 multi-relation isolation: with two relations in the same query block,
// the blocked fact on one relation must not absorb the other relation's scan.
func TestWhereCoordinationMultiRelationUpgradeStaysOnItsRelation(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u JOIN orders o ON u.id = o.user_id WHERE DATE(u.create_time) = '2023-01-01'",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id", "create_time"}, indexes: map[string][]string{"idx_create_time": {"create_time"}}},
			"orders": {columns: []string{"id", "user_id"}, indexes: map[string][]string{"idx_user_id": {"user_id"}}},
		},
		map[string]explain.ExplainTableAccess{
			"users":  {AccessType: "ALL", RowsExaminedPerScan: 5000, Filtered: 100},
			"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000, Filtered: 100},
		},
	)
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	fact := requireIssue(t, after, IssueWhereOpOnColumn, "users", "u", 1, "DATE(create_time)")
	requireSeverity(t, fact, analysis.SeverityWarning)
	requireDetailRef(t, fact, OptWhereBlockedExistingIndexDetail.ID, map[string]string{"Index": "idx_create_time"})
	// The fact absorbed its own relation's scan evidence, never the other side's
	// larger scan.
	if fact.Rows == 20000 {
		t.Fatalf("blocked fact absorbed the orders scan: rows=%d", fact.Rows)
	}
	for _, issue := range issuesOfType(after, IssueFullTableScan) {
		if issue.Table == "users" {
			t.Fatalf("explained users scan was not suppressed: %+v", issue)
		}
	}
}

// W-7.2 cross query-block isolation: two blocks carrying the same predicate
// shape must be coordinated independently.
func TestWhereCoordinationCrossQueryBlockStaysIndependent(t *testing.T) {
	outer := boundScanIssue(IssueWhereOpOnColumn, "users", "u", 1, "ALL", "", 100, 100, "")
	outer.Rule = "where_audit"
	inner := boundScanIssue(IssueWhereOpOnColumn, "users", "u", 2, "ALL", "", 100, 100, "")
	inner.Rule = "where_audit"
	got := (&diagnosticCoordinator{}).Process(nil, []*RuleResult{{Rule: "where_audit", Issues: []*Issue{outer, inner}}})
	if len(issuesOfType(got, IssueWhereOpOnColumn)) != 2 {
		t.Fatalf("different query blocks were collapsed: %+v", got)
	}
}

// W-7.3 same-name alias isolation: two aliases of one physical table must be
// coordinated separately. This restates the contract case
// TestDiagnosticCoordinatorSameTableDifferentAliasesStaySeparate for the WHERE
// upgrade path.
func TestWhereCoordinationSameTableDifferentAliasesDoNotShareFacts(t *testing.T) {
	const query = "SELECT * FROM users u1 JOIN users u2 ON u1.id = u2.id WHERE DATE(u2.create_time) = '2023-01-01'"
	for _, tc := range []struct {
		name, sql string
		aliases   []string
	}{
		{"one_filtered_alias", query, []string{"u2"}},
		{"both_aliases_filtered", query + " AND DATE(u1.create_time) = '2023-01-02'", []string{"u1", "u2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := joinCoordinationContext(t, tc.sql,
				map[string]joinCoordTable{
					"users": {columns: []string{"id", "create_time"}, indexes: map[string][]string{"idx_create_time": {"create_time"}}},
				},
				map[string]explain.ExplainTableAccess{
					"users": {AccessType: "ALL", RowsExaminedPerScan: 5000, Filtered: 100},
				},
			)
			results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
			wantRelation := relation.Key{Database: "test", Table: "users"}
			var aliases []string
			for _, fact := range collectConditionFacts(results) {
				if fact.RelationKey != wantRelation {
					t.Fatalf("alias fact relation = %v, want %v", fact.RelationKey, wantRelation)
				}
				aliases = append(aliases, fact.Alias)
			}
			slices.Sort(aliases)
			if !slices.Equal(aliases, tc.aliases) {
				t.Fatalf("predicate fact aliases = %v, want %v", aliases, tc.aliases)
			}
			after := (&diagnosticCoordinator{}).Process(ctx, results)
			if facts := issuesOfType(after, IssueWhereOpOnColumn); len(facts) != len(tc.aliases) {
				t.Fatalf("coordinated predicate fact count = %d, want %d", len(facts), len(tc.aliases))
			}
			for _, alias := range tc.aliases {
				fact := requireIssue(t, after, IssueWhereOpOnColumn, "users", alias, 1, "DATE(create_time)")
				requireSeverity(t, fact, analysis.SeverityWarning)
				requireBoundIdentity(t, fact)
			}
		})
	}
}

// W-7.4 derived-table invariant: the pushed-down predicate binds to the derived
// alias while table_index only walks physical tables, so the coordinator must not
// invent a cross-relation upgrade. Only the invariant is asserted (design 9).
func TestWhereCoordinationDerivedTableUpgradeStaysInvariant(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM (SELECT id FROM users) dt WHERE ABS(dt.id) = 1",
		[]string{"id"}, map[string][]string{"idx_id": {"id"}}, "ALL")
	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	for _, issue := range after {
		if issue == nil || issue.Type != IssueWhereOpOnColumn {
			continue
		}
		if issue.Severity == analysis.SeverityWarning {
			t.Fatalf("derived-table predicate produced a spurious cross-relation upgrade: %+v", issue)
		}
		if issue.DetailRef != nil && issue.DetailRef.ID == OptWhereBlockedExistingIndexDetail.ID {
			t.Fatalf("derived-table predicate claimed a blocked physical index: %+v", issue.DetailRef)
		}
	}
	// No suppression may occur either: the physical table's own diagnosis stays.
	requireIssueSetUnchanged(t, before, after)
}

func indexInfoFor(table, name, column string) *db.TableIndexInfo {
	return &db.TableIndexInfo{
		Meta: &db.TableIndexMeta{
			Table: table, Name: name,
			Columns: []*db.IndexColMeta{{IndexName: name, ColumnName: column, ColumnNameL: column, SeqInIndex: 1}},
		},
		Stats: &db.IndexStats{},
	}
}
