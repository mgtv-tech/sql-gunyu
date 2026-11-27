//go:build mysql_integration

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"testing"
	"time"

	"github.com/mgtv-tech/sql-gunyu/internal/mysqltestenv"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	gunyudb "github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type qualificationObservation struct {
	Epochs                             []qualificationEpoch
	CreateIndexMS, DropIndexMS         []float64
	CandidateInputs                    []candidateIndexSnapshot
	Design                             benchCase
	Case                               string
	InternalBefore, InternalAfter      rawPlan
	NativeBefore, NativeAfter          mysqlPlan
	ReadBefore, ReadAfter              *timing
	WriteBeforeMS, WriteAfterMS        *float64
	NativePlanChanged, IndexUsageMatch bool
	NativeRegressionAvoided            bool
	InternalImproved, RuntimeRegressed bool
	RuntimeScope                       string
}

// TestIndexDesignQualification never bootstraps a server or selects a fallback DSN.
// Mutation and runtime execution require separate, explicit opt-ins.
func TestIndexDesignQualification(t *testing.T) {
	dsn, _ := mysqltestenv.IntegrationDSN()
	if dsn == "" {
		t.Skip("explicit disposable MySQL DSN is absent")
	}
	expectedVersion := os.Getenv("SQL_GUNYU_PHASE3D_VERSION")
	cfg, err := validateQualificationPreflight(qualificationPreflightConfig{
		DSN:             dsn,
		Mutate:          os.Getenv("SQL_GUNYU_PHASE3D_MUTATE"),
		ExpectedVersion: expectedVersion,
	})
	if err != nil {
		t.Fatal(err)
	}
	runtimeEnabled := os.Getenv("SQL_GUNYU_PHASE3D_RUNTIME") == "1"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cfg.Timeout = 5 * time.Second
	cfg.ReadTimeout = 10 * time.Second
	cfg.WriteTimeout = 10 * time.Second
	cfg.MultiStatements = false
	conn, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal("open MySQL connection failed")
	}
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})
	var version string
	if err := conn.QueryRowContext(ctx, "SELECT VERSION()").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != expectedVersion {
		t.Fatalf("engine version %q differs from selected profile %q", version, expectedVersion)
	}
	var existing int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=?", cfg.DBName).Scan(&existing); err != nil {
		t.Fatal(err)
	}
	if existing != 0 {
		t.Fatal("refusing to modify a nonempty schema")
	}
	if _, err := conn.ExecContext(ctx, "SET SESSION max_execution_time=5000"); err != nil {
		t.Fatal(err)
	}
	gormDB, err := gorm.Open(mysql.New(mysql.Config{Conn: conn}), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	observations := []qualificationObservation{}
	snapshots := map[string]tableInfoSnapshot{}
	publicReports := map[string]*analysis.AnalyzeResult{}
	observedJoinRows := map[string]int64{}
	publicValidations := map[string]qualificationPublicValidation{}
	// Register cleanup before any CREATE. The empty-schema preflight establishes
	// ownership of these exact names even if a CREATE response is interrupted.
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		cleanupErr := qualificationCleanup(cleanupCtx, conn, cfg.DBName)
		cleanupOK := cleanupErr == nil
		if cleanupErr != nil {
			t.Error(cleanupErr)
		}
		report := struct {
			Version, Model, Scope string
			CleanupOK             bool
			Observations          []qualificationObservation
			Tables                map[string]tableInfoSnapshot
			PublicReports         map[string]*analysis.AnalyzeResult
			ObservedJoinRows      map[string]int64
			PublicValidations     map[string]qualificationPublicValidation
		}{version, cost.RecommendationModelVersion, "13 designs at 2000 orders / 6000 items; public policy tests at 20000 / 60000 rows; no production or version-matrix qualification", cleanupOK, observations, snapshots, publicReports, observedJoinRows, publicValidations}
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			t.Error(err)
			return
		}
		if path := os.Getenv("SQL_GUNYU_PHASE3D_OUTPUT"); path != "" {
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				t.Error(err)
				return
			}
			_, writeErr := f.Write(data)
			closeErr := f.Close()
			if writeErr != nil || closeErr != nil {
				t.Errorf("write report: %v %v", writeErr, closeErr)
			}
		} else {
			t.Log(string(data))
		}
	})
	for _, ddl := range []string{
		"CREATE TABLE p3d_orders (id INT PRIMARY KEY,user_id INT NOT NULL,status INT NOT NULL,serial_no INT NOT NULL,amount INT NOT NULL,note VARCHAR(80),KEY idx_user(user_id)) ENGINE=InnoDB",
		"CREATE TABLE p3d_items (id INT PRIMARY KEY,sku_id INT NOT NULL,price INT NOT NULL,qty INT NOT NULL) ENGINE=InnoDB",
	} {
		if _, err := conn.ExecContext(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	for _, fixture := range []struct {
		table string
		rows  int
	}{{qualificationOrders, 2000}, {qualificationItems, 6000}} {
		for start := 1; start <= fixture.rows; start += 200 {
			if _, err := conn.ExecContext(ctx, qualificationInsert(fixture.table, start, start+199)); err != nil {
				t.Fatal(err)
			}
		}
		var rows int
		if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+fixture.table).Scan(&rows); err != nil || rows != fixture.rows {
			t.Fatalf("fixture rows=%d want=%d error=%v", rows, fixture.rows, err)
		}
	}

	// Freeze the same collected statistics for every design. Native ANALYZE below
	// must not change the model inputs between the UNION comparisons.
	baselineCase := qualificationCases()[0]
	baselineCtx := gunyudb.NewDBContext(ctx, gormDB)
	baselineCtx.Schema = cfg.DBName
	invalidateCaseTables(baselineCtx, cfg.DBName, baselineCase)
	if err := analyzeTables(ctx, conn, cfg.DBName, baselineCase); err != nil {
		t.Fatal(err)
	}
	infos, err := collectTableInfos(ctx, baselineCtx, cfg.DBName, baselineCase)
	if err != nil {
		t.Fatal(err)
	}
	for _, info := range infos {
		snapshot := snapshotTableInfo(info)
		snapshot.Meta.Schema = cfg.DBName
		snapshot.Stats.Database = cfg.DBName
		snapshot.Stats.PageSamples = info.Stats.PageSamples
		snapshot.OmittedSamplePages = 0
		snapshots[info.GetTableName()] = snapshot
	}
	for _, c := range qualificationCases() {
		cleanupFailed := false
		t.Run(c.ID, func(t *testing.T) {
			caseCtx, stop := context.WithTimeout(ctx, 45*time.Second)
			defer stop()
			dbCtx := gunyudb.NewDBContext(caseCtx, gormDB)
			dbCtx.Schema = cfg.DBName
			invalidateCaseTables(dbCtx, cfg.DBName, c)
			if err := analyzeTables(caseCtx, conn, cfg.DBName, c); err != nil {
				t.Fatal(err)
			}

			before, after, err := internalRawWithOptions(caseCtx, dbCtx, c, infos, cost.RecommendationOptimizeOptions())
			if err != nil || !before.Valid || !after.Valid {
				t.Fatalf("internal evaluation failed: %v before=%v after=%v", err, before.Unsupported, after.Unsupported)
			}
			if before.OutputRows != after.OutputRows || math.IsNaN(after.TotalCost) || math.IsInf(after.TotalCost, 0) || after.TotalCost < 0 || after.TotalCost > before.TotalCost+1e-6 {
				t.Fatal("invalid or nonmonotonic whole-query estimates")
			}
			observation := qualificationObservation{Design: c, Case: c.ID, InternalBefore: before, InternalAfter: after, InternalImproved: after.TotalCost < before.TotalCost, RuntimeScope: "not authorized; read/write runtime and DDL duration unknown"}
			_, observation.CandidateInputs, err = captureReplayInputs(c, infos)
			if err != nil {
				t.Fatal(err)
			}
			observation.NativeBefore, err = explainJSON(caseCtx, conn, c.SQL)
			if err != nil {
				t.Fatal(err)
			}
			if runtimeEnabled {
				observation.RuntimeScope = "ABBA epochs, each one warmup plus seven SELECT consumptions; 14 samples per design; one rolled-back 100-row UPDATE per design; measured index CREATE/DROP durations"
				read, err := qualificationMeasure(caseCtx, conn, c.SQL)
				if err != nil {
					t.Fatal(err)
				}
				observation.ReadBefore = &read
				write, err := qualificationWrite(caseCtx, conn, c.CandidateIndexes[0].Table)
				if err != nil {
					t.Fatal(err)
				}
				observation.WriteBeforeMS = &write
			}
			created := []benchIndex{}
			t.Cleanup(func() {
				cleanupCtx, stop := context.WithTimeout(context.Background(), 30*time.Second)
				defer stop()
				for i := len(created) - 1; i >= 0; i-- {
					index := created[i]
					if _, err := conn.ExecContext(cleanupCtx, "DROP INDEX "+index.Name+" ON "+index.Table); err != nil {
						cleanupFailed = true
						t.Errorf("index cleanup failed: %v", err)
					}
				}
				present, err := existingCandidateIndexes(cleanupCtx, conn, cfg.DBName, c.CandidateIndexes)
				if err != nil || len(present) > 0 {
					cleanupFailed = true
					t.Errorf("index leftover audit failed: %v %v", present, err)
				}
				invalidateCaseTables(dbCtx, cfg.DBName, c)
			})
			for _, index := range c.CandidateIndexes {
				start := time.Now()
				if err := createIndex(caseCtx, conn, cfg.DBName, index); err != nil {
					t.Fatal(err)
				}
				created = append(created, index)
				observation.CreateIndexMS = append(observation.CreateIndexMS, float64(time.Since(start).Microseconds())/1000)
			}
			if err := analyzeTables(caseCtx, conn, cfg.DBName, c); err != nil {
				t.Fatal(err)
			}
			observation.NativeAfter, err = explainJSON(caseCtx, conn, c.SQL)
			if err != nil {
				t.Fatal(err)
			}
			observation.NativePlanChanged = !baselinePlansEquivalent(observation.NativeBefore, observation.NativeAfter)
			observation.IndexUsageMatch = qualificationIndexUsageMatches(c, after, observation.NativeAfter)
			if runtimeEnabled {
				read, err := qualificationMeasure(caseCtx, conn, c.SQL)
				if err != nil {
					t.Fatal(err)
				}
				observation.ReadAfter = &read
				if read.Rows != observation.ReadBefore.Rows || read.Checksum != observation.ReadBefore.Checksum {
					t.Fatal("physical design changed query results")
				}
				observation.RuntimeRegressed = read.MedianMS > observation.ReadBefore.MedianMS
				write, err := qualificationWrite(caseCtx, conn, c.CandidateIndexes[0].Table)
				if err != nil {
					t.Fatal(err)
				}
				observation.WriteAfterMS = &write
				if err := qualificationReverseEpochs(caseCtx, conn, cfg.DBName, c, &created, &observation); err != nil {
					t.Fatal(err)
				}
			}
			observation.NativeRegressionAvoided = qualificationNativeRegressionAvoided(
				c, after, observation.NativeAfter, observation.NativePlanChanged,
				observation.ReadBefore, observation.ReadAfter, observation.Epochs,
			)
			observations = append(observations, observation)
			// Mismatch is evidence of a qualification gap, never a warning-only pass,
			// unless consistent ABBA runtime evidence proves native adoption regressed
			// latency and the internal model avoided every native-adopted candidate index.
			if !observation.IndexUsageMatch {
				if observation.NativeRegressionAvoided {
					t.Logf("native adopted regressive candidate index(es) (ABBA median %.3f -> %.3f ms); internal model avoided them",
						observation.ReadBefore.MedianMS, observation.ReadAfter.MedianMS)
				} else {
					t.Error(formatQualificationMismatchDiagnostic(c, after, observation.NativeAfter,
						runtimeEnabled, observation.ReadBefore, observation.ReadAfter, observation.Epochs))
				}
			}
		})
		if cleanupFailed {
			break
		}
	}

	if runtimeEnabled {
		for _, probe := range []struct{ name, query string }{
			{"orders_a", "SELECT COUNT(*) FROM p3d_orders WHERE note LIKE 'prefix-a%' AND amount>15"},
			{"orders_b", "SELECT COUNT(*) FROM p3d_orders WHERE note LIKE 'prefix-b%' AND amount BETWEEN 40 AND 90"},
			{"items_a", "SELECT COUNT(*) FROM p3d_items WHERE price>=10 AND price<22"},
			{"items_b", "SELECT COUNT(*) FROM p3d_items WHERE qty=5 AND price<18"},
		} {
			var rows int64
			if err := conn.QueryRowContext(ctx, probe.query).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			observedJoinRows[probe.name] = rows
		}
	}
	// The read-only public pipeline runs after all candidate indexes are removed.
	for _, c := range qualificationCases() {
		if c.ID != "low_ndv_covering" && c.ID != "complement_both" {
			continue
		}
		t.Run("public_"+c.ID, func(t *testing.T) {
			report, err := qualificationPublicAnalysis(ctx, cfg.FormatDSN(), c.SQL, false)
			publicReports[c.ID] = report
			if err != nil {
				t.Error(err)
			}
		})
	}
	// Grow only after the original qualification and its input snapshot. Public
	// defaults must be exercised above their size gate, not by lowering policy.
	for _, fixture := range []struct {
		table      string
		start, end int
	}{
		{qualificationOrders, 2001, 20000}, {qualificationItems, 6001, 60000},
	} {
		for start := fixture.start; start <= fixture.end; start += 200 {
			if _, err := conn.ExecContext(ctx, qualificationInsert(fixture.table, start, start+199)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := analyzeTables(ctx, conn, cfg.DBName, baselineCase); err != nil {
		t.Fatal(err)
	}
	for _, c := range qualificationCases() {
		if c.ID != "low_ndv_covering" && c.ID != "complement_both" {
			continue
		}
		t.Run("public_scaled_"+c.ID, func(t *testing.T) {
			report, err := qualificationPublicAnalysis(ctx, cfg.FormatDSN(), c.SQL, true)
			publicReports["scaled_"+c.ID] = report
			if err != nil {
				t.Fatal(err)
			}
			publicValidations[c.ID] = qualificationValidatePublicDesign(t, ctx, conn, cfg.DBName, c, report, runtimeEnabled)
		})
	}
	t.Run("complementary_design", func(t *testing.T) {
		plans := map[string]qualificationObservation{}
		for _, o := range observations {
			plans[o.Case] = o
		}
		both, ok := plans["complement_both"]
		if !ok || !both.IndexUsageMatch {
			t.Fatal("complementary design was not verified")
		}
		for _, name := range []string{"complement_sku", "complement_price"} {
			single, ok := plans[name]
			if !ok || both.InternalBefore.TotalCost != single.InternalBefore.TotalCost || both.InternalAfter.TotalCost >= single.InternalAfter.TotalCost {
				t.Fatalf("combined design did not beat %s on identical inputs", name)
			}
		}
		if len(both.NativeAfter.UsedKeys) != 2 || len(both.InternalAfter.UsedIndexes) != 2 {
			t.Fatal("both complementary indexes must actually be used")
		}
	})
}
func qualificationWrite(ctx context.Context, conn *sql.DB, table string) (float64, error) {
	update := ""
	audit := ""
	switch table {
	case qualificationOrders:
		update = "UPDATE p3d_orders SET status=1-status,serial_no=serial_no+2000,note=CONCAT(note,'x') WHERE id<=100"
		audit = "SELECT COUNT(*) FROM p3d_orders WHERE status<>IF(MOD(id,20)=0,1,0) OR serial_no<>id OR NOT (note <=> IF(MOD(id,97)=0,NULL,CONCAT(IF(MOD(id,3)=0,'prefix-b','prefix-a'),'-',LPAD(id,4,'0'))))"
	case qualificationItems:
		update = "UPDATE p3d_items SET sku_id=sku_id+1,price=price+1,qty=qty+1 WHERE id<=100"
		audit = "SELECT COUNT(*) FROM p3d_items WHERE sku_id<>MOD(id,300) OR price<>MOD(FLOOR(id/7),50) OR qty<>MOD(id,5)+1"
	default:
		return 0, fmt.Errorf("write probe table is not harness-owned")
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	start := time.Now()
	result, execErr := tx.ExecContext(ctx, update)
	elapsed := float64(time.Since(start).Microseconds()) / 1000
	rollbackErr := tx.Rollback()
	if execErr != nil {
		return 0, execErr
	}
	if rollbackErr != nil {
		return 0, rollbackErr
	}
	rows, err := result.RowsAffected()
	if err != nil || rows != 100 {
		return 0, fmt.Errorf("write probe affected %d rows, error=%v", rows, err)
	}
	var changed int
	if err := conn.QueryRowContext(ctx, audit).Scan(&changed); err != nil || changed != 0 {
		return 0, fmt.Errorf("write probe rollback verification failed: count=%d error=%v", changed, err)
	}
	return elapsed, nil
}

// TestRecordedDesignReplay verifies that private synthetic evidence can be replayed
// without a database. It is an explicit opt-in, not an accuracy oracle.
func TestRecordedDesignReplay(t *testing.T) {
	path := os.Getenv("SQL_GUNYU_PHASE3D_REPLAY")
	if path == "" {
		t.Skip("explicit synthetic replay evidence is absent")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var report struct {
		Tables       map[string]tableInfoSnapshot
		Model        string
		Observations []qualificationObservation
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&report); err != nil {
		t.Fatal(err)
	}
	if report.Model != cost.RecommendationModelVersion {
		t.Fatal("replay evidence belongs to a different recommendation model revision")
	}
	designs := make([]benchCase, 0, len(report.Observations))
	for _, observation := range report.Observations {
		if observation.Case != observation.Design.ID {
			t.Fatal("replay case identity differs from its design")
		}
		designs = append(designs, observation.Design)
	}
	if len(report.Tables) != 2 || !qualificationReplayMatrixComplete(designs) {
		t.Fatal("incomplete replay inputs")
	}
	samples := map[string][]*gunyudb.PageSample{}
	for name, snapshot := range report.Tables {
		if snapshot.Stats == nil {
			t.Fatal("replay statistics are absent")
		}
		samples[name] = snapshot.Stats.PageSamples
	}
	infos, err := restoreTableInfos(report.Tables)
	if err != nil {
		t.Fatal(err)
	}
	for key, info := range infos {
		info.Stats.PageSamples = samples[key.Table]
	}
	for _, observation := range report.Observations {
		t.Run(observation.Case, func(t *testing.T) {
			if len(observation.CandidateInputs) != len(observation.Design.CandidateIndexes) {
				t.Fatal("replay candidate inputs are incomplete")
			}
			before, after, err := internalRawWithCandidates(context.Background(), nil, observation.Design, infos, cost.RecommendationOptimizeOptions(), observation.CandidateInputs)
			if err != nil {
				t.Fatal(err)
			}
			for i, pair := range [][2]rawPlan{{before, observation.InternalBefore}, {after, observation.InternalAfter}} {
				if math.Abs(pair[0].TotalCost-pair[1].TotalCost) > 1e-8 || pair[0].OutputRows != pair[1].OutputRows || pair[0].PlanDigest != pair[1].PlanDigest {
					t.Errorf("replay design %d changed: cost %f/%f rows %d/%d digest %s/%s", i, pair[0].TotalCost, pair[1].TotalCost, pair[0].OutputRows, pair[1].OutputRows, pair[0].PlanDigest, pair[1].PlanDigest)
				}
			}
		})
	}
}
