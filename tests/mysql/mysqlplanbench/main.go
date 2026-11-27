package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"hash/fnv"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"
	gomysql "github.com/go-sql-driver/mysql"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/mgtv-tech/sql-gunyu/internal/mysqltestenv"
	"github.com/mgtv-tech/sql-gunyu/internal/mysqltestworkload"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	gunyudb "github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	gunyuoptimizer "github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

type benchCase = mysqltestworkload.Case
type benchIndex = mysqltestworkload.CandidateIndex

type explainAccess struct {
	Table               string   `json:"table,omitempty"`
	AccessType          string   `json:"access_type,omitempty"`
	Key                 string   `json:"key,omitempty"`
	UsedKeyParts        []string `json:"used_key_parts,omitempty"`
	RowsExaminedPerScan int64    `json:"rows_examined_per_scan,omitempty"`
	RowsProducedPerJoin int64    `json:"rows_produced_per_join,omitempty"`
}

type mysqlPlan struct {
	QueryCost float64         `json:"query_cost"`
	Accesses  []explainAccess `json:"accesses,omitempty"`
	UsedKeys  []string        `json:"used_keys,omitempty"`
	Raw       any             `json:"raw,omitempty"`
}

type rawPlan struct {
	Valid        bool            `json:"valid"`
	TotalCost    float64         `json:"total_cost,omitempty"`
	StartupCost  float64         `json:"startup_cost,omitempty"`
	OutputRows   int64           `json:"output_rows,omitempty"`
	RowsExamined int64           `json:"rows_examined,omitempty"`
	PlanDigest   string          `json:"plan_digest,omitempty"`
	UsedIndexes  []cost.IndexRef `json:"used_indexes,omitempty"`
	Confidence   float64         `json:"confidence,omitempty"`
	Warnings     []string        `json:"warnings,omitempty"`
	Unsupported  []string        `json:"unsupported,omitempty"`
	Root         *cost.PlanNode  `json:"root,omitempty"`
}

type timing struct {
	Runs           []float64 `json:"runs_ms"`
	MedianMS       float64   `json:"median_ms"`
	P95MS          float64   `json:"p95_ms"`
	MinMS          float64   `json:"min_ms"`
	MaxMS          float64   `json:"max_ms"`
	CV             float64   `json:"cv"`
	Rows           int64     `json:"rows"`
	Checksum       string    `json:"checksum"`
	OrderSensitive bool      `json:"order_sensitive"`
}

type caseResult struct {
	Case                         benchCase                      `json:"case"`
	CandidateIndexFingerprint    string                         `json:"candidate_index_fingerprint"`
	StartedAt                    string                         `json:"started_at"`
	FinishedAt                   string                         `json:"finished_at"`
	MySQLBefore                  mysqlPlan                      `json:"mysql_before"`
	MySQLAfter                   mysqlPlan                      `json:"mysql_after"`
	InternalBaselineRaw          rawPlan                        `json:"internal_baseline_raw"`
	InternalCandidateRaw         rawPlan                        `json:"internal_candidate_raw"`
	AnalysisBefore               *gunyuoptimizer.OptimizeResult `json:"analysis_before,omitempty"`
	AnalysisAfter                *gunyuoptimizer.OptimizeResult `json:"analysis_after,omitempty"`
	AnalysisCandidateFingerprint string                         `json:"analysis_candidate_fingerprint,omitempty"`
	AnalysisCandidateMatch       bool                           `json:"analysis_candidate_match"`
	BeforeTiming                 timing                         `json:"before_timing"`
	AfterTiming                  timing                         `json:"after_timing"`
	MySQLCostUnavailable         bool                           `json:"mysql_cost_unavailable,omitempty"`
	DirectionMatch               bool                           `json:"direction_match"`
	IndexUsageMatch              bool                           `json:"index_usage_match"`
	MySQLUsedCandidates          []string                       `json:"mysql_used_candidate_indexes,omitempty"`
	InternalUsedCandidates       []string                       `json:"internal_used_candidate_indexes,omitempty"`
	OutputRowsEqual              bool                           `json:"output_rows_equal"`
	ChecksumOK                   bool                           `json:"checksum_ok"`
	RatioErrorPct                float64                        `json:"ratio_error_pct"`
	RuntimeErrorPct              float64                        `json:"runtime_ratio_error_pct"`
	Status                       string                         `json:"status"`
	Error                        string                         `json:"error,omitempty"`
	CleanupOK                    bool                           `json:"cleanup_ok"`
	BaselineRestored             bool                           `json:"baseline_restored"`

	replayTables     map[string]tableInfoSnapshot
	replayCandidates []candidateIndexSnapshot
}

type runOptions struct {
	Warmups     int
	Runs        int
	ExplainOnly bool
	NoDDL       bool
}

type environment struct {
	RunID       string            `json:"run_id"`
	Schema      string            `json:"schema"`
	MySQL       string            `json:"mysql"`
	GoVersion   string            `json:"go_version"`
	VCSRevision string            `json:"vcs_revision,omitempty"`
	VCSModified bool              `json:"vcs_modified"`
	StartedAt   string            `json:"started_at"`
	FinishedAt  string            `json:"finished_at"`
	Variables   map[string]string `json:"variables"`
	Rows        map[string]int64  `json:"rows"`
}

type columnProvider struct {
	columns map[string][]string
	pk      map[string][]string
}

func (p columnProvider) GetTableColumns(schema, table string) []string {
	if schema != "" {
		if cols, ok := p.columns[tableRelationKey(schema, table).Encode()]; ok {
			return append([]string(nil), cols...)
		}
	}
	return append([]string(nil), p.columns[strings.ToLower(table)]...)
}

func (p columnProvider) GetPrimaryKeyColumns(schema, table string) []string {
	if schema != "" {
		if cols, ok := p.pk[tableRelationKey(schema, table).Encode()]; ok {
			return append([]string(nil), cols...)
		}
	}
	return append([]string(nil), p.pk[strings.ToLower(table)]...)
}

func main() {
	var dsnEnv, casesPath, output, only, recordFixtures, replayFixtures, allowSchema string
	var runs, warmups int
	var caseTimeout time.Duration
	var prepareSource string
	var cleanupOnly, explainOnly, noDDL, allowRemoteDDL, allowDML bool
	flag.StringVar(&dsnEnv, "dsn-env", mysqltestenv.IntegrationDSNEnv, "environment variable containing a MySQL test DSN")
	flag.StringVar(&casesPath, "cases", "tests/mysql/workloads/canonical.yaml", "versioned canonical workload manifest")
	flag.StringVar(&output, "output", "", "output directory")
	flag.IntVar(&runs, "runs", 7, "measurement runs after warmups")
	flag.IntVar(&warmups, "warmups", 1, "warmup runs before measurement")
	flag.DurationVar(&caseTimeout, "case-timeout", 15*time.Minute, "maximum duration for one case before bounded cleanup")
	flag.StringVar(&prepareSource, "prepare-local-from", "", "optional source schema used to rebuild gc_* fixture tables")
	flag.StringVar(&only, "only", "", "comma-separated case IDs to run")
	flag.BoolVar(&cleanupOnly, "cleanup-only", false, "only drop idx_gc_* indexes from fixture tables")
	flag.BoolVar(&explainOnly, "explain-only", false, "collect plans and costs without executing the query")
	flag.BoolVar(&noDDL, "no-ddl", false, "read-only prediction mode; do not analyze, create, or drop indexes")
	flag.BoolVar(&allowRemoteDDL, "allow-remote-ddl", false, "explicitly allow index DDL on a non-local MySQL address")
	flag.BoolVar(&allowDML, "allow-dml", false, "allow DML cases in explain-only mode")
	flag.StringVar(&recordFixtures, "record-fixtures", "", "write sanitized offline replay fixtures to this directory")
	flag.StringVar(&replayFixtures, "replay-fixtures", "", "replay fixture directory without connecting to MySQL")
	flag.StringVar(&allowSchema, "allow-schema", "", "explicit schema name allowed for DDL when its name is not recognizably disposable")
	flag.Parse()

	if runs <= 0 {
		exitf("-runs must be > 0")
	}
	if caseTimeout <= 0 {
		exitf("-case-timeout must be > 0")
	}
	if replayFixtures != "" && recordFixtures != "" {
		exitf("-replay-fixtures and -record-fixtures cannot be used together")
	}
	if replayFixtures != "" {
		replayCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if err := replayFixtureDirectory(replayCtx, replayFixtures); err != nil {
			exitf("replay fixtures: %v", err)
		}
		return
	}
	if noDDL && (cleanupOnly || prepareSource != "" || recordFixtures != "") {
		exitf("-no-ddl cannot be combined with -cleanup-only, -prepare-local-from, or -record-fixtures")
	}
	dsn, resolvedDSNEnv := mysqltestenv.IntegrationDSNFrom(dsnEnv)
	if dsn == "" {
		exitf("missing DSN: set %s", dsnEnv)
	}
	cfg, err := gomysql.ParseDSN(dsn)
	if err != nil {
		exitf("invalid DSN in %s: %v", resolvedDSNEnv, err)
	}
	if cfg.DBName == "" {
		exitf("DSN in %s must include database name", resolvedDSNEnv)
	}
	if (cleanupOnly || !noDDL || prepareSource != "") && !mysqltestenv.IsDisposableSchema(cfg.DBName) && !strings.EqualFold(strings.TrimSpace(allowSchema), cfg.DBName) {
		exitf("refusing DDL in schema %s; use a disposable test schema or pass -allow-schema=%s explicitly", cfg.DBName, cfg.DBName)
	}
	if (cleanupOnly || !noDDL) && !mysqltestenv.IsLocalConfig(cfg) && !allowRemoteDDL {
		exitf("refusing remote DDL for %s; pass -allow-remote-ddl only for a disposable test schema", cfg.Addr)
	}
	if output == "" {
		output = filepath.Join("tests", "mysql", "workloads", "results", time.Now().Format("20060718-150405-local"))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()
	sqlDB, err := sql.Open("mysql", dsn)
	if err != nil {
		exitf("open db: %v", err)
	}
	defer sqlDB.Close()
	if err := sqlDB.PingContext(ctx); err != nil {
		exitf("ping db: %v", err)
	}
	gormDB, err := gorm.Open(mysql.New(mysql.Config{Conn: sqlDB}), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		exitf("open gorm: %v", err)
	}
	auditConfig := gunyuoptimizer.DefaultOptimizationConfig()
	auditConfig.EnableOptimizationTrace = true
	analyzer := gunyuoptimizer.NewOptimizerWithPolicies(
		*gunyuoptimizer.DefaultRulePolicy(),
		*auditConfig,
		analysis.DefaultDiagnosticPolicy(),
	)

	if cleanupOnly {
		if err := dropGCIndexes(ctx, sqlDB, cfg.DBName); err != nil {
			exitf("cleanup indexes: %v", err)
		}
		cleanupCase := benchCase{CandidateIndexes: []benchIndex{
			{Table: "gc_users"}, {Table: "gc_orders"}, {Table: "gc_logs"}, {Table: "gc_events"},
		}}
		if err := analyzeTables(ctx, sqlDB, cfg.DBName, cleanupCase); err != nil {
			exitf("analyze cleaned fixture tables: %v", err)
		}
		return
	}
	if prepareSource != "" {
		if err := prepareLocalFixture(ctx, sqlDB, cfg.DBName, prepareSource); err != nil {
			exitf("prepare fixture: %v", err)
		}
	}

	cases, err := loadCases(casesPath)
	if err != nil {
		exitf("load cases: %v", err)
	}
	selected := selectCases(cases, only)
	if len(selected) == 0 {
		exitf("no cases selected")
	}
	for _, c := range selected {
		if !isDMLCase(c) {
			continue
		}
		if !allowDML {
			exitf("case %s is DML; pass -allow-dml explicitly", c.ID)
		}
		if !explainOnly {
			exitf("case %s is DML; DML cases currently require -explain-only", c.ID)
		}
	}
	if err := verifyRequiredTables(ctx, sqlDB, cfg.DBName, selected); err != nil {
		exitf("%v", err)
	}
	if err := os.MkdirAll(filepath.Join(output, "cases"), 0755); err != nil {
		exitf("create output: %v", err)
	}

	env, err := collectEnvironment(ctx, sqlDB, cfg.DBName)
	if err != nil {
		exitf("collect environment: %v", err)
	}
	env.RunID = filepath.Base(output)
	env.StartedAt = time.Now().Format(time.RFC3339)
	results := make([]caseResult, 0, len(selected))
	for _, c := range selected {
		caseCtx, caseCancel := context.WithTimeout(ctx, caseTimeout)
		caseDBCtx := gunyudb.NewDBContext(caseCtx, gormDB)
		caseDBCtx.Schema = cfg.DBName
		result := runCase(caseCtx, sqlDB, caseDBCtx, analyzer, cfg.DBName, c, runOptions{
			Warmups: warmups, Runs: runs, ExplainOnly: explainOnly, NoDDL: noDDL,
		})
		results = append(results, result)
		if err := writeCaseFiles(output, result); err != nil {
			exitf("write case result %s: %v", c.ID, err)
		}
		if recordFixtures != "" && result.Error == "" && !noDDL {
			fixture, fixtureErr := buildReplayFixture(caseCtx, env, result)
			if fixtureErr != nil {
				exitf("build replay fixture %s: %v", c.ID, fixtureErr)
			}
			if fixtureErr := writeReplayFixture(recordFixtures, fixture); fixtureErr != nil {
				exitf("write replay fixture %s: %v", c.ID, fixtureErr)
			}
		}
		caseCancel()
		fmt.Printf("%s %s mysql %s -> %s raw %.2f -> %.2f ratio %.1f%% runtime %.1f%%\n",
			result.ID(), result.Status,
			mysqlCostLabel(result.MySQLBefore.QueryCost, result.MySQLCostUnavailable),
			mysqlCostLabel(result.MySQLAfter.QueryCost, result.MySQLCostUnavailable),
			result.InternalBaselineRaw.TotalCost, result.InternalCandidateRaw.TotalCost,
			result.RatioErrorPct, result.RuntimeErrorPct)
	}
	env.FinishedAt = time.Now().Format(time.RFC3339)
	if err := writeJSON(filepath.Join(output, "environment.json"), env); err != nil {
		exitf("write environment: %v", err)
	}
	if err := writeJSON(filepath.Join(output, "summary.json"), results); err != nil {
		exitf("write JSON summary: %v", err)
	}
	if err := writeSummary(output, env, results); err != nil {
		exitf("write Markdown summary: %v", err)
	}
	fatalCases := make([]string, 0)
	for _, result := range results {
		if result.Status == "ERROR" {
			fatalCases = append(fatalCases, result.Case.ID)
		}
	}
	if len(fatalCases) > 0 {
		exitf("%d case(s) failed: %s", len(fatalCases), strings.Join(fatalCases, ", "))
	}
}

func (r caseResult) ID() string { return r.Case.ID }

func loadCases(path string) ([]benchCase, error) {
	manifest, err := mysqltestworkload.Load(path)
	if err != nil {
		return nil, err
	}
	return manifest.Cases, nil
}

func runCase(ctx context.Context, sqlDB *sql.DB, dbCtx *gunyudb.DBContext, analyzer *gunyuoptimizer.Optimizer,
	schema string, c benchCase, opts runOptions) (result caseResult) {
	result.Case = c
	result.CandidateIndexFingerprint = candidateIndexFingerprint(c.CandidateIndexes)
	result.StartedAt = time.Now().Format(time.RFC3339)
	defer func() {
		if opts.NoDDL {
			result.CleanupOK = true
			result.BaselineRestored = true
		} else {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
			cleanupErr := dropGCIndexes(cleanupCtx, sqlDB, schema)
			if cleanupErr == nil {
				present, checkErr := existingCandidateIndexes(cleanupCtx, sqlDB, schema, c.CandidateIndexes)
				if checkErr != nil {
					cleanupErr = checkErr
				} else if len(present) > 0 {
					cleanupErr = fmt.Errorf("candidate indexes remained after cleanup: %s", strings.Join(present, ", "))
				}
			}
			if cleanupErr == nil {
				cleanupErr = analyzeTables(cleanupCtx, sqlDB, schema, c)
			}
			if cleanupErr == nil && result.MySQLBefore.Raw != nil {
				restored, explainErr := explainJSON(cleanupCtx, sqlDB, c.SQL)
				if explainErr != nil {
					cleanupErr = fmt.Errorf("verify restored baseline: %w", explainErr)
				} else if restoreErr := baselineRestoredAfterCleanup(result.MySQLBefore, restored); restoreErr != nil {
					cleanupErr = fmt.Errorf("baseline plan did not return to its pre-index shape: %w", restoreErr)
				} else {
					result.BaselineRestored = true
				}
			}
			result.CleanupOK = cleanupErr == nil
			cancel()
			invalidateCaseTables(dbCtx, schema, c)
			if cleanupErr != nil && result.Error == "" {
				result.Error = fmt.Sprintf("cleanup failed: %v", cleanupErr)
			}
		}
		result.FinishedAt = time.Now().Format(time.RFC3339)
		if result.Error != "" {
			result.Status = "ERROR"
		}
	}()
	if opts.NoDDL {
		present, err := existingCandidateIndexes(ctx, sqlDB, schema, c.CandidateIndexes)
		if err != nil {
			result.Error = err.Error()
			return
		}
		if len(present) > 0 {
			result.Error = fmt.Sprintf("read-only baseline is contaminated by candidate indexes: %s", strings.Join(present, ", "))
			return
		}
		invalidateCaseTables(dbCtx, schema, c)
		infos, err := collectTableInfos(ctx, dbCtx, schema, c)
		if err != nil {
			result.Error = err.Error()
			return
		}
		if supporting := existingSupportingIndexes(c, infos); len(supporting) > 0 {
			result.Error = fmt.Sprintf("read-only baseline has supporting indexes: %s", strings.Join(supporting, ", "))
			return
		}
		result.replayTables, result.replayCandidates, err = captureReplayInputs(c, infos)
		if err != nil {
			result.Error = err.Error()
			return
		}
		result.MySQLBefore, err = explainJSON(ctx, sqlDB, c.SQL)
		if err != nil {
			result.Error = err.Error()
			return
		}
		result.AnalysisBefore, err = runAnalysis(analyzer, dbCtx, c.SQL)
		if err != nil {
			result.Error = err.Error()
			return
		}
		result.AnalysisCandidateFingerprint = analysisCandidateFingerprint(result.AnalysisBefore)
		result.AnalysisCandidateMatch = result.AnalysisCandidateFingerprint == result.CandidateIndexFingerprint
		result.InternalBaselineRaw, result.InternalCandidateRaw, err = internalRaw(ctx, dbCtx, c, infos)
		if err != nil {
			result.Error = err.Error()
			return
		}
		result.OutputRowsEqual = result.InternalBaselineRaw.OutputRows == result.InternalCandidateRaw.OutputRows
		result.Status = "PREDICTED"
		return
	}
	if err := dropGCIndexes(ctx, sqlDB, schema); err != nil {
		result.Error = err.Error()
		return
	}
	invalidateCaseTables(dbCtx, schema, c)
	if err := analyzeTables(ctx, sqlDB, schema, c); err != nil {
		result.Error = err.Error()
		return
	}
	invalidateCaseTables(dbCtx, schema, c)
	infos, err := collectTableInfos(ctx, dbCtx, schema, c)
	if err != nil {
		result.Error = err.Error()
		return
	}
	if supporting := existingSupportingIndexes(c, infos); len(supporting) > 0 {
		result.Error = fmt.Sprintf("baseline has supporting indexes that cleanup did not remove: %s", strings.Join(supporting, ", "))
		return
	}
	result.replayTables, result.replayCandidates, err = captureReplayInputs(c, infos)
	if err != nil {
		result.Error = err.Error()
		return
	}
	result.MySQLBefore, err = explainJSON(ctx, sqlDB, c.SQL)
	if err != nil {
		result.Error = err.Error()
		return
	}
	result.AnalysisBefore, err = runAnalysis(analyzer, dbCtx, c.SQL)
	if err != nil {
		result.Error = err.Error()
		return
	}
	result.AnalysisCandidateFingerprint = analysisCandidateFingerprint(result.AnalysisBefore)
	result.AnalysisCandidateMatch = result.AnalysisCandidateFingerprint == result.CandidateIndexFingerprint
	result.InternalBaselineRaw, result.InternalCandidateRaw, err = internalRaw(ctx, dbCtx, c, infos)
	if err != nil {
		result.Error = err.Error()
		return
	}
	if !opts.ExplainOnly {
		result.BeforeTiming, err = measure(ctx, sqlDB, c.SQL, opts.Warmups, opts.Runs)
		if err != nil {
			result.Error = err.Error()
			return
		}
	}
	for _, index := range c.CandidateIndexes {
		if err := createIndex(ctx, sqlDB, schema, index); err != nil {
			result.Error = err.Error()
			return
		}
		dbCtx.InvalidateTableInfo(schema, index.Table)
	}
	if err := analyzeTables(ctx, sqlDB, schema, c); err != nil {
		result.Error = err.Error()
		return
	}
	invalidateCaseTables(dbCtx, schema, c)
	result.MySQLAfter, err = explainJSON(ctx, sqlDB, c.SQL)
	if err != nil {
		result.Error = err.Error()
		return
	}
	result.AnalysisAfter, err = runAnalysis(analyzer, dbCtx, c.SQL)
	if err != nil {
		result.Error = err.Error()
		return
	}
	if !opts.ExplainOnly {
		result.AfterTiming, err = measure(ctx, sqlDB, c.SQL, opts.Warmups, opts.Runs)
		if err != nil {
			result.Error = err.Error()
			return
		}
	}
	result.MySQLCostUnavailable, err = mysqlCostAvailability(c, result.MySQLBefore, result.MySQLAfter)
	if err != nil {
		result.Error = err.Error()
		return
	}
	result.DirectionMatch = result.MySQLCostUnavailable ||
		sign(result.MySQLBefore.QueryCost-result.MySQLAfter.QueryCost) == sign(result.InternalBaselineRaw.TotalCost-result.InternalCandidateRaw.TotalCost)
	result.MySQLUsedCandidates = mysqlUsedCandidateIndexes(result.MySQLAfter.Accesses, c.CandidateIndexes)
	result.InternalUsedCandidates = internalUsedCandidateIndexes(result.InternalCandidateRaw.UsedIndexes, c.CandidateIndexes)
	result.IndexUsageMatch = equalStrings(result.MySQLUsedCandidates, result.InternalUsedCandidates)
	result.OutputRowsEqual = result.InternalBaselineRaw.OutputRows == result.InternalCandidateRaw.OutputRows
	result.ChecksumOK = opts.ExplainOnly || result.BeforeTiming.Checksum == result.AfterTiming.Checksum
	if result.InternalBaselineRaw.TotalCost <= 0 || result.InternalCandidateRaw.TotalCost <= 0 {
		result.Error = "one or more required internal costs are unavailable or non-positive"
		return
	}
	if !result.MySQLCostUnavailable {
		result.RatioErrorPct = ratioError(result.InternalCandidateRaw.TotalCost/result.InternalBaselineRaw.TotalCost, result.MySQLAfter.QueryCost/result.MySQLBefore.QueryCost)
	}
	if !opts.ExplainOnly {
		result.RuntimeErrorPct = ratioError(result.InternalCandidateRaw.TotalCost/result.InternalBaselineRaw.TotalCost, result.AfterTiming.MedianMS/result.BeforeTiming.MedianMS)
	}
	result.Status = "PASS"
	if !result.DirectionMatch || !result.IndexUsageMatch || !result.OutputRowsEqual || !result.ChecksumOK {
		result.Status = "CHECK"
	}
	return result
}

func prepareLocalFixture(ctx context.Context, db *sql.DB, target, source string) error {
	for i, stmt := range prepareLocalFixtureStatements(target, source) {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("prepare local fixture statement %d: %w", i+1, err)
		}
	}
	return nil
}

func prepareLocalFixtureStatements(target, source string) []string {
	return []string{
		"DROP TABLE IF EXISTS " + q(target) + ".gc_events",
		"DROP TABLE IF EXISTS " + q(target) + ".gc_logs",
		"DROP TABLE IF EXISTS " + q(target) + ".gc_orders",
		"DROP TABLE IF EXISTS " + q(target) + ".gc_users",
		"CREATE TABLE " + q(target) + ".gc_users (id bigint NOT NULL, name varchar(64) NOT NULL, city varchar(64) NOT NULL, age int NOT NULL, status tinyint NOT NULL, created_at datetime NOT NULL, bio varchar(255) NOT NULL, PRIMARY KEY (id)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci STATS_PERSISTENT=1 STATS_AUTO_RECALC=0 STATS_SAMPLE_PAGES=1000",
		"CREATE TABLE " + q(target) + ".gc_orders (id bigint NOT NULL, user_id bigint NOT NULL, status varchar(16) NOT NULL, amount decimal(12,2) NOT NULL, created_at datetime NOT NULL, note varchar(255) NOT NULL, PRIMARY KEY (id)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci STATS_PERSISTENT=1 STATS_AUTO_RECALC=0 STATS_SAMPLE_PAGES=1000",
		"CREATE TABLE " + q(target) + ".gc_logs (id bigint NOT NULL, user_id bigint NOT NULL, level varchar(16) NOT NULL, log_text varchar(255) NOT NULL, created_at datetime NOT NULL, PRIMARY KEY (id)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci STATS_PERSISTENT=1 STATS_AUTO_RECALC=0 STATS_SAMPLE_PAGES=1000",
		"CREATE TABLE " + q(target) + ".gc_events (id bigint NOT NULL, user_id bigint NULL, parent_event_id bigint NULL, event_type varchar(16) NOT NULL, created_at datetime NOT NULL, attributes json NOT NULL, priority varchar(16) GENERATED ALWAYS AS (JSON_UNQUOTE(JSON_EXTRACT(attributes, '$.priority'))) STORED, PRIMARY KEY (id, created_at)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci STATS_PERSISTENT=1 STATS_AUTO_RECALC=0 STATS_SAMPLE_PAGES=1000 PARTITION BY RANGE COLUMNS(created_at) (PARTITION p2024q1 VALUES LESS THAN ('2024-04-01'), PARTITION p2024q2 VALUES LESS THAN ('2024-07-01'), PARTITION p2024q3 VALUES LESS THAN ('2024-10-01'), PARTITION p2024q4 VALUES LESS THAN ('2025-01-01'), PARTITION pmax VALUES LESS THAN (MAXVALUE))",
		"INSERT INTO " + q(target) + ".gc_users SELECT id, name, city, age, status, created_at, bio FROM " + q(source) + ".users",
		"INSERT INTO " + q(target) + ".gc_orders SELECT id, user_id, status, amount, created_at, note FROM " + q(source) + ".orders",
		"INSERT INTO " + q(target) + ".gc_logs SELECT id, user_id, level, log_text, created_at FROM " + q(source) + ".logs",
		"INSERT INTO " + q(target) + ".gc_events (id, user_id, parent_event_id, event_type, created_at, attributes) SELECT id, IF(MOD(id, 97) = 0, NULL, user_id), IF(MOD(id - 1, 50) = 0, NULL, id - 1), status, created_at, JSON_OBJECT('priority', IF(amount >= 9000, 'HIGH', IF(amount >= 5000, 'MEDIUM', 'LOW')), 'source', 'order') FROM " + q(source) + ".orders",
		"ANALYZE TABLE " + q(target) + ".gc_users, " + q(target) + ".gc_orders, " + q(target) + ".gc_logs, " + q(target) + ".gc_events",
	}
}

func collectTableInfos(ctx context.Context, dbCtx *gunyudb.DBContext, schema string, c benchCase) (map[relation.Key]*gunyudb.TableInfo, error) {
	infos := map[relation.Key]*gunyudb.TableInfo{}
	for _, table := range caseTables(c) {
		info, err := dbCtx.GetTableInfo(schema, table)
		if err != nil {
			return nil, err
		}
		infos[tableRelationKey(schema, table)] = info
	}
	return infos, nil
}

func internalRaw(ctx context.Context, dbCtx *gunyudb.DBContext, c benchCase, infos map[relation.Key]*gunyudb.TableInfo) (rawPlan, rawPlan, error) {
	return internalRawWithOptions(ctx, dbCtx, c, infos, cost.DefaultGlobalOptimizeOptions())
}

func internalRawWithOptions(ctx context.Context, dbCtx *gunyudb.DBContext, c benchCase, infos map[relation.Key]*gunyudb.TableInfo, options cost.OptimizeOptions) (rawPlan, rawPlan, error) {
	return internalRawWithCandidates(ctx, dbCtx, c, infos, options, nil)
}

func internalRawWithCandidates(ctx context.Context, dbCtx *gunyudb.DBContext, c benchCase, infos map[relation.Key]*gunyudb.TableInfo, options cost.OptimizeOptions, recorded []candidateIndexSnapshot) (rawPlan, rawPlan, error) {
	stmt, err := parser.ParseOneStmt(c.SQL)
	if err != nil {
		return rawPlan{}, rawPlan{}, err
	}
	custom := parser.ConvertTiDBStmtToCustom(stmt)
	vt, err := bindVirtualTable(infos, custom)
	if err != nil {
		return rawPlan{}, rawPlan{}, err
	}
	logical, err := cost.BuildLogicalQuery(custom, vt)
	if err != nil {
		return rawPlan{}, rawPlan{}, err
	}
	backend := cost.NewInternalWhatIfBackend(dbCtx, infos)
	baseline := cost.NewPhysicalDesign(infos)
	before, err := backend.Optimize(ctx, logical, baseline, options)
	if err != nil {
		return rawPlan{}, rawPlan{}, err
	}
	candidate := baseline.Clone()
	for _, spec := range c.CandidateIndexes {
		info := lookupTableInfo(infos, spec.Table)
		if info == nil {
			return rawPlan{}, rawPlan{}, fmt.Errorf("missing table info for %s", spec.Table)
		}
		index, err := info.BuildVirtualIndex(spec.Table, spec.Columns, spec.Unique)
		if err != nil {
			return rawPlan{}, rawPlan{}, err
		}
		index.Name = spec.Name
		if recorded != nil {
			found := false
			for _, input := range recorded {
				if input.Table == spec.Table && input.Name == spec.Name && input.IsUnique == spec.Unique && equalStrings(input.Columns, spec.Columns) && input.Stats != nil {
					stats := *input.Stats
					index.Statistics = &stats
					found = true
					break
				}
			}
			if !found {
				return rawPlan{}, rawPlan{}, fmt.Errorf("missing recorded candidate input for %s.%s", spec.Table, spec.Name)
			}
		}
		td := lookupDesignTable(candidate, infos, spec.Table)
		if td == nil {
			return rawPlan{}, rawPlan{}, fmt.Errorf("missing design for %s", spec.Table)
		}
		td.AddedIndexes = append(td.AddedIndexes, index)
	}
	after, err := backend.Optimize(ctx, logical, candidate, options)
	if err != nil {
		return rawPlan{}, rawPlan{}, err
	}
	return rawFromEstimate(before), rawFromEstimate(after), nil
}

func runAnalysis(analyzer *gunyuoptimizer.Optimizer, dbCtx *gunyudb.DBContext, sqlText string) (*gunyuoptimizer.OptimizeResult, error) {
	if analyzer == nil || dbCtx == nil {
		return nil, fmt.Errorf("analyzer or database context is unavailable")
	}
	result, err := analyzer.Analyze(dbCtx, sqlText)
	if err != nil {
		return nil, fmt.Errorf("run public Analyze: %w", err)
	}
	return result, nil
}

func analysisCandidateFingerprint(result *gunyuoptimizer.OptimizeResult) string {
	if result == nil {
		return ""
	}
	seen := map[string]bool{}
	var indexes []benchIndex
	for _, issue := range result.Issues {
		if issue == nil {
			continue
		}
		for _, suggestion := range issue.Suggestions {
			if suggestion == nil || suggestion.Table == "" || len(suggestion.IndexColumns) == 0 || len(suggestion.Actions) == 0 {
				continue
			}
			pureCreate := true
			for _, action := range suggestion.Actions {
				if action == nil || (action.Type != gunyuoptimizer.SugCreateIndex && action.Type != gunyuoptimizer.SugCoveringIndex) {
					pureCreate = false
					break
				}
			}
			if !pureCreate {
				continue
			}
			index := benchIndex{Table: suggestion.Table, Columns: append([]string(nil), suggestion.IndexColumns...)}
			key := candidateIndexFingerprint([]benchIndex{index})
			if seen[key] {
				continue
			}
			seen[key] = true
			indexes = append(indexes, index)
		}
	}
	if len(indexes) == 0 {
		return ""
	}
	return candidateIndexFingerprint(indexes)
}

func providerFromInfos(infos map[relation.Key]*gunyudb.TableInfo) columnProvider {
	p := columnProvider{columns: map[string][]string{}, pk: map[string][]string{}}
	tableCounts := map[string]int{}
	for key := range infos {
		tableCounts[key.Table]++
	}
	for key, info := range infos {
		cols := info.GetColumnNamesL()
		pks := info.GetPrimaryKeyColumns(key.Database, key.Table)
		p.columns[key.Encode()] = cols
		p.pk[key.Encode()] = pks
		if tableCounts[key.Table] == 1 {
			p.columns[key.Table] = cols
			p.pk[key.Table] = pks
		}
	}
	return p
}

func rawFromEstimate(plan *cost.QueryPlanEstimate) rawPlan {
	if plan == nil {
		return rawPlan{}
	}
	return rawPlan{
		Valid: plan.Valid, TotalCost: plan.TotalCost, StartupCost: plan.StartupCost,
		OutputRows: plan.OutputRows, RowsExamined: plan.RowsExamined, PlanDigest: plan.PlanDigest,
		UsedIndexes: plan.UsedIndexes, Confidence: plan.Confidence, Warnings: plan.Warnings,
		Unsupported: plan.Unsupported, Root: plan.Root,
	}
}

func explainJSON(ctx context.Context, db *sql.DB, sqlText string) (mysqlPlan, error) {
	var raw string
	if err := db.QueryRowContext(ctx, "EXPLAIN FORMAT=JSON "+sqlText).Scan(&raw); err != nil {
		return mysqlPlan{}, err
	}
	var doc any
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&doc); err != nil {
		return mysqlPlan{}, err
	}
	plan := mysqlPlan{Raw: doc}
	plan.QueryCost = mysqlStatementQueryCost(doc)
	plan.Accesses = collectAccesses(doc)
	seen := map[string]bool{}
	for _, access := range plan.Accesses {
		if access.Key != "" && !seen[access.Key] {
			seen[access.Key] = true
			plan.UsedKeys = append(plan.UsedKeys, access.Key)
		}
	}
	sort.Strings(plan.UsedKeys)
	return plan, nil
}

func mysqlStatementQueryCost(v any) float64 {
	if root, ok := v.(map[string]any); ok {
		if queryBlock, ok := root["query_block"].(map[string]any); ok {
			if _, topLevelSet := queryBlock["union_result"]; topLevelSet {
				if cost, ok := findSetOperationQueryCost(queryBlock); ok {
					return cost
				}
			}
			if costInfo, ok := queryBlock["cost_info"].(map[string]any); ok {
				if value := asFloat(costInfo["query_cost"]); value > 0 {
					return value
				}
			}
		}
	}
	return findQueryCost(v)
}

func findSetOperationQueryCost(v any) (float64, bool) {
	switch t := v.(type) {
	case map[string]any:
		if result, ok := t["union_result"].(map[string]any); ok {
			specifications, _ := result["query_specifications"].([]any)
			if len(specifications) > 0 {
				total := float64(0)
				for _, specification := range specifications {
					total += mysqlStatementQueryCost(specification)
				}
				return total, total > 0
			}
		}
		for _, child := range t {
			if cost, ok := findSetOperationQueryCost(child); ok {
				return cost, true
			}
		}
	case []any:
		for _, child := range t {
			if cost, ok := findSetOperationQueryCost(child); ok {
				return cost, true
			}
		}
	}
	return 0, false
}

func collectAccesses(v any) []explainAccess {
	var out []explainAccess
	var walk func(any)
	walk = func(x any) {
		switch t := x.(type) {
		case map[string]any:
			if table, ok := t["table"].(map[string]any); ok {
				out = append(out, accessFromTable(table))
			}
			for _, child := range t {
				walk(child)
			}
		case []any:
			for _, child := range t {
				walk(child)
			}
		}
	}
	walk(v)
	return out
}

func accessFromTable(table map[string]any) explainAccess {
	access := explainAccess{
		Table:               asString(table["table_name"]),
		AccessType:          asString(table["access_type"]),
		Key:                 asString(table["key"]),
		RowsExaminedPerScan: asInt64(table["rows_examined_per_scan"]),
		RowsProducedPerJoin: asInt64(table["rows_produced_per_join"]),
	}
	if parts, ok := table["used_key_parts"].([]any); ok {
		for _, part := range parts {
			access.UsedKeyParts = append(access.UsedKeyParts, asString(part))
		}
	}
	return access
}

func findQueryCost(v any) float64 {
	switch t := v.(type) {
	case map[string]any:
		if costInfo, ok := t["cost_info"].(map[string]any); ok {
			if value := asFloat(costInfo["query_cost"]); value > 0 {
				return value
			}
		}
		for _, child := range t {
			if value := findQueryCost(child); value > 0 {
				return value
			}
		}
	case []any:
		for _, child := range t {
			if value := findQueryCost(child); value > 0 {
				return value
			}
		}
	}
	return 0
}

func measure(ctx context.Context, db *sql.DB, sqlText string, warmups, runs int) (timing, error) {
	orderSensitive, err := queryHasResultOrder(sqlText)
	if err != nil {
		return timing{}, err
	}
	last := timing{OrderSensitive: orderSensitive}
	for i := 0; i < warmups+runs; i++ {
		start := time.Now()
		rows, checksum, err := consumeQuery(ctx, db, sqlText, orderSensitive)
		if err != nil {
			return timing{}, err
		}
		elapsed := float64(time.Since(start).Microseconds()) / 1000
		if i >= warmups {
			last.Runs = append(last.Runs, elapsed)
			last.Rows = rows
			last.Checksum = checksum
		}
	}
	last.summarize()
	return last, nil
}

func consumeQuery(ctx context.Context, db *sql.DB, sqlText string, orderSensitive bool) (int64, string, error) {
	rows, err := db.QueryContext(ctx, sqlText)
	if err != nil {
		return 0, "", err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return 0, "", err
	}
	values := make([]any, len(cols))
	scan := make([]any, len(cols))
	for i := range values {
		scan[i] = &values[i]
	}
	h := fnv.New64a()
	var count int64
	var rowFingerprints []string
	for rows.Next() {
		if err := rows.Scan(scan...); err != nil {
			return 0, "", err
		}
		count++
		rowHash := fnv.New64a()
		for _, rawValue := range values {
			if rawValue == nil {
				_, _ = rowHash.Write([]byte{0})
				continue
			}
			var value []byte
			switch typed := rawValue.(type) {
			case []byte:
				value = typed
			case string:
				value = []byte(typed)
			case time.Time:
				value = []byte(typed.Format(time.RFC3339Nano))
			default:
				value = []byte(fmt.Sprint(typed))
			}
			if value == nil {
				value = []byte{}
			}
			_, _ = rowHash.Write([]byte{1})
			var size [8]byte
			binary.LittleEndian.PutUint64(size[:], uint64(len(value)))
			_, _ = rowHash.Write(size[:])
			_, _ = rowHash.Write(value)
		}
		rowFingerprints = append(rowFingerprints, fmt.Sprintf("%016x", rowHash.Sum64()))
	}
	if err := rows.Err(); err != nil {
		return 0, "", err
	}
	if !orderSensitive {
		sort.Strings(rowFingerprints)
	}
	for _, fp := range rowFingerprints {
		_, _ = h.Write([]byte(fp))
		_, _ = h.Write([]byte{0})
	}
	return count, fmt.Sprintf("%016x", h.Sum64()), nil
}

func (t *timing) summarize() {
	if len(t.Runs) == 0 {
		return
	}
	values := append([]float64(nil), t.Runs...)
	sort.Float64s(values)
	t.MinMS = values[0]
	t.MaxMS = values[len(values)-1]
	t.MedianMS = percentile(values, 0.5)
	t.P95MS = percentile(values, 0.95)
	var sum float64
	for _, v := range values {
		sum += v
	}
	mean := sum / float64(len(values))
	var variance float64
	for _, v := range values {
		delta := v - mean
		variance += delta * delta
	}
	if mean > 0 {
		t.CV = math.Sqrt(variance/float64(len(values))) / mean
	}
}

func percentile(values []float64, p float64) float64 {
	if len(values) == 0 {
		return 0
	}
	pos := p * float64(len(values)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return values[lo]
	}
	return values[lo]*(float64(hi)-pos) + values[hi]*(pos-float64(lo))
}

func dropGCIndexes(ctx context.Context, db *sql.DB, schema string) error {
	rows, err := db.QueryContext(ctx, `SELECT TABLE_NAME, INDEX_NAME
		FROM information_schema.statistics
		WHERE TABLE_SCHEMA = ? AND LEFT(TABLE_NAME, 3) = 'gc_' AND LEFT(INDEX_NAME, 7) = 'idx_gc_'
		GROUP BY TABLE_NAME, INDEX_NAME`, schema)
	if err != nil {
		return err
	}
	defer rows.Close()
	type index struct{ table, name string }
	var indexes []index
	for rows.Next() {
		var item index
		if err := rows.Scan(&item.table, &item.name); err != nil {
			return err
		}
		indexes = append(indexes, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	sort.Slice(indexes, func(i, j int) bool {
		if indexes[i].table != indexes[j].table {
			return indexes[i].table < indexes[j].table
		}
		return indexes[i].name < indexes[j].name
	})
	for _, item := range indexes {
		if _, err := db.ExecContext(ctx, "DROP INDEX "+q(item.name)+" ON "+q(schema)+"."+q(item.table)); err != nil {
			return err
		}
	}
	return nil
}

func verifyRequiredTables(ctx context.Context, db *sql.DB, schema string, cases []benchCase) error {
	seen := map[string]bool{}
	for _, c := range cases {
		for _, table := range caseTables(c) {
			seen[table] = true
		}
	}
	if len(seen) == 0 {
		return nil
	}
	required := sortedSetKeys(seen)
	placeholders := make([]string, len(required))
	args := make([]any, 0, len(required)+1)
	args = append(args, schema)
	for i, table := range required {
		placeholders[i] = "?"
		args = append(args, table)
	}
	query := "SELECT TABLE_NAME FROM information_schema.tables WHERE TABLE_SCHEMA = ? AND LOWER(TABLE_NAME) IN (" + strings.Join(placeholders, ", ") + ")"
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("check required tables in schema %s: %w", schema, err)
	}
	defer rows.Close()
	present := map[string]bool{}
	for rows.Next() {
		var tableName string
		if err := rows.Scan(&tableName); err != nil {
			return fmt.Errorf("scan required table in schema %s: %w", schema, err)
		}
		present[strings.ToLower(tableName)] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate required tables in schema %s: %w", schema, err)
	}
	var missing []string
	for _, table := range required {
		if !present[table] {
			missing = append(missing, table)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required table(s) in schema %s: %s; pass -prepare-local-from <source_schema> (for example -prepare-local-from %s) to initialize gc_* fixture tables",
			schema, strings.Join(missing, ", "), schema)
	}
	return nil
}

func analyzeTables(ctx context.Context, db *sql.DB, schema string, c benchCase) error {
	tables := caseTables(c)
	if len(tables) == 0 {
		return nil
	}
	quoted := make([]string, 0, len(tables))
	for _, table := range tables {
		quoted = append(quoted, q(schema)+"."+q(table))
	}
	rows, err := db.QueryContext(ctx, "ANALYZE TABLE "+strings.Join(quoted, ", "))
	if err != nil {
		return err
	}
	defer rows.Close()
	var failures []string
	for rows.Next() {
		var tableName, op, msgType, msgText sql.NullString
		if err := rows.Scan(&tableName, &op, &msgType, &msgText); err != nil {
			return fmt.Errorf("scan ANALYZE TABLE output: %w", err)
		}
		if strings.EqualFold(strings.TrimSpace(msgType.String), "error") {
			failures = append(failures, fmt.Sprintf("%s: %s", tableName.String, msgText.String))
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read ANALYZE TABLE output: %w", err)
	}
	if len(failures) > 0 {
		return fmt.Errorf("ANALYZE TABLE failed: %s", strings.Join(failures, "; "))
	}
	return nil
}

func createIndex(ctx context.Context, db *sql.DB, schema string, index benchIndex) error {
	cols := make([]string, 0, len(index.Columns))
	for _, col := range index.Columns {
		cols = append(cols, q(col))
	}
	create := "CREATE INDEX "
	if index.Unique {
		create = "CREATE UNIQUE INDEX "
	}
	_, err := db.ExecContext(ctx, create+q(index.Name)+" ON "+q(schema)+"."+q(index.Table)+" ("+strings.Join(cols, ", ")+")")
	return err
}

func invalidateCaseTables(dbCtx *gunyudb.DBContext, schema string, c benchCase) {
	if dbCtx == nil {
		return
	}
	for _, table := range caseTables(c) {
		dbCtx.InvalidateTableInfo(schema, table)
	}
}

func existingCandidateIndexes(ctx context.Context, db *sql.DB, schema string, indexes []benchIndex) ([]string, error) {
	var present []string
	for _, index := range indexes {
		var count int
		err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.statistics
			WHERE table_schema = ? AND table_name = ? AND index_name = ?`, schema, index.Table, index.Name).Scan(&count)
		if err != nil {
			return nil, fmt.Errorf("check candidate index %s.%s: %w", index.Table, index.Name, err)
		}
		if count > 0 {
			present = append(present, index.Table+"."+index.Name)
		}
	}
	sort.Strings(present)
	return present, nil
}

func existingSupportingIndexes(c benchCase, infos map[relation.Key]*gunyudb.TableInfo) []string {
	seen := map[string]bool{}
	for _, candidate := range c.CandidateIndexes {
		info := lookupTableInfo(infos, candidate.Table)
		if info == nil {
			continue
		}
		for _, existing := range info.GetVirtualIndexes() {
			if existing == nil || existing.IsPrimary || len(existing.ColumnsL) < len(candidate.Columns) {
				continue
			}
			matches := true
			for i, column := range candidate.Columns {
				if !strings.EqualFold(existing.ColumnsL[i], strings.TrimSpace(column)) {
					matches = false
					break
				}
			}
			if matches {
				seen[normalizedIndexRef(candidate.Table, existing.Name)] = true
			}
		}
	}
	return sortedSetKeys(seen)
}

func caseTables(c benchCase) []string {
	seen := map[string]bool{}
	for _, table := range c.Tables {
		seen[strings.ToLower(table)] = true
	}
	for _, index := range c.CandidateIndexes {
		seen[strings.ToLower(index.Table)] = true
	}
	var result []string
	for table := range seen {
		result = append(result, table)
	}
	sort.Strings(result)
	return result
}

func candidateIndexFingerprint(indexes []benchIndex) string {
	parts := make([]string, 0, len(indexes))
	for _, index := range indexes {
		columns := make([]string, len(index.Columns))
		for i, column := range index.Columns {
			columns[i] = strings.ToLower(strings.TrimSpace(column))
		}
		part := strings.ToLower(strings.TrimSpace(index.Table)) + "(" + strings.Join(columns, ",") + ")"
		if index.Unique {
			part += ":unique"
		}
		parts = append(parts, part)
	}
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:8])
}

func collectEnvironment(ctx context.Context, db *sql.DB, schema string) (environment, error) {
	env := environment{Schema: schema, GoVersion: runtime.Version(), Variables: map[string]string{}, Rows: map[string]int64{}}
	if buildInfo, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range buildInfo.Settings {
			switch setting.Key {
			case "vcs.revision":
				env.VCSRevision = setting.Value
			case "vcs.modified":
				env.VCSModified = setting.Value == "true"
			}
		}
	}
	if env.VCSRevision == "" {
		if output, err := exec.CommandContext(ctx, "git", "rev-parse", "HEAD").Output(); err == nil {
			env.VCSRevision = strings.TrimSpace(string(output))
		}
		if output, err := exec.CommandContext(ctx, "git", "status", "--porcelain").Output(); err == nil {
			env.VCSModified = len(strings.TrimSpace(string(output))) > 0
		}
	}
	if err := db.QueryRowContext(ctx, "SELECT VERSION()").Scan(&env.MySQL); err != nil {
		return env, err
	}
	for _, name := range []string{"hostname", "port", "optimizer_switch", "innodb_buffer_pool_size", "join_buffer_size", "read_rnd_buffer_size", "sort_buffer_size", "tmp_table_size", "max_heap_table_size", "transaction_isolation", "sql_mode"} {
		var value string
		if err := db.QueryRowContext(ctx, "SELECT @@"+name).Scan(&value); err == nil {
			env.Variables[name] = value
		}
	}
	for _, table := range []string{"gc_users", "gc_orders", "gc_logs", "gc_events"} {
		var rows int64
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+q(schema)+"."+q(table)).Scan(&rows); err == nil {
			env.Rows[table] = rows
		}
	}
	return env, nil
}

func writeCaseFiles(output string, result caseResult) error {
	if err := writeJSON(filepath.Join(output, "cases", result.Case.ID+".json"), result); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(output, "cases", result.Case.ID+".md"), []byte(caseMarkdown(result)), 0o644); err != nil {
		return err
	}
	return nil
}

func writeSummary(output string, env environment, results []caseResult) error {
	var b strings.Builder
	fmt.Fprintf(&b, "# Global Cost Comparison 测试报告\n\n")
	fmt.Fprintf(&b, "- run_id: `%s`\n- schema: `%s`\n- MySQL: `%s`\n- Go: `%s`\n- VCS revision: `%s`\n- VCS modified: `%t`\n- started_at: `%s`\n- finished_at: `%s`\n- rows: `%v`\n\n", env.RunID, env.Schema, env.MySQL, env.GoVersion, env.VCSRevision, env.VCSModified, env.StartedAt, env.FinishedAt, env.Rows)
	pass, check, errors := 0, 0, 0
	cleanupFailures, baselineRestoreFailures := 0, 0
	var ratio, runtime []float64
	for _, r := range results {
		switch r.Status {
		case "PASS":
			pass++
		case "ERROR":
			errors++
		default:
			check++
		}
		if r.RatioErrorPct > 0 {
			ratio = append(ratio, r.RatioErrorPct)
		}
		if r.RuntimeErrorPct > 0 {
			runtime = append(runtime, r.RuntimeErrorPct)
		}
		if !r.CleanupOK {
			cleanupFailures++
		}
		if r.MySQLBefore.QueryCost > 0 && !r.BaselineRestored {
			baselineRestoreFailures++
		}
	}
	fmt.Fprintf(&b, "## 汇总\n\n")
	fmt.Fprintf(&b, "| 指标 | 结果 |\n|---|---:|\n| 用例数 | %d |\n| PASS | %d |\n| CHECK/ERROR | %d |\n| ERROR | %d |\n| cleanup failures | %d |\n| baseline restore failures | %d |\n| ratio error median | %.1f%% |\n| ratio error p90 | %.1f%% |\n| runtime ratio error median | %.1f%% |\n\n", len(results), pass, check+errors, errors, cleanupFailures, baselineRestoreFailures, median(ratio), p90(ratio), median(runtime))
	fmt.Fprintf(&b, "## 用例结果\n\n")
	fmt.Fprintf(&b, "| 用例 | 类型 | 状态 | MySQL前 | MySQL后 | Raw基线 | Raw候选 | Before ms | After ms | Ratio error | Runtime error | Cleanup | Baseline restored |\n")
	fmt.Fprintf(&b, "|---|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---|---|\n")
	for _, r := range results {
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %.2f | %.2f | %.3f | %.3f | %.1f%% | %.1f%% | %t | %t |\n", r.Case.ID, r.Case.Title, r.Status, mysqlCostLabel(r.MySQLBefore.QueryCost, r.MySQLCostUnavailable), mysqlCostLabel(r.MySQLAfter.QueryCost, r.MySQLCostUnavailable), r.InternalBaselineRaw.TotalCost, r.InternalCandidateRaw.TotalCost, r.BeforeTiming.MedianMS, r.AfterTiming.MedianMS, r.RatioErrorPct, r.RuntimeErrorPct, r.CleanupOK, r.BaselineRestored)
	}
	return os.WriteFile(filepath.Join(output, "summary.md"), []byte(b.String()), 0644)
}

func caseMarkdown(r caseResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s %s\n\n", r.Case.ID, r.Case.Title)
	fmt.Fprintf(&b, "## SQL 与候选索引\n\n```sql\n%s;\n", strings.TrimSuffix(r.Case.SQL, ";"))
	for _, index := range r.Case.CandidateIndexes {
		fmt.Fprintf(&b, "CREATE INDEX %s ON %s (%s);\n", index.Name, index.Table, strings.Join(index.Columns, ", "))
	}
	fmt.Fprintf(&b, "```\n\n- candidate index fingerprint: `%s`\n\n", r.CandidateIndexFingerprint)
	fmt.Fprintf(&b, "- Analyze candidate fingerprint: `%s`\n- Analyze candidate matches case: `%t`\n\n", r.AnalysisCandidateFingerprint, r.AnalysisCandidateMatch)
	fmt.Fprintf(&b, "## 计划对比\n\n| 指标 | MySQL Before | Internal Raw Before | Internal Raw After | MySQL Actual After |\n|---|---:|---:|---:|---:|\n")
	fmt.Fprintf(&b, "| total/query cost | %s | %.2f | %.2f | %s |\n", mysqlCostLabel(r.MySQLBefore.QueryCost, r.MySQLCostUnavailable), r.InternalBaselineRaw.TotalCost, r.InternalCandidateRaw.TotalCost, mysqlCostLabel(r.MySQLAfter.QueryCost, r.MySQLCostUnavailable))
	fmt.Fprintf(&b, "| output rows |  | %d | %d |  |\n", r.InternalBaselineRaw.OutputRows, r.InternalCandidateRaw.OutputRows)
	fmt.Fprintf(&b, "| rows examined |  | %d | %d |  |\n", r.InternalBaselineRaw.RowsExamined, r.InternalCandidateRaw.RowsExamined)
	if r.AnalysisBefore != nil && r.AnalysisBefore.WhatIf != nil {
		fmt.Fprintf(&b, "\n## Public WhatIf（索引前）\n\n- status: `%s`\n- confidence: `%.3f`\n- baseline: `%.2f`\n- candidate: `%.2f`\n",
			r.AnalysisBefore.WhatIf.Status, r.AnalysisBefore.WhatIf.Confidence,
			r.AnalysisBefore.WhatIf.Baseline.TotalCost, r.AnalysisBefore.WhatIf.Candidate.TotalCost)
	}
	fmt.Fprintf(&b, "\n## 执行数据\n\n| 指标 | Before | After |\n|---|---:|---:|\n")
	fmt.Fprintf(&b, "| median ms | %.3f | %.3f |\n| p95 ms | %.3f | %.3f |\n| rows | %d | %d |\n", r.BeforeTiming.MedianMS, r.AfterTiming.MedianMS, r.BeforeTiming.P95MS, r.AfterTiming.P95MS, r.BeforeTiming.Rows, r.AfterTiming.Rows)
	fmt.Fprintf(&b, "\n## 偏差\n\n| 指标 | 结果 |\n|---|---:|\n| direction match | %t |\n| index usage match | %t |\n| raw ratio error | %.1f%% |\n| runtime ratio error | %.1f%% |\n| checksum ok | %t |\n| cleanup ok | %t |\n| baseline restored | %t |\n", r.DirectionMatch, r.IndexUsageMatch, r.RatioErrorPct, r.RuntimeErrorPct, r.ChecksumOK, r.CleanupOK, r.BaselineRestored)
	if r.Error != "" {
		fmt.Fprintf(&b, "\n## Error\n\n```text\n%s\n```\n", r.Error)
	}
	return b.String()
}

func writeJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0644)
}

func selectCases(cases []benchCase, only string) []benchCase {
	if strings.TrimSpace(only) == "" {
		return cases
	}
	want := map[string]bool{}
	for _, item := range strings.Split(only, ",") {
		want[strings.ToUpper(strings.TrimSpace(item))] = true
	}
	var result []benchCase
	for _, c := range cases {
		if want[strings.ToUpper(c.ID)] {
			result = append(result, c)
		}
	}
	return result
}

func mysqlUsedCandidateIndexes(accesses []explainAccess, indexes []benchIndex) []string {
	wantByName := make(map[string]string, len(indexes))
	for _, index := range indexes {
		wantByName[strings.ToLower(strings.TrimSpace(index.Name))] = normalizedIndexRef(index.Table, index.Name)
	}
	seen := map[string]bool{}
	for _, access := range accesses {
		for _, usedIndex := range mysqlAccessIndexNames(access.Key) {
			if name := wantByName[strings.ToLower(usedIndex)]; name != "" {
				seen[name] = true
			}
		}
	}
	return sortedSetKeys(seen)
}

func mysqlAccessIndexNames(key string) []string {
	key = strings.TrimSpace(key)
	open := strings.IndexByte(key, '(')
	if open < 0 || !strings.HasSuffix(key, ")") {
		return []string{key}
	}
	switch strings.ToLower(strings.TrimSpace(key[:open])) {
	case "union", "intersect", "sort_union":
	default:
		return []string{key}
	}

	parts := splitIndexMergeParts(key[open+1 : len(key)-1])
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		result = append(result, mysqlAccessIndexNames(part)...)
	}
	return result
}

func splitIndexMergeParts(value string) []string {
	var result []string
	depth, start := 0, 0
	for i, r := range value {
		switch r {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				result = append(result, strings.TrimSpace(value[start:i]))
				start = i + 1
			}
		}
	}
	result = append(result, strings.TrimSpace(value[start:]))
	return result
}

func internalUsedCandidateIndexes(used []cost.IndexRef, indexes []benchIndex) []string {
	want := candidateIndexNames(indexes)
	seen := map[string]bool{}
	for _, index := range used {
		name := normalizedIndexRef(index.Table, index.Name)
		if want[name] {
			seen[name] = true
		}
	}
	return sortedSetKeys(seen)
}

func candidateIndexNames(indexes []benchIndex) map[string]bool {
	result := make(map[string]bool, len(indexes))
	for _, index := range indexes {
		result[normalizedIndexRef(index.Table, index.Name)] = true
	}
	return result
}

func normalizedIndexRef(table, index string) string {
	return strings.ToLower(strings.TrimSpace(table)) + "." + strings.ToLower(strings.TrimSpace(index))
}

func sortedSetKeys(values map[string]bool) []string {
	result := make([]string, 0, len(values))
	for value := range values {
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func baselinePlansEquivalent(before, restored mysqlPlan) bool {
	if before.QueryCost == 0 && restored.QueryCost == 0 {
		// MySQL 8.0 omits query_cost for UPDATE/DELETE EXPLAIN. Access shape
		// still proves whether candidate-index cleanup restored the baseline.
	} else if before.QueryCost <= 0 || restored.QueryCost <= 0 || ratioError(restored.QueryCost, before.QueryCost) > 10 {
		return false
	}
	if len(before.Accesses) != len(restored.Accesses) || !equalStrings(before.UsedKeys, restored.UsedKeys) {
		return false
	}
	for i := range before.Accesses {
		left, right := before.Accesses[i], restored.Accesses[i]
		if !strings.EqualFold(left.Table, right.Table) ||
			!strings.EqualFold(left.AccessType, right.AccessType) ||
			!strings.EqualFold(left.Key, right.Key) ||
			!equalStrings(left.UsedKeyParts, right.UsedKeyParts) {
			return false
		}
	}
	return true
}

// baselineRestoredAfterCleanup verifies that dropping candidate indexes restored
// the baseline physical access shape while tolerating benign MySQL optimizer
// tie-breaks (symmetric join-order flips, equivalent semi-join materialization vs
// duplicate weedout placeholders) and InnoDB buffer-pool residency cost shifts
// bounded by memory_block_read_cost (0.25) vs io_block_read_cost (1.0).
func baselineRestoredAfterCleanup(before, restored mysqlPlan) error {
	if before.QueryCost == 0 && restored.QueryCost == 0 {
		// MySQL 8.0 omits query_cost for UPDATE/DELETE EXPLAIN.
	} else if before.QueryCost <= 0 || restored.QueryCost <= 0 {
		return fmt.Errorf("query_cost availability changed: before=%.2f restored=%.2f", before.QueryCost, restored.QueryCost)
	} else {
		ratio := restored.QueryCost / before.QueryCost
		if ratio < 0.25 || ratio > 4.0 {
			return fmt.Errorf("query_cost drifted beyond cache-residency bound [0.25x, 4.0x]: before=%.2f restored=%.2f ratio=%.2fx",
				before.QueryCost, restored.QueryCost, ratio)
		}
	}
	beforeKeys := physicalUsedKeys(before.UsedKeys)
	restoredKeys := physicalUsedKeys(restored.UsedKeys)
	if !equalStrings(beforeKeys, restoredKeys) {
		return fmt.Errorf("used keys changed: before=%v restored=%v", beforeKeys, restoredKeys)
	}
	beforeAccesses := baseTableAccessSignatures(before.Accesses)
	restoredAccesses := baseTableAccessSignatures(restored.Accesses)
	if !equalStrings(beforeAccesses, restoredAccesses) {
		return fmt.Errorf("base-table accesses changed: before=%v restored=%v", beforeAccesses, restoredAccesses)
	}
	return nil
}

func isInternalMySQLIdentifier(name string) bool {
	trimmed := strings.TrimSpace(name)
	return len(trimmed) >= 2 && strings.HasPrefix(trimmed, "<") && strings.HasSuffix(trimmed, ">")
}

func physicalUsedKeys(keys []string) []string {
	var out []string
	for _, key := range keys {
		if isInternalMySQLIdentifier(key) {
			continue
		}
		out = append(out, strings.ToLower(strings.TrimSpace(key)))
	}
	sort.Strings(out)
	return out
}

func baseTableAccessSignatures(accesses []explainAccess) []string {
	var out []string
	for _, access := range accesses {
		if isInternalMySQLIdentifier(access.Table) {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(access.Key))
		if isInternalMySQLIdentifier(key) {
			key = ""
		}
		parts := make([]string, len(access.UsedKeyParts))
		for i, part := range access.UsedKeyParts {
			parts[i] = strings.ToLower(strings.TrimSpace(part))
		}
		sig := fmt.Sprintf("%s:%s:%s:(%s)",
			strings.ToLower(strings.TrimSpace(access.Table)),
			strings.ToLower(strings.TrimSpace(access.AccessType)),
			key,
			strings.Join(parts, ","),
		)
		out = append(out, sig)
	}
	sort.Strings(out)
	return out
}

func queryHasResultOrder(sqlText string) (bool, error) {
	stmt, err := parser.ParseOneStmt(sqlText)
	if err != nil {
		return false, fmt.Errorf("parse SQL for result-order checksum: %w", err)
	}
	converted := parser.ConvertTiDBStmtToCustom(stmt)
	switch node := converted.(type) {
	case *parser.SelectStmt:
		return node.OrderBy != nil && len(node.OrderBy.Items) > 0, nil
	case *parser.SetOprStmt:
		return node.OrderBy != nil && len(node.OrderBy.Items) > 0, nil
	default:
		return false, nil
	}
}

func isDMLCase(c benchCase) bool {
	stmt, err := parser.ParseOneStmt(c.SQL)
	if err != nil {
		return false
	}
	switch parser.ConvertTiDBStmtToCustom(stmt).(type) {
	case *parser.InsertStmt, *parser.UpdateStmt, *parser.DeleteStmt:
		return true
	default:
		return false
	}
}

func mysqlCostAvailability(c benchCase, before, after mysqlPlan) (bool, error) {
	if before.QueryCost > 0 && after.QueryCost > 0 {
		return false, nil
	}
	if isDMLCase(c) && before.QueryCost == 0 && after.QueryCost == 0 {
		return true, nil
	}
	return false, fmt.Errorf("case %s has incomplete MySQL before/after query costs", c.ID)
}

func mysqlCostLabel(costValue float64, unavailable bool) string {
	if unavailable {
		return "N/A"
	}
	return fmt.Sprintf("%.2f", costValue)
}

func ratioError(model, actual float64) float64 {
	if model <= 0 || actual <= 0 {
		return 0
	}
	return math.Abs(model-actual) / math.Max(actual, 1e-9) * 100
}

func sign(v float64) int {
	switch {
	case v > 0:
		return 1
	case v < 0:
		return -1
	default:
		return 0
	}
}

func median(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	values = append([]float64(nil), values...)
	sort.Float64s(values)
	return percentile(values, 0.5)
}

func p90(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	values = append([]float64(nil), values...)
	sort.Float64s(values)
	return percentile(values, 0.9)
}

func maxFloat(values []float64) float64 {
	maximum := float64(0)
	for _, value := range values {
		if value > maximum {
			maximum = value
		}
	}
	return maximum
}

func asString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case json.Number:
		return t.String()
	default:
		return ""
	}
}

func asFloat(v any) float64 {
	switch t := v.(type) {
	case string:
		f, _ := strconv.ParseFloat(t, 64)
		return f
	case json.Number:
		f, _ := t.Float64()
		return f
	case float64:
		return t
	default:
		return 0
	}
}

func asInt64(v any) int64 {
	switch t := v.(type) {
	case json.Number:
		n, _ := t.Int64()
		return n
	case float64:
		return int64(t)
	case string:
		n, _ := strconv.ParseInt(t, 10, 64)
		return n
	default:
		return 0
	}
}

func q(identifier string) string {
	return "`" + strings.ReplaceAll(identifier, "`", "``") + "`"
}

func exitf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
