package testkit

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// LegacyInventory is the maintained replacement index for old release cases.
type LegacyInventory struct {
	SchemaVersion int                      `json:"schema_version"`
	Cases         map[string]LegacyCaseRef `json:"cases"`
}

// LegacyCaseRef records where an old case now lives and whether it can execute.
type LegacyCaseRef struct {
	Destination string `json:"destination"`
	Source      string `json:"source"`
	SQL         string `json:"sql"`
	Executable  bool   `json:"executable"`
}

// ValidateLegacyInventory checks that every old release case has one current owner.
func ValidateLegacyInventory(root string) error {
	var inventory LegacyInventory
	if err := Read(root, "coverage/legacy-inventory.json", "coverage", &inventory); err != nil {
		return err
	}
	if inventory.SchemaVersion != 1 {
		return fmt.Errorf("unknown legacy inventory version")
	}
	ledger := map[string]legacyLedgerRow{}
	rows, err := readLegacyLedger(root)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if _, exists := ledger[row.ID]; exists {
			return fmt.Errorf("duplicate legacy ledger identity %s", row.ID)
		}
		ledger[row.ID] = row
	}
	if len(ledger) != len(inventory.Cases) {
		return fmt.Errorf("legacy inventory has %d cases, ledger has %d", len(inventory.Cases), len(ledger))
	}
	scenarios, err := loadLegacyScenarios(root)
	if err != nil {
		return err
	}
	for id, ref := range inventory.Cases {
		row, ok := ledger[id]
		if !ok || row.Destination != ref.Destination || row.Source != ref.Source {
			return fmt.Errorf("legacy case %s does not match the migration ledger", id)
		}
		if ref.Executable {
			scenario, ok := scenarios[ref.Destination]
			if !ok || scenario.Provenance.LegacyID != id || scenario.Input.SQL != ref.SQL || scenario.Input.Execution == "live" {
				return fmt.Errorf("executable legacy case %s is not owned by %s", id, ref.Destination)
			}
			continue
		}
		scenario, ok := scenarios[ref.Destination]
		if !ok || scenario.Provenance.LegacyID != id || scenario.Input.SQL != ref.SQL || scenario.Input.Execution != "live" {
			return fmt.Errorf("pending live case %s is not owned by %s", id, ref.Destination)
		}
	}
	return nil
}

type legacyLedgerRow struct {
	ID          string
	Destination string
	Source      string
}

func readLegacyLedger(root string) ([]legacyLedgerRow, error) {
	path := filepath.Clean(filepath.Join(root, "..", "..", "..", "docs", "changes", "offline-acceptance-consolidation", "MIGRATION-LEDGER.csv"))
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	records, err := csv.NewReader(bytes.NewReader(data)).ReadAll()
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, fmt.Errorf("empty migration ledger")
	}
	index := map[string]int{}
	for i, name := range records[0] {
		index[name] = i
	}
	for _, name := range []string{"legacy_id", "destination", "source"} {
		if _, ok := index[name]; !ok {
			return nil, fmt.Errorf("migration ledger lacks %s", name)
		}
	}
	rows := make([]legacyLedgerRow, 0, len(records)-1)
	for _, record := range records[1:] {
		rows = append(rows, legacyLedgerRow{ID: record[index["legacy_id"]], Destination: record[index["destination"]], Source: record[index["source"]]})
	}
	return rows, nil
}

func loadLegacyScenarios(root string) (map[string]Scenario, error) {
	result := map[string]Scenario{}
	for _, suite := range []string{"static", "dynamic", "live"} {
		loaded, err := Load(root, suite, "")
		if err != nil {
			return nil, err
		}
		for _, scenario := range loaded {
			if scenario.Provenance.LegacyID == "" {
				continue
			}
			result[scenario.ID] = scenario
		}
	}
	return result, nil
}

func encodeLegacyInventory(inventory LegacyInventory) ([]byte, error) {
	keys := make([]string, 0, len(inventory.Cases))
	for key := range inventory.Cases {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	ordered := map[string]LegacyCaseRef{}
	for _, key := range keys {
		ordered[key] = inventory.Cases[key]
	}
	inventory.Cases = ordered
	return json.MarshalIndent(inventory, "", "  ")
}
