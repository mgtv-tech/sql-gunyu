package rules

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreresult "git.imgo.tv/ft/sql-gunyu/pkg/internal/core/result"
	sqlfacts "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/facts"
)

func TestAnalyzeFactsRunsPhase5Rules(t *testing.T) {
	facts := &sqlfacts.StatementFacts{
		Kind:        sqlfacts.StmtSelect,
		Tables:      []sqlfacts.TableRef{{Schema: "public", Name: "users", Alias: "u"}},
		SelectStars: []sqlfacts.SelectStarRef{{Table: "u"}},
		InPredicates: []sqlfacts.InPredicateFact{{
			Column:     sqlfacts.ColumnRef{Table: "u", Name: "status"},
			ValueCount: 4,
		}},
		Joins: []sqlfacts.JoinFact{{
			Type:       sqlfacts.JoinInner,
			LeftTable:  "u",
			RightTable: "orders",
		}},
		Limit: &sqlfacts.LimitFact{
			Limit:     101,
			Offset:    51,
			HasLimit:  true,
			HasOffset: true,
		},
	}

	issues := AnalyzeFacts(&AnalyzeContext{
		Engine: "postgresql",
		Input:  "SELECT * FROM users u JOIN orders ON true LIMIT 101 OFFSET 51",
		Facts:  facts,
		Config: &Config{
			MaxSQLLength:              10,
			MaxWhereInItems:           3,
			MaxLimitCount:             100,
			LargeOffsetWarnThreshold:  50,
			LargeOffsetErrorThreshold: 500,
		},
	})

	for _, issueType := range []string{
		"select_star",
		"limit_no_order_by",
		"sql_length",
		"where_in_too_many",
		"limit_exceed",
		"limit_no_use_offset",
		"limit_offset_exceed",
		"join_no_condition",
	} {
		if !hasIssueType(issues, issueType) {
			t.Fatalf("expected issue type %q in %#v", issueType, issues)
		}
	}

	if got := issueByType(issues, "limit_offset_exceed").Severity; got != coreresult.SeverityWarning {
		t.Fatalf("unexpected offset severity: %v", got)
	}
	if got := issueByType(issues, "select_star").Resource.Names; len(got) != 2 || got[0] != "public" || got[1] != "users" {
		t.Fatalf("unexpected select_star resource: %#v", got)
	}
}

func TestAnalyzeFactsRunsAdditionalSQLStyleRules(t *testing.T) {
	issues := AnalyzeFacts(&AnalyzeContext{
		Engine: "postgresql",
		Input:  "SELECT trim(name) FROM users WHERE id IN (SELECT user_id FROM orders) AND status = ' active ' LIMIT 10 OFFSET 1",
		Facts: &sqlfacts.StatementFacts{
			Kind:   sqlfacts.StmtSelect,
			Tables: []sqlfacts.TableRef{{Name: "users"}},
			InPredicates: []sqlfacts.InPredicateFact{{
				Column:   sqlfacts.ColumnRef{Name: "id"},
				Subquery: true,
			}},
			FunctionCalls:  []sqlfacts.FunctionCallFact{{Name: "trim"}},
			StringLiterals: []sqlfacts.StringLiteralFact{{Value: " active "}},
			Limit:          &sqlfacts.LimitFact{Limit: 10, Offset: 1, HasLimit: true, HasOffset: true},
		},
		Config: &Config{
			ForbiddenFunctions: []string{"pg_catalog.trim"},
		},
	})

	for _, issueType := range []string{
		"where_in_no_where",
		"limit_no_use_offset",
		"forbid_func",
		"value_string_space",
	} {
		if !hasIssueType(issues, issueType) {
			t.Fatalf("expected issue type %q in %#v", issueType, issues)
		}
	}
}

func TestAnalyzeFactsFlagsWhereAuditRules(t *testing.T) {
	facts := &sqlfacts.StatementFacts{
		Kind:   sqlfacts.StmtSelect,
		Tables: []sqlfacts.TableRef{{Name: "users", Alias: "u"}, {Name: "orders", Alias: "o"}},
		LikePredicates: []sqlfacts.LikePredicateFact{
			{Column: sqlfacts.ColumnRef{Table: "u", Name: "name"}, Pattern: "%ann", HasWildcard: true, LeadingWildcard: true},
			{Column: sqlfacts.ColumnRef{Table: "o", Name: "status"}, Pattern: "paid"},
		},
		NullComparisons: []sqlfacts.NullComparisonFact{{Column: sqlfacts.ColumnRef{Table: "u", Name: "deleted_at"}, Operator: "="}},
		OrPredicates: []sqlfacts.OrPredicateFact{{
			LeftTables:  []string{"u"},
			RightTables: []string{"o"},
		}},
		ColumnOps: []sqlfacts.ColumnOpFact{{
			Column:    sqlfacts.ColumnRef{Table: "u", Name: "email"},
			Kind:      sqlfacts.ExprFunction,
			Operation: "lower(...)",
		}},
		NegativePredicates: []sqlfacts.NegativePredicateFact{{
			Column:   sqlfacts.ColumnRef{Table: "u", Name: "role"},
			Operator: "NOT IN",
		}},
	}

	issues := AnalyzeFacts(&AnalyzeContext{
		Engine: "postgresql",
		Facts:  facts,
	})

	for _, issueType := range []string{
		"where_no_where",
		"where_like_fuzzy_match",
		"where_like_no_wildcard",
		"where_compare_null",
		"where_or_diff_table",
		"where_op_on_column",
		"where_index_invalid_not",
	} {
		if !hasIssueType(issues, issueType) {
			t.Fatalf("expected issue type %q in %#v", issueType, issues)
		}
	}

	disabled := AnalyzeFacts(&AnalyzeContext{
		Engine: "postgresql",
		Facts:  facts,
		Config: &Config{DisabledRules: map[string]bool{"where_audit": true}},
	})
	for _, issueType := range []string{"where_no_where", "where_like_fuzzy_match", "where_compare_null"} {
		if hasIssueType(disabled, issueType) {
			t.Fatalf("expected where_audit disable to suppress %s, got %#v", issueType, disabled)
		}
	}
}

func TestAnalyzeFactsFlagsUpdateDeleteWithoutWhere(t *testing.T) {
	for _, kind := range []sqlfacts.StatementKind{sqlfacts.StmtUpdate, sqlfacts.StmtDelete} {
		issues := AnalyzeFacts(&AnalyzeContext{
			Engine: "postgresql",
			Input:  string(kind),
			Facts: &sqlfacts.StatementFacts{
				Kind:   kind,
				Tables: []sqlfacts.TableRef{{Name: "users"}},
			},
		})

		if !hasIssueType(issues, "update_delete_no_where") {
			t.Fatalf("expected update_delete_no_where for %s, got %#v", kind, issues)
		}
	}
}

func TestAnalyzeFactsFlagsDMLRules(t *testing.T) {
	issues := AnalyzeFacts(&AnalyzeContext{
		Engine: "postgresql",
		Input:  "INSERT INTO users VALUES (1, 'alice')",
		Facts: &sqlfacts.StatementFacts{
			Kind:   sqlfacts.StmtInsert,
			Tables: []sqlfacts.TableRef{{Name: "users"}},
			Insert: &sqlfacts.InsertFact{
				Table: sqlfacts.TableRef{Name: "users"},
			},
		},
	})
	if !hasIssueType(issues, "insert_require_columns") {
		t.Fatalf("expected insert_require_columns, got %#v", issues)
	}

	lockIssues := AnalyzeFacts(&AnalyzeContext{
		Engine: "postgresql",
		Input:  "SELECT * FROM users FOR UPDATE",
		Facts: &sqlfacts.StatementFacts{
			Kind:   sqlfacts.StmtSelect,
			Tables: []sqlfacts.TableRef{{Name: "users"}},
			Locks:  []sqlfacts.LockFact{{Strength: sqlfacts.LockForUpdate}},
		},
	})
	if !hasIssueType(lockIssues, "lock_update") {
		t.Fatalf("expected lock_update, got %#v", lockIssues)
	}
}

func TestAnalyzeFactsFlagsGroupByOrderByRules(t *testing.T) {
	issues := AnalyzeFacts(&AnalyzeContext{
		Engine: "postgresql",
		Input:  "SELECT u.city, o.status, count(*) FROM users u JOIN orders o ON u.id = o.user_id GROUP BY u.city, lower(o.status), 1 ORDER BY lower(u.city), 'x', 2",
		Facts: &sqlfacts.StatementFacts{
			Kind: sqlfacts.StmtSelect,
			Tables: []sqlfacts.TableRef{
				{Name: "users", Alias: "u"},
				{Name: "orders", Alias: "o"},
			},
			GroupByItems: []sqlfacts.SortGroupItemFact{
				{Kind: sqlfacts.ExprColumn, Column: sqlfacts.ColumnRef{Table: "u", Name: "city"}, Tables: []string{"u"}},
				{Kind: sqlfacts.ExprFunction, Expression: "lower(...)", Tables: []string{"o"}},
				{Kind: sqlfacts.ExprOrdinal, Expression: "1", Ordinal: 1},
			},
			OrderByItems: []sqlfacts.SortGroupItemFact{
				{Kind: sqlfacts.ExprFunction, Expression: "lower(...)", Tables: []string{"u"}},
				{Kind: sqlfacts.ExprConstant, Expression: "x"},
				{Kind: sqlfacts.ExprOrdinal, Expression: "2", Ordinal: 2},
			},
		},
		Config: &Config{
			MaxGroupByItemsNotice:  3,
			MaxGroupByItemsWarning: 5,
			MaxOrderByItemsNotice:  3,
			MaxOrderByItemsWarning: 5,
		},
	})

	for _, issueType := range []string{
		"groupby_too_many_item",
		"groupby_op_on_item",
		"groupby_diff_table",
		"groupby_const_or_ordinal",
		"orderby_too_many_item",
		"orderby_op_on_item",
		"orderby_const_item",
		"orderby_not_column",
	} {
		if !hasIssueType(issues, issueType) {
			t.Fatalf("expected issue type %q in %#v", issueType, issues)
		}
	}
	if hasIssueType(issues, "groupby_no_order_by") {
		t.Fatalf("did not expect groupby_no_order_by when ORDER BY exists: %#v", issues)
	}
}

func TestAnalyzeFactsFlagsJoinStaticRules(t *testing.T) {
	issues := AnalyzeFacts(&AnalyzeContext{
		Engine: "postgresql",
		Input:  "SELECT id, * FROM users u JOIN orders o ON lower(u.email) = o.email JOIN payments p ON o.id = p.order_id WHERE status = 'paid'",
		Facts: &sqlfacts.StatementFacts{
			Kind: sqlfacts.StmtSelect,
			Tables: []sqlfacts.TableRef{
				{Name: "users", Alias: "u"},
				{Name: "orders", Alias: "o"},
				{Name: "payments", Alias: "p"},
			},
			SelectStars: []sqlfacts.SelectStarRef{{}},
			SelectCols:  []sqlfacts.ColumnRef{{Name: "id"}},
			HasWhere:    true,
			WhereCols:   []sqlfacts.ColumnRef{{Name: "status"}},
			Joins: []sqlfacts.JoinFact{
				{Type: sqlfacts.JoinInner, LeftTable: "u", RightTable: "o", HasOn: true, HasOnOpCol: true},
				{Type: sqlfacts.JoinInner, LeftTable: "o", RightTable: "p", HasOn: true},
			},
		},
		Config: &Config{MaxJoinTables: 2},
	})

	for _, issueType := range []string{
		"join_max_table",
		"join_where_col_no_alias",
		"join_field_no_alias",
		"join_field_wildcard",
		"join_on_op_col",
	} {
		if !hasIssueType(issues, issueType) {
			t.Fatalf("expected issue type %q in %#v", issueType, issues)
		}
	}
}

func TestAnalyzeFactsJoinStaticHonorsAliases(t *testing.T) {
	issues := AnalyzeFacts(&AnalyzeContext{
		Engine: "postgresql",
		Facts: &sqlfacts.StatementFacts{
			Kind:        sqlfacts.StmtSelect,
			Tables:      []sqlfacts.TableRef{{Name: "users", Alias: "u"}, {Name: "orders", Alias: "o"}},
			SelectStars: []sqlfacts.SelectStarRef{{}},
			Joins:       []sqlfacts.JoinFact{{LeftTable: "u", RightTable: "o"}},
		},
		Config: &Config{
			DisabledRules: map[string]bool{"join_static.field_wildcard": true},
			RuleConfig: &RuleConfig{SeverityOverrides: map[string]coreresult.Severity{
				"JOIN_NO_CONDITION": coreresult.SeverityError,
			}},
		},
	})

	if hasIssueType(issues, "join_field_wildcard") {
		t.Fatalf("expected join_static.field_wildcard disable to suppress wildcard issue, got %#v", issues)
	}
	issue := issueByType(issues, "join_no_condition")
	if issue == nil {
		t.Fatalf("expected join_no_condition, got %#v", issues)
	}
	if issue.Severity != coreresult.SeverityError {
		t.Fatalf("unexpected join_no_condition severity: %v", issue.Severity)
	}
}

func TestAnalyzeFactsFlagsGroupByWithoutOrderByAndHonorsAlias(t *testing.T) {
	issues := AnalyzeFacts(&AnalyzeContext{
		Engine: "postgresql",
		Facts: &sqlfacts.StatementFacts{
			Kind:         sqlfacts.StmtSelect,
			Tables:       []sqlfacts.TableRef{{Name: "users"}},
			GroupByItems: []sqlfacts.SortGroupItemFact{{Kind: sqlfacts.ExprColumn, Column: sqlfacts.ColumnRef{Table: "users", Name: "city"}, Tables: []string{"users"}}},
		},
		Config: &Config{
			DisabledRules: map[string]bool{"groupby_orderby.groupby_too_many_item": true},
			RuleConfig: &RuleConfig{
				SeverityOverrides: map[string]coreresult.Severity{
					"GROUPBY_NO_ORDER_BY": coreresult.SeverityWarning,
				},
			},
		},
	})

	if hasIssueType(issues, "groupby_too_many_item") {
		t.Fatalf("expected alias disable to suppress groupby_too_many_item, got %#v", issues)
	}
	issue := issueByType(issues, "groupby_no_order_by")
	if issue == nil {
		t.Fatalf("expected groupby_no_order_by, got %#v", issues)
	}
	if issue.Severity != coreresult.SeverityWarning {
		t.Fatalf("unexpected groupby_no_order_by severity: %v", issue.Severity)
	}
}

func TestAnalyzeFactsFlagsSubqueryRules(t *testing.T) {
	issues := AnalyzeFacts(&AnalyzeContext{
		Engine: "postgresql",
		Facts: &sqlfacts.StatementFacts{
			Kind:   sqlfacts.StmtSelect,
			Tables: []sqlfacts.TableRef{{Name: "users"}},
			Subqueries: []sqlfacts.SubqueryFact{
				{Kind: sqlfacts.SubqueryIn, Location: sqlfacts.SubqueryLocationWhere, Depth: 1, TestColumn: sqlfacts.ColumnRef{Table: "users", Name: "id"}},
				{Kind: sqlfacts.SubqueryExists, Location: sqlfacts.SubqueryLocationWhere, Depth: 1},
				{Kind: sqlfacts.SubqueryScalar, Location: sqlfacts.SubqueryLocationSelect, Depth: 1},
				{Kind: sqlfacts.SubqueryScalar, Location: sqlfacts.SubqueryLocationWhere, Depth: 4},
			},
		},
		Config: &Config{
			MaxNestedSubqueryDepth: 3,
			MaxSubqueryCount:       3,
		},
	})

	for _, issueType := range []string{
		"subquery_to_join",
		"subquery_no_scalar_subquery",
		"subquery_max_nested",
		"subquery_max_count",
	} {
		if !hasIssueType(issues, issueType) {
			t.Fatalf("expected issue type %q in %#v", issueType, issues)
		}
	}

	disabled := AnalyzeFacts(&AnalyzeContext{
		Engine: "postgresql",
		Facts: &sqlfacts.StatementFacts{
			Kind:       sqlfacts.StmtSelect,
			Subqueries: []sqlfacts.SubqueryFact{{Kind: sqlfacts.SubqueryIn, Depth: 1}},
		},
		Config: &Config{DisabledRules: map[string]bool{"subquery": true}},
	})
	if hasIssueType(disabled, "subquery_to_join") {
		t.Fatalf("expected subquery parent disable to suppress subquery_to_join, got %#v", disabled)
	}
}

func TestAnalyzeFactsHonorsDisabledRulesAndNonPositiveThresholds(t *testing.T) {
	issues := AnalyzeFacts(&AnalyzeContext{
		Engine: "postgresql",
		Input:  strings.Repeat("x", 20),
		Facts: &sqlfacts.StatementFacts{
			Kind:        sqlfacts.StmtSelect,
			Tables:      []sqlfacts.TableRef{{Name: "users"}},
			SelectStars: []sqlfacts.SelectStarRef{{}},
			InPredicates: []sqlfacts.InPredicateFact{{
				Column:     sqlfacts.ColumnRef{Name: "id"},
				ValueCount: 100,
			}},
		},
		Config: &Config{
			MaxSQLLength:    -1,
			MaxWhereInItems: 0,
			DisabledRules:   map[string]bool{"sql_style.select_star": true},
		},
	})

	if hasIssueType(issues, "select_star") {
		t.Fatalf("expected select_star to be disabled, got %#v", issues)
	}
	if hasIssueType(issues, "sql_length") {
		t.Fatalf("expected negative sql length threshold to suppress rule, got %#v", issues)
	}
	if hasIssueType(issues, "where_in_too_many") {
		t.Fatalf("expected zero WHERE IN threshold to suppress rule, got %#v", issues)
	}
}

func TestAnalyzeFactsHonorsMySQLStyleParentDisableAndSeverityOverride(t *testing.T) {
	disabledIssues := AnalyzeFacts(&AnalyzeContext{
		Engine: "postgresql",
		Input:  "SELECT * FROM users LIMIT 10",
		Facts: &sqlfacts.StatementFacts{
			Kind:        sqlfacts.StmtSelect,
			Tables:      []sqlfacts.TableRef{{Name: "users"}},
			SelectStars: []sqlfacts.SelectStarRef{{}},
			Limit:       &sqlfacts.LimitFact{Limit: 10, HasLimit: true},
		},
		Config: &Config{
			DisabledRules: map[string]bool{"sql_style": true},
		},
	})
	if hasIssueType(disabledIssues, "select_star") || hasIssueType(disabledIssues, "limit_no_order_by") {
		t.Fatalf("expected sql_style parent disable to suppress style rules, got %#v", disabledIssues)
	}

	issues := AnalyzeFacts(&AnalyzeContext{
		Engine: "postgresql",
		Facts: &sqlfacts.StatementFacts{
			Kind:        sqlfacts.StmtSelect,
			Tables:      []sqlfacts.TableRef{{Name: "users"}},
			SelectStars: []sqlfacts.SelectStarRef{{}},
		},
		Config: &Config{
			RuleConfig: &RuleConfig{
				SeverityOverrides: map[string]coreresult.Severity{
					"SELECT_STAR": coreresult.SeverityError,
				},
			},
		},
	})
	issue := issueByType(issues, "select_star")
	if issue == nil {
		t.Fatalf("expected select_star issue, got %#v", issues)
	}
	if issue.Severity != coreresult.SeverityError {
		t.Fatalf("unexpected select_star severity: %v", issue.Severity)
	}
}

func TestLimitOffsetExceedUsesErrorThreshold(t *testing.T) {
	issues := AnalyzeFacts(&AnalyzeContext{
		Engine: "postgresql",
		Facts: &sqlfacts.StatementFacts{
			Kind:   sqlfacts.StmtSelect,
			Tables: []sqlfacts.TableRef{{Name: "events"}},
			Limit: &sqlfacts.LimitFact{
				Offset:    501,
				HasOffset: true,
			},
		},
		Config: &Config{
			LargeOffsetWarnThreshold:  50,
			LargeOffsetErrorThreshold: 500,
		},
	})

	issue := issueByType(issues, "limit_offset_exceed")
	if issue == nil {
		t.Fatalf("expected limit_offset_exceed, got %#v", issues)
	}
	if issue.Severity != coreresult.SeverityError {
		t.Fatalf("unexpected offset severity: %v", issue.Severity)
	}
}

func TestRulesPackageHasNoDialectImports(t *testing.T) {
	disallowed := []string{
		"git.imgo.tv/ft/sql-gunyu/pkg/mysql",
		"git.imgo.tv/ft/sql-gunyu/pkg/postgres",
		"github.com/pingcap/tidb",
		"github.com/pganalyze/pg_query_go",
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}

	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || filepath.Ext(name) != ".go" || strings.HasSuffix(name, "_test.go") {
			continue
		}

		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s imports: %v", name, err)
		}
		for _, imp := range file.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			for _, prefix := range disallowed {
				if strings.HasPrefix(path, prefix) {
					t.Fatalf("rules package must not import dialect package %q in %s", path, name)
				}
			}
		}
	}
}

func hasIssueType(issues []*coreresult.Issue, issueType string) bool {
	return issueByType(issues, issueType) != nil
}

func issueByType(issues []*coreresult.Issue, issueType string) *coreresult.Issue {
	for _, issue := range issues {
		if issue != nil && issue.Type == issueType {
			return issue
		}
	}
	return nil
}
