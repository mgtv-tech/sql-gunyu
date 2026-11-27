package optimizer_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"

	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	pgoptimizer "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
	pgparser "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

// Source physical-design identity concerns existing indexes only. PostgreSQL
// represents that design in relation catalogs and SnapshotDigest, so neither a
// new PhysicalDesign public type nor a new fingerprint API is necessary.
func TestSQLDiversityCatalogDesignIdentityAndFingerprint(t *testing.T) {
	a, b := diversityRelation(9601, "users"), diversityRelation(9602, "users")
	a.Schema, b.Schema = "db_a", "db_b"
	a.Indexes = []pgdb.Index{{Name: "idx_a_id", KeyColumns: []string{"id"}}}
	b.Indexes = []pgdb.Index{{Name: "idx_b_status", KeyColumns: []string{"status"}}}
	statement, err := pgparser.Parse("SELECT a.id FROM db_a.users a JOIN db_b.users b ON a.id = b.id")
	if err != nil {
		t.Fatal(err)
	}
	bound, err := pgparser.Bind(statement, []pgparser.RelationMetadata{
		{OID: a.OID, Schema: a.Schema, Name: a.Name},
		{OID: b.OID, Schema: b.Schema, Name: b.Name},
	}, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	if len(bound.Relations) != 2 || bound.Relations[0].OID != a.OID || bound.Relations[1].OID != b.OID {
		t.Fatalf("same-name relations lost schema ownership: %+v", bound.Relations)
	}
	relations := []*pgdb.Relation{a, b}
	aDigest, bDigest := pgdb.SnapshotDigest([]*pgdb.Relation{a}), pgdb.SnapshotDigest([]*pgdb.Relation{b})
	whole := pgdb.SnapshotDigest(relations)
	if aDigest == "" || aDigest == bDigest || whole == aDigest || whole != pgdb.SnapshotDigest([]*pgdb.Relation{b, a}) || aDigest != pgdb.SnapshotDigest([]*pgdb.Relation{a}) || bDigest != pgdb.SnapshotDigest([]*pgdb.Relation{b}) {
		t.Fatal("physical catalog fingerprint lost schema/index membership or determinism")
	}
	changed := *a
	changed.Indexes = []pgdb.Index{{Name: "idx_a_id", KeyColumns: []string{"status"}}}
	if aDigest == pgdb.SnapshotDigest([]*pgdb.Relation{&changed}) {
		t.Fatal("physical catalog fingerprint ignored index key changes")
	}
}

// The source single duplicate is suppressed before PostgreSQL cost evaluation;
// the already available baseline index remains the same catalog object.
func TestSQLDiversityBaselineIndexSurvivesEquivalentCandidate(t *testing.T) {
	baseline := pgoptimizer.IndexModel{Name: "idx_user", AccessMethod: pgoptimizer.AccessMethodBTree, Valid: true, Keys: []pgoptimizer.IndexColumn{{Name: "user_id"}}}
	input := pgoptimizer.RecommendationInput{
		Table:           pgoptimizer.TableModel{Schema: "public", Name: "orders", Columns: []pgoptimizer.ColumnModel{{Name: "user_id", Type: "integer"}}, ExistingIndexes: []pgoptimizer.IndexModel{baseline}},
		EqualityColumns: []string{"user_id"}, ProjectionColumns: []string{"user_id"},
	}
	before := diversityJSON(t, input)
	index := &input.Table.ExistingIndexes[0]
	if candidates := pgoptimizer.GenerateIndexCandidates(input); len(candidates) != 0 {
		t.Fatalf("equivalent physical baseline index was duplicated: %#v", candidates)
	}
	if len(input.Table.ExistingIndexes) != 1 || &input.Table.ExistingIndexes[0] != index || !bytes.Equal(before, diversityJSON(t, input)) {
		t.Fatal("duplicate suppression replaced or mutated the available baseline index")
	}
	input.Table.ExistingIndexes = nil
	if candidates := pgoptimizer.GenerateIndexCandidates(input); len(candidates) != 1 || len(candidates[0].Design.Keys) != 1 || candidates[0].Design.Keys[0].Name != "user_id" {
		t.Fatalf("missing-baseline control did not generate the source key: %#v", candidates)
	}
}

// The source contract bounds a nonempty set and compares it across literals
// and predicate order. It does not require all possible physical patterns.
func TestSQLDiversityPatternLiteralAndPredicateOrderIndependence(t *testing.T) {
	orders, items := diversityRelation(9601, "orders"), diversityRelation(9602, "items")
	orders.Columns = []pgdb.Column{{Name: "id", TypeName: "int4"}}
	items.Columns = []pgdb.Column{{Name: "id", TypeName: "int4"}, {Name: "order_id", TypeName: "int4"}, {Name: "a", TypeName: "int4"}, {Name: "b", TypeName: "int4"}}
	relations := []*pgdb.Relation{orders, items}
	var expected []string
	for _, sql := range []string{
		`SELECT o.id FROM orders o JOIN items i ON i.order_id=o.id WHERE i.a=1 AND i.b>5 AND i.b<20`,
		`SELECT o.id FROM orders o JOIN items i ON i.order_id=o.id WHERE i.b<900 AND i.a=99 AND i.b>70`,
	} {
		statement, err := pgparser.Parse(sql)
		if err != nil {
			t.Fatal(err)
		}
		bound, err := pgparser.Bind(statement, []pgparser.RelationMetadata{{OID: orders.OID, Schema: orders.Schema, Name: orders.Name}, {OID: items.OID, Schema: items.Schema, Name: items.Name}}, []string{"public"})
		if err != nil {
			t.Fatal(err)
		}
		var shapes []string
		for _, group := range pgoptimizer.GenerateStatementIndexCandidates(statement, bound, relations) {
			if group.Relation != items {
				continue
			}
			for _, candidate := range group.Candidates {
				var columns []string
				for _, key := range candidate.Design.Keys {
					columns = append(columns, key.Name)
				}
				if !reflect.DeepEqual(columns, []string{"order_id", "a", "b"}) {
					t.Fatalf("JOIN lookup/equality/range evidence lost: %v", columns)
				}
				shapes = append(shapes, strings.Join(columns, ","))
			}
		}
		sort.Strings(shapes)
		if len(shapes) == 0 || len(shapes) > 22 {
			t.Fatalf("source bounded candidate count changed: %d", len(shapes))
		}
		if expected == nil {
			expected = shapes
		} else if !reflect.DeepEqual(expected, shapes) {
			t.Fatalf("literals or predicate order changed physical shapes: %v versus %v", expected, shapes)
		}
	}
}

// MySQL's deprecated threshold is deliberately inert; PostgreSQL has no such
// option to reactivate. Exercise the behavioral contract: NDV and predicate
// literal/list values cannot veto design admission or alone imply benefit.
func TestSQLDiversityAdmissionIgnoresDistinctness(t *testing.T) {
	relation := diversityRelation(9601, "orders")
	relation.Columns = []pgdb.Column{{Name: "id", TypeName: "int4"}, {Name: "status", TypeName: "int4"}}
	relation.Statistics = []pgdb.ColumnStatistics{{Column: "id", NDistinct: 100000, AverageWidth: 4}, {Column: "status", NDistinct: 2, AverageWidth: 4}}
	for _, ndv := range []float64{1, 2, 100000} {
		relation.Statistics[1].NDistinct = ndv
		for _, predicate := range []string{"status = 1", "status IN (1, 2)", "status = 9"} {
			statement, err := pgparser.Parse("SELECT id FROM orders WHERE " + predicate)
			if err != nil {
				t.Fatal(err)
			}
			bound, err := pgparser.Bind(statement, []pgparser.RelationMetadata{{OID: relation.OID, Schema: relation.Schema, Name: relation.Name}}, []string{"public"})
			if err != nil {
				t.Fatal(err)
			}
			groups := pgoptimizer.GenerateStatementIndexCandidates(statement, bound, []*pgdb.Relation{relation})
			if len(groups) != 1 || len(groups[0].Candidates) != 1 {
				t.Fatalf("NDV=%g predicate=%s vetoed candidate admission: %#v", ndv, predicate, groups)
			}
			design := groups[0].Candidates[0].Design
			if len(design.Keys) != 1 || design.Keys[0].Name != "status" || !reflect.DeepEqual(design.Include, []string{"id"}) {
				t.Fatalf("NDV or literal altered persistent index shape: %#v", design)
			}
		}
	}
}

func diversityJSON(t *testing.T, values ...any) []byte {
	t.Helper()
	encoded, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func diversityRelation(oid uint32, name string) *pgdb.Relation {
	return &pgdb.Relation{OID: oid, Schema: "public", Name: name, Kind: "r", Tuples: 100000}
}
