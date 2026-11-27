package main

import (
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/testkit"
	"reflect"
	"testing"
)

func TestPortedLiveCasesReplaceEmbeddedTables(t *testing.T) {
	rules, indexes, err := loadPortedLiveCases()
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 90 || len(indexes) != 52 {
		t.Fatalf("cases = %d rules and %d indexes", len(rules), len(indexes))
	}

	seen := map[string]bool{}
	gaps := 0
	for _, tc := range rules {
		if seen[tc.ID] || tc.SQL == "" || tc.Rule == "" || tc.Shape == "" {
			t.Fatalf("incomplete rule case %+v", tc)
		}
		seen[tc.ID] = true
		if tc.IsGAP {
			gaps++
		}
	}
	if gaps != 25 {
		t.Fatalf("gap cases = %d, want 25", gaps)
	}

	noDDL := 0
	stale := 0
	for _, tc := range indexes {
		if seen[tc.ID] || tc.SQL == "" || tc.ExpectedTable == "" {
			t.Fatalf("incomplete index case %+v", tc)
		}
		seen[tc.ID] = true
		if !tc.ExpectDDL {
			if len(tc.ExpectedColumns) != 0 {
				t.Fatalf("%s has columns but does not expect DDL", tc.ID)
			}
			noDDL++
		}
		if tc.Dimensions == "DATA-stale" {
			stale++
		}
	}
	if noDDL != 7 || stale != 3 {
		t.Fatalf("index guards = %d without DDL and %d stale, want 7 and 3", noDDL, stale)
	}

	var fullScan DynamicRuleCase
	for _, tc := range rules {
		if tc.ID == "P3-RULE-table_index-full_scan-minimal" {
			fullScan = tc
		}
	}
	if fullScan.SQL != "SELECT id FROM orders WHERE customer_id = 42" || fullScan.IsGAP || len(fullScan.ExpectedRules) != 1 {
		t.Fatalf("full scan case was not preserved: %+v", fullScan)
	}
}

func TestLiveProjectionPreservesEveryRetainedAssertion(t *testing.T) {
	scenarios, err := testkit.Load(testkit.Root(), "live", "")
	if err != nil {
		t.Fatal(err)
	}
	rules, indexes, err := loadPortedLiveCases()
	if err != nil {
		t.Fatal(err)
	}
	byRule := map[string]DynamicRuleCase{}
	byIndex := map[string]ExpectedIndexEntry{}
	for _, c := range rules {
		byRule[c.ID] = c
	}
	for _, c := range indexes {
		byIndex[c.ID] = c
	}
	for _, s := range scenarios {
		t.Run(s.Provenance.LegacyID, func(t *testing.T) {
			var expected testkit.LiveContract
			if err := testkit.Decode(s.RetainedLiveContract, &expected); err != nil {
				t.Fatal(err)
			}
			if c, ok := byRule[s.Provenance.LegacyID]; ok {
				if c.SQL != s.Input.SQL || c.Rule != s.Tags[1] || !reflect.DeepEqual(c.ExpectedRules, expected.ExpectedRules) || !reflect.DeepEqual(c.UnexpectedRules, expected.UnexpectedRules) || c.Reason != expected.HistoricalReason {
					t.Fatal("live rule projection lost a retained assertion")
				}
			} else if c, ok := byIndex[s.Provenance.LegacyID]; ok {
				if c.SQL != s.Input.SQL || c.ExpectedTable != expected.ExpectedTable || !reflect.DeepEqual(c.ExpectedColumns, expected.ExpectedColumns) || c.ExpectedReason != expected.HistoricalReason || c.ExpectDDL != (len(expected.ExpectedColumns) > 0) {
					t.Fatal("live index projection lost a retained assertion")
				}
			} else {
				t.Fatal("retained contract has no live executor owner")
			}
		})
	}
}
