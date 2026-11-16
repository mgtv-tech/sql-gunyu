package optimizer

import (
	"strings"
	"testing"
)

func TestIdentifierRendering(t *testing.T) {
	for _, name := range []string{"users", "DB_A", "Order", "select", "a\"b", "db-a", "a.b", strings.Repeat("a", 63), strings.Repeat("界", 21)} {
		t.Run(name, func(t *testing.T) {
			design := CandidateDesign{Name: name, Schema: name, Table: name, AccessMethod: AccessMethodBTree, Keys: []IndexColumn{{Name: name}}, Include: []string{"payload"}}
			got, err := RenderCreateIndex(design)
			if err != nil {
				t.Fatal(err)
			}
			quoted := `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
			want := "CREATE INDEX " + quoted + " ON " + quoted + "." + quoted + " USING btree (" + quoted + " ASC NULLS LAST) INCLUDE (\"payload\")"
			if got != want {
				t.Fatalf("DDL=%q want=%q", got, want)
			}
		})
	}
}

func TestIdentifierInvalidBoundaries(t *testing.T) {
	for _, bad := range []string{"", "bad\x00name", strings.Repeat("x", 64), strings.Repeat("界", 22), string([]byte{0xff})} {
		for _, field := range []string{"name", "schema", "table", "key", "include"} {
			if field == "schema" && bad == "" {
				continue
			}
			t.Run(field+"/"+bad, func(t *testing.T) {
				design := CandidateDesign{Name: "idx", Schema: "fixture", Table: "items", AccessMethod: AccessMethodBTree, Keys: []IndexColumn{{Name: "id"}}, Include: []string{"payload"}}
				switch field {
				case "name":
					design.Name = bad
				case "schema":
					design.Schema = bad
				case "table":
					design.Table = bad
				case "key":
					design.Keys[0].Name = bad
				case "include":
					design.Include[0] = bad
				}
				if sql, err := RenderCreateIndex(design); err == nil || sql != "" {
					t.Fatalf("unsafe identifier rendered: %q error=%v", sql, err)
				}
			})
		}
	}
}
