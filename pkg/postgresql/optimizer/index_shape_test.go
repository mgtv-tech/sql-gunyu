package optimizer

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	pgquery "github.com/pganalyze/pg_query_go/v6"

	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	pgparser "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestEqualityKeyOrderUsesStableNDVAndNotPredicateOrder(t *testing.T) {
	base := RecommendationInput{
		Table: TableModel{Schema: "public", Name: "events", Columns: []ColumnModel{
			{Name: "region_id", NDistinct: 12},
			{Name: "tenant_id", NDistinct: 1000},
			{Name: "status", NDistinct: 12},
		}},
		EqualityColumns: []string{"region_id", "tenant_id", "status"},
	}
	want := []IndexColumn{
		{Name: "tenant_id", Direction: DirectionAsc, Nulls: NullsLast},
		{Name: "region_id", Direction: DirectionAsc, Nulls: NullsLast},
		{Name: "status", Direction: DirectionAsc, Nulls: NullsLast},
	}
	left := GenerateIndexCandidates(base)
	reversed := base
	reversed.EqualityColumns = []string{"status", "tenant_id", "region_id"}
	right := GenerateIndexCandidates(reversed)
	if len(left) != 1 || len(right) != 1 {
		t.Fatalf("left=%#v right=%#v", left, right)
	}
	if !reflect.DeepEqual(left[0].Design.Keys, want) || !reflect.DeepEqual(left[0].Design, right[0].Design) {
		t.Fatalf("stable NDV key order failed\nwant=%#v\nleft=%#v\nright=%#v", want, left[0].Design.Keys, right[0].Design.Keys)
	}
}

func TestExistingIndexSuppressionMatrix(t *testing.T) {
	base := RecommendationInput{
		Table:           TableModel{Schema: "public", Name: "events", Columns: []ColumnModel{{Name: "tenant_id"}, {Name: "created_at"}, {Name: "payload"}}},
		EqualityColumns: []string{"tenant_id"}, RangeColumns: []string{"created_at"}, ProjectionColumns: []string{"payload"},
	}
	matchingKeys := []IndexColumn{
		{Name: "tenant_id", Direction: DirectionAsc, Nulls: NullsLast},
		{Name: "created_at", Direction: DirectionAsc, Nulls: NullsLast},
	}
	tests := []struct {
		name       string
		index      IndexModel
		suppressed bool
	}{
		{name: "exact", index: IndexModel{AccessMethod: AccessMethodBTree, Valid: true, Keys: matchingKeys, Include: []string{"payload"}}, suppressed: true},
		{name: "longer covering prefix", index: IndexModel{AccessMethod: AccessMethodBTree, Valid: true, Keys: append(append([]IndexColumn(nil), matchingKeys...), IndexColumn{Name: "payload"})}, suppressed: true},
		{name: "shorter prefix", index: IndexModel{AccessMethod: AccessMethodBTree, Valid: true, Keys: matchingKeys[:1]}},
		{name: "wrong order", index: IndexModel{AccessMethod: AccessMethodBTree, Valid: true, Keys: []IndexColumn{matchingKeys[1], matchingKeys[0]}, Include: []string{"payload"}}},
		{name: "wrong direction", index: IndexModel{AccessMethod: AccessMethodBTree, Valid: true, Keys: []IndexColumn{matchingKeys[0], {Name: "created_at", Direction: DirectionDesc, Nulls: NullsFirst}}, Include: []string{"payload"}}},
		{name: "wrong null ordering", index: IndexModel{AccessMethod: AccessMethodBTree, Valid: true, Keys: []IndexColumn{matchingKeys[0], {Name: "created_at", Direction: DirectionAsc, Nulls: NullsFirst}}, Include: []string{"payload"}}},
		{name: "invalid", index: IndexModel{AccessMethod: AccessMethodBTree, Valid: false, Keys: matchingKeys, Include: []string{"payload"}}},
		{name: "partial", index: IndexModel{AccessMethod: AccessMethodBTree, Valid: true, Keys: matchingKeys, Include: []string{"payload"}, Predicate: "tenant_id = 7"}},
		{name: "expression", index: IndexModel{AccessMethod: AccessMethodBTree, Valid: true, Keys: matchingKeys, Include: []string{"payload"}, Expression: "lower(payload)"}},
		{name: "gin", index: IndexModel{AccessMethod: AccessMethodGIN, Valid: true, Keys: matchingKeys, Include: []string{"payload"}}},
		{name: "gist", index: IndexModel{AccessMethod: AccessMethodGiST, Valid: true, Keys: matchingKeys, Include: []string{"payload"}}},
		{name: "spgist", index: IndexModel{AccessMethod: AccessMethodSPGiST, Valid: true, Keys: matchingKeys, Include: []string{"payload"}}},
		{name: "brin", index: IndexModel{AccessMethod: AccessMethodBRIN, Valid: true, Keys: matchingKeys, Include: []string{"payload"}}},
		{name: "hash", index: IndexModel{AccessMethod: AccessMethodHash, Valid: true, Keys: matchingKeys, Include: []string{"payload"}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			input := base
			input.Table.ExistingIndexes = []IndexModel{test.index}
			got := GenerateIndexCandidates(input)
			if (len(got) == 0) != test.suppressed {
				t.Fatalf("candidate suppression=%v, candidate=%#v", test.suppressed, got)
			}
		})
	}
}

func TestNotReadyCatalogIndexDoesNotSuppressCandidate(t *testing.T) {
	statement, err := pgparser.Parse("SELECT payload FROM events WHERE tenant_id = 42")
	if err != nil {
		t.Fatal(err)
	}
	bound, err := pgparser.Bind(statement, []pgparser.RelationMetadata{{OID: 9, NamespaceOID: 2200, Schema: "public", Name: "events"}}, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	relation := &pgdb.Relation{
		OID: 9, Schema: "public", Name: "events",
		Columns: []pgdb.Column{{Name: "tenant_id"}, {Name: "payload"}},
		Indexes: []pgdb.Index{{
			Name: "idx_events_tenant", AccessMethod: "btree", Valid: true, Ready: false, Live: true,
			KeyColumns: []string{"tenant_id"}, IncludeColumns: []string{"payload"},
			Directions: []string{"ASC"}, NullOrdering: []string{"NULLS LAST"},
		}},
	}
	groups := GenerateStatementIndexCandidates(statement, bound, []*pgdb.Relation{relation})
	if len(groups) != 1 || len(groups[0].Candidates) != 1 || !groups[0].Candidates[0].Safe {
		t.Fatalf("not-ready index incorrectly suppressed candidate: %#v", groups)
	}
}

func TestExistingIndexRequiresCompatibleCollationAndOperatorClass(t *testing.T) {
	base := RecommendationInput{
		Table:           TableModel{Schema: "public", Name: "names", Columns: []ColumnModel{{Name: "name", Type: "text", Collation: "en_US"}}},
		EqualityColumns: []string{"name"},
	}
	key := []IndexColumn{{Name: "name", Direction: DirectionAsc, Nulls: NullsLast}}
	tests := []struct {
		name       string
		index      IndexModel
		suppressed bool
	}{
		{name: "default compatible", index: IndexModel{AccessMethod: AccessMethodBTree, Valid: true, Keys: key, OperatorClasses: []string{"text_ops"}, Collations: []string{"en_US"}}, suppressed: true},
		{name: "pattern operator class", index: IndexModel{AccessMethod: AccessMethodBTree, Valid: true, Keys: key, OperatorClasses: []string{"text_pattern_ops"}, Collations: []string{"en_US"}}},
		{name: "different collation", index: IndexModel{AccessMethod: AccessMethodBTree, Valid: true, Keys: key, OperatorClasses: []string{"text_ops"}, Collations: []string{"C"}}},
		{name: "unknown operator proof", index: IndexModel{AccessMethod: AccessMethodBTree, Valid: true, Keys: key, OperatorClasses: []string{"extension_ops"}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			input := base
			input.Table.ExistingIndexes = []IndexModel{test.index}
			got := GenerateIndexCandidates(input)
			if (len(got) == 0) != test.suppressed {
				t.Fatalf("candidate=%#v suppressed=%v", got, test.suppressed)
			}
		})
	}
}

func TestStatementCandidateOwnershipAndCrossBlockDeduplication(t *testing.T) {
	tests := []struct {
		name       string
		sql        string
		wantByOID  map[uint32][]string
		wantGroups int
	}{
		{
			name:       "three relations with repeated column names",
			sql:        "SELECT a.id FROM accounts a JOIN orders o ON o.account_id = a.id JOIN events e ON e.account_id = a.id WHERE a.status = 'active' AND o.status = 'open' AND e.status = 'new'",
			wantByOID:  map[uint32][]string{10: {"id", "status"}, 11: {"account_id", "status"}, 12: {"account_id", "status"}},
			wantGroups: 3,
		},
		{
			name:       "correlated exists",
			sql:        "SELECT a.id FROM accounts a WHERE EXISTS (SELECT 1 FROM orders o WHERE o.account_id = a.id AND o.status = 'open')",
			wantByOID:  map[uint32][]string{10: {"id"}, 11: {"account_id", "status"}},
			wantGroups: 2,
		},
		{
			name:       "shared CTE physical design deduplicated",
			sql:        "WITH selected AS (SELECT id FROM orders WHERE status = 'open') SELECT s1.id FROM selected s1 JOIN selected s2 ON s1.id = s2.id",
			wantByOID:  map[uint32][]string{11: {"status"}},
			wantGroups: 1,
		},
		{
			name:       "union branches deduplicated",
			sql:        "SELECT id FROM orders WHERE status = 'open' UNION ALL SELECT id FROM orders WHERE status = 'closed'",
			wantByOID:  map[uint32][]string{11: {"status"}},
			wantGroups: 1,
		},
	}
	catalog := []pgparser.RelationMetadata{
		{OID: 10, NamespaceOID: 2200, Schema: "public", Name: "accounts"},
		{OID: 11, NamespaceOID: 2200, Schema: "public", Name: "orders"},
		{OID: 12, NamespaceOID: 2200, Schema: "public", Name: "events"},
	}
	relations := []*pgdb.Relation{
		testRelation(10, "accounts", "id", "status"),
		testRelation(11, "orders", "id", "account_id", "status"),
		testRelation(12, "events", "id", "account_id", "status"),
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			statement, err := pgparser.Parse(test.sql)
			if err != nil {
				t.Fatal(err)
			}
			bound, err := pgparser.Bind(statement, catalog, []string{"public"})
			if err != nil {
				t.Fatal(err)
			}
			groups := GenerateStatementIndexCandidates(statement, bound, relations)
			if len(groups) != test.wantGroups {
				t.Fatalf("groups=%#v", groups)
			}
			for _, group := range groups {
				if len(group.Candidates) != 1 {
					t.Fatalf("OID %d candidates=%#v", group.Relation.OID, group.Candidates)
				}
				got := make([]string, 0, len(group.Candidates[0].Design.Keys))
				for _, key := range group.Candidates[0].Design.Keys {
					got = append(got, key.Name)
				}
				if !reflect.DeepEqual(got, test.wantByOID[group.Relation.OID]) {
					t.Fatalf("OID %d keys=%v want=%v", group.Relation.OID, got, test.wantByOID[group.Relation.OID])
				}
			}
		})
	}
}

func TestJoinLookupKeysPrecedeHigherNDVInnerFilters(t *testing.T) {
	statement, err := pgparser.Parse("SELECT o.id FROM accounts a JOIN orders o ON o.account_id = a.id WHERE o.status = 'rare'")
	if err != nil {
		t.Fatal(err)
	}
	catalog := []pgparser.RelationMetadata{
		{OID: 10, NamespaceOID: 2200, Schema: "public", Name: "accounts"},
		{OID: 11, NamespaceOID: 2200, Schema: "public", Name: "orders"},
	}
	bound, err := pgparser.Bind(statement, catalog, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	accounts := testRelation(10, "accounts", "id")
	orders := testRelation(11, "orders", "id", "account_id", "status")
	orders.Statistics = []pgdb.ColumnStatistics{
		{Column: "id", NDistinct: 1000000},
		{Column: "account_id", NDistinct: 100},
		{Column: "status", NDistinct: 10000},
	}
	groups := GenerateStatementIndexCandidates(statement, bound, []*pgdb.Relation{accounts, orders})
	for _, group := range groups {
		if group.Relation.OID != orders.OID {
			continue
		}
		if len(group.Candidates) != 1 {
			t.Fatalf("orders candidates=%#v", group.Candidates)
		}
		got := group.Candidates[0].Design.Keys
		want := []IndexColumn{
			{Name: "account_id", Direction: DirectionAsc, Nulls: NullsLast},
			{Name: "status", Direction: DirectionAsc, Nulls: NullsLast},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("lookup key must precede inner filter despite NDV\nwant=%#v\ngot=%#v", want, got)
		}
		return
	}
	t.Fatalf("orders relation has no candidate: %#v", groups)
}

func TestAliasShadowingDoesNotLeakColumnsAcrossQueryBlocks(t *testing.T) {
	statement, err := pgparser.Parse(`
		SELECT a.status
		FROM public.accounts a
		WHERE a.tenant_id = 42
		  AND EXISTS (SELECT 1 FROM public.orders a WHERE a.status = 'open')`)
	if err != nil {
		t.Fatal(err)
	}
	catalog := []pgparser.RelationMetadata{
		{OID: 10, NamespaceOID: 2200, Schema: "public", Name: "accounts"},
		{OID: 11, NamespaceOID: 2200, Schema: "public", Name: "orders"},
	}
	bound, err := pgparser.Bind(statement, catalog, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	accounts := testRelation(10, "accounts", "status", "tenant_id")
	orders := testRelation(11, "orders", "status", "tenant_id")
	groups := GenerateStatementIndexCandidates(statement, bound, []*pgdb.Relation{accounts, orders})
	want := map[uint32]struct {
		keys    []string
		include []string
	}{
		10: {keys: []string{"tenant_id"}, include: []string{"status"}},
		11: {keys: []string{"status"}},
	}
	if len(groups) != len(want) {
		t.Fatalf("groups=%#v", groups)
	}
	for _, group := range groups {
		expected := want[group.Relation.OID]
		candidate := group.Candidates[0].Design
		keys := make([]string, 0, len(candidate.Keys))
		for _, key := range candidate.Keys {
			keys = append(keys, key.Name)
		}
		if !slices.Equal(keys, expected.keys) || !slices.Equal(candidate.Include, expected.include) {
			t.Fatalf("OID %d candidate=%#v want keys=%v include=%v", group.Relation.OID, candidate, expected.keys, expected.include)
		}
	}
}

func TestRendererColumnLimitAndUTF8SafeNameBoundary(t *testing.T) {
	columns := make([]ColumnModel, 0, 33)
	equality := make([]string, 0, 33)
	for i := 0; i < 33; i++ {
		name := "column_" + string(rune('a'+i%26)) + strings.Repeat("x", i/26)
		columns = append(columns, ColumnModel{Name: name})
		equality = append(equality, name)
	}
	tooWide := GenerateIndexCandidates(RecommendationInput{
		Table: TableModel{Schema: "public", Name: "wide", Columns: columns}, EqualityColumns: equality,
	})
	if len(tooWide) != 1 || tooWide[0].Safe || tooWide[0].Suggestion == nil || tooWide[0].Suggestion.Action != nil || !strings.Contains(tooWide[0].Reason, "32") {
		t.Fatalf("excessive index width was executable: %#v", tooWide)
	}

	// The catalog identifier itself must be legal; prefix plus key still makes
	// the generated index name exceed 63 bytes before deterministic shortening.
	longTable := strings.Repeat("订单", 10)
	design := GenerateIndexCandidates(RecommendationInput{
		Table:           TableModel{Schema: "混合.Schema", Name: longTable, Columns: []ColumnModel{{Name: `select"列`}}},
		EqualityColumns: []string{`select"列`},
	})[0].Design
	if len(design.Name) > 63 || !utf8.ValidString(design.Name) {
		t.Fatalf("generated name is not a UTF-8-safe PostgreSQL identifier: %q (%d bytes)", design.Name, len(design.Name))
	}
	ddl, err := RenderCreateIndex(design)
	if err != nil {
		t.Fatal(err)
	}
	if tree, parseErr := pgquery.Parse(ddl); parseErr != nil || len(tree.GetStmts()) != 1 {
		t.Fatalf("rendered DDL=%q tree=%#v error=%v", ddl, tree, parseErr)
	}
}

func TestUnsupportedAndExcessivelyWideKeyTypesHaveNoAction(t *testing.T) {
	tests := []struct {
		name   string
		column ColumnModel
		want   string
	}{
		{name: "json has no default btree operator class", column: ColumnModel{Name: "document", Type: "json", NDistinct: 100}, want: "operator class"},
		{name: "observed tuple width exceeds safe default", column: ColumnModel{Name: "payload", Type: "text", NDistinct: 100, AverageWidth: 4096}, want: "width"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := GenerateIndexCandidates(RecommendationInput{
				Table:           TableModel{Schema: "public", Name: "documents", Columns: []ColumnModel{test.column}},
				EqualityColumns: []string{test.column.Name},
			})
			if len(got) != 1 || got[0].Safe || got[0].Suggestion == nil || got[0].Suggestion.Action != nil || !strings.Contains(strings.ToLower(got[0].Reason), test.want) {
				t.Fatalf("candidate=%#v want unsafe reason containing %q", got, test.want)
			}
		})
	}
}

func testRelation(oid uint32, name string, columns ...string) *pgdb.Relation {
	relation := &pgdb.Relation{OID: oid, NamespaceOID: 2200, Schema: "public", Name: name}
	for i, column := range columns {
		relation.Columns = append(relation.Columns, pgdb.Column{AttributeNumber: int16(i + 1), Name: column, TypeName: "text"})
		relation.Statistics = append(relation.Statistics, pgdb.ColumnStatistics{Column: column, NDistinct: float64(1000 - i)})
	}
	return relation
}
