package postgresqltestworkload

import (
	"fmt"
	"os"

	"github.com/mgtv-tech/sql-gunyu/tests/mysql/testkit"
)

// MySQLLiveScenario preserves a historical source contract before PostgreSQL
// SQL/native-plan adaptation. Historical observations are not current verdicts.
type MySQLLiveScenario struct {
	ID       string
	Input    struct{ SQL string }
	LegacyID string
	Tags     []string
	Contract struct {
		Table                          string
		Columns                        []string
		ExpectedRules, UnexpectedRules []string
		HistoricalVerdict              string
		HistoricalActualRules          []string
		HistoricalReason               string
	}
}

// ReadMySQLLiveScenarios loads the complete retained source assertions used by
// PostgreSQL migration executors. It neither rewrites SQL nor claims execution.
func ReadMySQLLiveScenarios(path string) ([]MySQLLiveScenario, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var group testkit.ScenarioGroup
	if err := testkit.Decode(raw, &group); err != nil {
		return nil, err
	}
	if group.SchemaVersion != 1 || len(group.Cases) == 0 {
		return nil, fmt.Errorf("invalid retained live scenario group")
	}
	result := make([]MySQLLiveScenario, 0, len(group.Cases))
	seen := map[string]bool{}
	for _, source := range group.Cases {
		if err := testkit.Validate(source); err != nil {
			return nil, err
		}
		if source.Input.Execution != "live" || seen[source.ID] {
			return nil, fmt.Errorf("duplicate or non-live source scenario")
		}
		seen[source.ID] = true
		var retained testkit.LiveContract
		if err := testkit.Decode(source.RetainedLiveContract, &retained); err != nil {
			return nil, err
		}
		item := MySQLLiveScenario{ID: source.ID, LegacyID: source.Provenance.LegacyID, Tags: append([]string(nil), source.Tags...)}
		item.Input.SQL = source.Input.SQL
		item.Contract.Table = retained.ExpectedTable
		item.Contract.Columns = retained.ExpectedColumns
		item.Contract.ExpectedRules = retained.ExpectedRules
		item.Contract.UnexpectedRules = retained.UnexpectedRules
		item.Contract.HistoricalVerdict = retained.HistoricalVerdict
		item.Contract.HistoricalActualRules = retained.HistoricalActualRules
		item.Contract.HistoricalReason = retained.HistoricalReason
		result = append(result, item)
	}
	return result, nil
}
