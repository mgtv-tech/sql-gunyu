package optimizer

import (
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func TestJoinRuleAnalyzeReportsJoinFullScan(t *testing.T) {
	ctx, _ := newJoinRuleAnalyzeContext(nil, nil)

	result := (&JoinRule{}).Analyze(ctx)
	if !hasIssue(result.Issues, IssueJoinFullScan) {
		t.Fatalf("expected issue type %s", IssueJoinFullScan)
	}
	if got := countIssueType(result.Issues, IssueJoinFullScan); got != 1 {
		t.Fatalf("expected 1 %s issue, got %d", IssueJoinFullScan, got)
	}
}

func TestJoinRuleAnalyzeCanDisableJoinFullScan(t *testing.T) {
	ctx, _ := newJoinRuleAnalyzeContext(map[string]bool{
		"join.full_scan": true,
	}, nil)

	result := (&JoinRule{}).Analyze(ctx)
	if hasIssue(result.Issues, IssueJoinFullScan) {
		t.Fatalf("did not expect issue type %s when disabled", IssueJoinFullScan)
	}
}

func TestJoinRuleAnalyzeSuppressesJoinFullScanWhenJoinBufferUsed(t *testing.T) {
	ctx, right := newJoinRuleAnalyzeContext(nil, nil)
	right.TableAccess.UsingJoinBuffer = "Block Nested Loop"

	result := (&JoinRule{}).Analyze(ctx)
	if !hasIssue(result.Issues, IssueJoinBufferUsed) {
		t.Fatalf("expected issue type %s", IssueJoinBufferUsed)
	}
	if !hasIssue(result.Issues, IssueJoinFullScan) {
		t.Fatalf("expected join rule to emit %s so the coordinator can suppress it", IssueJoinFullScan)
	}
	got := (&diagnosticCoordinator{}).Process(ctx, []*RuleResult{result})
	if hasIssue(got, IssueJoinFullScan) {
		t.Fatalf("did not expect issue type %s when join buffer issue exists", IssueJoinFullScan)
	}
	if !hasIssue(got, IssueJoinBufferUsed) {
		t.Fatalf("expected issue type %s after coordination", IssueJoinBufferUsed)
	}
}

func TestJoinRuleAnalyzeSuppressesJoinFullScanWhenJoinNoIndexExists(t *testing.T) {
	ctx, right := newJoinRuleAnalyzeContext(nil, map[string]*db.TableInfo{
		"orders": {
			Meta: &db.TableMeta{Name: "orders"},
			ColIndexes: map[string][]*db.TableIndexInfo{
				"user_id": {},
			},
		},
	})
	right.JoinFields.Add(explain.NewVirtualField(&parser.ColumnName{
		Table: parser.NewCIStr("orders"),
		Name:  parser.NewCIStr("user_id"),
	}, explain.VFieldJoinOn))

	result := (&JoinRule{}).Analyze(ctx)
	if !hasIssue(result.Issues, IssueJoinNoIndex) {
		t.Fatalf("expected issue type %s", IssueJoinNoIndex)
	}
	if !hasIssue(result.Issues, IssueJoinFullScan) {
		t.Fatalf("expected join rule to emit %s so the coordinator can suppress it", IssueJoinFullScan)
	}
	got := (&diagnosticCoordinator{}).Process(ctx, []*RuleResult{result})
	if hasIssue(got, IssueJoinFullScan) {
		t.Fatalf("did not expect issue type %s when no-index issue exists", IssueJoinFullScan)
	}
	if !hasIssue(got, IssueJoinNoIndex) {
		t.Fatalf("expected issue type %s after coordination", IssueJoinNoIndex)
	}
}

func TestJoinColumnsUnCoveredByIndexRequiresCompleteLeadingPrefix(t *testing.T) {
	idxA := newTableIndexInfo("idx_a", "orders", "a")
	idxB := newTableIndexInfo("idx_b", "orders", "b")
	idxAB := newTableIndexInfo("idx_ab", "orders", "a", "b")
	idxBA := newTableIndexInfo("idx_ba", "orders", "b", "a")
	idxXAB := newTableIndexInfo("idx_xab", "orders", "x", "a", "b")

	for _, test := range []struct {
		name    string
		indexes []*db.TableIndexInfo
		cols    []string
		covered bool
	}{
		{name: "single leading column", indexes: []*db.TableIndexInfo{idxAB}, cols: []string{"a"}, covered: true},
		{name: "complete composite prefix", indexes: []*db.TableIndexInfo{idxAB}, cols: []string{"a", "b"}, covered: true},
		{name: "equality key order is interchangeable", indexes: []*db.TableIndexInfo{idxBA}, cols: []string{"a", "b"}, covered: true},
		{name: "single prefix is incomplete", indexes: []*db.TableIndexInfo{idxA}, cols: []string{"a", "b"}},
		{name: "separate indexes are incomplete", indexes: []*db.TableIndexInfo{idxA, idxB}, cols: []string{"a", "b"}},
		{name: "non key leading column is incomplete", indexes: []*db.TableIndexInfo{idxXAB}, cols: []string{"a", "b"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			info := &db.TableInfo{
				Indexes:         test.indexes,
				ColIndexes:      map[string][]*db.TableIndexInfo{},
				FirstColIndexes: map[string][]*db.TableIndexInfo{},
			}
			for _, idx := range test.indexes {
				for position, col := range idx.GetColumnsL() {
					info.ColIndexes[col] = append(info.ColIndexes[col], idx)
					if position == 0 {
						info.FirstColIndexes[col] = append(info.FirstColIndexes[col], idx)
					}
				}
			}
			got := joinColumnsUnCoveredByIndex(info, test.cols)
			if test.covered && got != nil {
				t.Fatalf("uncovered columns = %v, want nil", got)
			}
			if !test.covered && !reflect.DeepEqual(got, test.cols) {
				t.Fatalf("uncovered columns = %v, want complete key %v", got, test.cols)
			}
		})
	}
}

func TestJoinRuleAnalyzeKeepsUnmatchedJoinTablesAndUsesExplainLines(t *testing.T) {
	root := explain.NewVirtualTable(parser.CIStr{}, explain.VTableSubquery, nil)

	left := newJoinRulePhysicalTable("users", "ref", 10)
	right := newJoinRulePhysicalTable("orders", "ALL", 20000)
	root.AddChild(left)
	root.AddChild(right)

	sub := explain.NewVirtualTable(parser.CIStr{}, explain.VTableSubquery, nil)
	payments := newJoinRulePhysicalTable("payments", "ALL", 15000)
	refunds := newJoinRulePhysicalTable("refunds", "ALL", 18000)
	sub.AddChild(payments)
	sub.AddChild(refunds)
	root.WhereSubs = append(root.WhereSubs, sub)

	ctx := &AnalyzeContext{
		Language:           "en",
		OptimizationConfig: DefaultOptimizationConfig(),
		VTable:             root,
		ExplainJSON: &explain.ExplainResult{
			QueryBlock: &explain.ExplainQueryBlock{
				NestedLoop: []*explain.ExplainNestedLoopItem{
					{Table: &explain.ExplainTableAccess{TableName: "users"}},
					{Table: &explain.ExplainTableAccess{TableName: "orders"}},
				},
			},
		},
	}

	result := (&JoinRule{}).Analyze(ctx)

	if got := countIssueType(result.Issues, IssueJoinFullScan); got != 3 {
		t.Fatalf("expected 3 %s issues, got %d", IssueJoinFullScan, got)
	}

	ordersIssue := findIssueByTableAndType(result.Issues, "orders", IssueJoinFullScan)
	if ordersIssue == nil {
		t.Fatalf("expected %s issue for orders", IssueJoinFullScan)
	}
	if ordersIssue.ExplainLine != 2 {
		t.Fatalf("orders ExplainLine = %d, want 2", ordersIssue.ExplainLine)
	}

	paymentsIssue := findIssueByTableAndType(result.Issues, "payments", IssueJoinFullScan)
	if paymentsIssue == nil {
		t.Fatalf("expected %s issue for payments", IssueJoinFullScan)
	}
	if paymentsIssue.ExplainLine != -1 {
		t.Fatalf("payments ExplainLine = %d, want -1", paymentsIssue.ExplainLine)
	}

	refundsIssue := findIssueByTableAndType(result.Issues, "refunds", IssueJoinFullScan)
	if refundsIssue == nil {
		t.Fatalf("expected %s issue for refunds", IssueJoinFullScan)
	}
	if refundsIssue.ExplainLine != -1 {
		t.Fatalf("refunds ExplainLine = %d, want -1", refundsIssue.ExplainLine)
	}
}

func newJoinRulePhysicalTable(name string, accessType string, rows int64) *explain.VirtualTable {
	vt := explain.NewVirtualTable(parser.NewCIStr(name), explain.VTablePhysical, nil)
	vt.RealName = parser.NewCIStr(name)
	vt.TableAccess = &explain.ExplainTableAccess{
		TableName:           name,
		AccessType:          accessType,
		RowsExaminedPerScan: rows,
	}
	return vt
}

func findIssueByTableAndType(issues []*Issue, table string, issueType IssueType) *Issue {
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		if issue.Type == issueType && issue.Table == table {
			return issue
		}
	}
	return nil
}

func newJoinRuleAnalyzeContext(disabledRules map[string]bool, tableInfos map[string]*db.TableInfo) (*AnalyzeContext, *explain.VirtualTable) {
	root := explain.NewVirtualTable(parser.CIStr{}, explain.VTableSubquery, nil)

	left := explain.NewVirtualTable(parser.NewCIStr("users"), explain.VTablePhysical, nil)
	left.RealName = parser.NewCIStr("users")
	left.Schema = parser.NewCIStr(testRelationDatabase())
	left.TableAccess = &explain.ExplainTableAccess{
		TableName:           "users",
		AccessType:          "ref",
		RowsExaminedPerScan: 10,
	}

	right := explain.NewVirtualTable(parser.NewCIStr("orders"), explain.VTablePhysical, nil)
	right.RealName = parser.NewCIStr("orders")
	right.Schema = parser.NewCIStr(testRelationDatabase())
	right.TableAccess = &explain.ExplainTableAccess{
		TableName:           "orders",
		AccessType:          "ALL",
		RowsExaminedPerScan: 20000,
	}

	root.AddChild(left)
	root.AddChild(right)

	rulePolicy := DefaultRulePolicy()
	rulePolicy.DisabledRules = disabledRules

	return &AnalyzeContext{
		Language:           "en",
		Schema:             testRelationDatabase(),
		RulePolicy:         rulePolicy,
		OptimizationConfig: DefaultOptimizationConfig(),
		VTable:             root,
		ExplainJSON:        &explain.ExplainResult{QueryBlock: &explain.ExplainQueryBlock{}},
		TableInfos:         keyedTableInfos(tableInfos),
	}, right
}

func TestJoinDriverTableDisabledByDefaultAndOptIn(t *testing.T) {
	if !DefaultRulePolicy().DisabledRules["join.driver_table"] {
		t.Fatal("expected DefaultRulePolicy to disable join.driver_table by default")
	}

	resolvedDefault, err := (RulePolicy{}).Resolve()
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if !resolvedDefault.DisabledRules["join.driver_table"] {
		t.Fatal("expected resolved zero RulePolicy to keep join.driver_table disabled by default")
	}

	resolvedOptIn, err := (RulePolicy{
		DisabledRules: map[string]bool{"join.driver_table": false},
	}).Resolve()
	if err != nil {
		t.Fatalf("Resolve(opt-in) error = %v", err)
	}
	if resolvedOptIn.DisabledRules["join.driver_table"] {
		t.Fatal("expected explicit opt-in DisabledRules[join.driver_table]=false to remain enabled after Resolve")
	}

	buildCtx := func(policy *RulePolicy) *AnalyzeContext {
		root := explain.NewVirtualTable(parser.CIStr{}, explain.VTableSubquery, nil)
		orders := newJoinRulePhysicalTable("orders", "ALL", 119818)
		orders.Schema = parser.NewCIStr(testRelationDatabase())
		customers := newJoinRulePhysicalTable("customers", "eq_ref", 1)
		customers.Schema = parser.NewCIStr(testRelationDatabase())
		root.AddChild(orders)
		root.AddChild(customers)

		return &AnalyzeContext{
			Language:           "en",
			Schema:             testRelationDatabase(),
			RulePolicy:         policy,
			OptimizationConfig: DefaultOptimizationConfig(),
			VTable:             root,
			ExplainJSON: &explain.ExplainResult{
				QueryBlock: &explain.ExplainQueryBlock{
					NestedLoop: []*explain.ExplainNestedLoopItem{
						{Table: orders.TableAccess},
						{Table: customers.TableAccess},
					},
				},
			},
			TableInfos: keyedTableInfos(map[string]*db.TableInfo{
				"orders":    {Meta: &db.TableMeta{Schema: testRelationDatabase(), Name: "orders", Rows: 120000}},
				"customers": {Meta: &db.TableMeta{Schema: testRelationDatabase(), Name: "customers", Rows: 5000}},
			}),
		}
	}

	rule := &JoinRule{}

	for _, tc := range []struct {
		name   string
		policy *RulePolicy
	}{
		{name: "DefaultRulePolicy", policy: DefaultRulePolicy()},
		{name: "resolved default policy", policy: &resolvedDefault},
		{name: "nil RulePolicy fallback", policy: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := rule.Analyze(buildCtx(tc.policy))
			if issue := findIssueByTableAndType(result.Issues, "orders", IssueBadDriverTable); issue != nil {
				t.Fatalf("expected no %s issue by default, got %+v", IssueBadDriverTable, issue)
			}
			if issue := findIssueByTableAndType(result.Issues, "orders", IssueJoinFullScan); issue == nil {
				t.Fatalf("expected other join rules (%s) to remain active", IssueJoinFullScan)
			}
		})
	}

	t.Run("explicit opt-in enables join.driver_table", func(t *testing.T) {
		result := rule.Analyze(buildCtx(&resolvedOptIn))
		if issue := findIssueByTableAndType(result.Issues, "orders", IssueBadDriverTable); issue == nil {
			t.Fatalf("expected %s issue when explicitly opted in", IssueBadDriverTable)
		}
	})
}
