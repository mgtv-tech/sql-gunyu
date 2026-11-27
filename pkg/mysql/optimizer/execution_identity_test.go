package optimizer

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"

	"errors"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func TestTraditionalExplainIterationFailureIsNotSuccess(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	failure := errors.New("interrupted rows")
	mock.ExpectQuery("EXPLAIN test").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1).RowError(0, failure))
	rows, err := sqlDB.Query("EXPLAIN test")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got, err := parseExplainRows(&db.DBContext{}, rows, DefaultRulePolicy())
	if !errors.Is(err, failure) || got != nil {
		t.Fatalf("partial rows treated as complete: rows=%v err=%v", got, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestReportKeepsRepeatedPredicateLocations(t *testing.T) {
	queries := []string{
		"SELECT id FROM demo.orders WHERE note = NULL OR note = NULL",
		"SELECT  id FROM demo.orders WHERE  note = NULL OR note = NULL",
	}
	for _, sql := range queries {
		var want []string
		for _, lang := range []string{"en", "zh"} {
			facts, err := NewOptimizer().AnalyzeStatic(sql, lang)
			if err != nil {
				t.Fatal(err)
			}
			report := BuildPublicReport(facts, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
			var ids []string
			for _, issue := range report.Issues {
				if issue.Code == string(IssueWhereCompareNull) {
					ids = append(ids, issue.ID)
				}
			}
			if len(ids) != 2 || ids[0] == ids[1] {
				t.Fatalf("distinct predicate identities = %v", ids)
			}
			if want == nil {
				want = ids
			} else if ids[0] != want[0] || ids[1] != want[1] {
				t.Fatalf("language changed report identities: %v != %v", ids, want)
			}
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestReportIssueIdentityBindingAndLocation(t *testing.T) {
	ids := func(sql, schema string, mode int) []string {
		t.Helper()
		facts, err := NewOptimizer().AnalyzeStatic(sql, "en", WithAnalyzeDefaultDatabase(schema), WithAnalyzeCanonicalizer(relation.MustCanonicalizer(mode)))
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, issue := range facts.Issues {
			if issue.Type == IssueWhereCompareNull {
				out = append(out, reportIssueID(issue))
			}
		}
		sort.Strings(out)
		return out
	}
	a := ids("SELECT id FROM orders WHERE id = 1 AND note = NULL", "demo", 0)
	b := ids("SELECT id FROM orders WHERE id = 123456789 AND note = NULL", "demo", 0)
	if len(a) != 1 || len(b) != 1 {
		t.Fatalf("literal length changed diagnosis count: %v %v", a, b)
	}
	if reflect.DeepEqual(a, ids("SELECT id FROM orders WHERE id = 1 AND note = NULL", "", 0)) {
		t.Fatal("unresolved and bound targets were equated")
	}
	if reflect.DeepEqual(a, ids("SELECT id FROM orders WHERE id = 1 AND note = NULL", "other", 0)) {
		t.Fatal("schema changed without changing identity")
	}
	for _, mode := range []int{0, 1, 2} {
		upper := ids("SELECT id FROM Orders WHERE note = NULL", "Demo", mode)
		lower := ids("SELECT id FROM orders WHERE note = NULL", "demo", mode)
		if reflect.DeepEqual(upper, lower) != (mode != 0) {
			t.Fatalf("case mode %d not respected: %v %v", mode, upper, lower)
		}
	}
	branches := ids("SELECT id FROM orders a WHERE a.note = NULL UNION ALL SELECT id FROM orders b WHERE b.note = NULL", "demo", 0)
	if len(branches) != 2 || branches[0] == branches[1] {
		t.Fatalf("branches collapsed: %v", branches)
	}
}

func TestPreparedAnalysisKeepsMixedOnlineChecks(t *testing.T) {
	o := NewOptimizer()
	p, err := o.PrepareAnalysis(context.Background(), "SELECT id FROM orders WHERE note = NULL", "en", WithAnalyzeDefaultDatabase("demo"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := &AnalyzeContext{completedChecks: p.completedChecks}
	for _, name := range []string{"where_audit.compare_null", "sql_style.select_star", "join_static.on_op_col"} {
		if ctx.IsEnabled(name) {
			t.Errorf("completed static check enabled: %s", name)
		}
	}
	for _, name := range []string{"where_audit.check_index_val_type", "dml.insert_autoincrement", "join_static.on_col_type", "groupby_orderby.orderby_column_length"} {
		if !ctx.IsEnabled(name) {
			t.Errorf("online check suppressed: %s", name)
		}
	}
}

func TestPreparedMixedRuleRunsOnlineTypeChecksWithoutRepeatingNullCheck(t *testing.T) {
	const sql = "SELECT a.id FROM users a JOIN orders b ON a.id = b.user_id WHERE a.note = NULL"
	p, err := NewOptimizer().PrepareAnalysis(context.Background(), sql, "en", WithAnalyzeDefaultDatabase(testRelationDatabase()))
	if err != nil {
		t.Fatal(err)
	}
	var original *Issue
	for _, issue := range p.StaticFacts().Issues {
		if issue.Type == IssueWhereCompareNull {
			original = issue
		}
	}
	if original == nil {
		t.Fatal("missing offline NULL diagnosis")
	}
	infos := map[string]*db.TableInfo{
		"users":  newJoinStaticTableInfo("users", []joinStaticCol{{name: "id", dataType: "bigint", columnType: "bigint(20)"}, {name: "note", dataType: "varchar", columnType: "varchar(64)"}}, "id"),
		"orders": newJoinStaticTableInfo("orders", []joinStaticCol{{name: "user_id", dataType: "varchar", columnType: "varchar(64)"}}, ""),
	}
	ctx, _ := newJoinStaticDBCheckContext(t, sql, infos)
	ctx.DBCtx = &db.DBContext{}
	ctx.completedChecks = p.completedChecks
	online := runConnectedRules(ctx, []Rule{&WhereAuditRule{}, &JoinStaticRule{}})
	if !hasIssue(flattenRuleResults(online), IssueJoinOnColTypeMismatch) {
		t.Fatal("mixed rule lost online type check")
	}
	if hasIssue(flattenRuleResults(online), IssueWhereCompareNull) {
		t.Fatal("completed NULL check ran again")
	}
	issues := flattenRuleResults(append(p.enrichStaticResults(ctx), online...))
	populateIssueRelations(ctx, issues)
	count := 0
	for _, issue := range issues {
		if issue.Type == IssueWhereCompareNull {
			count++
			if issue != original {
				t.Fatal("online stage did not reuse the recorded AST diagnosis")
			}
		}
	}
	if count != 1 {
		t.Fatalf("NULL occurrences=%d", count)
	}
}

func TestImprovementIdentityExcludesRecommendationEvidence(t *testing.T) {
	origin := evaluationOrigin{ID: "first-candidate", Rule: "table_index", Target: OpportunityTarget{Relation: RelationRef{Database: "demo", Table: "orders"}, TableAlias: "o", QueryBlockID: 1, Clause: "PLAN"}}
	want := improvementOccurrenceIdentity(origin)
	origin.ID, origin.Rule, origin.Target.ExprSQL = "second-candidate", "other_producer", "id = 12345"
	if improvementOccurrenceIdentity(origin) != want {
		t.Fatal("optional candidate evidence changed the diagnosis identity")
	}
	origin.Target.QueryBlockID = 2
	if improvementOccurrenceIdentity(origin) == want {
		t.Fatal("different query blocks collapsed")
	}
}

func TestReportLocalLocationsPreserveDistinctFindings(t *testing.T) {
	cases := []struct {
		name, sql string
		kind      IssueType
		count     int
	}{
		{"repeated predicates", "SELECT id FROM orders WHERE note = NULL OR note = NULL", IssueWhereCompareNull, 2},
		{"reversed predicates", "SELECT id FROM orders WHERE NULL = note OR NULL = note", IssueWhereCompareNull, 2},
		{"union predicates", "SELECT id FROM orders WHERE note = NULL UNION ALL SELECT id FROM orders WHERE note = NULL", IssueWhereCompareNull, 2},
		{"nested queries without filters", "SELECT id, (SELECT id FROM orders) FROM orders", IssueWhereNoWhere, 2},
		{"nested query without filters", "SELECT id FROM orders WHERE id IN (SELECT id FROM orders)", IssueWhereNoWhere, 1},
		{"valid null predicates", "SELECT id FROM orders WHERE note IS NULL OR note IS NOT NULL", IssueWhereCompareNull, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			facts, err := NewOptimizer().AnalyzeStatic(tc.sql, "en", WithAnalyzeDefaultDatabase("demo"))
			if err != nil {
				t.Fatal(err)
			}
			report := BuildPublicReport(facts, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			ids, locations := map[string]bool{}, map[int]bool{}
			for _, issue := range report.Issues {
				if issue.Code != string(tc.kind) {
					continue
				}
				if issue.ID == "" || ids[issue.ID] {
					t.Fatalf("duplicate or empty report ID: %s", issue.ID)
				}
				ids[issue.ID] = true
				if len(issue.Targets) != 1 || issue.Targets[0].Location == nil {
					t.Fatalf("missing source location: %+v", issue.Targets)
				}
				location := issue.Targets[0].Location
				if locations[location.StartOffset] {
					t.Fatalf("distinct findings share offset %d", location.StartOffset)
				}
				locations[location.StartOffset] = true
			}
			if len(ids) != tc.count {
				t.Fatalf("%s count = %d, want %d", tc.kind, len(ids), tc.count)
			}
			wire, err := json.Marshal(report)
			if err != nil {
				t.Fatal(err)
			}
			for _, field := range []string{"query_block_path", "occurrence_path"} {
				if strings.Contains(string(wire), field) {
					t.Fatalf("report still emits structural path %s", field)
				}
			}
		})
	}
}

func TestReportLocalDeduplicationUsesExistingLocations(t *testing.T) {
	base := Issue{Rule: "where_audit", Source: SourceAST, Type: IssueWhereCompareNull, Clause: "WHERE", Database: "demo", Table: "orders", Columns: []string{"note"}, ExplainLine: -1, StartOffset: 20, EndOffset: 21}
	for _, tc := range []struct {
		name   string
		change func(*Issue)
		count  int
	}{
		{"same location", func(i *Issue) { i.Message = "another rendering" }, 1},
		{"different predicate", func(i *Issue) { i.StartOffset = 40; i.EndOffset = 41 }, 2},
		{"different query block", func(i *Issue) { i.QueryBlockID = 2 }, 2},
		{"different alias", func(i *Issue) { i.TableAlias = "other" }, 2},
		{"different plan access", func(i *Issue) { i.PlanPath = "nested_loop/1"; i.ExplainLine = 2 }, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, second := base, base
			tc.change(&second)
			got := deduplicateIssues([]*Issue{&first, &second})
			if len(got) != tc.count {
				t.Fatalf("deduplicated count = %d, want %d", len(got), tc.count)
			}
			if tc.count == 2 && reportIssueID(got[0]) == reportIssueID(got[1]) {
				t.Fatal("distinct locations share a report ID")
			}
		})
	}

	t.Run("multiple scalar subqueries preserve distinct offsets and report IDs", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			sql  string
			want int
		}{
			{
				name: "distinct and repeated select scalar subqueries",
				sql:  "SELECT id, (SELECT MAX(id) FROM orders) a1, (SELECT MAX(id) FROM users) a2, (SELECT MAX(id) FROM orders) a3 FROM users WHERE id < 10",
				want: 3,
			},
			{
				name: "repeated where scalar subqueries",
				sql:  "SELECT id FROM users WHERE id = (SELECT MAX(id) FROM orders) AND age = (SELECT MAX(id) FROM orders)",
				want: 2,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rawStmt, err := parser.ParseOneStmt(tc.sql)
				if err != nil {
					t.Fatalf("parse failed: %v", err)
				}
				stmt := parser.ConvertTiDBStmtToCustom(rawStmt)
				ctx := &AnalyzeContext{
					SQL:          tc.sql,
					Stmt:         stmt,
					Language:     "en",
					Schema:       "demo",
					EnabledRules: map[string]bool{"subquery.no_scalar_subquery": true},
				}
				res := (&SubqueryRule{}).Analyze(ctx)
				for _, issue := range res.Issues {
					issue.Rule = "subquery"
				}
				populateIssueLocations(tc.sql, res.Issues)
				deduped := deduplicateIssues(res.Issues)
				facts := &OptimizeResult{SQL: tc.sql, Language: "en", Database: "demo", Issues: deduped}
				report := BuildPublicReport(facts, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
				if err := report.ValidateReferences(); err != nil {
					t.Fatalf("ValidateReferences failed: %v", err)
				}
				if len(report.Issues) != tc.want {
					t.Fatalf("scalar subquery issue count = %d, want %d", len(report.Issues), tc.want)
				}
				offsets := map[int]bool{}
				for _, issue := range report.Issues {
					if issue.Location == nil || issue.Location.StartOffset <= 0 {
						t.Fatalf("missing source location on scalar subquery issue: %+v", issue)
					}
					if offsets[issue.Location.StartOffset] {
						t.Fatalf("duplicate StartOffset %d across distinct scalar subqueries", issue.Location.StartOffset)
					}
					offsets[issue.Location.StartOffset] = true
				}
			})
		}
	})
}
