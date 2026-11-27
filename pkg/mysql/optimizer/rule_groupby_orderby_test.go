package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

func TestGroupByOrderByRuleGroupByNoOrderByTriggered(t *testing.T) {
	ctx := newGroupByOrderByTestContext(t, "SELECT a, SUM(c) FROM t GROUP BY a", nil)

	result := (&GroupByOrderByRule{}).Analyze(ctx)
	if !hasIssue(result.Issues, IssueGroupByNoOrderBy) {
		t.Fatalf("expected issue type %s", IssueGroupByNoOrderBy)
	}
}

func TestGroupByOrderByRuleGroupByNoOrderByNotTriggeredWithOrderBy(t *testing.T) {
	ctx := newGroupByOrderByTestContext(t, "SELECT a, SUM(c) FROM t GROUP BY a ORDER BY a", nil)

	result := (&GroupByOrderByRule{}).Analyze(ctx)
	if hasIssue(result.Issues, IssueGroupByNoOrderBy) {
		t.Fatalf("did not expect issue type %s", IssueGroupByNoOrderBy)
	}
}

func TestGroupByOrderByRuleGroupByNoOrderByCanBeDisabled(t *testing.T) {
	ctx := newGroupByOrderByTestContext(t, "SELECT a, SUM(c) FROM t GROUP BY a", map[string]bool{
		"groupby_orderby.groupby_no_order_by": true,
	})

	result := (&GroupByOrderByRule{}).Analyze(ctx)
	if hasIssue(result.Issues, IssueGroupByNoOrderBy) {
		t.Fatalf("did not expect issue type %s when disabled", IssueGroupByNoOrderBy)
	}
}

func TestGroupByOrderByRuleGroupByNoOrderByNotTriggeredWithoutGroupBy(t *testing.T) {
	ctx := newGroupByOrderByTestContext(t, "SELECT a FROM t ORDER BY a", nil)

	result := (&GroupByOrderByRule{}).Analyze(ctx)
	if hasIssue(result.Issues, IssueGroupByNoOrderBy) {
		t.Fatalf("did not expect issue type %s", IssueGroupByNoOrderBy)
	}
}

func TestGroupByOrderByRuleGroupByConstOrOrdinalTriggeredByConstant(t *testing.T) {
	ctx := newGroupByOrderByTestContext(t, "SELECT a FROM t GROUP BY 'x'", nil)

	result := (&GroupByOrderByRule{}).Analyze(ctx)
	issue := findIssueInSlice(result.Issues, IssueGroupByConstOrOrdinal)
	if issue == nil {
		t.Fatalf("expected issue type %s", IssueGroupByConstOrOrdinal)
	}
	if issue.Severity != analysis.SeverityNotice {
		t.Fatalf("severity = %v, want %v", issue.Severity, analysis.SeverityNotice)
	}
}

func TestGroupByOrderByRuleGroupByConstOrOrdinalTriggeredByOrdinal(t *testing.T) {
	ctx := newGroupByOrderByTestContext(t, "SELECT a, b FROM t GROUP BY 1", nil)

	result := (&GroupByOrderByRule{}).Analyze(ctx)
	if !hasIssue(result.Issues, IssueGroupByConstOrOrdinal) {
		t.Fatalf("expected issue type %s", IssueGroupByConstOrOrdinal)
	}
}

func TestGroupByOrderByRuleGroupByConstOrOrdinalNotTriggeredByColumn(t *testing.T) {
	ctx := newGroupByOrderByTestContext(t, "SELECT a FROM t GROUP BY a", nil)

	result := (&GroupByOrderByRule{}).Analyze(ctx)
	if hasIssue(result.Issues, IssueGroupByConstOrOrdinal) {
		t.Fatalf("did not expect issue type %s", IssueGroupByConstOrOrdinal)
	}
}

func TestGroupByOrderByRuleGroupByConstOrOrdinalCanBeDisabled(t *testing.T) {
	ctx := newGroupByOrderByTestContext(t, "SELECT a FROM t GROUP BY 1", map[string]bool{
		"groupby_orderby.groupby_const_or_ordinal": true,
	})

	result := (&GroupByOrderByRule{}).Analyze(ctx)
	if hasIssue(result.Issues, IssueGroupByConstOrOrdinal) {
		t.Fatalf("did not expect issue type %s when disabled", IssueGroupByConstOrOrdinal)
	}
}

func TestGroupByOrderByRuleOrderByConstItemTriggeredByConstant(t *testing.T) {
	ctx := newGroupByOrderByTestContext(t, "SELECT a FROM t ORDER BY 'x'", nil)

	result := (&GroupByOrderByRule{}).Analyze(ctx)
	issue := findIssueInSlice(result.Issues, IssueOrderByConstItem)
	if issue == nil {
		t.Fatalf("expected issue type %s", IssueOrderByConstItem)
	}
	if issue.Severity != analysis.SeverityNotice {
		t.Fatalf("severity = %v, want %v", issue.Severity, analysis.SeverityNotice)
	}
	if hasIssue(result.Issues, IssueOrderByNotColumn) {
		t.Fatalf("did not expect issue type %s when constant issue already exists", IssueOrderByNotColumn)
	}
}

func TestGroupByOrderByRuleOrderByConstItemNotTriggeredByColumn(t *testing.T) {
	ctx := newGroupByOrderByTestContext(t, "SELECT a FROM t ORDER BY a", nil)

	result := (&GroupByOrderByRule{}).Analyze(ctx)
	if hasIssue(result.Issues, IssueOrderByConstItem) {
		t.Fatalf("did not expect issue type %s", IssueOrderByConstItem)
	}
}

func TestGroupByOrderByRuleOrderByConstItemCanBeDisabled(t *testing.T) {
	ctx := newGroupByOrderByTestContext(t, "SELECT a FROM t ORDER BY 'x'", map[string]bool{
		"groupby_orderby.orderby_const_item": true,
	})

	result := (&GroupByOrderByRule{}).Analyze(ctx)
	if hasIssue(result.Issues, IssueOrderByConstItem) {
		t.Fatalf("did not expect issue type %s when disabled", IssueOrderByConstItem)
	}
}

func TestGroupByOrderByRuleOrderByMixedAscDescTriggered(t *testing.T) {
	ctx := newGroupByOrderByTestContext(t, "SELECT a FROM t ORDER BY a ASC, b DESC", nil)

	result := (&GroupByOrderByRule{}).Analyze(ctx)
	issue := findIssueInSlice(result.Issues, IssueOrderByMixedAscDesc)
	if issue == nil {
		t.Fatalf("expected issue type %s", IssueOrderByMixedAscDesc)
	}
	if issue.Severity != analysis.SeverityNotice {
		t.Fatalf("severity = %v, want %v", issue.Severity, analysis.SeverityNotice)
	}
}

func TestGroupByOrderByRuleOrderByMixedAscDescTriggeredByImplicitAsc(t *testing.T) {
	ctx := newGroupByOrderByTestContext(t, "SELECT a FROM t ORDER BY a, b DESC", nil)

	result := (&GroupByOrderByRule{}).Analyze(ctx)
	if !hasIssue(result.Issues, IssueOrderByMixedAscDesc) {
		t.Fatalf("expected issue type %s", IssueOrderByMixedAscDesc)
	}
}

func TestGroupByOrderByRuleOrderByMixedAscDescNotTriggeredBySameDirection(t *testing.T) {
	ctx := newGroupByOrderByTestContext(t, "SELECT a FROM t ORDER BY a DESC, b DESC", nil)

	result := (&GroupByOrderByRule{}).Analyze(ctx)
	if hasIssue(result.Issues, IssueOrderByMixedAscDesc) {
		t.Fatalf("did not expect issue type %s", IssueOrderByMixedAscDesc)
	}
}

func TestGroupByOrderByRuleOrderByMixedAscDescCanBeDisabled(t *testing.T) {
	ctx := newGroupByOrderByTestContext(t, "SELECT a FROM t ORDER BY a ASC, b DESC", map[string]bool{
		"groupby_orderby.orderby_mixed_asc_desc": true,
	})

	result := (&GroupByOrderByRule{}).Analyze(ctx)
	if hasIssue(result.Issues, IssueOrderByMixedAscDesc) {
		t.Fatalf("did not expect issue type %s when disabled", IssueOrderByMixedAscDesc)
	}
}

func TestGroupByOrderByRuleOrderByMixedAscDescNotTriggeredOnMySQL8(t *testing.T) {
	ctx := newGroupByOrderByTestContextWithVersion(
		t,
		"SELECT a FROM t ORDER BY a ASC, b DESC",
		nil,
		util.MySQLVersion{MySQLDBType: 1, Major: 8, Minor: 0, Patch: 34},
	)

	result := (&GroupByOrderByRule{}).Analyze(ctx)
	if hasIssue(result.Issues, IssueOrderByMixedAscDesc) {
		t.Fatalf("did not expect issue type %s on MySQL 8+", IssueOrderByMixedAscDesc)
	}
}

func newGroupByOrderByTestContext(t *testing.T, sql string, disabledRules map[string]bool) *AnalyzeContext {
	t.Helper()

	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL failed: %v", err)
	}

	return &AnalyzeContext{
		SQL:                sql,
		Stmt:               parser.ConvertTiDBStmtToCustom(tidbStmt),
		Language:           "en",
		OptimizationConfig: DefaultOptimizationConfig(),
		RulePolicy: &RulePolicy{
			DisabledRules: disabledRules,
		},
	}
}

func newGroupByOrderByTestContextWithVersion(t *testing.T, sql string, disabledRules map[string]bool, version util.MySQLVersion) *AnalyzeContext {
	t.Helper()

	ctx := newGroupByOrderByTestContext(t, sql, disabledRules)
	ctx.DBCtx = &db.DBContext{Version: version}
	return ctx
}
