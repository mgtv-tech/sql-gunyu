//go:build postgresql_integration

package postgresql

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/stdlib"
	pgtestenv "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestenv"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	pgexplain "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
)

// migrationQueryTrace retains categories only. Authentication, bind values,
// result rows and full query strings are discarded at the writer boundary.
// Count Execute (not just Parse) so prepared-statement reuse cannot hide a
// repeated EXPLAIN. pgproto3 writes one complete trace frame per Write call.
type migrationQueryTrace struct {
	mu              sync.Mutex
	expectedExplain string
	statements      map[string]string
	portals         map[string]string
	executions      []string
}

func (trace *migrationQueryTrace) Write(frame []byte) (int, error) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	fields := strings.SplitN(string(frame), "\t", 4)
	if len(fields) < 4 || fields[0] != "F" {
		return len(frame), nil
	}
	if trace.statements == nil {
		trace.statements = map[string]string{}
		trace.portals = map[string]string{}
	}
	body := fields[3]
	switch fields[1] {
	case "Parse":
		name, query, ok := migrationTraceQuotedToken(body)
		if ok {
			trace.statements[name] = trace.classify(query)
		}
	case "Bind":
		portal, rest, ok := migrationTraceQuotedToken(body)
		if ok {
			if statement, _, ok := migrationTraceQuotedToken(rest); ok {
				kind, observed := trace.statements[statement]
				if !observed {
					kind = "UNOBSERVED_PREPARED"
				}
				trace.portals[portal] = kind
			}
		}
	case "Execute":
		portal, _, ok := migrationTraceQuotedToken(body)
		if ok {
			trace.executions = append(trace.executions, trace.portals[portal])
		}
	case "Query":
		trace.executions = append(trace.executions, trace.classify(body))
	}
	return len(frame), nil
}

func migrationTraceQuotedToken(text string) (string, string, bool) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, `"`) {
		return "", "", false
	}
	end := strings.IndexByte(text[1:], '"')
	if end < 0 {
		return "", "", false
	}
	return text[1 : 1+end], text[2+end:], true
}

func (trace *migrationQueryTrace) classify(query string) string {
	switch {
	case strings.Contains(query, trace.expectedExplain):
		return "EXPLAIN"
	case strings.Contains(strings.ToUpper(query), "EXPLAIN "):
		return "UNEXPECTED_EXPLAIN"
	case strings.Contains(query, "SELECT c.oid, n.oid, n.nspname, c.relname, c.relkind,"):
		return "RELATIONS"
	case strings.Contains(query, "SELECT a.attrelid, a.attnum, a.attname, a.atttypid, t.typname,"):
		return "COLUMNS"
	case strings.Contains(query, "SELECT s.schemaname, s.tablename, s.attname, s.inherited, s.null_frac,"):
		return "STATISTICS"
	case strings.Contains(query, "current_setting('server_version_num')") && strings.Contains(query, "FROM pg_catalog.pg_database AS d") && strings.Contains(query, "JOIN pg_catalog.pg_roles AS r"):
		return "PLANNING_IDENTITY"
	case strings.Contains(strings.ToLower(query), "version()") || strings.Contains(strings.ToLower(query), "server_version"):
		return "VERSION_QUERY"
	default:
		return "OTHER"
	}
}

func (trace *migrationQueryTrace) snapshot() []string {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return append([]string(nil), trace.executions...)
}

func TestQueryTraceCountsPreparedExecutions(t *testing.T) {
	trace := &migrationQueryTrace{expectedExplain: "EXPLAIN safe query"}
	for _, frame := range []string{
		"F\tParse\t40\t \"statement\" \"EXPLAIN safe query\" 0\n",
		"F\tBind\t20\t \"\" \"statement\" 0 1 'private bind value'\n",
		"F\tExecute\t9\t \"\" 0\n",
		"B\tDataRow\t20\t 1 10 'private sample'\n",
		"F\tBind\t20\t \"\" \"statement\" 0 1 'second private value'\n",
		"F\tExecute\t9\t \"\" 0\n",
	} {
		if _, err := trace.Write([]byte(frame)); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(trace.snapshot(), []string{"EXPLAIN", "EXPLAIN"}) {
		t.Fatalf("executions=%v", trace.snapshot())
	}
	if trace.statements["statement"] != "EXPLAIN" || len(trace.portals) != 1 {
		t.Fatal("trace retained unexpected payload")
	}
	for _, query := range []string{"SELECT version()", "SHOW server_version", "SELECT current_setting('server_version_num')"} {
		if got := trace.classify(query); got != "VERSION_QUERY" {
			t.Fatalf("dedicated version query classified as %s", got)
		}
	}
	if got := trace.classify("SELECT current_setting('server_version_num'), current_setting('server_version'), d.oid, r.oid FROM pg_catalog.pg_database AS d JOIN pg_catalog.pg_roles AS r ON r.rolname=current_user"); got != "PLANNING_IDENTITY" {
		t.Fatalf("combined identity query classified as %s", got)
	}
}

func TestQueryTraceUsesActualFrontendFrames(t *testing.T) {
	trace := &migrationQueryTrace{expectedExplain: "EXPLAIN safe query"}
	frontend := pgproto3.NewFrontend(strings.NewReader(""), io.Discard)
	// Initial connection setup can prepare a query before tracing is enabled.
	// Its later Execute must be visible as an unobserved statement, never an
	// empty category that lets the version/query budget pass accidentally.
	frontend.SendParse(&pgproto3.Parse{Name: "initially_prepared", Query: "SELECT version()"})
	frontend.Trace(trace, pgproto3.TracerOptions{SuppressTimestamps: true, RegressMode: true})
	frontend.SendBind(&pgproto3.Bind{PreparedStatement: "initially_prepared"})
	frontend.SendExecute(&pgproto3.Execute{})
	const planning = "SELECT\n current_setting('server_version_num'), current_setting('server_version'), d.oid, r.oid\nFROM pg_catalog.pg_database AS d\nJOIN pg_catalog.pg_roles AS r ON r.rolname=current_user"
	frontend.SendParse(&pgproto3.Parse{Name: "planning", Query: planning})
	for i := 0; i < 2; i++ {
		frontend.SendBind(&pgproto3.Bind{PreparedStatement: "planning"})
		frontend.SendExecute(&pgproto3.Execute{})
	}
	frontend.SendQuery(&pgproto3.Query{String: "SHOW server_version"})
	if err := frontend.Flush(); err != nil {
		t.Fatal(err)
	}
	if got, want := trace.snapshot(), []string{"UNOBSERVED_PREPARED", "PLANNING_IDENTITY", "PLANNING_IDENTITY", "VERSION_QUERY"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("actual frontend categories=%v want=%v", got, want)
	}
}

func TestConnectedPipelineExplainsOnce(t *testing.T) {
	const schema = "sql_gunyu_pipeline_trace"
	dsn, _ := pgtestenv.IntegrationDSN()
	if dsn == "" {
		t.Skipf("set %s for connected pipeline trace", pgtestenv.IntegrationDSNEnv)
	}
	if err := pgtestenv.ValidateMutationTarget(dsn, schema, pgtestenv.AllowRemoteDDL()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	database, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Errorf("close setup database: %v", err)
		}
	})
	var version, existing int
	if err := database.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::integer,(SELECT count(*) FROM pg_catalog.pg_namespace WHERE nspname=$1)`, schema).Scan(&version, &existing); err != nil {
		t.Fatal(err)
	}
	if err := pgtestenv.ValidateServerMajor(version / 10000); err != nil {
		t.Fatal(err)
	}
	if existing != 0 {
		t.Fatal("refusing to reuse an existing pipeline trace schema")
	}
	if _, err := database.ExecContext(ctx, `CREATE SCHEMA "sql_gunyu_pipeline_trace"`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		if _, err := database.ExecContext(cleanup, `DROP SCHEMA "sql_gunyu_pipeline_trace" CASCADE`); err != nil {
			t.Errorf("drop owned trace schema: %v", err)
		}
		audit, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Errorf("open independent cleanup audit: %v", err)
			return
		}
		defer func() {
			if err := audit.Close(); err != nil {
				t.Errorf("close independent audit: %v", err)
			}
		}()
		var left int
		if err := audit.QueryRowContext(cleanup, `SELECT count(*) FROM pg_catalog.pg_namespace WHERE nspname=$1`, schema).Scan(&left); err != nil {
			t.Errorf("audit trace schema cleanup: %v", err)
		} else if left != 0 {
			t.Errorf("trace schema remains: %d", left)
		}
	})
	for _, sqlText := range []string{
		`CREATE TABLE "sql_gunyu_pipeline_trace"."items" (id bigint NOT NULL, payload text NOT NULL)`,
		`INSERT INTO "sql_gunyu_pipeline_trace"."items" SELECT g, repeat('x',32) FROM generate_series(1,10000) g`,
		`ANALYZE "sql_gunyu_pipeline_trace"."items"`,
	} {
		if _, err := database.ExecContext(ctx, sqlText); err != nil {
			t.Fatal(err)
		}
	}
	metadataPolicy := pgdb.DefaultMetadataCacheConfig()
	metadataPolicy.SweepInterval = 0
	agent, err := NewAnalysisAgent(ctx, dsn, WithAgentConfig(testAgentConfigWithOptimization(HypoPGDisabled)), WithMetadataCacheConfig(metadataPolicy))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	if err := agent.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	// RegisterConnConfig applies only to sql.Open. The product owns pgx.ParseConfig
	// and stdlib.OpenDB, so observe the existing real connection via its public
	// frontend trace API, without introducing a product connection-injection API.
	pool := agent.store.SQLDB()
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(1)
	query := `SELECT * FROM "sql_gunyu_pipeline_trace"."items" WHERE id=4242`
	trace := &migrationQueryTrace{expectedExplain: pgexplain.ExplainPrefix + query}
	preparedCacheReset := false
	setTrace := func(enable bool) error {
		connection, err := pool.Conn(ctx)
		if err != nil {
			return err
		}
		defer connection.Close()
		return connection.Raw(func(raw any) error {
			connection, ok := raw.(*stdlib.Conn)
			if !ok {
				return fmt.Errorf("unexpected SQL driver connection %T", raw)
			}
			if enable {
				if !preparedCacheReset {
					// Initialization already prepared the identity queries. Reset
					// this owned connection once, before observation, so every
					// subsequent cached Execute has an observed Parse category.
					if err := connection.Conn().DeallocateAll(ctx); err != nil {
						return fmt.Errorf("reset owned connection statement cache: %w", err)
					}
					preparedCacheReset = true
				}
				connection.Conn().PgConn().Frontend().Trace(trace, pgproto3.TracerOptions{SuppressTimestamps: true, RegressMode: true})
			} else {
				connection.Conn().PgConn().Frontend().Untrace()
			}
			return nil
		})
	}
	observedVersion := agent.ServerVersion()
	var report *analysis.AnalyzeResult
	for request := 1; request <= 3; request++ {
		if request == 3 {
			agent.InvalidateTableCacheAll(schema, "items")
		}
		start := len(trace.snapshot())
		if err := setTrace(true); err != nil {
			t.Fatal(err)
		}
		report, err = agent.Analyze(ctx, query, analysis.WithLanguage("en"))
		if stopErr := setTrace(false); stopErr != nil {
			t.Fatalf("disable query trace: %v", stopErr)
		}
		if err != nil {
			t.Fatal(err)
		}
		executions := trace.snapshot()[start:]
		positions := map[string]int{}
		counts := map[string]int{}
		for i, kind := range executions {
			counts[kind]++
			if _, ok := positions[kind]; !ok {
				positions[kind] = i
			}
		}
		for _, kind := range []string{"RELATIONS", "COLUMNS", "STATISTICS", "EXPLAIN"} {
			want := 1
			if request == 2 && kind != "EXPLAIN" {
				want = 0
			}
			if counts[kind] != want {
				t.Fatalf("request %d query category %s count=%d; categories=%v", request, kind, counts[kind], executions)
			}
		}
		if counts["UNEXPECTED_EXPLAIN"] != 0 || request != 2 && !(positions["RELATIONS"] < positions["COLUMNS"] && positions["COLUMNS"] < positions["STATISTICS"] && positions["STATISTICS"] < positions["EXPLAIN"]) {
			t.Fatalf("request %d pipeline order=%v", request, executions)
		}
		// PostgreSQL revalidates the full identity before/after analysis and
		// before EXPLAIN. Version retrieval must remain part of those existing
		// captures rather than adding a dedicated round trip for each request.
		if counts["PLANNING_IDENTITY"] != 3 || counts["VERSION_QUERY"] != 0 || counts["UNOBSERVED_PREPARED"] != 0 || counts[""] != 0 {
			t.Fatalf("request %d version/identity query budget=%v", request, counts)
		}
		if report.Context.EngineVersion != observedVersion.Raw || report.Context.Profile.Major != observedVersion.Major || agent.ServerVersion() != observedVersion {
			t.Fatalf("request %d changed observed version: %+v", request, report.Context)
		}
	}
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(report.Tables) != 1 || report.Tables[0].Identity.Schema != schema || report.Tables[0].Identity.Name != "items" || len(report.Tables[0].Structure.Columns) != 2 || report.Tables[0].Statistics.EstimatedRows.Value == nil || *report.Tables[0].Statistics.EstimatedRows.Value != 10000 {
		t.Fatal("catalog snapshot lost seeded relation semantics")
	}
	static := false
	for _, issue := range report.Issues {
		if issue.Rule == "PG.SELECT_STAR" && issue.Source == analysis.IssueSourceAST {
			static = true
		}
	}
	if !static {
		t.Fatal("connected pipeline lost static SELECT_STAR diagnosis")
	}
	found := false
	for _, candidate := range report.Assessment.Candidates {
		for _, action := range candidate.Actions {
			if action.Index != nil && action.Target.TableID == report.Tables[0].ID && len(action.Index.Keys) == 1 && action.Index.Keys[0].Column == "id" {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("native evidence did not reach the bound id index candidate")
	}
	if report.Assessment.NativePlan == nil || len(report.Assessment.Evaluations) != 0 || report.Execution.Stages[5].ReasonCode != "HYPOPG_DISABLED" {
		t.Fatal("default analysis lost native evidence or evaluated what-if while HypoPG was disabled")
	}
	var indexes int
	if err := database.QueryRowContext(ctx, `SELECT count(*) FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relkind IN ('i','I')`, schema).Scan(&indexes); err != nil {
		t.Fatal(err)
	}
	if indexes != 0 {
		t.Fatal("ordinary analysis executed candidate DDL")
	}
}
