package optimizer

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	pgquery "github.com/pganalyze/pg_query_go/v6"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	pgparser "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

// These pairs extend the MySQL robustness CTE, UNION and correlated-subquery
// families with semantic candidate assertions. No native plan or benefit is
// inferred from the existence of a syntactically valid candidate.
func TestStatementCandidateSQLLiteralAndPredicateOrderIndependence(t *testing.T) {
	tests := []struct {
		name, left, right string
		want              map[uint32]diversityCandidateShape
	}{
		{
			name:  "equality literals",
			left:  `SELECT id FROM orders WHERE tenant_id = 7 AND status = 'open'`,
			right: `SELECT id FROM orders WHERE tenant_id = 999 AND status = 'rare'`,
			want:  map[uint32]diversityCandidateShape{11: {keys: []string{"tenant_id", "status"}, include: []string{"id"}}},
		},
		{
			name:  "range bound literals",
			left:  `SELECT id FROM orders WHERE tenant_id = 7 AND created_at >= DATE '2026-01-01' AND created_at < DATE '2026-02-01'`,
			right: `SELECT id FROM orders WHERE tenant_id = 999 AND created_at >= DATE '2020-01-01' AND created_at < DATE '2027-01-01'`,
			want:  map[uint32]diversityCandidateShape{11: {keys: []string{"tenant_id", "created_at"}, include: []string{"id"}}},
		},
		{
			name:  "AND permutation",
			left:  `SELECT id FROM orders WHERE status = 'open' AND tenant_id = 7 AND amount > 100`,
			right: `SELECT id FROM orders WHERE amount > 100 AND tenant_id = 7 AND status = 'open'`,
			want:  map[uint32]diversityCandidateShape{11: {keys: []string{"tenant_id", "status", "amount"}, include: []string{"id"}}},
		},
		{
			name:  "same-column OR literal alternatives",
			left:  `SELECT id FROM orders WHERE tenant_id = 7 AND (status = 'open' OR status = 'closed')`,
			right: `SELECT id FROM orders WHERE (status = 'rare' OR status = 'pending') AND tenant_id = 999`,
			want:  map[uint32]diversityCandidateShape{11: {keys: []string{"tenant_id", "status"}, include: []string{"id"}}},
		},
		{
			name:  "nested alias shadows another relation",
			left:  `SELECT a.id FROM accounts a WHERE a.tenant_id = 7 AND EXISTS (SELECT 1 FROM orders a WHERE a.status = 'open' AND a.amount > 100)`,
			right: `SELECT a.id FROM accounts a WHERE EXISTS (SELECT 1 FROM orders a WHERE a.amount > 9000 AND a.status = 'rare') AND a.tenant_id = 999`,
			want: map[uint32]diversityCandidateShape{
				10: {keys: []string{"tenant_id"}, include: []string{"id"}},
				11: {keys: []string{"status", "amount"}},
			},
		},
		{
			name:  "shared CTE physical relation",
			left:  `WITH q AS (SELECT id FROM orders WHERE tenant_id = 7 AND status = 'open') SELECT l.id FROM q l JOIN q r ON l.id = r.id`,
			right: `WITH q AS (SELECT id FROM orders WHERE status = 'rare' AND tenant_id = 999) SELECT l.id FROM q l JOIN q r ON l.id = r.id`,
			want:  map[uint32]diversityCandidateShape{11: {keys: []string{"tenant_id", "status"}, include: []string{"id"}}},
		},
		{
			name:  "partial CTE reference column aliases",
			left:  `WITH c(a,b,k) AS (SELECT id,id AS k,amount AS val FROM orders) SELECT x.k FROM c AS x(z) WHERE x.k=42`,
			right: `WITH c(a,b,k) AS (SELECT id,id AS k,amount AS val FROM orders) SELECT x.k FROM c AS x(z,b,k) WHERE x.k=99`,
			want:  map[uint32]diversityCandidateShape{11: {keys: []string{"amount"}, include: []string{"id"}}},
		},
		{
			name:  "UNION ALL branch order and literals",
			left:  `SELECT id FROM orders WHERE tenant_id = 7 AND status = 'open' UNION ALL SELECT id FROM orders WHERE tenant_id = 8 AND status = 'closed'`,
			right: `SELECT id FROM orders WHERE status = 'rare' AND tenant_id = 999 UNION ALL SELECT id FROM orders WHERE status = 'pending' AND tenant_id = 1000`,
			want:  map[uint32]diversityCandidateShape{11: {keys: []string{"tenant_id", "status"}, include: []string{"id"}}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			catalog, relations := diversityRecommendationCatalog()
			before, err := json.Marshal(relations)
			if err != nil {
				t.Fatal(err)
			}
			left := diversityStatementCandidates(t, tc.left, catalog, relations, tc.want)
			right := diversityStatementCandidates(t, tc.right, catalog, relations, tc.want)
			if !reflect.DeepEqual(left, right) {
				t.Fatalf("literal/predicate permutation changed candidate or DDL\nleft=%#v\nright=%#v", left, right)
			}
			after, err := json.Marshal(relations)
			if err != nil {
				t.Fatal(err)
			}
			if string(before) != string(after) {
				t.Fatal("candidate generation mutated the shared catalog")
			}
		})
	}
}

type diversityCandidateShape struct {
	keys, include []string
}

func diversityRecommendationCatalog() ([]pgparser.RelationMetadata, []*pgdb.Relation) {
	catalog := []pgparser.RelationMetadata{
		{OID: 10, NamespaceOID: 2200, Schema: "public", Name: "accounts"},
		{OID: 11, NamespaceOID: 2200, Schema: "public", Name: "orders"},
	}
	accounts := testRelation(10, "accounts", "id", "tenant_id", "status")
	orders := testRelation(11, "orders", "id", "account_id", "tenant_id", "status", "created_at", "amount")
	for _, relation := range []*pgdb.Relation{accounts, orders} {
		for i, statistic := range relation.Statistics {
			statistic.NDistinct = map[string]float64{"id": 1000000, "account_id": 10000, "tenant_id": 1000, "status": 4, "created_at": 100000, "amount": 10000}[statistic.Column]
			relation.Statistics[i] = statistic
		}
		for i := range relation.Columns {
			switch relation.Columns[i].Name {
			case "status":
				relation.Columns[i].TypeName = "text"
			case "created_at":
				relation.Columns[i].TypeName = "timestamp"
			default:
				relation.Columns[i].TypeName = "int8"
			}
		}
	}
	return catalog, []*pgdb.Relation{accounts, orders}
}

func diversityStatementCandidates(t *testing.T, sql string, catalog []pgparser.RelationMetadata, relations []*pgdb.Relation, want map[uint32]diversityCandidateShape) map[uint32]IndexCandidate {
	t.Helper()
	statement, err := pgparser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := pgparser.Bind(statement, catalog, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	groups := GenerateStatementIndexCandidates(statement, bound, relations)
	if len(groups) != len(want) {
		t.Fatalf("candidate groups=%#v want=%#v", groups, want)
	}
	result := make(map[uint32]IndexCandidate, len(groups))
	for _, group := range groups {
		if group.Relation == nil || len(group.Candidates) != 1 {
			t.Fatalf("unexpected candidate group=%#v", group)
		}
		expected, exists := want[group.Relation.OID]
		candidate := group.Candidates[0]
		if !exists || !reflect.DeepEqual(matrixKeyNames(candidate.Design.Keys), expected.keys) || !slices.Equal(candidate.Design.Include, expected.include) {
			t.Fatalf("OID=%d design=%#v expected=%#v", group.Relation.OID, candidate.Design, expected)
		}
		if !candidate.Safe || candidate.Design.AccessMethod != AccessMethodBTree || candidate.Design.Schema != "public" || candidate.Design.Table != group.Relation.Name || candidate.Design.Predicate != "" || candidate.Design.Expression != "" {
			t.Fatalf("persistent design contract=%#v", candidate)
		}
		for _, key := range candidate.Design.Keys {
			if key.Direction != DirectionAsc || key.Nulls != NullsLast {
				t.Fatalf("default key ordering changed: %#v", key)
			}
		}
		if candidate.Suggestion == nil || candidate.Suggestion.Type != analysis.SuggestionIndex || candidate.Suggestion.Action == nil || candidate.Suggestion.Action.Type != analysis.ActionSQL {
			t.Fatalf("candidate action=%#v", candidate)
		}
		tree, err := pgquery.Parse(candidate.Suggestion.Action.SQL)
		if err != nil || len(tree.GetStmts()) != 1 || tree.GetStmts()[0].GetStmt().GetIndexStmt() == nil {
			t.Fatalf("candidate is not one CREATE INDEX: %q error=%v", candidate.Suggestion.Action.SQL, err)
		}
		index := tree.GetStmts()[0].GetStmt().GetIndexStmt()
		if index.GetRelation().GetSchemaname() != "public" || index.GetRelation().GetRelname() != group.Relation.Name || index.GetWhereClause() != nil {
			t.Fatalf("DDL changed target or introduced a literal-dependent predicate: %#v", index)
		}
		result[group.Relation.OID] = candidate
	}
	return result
}
