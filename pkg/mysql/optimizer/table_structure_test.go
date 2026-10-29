package optimizer

import (
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
)

func TestBuildTableStructuresReturnsDefinitionAndUnavailableDiagnostic(t *testing.T) {
	ctx := &AnalyzeContext{TableInfos: map[relation.Key]*db.TableInfo{
		{Database: "app", Table: "orders"}: {
			Meta:           &db.TableMeta{Schema: "app", Name: "orders"},
			CreateTableSQL: "CREATE TABLE `orders` (`id` bigint NOT NULL)",
		},
		{Database: "app", Table: "users"}: {
			Meta:             &db.TableMeta{Schema: "app", Name: "users"},
			CreateTableError: "permission denied",
		},
	}}

	got := buildTableStructures(ctx)
	if len(got) != 2 {
		t.Fatalf("table structures = %#v, want 2 entries", got)
	}
	if got[0].Table != "orders" || got[0].Status != "AVAILABLE" || got[0].CreateTableSQL == "" {
		t.Fatalf("available structure = %#v", got[0])
	}
	if got[1].Table != "users" || got[1].Status != "UNAVAILABLE" || got[1].Diagnostic == nil ||
		got[1].Diagnostic.Code != "TABLE_DEFINITION_UNAVAILABLE" {
		t.Fatalf("unavailable structure = %#v", got[1])
	}
}
