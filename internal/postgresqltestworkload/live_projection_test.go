package postgresqltestworkload_test

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	workload "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestworkload"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/testkit"
)

func TestLiveProjectionPreservesRetainedAssertions(t *testing.T) {
	seen := map[string]bool{}
	for _, name := range []string{"rules", "indexes"} {
		path := filepath.Join("..", "..", "tests", "mysql", "testdata", "scenarios", "live", name+".json")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var source testkit.ScenarioGroup
		if err := testkit.Decode(raw, &source); err != nil {
			t.Fatal(err)
		}
		got, err := workload.ReadMySQLLiveScenarios(path)
		if err != nil || len(got) != len(source.Cases) {
			t.Fatalf("retained cases=%d error=%v", len(got), err)
		}
		for i, s := range source.Cases {
			var expected testkit.LiveContract
			if err := testkit.Decode(s.RetainedLiveContract, &expected); err != nil {
				t.Fatal(err)
			}
			c := got[i]
			if seen[c.ID] || c.ID != s.ID || c.LegacyID != s.Provenance.LegacyID || c.Input.SQL != s.Input.SQL || !reflect.DeepEqual(c.Tags, s.Tags) || c.Contract.Table != expected.ExpectedTable || !reflect.DeepEqual(c.Contract.Columns, expected.ExpectedColumns) || !reflect.DeepEqual(c.Contract.ExpectedRules, expected.ExpectedRules) || !reflect.DeepEqual(c.Contract.UnexpectedRules, expected.UnexpectedRules) || c.Contract.HistoricalReason != expected.HistoricalReason || c.Contract.HistoricalVerdict != expected.HistoricalVerdict || !reflect.DeepEqual(c.Contract.HistoricalActualRules, expected.HistoricalActualRules) {
				t.Fatalf("retained assertions lost for %s", s.ID)
			}
			seen[c.ID] = true
		}
		got[0].Tags[0] = "changed"
		again, err := workload.ReadMySQLLiveScenarios(path)
		if err != nil || reflect.DeepEqual(got[0].Tags, again[0].Tags) {
			t.Fatal("live reload leaked mutable source fields")
		}
	}
	if len(seen) != 142 {
		t.Fatalf("retained source IDs=%d want=142", len(seen))
	}
}
