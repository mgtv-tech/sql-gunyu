package cost

import (
	"math"
	"os"
	"slices"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
)

func TestWorkFilterImpossibleRequiresEveryBranchToBeEmpty(t *testing.T) {
	for _, tc := range []struct {
		where      string
		impossible bool
	}{
		{"id = NULL", true},
		{"id = NULL OR id NOT IN (1, NULL)", true},
		{"id = NULL OR id = 1", false},
		{"id <=> NULL", false},
		{"id = ?", false},
		{"id NOT IN (1, ?)", false},
	} {
		t.Run(tc.where, func(t *testing.T) {
			stmt, err := parser.ParseOneStmt("SELECT id FROM t WHERE " + tc.where)
			if err != nil {
				t.Fatal(err)
			}
			selectStmt := parser.ConvertTiDBStmtToCustom(stmt).(*parser.SelectStmt)
			if got := workFilterImpossible(explain.ConvertToDNF(selectStmt.Where)); got != tc.impossible {
				t.Errorf("impossible = %v, want %v", got, tc.impossible)
			}
		})
	}
}

func TestIndexRecommendationReviewAccessEvidence(t *testing.T) {
	prefix := os.Getenv("INDEX_CASE")
	var matched bool
	for _, s := range indexmatrix.SelectReviewAccessCases(prefix) {
		matched = true
		t.Run(s.ID, func(t *testing.T) {
			indexmatrix.LogReview(t, s, "./pkg/mysql/cost", "TestIndexRecommendationReviewAccessEvidence")
			infos := indexmatrix.Provider{Tables: map[string]*db.TableInfo{}}
			for _, info := range indexmatrix.Infos(s) {
				infos.Tables[info.Meta.Name] = info
			}
			parsed, err := parser.ParseOneStmt(s.SQL)
			if err != nil {
				t.Fatal(err)
			}
			stmt := parser.ConvertTiDBStmtToCustom(parsed)
			vt, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).
				WithColumnProvider(infos).BuildVirtualTable(stmt)
			if err != nil {
				t.Fatal(err)
			}
			switch s.Review.Group {
			case "J09":
				checkReviewCovering(t, s, vt, infos.Tables["order_items"])
			case "P03":
				checkReviewDive(t, s, vt, infos.Tables["orders"])
			case "P10":
				checkReviewTupleFallback(t, stmt, vt, infos.Tables["orders"])
			case "P13":
				checkReviewCollation(t, s, stmt, infos.Tables["customers"])
			default:
				t.Fatalf("access-evidence case %s has no assertions for group %s", s.ID, s.Review.Group)
			}
		})
	}
	if prefix != "" && !matched {
		t.Fatalf("INDEX_CASE=%q matched no review access scenarios", prefix)
	}
}

func checkReviewCovering(t *testing.T, s indexmatrix.Scenario, vt *explain.VirtualTable, info *db.TableInfo) {
	t.Helper()
	i := slices.IndexFunc(vt.AllPhysicalTables(), func(table *explain.VirtualTable) bool { return table.Alias.L == "i" })
	if i < 0 {
		t.Fatal("missing bound item occurrence i")
	}
	table := vt.AllPhysicalTables()[i]
	for _, cols := range [][]string{{"order_id", "sku_id"}, {"order_id", "sku_id", "quantity"}, {"sku_id", "quantity"}} {
		idx, err := info.BuildVirtualIndex("order_items", cols, false)
		if err != nil {
			t.Fatal(err)
		}
		want := cols[0] == "order_id" && (!s.Review.Alternate || slices.Contains(cols, "quantity"))
		if got := isCoveringIndex(table, idx, info); got != want {
			t.Errorf("key %v covering=%v want %v; must include join and residual filter dependencies plus implicit PK", cols, got, want)
		}
	}
}

func checkReviewDive(t *testing.T, s indexmatrix.Scenario, vt *explain.VirtualTable, info *db.TableInfo) {
	t.Helper()
	where := vt.GetWhereDNF()
	if where == nil || len(where.Conjuncts) != 1 {
		t.Fatalf("expected one conjunction for P03: %+v", where)
	}
	c := where.Conjuncts[0]
	idx, err := info.BuildVirtualIndex("orders", []string{"tenant_id", "customer_id", "created_at"}, false)
	if err != nil {
		t.Fatal(err)
	}
	in := c.GetInCondsByCol("orders", "customer_id")
	if len(in) != 1 {
		t.Fatalf("missing customer_id IN evidence: %+v", c)
	}
	values, ok := in[0].Value.([]any)
	limit := db.IndexDiveLimit(info)
	dive := db.NewIndexDiveEstimator(info)
	if !ok || limit != 4 || len(values) != 3+intReview(s.Review.Alternate) {
		t.Fatalf("unexpected list/limit: list=%v limit=%d", values, limit)
	}
	d := dive.EstimateInListRows("customer_id", values)
	t.Logf("dive=%+v threshold=%d keys=%v", d, limit, idx.ColumnsL)
	if d.UsedIndexDive == s.Review.Alternate {
		t.Errorf("wrong evidence source at strict dive threshold: %d ranges, dive=%v", len(values), d.UsedIndexDive)
	}
	match := matchCompositeIndexForConjunct(c, idx, info)
	if match == nil {
		t.Fatal("tenant equality must match the first key")
	}
	if s.Review.Alternate {
		if match.MatchedPrefixLen != 1 || match.RangeColumn != "customer_id" || match.TotalUsableColumns != 2 {
			t.Errorf("at threshold should stop equality expansion at customer_id: %+v", match)
		}
	} else if match.MatchedPrefixLen != 2 || match.InConditionRanges != 3 || match.RangeColumn != "created_at" || match.TotalUsableColumns != 3 {
		t.Errorf("below threshold the three IN probes should retain the temporal range suffix: %+v", match)
	}
}

func checkReviewTupleFallback(t *testing.T, stmt parser.StmtNode, table *explain.VirtualTable, info *db.TableInfo) {
	t.Helper()
	and := stmt.(*parser.SelectStmt).Where.(*parser.BinaryOperationExpr)
	tuple := and.R.(*parser.BinaryOperationExpr)
	if got := estimateComparisonSelectivity(tuple, tuple.Op, info); math.Abs(got-COND_FILTER_INEQUALITY) > 1e-12 {
		t.Errorf("tuple comparison must use existing scalar fallback, selectivity=%g", got)
	}
	dnf := table.GetWhereDNF()
	for _, c := range dnf.Conjuncts {
		for _, column := range []string{"created_at", "id"} {
			if c.GetRangeCondsByCol("orders", column) != nil {
				t.Errorf("tuple incorrectly converted to scalar range on %s", column)
			}
		}
	}
}

func intReview(b bool) int {
	if b {
		return 1
	}
	return 0
}

func checkReviewCollation(t *testing.T, s indexmatrix.Scenario, stmt parser.StmtNode, info *db.TableInfo) {
	t.Helper()
	expr := stmt.(*parser.SelectStmt).Where.(*parser.BinaryOperationExpr)
	coll, ok := expr.L.(*parser.SetCollationExpr)
	want := "utf8mb4_general_ci"
	if s.Review.Alternate {
		want = "utf8mb4_bin"
	}
	if !ok || coll.Collate != want {
		t.Errorf("explicit COLLATE %s lost from SQL: %+v", want, expr.L)
	}
	h := info.GetColumnHistogram("email")
	if h == nil || h.CollationName != "utf8mb4_general_ci" {
		t.Fatalf("histogram must retain its own column collation: %+v", h)
	}
	if c := NewHistogramComparator(h); c.Compare("UserA@example.test", "usera@example.test") != 0 {
		t.Error("column histogram comparator ignored the ASCII case-insensitive collation")
	}
	if got := estimateComparisonSelectivity(expr, expr.Op, info); math.Abs(got-COND_FILTER_EQUALITY) > 1e-12 {
		t.Errorf("unmapped explicit collation leaked into column-statistics point lookup: %g", got)
	}
}
