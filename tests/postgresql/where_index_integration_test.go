//go:build postgresql_integration

package postgresql_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	pgtestenv "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestenv"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
)

func TestWhereIndexRulesOnRealPostgreSQL(t *testing.T) {
	const schema = "sql_gunyu_where_index"
	dsn, _ := pgtestenv.IntegrationDSN()
	if dsn == "" {
		t.Skipf("set %s to run WHERE index integration tests", pgtestenv.IntegrationDSNEnv)
	}
	if err := pgtestenv.ValidateMutationTarget(dsn, schema, pgtestenv.AllowRemoteDDL()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	database, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open test database failed")
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error("close test database failed")
		}
	})
	var version int
	if err := database.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&version); err != nil {
		t.Fatal("read test server version failed")
	}
	if err := pgtestenv.ValidateServerMajor(version / 10000); err != nil {
		t.Fatal(err)
	}
	// Refuse collisions; never remove objects owned by another run.
	if _, err := database.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal("create owned test schema failed; existing objects were not removed")
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		if _, err := database.ExecContext(cleanupCtx, `DROP SCHEMA `+schema+` CASCADE`); err != nil {
			t.Error("drop owned test schema failed")
		}
		auditCtx, auditCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer auditCancel()
		var remaining int
		if err := database.QueryRowContext(auditCtx, `SELECT count(*) FROM pg_catalog.pg_namespace WHERE nspname=$1`, schema).Scan(&remaining); err != nil {
			t.Error("audit owned schema failed")
		} else if remaining != 0 {
			t.Error("owned schema remains after cleanup")
		}
	})
	for _, table := range []string{"missing", "plain", "composite", "included", "expression", "partial"} {
		if _, err := database.ExecContext(ctx, `CREATE TABLE `+schema+`.`+table+` (id integer NOT NULL, tenant integer NOT NULL, payload integer)`); err != nil {
			t.Fatal("create test table failed")
		}
		if _, err := database.ExecContext(ctx, `INSERT INTO `+schema+`.`+table+` SELECT n, n % 2, n FROM generate_series(1,20) n`); err != nil {
			t.Fatal("insert controlled test rows failed")
		}
	}
	for _, ddl := range []string{
		`CREATE INDEX sql_gunyu_plain ON ` + schema + `.plain (id)`,
		`CREATE INDEX sql_gunyu_composite ON ` + schema + `.composite (tenant,id)`,
		`CREATE INDEX sql_gunyu_included ON ` + schema + `.included (tenant) INCLUDE (id)`,
		`CREATE INDEX sql_gunyu_expression ON ` + schema + `.expression ((abs(id)))`,
		`CREATE INDEX sql_gunyu_partial ON ` + schema + `.partial (id) WHERE id > 0`,
	} {
		if _, err := database.ExecContext(ctx, ddl); err != nil {
			t.Fatal("create test index failed")
		}
	}
	for _, table := range []string{"missing", "plain", "composite", "included", "expression", "partial"} {
		if _, err := database.ExecContext(ctx, `ANALYZE `+schema+`.`+table); err != nil {
			t.Fatal("analyze controlled test table failed")
		}
	}
	var oid uint32
	if err := database.QueryRowContext(ctx, `SELECT c.oid FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname='included'`, schema).Scan(&oid); err != nil {
		t.Fatal("resolve test table failed")
	}
	relations, err := pgdb.NewCollector(database).Collect(ctx, []uint32{oid}, pgdb.MetadataBase)
	if err != nil || len(relations) != 1 || len(relations[0].Indexes) != 1 {
		t.Fatal("collect real index catalog failed")
	}
	index := relations[0].Indexes[0]
	if !index.Valid || !index.Ready || !index.Live || index.AccessMethod != "btree" || len(index.KeyColumns) != 1 || index.KeyColumns[0] != "tenant" || len(index.IncludeColumns) != 1 || index.IncludeColumns[0] != "id" || len(index.OperatorClasses) != 1 || index.OperatorClasses[0] != "int4_ops" {
		t.Fatal("real key/include/operator-class contract mismatch")
	}
	agent, err := postgresql.NewAnalysisAgent(ctx, dsn, postgresql.WithLanguage("zh"))
	if err != nil {
		t.Fatal("create connected test agent failed")
	}
	t.Cleanup(agent.Close)
	for _, tc := range []struct {
		table, predicate, rule string
		source                 analysis.IssueSource
	}{
		{"missing", "id = 7", "PG.WHERE_COLUMN_WITHOUT_INDEX", analysis.IssueSourceCombined},
		{"included", "id = 7", "PG.WHERE_COLUMN_WITHOUT_INDEX", analysis.IssueSourceCombined},
		{"plain", "abs(id) = 7", "PG.PREDICATE_EXPRESSION", analysis.IssueSourceCombined},
		{"composite", "id = 7", "PG.COMPOSITE_INDEX_LEADING_COLUMN", analysis.IssueSourceCombined},
		{"plain", "id = 7", "", ""},
		{"partial", "id = 7", "", ""},
		{"composite", "tenant = 1 AND id = 7", "", ""},
		{"expression", "abs(id) = 7", "PG.PREDICATE_EXPRESSION", analysis.IssueSourceAST},
	} {
		t.Run(tc.table+tc.predicate, func(t *testing.T) {
			query := `SELECT payload FROM ` + schema + `.` + tc.table + ` WHERE ` + tc.predicate
			for _, language := range []string{"", "en", "zh-CN"} {
				result, err := agent.Analyze(ctx, query, analysis.WithLanguage(language))
				if err != nil {
					t.Fatal("connected WHERE index analysis failed")
				}
				count := 0
				for _, issue := range result.Issues {
					switch issue.Rule {
					case "PG.WHERE_COLUMN_WITHOUT_INDEX", "PG.COMPOSITE_INDEX_LEADING_COLUMN", "PG.PREDICATE_EXPRESSION":
					default:
						continue
					}
					count++
					if issue.Rule != tc.rule || issue.Source != tc.source || issue.Schema != schema || issue.Table != tc.table || issue.Column != "id" || issue.Clause != "WHERE" || issue.Location == nil {
						t.Fatal("connected rule semantic fields mismatch")
					}
					if language == "en" {
						if !strings.Contains(issue.Description.Text, "column") && !strings.Contains(issue.Description.Text, "Column") {
							t.Fatal("English override missing")
						}
					} else if !strings.Contains(issue.Description.Text, "列") {
						t.Fatal("Chinese request/agent language missing")
					}
					for _, suggestion := range issue.Suggestions {
						if suggestion.Action != nil {
							t.Fatal("diagnostic emitted executable action")
						}
					}
				}
				want := 1
				if tc.rule == "" {
					want = 0
				}
				if count != want {
					t.Fatalf("rule count=%d want=%d", count, want)
				}
			}
		})
	}
}
