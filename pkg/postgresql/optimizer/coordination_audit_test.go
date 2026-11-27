package optimizer

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestJoinCoordinatorDoesNotReviveDisabledFacts(t *testing.T) {
	ctx := migrationDynamicContext(t, `SELECT u.id FROM users u JOIN orders o ON abs(o.user_id)=u.id`)
	ctx.Plan = migrationAuditJoinPlan()
	for _, disabled := range []string{"PG.PREDICATE_EXPRESSION", "PG.SEQUENTIAL_SCAN"} {
		t.Run(disabled, func(t *testing.T) {
			policy := DefaultRulePolicy()
			policy.DisabledRules[disabled] = true
			got := newRegistry(policy, analysis.DefaultDiagnosticPolicy(), predicateExpressionRule{}, sequentialScanRule{minimumRows: 1000}).Analyze(ctx)
			want := map[string]int{"PG.PREDICATE_EXPRESSION": 1, "PG.SEQUENTIAL_SCAN": 2}
			delete(want, disabled)
			if !reflect.DeepEqual(rules(got), want) {
				t.Fatalf("disabled producer was revived or enabled evidence lost: %v want %v", rules(got), want)
			}
			for _, issue := range got {
				if issue.DescriptionRef == nil || issue.DescriptionRef.ID == predicateObservedScanMessage.ID {
					t.Fatalf("JOIN fact acquired unproved causal attribution: %+v", issue)
				}
			}
		})
	}
}

func TestJoinCoordinatorPreservesIndependentEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, sql            string
		mismatch, expression int
	}{
		{"type mismatch", `SELECT u.id FROM users u JOIN orders o ON u.id=o.name`, 1, 0},
		{"other side WHERE", `SELECT u.id FROM users u JOIN orders o ON u.id=o.user_id WHERE abs(u.age)=1`, 0, 1},
		{"USING", `SELECT u.id FROM users u JOIN orders o USING(id)`, 0, 0},
		{"plain ON", `SELECT u.id FROM users u JOIN orders o ON u.id=o.user_id`, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := migrationDynamicContext(t, tc.sql)
			ctx.Plan = migrationAuditJoinPlan()
			for _, relation := range ctx.Relations {
				relation.Tuples = 20000
			}
			if tc.mismatch != 0 {
				ctx.Plan.Root.Conditions = []explain.Condition{{Kind: "Hash Cond", Expression: "(u.id = o.name)"}}
			}
			got := NewRegistry(predicateExpressionRule{}, joinColumnTypeMismatchRule{}, sequentialScanRule{minimumRows: 1000}).Analyze(ctx)
			counts := rules(got)
			if counts["PG.SEQUENTIAL_SCAN"] != 2 || counts["PG.JOIN_COLUMN_TYPE_MISMATCH"] != tc.mismatch || counts["PG.PREDICATE_EXPRESSION"] != tc.expression || len(got) != 2+tc.mismatch+tc.expression {
				t.Fatalf("independent JOIN evidence changed: %v", counts)
			}
			scans := map[string]string{}
			for _, issue := range got {
				if issue.DescriptionRef == nil || issue.DescriptionRef.ID == predicateObservedScanMessage.ID {
					t.Fatalf("unproved causal JOIN attribution: %+v", issue)
				}
				if issue.Rule == "PG.SEQUENTIAL_SCAN" {
					if len(issue.Targets) != 1 || issue.DescriptionRef.Args["Rows"] != int64(20000) {
						t.Fatalf("native evidence lost: %+v", issue)
					}
					scans[issue.Table] = issue.Targets[0].PlanPath
				}
			}
			if !reflect.DeepEqual(scans, map[string]string{"users": "0.0", "orders": "0.1"}) {
				t.Fatalf("JOIN side ownership lost: %v", scans)
			}
		})
	}
}

func migrationAuditJoinPlan() *explain.NativePlan {
	return &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Hash Join", Children: []*explain.PlanNode{
		{Path: "0.0", NodeType: "Seq Scan", Schema: "public", Relation: "users", Alias: "u", PlanRows: 20000},
		{Path: "0.1", NodeType: "Seq Scan", Schema: "public", Relation: "orders", Alias: "o", PlanRows: 20000},
	}}}
}

func TestCoordinatorKeepsIncompleteOccurrencesSeparate(t *testing.T) {
	target := analysis.SQLTarget{ReferenceID: "public/users/1", Alias: "u", QueryBlockID: "1", BindingStatus: "RESOLVED"}
	makeIssue := func(target analysis.SQLTarget) *analysis.Issue {
		return &analysis.Issue{Rule: "PG.SEQUENTIAL_SCAN", Type: "SEQUENTIAL_SCAN", Source: analysis.IssueSourceExplain, Schema: "public", Table: "users", Targets: []analysis.SQLTarget{target}}
	}
	mapped := makeIssue(target)
	target.ReferenceID, target.BindingStatus = "", analysis.BindingUnresolved
	missing := makeIssue(target)
	target = mapped.Targets[0]
	target.Alias, target.BindingStatus = "", "AMBIGUOUS"
	ambiguous := makeIssue(target)
	target = mapped.Targets[0]
	target.Alias = "u2"
	otherAlias := makeIssue(target)
	target = mapped.Targets[0]
	target.QueryBlockID = "2"
	otherBlock := makeIssue(target)
	original := []*analysis.Issue{mapped, missing, ambiguous, otherAlias, otherBlock}
	before, _ := json.Marshal(original)
	got := finalizeIssues(coordinateDiagnosticIssues(nil, append([]*analysis.Issue(nil), original...)), DefaultRulePolicy(), analysis.SeverityPolicy{})
	if len(got) != 5 {
		t.Fatalf("incomplete or distinct occurrence identity merged: %+v", got)
	}
	for _, source := range original {
		found := false
		for _, kept := range got {
			found = found || reflect.DeepEqual(source.Targets, kept.Targets) && source.Rule == kept.Rule && source.Schema == kept.Schema && source.Table == kept.Table && source.Source == kept.Source
		}
		if !found {
			t.Fatalf("source identity changed: %+v", source)
		}
	}
	after, _ := json.Marshal(original)
	if string(before) != string(after) {
		t.Fatal("identity coordination mutated source facts")
	}
}

func TestCoordinatorRetainsExecutableAdviceAndEvidence(t *testing.T) {
	makeIssue := func(description string, severity analysis.Severity, evidence string, action *analysis.Action) *analysis.Issue {
		return &analysis.Issue{Rule: "PG.SEQUENTIAL_SCAN", Type: "SEQUENTIAL_SCAN", Source: analysis.IssueSourceExplain, Severity: severity, Description: analysis.PlainMessage(description), Schema: "public", Table: "users", Targets: []analysis.SQLTarget{{PlanPath: "0", Alias: "u"}}, Evidence: []analysis.EvidenceRef{{Kind: "FINDING", ObjectID: evidence}}, Suggestions: []*analysis.Suggestion{{ID: evidence, Type: analysis.SuggestionIndex, Summary: description, Action: action}}}
	}
	plain := makeIssue("plain scan", analysis.SeverityError, "scan/500-rows/30-filtered", nil)
	indexed := makeIssue("index advice", analysis.SeverityWarning, "scan/100-rows/20-filtered/idx_user", &analysis.Action{Type: analysis.ActionSQL, SQL: `CREATE INDEX idx_user ON public.users(user_id)`})
	for _, input := range [][]*analysis.Issue{{plain, indexed}, {indexed, plain}} {
		got := finalizeIssues(append([]*analysis.Issue(nil), input...), DefaultRulePolicy(), analysis.SeverityPolicy{})
		if len(got) != 1 || got[0].Description.Text != indexed.Description.Text || got[0].Severity != analysis.SeverityError || len(got[0].Suggestions) != 2 || len(got[0].Evidence) != 2 {
			t.Fatalf("actionable winner or unioned evidence lost: %+v", got)
		}
		foundAction := false
		for _, suggestion := range got[0].Suggestions {
			foundAction = foundAction || suggestion.Action != nil && suggestion.Action.Type == analysis.ActionSQL && suggestion.Action.SQL == indexed.Suggestions[0].Action.SQL
		}
		if !foundAction {
			t.Fatal("executable advice lost")
		}
		want := map[string]bool{plain.Evidence[0].ObjectID: true, indexed.Evidence[0].ObjectID: true}
		for _, ref := range got[0].Evidence {
			delete(want, ref.ObjectID)
		}
		if len(want) != 0 {
			t.Fatalf("native observations were discarded: %v", want)
		}
	}
}

func TestCoordinatorDerivedAndBranchBoundaries(t *testing.T) {
	for _, sqlText := range []string{
		`SELECT q.id FROM (SELECT id FROM events) q WHERE abs(q.id)=1`,
		`SELECT id FROM events WHERE abs(id)=1 OR id=2`,
		`SELECT id FROM events WHERE abs(id)=1 OR label='x'`,
		`SELECT id FROM events WHERE id IN (SELECT e.id FROM events e WHERE abs(e.id)=1)`,
	} {
		t.Run(sqlText, func(t *testing.T) {
			ctx := whereIndexContext(t, sqlText, catalogTestIndex("btree", "id"), catalogTestIndex("btree", "label"))
			ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Seq Scan", Schema: "public", Relation: "events", Alias: "events", PlanRows: 20000, Conditions: []explain.Condition{{Kind: "Filter", Expression: "(abs(id) = 1)"}}}}
			before := predicateExpressionRule{}.Analyze(ctx)
			before = append(before, (sequentialScanRule{minimumRows: 1000}).Analyze(ctx)...)
			if len(before) < 2 {
				t.Fatalf("fixture lacks expression and scan evidence: %+v", before)
			}
			serialized, _ := json.Marshal(before)
			after := coordinateDiagnosticIssues(ctx, before)
			data, _ := json.Marshal(after)
			if string(serialized) != string(data) {
				t.Fatalf("unproved branch/derived attribution changed facts: %s", data)
			}
			for _, issue := range after {
				if issue.DescriptionRef == nil || issue.DescriptionRef.ID == predicateObservedScanMessage.ID {
					t.Fatalf("unproved blocked-index claim: %+v", issue)
				}
			}
		})
	}
}

func TestFilesortSeverityExactBoundaries(t *testing.T) {
	// The source invokes the severity producer directly, independently of its
	// registry admission threshold; exercise the equivalent PG producer likewise.
	for _, tc := range []struct {
		rows     int64
		severity analysis.Severity
	}{
		{0, analysis.SeverityWarning}, {999, analysis.SeverityInfo}, {1000, analysis.SeverityWarning}, {9999, analysis.SeverityWarning}, {10000, analysis.SeverityError},
	} {
		t.Run(fmt.Sprint(tc.rows), func(t *testing.T) {
			ctx := &AnalyzeContext{Plan: &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Sort", PlanRows: tc.rows}}}
			got := NewRegistry(explicitSortRule{}).Analyze(ctx)
			if len(got) != 1 || got[0].Severity != tc.severity || got[0].Source != analysis.IssueSourceExplain || got[0].DescriptionRef.Args["Rows"] != tc.rows || got[0].Targets[0].PlanPath != "0" {
				t.Fatalf("sort severity/evidence: %+v want %v", got, tc.severity)
			}
		})
	}
}

func TestLargeORCannotInventCausalEvidence(t *testing.T) {
	for _, expressions := range []bool{false, true} {
		t.Run(fmt.Sprint(expressions), func(t *testing.T) {
			terms := make([]string, 70)
			for i := range terms {
				column := "id"
				if expressions {
					column = "abs(id)"
				}
				terms[i] = fmt.Sprintf("%s=%d", column, i)
			}
			ctx := whereIndexContext(t, `SELECT id FROM events WHERE `+strings.Join(terms, " OR "), catalogTestIndex("btree", "id"))
			ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Seq Scan", Schema: "public", Relation: "events", Alias: "events", PlanRows: 20000, Conditions: []explain.Condition{{Kind: "Filter", Expression: "(abs(id) = 0)"}}}}
			facts := predicateExpressionRule{}.Analyze(ctx)
			want := 0
			if expressions {
				want = 70
			}
			if len(facts) != want {
				t.Fatalf("individual OR facts=%d want=%d", len(facts), want)
			}
			locations := map[int]bool{}
			for _, fact := range facts {
				if fact.Column != "id" || fact.Location == nil || fact.Severity != analysis.SeverityWarning || locations[fact.Location.StartOffset] {
					t.Fatalf("OR fact ownership/default severity: %+v", fact)
				}
				locations[fact.Location.StartOffset] = true
			}
			before := append(facts, (sequentialScanRule{minimumRows: 1000}).Analyze(ctx)...)
			data, _ := json.Marshal(before)
			after := coordinateDiagnosticIssues(ctx, before)
			got, _ := json.Marshal(after)
			if string(data) != string(got) {
				t.Fatal("incomplete Boolean attribution changed independent evidence")
			}
			final := NewRegistry(predicateExpressionRule{}, sequentialScanRule{minimumRows: 1000}).Analyze(ctx)
			if rules(final)["PG.PREDICATE_EXPRESSION"] != want || rules(final)["PG.SEQUENTIAL_SCAN"] != 1 || len(final) != want+1 {
				t.Fatalf("registry lost OR occurrences or native scan: %v", rules(final))
			}
		})
	}
}

func TestWhereIndexRulesRemainIndependent(t *testing.T) {
	for _, planPresent := range []bool{false, true} {
		for _, disabled := range []bool{false, true} {
			t.Run(fmt.Sprintf("plan=%v/scan-disabled=%v", planPresent, disabled), func(t *testing.T) {
				ctx := migrationDynamicContext(t, `SELECT * FROM users WHERE age=1`)
				if planPresent {
					ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Seq Scan", Schema: "public", Relation: "users", Alias: "users", PlanRows: 20000}}
				}
				policy := DefaultRulePolicy()
				policy.DisabledRules["PG.SEQUENTIAL_SCAN"] = disabled
				got := newRegistry(policy, analysis.DefaultDiagnosticPolicy(), whereColumnWithoutIndexRule{}, sequentialScanRule{minimumRows: 1000}).Analyze(ctx)
				counts := rules(got)
				wantScan := 0
				if planPresent && !disabled {
					wantScan = 1
				}
				if counts["PG.WHERE_COLUMN_WITHOUT_INDEX"] != 1 || counts["PG.SEQUENTIAL_SCAN"] != wantScan || len(got) != 1+wantScan {
					t.Fatalf("independent missing-index rule suppressed by availability/selection: %v", counts)
				}
				for _, issue := range got {
					if issue.Rule == "PG.WHERE_COLUMN_WITHOUT_INDEX" && (issue.Column != "age" || issue.Table != "users" || issue.Source != analysis.IssueSourceCombined || issue.Clause != "WHERE") {
						t.Fatalf("catalog issue scope lost: %+v", issue)
					}
				}
			})
		}
	}
}

func TestWhereTypeMismatchSurvivesCoordination(t *testing.T) {
	ctx := migrationDynamicContext(t, `SELECT * FROM users WHERE id=created_at`)
	ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Seq Scan", Schema: "public", Relation: "users", Alias: "users", PlanRows: 20000}}
	facts := predicateTypeMismatchRule{}.Analyze(ctx)
	if len(facts) != 1 || facts[0].Severity != analysis.SeverityWarning || facts[0].Column != "id" || facts[0].DescriptionRef == nil {
		t.Fatalf("missing typed comparison: %+v", facts)
	}
	wantRef := *facts[0].DescriptionRef
	before := append(facts, (sequentialScanRule{minimumRows: 1000}).Analyze(ctx)...)
	got := coordinateDiagnosticIssues(ctx, before)
	if len(got) != 2 || got[0] != facts[0] || !reflect.DeepEqual(*got[0].DescriptionRef, wantRef) || got[0].Severity != analysis.SeverityWarning {
		t.Fatalf("type mismatch was consumed or rewritten: %+v", got)
	}
	if len(ctx.Statement.Predicates) != 1 || !ctx.Statement.Predicates[0].ColumnComparison || ctx.Statement.Predicates[0].Column.Column.Value != "id" || ctx.Statement.Predicates[0].RightColumn.Column.Value != "created_at" {
		t.Fatal("comparison operands changed")
	}
}

func TestDefaultRegistryDeclaresEvidenceFamilies(t *testing.T) {
	want := map[string]Requirement{
		"PG.RECURSIVE_CTE_WITHOUT_GUARD": RequiresAST,
		"PG.DML_WITHOUT_WHERE":           RequiresAST,
		"PG.GROUP_BY_EXPRESSION":         RequiresAST,
		"PG.PREDICATE_EXPRESSION":        RequiresAST,
		"PG.SELECT_STAR":                 RequiresAST,
		"PG.NULL_COMPARISON":             RequiresAST,
		"PG.HIGH_NESTED_LOOP":            RequiresExplain,
		"PG.EXPLICIT_SORT":               RequiresExplain,
		"PG.HIGH_COST_SUBPLAN":           RequiresExplain,
		"PG.SEQUENTIAL_SCAN":             RequiresExplain,
	}
	for _, rule := range NewDefaultRegistry().rules {
		if requirement, ok := want[rule.Name()]; ok {
			if rule.Requirements() != requirement {
				t.Fatalf("%s requires %s want %s", rule.Name(), rule.Requirements(), requirement)
			}
			delete(want, rule.Name())
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing default evidence families: %v", want)
	}
	statement, err := parser.Parse(`SELECT * FROM events`)
	if err != nil {
		t.Fatal(err)
	}
	registry := NewRegistry(selectStarRule{}, explicitSortRule{minimumRows: 1000})
	plan := &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Sort", PlanRows: 20000}}
	for _, tc := range []struct {
		name string
		ctx  *AnalyzeContext
		want map[string]int
	}{
		{"AST", &AnalyzeContext{Statement: statement}, map[string]int{"PG.SELECT_STAR": 1}},
		{"EXPLAIN", &AnalyzeContext{Plan: plan}, map[string]int{"PG.EXPLICIT_SORT": 1}},
		{"both", &AnalyzeContext{Statement: statement, Plan: plan}, map[string]int{"PG.SELECT_STAR": 1, "PG.EXPLICIT_SORT": 1}},
		{"neither", &AnalyzeContext{}, map[string]int{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := rules(registry.Analyze(tc.ctx)); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("evidence gate=%v want=%v", got, tc.want)
			}
		})
	}
}

func TestCTEExecutionAndCoordinationBoundaries(t *testing.T) {
	for _, materialized := range []bool{false, true} {
		t.Run(fmt.Sprint(materialized), func(t *testing.T) {
			mode := "NOT MATERIALIZED"
			if materialized {
				mode = "MATERIALIZED"
			}
			ctx := migrationDynamicContext(t, `WITH ua AS `+mode+` (SELECT id FROM orders) SELECT u.id FROM users u JOIN ua ON abs(u.id)=ua.id`)
			inner := &explain.PlanNode{Path: "0.1", NodeType: "Seq Scan", Schema: "public", Relation: "orders", Alias: "orders", PlanRows: 100}
			if materialized {
				inner = &explain.PlanNode{Path: "0.1", NodeType: "CTE Scan", Alias: "ua", PlanRows: 100}
			}
			ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Hash Join", Children: []*explain.PlanNode{{Path: "0.0", NodeType: "Index Scan", Schema: "public", Relation: "users", Alias: "u", PlanRows: 10}, inner}}}
			got := NewRegistry(largeCTEScanRule{minimumRows: 100}, predicateExpressionRule{}, joinColumnWithoutIndexRule{minimumRows: 1000, minimumWork: 10000}).Analyze(ctx)
			wantCTE := 0
			if materialized {
				wantCTE = 1
			}
			if rules(got)["PG.LARGE_CTE_SCAN"] != wantCTE || rules(got)["PG.PREDICATE_EXPRESSION"] != 1 || len(got) != wantCTE+1 {
				t.Fatalf("CTE mode/inner fact changed: %v", rules(got))
			}
			for _, issue := range got {
				if issue.Rule == "PG.LARGE_CTE_SCAN" && (issue.Source != analysis.IssueSourceExplain || issue.Severity != analysis.SeverityWarning || issue.DescriptionRef.Args["Rows"] != int64(100) || len(issue.Targets) != 1 || issue.Targets[0].PlanPath != "0.1" || issue.Targets[0].Alias != "ua") {
					t.Fatalf("CTE occurrence evidence lost: %+v", issue)
				}
				if issue.DescriptionRef == nil || issue.DescriptionRef.ID == predicateObservedScanMessage.ID {
					t.Fatalf("CTE scan attributed to an unrelated physical fact: %+v", issue)
				}
			}
		})
	}
}

func TestChosenJoinIndexIsNotBlockedProof(t *testing.T) {
	ctx := migrationDynamicContext(t, `SELECT u.id FROM users u JOIN orders o ON abs(o.user_id)=u.id`)
	ctx.Relations[1].Indexes = append(ctx.Relations[1].Indexes, catalogTestIndex("btree", "user_id"))
	ctx.Plan = migrationAuditJoinPlan()
	ctx.Plan.Root.Children[1].NodeType = "Index Scan"
	ctx.Plan.Root.Children[1].IndexName = "idx_user_id"
	got := NewRegistry(predicateExpressionRule{}, sequentialScanRule{minimumRows: 1000}).Analyze(ctx)
	if rules(got)["PG.PREDICATE_EXPRESSION"] != 1 || rules(got)["PG.SEQUENTIAL_SCAN"] != 1 || len(got) != 2 {
		t.Fatalf("chosen path changed unrelated symptoms: %v", rules(got))
	}
	for _, issue := range got {
		if issue.Rule == "PG.PREDICATE_EXPRESSION" && (issue.Column != "user_id" || issue.Clause != "JOIN_ON" || issue.Severity != analysis.SeverityWarning || issue.DescriptionRef.ID == predicateObservedScanMessage.ID || !predicateTargetsAreSyntaxOnly(issue)) {
			t.Fatalf("chosen index became blocked-index proof: %+v", issue)
		}
		if issue.Rule == "PG.SEQUENTIAL_SCAN" && issue.Table != "users" {
			t.Fatalf("index path fabricated scan: %+v", issue)
		}
	}
}

func TestUsingPreservesNativeHashEvidence(t *testing.T) {
	ctx := migrationDynamicContext(t, `SELECT * FROM users u JOIN orders o USING(id)`)
	ctx.Plan = migrationAuditJoinPlan()
	build := ctx.Plan.Root.Children[1]
	build.Path, build.PlanWidth = "0.1.0", 8
	ctx.Plan.Root.Children[1] = &explain.PlanNode{Path: "0.1", NodeType: "Hash", Children: []*explain.PlanNode{build}}
	got := NewRegistry(predicateExpressionRule{}, hashJoinBuildSideLargeRule{minimumRows: 1000, minimumBytes: 100000}).Analyze(ctx)
	if len(got) != 1 || got[0].Rule != "PG.HASH_JOIN_BUILD_SIDE_LARGE" || got[0].Source != analysis.IssueSourceExplain || got[0].Severity != analysis.SeverityWarning || got[0].Table != "orders" || got[0].DescriptionRef.Args["Rows"] != int64(20000) || got[0].DescriptionRef.Args["Bytes"] != int64(160000) || got[0].Targets[0].PlanPath != "0.1.0" {
		t.Fatalf("USING lost physical Hash evidence or invented function fact: %+v", got)
	}
}

func TestConfiguredScanThresholdDimensions(t *testing.T) {
	policy := analysis.DiagnosticPolicy{Thresholds: analysis.DiagnosticThresholds{LargeTableRows: 30, LargeScanRows: 20, LargeSortRows: 40}}
	ctx := catalogTestContext()
	ctx.DiagnosticPolicy = policy
	ctx.Plan.Root.PlanRows = 20
	ctx.Plan.Root.Path = "0"
	for _, tc := range []struct {
		rows     float64
		severity analysis.Severity
	}{{29, analysis.SeverityWarning}, {30, analysis.SeverityError}} {
		ctx.Relations[0].Tuples = tc.rows
		got := NewRegistry(sequentialScanRule{minimumRows: 20}).Analyze(ctx)
		if len(got) != 1 || got[0].Severity != tc.severity || got[0].Source != analysis.IssueSourceCombined {
			t.Fatalf("table-row severity borrowed the scan/sort threshold: %+v", got)
		}
	}
}

func TestNativeJoinScanSelection(t *testing.T) {
	ctx := migrationDynamicContext(t, `SELECT u.id FROM users u JOIN orders o ON u.id=o.user_id`)
	ctx.Plan = migrationAuditJoinPlan()
	ctx.Plan.Root.Children[0].NodeType = "Index Scan"
	ctx.Plan.Root.Children[0].IndexName = "idx_users_id"
	for _, disabled := range []bool{false, true} {
		policy := DefaultRulePolicy()
		policy.DisabledRules["PG.SEQUENTIAL_SCAN"] = disabled
		got := newRegistry(policy, analysis.DefaultDiagnosticPolicy(), sequentialScanRule{minimumRows: 1000}).Analyze(ctx)
		if disabled {
			if len(got) != 0 {
				t.Fatalf("disabled native JOIN scan revived: %+v", got)
			}
		} else if len(got) != 1 || got[0].Table != "orders" || got[0].Targets[0].Alias != "o" || got[0].Targets[0].PlanPath != "0.1" {
			t.Fatalf("JOIN scan occurrence lost: %+v", got)
		}
	}
}

func TestUnboundSubplanDoesNotExplainOuterScan(t *testing.T) {
	ctx := &AnalyzeContext{Plan: &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Seq Scan", Schema: "public", Relation: "users", Alias: "u", PlanRows: 20000, Children: []*explain.PlanNode{{NodeType: "Result", ParentRelationship: "SubPlan", TotalCost: 5000, PlanRows: 1}}}}}
	got := NewRegistry(highCostSubplanRule{minimumCost: 1000}, sequentialScanRule{minimumRows: 1000}).Analyze(ctx)
	if !reflect.DeepEqual(rules(got), map[string]int{"PG.HIGH_COST_SUBPLAN": 1, "PG.SEQUENTIAL_SCAN": 1}) {
		t.Fatalf("unbound subplan consumed outer evidence: %v", rules(got))
	}
	for _, issue := range got {
		if issue.Rule == "PG.HIGH_COST_SUBPLAN" && (len(issue.Targets) != 1 || issue.Targets[0].BindingStatus != analysis.BindingUnresolved || issue.Targets[0].QueryBlockID != "" || issue.Targets[0].PlanPath != "") {
			t.Fatalf("unbound subplan invented occurrence proof: %+v", issue)
		}
		if issue.Rule == "PG.SEQUENTIAL_SCAN" && (issue.Table != "users" || issue.Targets[0].PlanPath != "0") {
			t.Fatalf("outer occurrence changed: %+v", issue)
		}
	}
}

func TestWhereResidualOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		indexes   []pgdb.Index
		missing   int
	}{
		{"served conjunct", `SELECT id FROM users WHERE user_id=10 AND abs(age)=1`, []pgdb.Index{catalogTestIndex("btree", "user_id")}, 0},
		{"independent missing column", `SELECT id FROM users WHERE abs(age)=1 AND status=1`, []pgdb.Index{catalogTestIndex("btree", "id")}, 1},
		{"composite served prefix", `SELECT id FROM users WHERE id=1 AND abs(age)=2`, []pgdb.Index{catalogTestIndex("btree", "id", "age")}, 0},
		{"OR served sibling", `SELECT id FROM users WHERE user_id=10 OR abs(age)=1`, []pgdb.Index{catalogTestIndex("btree", "user_id"), catalogTestIndex("btree", "age")}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := migrationDynamicContext(t, tc.sql)
			ctx.Relations[0].Indexes = tc.indexes
			ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Seq Scan", Schema: "public", Relation: "users", Alias: "users", PlanRows: 20000, Conditions: []explain.Condition{{Kind: "Filter", Expression: "abs(age) = 1"}}}}
			got := NewRegistry(predicateExpressionRule{}, whereColumnWithoutIndexRule{}, sequentialScanRule{minimumRows: 1000}).Analyze(ctx)
			if counts := rules(got); counts["PG.PREDICATE_EXPRESSION"] != 1 || counts["PG.WHERE_COLUMN_WITHOUT_INDEX"] != tc.missing || counts["PG.SEQUENTIAL_SCAN"] != 1 {
				t.Fatalf("residual/independent ownership: %v", counts)
			}
			for _, issue := range got {
				if issue.Rule == "PG.PREDICATE_EXPRESSION" && (issue.Column != "age" || issue.Severity != analysis.SeverityWarning || issue.Location == nil || issue.DescriptionRef.ID == predicateObservedScanMessage.ID || !predicateTargetsAreSyntaxOnly(issue)) {
					t.Fatalf("residual borrowed native scan evidence: %+v", issue)
				}
				if issue.Rule == "PG.WHERE_COLUMN_WITHOUT_INDEX" && issue.Column != "status" {
					t.Fatalf("covered conjunct reported missing: %+v", issue)
				}
			}
		})
	}
}

func TestTwoJoinExpressionFactsKeepOwnSides(t *testing.T) {
	ctx := migrationDynamicContext(t, `SELECT u.id FROM users u JOIN orders o ON abs(u.age)=o.age AND abs(o.id)=u.id`)
	ctx.Plan = migrationAuditJoinPlan()
	got := NewRegistry(predicateExpressionRule{}).Analyze(ctx)
	if len(got) != 2 {
		t.Fatalf("expected both JOIN facts: %+v", got)
	}
	sides := map[string]string{}
	for _, issue := range got {
		if issue.Severity != analysis.SeverityWarning || issue.Location == nil || issue.Clause != "JOIN_ON" {
			t.Fatalf("JOIN fact severity/location: %+v", issue)
		}
		for _, condition := range ctx.Statement.Conditions {
			if condition.Kind == parser.ConditionPredicateExpression && condition.Location.StartOffset == issue.Location.StartOffset && condition.Location.EndOffset == issue.Location.EndOffset {
				sides[condition.Column.Relation.Value] = condition.Column.Column.Value
			}
		}
	}
	if !reflect.DeepEqual(sides, map[string]string{"u": "age", "o": "id"}) {
		t.Fatalf("both-side facts lost alias identity: %v", sides)
	}
}

func TestUnknownChosenIndexPreservesStaticFact(t *testing.T) {
	ctx := whereIndexContext(t, `SELECT id FROM events WHERE abs(id)=1`, catalogTestIndex("btree", "id"))
	ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Index Scan", Schema: "public", Relation: "events", Alias: "events", IndexName: "idx_not_in_metadata", PlanRows: 20000}}
	before := predicateExpressionRule{}.Analyze(ctx)
	if len(before) != 1 || before[0].Source != analysis.IssueSourceAST || before[0].Column != "id" || before[0].Severity != analysis.SeverityWarning {
		t.Fatalf("static fact missing: %+v", before)
	}
	got := NewRegistry(predicateExpressionRule{}, sequentialScanRule{minimumRows: 1000}).Analyze(ctx)
	if len(got) != 1 || got[0].DescriptionRef.ID != before[0].DescriptionRef.ID || got[0].Severity != before[0].Severity || got[0].Source != before[0].Source || !predicateTargetsAreSyntaxOnly(got[0]) {
		t.Fatalf("unknown native index fabricated blocked-index/scan evidence: %+v", got)
	}
}
