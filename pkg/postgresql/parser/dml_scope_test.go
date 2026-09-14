package parser

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDMLScopesKeepRootAndNestedSourceEvidenceSeparate(t *testing.T) {
	tests := []struct {
		name string
		sql  string
		want []DMLScope
	}{
		{
			name: "root update",
			sql:  `UPDATE accounts SET active = false WHERE tenant_id = 7`,
			want: []DMLScope{{Kind: StatementUpdate, QueryBlockID: 0}},
		},
		{
			name: "root update from",
			sql:  `UPDATE accounts a SET active = s.active FROM staging s WHERE a.id = s.id`,
			want: []DMLScope{{Kind: StatementUpdate, QueryBlockID: 0, HasAdditionalSource: true}},
		},
		{
			name: "root delete using",
			sql:  `DELETE FROM accounts a USING staging s WHERE a.id = s.id`,
			want: []DMLScope{{Kind: StatementDelete, QueryBlockID: 0, HasAdditionalSource: true}},
		},
		{
			name: "nested delete does not pollute insert root",
			sql:  `WITH gone AS (DELETE FROM accounts WHERE tenant_id = 7 RETURNING id) INSERT INTO staging(id) SELECT id FROM gone`,
		},
		{
			name: "nested update from does not pollute root update",
			sql:  `WITH extra AS (UPDATE staging s SET name = a.name FROM accounts a WHERE s.id = a.id RETURNING s.id) UPDATE accounts SET active = false WHERE tenant_id = 7`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "nested delete does not pollute insert root" {
				if len(statement.DMLScopes) != 1 || statement.DMLScopes[0].Kind != StatementDelete || statement.DMLScopes[0].QueryBlockID == 0 || statement.DMLScopes[0].HasAdditionalSource {
					t.Fatalf("scopes=%#v", statement.DMLScopes)
				}
				return
			}
			if tc.name == "nested update from does not pollute root update" {
				var root, nested *DMLScope
				for i := range statement.DMLScopes {
					scope := &statement.DMLScopes[i]
					if scope.QueryBlockID == 0 {
						root = scope
					} else {
						nested = scope
					}
				}
				if root == nil || nested == nil || root.Kind != StatementUpdate || root.HasAdditionalSource || nested.Kind != StatementUpdate || !nested.HasAdditionalSource {
					t.Fatalf("root=%#v nested=%#v scopes=%#v", root, nested, statement.DMLScopes)
				}
				return
			}
			if len(statement.DMLScopes) != len(tc.want) {
				t.Fatalf("scopes=%#v want=%#v", statement.DMLScopes, tc.want)
			}
			for i, scope := range statement.DMLScopes {
				if scope != tc.want[i] {
					t.Fatalf("scope[%d]=%#v want=%#v", i, scope, tc.want[i])
				}
			}
		})
	}
}

func TestDMLScopesOmittedFromJSON(t *testing.T) {
	payload, err := json.Marshal(Statement{DMLScopes: []DMLScope{{
		Kind: StatementUpdate, QueryBlockID: 7, HasAdditionalSource: true,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	encoded := string(payload)
	for _, fragment := range []string{"DMLScopes", "HasAdditionalSource", `"QueryBlockID":7`} {
		if strings.Contains(encoded, fragment) {
			t.Fatalf("DMLScopes leaked into JSON via %q: %s", fragment, encoded)
		}
	}
}
