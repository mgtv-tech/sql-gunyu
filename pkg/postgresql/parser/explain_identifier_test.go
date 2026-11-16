package parser

import (
	"strings"
	"testing"
)

func TestExplainBindingRejectsInvalidExplicitIdentifier(t *testing.T) {
	for _, bad := range []string{"bad\x00name", strings.Repeat("x", 64), string([]byte{0xff})} {
		for _, field := range []string{"schema", "table"} {
			t.Run(field+"/"+strings.ReplaceAll(bad, "\x00", "NUL"), func(t *testing.T) {
				schema, name := "public", "users"
				if field == "schema" {
					schema = bad
				} else {
					name = bad
				}
				statement := &Statement{Kind: StatementSelect, Relations: []RelationRef{{Schema: Identifier{Value: schema}, Name: Identifier{Value: name}}}}
				bound, err := Bind(statement, []RelationMetadata{{OID: 1, Schema: schema, Name: name}, {OID: 2, Schema: "fallback", Name: "users"}}, []string{"fallback"})
				if err == nil || bound != nil {
					t.Fatalf("invalid %s accepted or fell back: bound=%+v err=%v", field, bound, err)
				}
			})
		}
	}
	for _, schema := range []string{`we"ird`, strings.Repeat("x", 63), strings.Repeat("订", 21)} {
		statement := &Statement{Kind: StatementSelect, Relations: []RelationRef{{Schema: Identifier{Value: schema}, Name: Identifier{Value: "users"}}}}
		bound, err := Bind(statement, []RelationMetadata{{OID: 1, Schema: schema, Name: "users"}}, []string{"fallback"})
		if err != nil || len(bound.Relations) != 1 || bound.Relations[0].OID != 1 || bound.Relations[0].Reference.Schema.Value != schema {
			t.Fatalf("legal identifier changed: bound=%+v err=%v", bound, err)
		}
	}
}
