package optimizer

import (
	"reflect"
	"strings"
	"testing"

	pgquery "github.com/pganalyze/pg_query_go/v6"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestGenerateBTreeIndexCandidateColumnOrderIncludeDirectionAndNulls(t *testing.T) {
	input := RecommendationInput{
		Table: TableModel{
			Schema: "sales", Name: "orders",
			Columns: []ColumnModel{
				{Name: "tenant_id", Type: "int8", NDistinct: 100},
				{Name: "status", Type: "text", NDistinct: 8},
				{Name: "created_at", Type: "timestamptz", NDistinct: 500000},
				{Name: "id", Type: "int8", NDistinct: 1000000},
				{Name: "total", Type: "numeric", NDistinct: 200000},
			},
		},
		EqualityColumns:   []string{"tenant_id", "status", "tenant_id"},
		RangeColumns:      []string{"created_at"},
		OrderColumns:      []IndexColumn{{Name: "created_at", Direction: DirectionDesc, Nulls: NullsFirst}},
		ProjectionColumns: []string{"id", "tenant_id", "status", "created_at", "total"},
	}
	candidates := GenerateIndexCandidates(input)
	if len(candidates) != 1 {
		t.Fatalf("candidates=%#v", candidates)
	}
	design := candidates[0].Design
	wantKeys := []IndexColumn{
		{Name: "tenant_id", Direction: DirectionAsc, Nulls: NullsLast},
		{Name: "status", Direction: DirectionAsc, Nulls: NullsLast},
		{Name: "created_at", Direction: DirectionDesc, Nulls: NullsFirst},
	}
	if !reflect.DeepEqual(design.Keys, wantKeys) {
		t.Fatalf("keys\nwant: %#v\ngot:  %#v", wantKeys, design.Keys)
	}
	if !reflect.DeepEqual(design.Include, []string{"id", "total"}) {
		t.Fatalf("include=%#v", design.Include)
	}
	if design.AccessMethod != AccessMethodBTree || !candidates[0].Safe || candidates[0].Suggestion.Action == nil {
		t.Fatalf("candidate=%#v", candidates[0])
	}
	wantSQL := `CREATE INDEX "idx_orders_tenant_id_status_created_at" ON "sales"."orders" USING btree ("tenant_id" ASC NULLS LAST, "status" ASC NULLS LAST, "created_at" DESC NULLS FIRST) INCLUDE ("id", "total")`
	if candidates[0].Suggestion.Action.SQL != wantSQL {
		t.Fatalf("SQL\nwant: %s\ngot:  %s", wantSQL, candidates[0].Suggestion.Action.SQL)
	}
	tree, err := pgquery.Parse(candidates[0].Suggestion.Action.SQL)
	if err != nil || len(tree.GetStmts()) != 1 || tree.GetStmts()[0].GetStmt().GetIndexStmt() == nil {
		t.Fatalf("rendered action is not executable PostgreSQL CREATE INDEX: tree=%#v error=%v", tree, err)
	}
}

func TestExistingIndexCoverageRedundancyAndPartialExpressionDegradation(t *testing.T) {
	base := RecommendationInput{
		Table: TableModel{
			Schema: "public", Name: "events",
			Columns: []ColumnModel{{Name: "tenant_id"}, {Name: "created_at"}, {Name: "payload"}},
		},
		EqualityColumns:   []string{"tenant_id"},
		RangeColumns:      []string{"created_at"},
		ProjectionColumns: []string{"payload"},
	}

	covered := base
	covered.Table.ExistingIndexes = []IndexModel{{
		Name: "events_existing", AccessMethod: AccessMethodBTree, Valid: true,
		Keys:    []IndexColumn{{Name: "tenant_id", Direction: DirectionAsc, Nulls: NullsLast}, {Name: "created_at", Direction: DirectionAsc, Nulls: NullsLast}},
		Include: []string{"payload"},
	}}
	if got := GenerateIndexCandidates(covered); len(got) != 0 {
		t.Fatalf("redundant candidate emitted: %#v", got)
	}

	partialExisting := base
	partialExisting.Table.ExistingIndexes = []IndexModel{{
		Name: "events_partial", AccessMethod: AccessMethodBTree, Valid: true,
		Keys:    []IndexColumn{{Name: "tenant_id", Direction: DirectionAsc, Nulls: NullsLast}, {Name: "created_at", Direction: DirectionAsc, Nulls: NullsLast}},
		Include: []string{"payload"}, Predicate: "tenant_id = 7",
	}}
	if got := GenerateIndexCandidates(partialExisting); len(got) != 1 || !got[0].Safe {
		t.Fatalf("partial existing index incorrectly suppressed general candidate: %#v", got)
	}

	unsafePartial := base
	unsafePartial.PartialPredicate = "tenant_id = 7"
	unsafePartial.PredicateProvenStable = false
	got := GenerateIndexCandidates(unsafePartial)
	if len(got) != 1 || got[0].Safe || got[0].Suggestion.Action != nil || got[0].Diagnostic.Code != analysis.DiagnosticUnsafeRecommendation {
		t.Fatalf("unsafe partial candidate was executable: %#v", got)
	}

	unsafeExpression := base
	unsafeExpression.Expression = "lower(payload)"
	unsafeExpression.ExpressionImmutable = false
	got = GenerateIndexCandidates(unsafeExpression)
	if len(got) != 1 || got[0].Safe || got[0].Suggestion.Action != nil || !strings.Contains(got[0].Reason, "immutable") {
		t.Fatalf("unsafe expression candidate was executable: %#v", got)
	}
}

func TestRendererQuotesIdentifiersAndRejectsUnsafeDesign(t *testing.T) {
	design := CandidateDesign{
		Name: `odd"index`, Schema: "Sales.Data", Table: "Order", AccessMethod: AccessMethodBTree,
		Keys:    []IndexColumn{{Name: `select`, Direction: DirectionDesc, Nulls: NullsLast}},
		Include: []string{`a"b`},
	}
	got, err := RenderCreateIndex(design)
	if err != nil {
		t.Fatal(err)
	}
	want := `CREATE INDEX "odd""index" ON "Sales.Data"."Order" USING btree ("select" DESC NULLS LAST) INCLUDE ("a""b")`
	if got != want {
		t.Fatalf("renderer\nwant: %s\ngot:  %s", want, got)
	}

	for _, invalid := range []CandidateDesign{
		{Schema: "public", Table: "events", AccessMethod: AccessMethodBTree},
		{Name: "idx", Schema: "public", Table: "events", AccessMethod: "custom", Keys: []IndexColumn{{Name: "id"}}},
		{Name: "idx", Schema: "public", Table: "events", AccessMethod: AccessMethodBTree, Keys: []IndexColumn{{Name: ""}}},
	} {
		if sql, renderErr := RenderCreateIndex(invalid); renderErr == nil || sql != "" {
			t.Fatalf("unsafe design rendered: %#v SQL=%q error=%v", invalid, sql, renderErr)
		}
	}
}

func TestCandidateResultsAreStableAcrossInputOrder(t *testing.T) {
	left := RecommendationInput{
		Table:           TableModel{Schema: "public", Name: "items", Columns: []ColumnModel{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}}},
		EqualityColumns: []string{"b", "a"}, RangeColumns: []string{"c"}, ProjectionColumns: []string{"d"},
	}
	right := left
	right.Table.Columns = []ColumnModel{{Name: "d"}, {Name: "c"}, {Name: "b"}, {Name: "a"}}
	if !reflect.DeepEqual(GenerateIndexCandidates(left), GenerateIndexCandidates(right)) {
		t.Fatal("candidate output depends on metadata row order")
	}
}

func TestExistingBTreePrefixAndNonBTreeDegradation(t *testing.T) {
	base := RecommendationInput{
		Table: TableModel{
			Schema: "public", Name: "events",
			Columns: []ColumnModel{{Name: "tenant_id"}, {Name: "created_at"}, {Name: "payload"}},
		},
		EqualityColumns: []string{"tenant_id"}, RangeColumns: []string{"created_at"}, ProjectionColumns: []string{"payload"},
	}
	longerExisting := base
	longerExisting.Table.ExistingIndexes = []IndexModel{{
		Name: "events_longer", AccessMethod: AccessMethodBTree, Valid: true,
		Keys: []IndexColumn{
			{Name: "tenant_id", Direction: DirectionAsc, Nulls: NullsLast},
			{Name: "created_at", Direction: DirectionAsc, Nulls: NullsLast},
			{Name: "payload", Direction: DirectionAsc, Nulls: NullsLast},
		},
	}}
	if got := GenerateIndexCandidates(longerExisting); len(got) != 0 {
		t.Fatalf("existing index with candidate key prefix and coverage was treated as missing: %#v", got)
	}

	shortExisting := base
	shortExisting.Table.ExistingIndexes = []IndexModel{{
		Name: "events_short", AccessMethod: AccessMethodBTree, Valid: true,
		Keys: []IndexColumn{{Name: "tenant_id", Direction: DirectionAsc, Nulls: NullsLast}},
	}}
	if got := GenerateIndexCandidates(shortExisting); len(got) != 1 || !got[0].Safe {
		t.Fatalf("short existing prefix incorrectly suppressed full design: %#v", got)
	}

	nonBTree := base
	nonBTree.PreferredAccessMethod = AccessMethodGIN
	got := GenerateIndexCandidates(nonBTree)
	if len(got) != 1 || got[0].Safe || got[0].Suggestion == nil || got[0].Suggestion.Action != nil || !strings.Contains(got[0].Reason, "non-B-tree") {
		t.Fatalf("non-B-tree candidate was not safely degraded: %#v", got)
	}
}
