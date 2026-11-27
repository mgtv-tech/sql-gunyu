package mysqlfixture

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/testkit"
)

func TestMetadataContextPreservesLegacyUnsetFields(t *testing.T) {
	ctx := contextFor(t, loadOne(t, "dynamic", "dynamic.legacy.groupby_orderby.orderby_column_length.minimal"))
	note := ctx.TableInfos[relation.Key{Database: "test", Table: "users"}].Meta.GetColumn("note")
	if note == nil || note.DataType != "varchar" || note.ColumnType != "varchar(512)" || note.CharacterMaximumLength != 0 || note.DataTypeClass != 0 || note.AutoIncrement {
		t.Fatalf("legacy column metadata changed: %#v", note)
	}
}

func TestMetadataVariantAddsOrdersPrimary(t *testing.T) {
	base := ordersIndexes(t, loadOne(t, "dynamic", "dynamic.legacy.join_static.on_not_index.minimal"))
	negative := ordersIndexes(t, loadOne(t, "dynamic", "dynamic.legacy.join_static.on_not_index.negative"))
	if len(base) != 0 || len(negative) != 1 || negative[0].Name != "PRIMARY" {
		t.Fatalf("base=%d negative=%v", len(base), names(negative))
	}
	if negative[0].Columns[0].IsUnique || negative[0].Columns[0].IsPrimary {
		t.Fatal("legacy index flags were populated")
	}
}

func TestMetadataTypeMismatchStaysExplicit(t *testing.T) {
	ctx := contextFor(t, loadOne(t, "dynamic", "dynamic.legacy.join_static.on_col_type.minimal"))
	meta := ctx.TableInfos[relation.Key{Database: "test", Table: "orders"}].Meta
	column := meta.GetColumn("user_id")
	if column == nil || column.DataType != "varchar" || meta.Indexes.Len() != 0 {
		t.Fatalf("type mismatch catalog = %#v indexes=%d", column, meta.Indexes.Len())
	}
}

func loadOne(t *testing.T, suite, id string) testkit.Scenario {
	t.Helper()
	cases, err := testkit.Load(testkit.Root(), suite, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 1 || cases[0].ID != id {
		ids := make([]string, len(cases))
		for i, item := range cases {
			ids[i] = item.ID
		}
		t.Fatalf("selected %v", ids)
	}
	return cases[0]
}

func contextFor(t *testing.T, s testkit.Scenario) *optimizer.AnalyzeContext {
	t.Helper()
	data, err := testkit.Resolve(testkit.Root(), s.Input)
	if err != nil {
		t.Fatal(err)
	}
	ctx, err := MetadataContext(s.Input.SQL, "en", s.Input.Database, data)
	if err != nil {
		t.Fatal(err)
	}
	return ctx
}

func ordersIndexes(t *testing.T, s testkit.Scenario) []*db.TableIndexMeta {
	t.Helper()
	return contextFor(t, s).TableInfos[relation.Key{Database: "test", Table: "orders"}].Meta.Indexes.Values()
}

func names(indexes []*db.TableIndexMeta) []string {
	out := make([]string, len(indexes))
	for i, index := range indexes {
		out[i] = index.Name
	}
	return out
}
