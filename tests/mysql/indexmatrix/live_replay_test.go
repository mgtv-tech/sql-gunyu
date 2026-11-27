//go:build liveix

package indexmatrix

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql"
)

// TestLiveIndexReplay reloads the 18 cases from the 2026-11-17 live report and
// measures them again on a local disposable schema. It is opt-in (build tag
// liveix) and never runs from ordinary go test.
func TestLiveIndexReplay(t *testing.T) {
	dsn := os.Getenv("SQL_GUNYU_MYSQL_TEST_DSN")
	if dsn == "" {
		t.Fatal("set SQL_GUNYU_MYSQL_TEST_DSN to the local disposable MySQL")
	}
	if !strings.Contains(dsn, "@tcp(127.0.0.1:") && !strings.Contains(dsn, "@tcp(localhost:") {
		t.Fatal("refusing a non-loopback DSN")
	}
	outDir := os.Getenv("LIVE_REPLAY_OUT")
	if outDir == "" {
		outDir = filepath.Join("..", "workloads", "results", "live-index-20261118", "replay")
	}
	if !filepath.IsAbs(outDir) {
		wd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		outDir = filepath.Join(wd, outDir)
	}
	prevDir := filepath.Join("..", "workloads", "results", "live-index-20261117", "replay", "cases")
	if !filepath.IsAbs(prevDir) {
		wd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		prevDir = filepath.Join(wd, prevDir)
	}

	admin, err := sql.Open("mysql", dsnWithDB(dsn, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	admin.SetMaxOpenConns(2)
	ctx := context.Background()
	var version string
	if err := admin.QueryRowContext(ctx, "SELECT VERSION()").Scan(&version); err != nil {
		t.Fatalf("connect: %v", err)
	}
	expectedVersion := os.Getenv("SQL_GUNYU_LIVEIX_EXPECT_VERSION")
	if expectedVersion == "" {
		expectedVersion = "8.0.36"
	}
	if os.Getenv("SQL_GUNYU_LIVEIX_ALLOW_ANY_VERSION") != "1" && !strings.Contains(version, expectedVersion) {
		t.Fatalf("expected MySQL %s, got %s (set SQL_GUNYU_LIVEIX_EXPECT_VERSION or SQL_GUNYU_LIVEIX_ALLOW_ANY_VERSION=1 to override)", expectedVersion, version)
	}

	var created []string
	t.Cleanup(func() {
		dropSchemas(admin, created)
	})

	scenarios := map[string]Scenario{}
	for _, s := range append(Cases(), reviewCases()...) {
		scenarios[s.ID] = s
	}
	ids := []string{
		"02-early", "11-present", "P01-B", "P01-A", "SQ08-A", "SQ08-B", "SQ09-A", "SQ09-B",
		"J10-A", "J10-B", "P10-A", "P10-B", "J12-A", "J12-B", "SQ04-A", "SQ04-B", "P12-A", "P12-B",
	}
	if env := os.Getenv("LIVE_REPLAY_CASES"); env != "" {
		ids = strings.Split(env, ",")
	}

	var cases []caseReport
	for _, id := range ids {
		id = strings.TrimSpace(id)
		s, ok := scenarios[id]
		if !ok {
			t.Errorf("missing scenario %s", id)
			continue
		}
		prev, err := loadPrev(filepath.Join(prevDir, id, "case.json"))
		if err != nil {
			t.Errorf("%s: previous case: %v", id, err)
			continue
		}
		schema := schemaName(id)
		fmt.Printf("CASE %s schema %s\n", id, schema)
		if _, err := admin.ExecContext(ctx, "CREATE DATABASE `"+schema+"`"); err != nil {
			t.Errorf("%s: create database: %v", id, err)
			break
		}
		created = append(created, schema)
		rep, err := runCase(ctx, dsn, schema, s, prev)
		if err != nil {
			t.Errorf("%s: %v", id, err)
			rep.Err = err.Error()
		}
		cases = append(cases, rep)
		if err := writeCase(outDir, rep); err != nil {
			t.Errorf("write %s: %v", id, err)
		}
		if _, err := admin.ExecContext(ctx, "DROP DATABASE `"+schema+"`"); err != nil {
			t.Fatalf("drop %s: %v", schema, err)
		}
		created = created[:len(created)-1]
		fmt.Printf("CASE %s done agent=%d missed=%d\n", id, len(rep.AgentKeys), len(rep.Missed))
	}
	if err := writeReport(outDir, version, cases); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := admin.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME LIKE 'sgy_ixlab_r2\\_%'").Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("leftover lab schemas: %d", left)
	}
}

func dropSchemas(admin *sql.DB, names []string) {
	for i := len(names) - 1; i >= 0; i-- {
		if !schemaOK.MatchString(names[i]) {
			continue
		}
		_, _ = admin.Exec("DROP DATABASE `" + names[i] + "`")
	}
}

var schemaOK = regexp.MustCompile(`^sgy_ixlab_r2_[a-z0-9_]+$`)

func schemaName(id string) string {
	s := strings.ToLower(id)
	s = strings.ReplaceAll(s, "-", "_")
	return "sgy_ixlab_r2_" + s
}

func dsnWithDB(dsn, db string) string {
	base, query, has := strings.Cut(dsn, "?")
	i := strings.LastIndex(base, "/")
	if i < 0 {
		base += "/" + db
	} else {
		base = base[:i+1] + db
	}
	if !has {
		return base
	}
	return base + "?" + query
}

type prevCase struct {
	SQL     string       `json:"sql"`
	Designs []prevDesign `json:"designs"`
}

type prevDesign struct {
	ID       string `json:"id"`
	QuerySQL string `json:"query_sql"`
	Added    []struct {
		Table string `json:"table"`
		Parts string `json:"parts"`
	} `json:"added"`
	ExpectAdopt bool `json:"expect_adopt"`
}

func loadPrev(path string) (prevCase, error) {
	var p prevCase
	b, err := os.ReadFile(path)
	if err != nil {
		return p, err
	}
	err = json.Unmarshal(b, &p)
	return p, err
}

type keySpec struct {
	Table string
	Cols  []string
	Dirs  []string
}

func (k keySpec) label() string {
	parts := make([]string, len(k.Cols))
	for i, c := range k.Cols {
		if k.Dirs[i] != "" && k.Dirs[i] != "ASC" {
			parts[i] = c + " " + k.Dirs[i]
		} else {
			parts[i] = c
		}
	}
	return k.Table + "(" + strings.Join(parts, ", ") + ")"
}

func (k keySpec) columnKey() string {
	return k.Table + "(" + strings.Join(k.Cols, ",") + ")"
}

func parseParts(table, parts string) (keySpec, error) {
	if !allowedTable(table) {
		return keySpec{}, fmt.Errorf("table %q", table)
	}
	var cols, dirs []string
	for _, raw := range strings.Split(parts, ",") {
		tok := strings.Fields(strings.TrimSpace(raw))
		if len(tok) == 0 || len(tok) > 2 {
			return keySpec{}, fmt.Errorf("key part %q", raw)
		}
		if !identOK.MatchString(tok[0]) {
			return keySpec{}, fmt.Errorf("column %q", tok[0])
		}
		dir := "ASC"
		if len(tok) == 2 {
			dir = strings.ToUpper(tok[1])
			if dir != "ASC" && dir != "DESC" {
				return keySpec{}, fmt.Errorf("direction %q", tok[1])
			}
		}
		cols = append(cols, tok[0])
		dirs = append(dirs, dir)
	}
	return keySpec{Table: table, Cols: cols, Dirs: dirs}, nil
}

var identOK = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

func allowedTable(name string) bool {
	switch name {
	case "customers", "orders", "order_items", "events":
		return true
	default:
		return false
	}
}

type armResult struct {
	ID            string   `json:"id"`
	Added         []string `json:"added"`
	Query         string   `json:"query"`
	ExecStatus    string   `json:"exec_status"`
	OutputRows    int      `json:"output_rows"`
	SemanticEqual *bool    `json:"semantic_equal"`
	NativeCost    *float64 `json:"native_cost"`
	EstRows       *int64   `json:"est_rows"`
	Filesort      *bool    `json:"filesort"`
	Adopted       []string `json:"adopted"`
	HandlerRows   *int64   `json:"handler_rows"`
	P50           *float64 `json:"p50_ms"`
	P95           *float64 `json:"p95_ms"`
	Samples       int      `json:"samples"`
	Timeouts      int      `json:"timeouts"`
	PairedP50     *float64 `json:"paired_p50_ms"`
	PairedP95     *float64 `json:"paired_p95_ms"`
	PairedN       int      `json:"paired_samples"`
	Verdict       string   `json:"verdict"`
	Reason        string   `json:"reason"`
	ExpectAdopt   bool     `json:"expect_adopt"`
}

type caseReport struct {
	ID        string           `json:"id"`
	Profile   string           `json:"profile"`
	SQL       string           `json:"sql"`
	Rows      map[string]int64 `json:"rows"`
	Contract  string           `json:"contract"`
	AgentOK   bool             `json:"agent_ok"`
	AgentErr  string           `json:"agent_err,omitempty"`
	Status    string           `json:"status"`
	Issues    int              `json:"issues"`
	BaseCost  *float64         `json:"model_baseline"`
	CandCost  *float64         `json:"model_candidate"`
	AgentKeys []string         `json:"agent_keys"`
	Arms      []armResult      `json:"arms"`
	Missed    []string         `json:"missed"`
	Err       string           `json:"error,omitempty"`
}

func runCase(ctx context.Context, dsn, schema string, s Scenario, prev prevCase) (caseReport, error) {
	rep := caseReport{ID: s.ID, Profile: s.Profile, SQL: prev.SQL, Rows: map[string]int64{}}
	if rep.Profile == "" && s.Review != nil {
		rep.Profile = s.Review.Group
	}
	db, err := sql.Open("mysql", dsnWithDB(dsn, schema))
	if err != nil {
		return rep, err
	}
	defer db.Close()
	db.SetMaxOpenConns(2)
	conn, err := db.Conn(ctx)
	if err != nil {
		return rep, err
	}
	defer conn.Close()
	if err := sessionSetup(ctx, conn, false); err != nil {
		return rep, err
	}
	var current string
	if err := conn.QueryRowContext(ctx, "SELECT DATABASE()").Scan(&current); err != nil {
		return rep, err
	}
	if current != schema {
		return rep, fmt.Errorf("database() = %s", current)
	}
	if err := createTables(ctx, conn, s); err != nil {
		return rep, err
	}
	if err := loadTables(ctx, conn, s, rep.Rows); err != nil {
		rep.Contract = "load failed"
		return rep, err
	}
	rep.Contract = "ok"
	if err := createBaselineIndexes(ctx, conn, s); err != nil {
		return rep, err
	}
	if err := analyzeTables(ctx, conn, s); err != nil {
		return rep, err
	}

	agentCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	ag, aerr := mysql.NewAgent(agentCtx, dsnWithDB(dsn, schema))
	if aerr != nil {
		rep.AgentOK = false
		rep.AgentErr = aerr.Error()
	} else {
		res, aerr := ag.Analyze(agentCtx, prev.SQL, analysis.WithDiagnosticDetails(true), analysis.WithOptimizationTrace(true))
		ag.Close()
		if aerr != nil {
			rep.AgentOK = false
			rep.AgentErr = aerr.Error()
		} else {
			rep.AgentOK = true
			rep.Status = string(res.Summary.Status)
			rep.Issues = len(res.Issues)
			rep.AgentKeys, rep.BaseCost, rep.CandCost = agentFacts(res)
		}
	}
	cancel()

	measure, err := db.Conn(ctx)
	if err != nil {
		return rep, err
	}
	defer measure.Close()
	if err := sessionSetup(ctx, measure, true); err != nil {
		return rep, err
	}

	var baseChecksum string
	var baseFilesort *bool
	var baseHandler *int64
	for i, d := range prev.Designs {
		arm, err := prepareArm(ctx, measure, schema, d)
		if err != nil {
			rep.Arms = append(rep.Arms, armResult{ID: d.ID, ExecStatus: "error", Reason: err.Error()})
			continue
		}
		runArm(ctx, measure, &arm, i == 0, &baseChecksum)
		if i == 0 {
			baseFilesort = arm.Filesort
			baseHandler = arm.HandlerRows
			if arm.ExecStatus == "ok" {
				arm.Verdict = "BASELINE"
				arm.Reason = "reference arm"
				times := sampleQuery(ctx, measure, arm.Query, 3, 10)
				arm.P50, arm.P95, arm.Samples, arm.Timeouts = summarizeSamples(times)
			}
		} else if arm.ExecStatus == "ok" && baseChecksum != "" {
			paired := pairedSamples(ctx, measure, prev.Designs[0].QuerySQL, arm.Query)
			arm.PairedP50, arm.PairedP95, arm.PairedN = paired.candP50, paired.candP95, paired.candN
			baseP50, baseP95, baseN := paired.baseP50, paired.baseP95, paired.baseN
			arm.Verdict, arm.Reason = judge(arm, baseP50, baseP95, baseN, baseFilesort, baseHandler, rep.AgentKeys)
			if arm.Verdict == "CONFIRMED_MISSED" {
				rep.Missed = append(rep.Missed, arm.ID+" "+strings.Join(arm.Added, " + "))
			}
			_ = baseP50
		} else if arm.ExecStatus == "budget" {
			arm.Verdict = "BUDGET_EXCEEDED"
		} else if arm.ExecStatus == "timeout" {
			arm.Verdict = "INCONCLUSIVE"
			arm.Reason = "execution incomplete: timeout"
		} else if arm.ExecStatus != "ok" {
			arm.Verdict = "INCONCLUSIVE"
			arm.Reason = "execution incomplete: " + arm.ExecStatus
		}
		dropAdded(ctx, measure, d)
		rep.Arms = append(rep.Arms, arm)
		fmt.Printf("  %s %s rows=%d verdict=%s\n", s.ID, arm.ID, arm.OutputRows, arm.Verdict)
	}
	return rep, nil
}

func sessionSetup(ctx context.Context, conn *sql.Conn, limitSelect bool) error {
	stmts := []string{
		"SET SESSION time_zone = '+00:00'",
		"SET SESSION information_schema_stats_expiry = 0",
		"SET SESSION lock_wait_timeout = 5",
		"SET SESSION sql_log_bin = 0",
	}
	if limitSelect {
		stmts = append(stmts, "SET SESSION max_execution_time = 10000")
	} else {
		stmts = append(stmts, "SET SESSION max_execution_time = 0")
	}
	for _, q := range stmts {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			if strings.Contains(q, "sql_log_bin") {
				continue
			}
			return fmt.Errorf("%s: %w", q, err)
		}
	}
	return nil
}

func createTables(ctx context.Context, conn *sql.Conn, s Scenario) error {
	p := scenarioProfile(s)
	for _, name := range s.Tables {
		if !allowedTable(name) {
			return fmt.Errorf("scenario table %s", name)
		}
		t, tp := liveTable(p, name)
		var cols []string
		for _, c := range t.columns {
			cols = append(cols, columnSQL(c))
		}
		q := fmt.Sprintf("CREATE TABLE `%s` (%s, PRIMARY KEY (`id`)) ENGINE=InnoDB ROW_FORMAT=DYNAMIC DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin",
			t.name, strings.Join(cols, ", "))
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("create %s: %w", t.name, err)
		}
		_ = tp
	}
	return nil
}

func columnSQL(c column) string {
	typ := c.typ
	switch c.typ {
	case "varchar":
		typ = fmt.Sprintf("varchar(%d)", c.chars)
	case "decimal":
		typ = "decimal(12,2)"
	}
	null := "NOT NULL"
	if c.nullable {
		null = "NULL"
	}
	return fmt.Sprintf("`%s` %s %s", c.name, typ, null)
}

func liveTable(p profile, name string) (table, profile) {
	for _, t := range tables {
		if t.name != name {
			continue
		}
		if p.review != "" || p.indexCount != 0 {
			p = p.forReviewTable(t)
		} else {
			p = profileForTable(p, t)
		}
		return reviewTable(t, p), p
	}
	panic("unknown table " + name)
}

func loadTables(ctx context.Context, conn *sql.Conn, s Scenario, counts map[string]int64) error {
	p := scenarioProfile(s)
	for _, name := range s.Tables {
		t, tp := liveTable(p, name)
		n := tp.rows(t)
		counts[t.name] = n
		const batch = 400
		for start := int64(0); start < n; start += batch {
			end := start + batch
			if end > n {
				end = n
			}
			if err := insertBatch(ctx, conn, t, tp, start, end); err != nil {
				return err
			}
		}
		var got int64
		if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM `"+t.name+"`").Scan(&got); err != nil {
			return err
		}
		if got != n {
			return fmt.Errorf("%s rows %d want %d", t.name, got, n)
		}
	}
	return nil
}

func insertBatch(ctx context.Context, conn *sql.Conn, t table, p profile, start, end int64) error {
	var b strings.Builder
	fmt.Fprintf(&b, "INSERT INTO `%s` (", t.name)
	for i, c := range t.columns {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteByte('`')
		b.WriteString(c.name)
		b.WriteByte('`')
	}
	b.WriteString(") VALUES ")
	args := make([]any, 0, int(end-start)*len(t.columns))
	for i := start; i < end; i++ {
		if i > start {
			b.WriteByte(',')
		}
		b.WriteByte('(')
		row := synthRow(t, p, i)
		if len(row) != len(t.columns) {
			return fmt.Errorf("%s row width %d", t.name, len(row))
		}
		for j, c := range t.columns {
			if j > 0 {
				b.WriteByte(',')
			}
			b.WriteByte('?')
			args = append(args, bindValue(c, row[j]))
		}
		b.WriteByte(')')
	}
	_, err := conn.ExecContext(ctx, b.String(), args...)
	if err != nil {
		return fmt.Errorf("insert %s: %w", t.name, err)
	}
	return nil
}

func bindValue(c column, v any) any {
	if v == nil {
		return nil
	}
	switch c.typ {
	case "datetime":
		return time.Unix(v.(int64), 0).UTC()
	case "decimal":
		return strconv.FormatInt(v.(int64), 10)
	default:
		return v
	}
}

func createBaselineIndexes(ctx context.Context, conn *sql.Conn, s Scenario) error {
	p := scenarioProfile(s)
	for _, base := range tables {
		if !containsName(s.Tables, base.name) {
			continue
		}
		if keys := p.index(base); len(keys) > 0 {
			name := "existing_" + strings.Join(keys, "_")
			if err := createIndex(ctx, conn, name, keySpec{Table: base.name, Cols: keys, Dirs: ones(len(keys), "ASC")}); err != nil {
				return err
			}
		}
		for _, idx := range p.reviewIndexes(base.name) {
			spec, err := parseParts(idx.table, idx.columns)
			if err != nil {
				return err
			}
			if err := createIndex(ctx, conn, idx.name, spec); err != nil {
				return err
			}
		}
	}
	return nil
}

func ones(n int, v string) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = v
	}
	return out
}

func containsName(ss []string, name string) bool {
	for _, s := range ss {
		if s == name {
			return true
		}
	}
	return false
}

func createIndex(ctx context.Context, conn *sql.Conn, name string, k keySpec) error {
	if !identOK.MatchString(name) || !allowedTable(k.Table) {
		return fmt.Errorf("bad index %s", name)
	}
	var parts []string
	for i, c := range k.Cols {
		parts = append(parts, fmt.Sprintf("`%s` %s", c, k.Dirs[i]))
	}
	q := fmt.Sprintf("CREATE INDEX `%s` ON `%s` (%s)", name, k.Table, strings.Join(parts, ", "))
	if _, err := conn.ExecContext(ctx, q); err != nil {
		return fmt.Errorf("%s: %w", q, err)
	}
	return nil
}

func analyzeTables(ctx context.Context, conn *sql.Conn, s Scenario) error {
	for _, name := range s.Tables {
		rows, err := conn.QueryContext(ctx, "ANALYZE NO_WRITE_TO_BINLOG TABLE `"+name+"`")
		if err != nil {
			return fmt.Errorf("analyze %s: %w", name, err)
		}
		rows.Close()
	}
	return nil
}

func agentFacts(res *analysis.AnalyzeResult) (keys []string, base, cand *float64) {
	var best *float64
	for _, rec := range res.Recommendations {
		for _, act := range rec.Actions {
			if act.Definition.Index == nil {
				continue
			}
			table := tableFromSQL(act.Execution.SQL)
			if table == "" && act.Statement != nil {
				table = tableFromSQL(act.Statement.Text)
			}
			var cols []string
			for _, part := range act.Definition.Index.Keys {
				if part.Column != "" {
					cols = append(cols, part.Column)
				}
			}
			if table != "" && len(cols) > 0 {
				keys = append(keys, table+"("+strings.Join(cols, ",")+")")
			}
		}
		for _, as := range rec.Benefit.Assessments {
			for _, m := range as.Metrics {
				if m.Metric != "MODEL_COST" || m.Candidate == nil {
					continue
				}
				if best == nil || *m.Candidate < *best {
					v := *m.Candidate
					best = &v
					base, cand = m.Baseline, m.Candidate
				}
			}
		}
	}
	sort.Strings(keys)
	return keys, base, cand
}

var onTable = regexp.MustCompile("(?i)ON\\s+`[^`]+`\\.`([a-z_]+)`")

func tableFromSQL(q string) string {
	m := onTable.FindStringSubmatch(q)
	if len(m) == 2 {
		return m[1]
	}
	return ""
}

func prepareArm(ctx context.Context, conn *sql.Conn, schema string, d prevDesign) (armResult, error) {
	arm := armResult{ID: d.ID, ExpectAdopt: d.ExpectAdopt, Query: strings.TrimSpace(d.QuerySQL)}
	if err := safeSelect(arm.Query); err != nil {
		return arm, err
	}
	for i, add := range d.Added {
		spec, err := parseParts(add.Table, add.Parts)
		if err != nil {
			return arm, err
		}
		name := fmt.Sprintf("ix_%s_%d", sanitize(d.ID), i)
		if err := createIndex(ctx, conn, name, spec); err != nil {
			return arm, err
		}
		arm.Added = append(arm.Added, spec.label())
		_ = schema
	}
	return arm, nil
}

func sanitize(id string) string {
	s := strings.ToLower(id)
	s = strings.ReplaceAll(s, "-", "_")
	if !identOK.MatchString(s) {
		return "arm"
	}
	return s
}

func safeSelect(q string) error {
	s := strings.TrimSpace(q)
	if s == "" || !strings.HasPrefix(strings.ToUpper(s), "SELECT") {
		return fmt.Errorf("not a select")
	}
	if strings.Contains(s, ";") || strings.Contains(s, "--") || strings.Contains(s, "/*") {
		return fmt.Errorf("rejected sql punctuation")
	}
	return nil
}

func dropAdded(ctx context.Context, conn *sql.Conn, d prevDesign) {
	seen := map[string]bool{}
	for i, add := range d.Added {
		if seen[add.Table] && false {
			continue
		}
		name := fmt.Sprintf("ix_%s_%d", sanitize(d.ID), i)
		if identOK.MatchString(name) && allowedTable(add.Table) {
			_, _ = conn.ExecContext(ctx, "DROP INDEX `"+name+"` ON `"+add.Table+"`")
		}
	}
}

func runArm(ctx context.Context, conn *sql.Conn, arm *armResult, isBase bool, baseChecksum *string) {
	cost, est, filesort, adopted := explainArm(ctx, conn, arm.Query)
	arm.NativeCost, arm.EstRows, arm.Filesort, arm.Adopted = cost, est, filesort, adopted
	rows, multi, ordered, status := executeSelect(ctx, conn, arm.Query, &arm.HandlerRows)
	arm.OutputRows = rows
	arm.ExecStatus = status
	if status != "ok" {
		return
	}
	if isBase {
		*baseChecksum = multi
		eq := true
		arm.SemanticEqual = &eq
		return
	}
	eq := *baseChecksum != "" && multi == *baseChecksum
	arm.SemanticEqual = &eq
	_ = ordered
}

func explainArm(ctx context.Context, conn *sql.Conn, query string) (cost *float64, est *int64, filesort *bool, keys []string) {
	var raw string
	if err := conn.QueryRowContext(ctx, "EXPLAIN FORMAT=JSON "+query).Scan(&raw); err != nil {
		return nil, nil, nil, nil
	}
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return nil, nil, nil, nil
	}
	var c float64
	var haveC bool
	var rows int64
	var haveR bool
	fs := false
	seen := map[string]bool{}
	var walk func(any, bool)
	walk = func(n any, root bool) {
		switch x := n.(type) {
		case map[string]any:
			if root {
				if ci, ok := x["cost_info"].(map[string]any); ok {
					if s, ok := ci["query_cost"].(string); ok {
						if f, err := strconv.ParseFloat(s, 64); err == nil {
							c, haveC = f, true
						}
					}
				}
			}
			if b, ok := x["using_filesort"].(bool); ok && b {
				fs = true
			}
			if k, ok := x["key"].(string); ok && k != "" {
				seen[k] = true
			}
			if !haveR {
				if f, ok := num(x["rows_examined_per_scan"]); ok {
					rows, haveR = int64(f), true
				}
			}
			for _, child := range x {
				_, isRootBlock := x["query_block"]
				walk(child, root && isRootBlock)
			}
		case []any:
			for _, child := range x {
				walk(child, false)
			}
		}
	}
	walk(v, true)
	if strings.Contains(raw, `"using_filesort": true`) {
		fs = true
	}
	filesort = &fs
	if haveC {
		cost = &c
	}
	if haveR {
		est = &rows
	}
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return cost, est, filesort, keys
}

func num(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case string:
		f, err := strconv.ParseFloat(x, 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func executeSelect(ctx context.Context, conn *sql.Conn, query string, handler **int64) (int, string, string, string) {
	before := handlerSum(ctx, conn)
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		if isTimeout(err) {
			return 0, "", "", "timeout"
		}
		return 0, "", "", "error"
	}
	defer rows.Close()
	var encoded []string
	var ordered strings.Builder
	h := sha256.New()
	n := 0
	cols, err := rows.Columns()
	if err != nil {
		return 0, "", "", "error"
	}
	for rows.Next() {
		n++
		if n > 1000000 {
			rows.Close()
			killQuery(ctx, conn)
			return 1000000, "", "", "budget"
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			if isTimeout(err) {
				return n, "", "", "timeout"
			}
			return n, "", "", "error"
		}
		line := encodeRow(vals)
		encoded = append(encoded, line)
		h.Write([]byte(line))
		h.Write([]byte{'\n'})
	}
	if err := rows.Err(); err != nil {
		if isTimeout(err) {
			return n, "", "", "timeout"
		}
		return n, "", "", "error"
	}
	after := handlerSum(ctx, conn)
	if handler != nil && before >= 0 && after >= before {
		d := after - before
		*handler = &d
	}
	sort.Strings(encoded)
	mh := sha256.New()
	for _, line := range encoded {
		mh.Write([]byte(line))
		mh.Write([]byte{'\n'})
	}
	_ = ordered
	return n, hex.EncodeToString(mh.Sum(nil)), hex.EncodeToString(h.Sum(nil)), "ok"
}

func encodeRow(vals []any) string {
	parts := make([]string, len(vals))
	for i, v := range vals {
		switch x := v.(type) {
		case nil:
			parts[i] = "NULL"
		case []byte:
			parts[i] = string(x)
		case time.Time:
			parts[i] = x.UTC().Format("2006-01-02 15:04:05.999999")
		default:
			parts[i] = fmt.Sprint(x)
		}
	}
	return strings.Join(parts, "|")
}

func isTimeout(err error) bool {
	s := err.Error()
	return strings.Contains(s, "max_execution_time") || strings.Contains(s, "Error 3024") || strings.Contains(s, "i/o timeout")
}

func killQuery(ctx context.Context, conn *sql.Conn) {
	var id int64
	if err := conn.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&id); err != nil {
		return
	}
	_, _ = conn.ExecContext(ctx, "KILL QUERY "+strconv.FormatInt(id, 10))
}

func handlerSum(ctx context.Context, conn *sql.Conn) int64 {
	var n sql.NullInt64
	err := conn.QueryRowContext(ctx, `SELECT SUM(VARIABLE_VALUE) FROM performance_schema.session_status
		WHERE VARIABLE_NAME IN ('Handler_read_first','Handler_read_key','Handler_read_next','Handler_read_prev','Handler_read_rnd','Handler_read_rnd_next')`).Scan(&n)
	if err != nil || !n.Valid {
		return -1
	}
	return n.Int64
}

type sampleSet struct {
	base, cand       []float64
	baseP50, candP50 *float64
	baseP95, candP95 *float64
	baseN, candN     int
}

func sampleQuery(ctx context.Context, conn *sql.Conn, query string, warmup, n int) []float64 {
	var sink *int64
	for i := 0; i < warmup; i++ {
		if _, _, _, st := executeSelect(ctx, conn, query, &sink); st != "ok" {
			return nil
		}
	}
	out := make([]float64, 0, n)
	for i := 0; i < n; i++ {
		start := time.Now()
		_, _, _, st := executeSelect(ctx, conn, query, &sink)
		if st != "ok" {
			continue
		}
		out = append(out, float64(time.Since(start).Microseconds())/1000)
	}
	return out
}

func pairedSamples(ctx context.Context, conn *sql.Conn, baseQuery, candQuery string) sampleSet {
	var s sampleSet
	var sink *int64
	if _, _, _, st := executeSelect(ctx, conn, baseQuery, &sink); st != "ok" {
		return s
	}
	for i := 0; i < 3; i++ {
		executeSelect(ctx, conn, baseQuery, &sink)
		executeSelect(ctx, conn, candQuery, &sink)
	}
	for round := 0; round < 5; round++ {
		// Identical SQL still has to be counted on the arm that ran it.
		order := []bool{true, false, false, true}
		if round%2 == 1 {
			order = []bool{false, true, true, false}
		}
		for _, baseArm := range order {
			q := candQuery
			if baseArm {
				q = baseQuery
			}
			start := time.Now()
			_, _, _, st := executeSelect(ctx, conn, q, &sink)
			if st != "ok" {
				continue
			}
			ms := float64(time.Since(start).Microseconds()) / 1000
			if baseArm {
				s.base = append(s.base, ms)
			} else {
				s.cand = append(s.cand, ms)
			}
		}
	}
	s.baseP50, s.baseP95, s.baseN, _ = summarizeSamples(s.base)
	s.candP50, s.candP95, s.candN, _ = summarizeSamples(s.cand)
	return s
}

func summarizeSamples(xs []float64) (p50, p95 *float64, n, timeouts int) {
	n = len(xs)
	if n == 0 {
		return nil, nil, 0, 0
	}
	a, b := percentile(xs, 0.50), percentile(xs, 0.95)
	return &a, &b, n, 0
}

func percentile(xs []float64, p float64) float64 {
	cp := append([]float64(nil), xs...)
	sort.Float64s(cp)
	if len(cp) == 1 {
		return cp[0]
	}
	pos := p * float64(len(cp)-1)
	i := int(math.Floor(pos))
	f := pos - float64(i)
	if i >= len(cp)-1 {
		return cp[len(cp)-1]
	}
	return cp[i]*(1-f) + cp[i+1]*f
}

func judge(arm armResult, baseP50, baseP95 *float64, baseN int, baseFilesort *bool, baseHandler *int64, agentKeys []string) (string, string) {
	if arm.SemanticEqual == nil || !*arm.SemanticEqual {
		return "SEMANTIC_MISMATCH", "checksum differs from baseline"
	}
	adopted := coversAdded(arm)
	access := adopted
	if !access && arm.Filesort != nil && baseFilesort != nil && *baseFilesort && !*arm.Filesort {
		access = true
	}
	if !access && arm.HandlerRows != nil && baseHandler != nil && *baseHandler > 0 && float64(*arm.HandlerRows) < 0.7*float64(*baseHandler) {
		access = true
	}
	latency := false
	reason := ""
	if arm.P50 == nil && arm.PairedP50 != nil && baseP50 != nil && arm.PairedN >= 8 && baseN >= 8 && arm.PairedP95 != nil && baseP95 != nil {
		p50, p95 := *arm.PairedP50, *arm.PairedP95
		bp50, bp95 := *baseP50, *baseP95
		reason = fmt.Sprintf("p50 %.1f -> %.1f ms", bp50, p50)
		if p50 <= bp50*0.90 && p95 <= math.Max(bp95*1.10, bp95+1) {
			latency = true
			reason = fmt.Sprintf("p50 %.1f -> %.1f ms (%.0f%%), p95 not worse", bp50, p50, (1-p50/bp50)*100)
		}
	} else if arm.PairedN < 8 || baseN < 8 {
		return "INCONCLUSIVE", fmt.Sprintf("samples cand %d baseline %d", arm.PairedN, baseN)
	}
	if arm.ExpectAdopt && !adopted {
		return "NATIVE_CONTRADICTS_MODEL", "expected index not adopted; " + reason
	}
	if latency && access {
		if !recommended(agentKeys, arm) {
			return "CONFIRMED_MISSED", reason
		}
		return "CONFIRMED_BETTER", reason
	}
	if access {
		return "ACCESS_ONLY", "access improved but latency gate missed; " + reason
	}
	if reason == "" {
		reason = "no explained gain"
	}
	return "EQUIVALENT_OR_NO_GAIN", reason
}

func coversAdded(arm armResult) bool {
	if len(arm.Added) == 0 {
		return false
	}
	blob := strings.Join(arm.Adopted, " ")
	for _, name := range arm.Added {
		// Created names are ix_<design>_<n>. Adopted list is physical key names.
		_ = name
	}
	for i := range arm.Added {
		want := fmt.Sprintf("ix_%s_%d", sanitize(arm.ID), i)
		if !strings.Contains(blob, want) {
			return false
		}
	}
	return true
}

func recommended(agentKeys []string, arm armResult) bool {
	if len(arm.Added) == 0 {
		return true
	}
	have := map[string]bool{}
	for _, k := range agentKeys {
		have[strings.ToLower(strings.ReplaceAll(k, " ", ""))] = true
	}
	for _, added := range arm.Added {
		spec := addedLabelToKey(added)
		if !have[spec] {
			return false
		}
	}
	return true
}

func addedLabelToKey(label string) string {
	// orders(tenant_id, status DESC) -> orders(tenant_id,status)
	open := strings.IndexByte(label, '(')
	if open < 0 {
		return strings.ToLower(label)
	}
	table := label[:open]
	inner := strings.TrimSuffix(label[open+1:], ")")
	var cols []string
	for _, p := range strings.Split(inner, ",") {
		fields := strings.Fields(strings.TrimSpace(p))
		if len(fields) > 0 {
			cols = append(cols, fields[0])
		}
	}
	return strings.ToLower(table + "(" + strings.Join(cols, ",") + ")")
}

func writeCase(dir string, rep caseReport) error {
	path := filepath.Join(dir, "cases", rep.ID)
	if err := os.MkdirAll(path, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(path, "case.json"), b, 0o644)
}

func writeReport(dir, version string, cases []caseReport) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# MySQL 索引建议现场验证报告（重跑）\n\n")
	fmt.Fprintf(&b, "对照 2026-11-17 的 18 个案例，用同一行生成器和同一组设计在本机 MySQL %s 上重测。模型代价、原生代价和墙钟仍是三套数。\n\n", version)
	fmt.Fprintf(&b, "实验库用后即删。登录参数不在本报告里。\n\n")
	missed := 0
	for _, c := range cases {
		missed += len(c.Missed)
		fmt.Fprintf(&b, "## %s\n\n", c.ID)
		fmt.Fprintf(&b, "画像 `%s`。数据契约 %s。行数 %v。\n\n", c.Profile, c.Contract, c.Rows)
		if c.Err != "" {
			fmt.Fprintf(&b, "运行失败：%s\n\n", c.Err)
		}
		fmt.Fprintf(&b, "现场 Agent：ok=%v，状态 %s，问题 %d", c.AgentOK, c.Status, c.Issues)
		if c.BaseCost != nil && c.CandCost != nil {
			fmt.Fprintf(&b, "，模型代价 %g → %g", *c.BaseCost, *c.CandCost)
		}
		b.WriteString("。\n")
		if c.AgentErr != "" {
			fmt.Fprintf(&b, "Agent 错误：%s\n", c.AgentErr)
		}
		if len(c.AgentKeys) == 0 {
			b.WriteString("现场 Agent 没有给出索引建议。\n")
		}
		for _, k := range c.AgentKeys {
			fmt.Fprintf(&b, "- Agent 建议 %s。\n", k)
		}
		for _, arm := range c.Arms {
			eq := "None"
			if arm.SemanticEqual != nil {
				eq = strconv.FormatBool(*arm.SemanticEqual)
			}
			fmt.Fprintf(&b, "- %s %s：%s。执行 %s，输出 %d 行，语义等于基线 %s。", arm.ID, arm.Verdict, strings.Join(arm.Added, " + "), arm.ExecStatus, arm.OutputRows, eq)
			if arm.NativeCost != nil {
				fmt.Fprintf(&b, " 原生根代价 %.2f。", *arm.NativeCost)
			}
			if arm.P50 != nil {
				fmt.Fprintf(&b, " 参考 p50 %.4g / p95 %.4g ms（%d 次）。", *arm.P50, *arm.P95, arm.Samples)
			}
			if arm.PairedP50 != nil {
				fmt.Fprintf(&b, " 配对 p50 %.4g / p95 %.4g ms（%d 次）。", *arm.PairedP50, *arm.PairedP95, arm.PairedN)
			}
			if arm.Reason != "" {
				fmt.Fprintf(&b, " 原因：%s。", arm.Reason)
			}
			b.WriteString("\n")
		}
		if len(c.Missed) > 0 {
			fmt.Fprintf(&b, "仍漏荐：%s。\n", strings.Join(c.Missed, "; "))
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "## 相对 11 月 17 日漏荐\n\n")
	fmt.Fprintf(&b, "本次仍判为 CONFIRMED_MISSED 的臂：%d。\n", missed)
	if err := os.WriteFile(filepath.Join(dir, "report.md"), []byte(b.String()), 0o644); err != nil {
		return err
	}
	blob, err := json.MarshalIndent(cases, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "cases.json"), blob, 0o644)
}
