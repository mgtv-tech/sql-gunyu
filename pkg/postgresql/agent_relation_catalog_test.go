package postgresql

import (
	"reflect"
	"strings"
	"testing"

	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestRelationCatalogRepeatedSourcesKeepDistinctBindings(t *testing.T) {
	for _, test := range []struct {
		name, sql string
		aliases   []string
		blocks    []int
	}{
		{
			name: "self join", sql: `SELECT recent.id FROM public.orders recent JOIN public.orders previous ON previous.account_id=recent.account_id`,
			aliases: []string{"recent", "previous"}, blocks: []int{0, 0},
		},
		{
			name: "union branches", sql: `SELECT id FROM public.orders paid WHERE state='paid' UNION ALL SELECT id FROM public.orders done WHERE state='done'`,
			aliases: []string{"paid", "done"}, blocks: []int{1, 2},
		},
		{
			name: "correlated same table", sql: `SELECT outer_o.id FROM public.orders outer_o WHERE EXISTS (SELECT 1 FROM public.orders inner_o WHERE inner_o.account_id=outer_o.account_id)`,
			aliases: []string{"outer_o", "inner_o"}, blocks: []int{0, 1},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			statement, err := parser.Parse(test.sql)
			if err != nil {
				t.Fatal(err)
			}
			originalRefs := append([]parser.RelationRef(nil), statement.Relations...)
			requests := relationRequests(statement)
			if len(requests) != 2 {
				t.Fatalf("resolver must retain two source occurrences: %+v", requests)
			}
			resolved := []pgdb.ResolvedRelation{
				{Position: requests[0].Position, OID: 10, NamespaceOID: 2200, Schema: "public", Name: "orders"},
				{Position: requests[1].Position, OID: 10, NamespaceOID: 2200, Schema: "public", Name: "orders"},
			}
			originalResolved := append([]pgdb.ResolvedRelation(nil), resolved...)
			catalog, oids := buildRelationCatalog(resolved)
			bound, err := parser.Bind(statement, catalog, []string{"public"})
			if err != nil {
				t.Fatalf("same physical table at separate SQL occurrences must bind: %v", err)
			}
			if len(catalog) != 1 || !reflect.DeepEqual(oids, []uint32{10}) {
				t.Fatalf("expected one catalog identity and metadata OID: catalog=%+v oids=%v", catalog, oids)
			}
			if len(bound.Relations) != 2 {
				t.Fatalf("binding erased a SQL occurrence: %+v", bound.Relations)
			}
			for i, binding := range bound.Relations {
				if binding.OID != 10 || binding.NamespaceOID != 2200 || binding.IsCTE || binding.Reference.Alias.Value != test.aliases[i] || binding.Reference.QueryBlockID != test.blocks[i] {
					t.Fatalf("binding %d lost alias/block identity: %+v", i, binding)
				}
			}
			if !reflect.DeepEqual(resolved, originalResolved) || !reflect.DeepEqual(statement.Relations, originalRefs) {
				t.Fatal("catalog construction mutated resolver results or SQL source occurrences")
			}
		})
	}
}

func TestRelationCatalogPreservesConflictingIdentities(t *testing.T) {
	statement, err := parser.Parse(`SELECT id FROM public.orders`)
	if err != nil {
		t.Fatal(err)
	}
	for _, conflict := range []pgdb.ResolvedRelation{
		{OID: 11, NamespaceOID: 2200, Schema: "public", Name: "orders"},
		{OID: 10, NamespaceOID: 2300, Schema: "public", Name: "orders"},
	} {
		resolved := []pgdb.ResolvedRelation{
			{OID: 10, NamespaceOID: 2200, Schema: "public", Name: "orders"},
			conflict,
			{Position: 2, OID: 10, NamespaceOID: 2200, Schema: "public", Name: "orders"},
		}
		catalog, oids := buildRelationCatalog(resolved)
		if len(catalog) != 2 {
			t.Errorf("must retain both conflicting identities while removing exact duplicate: %+v", catalog)
		}
		wantOIDs := []uint32{10}
		if conflict.OID != 10 {
			wantOIDs = append(wantOIDs, conflict.OID)
		}
		if !reflect.DeepEqual(oids, wantOIDs) {
			t.Errorf("metadata collection must request each OID once: got=%v want=%v", oids, wantOIDs)
		}
		_, err := parser.Bind(statement, catalog, []string{"public"})
		if err == nil || !strings.Contains(err.Error(), "ambiguous catalog identity") {
			t.Fatalf("catalog conflict was silently hidden: conflict=%+v error=%v", conflict, err)
		}
	}
}

func BenchmarkRelationCatalogRepeatedSources(b *testing.B) {
	resolved := make([]pgdb.ResolvedRelation, 1000)
	for i := range resolved {
		resolved[i] = pgdb.ResolvedRelation{Position: i, OID: uint32(10 + i%10), NamespaceOID: 2200, Schema: "public", Name: "orders"}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		catalog, oids := buildRelationCatalog(resolved)
		if len(catalog) != 10 || len(oids) != 10 {
			b.Fatal("unexpected catalog cardinality")
		}
	}
}

func TestRelationCatalogPreservesSchemasAndFirstOccurrenceOrder(t *testing.T) {
	resolved := []pgdb.ResolvedRelation{
		{Position: 30, OID: 20, NamespaceOID: 2300, Schema: "archive", Name: "orders"},
		{Position: 5, OID: 10, NamespaceOID: 2200, Schema: "public", Name: "orders"},
		{Position: 50, OID: 20, NamespaceOID: 2300, Schema: "archive", Name: "orders"},
		{Position: 60, OID: 10, NamespaceOID: 2200, Schema: "public", Name: "orders"},
	}
	original := append([]pgdb.ResolvedRelation(nil), resolved...)
	wantCatalog := []parser.RelationMetadata{
		{OID: 20, NamespaceOID: 2300, Schema: "archive", Name: "orders"},
		{OID: 10, NamespaceOID: 2200, Schema: "public", Name: "orders"},
	}
	for i := 0; i < 3; i++ {
		catalog, oids := buildRelationCatalog(resolved)
		if !reflect.DeepEqual(catalog, wantCatalog) || !reflect.DeepEqual(oids, []uint32{20, 10}) {
			t.Fatalf("catalog must preserve deterministic first occurrence order: catalog=%+v oids=%v", catalog, oids)
		}
		statement, err := parser.Parse(`SELECT a.id,b.id FROM orders a JOIN public.orders b ON a.id=b.id`)
		if err != nil {
			t.Fatal(err)
		}
		bound, err := parser.Bind(statement, catalog, []string{"archive", "public"})
		if err != nil || len(bound.Relations) != 2 || bound.Relations[0].OID != 20 || bound.Relations[1].OID != 10 {
			t.Fatalf("same-name schemas lost search_path/explicit-schema identities: bound=%+v error=%v", bound, err)
		}
		catalog[0].Name = "mutated"
		oids[0] = 0
		if !reflect.DeepEqual(resolved, original) {
			t.Fatal("catalog result aliases resolver input")
		}
	}
	emptyCatalog, emptyOIDs := buildRelationCatalog(nil)
	if len(emptyCatalog) != 0 || len(emptyOIDs) != 0 {
		t.Fatalf("empty input produced identities: %+v %v", emptyCatalog, emptyOIDs)
	}
}
