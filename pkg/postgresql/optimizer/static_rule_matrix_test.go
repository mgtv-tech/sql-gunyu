package optimizer_test

import (
	"errors"
	pgquery "github.com/pganalyze/pg_query_go/v6"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/internal/postgresqltestworkload"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

// TestStaticRuleScenarioMatrix ports every static source ID. It checks independent
// physical occurrence counts before any per-binding loop, so missing relations
// cannot make the binding assertions pass vacuously. Only AST rules are called;
// no DB connection or environment variables are read.
func TestStaticRuleScenarioMatrix(t *testing.T) {
	cases := postgresqltestworkload.MySQLStaticCases()
	if len(cases) != 267 {
		t.Fatalf("static source count=%d want 267", len(cases))
	}
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	policy := optimizer.DefaultRulePolicy()
	policy.InListMaximumItems = 20 // Source policy, not a production-default change.
	policy.ForbiddenFunctions = []string{"clock_timestamp"}
	seen := map[string]bool{}
	for _, tc := range cases {
		if seen[tc.SourceID] {
			t.Fatalf("duplicate source %s", tc.SourceID)
		}
		seen[tc.SourceID] = true
		t.Run(tc.SourceID, func(t *testing.T) {
			statement, err := parser.Parse(tc.SQL)
			if tc.Error != "" {
				if err == nil || statement != nil {
					t.Fatalf("want %s rejection, statement=%v error=%v", tc.Error, statement, err)
				}
				switch tc.Error {
				case "syntax":
					var target *parser.SyntaxError
					if !errors.As(err, &target) {
						t.Fatalf("wrong syntax error: %T", err)
					}
				case "multiple":
					var target *parser.MultipleStatementsError
					if !errors.As(err, &target) || target.Count != 2 {
						t.Fatalf("multiple statement contract: %v", err)
					}
				case "parameter":
					var target *parser.ParameterizedSQLError
					if !errors.As(err, &target) || target.Number != 1 || target.Location.StartOffset != strings.Index(tc.SQL, "$1") {
						t.Fatalf("parameter contract: %v", err)
					}
				default:
					t.Fatalf("unknown rejection contract %q", tc.Error)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if string(statement.Kind) != tc.Kind || len(statement.QueryBlocks) != tc.QueryBlocks {
				t.Fatalf("kind/blocks=%s/%d want %s/%d", statement.Kind, len(statement.QueryBlocks), tc.Kind, tc.QueryBlocks)
			}
			for i, block := range statement.QueryBlocks {
				if block.ID != i || (i == 0 && block.ParentID != -1) || (i > 0 && (block.ParentID < 0 || block.ParentID >= i)) {
					t.Fatalf("namespace ownership: %+v", statement.QueryBlocks)
				}
			}
			metadata := []parser.RelationMetadata{}
			ids := map[string]uint32{}
			for _, name := range tc.Relations {
				if ids[name] != 0 {
					continue
				}
				parts := strings.Split(name, ".")
				oid := uint32(100 + len(ids))
				ids[name] = oid
				ns := uint32(10)
				if parts[0] == "db1" {
					ns = 11
				}
				if parts[0] == "db2" {
					ns = 12
				}
				metadata = append(metadata, parser.RelationMetadata{OID: oid, NamespaceOID: ns, Schema: parts[0], Name: parts[1]})
			}
			bound, err := parser.Bind(statement, metadata, []string{"public"})
			if err != nil {
				t.Fatal(err)
			}
			actual := []string{}
			for _, ref := range bound.Relations {
				if ref.Reference.QueryBlockID < 0 || ref.Reference.QueryBlockID >= tc.QueryBlocks {
					t.Fatalf("invalid binding scope: %+v", ref)
				}
				if ref.IsCTE {
					if ref.OID != 0 {
						t.Fatal("CTE must not bind physical OID")
					}
					continue
				}
				schema := ref.Reference.Schema.Value
				if schema == "" {
					schema = "public"
				}
				name := schema + "." + ref.Reference.Name.Value
				actual = append(actual, name)
				if ref.OID != ids[name] || ref.OID == 0 {
					t.Fatalf("wrong physical identity: %+v", ref)
				}
				loc := ref.Reference.Location
				if loc.StartOffset < 0 || loc.EndOffset > len(tc.SQL) || loc.EndOffset <= loc.StartOffset {
					t.Fatalf("invalid source location: %+v", loc)
				}
			}
			sort.Strings(actual)
			if !reflect.DeepEqual(actual, tc.Relations) {
				t.Fatalf("physical relation multiset=%v want %v", actual, tc.Relations)
			}
			// Query-shape contracts are independent of whether a rule is positive.
			if statement.HasFeature(parser.FeatureCTE) != strings.HasPrefix(tc.SQL, "WITH") {
				t.Fatal("WITH namespace was lost")
			}
			if statement.HasFeature(parser.FeatureSetOperation) != strings.Contains(tc.SQL, "UNION") {
				t.Fatal("UNION set operation was lost")
			}
			if tc.Family == "join_static.cross_schema" {
				namespaces := map[uint32]bool{}
				for _, ref := range bound.Relations {
					if !ref.IsCTE {
						namespaces[ref.NamespaceOID] = true
					}
				}
				want := 2
				if tc.Variant == "negative" {
					want = 1
				}
				if len(namespaces) != want {
					t.Fatalf("schema identities=%v want %d", namespaces, want)
				}
			}
			if tc.Family == "groupby_orderby.groupby_nondeterministic" && len(statement.GroupByTerms) != 1 {
				t.Fatalf("GROUP BY id missing: %+v", statement.GroupByTerms)
			}
			if tc.Family == "where_audit.no_where" && statement.WherePresent != (tc.Variant == "negative") {
				t.Fatalf("root WHERE ownership=%v", statement.WherePresent)
			}
			if strings.Contains(tc.SourceID, "robustness.") {
				assertMySQLRobustnessShape(t, tc, statement)
			}
			texts := map[string][]string{}
			for _, language := range []string{"", "en", "zh-CN", "zz"} {
				issues := optimizer.AnalyzeStaticWithCatalogAndPolicies(statement, language, catalog, policy, analysis.DefaultDiagnosticPolicy())
				if tc.SourceID == "static.select_star.absent" && len(issues) != 0 {
					t.Fatalf("explicit projection must retain the empty issue collection: %+v", issues)
				}
				selected := []string{}
				for _, issue := range issues {
					if issue.Rule != tc.Rule {
						continue
					}
					if issue.Source != analysis.IssueSourceAST || issue.Type != strings.TrimPrefix(tc.Rule, "PG.") || issue.Location == nil || issue.Description.Text == "" {
						t.Fatalf("stable diagnostic fields: %+v", issue)
					}
					for _, suggestion := range issue.Suggestions {
						if suggestion.Action != nil {
							t.Fatalf("unproven executable action: %+v", suggestion)
						}
					}
					if tc.SourceID == "static.select_star.message" {
						want := "Avoid selecting every column when only a subset is needed."
						if language == "zh-CN" {
							want = "仅需要部分列时应避免选择所有列。"
						}
						if issue.Description.Text != want || issue.Severity != analysis.SeverityNotice || issue.Clause != "SELECT" {
							t.Fatalf("localized SELECT_STAR stable contract: %+v", issue)
						}
					}
					selected = append(selected, issue.Description.Text)
				}
				if tc.Rule != "" && len(selected) != tc.Count {
					t.Fatalf("%s rule %s count=%d want %d; issues=%v", language, tc.Rule, len(selected), tc.Count, issues)
				}
				texts[language] = selected
			}
			if !reflect.DeepEqual(texts[""], texts["en"]) || !reflect.DeepEqual(texts["zz"], texts["en"]) {
				t.Fatal("default/unknown locale must fall back to English")
			}
			if tc.Count > 0 && tc.Rule != "" && reflect.DeepEqual(texts["en"], texts["zh-CN"]) {
				t.Fatal("Chinese message was not localized")
			}
		})
	}
	if optimizer.DefaultRulePolicy().InListMaximumItems != 100 {
		t.Fatal("source policy changed PG default")
	}
}

func TestStaticUnaryNotPositive(t *testing.T) {
	const sourceID = "static.legacy.where_audit.index_invalid_not.minimal"
	var sql string
	for _, c := range postgresqltestworkload.MySQLStaticCases() {
		if c.SourceID == sourceID {
			if c.Rule != "PG.PREDICATE_EXPRESSION" || c.Count != 1 {
				t.Fatal("source positive diagnosis must stay positive after dialect mapping")
			}
			sql = c.SQL
		}
	}
	if sql != "SELECT id FROM users WHERE NOT (id <> 0) = TRUE" {
		t.Fatal("MySQL unary numeric ! coercion was not preserved")
	}
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	statement, err := parser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	for _, language := range []string{"", "en", "zh-CN", "zz"} {
		issues := optimizer.AnalyzeStaticWithCatalogAndPolicies(statement, language, catalog, optimizer.DefaultRulePolicy(), analysis.DefaultDiagnosticPolicy())
		if len(issues) != 1 {
			t.Fatalf("%s expression diagnostics=%d want1", language, len(issues))
		}
		issue := issues[0]
		if issue.Rule != "PG.PREDICATE_EXPRESSION" || issue.Type != "PREDICATE_EXPRESSION" || issue.Source != analysis.IssueSourceAST || issue.Category != "PERFORMANCE" || issue.Severity != analysis.SeverityWarning || issue.Clause != "WHERE" || issue.Table != "users" || issue.Column != "id" {
			t.Fatalf("positive diagnostic semantic fields: %+v", issue)
		}
		start := strings.Index(sql, "id <>")
		if issue.Location == nil || issue.Location.StartOffset != start || issue.Location.EndOffset != start+2 || issue.Location.Line != 1 || issue.Location.Column != start+1 {
			t.Fatalf("diagnosis must point to predicate id, not the SELECT id: %+v", issue.Location)
		}
		if issue.DescriptionRef == nil || issue.DescriptionRef.ID != "PGPredicateExpressionDescription" || (len(issue.Targets) != 1 || issue.Targets[0].PlanPath != "" || issue.Targets[0].BindingStatus != analysis.BindingUnresolved || issue.Targets[0].QueryBlockID != "qb:0") || len(issue.Evidence) != 0 {
			t.Fatal("AST advisory lost message identity or invented native access evidence")
		}
		want := "A predicate applies a function or expression to a column-bearing operand; an ordinary direct-column access path cannot be assumed."
		if language == "zh-CN" {
			want = "谓词对包含列的操作数应用了函数或表达式，因此不能假定可使用普通的直接列访问路径。"
		}
		if issue.Description.Text != want || len(issue.Suggestions) != 1 {
			t.Fatalf("%s localized diagnosis=%+v", language, issue)
		}
		advice := issue.Suggestions[0]
		if advice.ID != "PG.PREDICATE_EXPRESSION.REVIEW_ACCESS_PATH" || advice.Type != analysis.SuggestionConfiguration || advice.Action != nil || advice.SummaryRef == nil || advice.SummaryRef.ID != "PGPredicateExpressionSummary" || advice.ReasonRef == nil || advice.ReasonRef.ID != "PGPredicateExpressionReason" {
			t.Fatalf("access-path advisory became an executable or unconditional index conclusion: %+v", advice)
		}
	}
	// A direct equality uses no column-bearing expression. The advisory must
	// not be emitted merely because its result can equal the adapted predicate.
	negative, err := parser.Parse("SELECT id FROM users WHERE id = 0")
	if err != nil {
		t.Fatal(err)
	}
	for _, issue := range optimizer.AnalyzeStaticWithCatalogAndPolicies(negative, "en", catalog, optimizer.DefaultRulePolicy(), analysis.DefaultDiagnosticPolicy()) {
		if issue.Rule == "PG.PREDICATE_EXPRESSION" {
			t.Fatal("ordinary equality was treated as an expression access predicate")
		}
	}
}

func assertMySQLRobustnessShape(t *testing.T, tc postgresqltestworkload.MySQLStaticCase, s *parser.Statement) {
	t.Helper()
	// These independent invariants upgrade source error/IO-only smoke tests.
	windows := map[string]string{"26": "row_number", "27": "rank", "28": "dense_rank", "29": "sum", "30": "avg", "60": "row_number"}
	number := strings.Split(strings.TrimPrefix(tc.SourceID, "static.legacy.robustness."), "-")[0]
	if function, ok := windows[number]; ok {
		calls := 0
		for _, call := range s.FunctionCalls {
			if call.Name == function {
				calls++
			}
		}
		if calls != 1 {
			t.Fatalf("window function %s calls=%d", function, calls)
		}
		facts := 0
		for _, fact := range s.QueryDMLFacts {
			if fact.Kind != parser.QueryDMLWindow {
				continue
			}
			facts++
			wantPartition := number != "27" && number != "28"
			wantOrder := number != "29"
			wantFrame := number == "30"
			if fact.FunctionName != function || fact.HasPartition != wantPartition || fact.HasOrder != wantOrder || fact.ExplicitFrame != wantFrame {
				t.Fatalf("window partition/order/frame: %+v", fact)
			}
		}
		if number == "29" || number == "30" {
			// The public skeleton records aggregate calls, while PostgreSQL's
			// native AST owns their window frame. Do not invent a ranking fact.
			native, err := pgquery.Parse(tc.SQL)
			if err != nil {
				t.Fatal(err)
			}
			over := native.Stmts[0].Stmt.GetSelectStmt().TargetList[1].GetResTarget().Val.GetFuncCall().GetOver()
			wantOrder := 0
			if number == "30" {
				wantOrder = 1
			}
			if over == nil || len(over.PartitionClause) != 1 || len(over.OrderClause) != wantOrder {
				t.Fatalf("aggregate window shape: %+v", over)
			}
			if number == "30" && (over.StartOffset == nil || over.StartOffset.GetAConst().GetIval().Ival != 2) {
				t.Fatal("moving average ROWS 2 PRECEDING boundary lost")
			}
		} else if facts != 1 {
			t.Fatalf("window facts=%d want 1", facts)
		}
	}
	expectedSets := map[string][]bool{"23": {true}, "24": {false}, "31": {false}, "32": {true}, "33": {true, true}, "34": {false}, "35": {false}, "60": {true}}
	if want, ok := expectedSets[number]; ok {
		got := []bool{}
		for _, op := range s.SetOperations {
			if op.Operation != "UNION" {
				t.Fatalf("wrong set operation: %+v", op)
			}
			got = append(got, op.All)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("UNION ALL/distinct=%v want %v", got, want)
		}
	}
	if number == "15" && (len(s.JoinClauses) != 1 || !s.JoinClauses[0].HasUsing) {
		t.Fatal("USING namespace missing")
	}
	if number == "39" {
		found := false
		for _, c := range s.Conditions {
			if c.Kind == parser.ConditionNotInSubquery {
				found = true
			}
		}
		if !found {
			t.Fatal("NOT IN NULL-sensitive condition lost")
		}
	}
	if number == "46" && (!s.InsertColumnsSpecified || s.InsertTargetColumnCount != 3 || !reflect.DeepEqual(s.InsertRowValueCounts, []int{3})) {
		t.Fatal("INSERT target/value cardinality lost")
	}
	if number == "47" && (!s.InsertSelectSource || s.InsertTargetColumnCount != 2) {
		t.Fatal("INSERT SELECT source/target scope lost")
	}
	if (number == "48" || number == "49") && !s.WherePresent {
		t.Fatal("DML predicate scope lost")
	}
	if number == "54" {
		if !s.Relations[0].Name.Quoted {
			t.Fatal("quoted relation lost")
		}
		for _, c := range s.ProjectionColumns {
			if !c.Column.Quoted {
				t.Fatal("quoted column lost")
			}
		}
	}
}
