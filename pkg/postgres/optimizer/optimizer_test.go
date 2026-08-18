package optimizer

import (
	"strings"
	"testing"
	"time"

	corerule "git.imgo.tv/ft/sql-gunyu/pkg/internal/core/rule"
	sqlfacts "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/facts"
	sqlmeta "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/meta"
	sqlplan "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/plan"
)

func TestPostgresOptimizerUsesCoreResultModel(t *testing.T) {
	report := &OptimizeResult{
		Engine: "postgresql",
		Input:  "SELECT * FROM users",
		Issues: []*Issue{{
			Source:   IssueSourceStatic,
			Category: IssueCategoryPerformance,
			Type:     "select_star",
			Severity: SeverityWarning,
			Resource: &ResourceRef{
				Engine: "postgresql",
				Kind:   ResourceTable,
				Names:  []string{"public", "users"},
			},
			Suggestions: []*Suggestion{{
				Actions: []*SugAction{{
					Kind:    ActionSQLCommand,
					Command: "SELECT id FROM users",
				}},
			}},
		}},
	}

	if report.Engine != "postgresql" {
		t.Fatalf("unexpected engine: %q", report.Engine)
	}
	if got := report.Issues[0].Suggestions[0].Actions[0].Command; got != "SELECT id FROM users" {
		t.Fatalf("unexpected action command: %q", got)
	}
}

func TestAnalyzeFactsUsesDomainSQLRules(t *testing.T) {
	opt := NewOptimizerWithConfig(&OptimizeConfig{
		MaxSQLLength:    10,
		MaxWhereInItems: 2,
		MaxLimitCount:   10,
		DisabledRules:   map[string]bool{"select_star": true},
	})

	report := opt.AnalyzeFacts(strings.Repeat("x", 20), &sqlfacts.StatementFacts{
		Kind:        sqlfacts.StmtSelect,
		Tables:      []sqlfacts.TableRef{{Name: "users"}},
		SelectStars: []sqlfacts.SelectStarRef{{}},
		InPredicates: []sqlfacts.InPredicateFact{{
			Column:     sqlfacts.ColumnRef{Name: "id"},
			ValueCount: 3,
		}},
		Limit: &sqlfacts.LimitFact{
			Limit:    11,
			HasLimit: true,
		},
	})

	if hasIssueType(report, "select_star") {
		t.Fatalf("expected select_star to be disabled, got %#v", report.Issues)
	}
	for _, issueType := range []string{"limit_no_order_by", "sql_length", "where_in_too_many", "limit_exceed"} {
		if !hasIssueType(report, issueType) {
			t.Fatalf("expected %s issue, got %#v", issueType, report.Issues)
		}
	}
	if got := report.Meta["phase"]; got != "sql_facts_static" {
		t.Fatalf("unexpected phase metadata: %v", got)
	}
}

func TestAnalyzeFactsSupportsMySQLStyleRuleConfig(t *testing.T) {
	opt := NewOptimizerWithConfig(&OptimizeConfig{
		DisabledRules: map[string]bool{"sql_style.limit_no_order_by": true},
		RuleConfig: &RuleConfig{
			SeverityOverrides: map[string]Severity{
				"SELECT_STAR": SeverityError,
			},
		},
	})

	report := opt.AnalyzeFacts("SELECT * FROM users LIMIT 10", &sqlfacts.StatementFacts{
		Kind:        sqlfacts.StmtSelect,
		Tables:      []sqlfacts.TableRef{{Name: "users"}},
		SelectStars: []sqlfacts.SelectStarRef{{}},
		Limit:       &sqlfacts.LimitFact{Limit: 10, HasLimit: true},
	})

	if hasIssueType(report, "limit_no_order_by") {
		t.Fatalf("expected limit_no_order_by to be disabled, got %#v", report.Issues)
	}
	issue := issueByType(report, "select_star")
	if issue == nil {
		t.Fatalf("expected select_star issue, got %#v", report.Issues)
	}
	if issue.Severity != SeverityError {
		t.Fatalf("unexpected select_star severity: %v", issue.Severity)
	}
}

func TestAnalyzeDynamicFlagsLargeSeqScanAndSuggestsPostgreSQLIndex(t *testing.T) {
	opt := NewOptimizerWithConfig(&OptimizeConfig{LargeTableRows: 1000})
	report := opt.Analyze("SELECT * FROM users WHERE city = 'shanghai'", &sqlfacts.StatementFacts{
		Kind:      sqlfacts.StmtSelect,
		Tables:    []sqlfacts.TableRef{{Schema: "public", Name: "users"}},
		HasWhere:  true,
		WhereCols: []sqlfacts.ColumnRef{{Table: "users", Name: "city"}},
	}, &sqlplan.PlanNode{
		NodeType: "Seq Scan",
		Relation: "users",
		PlanRows: 12,
		Filter:   "(city = 'shanghai'::text)",
	}, map[string]*sqlmeta.TableInfo{
		"users": testTableInfo("public", "users", 50000, nil),
	})

	issue := issueByType(report, "pg.seq_scan_large_table")
	if issue == nil {
		t.Fatalf("expected seq scan issue, got %#v", report.Issues)
	}
	if len(issue.Suggestions) == 0 || len(issue.Suggestions[0].Actions) == 0 {
		t.Fatalf("expected index suggestion, got %#v", issue.Suggestions)
	}
	command := issue.Suggestions[0].Actions[0].Command
	if !strings.Contains(command, "CREATE INDEX idx_users_city ON public.users (city)") {
		t.Fatalf("unexpected PostgreSQL index command: %q", command)
	}
	if strings.Contains(command, "`") {
		t.Fatalf("PostgreSQL suggestion must not use MySQL backticks: %q", command)
	}
}

func TestAnalyzeDynamicSupportsJoinFullScanAlias(t *testing.T) {
	facts := &sqlfacts.StatementFacts{
		Kind: sqlfacts.StmtSelect,
		Tables: []sqlfacts.TableRef{
			{Name: "orders", Alias: "o"},
			{Name: "users", Alias: "u"},
		},
		Joins: []sqlfacts.JoinFact{{
			LeftTable:  "o",
			RightTable: "u",
			HasOn:      true,
			Columns: []sqlfacts.JoinColumnPair{{
				Left:  sqlfacts.ColumnRef{Table: "o", Name: "user_id"},
				Right: sqlfacts.ColumnRef{Table: "u", Name: "id"},
			}},
		}},
	}
	plan := &sqlplan.PlanNode{
		NodeType: "Nested Loop",
		PlanRows: 2000,
		Children: []*sqlplan.PlanNode{
			{NodeType: "Seq Scan", Relation: "orders", Alias: "o", PlanRows: 50000},
			{NodeType: "Index Scan", Relation: "users", Alias: "u", PlanRows: 1, IndexCond: "(id = o.user_id)"},
		},
	}
	tables := map[string]*sqlmeta.TableInfo{
		"orders": testTableInfo("public", "orders", 100000, nil),
		"users":  testTableInfo("public", "users", 10000, []string{"id"}),
	}

	report := NewOptimizerWithConfig(&OptimizeConfig{
		LargeTableRows: 1000,
		RuleConfig: &RuleConfig{SeverityOverrides: map[string]Severity{
			"join.full_scan": SeverityError,
		}},
	}).Analyze("SELECT * FROM orders o JOIN users u ON o.user_id = u.id", facts, plan, tables,
		WithRuleSelector(corerule.Selector{Include: []string{"join.full_scan"}}))
	issue := issueByType(report, "pg.seq_scan_large_table")
	if issue == nil {
		t.Fatalf("expected join.full_scan alias to select seq scan issue, got %#v", report.Issues)
	}
	if issue.Severity != SeverityError {
		t.Fatalf("expected join.full_scan severity override, got %v", issue.Severity)
	}
	if issue.Evidence["join_context"] != true {
		t.Fatalf("expected join_context evidence, got %#v", issue.Evidence)
	}

	disabled := NewOptimizerWithConfig(&OptimizeConfig{
		LargeTableRows: 1000,
		DisabledRules:  map[string]bool{"join.full_scan": true},
	}).Analyze("SELECT * FROM orders o JOIN users u ON o.user_id = u.id", facts, plan, tables)
	if hasIssueType(disabled, "pg.seq_scan_large_table") {
		t.Fatalf("expected join.full_scan alias to disable large seq scan rule, got %#v", disabled.Issues)
	}
}

func TestAnalyzeDynamicFlagsJoinMissingIndex(t *testing.T) {
	opt := NewOptimizerWithConfig(nil)
	report := opt.Analyze("SELECT * FROM orders o JOIN users u ON o.user_id = u.id", &sqlfacts.StatementFacts{
		Kind: sqlfacts.StmtSelect,
		Tables: []sqlfacts.TableRef{
			{Name: "orders", Alias: "o"},
			{Name: "users", Alias: "u"},
		},
		Joins: []sqlfacts.JoinFact{{
			LeftTable:  "o",
			RightTable: "u",
			HasOn:      true,
			Columns: []sqlfacts.JoinColumnPair{{
				Left:  sqlfacts.ColumnRef{Table: "o", Name: "user_id"},
				Right: sqlfacts.ColumnRef{Table: "u", Name: "id"},
			}},
		}},
	}, nil, map[string]*sqlmeta.TableInfo{
		"orders": testTableInfo("public", "orders", 100000, nil),
		"users":  testTableInfo("public", "users", 10000, []string{"id"}),
	})

	issue := issueByType(report, "pg.join_missing_index")
	if issue == nil {
		t.Fatalf("expected join missing index issue, got %#v", report.Issues)
	}
	if issue.Resource == nil || len(issue.Resource.Names) != 2 || issue.Resource.Names[1] != "orders" {
		t.Fatalf("expected orders resource, got %#v", issue.Resource)
	}
}

func TestAnalyzeDynamicFlagsJoinColumnTypeMismatchAndAliases(t *testing.T) {
	facts := &sqlfacts.StatementFacts{
		Kind: sqlfacts.StmtSelect,
		Tables: []sqlfacts.TableRef{
			{Name: "orders", Alias: "o"},
			{Name: "users", Alias: "u"},
		},
		Joins: []sqlfacts.JoinFact{{
			LeftTable:  "o",
			RightTable: "u",
			HasOn:      true,
			Columns: []sqlfacts.JoinColumnPair{{
				Left:  sqlfacts.ColumnRef{Table: "o", Name: "user_id"},
				Right: sqlfacts.ColumnRef{Table: "u", Name: "id"},
			}},
		}},
	}
	tables := map[string]*sqlmeta.TableInfo{
		"orders": testTableInfoWithColumns("public", "orders", 100000, []*sqlmeta.ColumnMeta{
			{Schema: "public", Table: "orders", Name: "user_id", DataType: "text"},
		}),
		"users": testTableInfoWithColumns("public", "users", 10000, []*sqlmeta.ColumnMeta{
			{Schema: "public", Table: "users", Name: "id", DataType: "bigint"},
		}),
	}

	report := NewOptimizerWithConfig(nil).Analyze("SELECT * FROM orders o JOIN users u ON o.user_id = u.id", facts, nil, tables)
	if !hasIssueType(report, "pg.join_column_type_mismatch") {
		t.Fatalf("expected join type mismatch issue, got %#v", report.Issues)
	}
	if !hasIssueType(report, "pg.join_missing_index") {
		t.Fatalf("expected join missing index issue, got %#v", report.Issues)
	}

	disabled := NewOptimizerWithConfig(&OptimizeConfig{DisabledRules: map[string]bool{
		"join_static.on_col_type":  true,
		"join_static.on_not_index": true,
	}}).Analyze("SELECT * FROM orders o JOIN users u ON o.user_id = u.id", facts, nil, tables)
	if hasIssueType(disabled, "pg.join_column_type_mismatch") || hasIssueType(disabled, "pg.join_missing_index") {
		t.Fatalf("expected join_static aliases to disable metadata join issues, got %#v", disabled.Issues)
	}
}

func TestAnalyzeFlagsPostgreSQLWhereAuditMetadataRules(t *testing.T) {
	table := sqlmeta.NewTableInfo(&sqlmeta.TableMeta{
		Schema: "public",
		Name:   "users",
		Rows:   100000,
		Columns: []*sqlmeta.ColumnMeta{
			{Schema: "public", Table: "users", Name: "id", DataType: "integer"},
			{Schema: "public", Table: "users", Name: "email", DataType: "text"},
			{Schema: "public", Table: "users", Name: "tenant_id", DataType: "integer"},
			{Schema: "public", Table: "users", Name: "status", DataType: "text"},
		},
		Indexes: []*sqlmeta.IndexMeta{
			{Name: "idx_users_id", Table: "users", IndexType: "btree", Columns: []sqlmeta.IndexColumn{{Name: "id", Position: 1}}},
			{Name: "idx_users_email", Table: "users", IndexType: "btree", Columns: []sqlmeta.IndexColumn{{Name: "email", Position: 1}}},
			{Name: "idx_users_tenant_status", Table: "users", IndexType: "btree", Columns: []sqlmeta.IndexColumn{{Name: "tenant_id", Position: 1}, {Name: "status", Position: 2}}},
		},
	}, &sqlmeta.TableStats{Schema: "public", Table: "users", Rows: 100000})

	report := NewOptimizerWithConfig(nil).Analyze("SELECT * FROM users WHERE lower(email) = 'a@example.com' AND status = 'active' AND id = '42'", &sqlfacts.StatementFacts{
		Kind: sqlfacts.StmtSelect,
		Tables: []sqlfacts.TableRef{
			{Schema: "public", Name: "users"},
		},
		HasWhere:  true,
		WhereCols: []sqlfacts.ColumnRef{{Table: "users", Name: "email"}, {Table: "users", Name: "status"}, {Table: "users", Name: "id"}},
		ColumnOps: []sqlfacts.ColumnOpFact{{
			Column:    sqlfacts.ColumnRef{Table: "users", Name: "email"},
			Kind:      sqlfacts.ExprFunction,
			Operation: "lower(...)",
		}},
		Comparisons: []sqlfacts.ComparisonFact{
			{Column: sqlfacts.ColumnRef{Table: "users", Name: "id"}, Operator: "=", ValueKind: sqlfacts.ValueString, ValueType: "text"},
			{Column: sqlfacts.ColumnRef{Table: "users", Name: "status"}, Operator: "=", ValueKind: sqlfacts.ValueString, ValueType: "text"},
		},
	}, nil, map[string]*sqlmeta.TableInfo{"users": table})

	for _, issueType := range []string{
		"pg.where_index_invalid_op",
		"pg.where_check_has_index",
		"pg.where_check_index_val_type",
		"pg.where_combine_index_leftmost",
	} {
		if !hasIssueType(report, issueType) {
			t.Fatalf("expected %s issue, got %#v", issueType, report.Issues)
		}
	}
	missingIndex := issueByType(report, "pg.where_check_has_index")
	if missingIndex == nil || len(missingIndex.Suggestions) == 0 {
		t.Fatalf("expected check_has_index suggestion, got %#v", missingIndex)
	}

	disabled := NewOptimizerWithConfig(&OptimizeConfig{DisabledRules: map[string]bool{
		"where_audit.check_has_index": true,
	}}).Analyze("SELECT * FROM users WHERE status = 'active'", &sqlfacts.StatementFacts{
		Kind:      sqlfacts.StmtSelect,
		Tables:    []sqlfacts.TableRef{{Schema: "public", Name: "users"}},
		HasWhere:  true,
		WhereCols: []sqlfacts.ColumnRef{{Table: "users", Name: "status"}},
	}, nil, map[string]*sqlmeta.TableInfo{"users": table})
	if hasIssueType(disabled, "pg.where_check_has_index") {
		t.Fatalf("expected where_audit.check_has_index disable to suppress metadata issue, got %#v", disabled.Issues)
	}
}

func TestAnalyzeFlagsPostgreSQLDMLRules(t *testing.T) {
	opt := NewOptimizerWithConfig(nil)
	report := opt.Analyze("INSERT INTO users (id, name) VALUES (1, 'alice')", &sqlfacts.StatementFacts{
		Kind:   sqlfacts.StmtInsert,
		Tables: []sqlfacts.TableRef{{Schema: "public", Name: "users"}},
		Insert: &sqlfacts.InsertFact{
			Table:            sqlfacts.TableRef{Schema: "public", Name: "users"},
			HasTargetColumns: true,
			TargetColumns: []sqlfacts.ColumnRef{
				{Schema: "public", Table: "users", Name: "id"},
				{Schema: "public", Table: "users", Name: "name"},
			},
		},
		Mutations: []sqlfacts.MutationFact{{
			Kind:  sqlfacts.MutationInsert,
			Table: sqlfacts.TableRef{Schema: "public", Name: "users"},
			Columns: []sqlfacts.ColumnRef{
				{Schema: "public", Table: "users", Name: "id"},
				{Schema: "public", Table: "users", Name: "name"},
			},
		}},
	}, nil, map[string]*sqlmeta.TableInfo{
		"users": testTableInfoWithGeneratedID("public", "users", true, ""),
	})

	if !hasIssueType(report, "insert_autoincrement") {
		t.Fatalf("expected insert_autoincrement issue, got %#v", report.Issues)
	}

	updateReport := opt.Analyze("UPDATE users SET id = 2 WHERE name = 'alice'", &sqlfacts.StatementFacts{
		Kind:   sqlfacts.StmtUpdate,
		Tables: []sqlfacts.TableRef{{Schema: "public", Name: "users"}},
		Mutations: []sqlfacts.MutationFact{{
			Kind:    sqlfacts.MutationUpdate,
			Table:   sqlfacts.TableRef{Schema: "public", Name: "users"},
			Columns: []sqlfacts.ColumnRef{{Schema: "public", Table: "users", Name: "id"}},
		}},
		HasWhere: true,
	}, nil, map[string]*sqlmeta.TableInfo{
		"users": testTableInfoWithGeneratedID("public", "users", false, "nextval('users_id_seq'::regclass)"),
	})
	if !hasIssueType(updateReport, "insert_autoincrement") {
		t.Fatalf("expected serial update issue, got %#v", updateReport.Issues)
	}
}

func TestAnalyzeCanDisableDMLRulesByMySQLStyleAlias(t *testing.T) {
	opt := NewOptimizerWithConfig(&OptimizeConfig{
		DisabledRules: map[string]bool{
			"dml.insert_require_columns": true,
			"dml.insert_autoincrement":   true,
		},
	})
	report := opt.Analyze("INSERT INTO users VALUES (1, 'alice')", &sqlfacts.StatementFacts{
		Kind:   sqlfacts.StmtInsert,
		Tables: []sqlfacts.TableRef{{Name: "users"}},
		Insert: &sqlfacts.InsertFact{Table: sqlfacts.TableRef{Name: "users"}},
		Mutations: []sqlfacts.MutationFact{{
			Kind:    sqlfacts.MutationInsert,
			Table:   sqlfacts.TableRef{Name: "users"},
			Columns: []sqlfacts.ColumnRef{{Table: "users", Name: "id"}},
		}},
	}, nil, map[string]*sqlmeta.TableInfo{
		"users": testTableInfoWithGeneratedID("public", "users", true, ""),
	})
	if hasIssueType(report, "insert_require_columns") || hasIssueType(report, "insert_autoincrement") {
		t.Fatalf("expected DML aliases to disable rules, got %#v", report.Issues)
	}
}

func TestAnalyzeDynamicFlagsLargeSortAndSuggestsCompositeIndex(t *testing.T) {
	opt := NewOptimizerWithConfig(&OptimizeConfig{LargeSortRows: 100})
	report := opt.Analyze("SELECT * FROM users WHERE city = 'shanghai' ORDER BY created_at", &sqlfacts.StatementFacts{
		Kind:     sqlfacts.StmtSelect,
		Tables:   []sqlfacts.TableRef{{Name: "users"}},
		HasWhere: true,
		WhereCols: []sqlfacts.ColumnRef{
			{Table: "users", Name: "city"},
		},
		OrderBy: []sqlfacts.ColumnRef{{Table: "users", Name: "created_at"}},
	}, &sqlplan.PlanNode{
		NodeType: "Sort",
		PlanRows: 250,
		SortKeys: []string{"created_at"},
	}, map[string]*sqlmeta.TableInfo{
		"users": testTableInfo("public", "users", 50000, nil),
	})

	issue := issueByType(report, "pg.sort_large_rows")
	if issue == nil {
		t.Fatalf("expected sort issue, got %#v", report.Issues)
	}
	got := issue.Suggestions[0].Actions[0].Command
	want := "CREATE INDEX idx_users_city_created_at ON public.users (city, created_at)"
	if got != want {
		t.Fatalf("unexpected composite index command: %q, want %q", got, want)
	}
}

func TestAnalyzeDynamicFlagsSortGroupPostgreSQLPlanRules(t *testing.T) {
	opt := NewOptimizerWithConfig(&OptimizeConfig{
		LargeSortRows:  100,
		LargeTableRows: 100,
	})
	facts := &sqlfacts.StatementFacts{
		Kind: sqlfacts.StmtSelect,
		Tables: []sqlfacts.TableRef{
			{Name: "orders"},
		},
		HasWhere:  true,
		WhereCols: []sqlfacts.ColumnRef{{Table: "orders", Name: "status"}},
		OrderBy:   []sqlfacts.ColumnRef{{Table: "orders", Name: "created_at"}},
		GroupBy:   []sqlfacts.ColumnRef{{Table: "orders", Name: "user_id"}},
	}
	plan := &sqlplan.PlanNode{
		NodeType: "Sort",
		PlanRows: 250,
		SortKeys: []string{"created_at"},
		Raw: map[string]any{
			"Sort Method":         "external merge",
			"Sort Space Type":     "Disk",
			"Sort Space Used":     float64(2048),
			"Temp Written Blocks": float64(16),
		},
		Children: []*sqlplan.PlanNode{
			{
				NodeType:  "HashAggregate",
				PlanRows:  250,
				PlanWidth: 256,
				GroupKeys: []string{"user_id"},
				Raw: map[string]any{
					"Batches":             float64(8),
					"Temp Written Blocks": float64(32),
				},
				Children: []*sqlplan.PlanNode{
					{
						NodeType:  "Materialize",
						PlanRows:  300,
						PlanWidth: 64,
						TotalCost: 600,
						Raw: map[string]any{
							"Actual Loops":        float64(3),
							"Temp Written Blocks": float64(4),
						},
					},
				},
			},
		},
	}
	report := opt.Analyze("SELECT user_id, count(*) FROM orders WHERE status = 'paid' GROUP BY user_id ORDER BY created_at", facts, plan, map[string]*sqlmeta.TableInfo{
		"orders": testTableInfo("public", "orders", 50000, nil),
	})

	for _, issueType := range []string{
		"pg.external_sort_spill",
		"pg.hash_spill",
		"pg.hash_aggregate_large",
		"pg.materialize_large_rows",
	} {
		if !hasIssueType(report, issueType) {
			t.Fatalf("expected %s issue, got %#v", issueType, report.Issues)
		}
	}
	sortIssue := issueByType(report, "pg.external_sort_spill")
	if sortIssue.Evidence["sort_method"] != "external merge" {
		t.Fatalf("expected sort method evidence, got %#v", sortIssue.Evidence)
	}
	if len(sortIssue.Suggestions) == 0 || !strings.Contains(sortIssue.Suggestions[0].Actions[0].Command, "status, created_at") {
		t.Fatalf("expected external sort index suggestion, got %#v", sortIssue.Suggestions)
	}
	hashIssue := issueByType(report, "pg.hash_spill")
	if hashIssue.Evidence["batches"] != int64(8) {
		t.Fatalf("expected hash batches evidence, got %#v", hashIssue.Evidence)
	}

	disabled := NewOptimizerWithConfig(&OptimizeConfig{
		LargeSortRows:  100,
		LargeTableRows: 100,
		DisabledRules:  map[string]bool{"sort_group": true},
	}).Analyze("SELECT user_id, count(*) FROM orders WHERE status = 'paid' GROUP BY user_id ORDER BY created_at", facts, plan, map[string]*sqlmeta.TableInfo{
		"orders": testTableInfo("public", "orders", 50000, nil),
	})
	for _, issueType := range []string{
		"pg.sort_large_rows",
		"pg.external_sort_spill",
		"pg.hash_spill",
		"pg.hash_aggregate_large",
		"pg.materialize_large_rows",
	} {
		if hasIssueType(disabled, issueType) {
			t.Fatalf("expected sort_group alias to disable %s, got %#v", issueType, disabled.Issues)
		}
	}
}

func TestAnalyzeDynamicFlagsWindowSortLargeAndPartitionPruningMissed(t *testing.T) {
	orders := testTableInfo("public", "orders", 50000, nil)
	orders.Meta.Kind = "p"
	facts := &sqlfacts.StatementFacts{
		Kind:      sqlfacts.StmtSelect,
		Tables:    []sqlfacts.TableRef{{Schema: "public", Name: "orders"}},
		HasWhere:  true,
		WhereCols: []sqlfacts.ColumnRef{{Table: "orders", Name: "status"}},
		OrderBy:   []sqlfacts.ColumnRef{{Table: "orders", Name: "created_at"}},
	}
	plan := &sqlplan.PlanNode{
		NodeType: "WindowAgg",
		PlanRows: 500,
		Children: []*sqlplan.PlanNode{
			{
				NodeType: "Sort",
				PlanRows: 500,
				SortKeys: []string{"account_id", "created_at"},
				Raw: map[string]any{
					"Sort Method": "quicksort",
				},
				Children: []*sqlplan.PlanNode{
					{
						NodeType: "Append",
						PlanRows: 20000,
						Raw: map[string]any{
							"Subplans Removed": float64(0),
						},
						Children: []*sqlplan.PlanNode{
							{NodeType: "Seq Scan", Relation: "orders_2026_01", PlanRows: 5000},
							{NodeType: "Seq Scan", Relation: "orders_2026_02", PlanRows: 5000},
							{NodeType: "Seq Scan", Relation: "orders_2026_03", PlanRows: 5000},
							{NodeType: "Seq Scan", Relation: "orders_2026_04", PlanRows: 5000},
						},
					},
				},
			},
		},
	}

	report := NewOptimizerWithConfig(&OptimizeConfig{
		LargeSortRows:          100,
		LargeTableRows:         1000,
		PartitionScanThreshold: 3,
	}).Analyze("SELECT sum(amount) OVER (PARTITION BY account_id ORDER BY created_at) FROM orders WHERE status = 'paid'", facts, plan, map[string]*sqlmeta.TableInfo{
		"orders": orders,
	})

	windowIssue := issueByType(report, "pg.window_sort_large")
	if windowIssue == nil {
		t.Fatalf("expected window sort issue, got %#v", report.Issues)
	}
	if windowIssue.Evidence["input_rows"] != int64(500) {
		t.Fatalf("expected window input rows evidence, got %#v", windowIssue.Evidence)
	}
	if len(windowIssue.Suggestions) == 0 || !strings.Contains(windowIssue.Suggestions[0].Actions[0].Command, "status, account_id, created_at") {
		t.Fatalf("expected window sort index suggestion, got %#v", windowIssue.Suggestions)
	}

	partitionIssue := issueByType(report, "pg.partition_pruning_missed")
	if partitionIssue == nil {
		t.Fatalf("expected partition pruning issue, got %#v", report.Issues)
	}
	if partitionIssue.Evidence["scanned_partitions"] != 4 {
		t.Fatalf("expected scanned partition evidence, got %#v", partitionIssue.Evidence)
	}

	disabledWindow := NewOptimizerWithConfig(&OptimizeConfig{
		LargeSortRows: 100,
		DisabledRules: map[string]bool{
			"sort_group": true,
		},
	}).Analyze("SELECT sum(amount) OVER (PARTITION BY account_id ORDER BY created_at) FROM orders WHERE status = 'paid'", facts, plan, map[string]*sqlmeta.TableInfo{
		"orders": orders,
	})
	if hasIssueType(disabledWindow, "pg.window_sort_large") {
		t.Fatalf("expected sort_group alias to disable window sort issue, got %#v", disabledWindow.Issues)
	}

	disabledPartition := NewOptimizerWithConfig(&OptimizeConfig{
		LargeTableRows:         1000,
		PartitionScanThreshold: 3,
		DisabledRules: map[string]bool{
			"table_index.full_scan": true,
		},
	}).Analyze("SELECT * FROM orders WHERE status = 'paid'", facts, plan, map[string]*sqlmeta.TableInfo{
		"orders": orders,
	})
	if hasIssueType(disabledPartition, "pg.partition_pruning_missed") {
		t.Fatalf("expected table_index.full_scan alias to disable partition pruning issue, got %#v", disabledPartition.Issues)
	}
}

func TestAnalyzeDynamicFlagsPostgreSQLJoinSubqueryCTEPlanRules(t *testing.T) {
	opt := NewOptimizerWithConfig(&OptimizeConfig{
		LargeTableRows: 1000,
		LargeSortRows:  1000,
	})
	facts := &sqlfacts.StatementFacts{
		Kind: sqlfacts.StmtSelect,
		Tables: []sqlfacts.TableRef{
			{Name: "orders", Alias: "o"},
			{Name: "events", Alias: "e"},
			{Name: "users", Alias: "u"},
		},
		Joins: []sqlfacts.JoinFact{
			{
				LeftTable:  "o",
				RightTable: "e",
				HasOn:      true,
				Columns: []sqlfacts.JoinColumnPair{{
					Left:  sqlfacts.ColumnRef{Table: "o", Name: "id"},
					Right: sqlfacts.ColumnRef{Table: "e", Name: "order_id"},
				}},
			},
			{
				LeftTable:  "o",
				RightTable: "u",
				HasOn:      true,
				Columns: []sqlfacts.JoinColumnPair{{
					Left:  sqlfacts.ColumnRef{Table: "o", Name: "user_id"},
					Right: sqlfacts.ColumnRef{Table: "u", Name: "id"},
				}},
			},
		},
		WhereCols: []sqlfacts.ColumnRef{{Table: "users", Name: "status"}},
		CTEs: []sqlfacts.CTEFact{{
			Name:           "recent",
			ReferenceCount: 1,
		}},
	}
	plan := &sqlplan.PlanNode{
		NodeType: "Result",
		Children: []*sqlplan.PlanNode{
			{
				NodeType: "Nested Loop",
				PlanRows: 100,
				Raw: map[string]any{
					"Actual Rows":  float64(100),
					"Actual Loops": float64(1),
				},
				Children: []*sqlplan.PlanNode{
					{NodeType: "Seq Scan", Relation: "orders", Alias: "o", PlanRows: 100},
					{
						NodeType: "Seq Scan",
						Relation: "events",
						Alias:    "e",
						PlanRows: 5000,
						Filter:   "(order_id = o.id)",
						Raw: map[string]any{
							"Actual Rows":  float64(5000),
							"Actual Loops": float64(100),
						},
					},
				},
			},
			{
				NodeType: "Hash Join",
				JoinCond: "(o.user_id = u.id)",
				PlanRows: 10,
				Raw: map[string]any{
					"Actual Rows":  float64(5000),
					"Actual Loops": float64(1),
				},
				Children: []*sqlplan.PlanNode{
					{NodeType: "Seq Scan", Relation: "orders", Alias: "o", PlanRows: 100},
					{
						NodeType:  "Hash",
						PlanRows:  100000,
						PlanWidth: 64,
						Raw: map[string]any{
							"Batches":             float64(8),
							"Temp Written Blocks": float64(32),
						},
						Children: []*sqlplan.PlanNode{{
							NodeType:  "Seq Scan",
							Relation:  "users",
							Alias:     "u",
							PlanRows:  100000,
							PlanWidth: 64,
							Filter:    "(status = 'active'::text)",
						}},
					},
				},
			},
			{
				NodeType:  "CTE Scan",
				Relation:  "recent",
				PlanRows:  2000,
				TotalCost: 3000,
				Raw: map[string]any{
					"CTE Name":     "recent",
					"Actual Loops": float64(2),
				},
			},
		},
	}
	tables := map[string]*sqlmeta.TableInfo{
		"orders": testTableInfo("public", "orders", 10000, []string{"id"}),
		"events": testTableInfo("public", "events", 100000, nil),
		"users":  testTableInfo("public", "users", 200000, nil),
	}

	report := opt.Analyze("SELECT * FROM orders o JOIN events e ON o.id = e.order_id JOIN users u ON o.user_id = u.id", facts, plan, tables)
	for _, issueType := range []string{
		"pg.nested_loop_inner_large_scan",
		"pg.hash_join_build_side_large",
		"pg.join_row_estimation_skew",
		"pg.cte_materialized_single_ref",
	} {
		if !hasIssueType(report, issueType) {
			t.Fatalf("expected %s issue, got %#v", issueType, report.Issues)
		}
	}
	nestedIssue := issueByType(report, "pg.nested_loop_inner_large_scan")
	if nestedIssue.Evidence["inner_node_type"] != "Seq Scan" || nestedIssue.Evidence["actual_loops"] != int64(100) {
		t.Fatalf("expected nested loop inner scan evidence, got %#v", nestedIssue.Evidence)
	}
	if len(nestedIssue.Suggestions) == 0 || len(nestedIssue.Suggestions[0].Actions) == 0 {
		t.Fatalf("expected inner join-key index suggestion, got %#v", nestedIssue.Suggestions)
	}
	nestedCommand := nestedIssue.Suggestions[0].Actions[0].Command
	if !strings.Contains(nestedCommand, "events (order_id)") {
		t.Fatalf("expected inner join-key index suggestion, got %q", nestedCommand)
	}
	hashIssue := issueByType(report, "pg.hash_join_build_side_large")
	if hashIssue.Evidence["hash_batches"] != int64(8) || hashIssue.Evidence["build_relation"] != "users" {
		t.Fatalf("expected hash build evidence, got %#v", hashIssue.Evidence)
	}
	skewIssue := issueByType(report, "pg.join_row_estimation_skew")
	if skewIssue.Evidence["actual_rows"] != int64(5000) {
		t.Fatalf("expected actual row evidence, got %#v", skewIssue.Evidence)
	}

	disabled := NewOptimizerWithConfig(&OptimizeConfig{
		LargeTableRows: 1000,
		DisabledRules:  map[string]bool{"join": true, "cte": true},
	}).Analyze("SELECT * FROM orders o JOIN events e ON o.id = e.order_id JOIN users u ON o.user_id = u.id", facts, plan, tables)
	for _, issueType := range []string{
		"pg.nested_loop_inner_large_scan",
		"pg.hash_join_build_side_large",
		"pg.join_row_estimation_skew",
		"pg.cte_materialized_single_ref",
	} {
		if hasIssueType(disabled, issueType) {
			t.Fatalf("expected aliases to disable %s, got %#v", issueType, disabled.Issues)
		}
	}
}

func TestAnalyzeDynamicFlagsIndexFilterAndBitmapHeapScan(t *testing.T) {
	opt := NewOptimizerWithConfig(&OptimizeConfig{
		IndexScanFilterRows: 10,
		BitmapHeapScanRows:  10,
	})
	report := opt.Analyze("SELECT * FROM users WHERE city = 'shanghai' AND status = 'active'", &sqlfacts.StatementFacts{
		Kind:     sqlfacts.StmtSelect,
		Tables:   []sqlfacts.TableRef{{Name: "users"}},
		HasWhere: true,
		WhereCols: []sqlfacts.ColumnRef{
			{Table: "users", Name: "city"},
			{Table: "users", Name: "status"},
		},
	}, &sqlplan.PlanNode{
		NodeType: "Nested Loop",
		Children: []*sqlplan.PlanNode{
			{
				NodeType:  "Index Scan",
				Relation:  "users",
				IndexName: "idx_users_city",
				PlanRows:  20,
				IndexCond: "(city = 'shanghai'::text)",
				Filter:    "(status = 'active'::text)",
			},
			{
				NodeType: "Bitmap Heap Scan",
				Relation: "users",
				PlanRows: 20,
			},
		},
	}, map[string]*sqlmeta.TableInfo{
		"users": testTableInfo("public", "users", 50000, []string{"city"}),
	})

	if !hasIssueType(report, "pg.filter_after_index_scan") {
		t.Fatalf("expected filter-after-index issue, got %#v", report.Issues)
	}
	if !hasIssueType(report, "pg.bitmap_heap_scan_heavy") {
		t.Fatalf("expected bitmap heap scan issue, got %#v", report.Issues)
	}
}

func TestAnalyzeDynamicFlagsIndexFilterByRowsRemoved(t *testing.T) {
	opt := NewOptimizerWithConfig(&OptimizeConfig{IndexScanFilterRows: 100})
	report := opt.Analyze("SELECT * FROM users WHERE city = 'shanghai' AND status = 'active'", &sqlfacts.StatementFacts{
		Kind:     sqlfacts.StmtSelect,
		Tables:   []sqlfacts.TableRef{{Name: "users"}},
		HasWhere: true,
		WhereCols: []sqlfacts.ColumnRef{
			{Table: "users", Name: "city"},
			{Table: "users", Name: "status"},
		},
	}, &sqlplan.PlanNode{
		NodeType:  "Index Scan",
		Relation:  "users",
		IndexName: "idx_users_city",
		PlanRows:  5,
		IndexCond: "(city = 'shanghai'::text)",
		Filter:    "(status = 'active'::text)",
		Raw: map[string]any{
			"Rows Removed by Filter": float64(500),
		},
	}, map[string]*sqlmeta.TableInfo{
		"users": testTableInfo("public", "users", 50000, []string{"city"}),
	})

	issue := issueByType(report, "pg.filter_after_index_scan")
	if issue == nil {
		t.Fatalf("expected filter-after-index issue from rows removed evidence, got %#v", report.Issues)
	}
	if issue.Evidence["rows_removed_by_filter"] != int64(500) {
		t.Fatalf("expected rows removed evidence, got %#v", issue.Evidence)
	}
}

func TestAnalyzeDynamicFlagsTableIndexRules(t *testing.T) {
	table := testTableInfoWithColumns("public", "users", 100000, []*sqlmeta.ColumnMeta{
		{Schema: "public", Table: "users", Name: "id", DataType: "integer"},
		{Schema: "public", Table: "users", Name: "city", DataType: "text"},
		{Schema: "public", Table: "users", Name: "status", DataType: "text"},
	})
	table.Meta.Indexes = []*sqlmeta.IndexMeta{
		{Name: "idx_users_id", Table: "users", IndexType: "btree", Columns: []sqlmeta.IndexColumn{{Name: "id", Position: 1}}},
		{Name: "idx_users_city", Table: "users", IndexType: "btree", Columns: []sqlmeta.IndexColumn{{Name: "city", Position: 1}}},
		{Name: "idx_users_status", Table: "users", IndexType: "btree", Columns: []sqlmeta.IndexColumn{{Name: "status", Position: 1}}},
	}
	table = sqlmeta.NewTableInfo(table.Meta, &sqlmeta.TableStats{
		Schema: "public",
		Table:  "users",
		Rows:   100000,
		ColumnStats: map[string]*sqlmeta.ColumnStats{
			"status": &sqlmeta.ColumnStats{Schema: "public", Table: "users", Name: "status", NDistinct: 2},
		},
	})

	opt := NewOptimizerWithConfig(&OptimizeConfig{
		IndexPoorSelectivityRatio: 0.25,
		IndexPoorSelectivityRows:  100,
		IndexScanFilterRows:       1000,
	})
	report := opt.Analyze("SELECT * FROM users WHERE city >= 'a'", &sqlfacts.StatementFacts{
		Kind:      sqlfacts.StmtSelect,
		Tables:    []sqlfacts.TableRef{{Name: "users"}},
		HasWhere:  true,
		WhereCols: []sqlfacts.ColumnRef{{Table: "users", Name: "city"}},
	}, &sqlplan.PlanNode{
		NodeType:  "Index Scan",
		Relation:  "users",
		IndexName: "idx_users_city",
		PlanRows:  40000,
		IndexCond: "(city >= 'a'::text)",
	}, map[string]*sqlmeta.TableInfo{"users": table})
	if !hasIssueType(report, "pg.index_poor_selectivity") {
		t.Fatalf("expected poor-selectivity issue, got %#v", report.Issues)
	}

	filtered := opt.Analyze("SELECT * FROM users WHERE city = 'shanghai' AND status = 'active'", &sqlfacts.StatementFacts{
		Kind:      sqlfacts.StmtSelect,
		Tables:    []sqlfacts.TableRef{{Name: "users"}},
		HasWhere:  true,
		WhereCols: []sqlfacts.ColumnRef{{Table: "users", Name: "city"}, {Table: "users", Name: "status"}},
	}, &sqlplan.PlanNode{
		NodeType:  "Index Scan",
		Relation:  "users",
		IndexName: "idx_users_city",
		PlanRows:  20,
		IndexCond: "(city = 'shanghai'::text)",
		Filter:    "(status = 'active'::text)",
		Raw: map[string]any{
			"Rows Removed by Filter": float64(2500),
		},
	}, map[string]*sqlmeta.TableInfo{"users": table})
	if !hasIssueType(filtered, "pg.index_poor_selectivity") {
		t.Fatalf("expected rows-removed poor-selectivity issue, got %#v", filtered.Issues)
	}

	statsDriven := opt.Analyze("SELECT * FROM users WHERE status = 'active'", &sqlfacts.StatementFacts{
		Kind:      sqlfacts.StmtSelect,
		Tables:    []sqlfacts.TableRef{{Name: "users"}},
		HasWhere:  true,
		WhereCols: []sqlfacts.ColumnRef{{Table: "users", Name: "status"}},
		Comparisons: []sqlfacts.ComparisonFact{{
			Column:    sqlfacts.ColumnRef{Table: "users", Name: "status"},
			Operator:  "=",
			ValueKind: sqlfacts.ValueString,
			ValueType: "text",
		}},
	}, &sqlplan.PlanNode{
		NodeType:  "Index Scan",
		Relation:  "users",
		IndexName: "idx_users_status",
		PlanRows:  50,
		IndexCond: "(status = 'active'::text)",
	}, map[string]*sqlmeta.TableInfo{"users": table})
	statsIssue := issueByType(statsDriven, "pg.index_poor_selectivity")
	if statsIssue == nil {
		t.Fatalf("expected stats-driven poor-selectivity issue, got %#v", statsDriven.Issues)
	}
	if statsIssue.Evidence["estimated_rows"] != int64(50000) {
		t.Fatalf("expected pg_stats estimated rows evidence, got %#v", statsIssue.Evidence)
	}

	casted := opt.Analyze("SELECT * FROM users WHERE id::text = '42'", &sqlfacts.StatementFacts{
		Kind:      sqlfacts.StmtSelect,
		Tables:    []sqlfacts.TableRef{{Name: "users"}},
		HasWhere:  true,
		WhereCols: []sqlfacts.ColumnRef{{Table: "users", Name: "id"}},
	}, &sqlplan.PlanNode{
		NodeType: "Seq Scan",
		Relation: "users",
		PlanRows: 10,
		Filter:   "((id)::text = '42'::text)",
	}, map[string]*sqlmeta.TableInfo{"users": table})
	if !hasIssueType(casted, "pg.index_implicit_conversion") {
		t.Fatalf("expected implicit-conversion issue, got %#v", casted.Issues)
	}

	factsOnlyCast := opt.Analyze("SELECT * FROM users WHERE id = '42'", &sqlfacts.StatementFacts{
		Kind:      sqlfacts.StmtSelect,
		Tables:    []sqlfacts.TableRef{{Name: "users"}},
		HasWhere:  true,
		WhereCols: []sqlfacts.ColumnRef{{Table: "users", Name: "id"}},
		Comparisons: []sqlfacts.ComparisonFact{{
			Column:    sqlfacts.ColumnRef{Table: "users", Name: "id"},
			Operator:  "=",
			ValueKind: sqlfacts.ValueString,
			ValueType: "text",
		}},
	}, nil, map[string]*sqlmeta.TableInfo{"users": table})
	if !hasIssueType(factsOnlyCast, "pg.index_implicit_conversion") {
		t.Fatalf("expected facts metadata implicit-conversion issue, got %#v", factsOnlyCast.Issues)
	}

	disabled := NewOptimizerWithConfig(&OptimizeConfig{
		DisabledRules: map[string]bool{"table_index": true},
	}).Analyze("SELECT * FROM users WHERE id::text = '42'", &sqlfacts.StatementFacts{
		Kind:      sqlfacts.StmtSelect,
		Tables:    []sqlfacts.TableRef{{Name: "users"}},
		HasWhere:  true,
		WhereCols: []sqlfacts.ColumnRef{{Table: "users", Name: "id"}},
	}, &sqlplan.PlanNode{
		NodeType: "Seq Scan",
		Relation: "users",
		PlanRows: 40000,
		Filter:   "((id)::text = '42'::text)",
	}, map[string]*sqlmeta.TableInfo{"users": table})
	if hasIssueType(disabled, "pg.seq_scan_large_table") ||
		hasIssueType(disabled, "pg.index_poor_selectivity") ||
		hasIssueType(disabled, "pg.index_implicit_conversion") {
		t.Fatalf("expected table_index alias to disable table index rules, got %#v", disabled.Issues)
	}
}

func TestAnalyzeFlagsPostgreSQLAccessMethodMetadataRules(t *testing.T) {
	opt := NewOptimizerWithConfig(nil)
	users := sqlmeta.NewTableInfo(&sqlmeta.TableMeta{
		Schema: "public",
		Name:   "users",
		Rows:   100000,
		Columns: []*sqlmeta.ColumnMeta{
			{Schema: "public", Table: "users", Name: "email", DataType: "text"},
			{Schema: "public", Table: "users", Name: "name", DataType: "text"},
			{Schema: "public", Table: "users", Name: "status", DataType: "text"},
			{Schema: "public", Table: "users", Name: "profile", DataType: "jsonb"},
			{Schema: "public", Table: "users", Name: "code", DataType: "text", Collation: "en_US"},
		},
		Indexes: []*sqlmeta.IndexMeta{
			{Name: "idx_users_email", Table: "users", IndexType: "btree", Columns: []sqlmeta.IndexColumn{{Name: "email", Position: 1}}},
		},
	}, &sqlmeta.TableStats{
		Schema: "public",
		Table:  "users",
		Rows:   100000,
		ColumnStats: map[string]*sqlmeta.ColumnStats{
			"status": {Schema: "public", Table: "users", Name: "status", NDistinct: 100},
		},
		ModifiedSinceAnalyze: 50000,
		LastAnalyze:          time.Now().Add(-60 * 24 * time.Hour),
	})
	orders := sqlmeta.NewTableInfo(&sqlmeta.TableMeta{
		Schema: "public",
		Name:   "orders",
		Rows:   100000,
		Columns: []*sqlmeta.ColumnMeta{
			{Schema: "public", Table: "orders", Name: "code", DataType: "text", Collation: "zh_CN"},
		},
	}, &sqlmeta.TableStats{Schema: "public", Table: "orders", Rows: 100000})
	facts := &sqlfacts.StatementFacts{
		Kind:     sqlfacts.StmtSelect,
		Tables:   []sqlfacts.TableRef{{Schema: "public", Name: "users", Alias: "u"}, {Schema: "public", Name: "orders", Alias: "o"}},
		HasWhere: true,
		WhereCols: []sqlfacts.ColumnRef{
			{Table: "u", Name: "email"},
			{Table: "u", Name: "name"},
			{Table: "u", Name: "status"},
			{Table: "u", Name: "profile"},
		},
		ColumnOps: []sqlfacts.ColumnOpFact{
			{Column: sqlfacts.ColumnRef{Table: "u", Name: "email"}, Kind: sqlfacts.ExprFunction, Operation: "lower(...)"},
			{Column: sqlfacts.ColumnRef{Table: "u", Name: "profile"}, Kind: sqlfacts.ExprOperator, Operation: "@>"},
		},
		LikePredicates: []sqlfacts.LikePredicateFact{{
			Column: sqlfacts.ColumnRef{Table: "u", Name: "name"}, Pattern: "%ann%", HasWildcard: true, LeadingWildcard: true,
		}},
		Comparisons: []sqlfacts.ComparisonFact{{
			Column: sqlfacts.ColumnRef{Table: "u", Name: "status"}, Operator: "=", ValueKind: sqlfacts.ValueString, ValueType: "text",
		}},
		Joins: []sqlfacts.JoinFact{{
			LeftTable: "u", RightTable: "o", HasOn: true,
			Columns: []sqlfacts.JoinColumnPair{{
				Left:  sqlfacts.ColumnRef{Table: "u", Name: "code"},
				Right: sqlfacts.ColumnRef{Table: "o", Name: "code"},
			}},
		}},
	}

	report := opt.Analyze("SELECT * FROM users u JOIN orders o ON u.code = o.code WHERE lower(u.email) = 'a@example.com' AND u.name ILIKE '%ann%' AND u.profile @> '{\"vip\":true}' AND u.status = 'active'", facts, nil, map[string]*sqlmeta.TableInfo{
		"users":  users,
		"u":      users,
		"orders": orders,
		"o":      orders,
	})
	for _, issueType := range []string{
		"pg.expression_index_candidate",
		"pg.partial_index_candidate",
		"pg.trgm_like_candidate",
		"pg.jsonb_gin_candidate",
		"pg.collation_mismatch",
		"pg.stale_statistics",
	} {
		if !hasIssueType(report, issueType) {
			t.Fatalf("expected %s issue, got %#v", issueType, report.Issues)
		}
	}
	if trgm := issueByType(report, "pg.trgm_like_candidate"); trgm == nil || len(trgm.Suggestions) == 0 || !strings.Contains(trgm.Suggestions[0].Actions[0].Command, "pg_trgm") {
		t.Fatalf("expected pg_trgm suggestion, got %#v", trgm)
	}
	if jsonb := issueByType(report, "pg.jsonb_gin_candidate"); jsonb == nil || len(jsonb.Suggestions) == 0 || !strings.Contains(jsonb.Suggestions[0].Actions[0].Command, "USING gin") {
		t.Fatalf("expected jsonb GIN suggestion, got %#v", jsonb)
	}
}

func TestAnalyzeFlagsPostgreSQLCTERules(t *testing.T) {
	opt := NewOptimizerWithConfig(&OptimizeConfig{LargeTableRows: 100})
	report := opt.Analyze("WITH recent AS MATERIALIZED (SELECT * FROM orders) SELECT * FROM recent", &sqlfacts.StatementFacts{
		Kind: sqlfacts.StmtSelect,
		CTEs: []sqlfacts.CTEFact{{
			Name:           "recent",
			Materialized:   true,
			ReferenceCount: 1,
		}},
	}, &sqlplan.PlanNode{
		NodeType:  "CTE Scan",
		PlanRows:  250,
		TotalCost: 500,
		Raw: map[string]any{
			"CTE Name": "recent",
		},
	}, nil)

	if !hasIssueType(report, "pg.cte_materialized_single_ref") {
		t.Fatalf("expected materialized single-ref CTE issue, got %#v", report.Issues)
	}
	if !hasIssueType(report, "pg.cte_scan_large_rows") {
		t.Fatalf("expected large CTE scan issue, got %#v", report.Issues)
	}

	recursive := opt.AnalyzeFacts("WITH RECURSIVE nums(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM nums) SELECT * FROM nums", &sqlfacts.StatementFacts{
		Kind: sqlfacts.StmtSelect,
		CTEs: []sqlfacts.CTEFact{{
			Name:      "nums",
			Recursive: true,
		}},
	})
	if !hasIssueType(recursive, "cte.recursive_no_limit") {
		t.Fatalf("expected recursive no-limit CTE issue, got %#v", recursive.Issues)
	}

	guarded := opt.AnalyzeFacts("WITH RECURSIVE nums(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM nums WHERE n < 10) SELECT * FROM nums", &sqlfacts.StatementFacts{
		Kind: sqlfacts.StmtSelect,
		CTEs: []sqlfacts.CTEFact{{
			Name:                   "nums",
			Recursive:              true,
			HasRecursiveTerminator: true,
		}},
	})
	if hasIssueType(guarded, "cte.recursive_no_limit") {
		t.Fatalf("did not expect guarded recursive CTE issue, got %#v", guarded.Issues)
	}
}

func TestAnalyzeFlagsPostgreSQLSubqueryRules(t *testing.T) {
	opt := NewOptimizerWithConfig(nil)
	facts := &sqlfacts.StatementFacts{
		Kind:   sqlfacts.StmtSelect,
		Tables: []sqlfacts.TableRef{{Name: "users"}},
		Subqueries: []sqlfacts.SubqueryFact{
			{
				Kind:         sqlfacts.SubqueryIn,
				Location:     sqlfacts.SubqueryLocationWhere,
				Negated:      true,
				TestColumn:   sqlfacts.ColumnRef{Table: "users", Name: "id"},
				OutputColumn: sqlfacts.ColumnRef{Table: "bans", Name: "user_id"},
			},
			{
				Kind:     sqlfacts.SubqueryScalar,
				Location: sqlfacts.SubqueryLocationSelect,
			},
		},
	}
	plan := &sqlplan.PlanNode{
		NodeType: "Nested Loop",
		Raw: map[string]any{
			"Actual Loops": float64(25),
		},
		Children: []*sqlplan.PlanNode{
			{
				NodeType: "Index Scan",
				Relation: "bans",
				PlanRows: 1,
				Raw: map[string]any{
					"Parent Relationship": "SubPlan",
					"Subplan Name":        "SubPlan 1",
					"Actual Loops":        float64(25),
				},
			},
		},
	}
	tables := map[string]*sqlmeta.TableInfo{
		"users": testTableInfo("public", "users", 1000, []string{"id"}),
		"bans": testTableInfoWithColumns("public", "bans", 1000, []*sqlmeta.ColumnMeta{
			{Schema: "public", Table: "bans", Name: "user_id", DataType: "integer", Nullable: true},
		}),
	}

	report := opt.Analyze("SELECT (SELECT max(total) FROM orders) FROM users WHERE id NOT IN (SELECT user_id FROM bans)", facts, plan, tables)
	if !hasIssueType(report, "subquery_not_in_null") {
		t.Fatalf("expected NOT IN nullable issue, got %#v", report.Issues)
	}
	subplanIssue := issueByType(report, "pg.correlated_subplan_loops")
	if subplanIssue == nil {
		t.Fatalf("expected correlated subplan issue, got %#v", report.Issues)
	}
	if subplanIssue.Evidence["actual_loops"] != int64(25) {
		t.Fatalf("expected actual loop evidence, got %#v", subplanIssue.Evidence)
	}

	notNullTables := map[string]*sqlmeta.TableInfo{
		"bans": testTableInfoWithColumns("public", "bans", 1000, []*sqlmeta.ColumnMeta{
			{Schema: "public", Table: "bans", Name: "user_id", DataType: "integer", Nullable: false},
		}),
	}
	notNullReport := opt.Analyze("SELECT * FROM users WHERE id NOT IN (SELECT user_id FROM bans)", facts, nil, notNullTables)
	if hasIssueType(notNullReport, "subquery_not_in_null") {
		t.Fatalf("expected NOT NULL metadata to suppress NOT IN null issue, got %#v", notNullReport.Issues)
	}
}

func TestAnalyzeCanDisableCTERulesByAlias(t *testing.T) {
	report := NewOptimizerWithConfig(&OptimizeConfig{
		DisabledRules: map[string]bool{"cte": true},
	}).AnalyzeFacts("WITH RECURSIVE nums(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM nums) SELECT * FROM nums", &sqlfacts.StatementFacts{
		Kind: sqlfacts.StmtSelect,
		CTEs: []sqlfacts.CTEFact{{
			Name:      "nums",
			Recursive: true,
		}},
	})
	if hasIssueType(report, "cte.recursive_no_limit") {
		t.Fatalf("expected cte alias to disable recursive CTE rule, got %#v", report.Issues)
	}
}

func TestAnalyzeFlagsOrderByColumnLength(t *testing.T) {
	opt := NewOptimizerWithConfig(&OptimizeConfig{OrderByMaxColumnLength: 64})
	report := opt.Analyze("SELECT * FROM users ORDER BY status", &sqlfacts.StatementFacts{
		Kind:    sqlfacts.StmtSelect,
		Tables:  []sqlfacts.TableRef{{Name: "users"}},
		OrderBy: []sqlfacts.ColumnRef{{Table: "users", Name: "status"}},
	}, nil, map[string]*sqlmeta.TableInfo{
		"users": testTableInfoWithColumn("public", "users", 1000, &sqlmeta.ColumnMeta{
			Schema: "public", Table: "users", Name: "status", DataType: "text",
		}, &sqlmeta.ColumnStats{
			Schema: "public", Table: "users", Name: "status", AvgWidth: 128,
		}),
	})

	issue := issueByType(report, "orderby_column_length")
	if issue == nil {
		t.Fatalf("expected orderby_column_length issue, got %#v", report.Issues)
	}
	if issue.Evidence["estimated_width"] != int64(128) {
		t.Fatalf("expected width evidence, got %#v", issue.Evidence)
	}
}

func TestAnalyzeUsesRequestScopedRuleSelector(t *testing.T) {
	opt := NewOptimizerWithConfig(&OptimizeConfig{LargeTableRows: 1000})
	facts := &sqlfacts.StatementFacts{
		Kind:        sqlfacts.StmtSelect,
		Tables:      []sqlfacts.TableRef{{Schema: "public", Name: "users"}},
		SelectStars: []sqlfacts.SelectStarRef{{}},
		HasWhere:    true,
		WhereCols:   []sqlfacts.ColumnRef{{Table: "users", Name: "city"}},
	}
	plan := &sqlplan.PlanNode{
		NodeType: "Seq Scan",
		Relation: "users",
		PlanRows: 12,
		Filter:   "(city = 'shanghai'::text)",
	}
	tables := map[string]*sqlmeta.TableInfo{
		"users": testTableInfo("public", "users", 50000, nil),
	}

	staticOnly := opt.Analyze("SELECT * FROM users WHERE city = 'shanghai'", facts, plan, tables,
		WithRuleSelector(corerule.Selector{Phases: []string{"static"}}))
	if hasIssueType(staticOnly, "pg.seq_scan_large_table") {
		t.Fatalf("expected plan rule to be skipped by request selector, got %#v", staticOnly.Issues)
	}
	if !hasIssueType(staticOnly, "select_star") {
		t.Fatalf("expected static rule to run, got %#v", staticOnly.Issues)
	}

	dynamicOnly := opt.Analyze("SELECT * FROM users WHERE city = 'shanghai'", facts, plan, tables,
		WithRuleSelector(corerule.Selector{Include: []string{"pg.seq_scan_large_table"}}))
	if !hasIssueType(dynamicOnly, "pg.seq_scan_large_table") {
		t.Fatalf("expected request-selected dynamic rule, got %#v", dynamicOnly.Issues)
	}
	if hasIssueType(dynamicOnly, "select_star") {
		t.Fatalf("expected include selector to exclude unrelated static rules, got %#v", dynamicOnly.Issues)
	}
}

func hasIssueType(report *OptimizeResult, issueType string) bool {
	return issueByType(report, issueType) != nil
}

func issueByType(report *OptimizeResult, issueType string) *Issue {
	if report == nil {
		return nil
	}
	for _, issue := range report.Issues {
		if issue != nil && issue.Type == issueType {
			return issue
		}
	}
	return nil
}

func testTableInfoWithColumn(schema, table string, rows int64, col *sqlmeta.ColumnMeta, stat *sqlmeta.ColumnStats) *sqlmeta.TableInfo {
	meta := &sqlmeta.TableMeta{
		Schema:  schema,
		Name:    table,
		Rows:    rows,
		Columns: []*sqlmeta.ColumnMeta{col},
	}
	stats := &sqlmeta.TableStats{Schema: schema, Table: table, Rows: rows, ColumnStats: map[string]*sqlmeta.ColumnStats{}}
	if stat != nil {
		stats.ColumnStats[strings.ToLower(stat.Name)] = stat
	}
	return sqlmeta.NewTableInfo(meta, stats)
}

func testTableInfo(schema, table string, rows int64, indexedColumns []string) *sqlmeta.TableInfo {
	meta := &sqlmeta.TableMeta{
		Schema: schema,
		Name:   table,
		Rows:   rows,
		Columns: []*sqlmeta.ColumnMeta{
			{Schema: schema, Table: table, Name: "id"},
			{Schema: schema, Table: table, Name: "user_id"},
			{Schema: schema, Table: table, Name: "city"},
			{Schema: schema, Table: table, Name: "status"},
			{Schema: schema, Table: table, Name: "created_at"},
		},
	}
	for _, col := range indexedColumns {
		meta.Indexes = append(meta.Indexes, &sqlmeta.IndexMeta{
			Schema:    schema,
			Table:     table,
			Name:      "idx_" + table + "_" + col,
			IndexType: "btree",
			Columns:   []sqlmeta.IndexColumn{{Name: col, Position: 1}},
		})
	}
	return sqlmeta.NewTableInfo(meta, &sqlmeta.TableStats{Schema: schema, Table: table, Rows: rows})
}

func testTableInfoWithColumns(schema, table string, rows int64, columns []*sqlmeta.ColumnMeta) *sqlmeta.TableInfo {
	meta := &sqlmeta.TableMeta{
		Schema:  schema,
		Name:    table,
		Rows:    rows,
		Columns: columns,
	}
	return sqlmeta.NewTableInfo(meta, &sqlmeta.TableStats{Schema: schema, Table: table, Rows: rows})
}

func testTableInfoWithGeneratedID(schema, table string, identity bool, defaultExpr string) *sqlmeta.TableInfo {
	meta := &sqlmeta.TableMeta{
		Schema: schema,
		Name:   table,
		Rows:   100,
		Columns: []*sqlmeta.ColumnMeta{
			{Schema: schema, Table: table, Name: "id", Identity: identity, Default: defaultExpr},
			{Schema: schema, Table: table, Name: "name"},
		},
	}
	return sqlmeta.NewTableInfo(meta, &sqlmeta.TableStats{Schema: schema, Table: table, Rows: 100})
}
