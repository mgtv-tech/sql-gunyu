package cost

import (
	"context"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

type derivedTestColumns struct{}

func (derivedTestColumns) GetTableColumns(_, table string) []string {
	switch strings.ToLower(table) {
	case "users":
		return []string{"id", "city", "status"}
	case "orders":
		return []string{"id", "user_id", "status", "amount", "created_at"}
	case "logs":
		return []string{"id", "user_id", "level", "created_at"}
	default:
		return nil
	}
}

func (derivedTestColumns) GetPrimaryKeyColumns(_ string, _ string) []string { return []string{"id"} }

func TestDerivedQueriesBuildAndOptimizeAsMaterializedRelations(t *testing.T) {
	tests := []struct {
		name         string
		sql          string
		sourceOp     PlanOperator
		candidateFor map[string][]string
	}{
		{
			name: "aggregate join",
			sql: `SELECT u.city, recent.user_id, recent.total_amount, recent.order_count
				FROM users u JOIN (
				  SELECT user_id, SUM(amount) AS total_amount, COUNT(*) AS order_count
				  FROM orders WHERE status = 'PAID' GROUP BY user_id HAVING order_count >= 2
				) recent ON recent.user_id = u.id WHERE u.status = 1`,
			sourceOp: PlanGroup,
			candidateFor: map[string][]string{
				"users":  {"status", "id", "city"},
				"orders": {"status", "created_at", "user_id", "amount"},
			},
		},
		{
			name: "union aggregate",
			sql: `SELECT user_id, COUNT(*) AS event_count FROM (
				SELECT user_id FROM orders WHERE status = 'PAID'
				UNION ALL SELECT user_id FROM logs WHERE level = 'ERROR'
			) events GROUP BY user_id HAVING event_count >= 3`,
			sourceOp: PlanAppend,
			candidateFor: map[string][]string{
				"orders": {"status", "created_at", "user_id"},
				"logs":   {"level", "created_at", "user_id"},
			},
		},
		{
			name: "window filter",
			sql: `SELECT ranked.user_id, ranked.id, ranked.amount, ranked.rn FROM (
				SELECT o.user_id, o.id, o.amount,
				ROW_NUMBER() OVER (PARTITION BY o.user_id ORDER BY o.amount DESC) AS rn
				FROM orders o WHERE o.status = 'PAID'
			) ranked WHERE ranked.rn <= 3`,
			sourceOp: PlanWindow,
			candidateFor: map[string][]string{
				"orders": {"status", "user_id", "amount", "created_at"},
			},
		},
	}

	infos := map[string]*db.TableInfo{
		"users":  createTestTableInfo("users", 50000),
		"orders": createTestTableInfo("orders", 200000),
		"logs":   createTestTableInfo("logs", 200000),
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			logical := buildDerivedTestLogicalQuery(t, test.sql)
			if !logicalContainsDerivedRelation(logical) {
				t.Fatal("logical query did not retain the derived relation")
			}
			baseline := NewPhysicalDesign(keyedTableInfos(infos))
			candidate := baseline.Clone()
			for table, columns := range test.candidateFor {
				index := db.NewVirtualIndex(table, "idx_derived_"+table, columns, &db.IndexStats{
					Cardinality: 10000, PrefixCardinalities: []int64{5, 1000, 10000, 10000},
				})
				candidate.Tables[tableKey(table)].AddedIndexes = append(candidate.Tables[tableKey(table)].AddedIndexes, index)
			}
			backend := NewInternalWhatIfBackend(nil, keyedTableInfos(infos))
			for name, design := range map[string]*PhysicalDesign{"before": baseline, "after": candidate} {
				plan, err := backend.Optimize(context.Background(), logical, design, DefaultGlobalOptimizeOptions())
				if err != nil || plan == nil || !plan.Valid || plan.Root == nil {
					t.Fatalf("%s plan=%#v err=%v", name, plan, err)
				}
				derived := findDerivedTestPlanNode(plan.Root, PlanDerivedScan)
				if derived == nil {
					t.Fatalf("%s plan has no materialized derived scan: %s", name, plan.Root)
				}
				if findDerivedTestPlanNode(derived, test.sourceOp) == nil {
					t.Fatalf("%s derived producer has no %s: %s", name, test.sourceOp, derived)
				}
			}
		})
	}
}

func buildDerivedTestLogicalQuery(t *testing.T, sql string) *LogicalQuery {
	t.Helper()
	stmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatal(err)
	}
	custom := parser.ConvertTiDBStmtToCustom(stmt)
	root, err := explain.NewVirtualTableBuilder().WithColumnProvider(derivedTestColumns{}).BuildVirtualTable(custom)
	if err != nil {
		t.Fatal(err)
	}
	logical, err := BuildLogicalQuery(custom, root)
	if err != nil {
		t.Fatal(err)
	}
	return logical
}

func logicalContainsDerivedRelation(query *LogicalQuery) bool {
	if query == nil {
		return false
	}
	for _, table := range query.Tables {
		if table != nil && table.DerivedName != "" && table.SourceQuery != nil {
			return true
		}
	}
	return false
}

func findDerivedTestPlanNode(root *PlanNode, operator PlanOperator) *PlanNode {
	if root == nil {
		return nil
	}
	if root.Operator == operator {
		return root
	}
	for _, child := range root.Children {
		if found := findDerivedTestPlanNode(child, operator); found != nil {
			return found
		}
	}
	return nil
}
