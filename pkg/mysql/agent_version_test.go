package mysql

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

func TestAgentDBContextUsesObservedServerVersion(t *testing.T) {
	for _, raw := range []string{"5.6.51", "5.7.44", "8.0.36", "8.4.0", "10.5.28-MariaDB", "10.6.18-MariaDB"} {
		t.Run(raw, func(t *testing.T) {
			a, mock := newMockConnectedAgent(t, "demo")
			a.opts.charset, a.opts.collation = "utf8mb4", "utf8mb4_bin"
			want := util.ParseVersion(raw)
			a.server = analysis.ServerVersion{Raw: raw, Major: want.Major, Minor: want.Minor, Num: want.Major*10000 + want.Minor*100 + want.Patch}
			req, err := a.prepareRequest()
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				dbCtx, err := a.newDBContext(context.Background(), a.db, req)
				if err != nil {
					t.Fatal(err)
				}
				if dbCtx.Version != want {
					t.Fatalf("request version = %+v, want observed %+v", dbCtx.Version, want)
				}
				dbCtx.Version.Major = 0
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUnifiedContinuationUsesInitializedServerVersion(t *testing.T) {
	for _, test := range []struct {
		version   string
		wantIssue bool
	}{
		{version: "5.7.44", wantIssue: true},
		{version: "8.0.36"},
		{version: "8.4.0"},
	} {
		t.Run(test.version, func(t *testing.T) {
			var versionQueries atomic.Int32
			pool, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherFunc(func(expected, actual string) error {
				if strings.TrimSpace(actual) == "SELECT VERSION()" {
					versionQueries.Add(1)
					return fmt.Errorf("version must not be queried again")
				}
				return sqlmock.QueryMatcherEqual.Match(expected, actual)
			})))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = pool.Close() })
			conn, err := gorm.Open(gormmysql.New(gormmysql.Config{Conn: pool, SkipInitializeWithVersion: true}), &gorm.Config{DisableAutomaticPing: true, Logger: logger.Discard})
			if err != nil {
				t.Fatal(err)
			}
			a, err := NewAgent(context.Background(), "", WithSchema("demo"))
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			a.opts.charset, a.opts.collation = "utf8mb4", "utf8mb4_bin"
			version := util.ParseVersion(test.version)
			a.openResources = func(context.Context, string) (*onlineResources, error) {
				return &onlineResources{db: conn, canonicalizer: relation.MustCanonicalizer(1), server: analysis.ServerVersion{Raw: test.version, Major: version.Major, Minor: version.Minor}}, nil
			}
			const sql = "SELECT 1 AS a, 2 AS b ORDER BY a ASC, b DESC"
			for request := 0; request < 2; request++ {
				mock.ExpectExec("USE `demo`").WillReturnResult(sqlmock.NewResult(0, 0))
				mock.ExpectQuery("EXPLAIN " + sql).WillReturnRows(sqlmock.NewRows([]string{"id", "select_type", "Extra"}).AddRow(1, "SIMPLE", "No tables used"))
				mock.ExpectQuery("EXPLAIN FORMAT=JSON " + sql).WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow(`{"query_block":{"select_id":1,"message":"No tables used"}}`))
				result, err := a.Analyze(context.Background(), sql, WithRequestRuleSet(&optimizer.RuleSet{Name: "version-check", Rules: []string{"groupby_orderby.orderby_mixed_asc_desc"}}))
				if err != nil {
					t.Fatal(err)
				}
				if err := result.ValidateResult(); err != nil {
					t.Fatal(err)
				}
				if got := findIssueByType(result, optimizer.IssueOrderByMixedAscDesc) != nil; got != test.wantIssue {
					t.Errorf("request %d: mixed-direction issue = %t, want %t for %s", request, got, test.wantIssue, test.version)
				}
				if result.Context.EngineVersion != test.version {
					t.Errorf("reported version = %q, want %q", result.Context.EngineVersion, test.version)
				}
			}
			if got := versionQueries.Load(); got != 0 {
				t.Errorf("continuation issued %d redundant version queries", got)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
