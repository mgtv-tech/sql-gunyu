package main

import (
	"fmt"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/tests/mysql/testkit"
)

// DynamicRuleCase is the live-runner view of one ported dynamic rule scenario.
type DynamicRuleCase struct {
	ID              string   `json:"id"`
	Rule            string   `json:"rule"`
	Shape           string   `json:"shape"`
	SQL             string   `json:"sql"`
	ExpectedRules   []string `json:"expected_rules"`
	UnexpectedRules []string `json:"unexpected_rules"`
	Dimensions      string   `json:"dimensions"`
	Reason          string   `json:"reason"`
	IsGAP           bool     `json:"is_gap"`
}

// ExpectedIndexEntry is the live-runner view of one ported index scenario.
type ExpectedIndexEntry struct {
	ID               string   `json:"id"`
	SQL              string   `json:"sql"`
	PrimaryDimension string   `json:"primary_dimension"`
	Dimensions       string   `json:"dimensions"`
	ExpectedTable    string   `json:"expected_table"`
	ExpectedColumns  []string `json:"expected_columns"`
	ExpectedReason   string   `json:"expected_reason"`
	ExpectDDL        bool     `json:"expect_ddl"`
	IsComplex        bool     `json:"is_complex"`
}

// gapRuleFamilies were historical known gaps. The JSON scenarios retain the rule
// name, and the live runner must keep recording them as gaps instead of passes.
var gapRuleFamilies = map[string]bool{
	"table_index.implicit_conversion": true,
	"sort_group.filesort":             true,
	"sort_group.temp_table":           true,
	"subquery.materialize":            true,
	"subquery.to_join":                true,
}

// loadPortedLiveCases reads the replacement scenarios. It does not execute SQL.
func loadPortedLiveCases() ([]DynamicRuleCase, []ExpectedIndexEntry, error) {
	scenarios, err := testkit.Load(testkit.Root(), "live", "")
	if err != nil {
		return nil, nil, err
	}
	var rules []DynamicRuleCase
	var indexes []ExpectedIndexEntry
	for _, scenario := range scenarios {
		var contract testkit.LiveContract
		if err := testkit.Decode(scenario.RetainedLiveContract, &contract); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", scenario.ID, err)
		}
		id := scenario.Provenance.LegacyID
		switch {
		case strings.HasPrefix(id, "P3-RULE-"):
			if len(scenario.Tags) < 2 || scenario.Tags[1] == "" || scenario.Input.SQL == "" {
				return nil, nil, fmt.Errorf("%s: rule scenario is incomplete", id)
			}
			rules = append(rules, DynamicRuleCase{
				ID:              id,
				Rule:            scenario.Tags[1],
				Shape:           ruleShape(id),
				SQL:             scenario.Input.SQL,
				ExpectedRules:   contract.ExpectedRules,
				UnexpectedRules: contract.UnexpectedRules,
				Reason:          contract.HistoricalReason,
				IsGAP:           gapRuleFamilies[scenario.Tags[1]],
			})
		case strings.HasPrefix(id, "P3-IDX-"):
			if scenario.Input.SQL == "" {
				return nil, nil, fmt.Errorf("%s: index scenario is incomplete", id)
			}
			dimensions := ""
			if strings.Contains(id, "-stale-") {
				dimensions = "DATA-stale"
			}
			indexes = append(indexes, ExpectedIndexEntry{
				ID:              id,
				SQL:             scenario.Input.SQL,
				Dimensions:      dimensions,
				ExpectedTable:   contract.ExpectedTable,
				ExpectedColumns: contract.ExpectedColumns,
				ExpectedReason:  contract.HistoricalReason,
				ExpectDDL:       len(contract.ExpectedColumns) > 0,
			})
		default:
			return nil, nil, fmt.Errorf("unexpected live scenario %s", id)
		}
	}
	sort.Slice(rules, func(i, j int) bool { return rules[i].ID < rules[j].ID })
	sort.Slice(indexes, func(i, j int) bool { return indexes[i].ID < indexes[j].ID })
	if len(rules) != 90 || len(indexes) != 52 {
		return nil, nil, fmt.Errorf("ported live cases = %d rules and %d indexes", len(rules), len(indexes))
	}
	return rules, indexes, nil
}

func ruleShape(id string) string {
	for _, shape := range []string{"complex1", "complex2", "boundary", "minimal", "negative"} {
		if strings.HasSuffix(id, "-"+shape) {
			return shape
		}
	}
	return ""
}
