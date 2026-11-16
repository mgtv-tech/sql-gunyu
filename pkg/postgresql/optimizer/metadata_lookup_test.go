package optimizer

import "testing"

func TestCatalogColumnExactNameLookup(t *testing.T) {
	for _, tc := range []struct {
		spelling string
		found    bool
	}{
		{`id`, true}, {`"id"`, true}, {`"ID"`, false},
		{`name`, true}, {`"Name"`, false}, {`nonexistent`, false},
	} {
		t.Run(tc.spelling, func(t *testing.T) {
			ctx := migrationDynamicContext(t, `SELECT `+tc.spelling+` FROM public.users`)
			if len(ctx.Statement.ProjectionColumns) != 1 {
				t.Fatal("missing projection reference")
			}
			ref := ctx.Statement.ProjectionColumns[0]
			column, ok := resolveCatalogColumn(ctx, ref)
			if ok != tc.found {
				t.Fatalf("lookup %s = %v", tc.spelling, ok)
			}
			if ok && (column.column.Name != ref.Column.Value || column.relation.Name != "users" || column.relation.Schema != "public") {
				t.Fatalf("wrong catalog occurrence: %+v", column)
			}
		})
	}
}

func TestCatalogNativeTypeFamilies(t *testing.T) {
	for _, tc := range []struct {
		oid    uint32
		family string
	}{
		{20, "numeric"}, {21, "numeric"}, {23, "numeric"}, {700, "numeric"}, {701, "numeric"}, {1700, "numeric"},
		{25, "text-like"}, {1042, "text-like"}, {1043, "text-like"}, {1114, "date/time"}, {17, "bytea"}, {3802, "jsonb"}, {70001, ""}, {0, ""},
	} {
		if got := catalogTypeFamily(tc.oid); got != tc.family {
			t.Fatalf("type OID %d family=%q want=%q", tc.oid, got, tc.family)
		}
	}
	// A user type with a familiar display name does not acquire built-in
	// conversion semantics. No textual type-name heuristic is admitted.
	ctx := migrationDynamicContext(t, `SELECT id FROM public.users WHERE id='wrong'`)
	ctx.Relations[0].Columns[0].TypeOID = 70001
	ctx.Relations[0].Columns[0].TypeName = "int8"
	if issues := (predicateTypeMismatchRule{}).Analyze(ctx); len(issues) != 0 {
		t.Fatalf("unknown OID inferred a built-in family: %+v", issues)
	}
}
