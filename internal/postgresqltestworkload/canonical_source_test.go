package postgresqltestworkload

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
	"gopkg.in/yaml.v3"
)

func TestCanonicalSourceCoverage(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "tests", "mysql", "workloads", "canonical.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var source struct{ Cases []struct{ ID, SQL string } }
	if err := yaml.Unmarshal(data, &source); err != nil {
		t.Fatal(err)
	}
	if len(source.Cases) != 51 {
		t.Fatalf("source canonical cases=%d want51", len(source.Cases))
	}
	known := map[string]string{}
	for _, c := range source.Cases {
		known[c.ID] = c.SQL
	}
	cases := CanonicalMigrationContracts()
	if len(cases) != 49 {
		t.Fatalf("ported SELECTs=%d want49", len(cases))
	}
	seen := map[string]bool{}
	for _, c := range cases {
		t.Run(c.Source, func(t *testing.T) {
			if known[c.Source] == "" || seen[c.Source] {
				t.Fatalf("unknown/duplicate source %s", c.Source)
			}
			seen[c.Source] = true
			if c.ID != "PG-MIG-"+c.Source || c.ExpectedRows == nil {
				t.Fatal("missing independent ID/result contract")
			}
			if len(c.ExpectedRows) == 0 && c.Source != "GCX-NULL-01" {
				t.Fatal("unexpected empty oracle; these seeds must exercise each query")
			}
			statement, err := parser.Parse(c.SQL)
			if err != nil {
				t.Fatal(err)
			}
			if statement.Kind != parser.StatementSelect || len(statement.DMLScopes) != 0 || len(statement.QueryBlocks) != c.QueryBlocks {
				t.Fatalf("SELECT/query-block contract: kind=%s blocks=%d want=%d", statement.Kind, len(statement.QueryBlocks), c.QueryBlocks)
			}
			for _, cte := range statement.CTEDefinitions {
				if cte.Kind != parser.StatementSelect {
					t.Fatal("modifying CTE is not a SELECT workload")
				}
			}
			catalog := []parser.RelationMetadata{{OID: 101, NamespaceOID: 10, Schema: "public", Name: "pg_mig_users"}, {OID: 102, NamespaceOID: 10, Schema: "public", Name: "pg_mig_orders"}, {OID: 103, NamespaceOID: 10, Schema: "public", Name: "pg_mig_logs"}, {OID: 104, NamespaceOID: 10, Schema: "public", Name: "pg_mig_events"}}
			bound, err := parser.Bind(statement, catalog, []string{"public"})
			if err != nil {
				t.Fatal(err)
			}
			relations := []string{}
			for _, ref := range bound.Relations {
				if ref.IsCTE {
					if ref.OID != 0 {
						t.Fatal("CTE is not a physical relation")
					}
					continue
				}
				relations = append(relations, ref.Reference.Name.Value)
				if ref.OID < 101 || ref.OID > 104 || ref.NamespaceOID != 10 {
					t.Fatalf("binding lost physical catalog identity: %+v", ref)
				}
			}
			sort.Strings(relations)
			if !reflect.DeepEqual(relations, c.Relations) {
				t.Fatalf("physical occurrences=%v want %v", relations, c.Relations)
			}
			// Core window/set/CTE shape is compared with source SQL, independently of
			// the PostgreSQL result and the newly serialized expected AST counts.
			if strings.Contains(known[c.Source], "UNION") != statement.HasFeature(parser.FeatureSetOperation) {
				t.Fatal("source UNION lost")
			}
			if strings.HasPrefix(known[c.Source], "WITH") != statement.HasFeature(parser.FeatureCTE) {
				t.Fatal("source CTE lost")
			}
			if strings.Contains(known[c.Source], "OVER") {
				has := false
				for _, node := range c.NativeNodes {
					has = has || node == "WindowAgg"
				}
				if !has {
					t.Fatal("window requires a native WindowAgg oracle")
				}
			}
			if len(c.ExpectedRows) > 0 {
				columns := len(c.ExpectedRows[0])
				for _, row := range c.ExpectedRows {
					if len(row) != columns {
						t.Fatal("ragged independent result oracle")
					}
				}
			}
		})
	}
	for _, id := range []string{"GCX-DML-01", "GCX-DML-02"} {
		t.Run(id, func(t *testing.T) {
			statement, err := parser.Parse(known[id])
			var target *parser.SyntaxError
			if statement != nil || !errors.As(err, &target) {
				t.Fatalf("MySQL ordered/limited DML must be rejected, got %v", err)
			}
			seen[id] = true
		})
	}
	if len(seen) != len(known) {
		t.Fatalf("audited canonical IDs=%d want%d", len(seen), len(known))
	}
}

func TestCanonicalAssetsIndependent(t *testing.T) {
	first, second := CanonicalMigrationCases(), CanonicalMigrationCases()
	first[0].ExpectedRows[0][0] = "changed"
	first[0].SQL = "changed"
	if second[0].ExpectedRows[0][0] != "1" || second[0].SQL == "changed" {
		t.Fatal("shared mutable corpus result")
	}
	for _, statement := range CanonicalMigrationSetupSQL() {
		if (!strings.HasPrefix(statement, "CREATE TABLE ") && !strings.HasPrefix(statement, "INSERT INTO ")) || strings.Contains(statement, DiversityNull) {
			t.Fatalf("unexpected setup scope: %s", statement)
		}
	}
}
