package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

type anyCaseColumnProvider struct{}

func (anyCaseColumnProvider) GetTableColumns(_, _ string) []string {
	return []string{"id", "name", "x"}
}

func (anyCaseColumnProvider) GetPrimaryKeyColumns(_, _ string) []string {
	return []string{"id"}
}

func buildMode0Context(t *testing.T, sql, defaultDatabase string) *AnalyzeContext {
	t.Helper()
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse %q: %v", sql, err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	canonicalizer := relation.MustCanonicalizer(0)
	vt, err := explain.NewVirtualTableBuilder().
		WithColumnProvider(anyCaseColumnProvider{}).
		WithDefaultDatabase(defaultDatabase).
		WithCanonicalizer(canonicalizer).
		BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("BuildVirtualTable(%q): %v", sql, err)
	}
	return &AnalyzeContext{
		SQL:                sql,
		Stmt:               stmt,
		Schema:             defaultDatabase,
		VTable:             vt,
		AllPhyTables:       vt.AllPhysicalTables(),
		CTE:                BuildCTESemantics(vt, nil),
		OptimizationConfig: DefaultOptimizationConfig(),
	}
}

func TestCaseSensitiveIssueDedupDoesNotCollapseFooAndFoo(t *testing.T) {
	ctx := buildMode0Context(t, "SELECT Foo.id, foo.id FROM Foo JOIN foo ON Foo.id = foo.id", "Shop")
	fooKey, fooOK := ctx.relationKeyForName("Shop", "Foo")
	barKey, barOK := ctx.relationKeyForName("Shop", "foo")
	if !fooOK || !barOK {
		t.Fatalf("mode 0 must resolve Foo and foo separately: Foo=%v foo=%v", fooOK, barOK)
	}
	if fooKey == barKey || fooKey.Table != "Foo" || barKey.Table != "foo" {
		t.Fatalf("mode 0 keys collapsed: Foo=%+v foo=%+v", fooKey, barKey)
	}

	issues := []*Issue{
		{Type: IssueSelectStar, Source: SourceAST, Table: "Foo", Database: "Shop"},
		{Type: IssueSelectStar, Source: SourceAST, Table: "foo", Database: "Shop"},
	}
	populateIssueRelations(ctx, issues)
	if issues[0].relationKey != fooKey || issues[1].relationKey != barKey {
		t.Fatalf("issue relation keys = %+v / %+v", issues[0].relationKey, issues[1].relationKey)
	}
	if issues[0].MergeKey() == issues[1].MergeKey() {
		t.Fatalf("MergeKey collapsed Foo and foo: %q", issues[0].MergeKey())
	}
	merged := deduplicateIssues(issues)
	if len(merged) != 2 {
		t.Fatalf("deduplicateIssues() = %d, want Foo and foo kept distinct", len(merged))
	}
}

func TestCaseSensitiveDMLTargetDoesNotCollapseWithCTELineage(t *testing.T) {
	sql := "WITH foo AS (SELECT id FROM Bar) UPDATE Foo SET name = 'x' WHERE id IN (SELECT id FROM foo)"
	ctx := buildMode0Context(t, sql, "Shop")

	var cteRefs, physicalFoo, physicalBar []*explain.VirtualTable
	ctx.VTable.Walk(func(node *explain.VirtualTable) bool {
		if node == nil {
			return true
		}
		if node.IsCTERef() && node.GetRealNameO() == "foo" {
			cteRefs = append(cteRefs, node)
		}
		if node.IsPhysical() && node.GetRealNameO() == "Foo" {
			physicalFoo = append(physicalFoo, node)
		}
		if node.IsPhysical() && node.GetRealNameO() == "Bar" {
			physicalBar = append(physicalBar, node)
		}
		return true
	})
	if len(cteRefs) == 0 {
		t.Fatal("expected CTE ref foo")
	}
	if len(physicalFoo) != 1 {
		t.Fatalf("DML target Foo physical count=%d, want 1", len(physicalFoo))
	}
	if len(physicalBar) != 1 {
		t.Fatalf("CTE lineage Bar physical count=%d, want 1", len(physicalBar))
	}
	if physicalFoo[0].RelationKey() == physicalBar[0].RelationKey() {
		t.Fatal("DML target Foo must not share identity with CTE lineage Bar")
	}
	if cteRefs[0].IsPhysical() || cteRefs[0].RelationKey().Table != "" {
		t.Fatalf("CTE ref foo must not collapse into a physical table: key=%+v", cteRefs[0].RelationKey())
	}
	if cteRefs[0].RelationKey() == physicalFoo[0].RelationKey() {
		t.Fatal("CTE name foo must not collapse onto DML target Foo under lower_case_table_names=0")
	}

	targetKey, ok := ctx.relationKeyForName("", "Foo")
	if !ok || targetKey.Table != "Foo" {
		t.Fatalf("DML target key = %+v ok=%v, want Foo", targetKey, ok)
	}
	if _, ok := ctx.relationKeyForName("", "foo"); ok {
		t.Fatal("CTE name foo must not resolve as a physical relation")
	}

	sem := ctx.CTE
	if sem == nil || len(sem.Entries) != 1 {
		t.Fatalf("CTE entries=%#v", sem)
	}
	binding, ok := sem.Entries[0].OutputBind["id"]
	if !ok {
		t.Fatalf("missing CTE output binding: %+v", sem.Entries[0].OutputBind)
	}
	if binding.Relation.Table == "Foo" || binding.TableL == "Foo" {
		t.Fatalf("CTE lineage collapsed onto DML target Foo: %+v", binding)
	}
	if binding.Relation.Table != "" && binding.Relation.Table != "Bar" && binding.Relation.Table != "bar" {
		t.Fatalf("CTE lineage should track Bar, got %+v", binding)
	}
}

func TestAnalyzeStaticMode0KeepsFooAndFooTablesAnalyzed(t *testing.T) {
	opt := NewOptimizer()
	result, err := opt.AnalyzeStatic(
		"SELECT Foo.id, foo.id FROM Foo JOIN foo ON Foo.id = foo.id",
		"en",
		WithAnalyzeDefaultDatabase("Shop"),
		WithAnalyzeCanonicalizer(relation.MustCanonicalizer(0)),
	)
	if err != nil {
		t.Fatalf("AnalyzeStatic: %v", err)
	}
	got := map[RelationRef]bool{}
	for _, ref := range result.TablesAnalyzed {
		got[ref] = true
	}
	if !got[RelationRef{Database: "Shop", Table: "Foo"}] || !got[RelationRef{Database: "Shop", Table: "foo"}] {
		t.Fatalf("TablesAnalyzed collapsed case-sensitive names: %#v", result.TablesAnalyzed)
	}
}
