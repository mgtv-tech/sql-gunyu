package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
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

// capturePublicTable preserves prefix-only key markers so public fallback does not suppress full-width DDL.
func TestCapturePublicTablePreservesPrefixMarkerForFallbackDDLGuard(t *testing.T) {
	info := db.NewTableInfo(&db.TableMeta{
		Schema: "app",
		Name:   "orders",
		Engine: "InnoDB",
		Columns: []*db.TableColumnMeta{
			{Name: "status", NameL: "status", DataType: "varchar", ColumnType: "varchar(32)"},
			{Name: "region", NameL: "region", DataType: "varchar", ColumnType: "varchar(64)"},
		},
	})
	prefixCol := &db.IndexColMeta{
		IndexName:   "idx_status_region_prefix",
		ColumnName:  "region",
		ColumnNameL: "region",
		SeqInIndex:  2,
	}
	// Construct a snapshot with a real prefix-only key via db.TableInfo snapshot path.
	fullCol := &db.IndexColMeta{
		IndexName:   "idx_status_region_prefix",
		ColumnName:  "status",
		ColumnNameL: "status",
		SeqInIndex:  1,
	}
	rawMeta := &db.TableIndexMeta{
		Table:   "orders",
		Name:    "idx_status_region_prefix",
		Columns: []*db.IndexColMeta{fullCol, prefixCol},
	}
	fullWidthTrue := true
	fullWidthFalse := false
	info.Indexes = []*db.TableIndexInfo{(&db.TableIndexInfo{Meta: rawMeta}).WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
		"status": {FullWidth: &fullWidthTrue, Collation: "A", IndexType: "BTREE"},
		"region": {FullWidth: &fullWidthFalse, Collation: "A", IndexType: "BTREE"},
	})}

	snapshot := capturePublicTable("app", "orders", info)
	if len(snapshot.Structure.Indexes) != 1 || len(snapshot.Structure.Indexes[0].Keys) != 2 {
		t.Fatalf("unexpected captured indexes: %+v", snapshot.Structure.Indexes)
	}
	if snapshot.Structure.Indexes[0].Keys[0].PrefixUnit != "" {
		t.Fatalf("full-width key must not set PrefixUnit: %+v", snapshot.Structure.Indexes[0].Keys[0])
	}
	if snapshot.Structure.Indexes[0].Keys[1].PrefixUnit == "" {
		t.Fatalf("prefix-only key must preserve PrefixUnit in public snapshot: %+v", snapshot.Structure.Indexes[0].Keys[1])
	}
	if existingPublicIndexCovers(snapshot.Structure.Indexes, []string{"status", "region"}) {
		t.Fatalf("prefix-only captured index must not cover full-width (status, region) candidate in public fallback")
	}

	// Counterexample: full-width ascending index in public snapshot DOES cover.
	infoFull := db.NewTableInfo(info.Meta)
	infoFull.Indexes = []*db.TableIndexInfo{(&db.TableIndexInfo{Meta: &db.TableIndexMeta{
		Table: "orders",
		Name:  "idx_status_region_full",
		Columns: []*db.IndexColMeta{
			{IndexName: "idx_status_region_full", ColumnName: "status", ColumnNameL: "status", SeqInIndex: 1},
			{IndexName: "idx_status_region_full", ColumnName: "region", ColumnNameL: "region", SeqInIndex: 2},
		},
	}}).WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
		"status": {FullWidth: &fullWidthTrue, Collation: "A", IndexType: "BTREE"},
		"region": {FullWidth: &fullWidthTrue, Collation: "A", IndexType: "BTREE"},
	})}
	fullSnapshot := capturePublicTable("app", "orders", infoFull)
	if !existingPublicIndexCovers(fullSnapshot.Structure.Indexes, []string{"status", "region"}) {
		t.Fatalf("full-width ascending captured index must cover (status, region) candidate")
	}
}
