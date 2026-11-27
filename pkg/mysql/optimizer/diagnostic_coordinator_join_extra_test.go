package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
)

// leftRightJoinFixture is the J-1 fixture with a configurable join direction.
// users is served by ref/10, orders is a full scan on idx_create_time that the
// ON function DATE(o.create_time) blocks.
func leftRightJoinFixture(t *testing.T, joinKeyword string) []*Issue {
	t.Helper()
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u "+joinKeyword+" JOIN orders o ON DATE(o.create_time) = u.create_time",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id", "create_time"}, indexes: map[string][]string{"idx_users_create_time": {"create_time"}}},
			"orders": {columns: []string{"id", "user_id", "create_time"}, indexes: map[string][]string{"idx_create_time": {"create_time"}}},
		},
		map[string]explain.ExplainTableAccess{
			"users":  {AccessType: "ref", RowsExaminedPerScan: 10, Filtered: 100},
			"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000, Filtered: 100},
		},
	)
	return analyzeJoinCoordination(ctx)
}

// TestJoinCoordinationLeftJoinUpgradesOnlyExplainedSide locks J-2: the LEFT JOIN
// direction does not change the same-side attribution rule. Only the side whose
// ON column is wrapped in a function upgrades; the other side keeps its own
// ref/10 access and produces no scan symptom.
func TestJoinCoordinationLeftJoinUpgradesOnlyExplainedSide(t *testing.T) {
	issues := leftRightJoinFixture(t, "LEFT")

	ops := issuesOfType(issues, IssueJoinOnOpCol)
	if len(ops) != 1 || ops[0].Severity != analysis.SeverityWarning {
		t.Fatalf("LEFT JOIN blocked ON fact = %+v, want one Warning", ops)
	}
	if ops[0].Table != "orders" || ops[0].TableAlias != "o" {
		t.Fatalf("LEFT JOIN fact relation = %s/%s, want orders/o", ops[0].Table, ops[0].TableAlias)
	}
	if ops[0].DetailRef == nil || ops[0].DetailRef.ID != OptJoinBlockedExistingIndexDetail.ID {
		t.Fatalf("LEFT JOIN detail = %+v, want %s", ops[0].DetailRef, OptJoinBlockedExistingIndexDetail.ID)
	}
	if ops[0].DetailRef.Args["Expression"] != "DATE(create_time)" || ops[0].DetailRef.Args["Index"] != "idx_create_time" {
		t.Fatalf("LEFT JOIN detail args = %+v, want DATE(create_time) / idx_create_time", ops[0].DetailRef.Args)
	}
	if len(issuesOfType(issues, IssueJoinFullScan)) != 0 {
		t.Fatalf("LEFT JOIN explained side kept JOIN_FULL_SCAN: %+v", issues)
	}
	if len(issuesOfType(issues, IssueJoinNoIndex)) != 0 {
		t.Fatalf("LEFT JOIN indexed side invented JOIN_NO_INDEX: %+v", issues)
	}
}

// TestJoinCoordinationRightJoinUpgradesOnlyExplainedSide locks J-3 for the
// RIGHT JOIN direction.
func TestJoinCoordinationRightJoinUpgradesOnlyExplainedSide(t *testing.T) {
	issues := leftRightJoinFixture(t, "RIGHT")

	ops := issuesOfType(issues, IssueJoinOnOpCol)
	if len(ops) != 1 || ops[0].Severity != analysis.SeverityWarning {
		t.Fatalf("RIGHT JOIN blocked ON fact = %+v, want one Warning", ops)
	}
	if ops[0].Table != "orders" || ops[0].TableAlias != "o" {
		t.Fatalf("RIGHT JOIN fact relation = %s/%s, want orders/o", ops[0].Table, ops[0].TableAlias)
	}
	if ops[0].DetailRef == nil || ops[0].DetailRef.ID != OptJoinBlockedExistingIndexDetail.ID || ops[0].DetailRef.Args["Index"] != "idx_create_time" {
		t.Fatalf("RIGHT JOIN detail = %+v, want blocked idx_create_time", ops[0].DetailRef)
	}
	if len(issuesOfType(issues, IssueJoinFullScan)) != 0 {
		t.Fatalf("RIGHT JOIN explained side kept JOIN_FULL_SCAN: %+v", issues)
	}
}

// TestJoinCoordinationArithmeticOnFactUpgrades locks J-4: an arithmetic ON
// expression is a blocking fact just like a function call. The blocked side
// upgrades; the unrelated JOIN_BUFFER_USED symptom on the other side is kept
// because the fact does not explain that side's access path.
func TestJoinCoordinationArithmeticOnFactUpgrades(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u JOIN orders o ON u.create_time + 1 = o.create_time",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id", "create_time"}, indexes: map[string][]string{"idx_users_create_time": {"create_time"}}},
			"orders": {columns: []string{"id", "user_id", "create_time"}, indexes: map[string][]string{"idx_create_time": {"create_time"}}},
		},
		map[string]explain.ExplainTableAccess{
			"users":  {AccessType: "ALL", RowsExaminedPerScan: 20000, Filtered: 100},
			"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000, Filtered: 100, UsingJoinBuffer: "hash join"},
		},
	)
	issues := analyzeJoinCoordination(ctx)

	ops := issuesOfType(issues, IssueJoinOnOpCol)
	if len(ops) != 1 || ops[0].Severity != analysis.SeverityWarning {
		t.Fatalf("arithmetic ON fact = %+v, want one Warning", ops)
	}
	if ops[0].Table != "users" || ops[0].TableAlias != "u" {
		t.Fatalf("arithmetic ON fact relation = %s/%s, want users/u", ops[0].Table, ops[0].TableAlias)
	}
	if ops[0].DetailRef == nil || ops[0].DetailRef.ID != OptJoinBlockedExistingIndexDetail.ID || ops[0].DetailRef.Args["Index"] != "idx_users_create_time" {
		t.Fatalf("arithmetic ON detail = %+v, want blocked idx_users_create_time", ops[0].DetailRef)
	}
	if len(issuesOfType(issues, IssueJoinBufferUsed)) != 1 {
		t.Fatalf("unrelated JOIN_BUFFER_USED was dropped: %+v", issues)
	}
}

// TestJoinCoordinationUsingClauseProducesNoFunctionFact locks J-12: a USING
// clause has no ON expression, so no JOIN_ON_OP_COL fact exists and the join
// buffer symptom is not attributed to any blocked index.
func TestJoinCoordinationUsingClauseProducesNoFunctionFact(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u JOIN orders o USING (id)",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id", "create_time"}, indexes: map[string][]string{"idx_users_id": {"id"}}},
			"orders": {columns: []string{"id", "create_time"}, indexes: map[string][]string{"idx_orders_id": {"id"}}},
		},
		map[string]explain.ExplainTableAccess{
			"users":  {AccessType: "ALL", RowsExaminedPerScan: 20000, Filtered: 100},
			"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000, Filtered: 100, UsingJoinBuffer: "hash join"},
		},
	)
	issues := analyzeJoinCoordination(ctx)

	if len(issuesOfType(issues, IssueJoinOnOpCol)) != 0 {
		t.Fatalf("USING clause invented a JOIN ON function fact: %+v", issues)
	}
	if len(issuesOfType(issues, IssueJoinBufferUsed)) != 1 {
		t.Fatalf("USING clause join buffer symptom = %+v, want it preserved", issues)
	}
}

// TestJoinCoordinationSelfJoinBindsByAlias locks J-13: two aliases of the same
// physical table are distinguished by alias, so the fact binds to u2 and u1's
// own served access is untouched.
func TestJoinCoordinationSelfJoinBindsByAlias(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u1 JOIN users u2 ON DATE(u2.create_time) = u1.create_time",
		map[string]joinCoordTable{
			"users": {columns: []string{"id", "create_time"}, indexes: map[string][]string{"idx_users_create_time": {"create_time"}}},
		},
		map[string]explain.ExplainTableAccess{
			"users": {AccessType: "ALL", RowsExaminedPerScan: 20000, Filtered: 100},
		},
	)
	issues := analyzeJoinCoordination(ctx)

	ops := issuesOfType(issues, IssueJoinOnOpCol)
	if len(ops) != 1 || ops[0].Severity != analysis.SeverityWarning {
		t.Fatalf("self-join ON fact = %+v, want one Warning", ops)
	}
	if ops[0].TableAlias != "u2" {
		t.Fatalf("self-join fact alias = %q, want u2", ops[0].TableAlias)
	}
	if ops[0].DetailRef == nil || ops[0].DetailRef.ID != OptJoinBlockedExistingIndexDetail.ID || ops[0].DetailRef.Args["Index"] != "idx_users_create_time" {
		t.Fatalf("self-join detail = %+v, want blocked idx_users_create_time", ops[0].DetailRef)
	}
}

// TestJoinCoordinationNullCurrentKeyStillUpgrades locks J-15: an EXPLAIN key of
// "NULL" is treated the same as an empty key, so the ON fact still upgrades.
func TestJoinCoordinationNullCurrentKeyStillUpgrades(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u JOIN orders o ON DATE(o.create_time) = u.create_time",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id", "create_time"}, indexes: map[string][]string{"idx_users_create_time": {"create_time"}}},
			"orders": {columns: []string{"id", "user_id", "create_time"}, indexes: map[string][]string{"idx_create_time": {"create_time"}}},
		},
		map[string]explain.ExplainTableAccess{
			"users":  {AccessType: "ref", RowsExaminedPerScan: 10, Filtered: 100},
			"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000, Filtered: 100, RawKey: "NULL"},
		},
	)
	issues := analyzeJoinCoordination(ctx)

	ops := issuesOfType(issues, IssueJoinOnOpCol)
	if len(ops) != 1 || ops[0].Severity != analysis.SeverityWarning {
		t.Fatalf("NULL key ON fact = %+v, want one Warning", ops)
	}
	if ops[0].DetailRef == nil || ops[0].DetailRef.ID != OptJoinBlockedExistingIndexDetail.ID || ops[0].DetailRef.Args["Index"] != "idx_create_time" {
		t.Fatalf("NULL key detail = %+v, want blocked idx_create_time", ops[0].DetailRef)
	}
	if len(issuesOfType(issues, IssueJoinFullScan)) != 0 {
		t.Fatalf("NULL key side kept JOIN_FULL_SCAN: %+v", issues)
	}
}

// TestJoinCoordinationOtherServingColumnDoesNotSuppressSymptoms locks J-16: an
// extra ordinary ON equality on the same side makes the side partially served.
// The blocking fact still upgrades (the access assessment is MissingPath, not a
// proven full-path explanation), and the side's JOIN_NO_INDEX diagnosis stays.
// The fixture intentionally observes behavior, not a required root cause: the
// fact does not absorb the access-path diagnosis of the partially served side.
func TestJoinCoordinationOtherServingColumnDoesNotSuppressSymptoms(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u JOIN orders o ON DATE(o.create_time) = u.create_time AND o.id = u.id",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id", "create_time"}, indexes: map[string][]string{"idx_users_create_time": {"create_time"}}},
			"orders": {columns: []string{"id", "user_id", "create_time"}, indexes: map[string][]string{"idx_create_time": {"create_time"}}},
		},
		map[string]explain.ExplainTableAccess{
			"users":  {AccessType: "ref", RowsExaminedPerScan: 10, Filtered: 100},
			"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000, Filtered: 100},
		},
	)
	issues := analyzeJoinCoordination(ctx)

	ops := issuesOfType(issues, IssueJoinOnOpCol)
	if len(ops) != 1 || ops[0].Severity != analysis.SeverityWarning {
		t.Fatalf("blocked ON fact = %+v, want one Warning", ops)
	}
	// The partially served orders side keeps its access-path diagnosis, and the
	// other side keeps its own independent JOIN_NO_INDEX.
	noIndex := issuesOfType(issues, IssueJoinNoIndex)
	if len(noIndex) != 2 {
		t.Fatalf("JOIN_NO_INDEX = %+v, want both sides preserved", noIndex)
	}
	if !hasJoinNoIndexFor(noIndex, "orders", "o") {
		t.Fatalf("partially served side lost JOIN_NO_INDEX: %+v", noIndex)
	}
	if !hasJoinNoIndexFor(noIndex, "users", "u") {
		t.Fatalf("users side lost its independent JOIN_NO_INDEX: %+v", noIndex)
	}
}

// hasJoinNoIndexFor reports whether a JOIN_NO_INDEX issue targets the given
// relation and alias.
func hasJoinNoIndexFor(issues []*Issue, table, alias string) bool {
	for _, issue := range issues {
		if issue.Table == table && issue.TableAlias == alias {
			return true
		}
	}
	return false
}

// TestJoinCoordinationBothSidesUpgradeIndependently locks J-18: when both sides
// carry a function ON fact, each upgrades its own side and neither suppresses
// the other.
func TestJoinCoordinationBothSidesUpgradeIndependently(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u JOIN orders o ON DATE(u.create_time) = o.create_time AND DATE(o.id) = u.id",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id", "create_time"}, indexes: map[string][]string{"idx_users_create_time": {"create_time"}}},
			"orders": {columns: []string{"id", "user_id", "create_time"}, indexes: map[string][]string{"idx_create_time": {"create_time"}, "idx_orders_id": {"id"}}},
		},
		map[string]explain.ExplainTableAccess{
			"users":  {AccessType: "ALL", RowsExaminedPerScan: 20000, Filtered: 100},
			"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000, Filtered: 100},
		},
	)
	issues := analyzeJoinCoordination(ctx)

	ops := issuesOfType(issues, IssueJoinOnOpCol)
	if len(ops) != 2 {
		t.Fatalf("blocked ON facts = %d, want 2 (issues=%+v)", len(ops), issues)
	}
	sides := map[string]bool{}
	for _, issue := range ops {
		if issue.Severity != analysis.SeverityWarning {
			t.Fatalf("both sides must upgrade: %+v", issue)
		}
		sides[issue.TableAlias] = true
	}
	if !sides["u"] || !sides["o"] {
		t.Fatalf("upgraded sides = %v, want both u and o", sides)
	}
}

// TestJoinCoordinationSameSideBufferAndScanBothSuppressed locks J-19: when the
// blocked ON column is the only join column on a side, the blocking fact
// explains that side completely, so both JOIN_FULL_SCAN and JOIN_BUFFER_USED
// are suppressed and their evidence lands on the surviving fact.
func TestJoinCoordinationSameSideBufferAndScanBothSuppressed(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u JOIN orders o ON DATE(o.create_time) = u.create_time",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id", "create_time"}, indexes: map[string][]string{"idx_users_create_time": {"create_time"}}},
			"orders": {columns: []string{"id", "user_id", "create_time"}, indexes: map[string][]string{"idx_create_time": {"create_time"}}},
		},
		map[string]explain.ExplainTableAccess{
			"users":  {AccessType: "ref", RowsExaminedPerScan: 10, Filtered: 100},
			"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000, Filtered: 100, UsingJoinBuffer: "hash join"},
		},
	)
	issues := analyzeJoinCoordination(ctx)

	ops := issuesOfType(issues, IssueJoinOnOpCol)
	if len(ops) != 1 || ops[0].Severity != analysis.SeverityWarning {
		t.Fatalf("blocked ON fact = %+v, want one Warning", ops)
	}
	if ops[0].AccessType != "ALL" || ops[0].Rows != 20000 {
		t.Fatalf("suppressed scan evidence was not transferred: %+v", ops[0])
	}
	if len(issuesOfType(issues, IssueJoinFullScan)) != 0 {
		t.Fatalf("JOIN_FULL_SCAN was not suppressed: %+v", issues)
	}
	if len(issuesOfType(issues, IssueJoinBufferUsed)) != 0 {
		t.Fatalf("JOIN_BUFFER_USED was not suppressed by the same-side fact: %+v", issues)
	}
}

// TestJoinCoordinationSameSideSuppressorIsIndependentOfOnFacts locks J-20: a
// same-side JOIN_NO_INDEX suppresses the side's JOIN_FULL_SCAN on its own. The
// SQL carries no function or arithmetic ON expression, so no causal fact exists
// at all and the behavior cannot be attributed to one.
func TestJoinCoordinationSameSideSuppressorIsIndependentOfOnFacts(t *testing.T) {
	ctx := joinCoordinationContext(t,
		"SELECT * FROM users u JOIN orders o ON u.id = o.user_id",
		map[string]joinCoordTable{
			"users":  {columns: []string{"id"}, indexes: map[string][]string{"idx_users_id": {"id"}}},
			"orders": {columns: []string{"id", "user_id"}},
		},
		map[string]explain.ExplainTableAccess{
			"users":  {AccessType: "ref", RowsExaminedPerScan: 10, Filtered: 100},
			"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000, Filtered: 100},
		},
	)
	issues := analyzeJoinCoordination(ctx)

	if len(issuesOfType(issues, IssueJoinOnOpCol)) != 0 {
		t.Fatalf("plain equality ON produced a causal fact: %+v", issues)
	}
	if len(issuesOfType(issues, IssueJoinNoIndex)) == 0 {
		t.Fatalf("unindexed side lost JOIN_NO_INDEX: %+v", issues)
	}
	if len(issuesOfType(issues, IssueJoinFullScan)) != 0 {
		t.Fatalf("same-side JOIN_NO_INDEX did not suppress JOIN_FULL_SCAN: %+v", issues)
	}
}
