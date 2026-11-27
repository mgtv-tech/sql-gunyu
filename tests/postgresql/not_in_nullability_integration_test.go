//go:build postgresql_integration

package postgresql_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	pgtestenv "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestenv"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
)

func TestNotInNullabilityOnRealPostgreSQL(t *testing.T) {
	const schema = "sql_gunyu_not_in_nullability"
	dsn, _ := pgtestenv.IntegrationDSN()
	if dsn == "" {
		t.Skipf("set %s to run catalog nullability integration tests", pgtestenv.IntegrationDSNEnv)
	}
	if err := pgtestenv.ValidateMutationTarget(dsn, schema, pgtestenv.AllowRemoteDDL()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	database, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open PostgreSQL test database failed")
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error("close PostgreSQL test database failed")
		}
	})
	var version int
	if err := database.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&version); err != nil {
		t.Fatal("read PostgreSQL test version failed")
	}
	if err := pgtestenv.ValidateServerMajor(version / 10000); err != nil {
		t.Fatal(err)
	}
	// CREATE (without IF NOT EXISTS or pre-cleanup) fails if another run owns it.
	if _, err := database.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal("create owned test schema failed; no pre-existing objects were removed")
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
			t.Error("audit owned test schema failed")
		} else if remaining != 0 {
			t.Error("owned test schema remains after cleanup")
		}
	})
	for _, table := range []string{"accounts", "owners"} {
		if _, err := database.ExecContext(ctx, `CREATE TABLE `+schema+`.`+table+` (id integer PRIMARY KEY, other_id integer NOT NULL, nullable_id integer, checked_id integer CHECK (checked_id IS NOT NULL), "ID" integer NOT NULL)`); err != nil {
			t.Fatal("create nullability test table failed")
		}
		if _, err := database.ExecContext(ctx, `INSERT INTO `+schema+`.`+table+` (id, other_id, nullable_id, checked_id, "ID") VALUES (1,1,NULL,1,1),(2,2,2,2,2),(3,1,1,3,3)`); err != nil {
			t.Fatal("insert controlled nullability rows failed")
		}
	}
	var oid uint32
	if err := database.QueryRowContext(ctx, `SELECT c.oid FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname='owners'`, schema).Scan(&oid); err != nil {
		t.Fatal("resolve owned table failed")
	}
	relations, err := pgdb.NewCollector(database).Collect(ctx, []uint32{oid}, pgdb.MetadataBase)
	if err != nil {
		t.Fatal("collect test nullability failed")
	}
	if len(relations) != 1 || relations[0].OID != oid || relations[0].Schema != schema || relations[0].Name != "owners" {
		t.Fatal("catalog identity mismatch")
	}
	wantNullable := map[string]bool{"id": false, "other_id": false, "nullable_id": true, "checked_id": true, "ID": false}
	if len(relations[0].Columns) != len(wantNullable) {
		t.Fatal("incomplete catalog columns")
	}
	for _, column := range relations[0].Columns {
		want, ok := wantNullable[column.Name]
		if !ok || column.Nullable != want || column.AttributeNumber <= 0 {
			t.Fatal("catalog attnotnull mismatch")
		}
	}
	agent, err := postgresql.NewAnalysisAgent(ctx, dsn)
	if err != nil {
		t.Fatal("create connected analysis agent failed")
	}
	t.Cleanup(agent.Close)
	for _, tc := range []struct {
		name, predicate string
		want            bool
	}{
		{"primary key", `a.id NOT IN (SELECT o.id FROM $S.owners o)`, false},
		{"not null", `a.id NOT IN (SELECT o.other_id FROM $S.owners o)`, false},
		{"nullable", `a.id NOT IN (SELECT o.nullable_id FROM $S.owners o)`, true},
		{"quoted", `a.id NOT IN (SELECT o."ID" FROM $S.owners o)`, false},
		{"correlated", `a.id NOT IN (SELECT o.id FROM $S.owners o WHERE o.other_id=a.other_id)`, false},
		{"row nonnull", `(a.id,a.other_id) NOT IN (SELECT o.id,o.other_id FROM $S.owners o)`, false},
		{"row nullable", `(a.id,a.other_id) NOT IN (SELECT o.id,o.nullable_id FROM $S.owners o)`, true},
		{"union unproven", `a.id NOT IN (SELECT id FROM $S.owners UNION SELECT id FROM $S.accounts)`, true},
		{"outer join unproven", `a.id NOT IN (SELECT o.id FROM $S.accounts x LEFT JOIN $S.owners o ON x.id=o.id)`, true},
		{"check constraint unproven", `a.id NOT IN (SELECT o.checked_id FROM $S.owners o)`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := `SELECT a.id FROM ` + schema + `.accounts a WHERE ` + strings.ReplaceAll(tc.predicate, "$S", schema)
			for _, language := range []string{"en", "zh"} {
				result, err := agent.Analyze(ctx, query, analysis.WithLanguage(language))
				if err != nil {
					var structured *analysis.AnalysisError
					if errors.As(err, &structured) {
						t.Fatalf("connected analysis failed for %s: stage=%s code=%s cause_type=%T", tc.name, structured.Stage, structured.Code, structured.Cause)
					}
					t.Fatalf("connected analysis failed for %s", tc.name)
				}
				count := 0
				for _, issue := range result.Issues {
					if issue.Rule != "PG.NOT_IN_SUBQUERY_NULL_SEMANTICS" {
						continue
					}
					count++
					wantSchema, wantTable, wantColumn := "", "a", "id"
					if strings.HasPrefix(tc.predicate, "(") {
						wantSchema, wantTable, wantColumn = schema, "accounts", ""
					}
					if issue.Source != analysis.IssueSourceAST || issue.Category != "CORRECTNESS" || issue.Type != "NOT_IN_SUBQUERY_NULL_SEMANTICS" || issue.Severity != analysis.SeverityWarning || issue.Clause != "WHERE" || issue.Schema != wantSchema || issue.Table != wantTable || issue.Column != wantColumn || issue.Location == nil {
						t.Fatal("unstable NOT IN diagnostic fields")
					}
					if len(issue.Suggestions) != 1 || issue.Suggestions[0].Action != nil {
						t.Fatal("unexpected executable NOT IN action")
					}
					if (language == "zh" && !strings.Contains(issue.Description.Text, "子查询")) || (language == "en" && !strings.Contains(issue.Description.Text, "NULL-sensitive")) {
						t.Fatal("request language not applied")
					}
				}
				wantCount := 0
				if tc.want {
					wantCount = 1
				}
				if count != wantCount {
					t.Fatalf("diagnostic count=%d want=%d", count, wantCount)
				}
			}
		})
	}
}
