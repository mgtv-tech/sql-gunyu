package optimizer

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
)

// Group C-3: AnalyzeStatic only runs AST rules. The coordinator is a dynamic
// post-processor, so the static path must not reference plan symptoms, must not
// upgrade the condition fact, and must keep the empty relation key that the
// static builder produces.
func TestDiagnosticCoordinatorStaticPathDoesNotRun(t *testing.T) {
	result, err := NewOptimizer().AnalyzeStatic("SELECT * FROM users WHERE DATE(create_time) = '2023-01-01'", "en")
	if err != nil {
		t.Fatal(err)
	}
	// AnalyzeStatic has no request default database, so the physical relation is
	// reported as unresolved and the overall status degrades to PARTIAL. That is
	// independent of coordination and is asserted so the case cannot silently
	// start reporting COMPLETE.
	if result.Status != AnalysisStatusPartial {
		t.Fatalf("static status = %s, want %s", result.Status, AnalysisStatusPartial)
	}
	if len(result.Issues) != 2 {
		t.Fatalf("static issue count = %d, want 2 (issues=%+v)", len(result.Issues), result.Issues)
	}

	star := issuesOfType(result.Issues, IssueType("SELECT_STAR"))
	if len(star) != 1 || star[0].Rule != "sql_style" || star[0].Severity != analysis.SeverityNotice {
		t.Fatalf("static SELECT_STAR = %+v, want one sql_style Notice", star)
	}

	ops := issuesOfType(result.Issues, IssueWhereOpOnColumn)
	if len(ops) != 1 {
		t.Fatalf("static function fact count = %d, want 1 (issues=%+v)", len(ops), result.Issues)
	}
	fact := ops[0]
	if fact.Rule != "where_audit" || fact.Severity != analysis.SeverityNotice || fact.Source != SourceAST {
		t.Fatalf("static fact = rule %s severity %s source %s, want where_audit/Notice/AST", fact.Rule, fact.Severity, fact.Source)
	}
	if fact.Table != "users" || fact.TableAlias != "users" || fact.QueryBlockID != 1 {
		t.Fatalf("static fact relation = %s/%s qb=%d, want users/users qb=1", fact.Table, fact.TableAlias, fact.QueryBlockID)
	}
	if len(fact.Columns) != 1 || fact.Columns[0] != "create_time" || fact.ExprSQL != "DATE(create_time) = '2023-01-01'" {
		t.Fatalf("static fact identity = columns %v expr %q", fact.Columns, fact.ExprSQL)
	}
	if fact.DetailRef == nil || fact.DetailRef.ID != OptWhereOpOnColumnDetail.ID {
		t.Fatalf("static fact detail = %+v, want the static %s", fact.DetailRef, OptWhereOpOnColumnDetail.ID)
	}
	// No plan evidence is available in the static path.
	if fact.AccessType != "" || fact.Rows != 0 || fact.CurrentKey != "" || fact.Filtered != 0 {
		t.Fatalf("static fact carried plan evidence: %+v", fact)
	}
	if fact.relationKey.Encode() != "0:0:" {
		t.Fatalf("static fact relation key = %q, want the empty key", fact.relationKey.Encode())
	}
	for _, issue := range result.Issues {
		switch issue.Type {
		case IssueFullTableScan, IssueOptIndexScan, IssueMissingIndexBlocked, IssueWhereCheckHasIndex:
			t.Fatalf("static path referenced a plan symptom: %+v", issue)
		}
	}
}

// Group C-4: the public JSON contract is unchanged and internal coordination
// evidence is never serialized.
func TestDiagnosticCoordinatorSerializationContract(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE DATE(create_time) = '2023-01-01'",
		[]string{"create_time"}, map[string][]string{"idx_create_time": {"create_time"}}, "ALL")
	issues := analyzeWhereAndIndex(ctx)
	if len(issues) != 1 {
		t.Fatalf("upgraded issue count = %d, want 1 (issues=%+v)", len(issues), issues)
	}
	result := &OptimizeResult{SQL: ctx.SQL, Status: AnalysisStatusComplete, Issues: issues}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}

	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"status", "sql", "issues", "tables_analyzed"} {
		if _, ok := payload[key]; !ok {
			t.Fatalf("top-level key %q missing from serialized result: %v", key, payload)
		}
	}
	// Internal coordination evidence must stay out of the public payload.
	for _, key := range []string{"conditionFacts", "accessAssessments", "joinOnFacts", "joinAssessments", "orderingFacts", "sortGroupAssessments", "subqueryFacts"} {
		if _, ok := payload[key]; ok {
			t.Fatalf("internal evidence key %q leaked into the public payload", key)
		}
	}

	rawIssues, ok := payload["issues"].([]any)
	if !ok || len(rawIssues) != 1 {
		t.Fatalf("serialized issues = %v, want one object", payload["issues"])
	}
	issue, ok := rawIssues[0].(map[string]any)
	if !ok {
		t.Fatalf("serialized issue is not an object: %v", rawIssues[0])
	}
	for _, key := range []string{
		"id", "rule", "source", "category", "type", "severity", "clause", "database",
		"table", "table_alias", "columns", "query_block_id", "explain_line", "expr_sql",
		"start_offset", "end_offset", "location_key", "message", "detail", "message_ref",
		"detail_ref", "access_type", "rows", "filtered",
	} {
		if _, ok := issue[key]; !ok {
			t.Fatalf("issue JSON key %q missing: %v", key, issue)
		}
	}
	for _, key := range []string{"conditionFacts", "accessAssessments", "joinOnFacts", "joinAssessments", "orderingFacts", "sortGroupAssessments", "subqueryFacts"} {
		if _, ok := issue[key]; ok {
			t.Fatalf("internal evidence key %q leaked into the issue payload", key)
		}
	}
	if issue["type"] != string(IssueWhereOpOnColumn) || issue["rule"] != "where_audit" {
		t.Fatalf("serialized issue identity = %v/%v, want %s/where_audit", issue["type"], issue["rule"], IssueWhereOpOnColumn)
	}
}

// Group C-5: Process returns a replacement slice. When it acts, every unrelated
// issue must survive exactly once, and the replaced set must not gain issues.
func TestDiagnosticCoordinatorReplacementKeepsEveryOtherIssue(t *testing.T) {
	// Two relations, each with a static WHERE_CHECK_HAS_INDEX duplicate. The
	// dynamic scan explains both, so both static checks are removed and the
	// replacement must keep the rest of the set exactly once.
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u JOIN orders o ON u.id = o.user_id WHERE u.age = 1 AND o.status = 1",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id", "age"}, indexes: map[string][]string{"idx_users_id": {"id"}}},
			"orders": {columns: []string{"id", "user_id", "status"}, indexes: map[string][]string{"idx_user_id": {"user_id"}}},
		},
		map[string]explain.ExplainTableAccess{
			"users":  {AccessType: "ALL", RowsExaminedPerScan: 1000},
			"orders": {AccessType: "ref", RowsExaminedPerScan: 10},
		},
	)
	if ctx.RulePolicy.DisabledRules == nil {
		ctx.RulePolicy.DisabledRules = map[string]bool{}
	}
	ctx.RulePolicy.DisabledRules["where_audit.check_has_index"] = false
	style := &Issue{ID: "style", Rule: "sql_style", Type: IssueType("SELECT_STAR"), Severity: analysis.SeverityNotice, Table: "users"}
	dml := &Issue{ID: "dml", Rule: "dml", Type: IssueType("UPDATE_NO_WHERE"), Severity: analysis.SeverityWarning, Table: "users"}
	blockUnindexedFixtureColumns(ctx)

	results := []*RuleResult{(&WhereAuditRule{}).Analyze(ctx), (&TableIndexRule{}).Analyze(ctx),
		{Rule: "sql_style", Issues: []*Issue{style}}, {Rule: "dml", Issues: []*Issue{dml}}}

	before := flattenRuleResults(results)
	if len(before) != 6 || len(issuesOfType(before, IssueWhereCheckHasIndex)) != 2 {
		t.Fatalf("flattened set before coordination = %d issues (%d static checks), want 6 / 2", len(before), len(issuesOfType(before, IssueWhereCheckHasIndex)))
	}
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	if len(after) != 4 {
		t.Fatalf("replacement set size = %d, want 4 (issues=%+v)", len(after), after)
	}

	kept := map[string]int{}
	for _, issue := range after {
		if issue == nil {
			t.Fatalf("replacement slice contains a nil issue")
		}
		kept[issue.ID]++
	}
	for id, count := range kept {
		if count != 1 {
			t.Fatalf("issue %s appears %d times after replacement", id, count)
		}
	}
	for _, want := range []*Issue{style, dml} {
		if kept[want.ID] != 1 {
			t.Fatalf("unrelated issue %s was dropped by replacement", want.ID)
		}
	}
	// The duplicates are gone; the dynamic diagnoses remain one per relation.
	if len(issuesOfType(after, IssueWhereCheckHasIndex)) != 0 {
		t.Fatalf("explained static duplicates survived the replacement: %+v", after)
	}
	blocked := issuesOfType(after, IssueMissingIndexBlocked)
	if len(blocked) != 2 {
		t.Fatalf("dynamic diagnosis count = %d, want both relations (issues=%+v)", len(blocked), after)
	}
	for _, issue := range blocked {
		if issue.Rule != "table_index" || issue.DetailRef == nil || issue.DetailRef.ID != OptMissingIndexBlockedDetail.ID {
			t.Fatalf("dynamic diagnosis identity = rule %s detail %+v, want table_index / %s", issue.Rule, issue.DetailRef, OptMissingIndexBlockedDetail.ID)
		}
	}
	for _, issue := range before {
		if issue.Type == IssueWhereCheckHasIndex {
			continue
		}
		if kept[issue.ID] != 1 {
			t.Fatalf("issue %s (%s) was lost by the replacement", issue.ID, issue.Type)
		}
	}
}

// Group C-7: repeated analysis of one input yields the same issue order and
// content. Expectations here come from the analysis itself, not from wall-clock
// time, sampling, or map iteration order.
func TestDiagnosticCoordinatorIsDeterministic(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE DATE(create_time) = '2023-01-01' AND status = 1",
		[]string{"create_time", "status"}, map[string][]string{"idx_create_time": {"create_time"}}, "ALL")
	first := analyzeWhereAndIndex(ctx)
	second := analyzeWhereAndIndex(ctx)
	if !reflect.DeepEqual(issueFingerprints(first), issueFingerprints(second)) {
		t.Fatalf("repeated analysis changed the issue set:\nfirst=%v\nsecond=%v", issueFingerprints(first), issueFingerprints(second))
	}
}

// Group C-8: coordination removes duplicate suggestions before What-if, so a
// suppressed duplicate no longer enters candidate search. An independent index
// suggestion on the same relation is still evaluated and retained when it wins.
func TestDiagnosticCoordinatorWhatIfUsesCoordinatedSuggestions(t *testing.T) {
	ctx := coordinationContext(t, "SELECT * FROM users WHERE DATE(create_time) = '2023-01-01'",
		[]string{"create_time"}, map[string][]string{"idx_create_time": {"create_time"}}, "ALL")
	issues := analyzeWhereAndIndex(ctx)
	if len(issues) != 1 {
		t.Fatalf("coordinated issue count = %d, want 1 (issues=%+v)", len(issues), issues)
	}
	fact := issues[0]
	if fact.Severity != analysis.SeverityWarning || fact.DetailRef == nil || fact.DetailRef.ID != OptWhereBlockedExistingIndexDetail.ID {
		t.Fatalf("coordinated fact = severity %s detail %+v, want Warning / %s", fact.Severity, fact.DetailRef, OptWhereBlockedExistingIndexDetail.ID)
	}
	// The duplicate scan suggestion never reaches What-if because the scan issue
	// was suppressed by the upgrade.
	if len(issuesOfType(issues, IssueFullTableScan)) != 0 {
		t.Fatalf("suppressed scan suggestion still present: %+v", issues)
	}
	// A surviving independent index suggestion is what What-if evaluates.
	fact.Suggestions = []*Suggestion{{
		ID: "SUG_USER", IssueID: fact.ID, Table: "users",
		IndexColumns: []string{"create_time"},
		Actions:      []*SugAction{{Type: SugCreateIndex}},
	}}
	info := globalCostTableInfo("users", 100000, map[string]int64{"id": 100000, "create_time": 10000})
	costCtx := buildGlobalCostContext(t, "SELECT id FROM users WHERE create_time = '2023-01-01'",
		map[string]*db.TableInfo{"users": info})
	evaluation := evaluateIssueSuggestions(costCtx, issues)
	if evaluation == nil {
		t.Fatal("what-if evaluation is nil")
	}
	retainWhatIfSelectedIndexSuggestions(issues, evaluation)
	if evaluation.Status == StatusNotEvaluableNoCandidate {
		t.Fatalf("coordinated index suggestion was not evaluated: %+v", evaluation)
	}
	if len(fact.Suggestions) == 0 {
		t.Fatalf("independent index suggestion was dropped by retention: %+v", evaluation.SelectedSuggestions)
	}
	if fact.Suggestions[0].ID != "SUG_USER" {
		t.Fatalf("retained suggestion = %s, want SUG_USER", fact.Suggestions[0].ID)
	}
}

// Group C-9: the same physical table used twice with different aliases keeps two
// distinct plan nodes. The relation key is identical, so identity must be
// carried by the alias and the issues must not be aggregated by table name.
func TestDiagnosticCoordinatorSameTableDifferentAliasesStaySeparate(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u1 JOIN users u2 ON u1.id = u2.id",
		map[string]joinCoordTable{
			"users": {columns: []string{"id"}, indexes: map[string][]string{"idx_users_id": {"id"}}, rows: 20000},
		},
		map[string]explain.ExplainTableAccess{
			"users": {AccessType: "ALL", RowsExaminedPerScan: 20000},
		},
	)
	results := []*RuleResult{(&JoinRule{}).Analyze(ctx), (&JoinStaticRule{}).Analyze(ctx)}
	before := flattenRuleResults(results)
	if len(issuesOfType(before, IssueJoinFullScan)) != 2 {
		t.Fatalf("JOIN_FULL_SCAN before coordination = %d, want one per alias (issues=%+v)", len(issuesOfType(before, IssueJoinFullScan)), before)
	}
	after := (&diagnosticCoordinator{}).Process(ctx, results)
	if diagnosticSignature(before) != diagnosticSignature(after) {
		t.Fatalf("aliased same-table analysis changed decisions:\nbefore=%s\nafter=%s", diagnosticSignature(before), diagnosticSignature(after))
	}
	scans := issuesOfType(after, IssueJoinFullScan)
	if len(scans) != 2 {
		t.Fatalf("JOIN_FULL_SCAN after coordination = %d, want 2 (issues=%+v)", len(scans), after)
	}
	aliases := map[string]*Issue{}
	for _, issue := range scans {
		aliases[issue.TableAlias] = issue
	}
	u1, u2 := aliases["u1"], aliases["u2"]
	if u1 == nil || u2 == nil {
		t.Fatalf("alias identity = %v, want both u1 and u2", aliases)
	}
	for _, issue := range []*Issue{u1, u2} {
		if issue.Table != "users" || issue.QueryBlockID != 1 || issue.Severity != analysis.SeverityError || issue.AccessType != "ALL" || issue.Rows != 20000 {
			t.Fatalf("aliased scan = table %s qb=%d severity %s access %s rows %d, want users/1/Error/ALL/20000", issue.Table, issue.QueryBlockID, issue.Severity, issue.AccessType, issue.Rows)
		}
		if issue.Rule != "join" || issue.DetailRef == nil || issue.DetailRef.ID != OptJoinFullScanDetail.ID {
			t.Fatalf("aliased scan identity = rule %s detail %+v, want join / %s", issue.Rule, issue.DetailRef, OptJoinFullScanDetail.ID)
		}
	}
	if u1.relationKey != u2.relationKey || u1.relationKey.Encode() != "4:test5:users" {
		t.Fatalf("aliased relation keys = %q / %q, want the same users key", u1.relationKey.Encode(), u2.relationKey.Encode())
	}
	// The static wildcard notice is not bound to a plan node and stays intact.
	if len(issuesOfType(after, IssueJoinFieldWildcard)) != 1 {
		t.Fatalf("static wildcard notice = %+v, want it preserved", after)
	}
}

// issueFingerprints renders the stable semantic fields of an issue set in order
// so repeated runs can be compared without relying on pointer identity.
func issueFingerprints(issues []*Issue) []string {
	parts := make([]string, 0, len(issues))
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		detail := ""
		if issue.DetailRef != nil {
			detail = issue.DetailRef.ID
		}
		parts = append(parts, string(issue.Type)+"|"+issue.Severity.String()+"|"+issue.Rule+"|"+
			issue.Table+"|"+issue.TableAlias+"|"+issue.Clause+"|"+issue.ExprSQL+"|"+detail)
	}
	return parts
}
