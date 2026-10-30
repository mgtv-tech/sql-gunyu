package main

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestCleanupFailsOnDropErrorEvenWhenAuditIsEmpty(t *testing.T) {
	for _, failDrop := range []bool{false, true} {
		t.Run(fmt.Sprintf("drop_failure_%t", failDrop), func(t *testing.T) {
			database, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
			if err != nil {
				t.Fatal(err)
			}
			defer database.Close()
			for i, table := range allTables {
				e := mock.ExpectExec(fmt.Sprintf("DROP TABLE IF EXISTS `%s`.`%s`", TargetDatabase, table))
				if failDrop && i == 0 {
					e.WillReturnError(errors.New("synthetic cleanup failure"))
				} else {
					e.WillReturnResult(sqlmock.NewResult(0, 0))
				}
			}
			mock.ExpectQuery("SELECT table_name FROM information_schema.tables WHERE table_schema = ? ORDER BY table_name").WithArgs(TargetDatabase).WillReturnRows(sqlmock.NewRows([]string{"table_name"}))
			err = CleanupDatasets(database)
			if (err != nil) != failDrop {
				t.Fatalf("cleanup error=%v, want failure=%t", err, failDrop)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLiveOutcomeNeverReportsUnconditionalSuccess(t *testing.T) {
	for _, verdict := range []string{"FAIL", "GAP", "BLOCKED", "", "unknown"} {
		t.Run(verdict, func(t *testing.T) {
			records := []CaseRecord{{ID: "case", Verdict: verdict}}
			if liveExitCode(records, true) != 1 {
				t.Fatal("nonpassing result returned success")
			}
			notes := liveNotes(records, true, 0, 0, math.NaN())
			if !strings.Contains(notes, "exit code: 1") || !strings.Contains(notes, "NOT ESTABLISHED") || strings.Contains(notes, "NaN") {
				t.Fatalf("misleading notes: %s", notes)
			}
		})
	}
	pass := []CaseRecord{{ID: "case", Verdict: "PASS"}}
	if liveExitCode(pass, true) != 0 {
		t.Fatal("all-pass case gate failed")
	}
	if liveExitCode(nil, true) == 0 || liveExitCode(pass, false) == 0 || liveExitCode(append(pass, pass[0]), true) == 0 {
		t.Fatal("empty, uncleaned, or duplicate evidence passed")
	}
}

func TestLiveTargetRequiresExplicitAuthorizationAndExactDisposableDatabase(t *testing.T) {
	local := "tester@tcp(127.0.0.1:3306)/" + TargetDatabase
	if err := validateLiveTarget(local, "true", false); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ dsn, authorization string }{
		{local, ""}, {"", "true"}, {"tester@tcp(127.0.0.1:3306)/other_test", "true"},
		{"tester@tcp(database.invalid:3306)/" + TargetDatabase, "true"},
	} {
		if err := validateLiveTarget(tc.dsn, tc.authorization, false); err == nil {
			t.Fatal("unsafe or implicit target accepted")
		}
	}
}

func TestLiveCommandRejectsMissingDSNBeforeOpeningDatabase(t *testing.T) {
	t.Setenv("SQL_GUNYU_MYSQL_TEST_DSN", "")
	t.Setenv("SQL_GUNYU_MYSQL_LIVE_AUTHORIZED", "")
	if runLive() != 1 {
		t.Fatal("missing live configuration returned success")
	}
}
