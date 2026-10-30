package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestReplayFailureDoesNotMasqueradeAsMissingFixture(t *testing.T) {
	const probe = "SQL_GUNYU_TEST_REPLAY_FAILURE_PROBE"
	if os.Getenv(probe) == "1" {
		fixture, err := loadReplayFixture("../workloads/fixtures/mysql-8.0.45/GC-S1-01.json")
		if err != nil {
			t.Fatal(err)
		}
		fixture.Expected.InternalBeforeCost *= 2
		directory := filepath.Join(t.TempDir(), "mysql-8.0.45")
		if err := writeReplayFixture(directory, fixture); err != nil {
			t.Fatal(err)
		}
		runRecordedReplayFixtures(t, []benchCase{fixture.Case}, []string{filepath.Join(directory, fixture.Case.ID+".json")})
		return
	}
	command := exec.Command(os.Args[0], "-test.run=^TestReplayFailureDoesNotMasqueradeAsMissingFixture$", "-test.count=1")
	command.Env = append(os.Environ(), probe+"=1")
	output, err := command.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "baseline model cost drift") {
		t.Fatalf("perturbed product output must fail the child run: err=%v output=%s", err, output)
	}
	if strings.Contains(string(output), "has no recorded replay fixture") {
		t.Fatalf("an executed fixture must not be reported as missing: %s", output)
	}
}

func TestRecordedReplaySelectionPreservesInventory(t *testing.T) {
	command := exec.Command(os.Args[0], "-test.run=^TestRecordedReplayFixtures$/^GC-S1-01.json$", "-test.count=1")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("selecting one passing case must retain the full fixture inventory: %v: %s", err, output)
	}
}
