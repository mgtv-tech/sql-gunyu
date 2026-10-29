//go:build mysql_integration

package main

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	gunyumysql "git.imgo.tv/ft/sql-gunyu/pkg/mysql"
)

type qualificationEpoch struct {
	Design string
	Read   timing
}
type qualificationPublicValidation struct {
	Design                    benchCase
	NativeBefore, NativeAfter mysqlPlan
	ReadBefore, ReadAfter     *timing
	CreateIndexMS             []float64
	AllRecommendedIndexesUsed bool
	RuntimeScope              string
	RuntimeRegressed          bool
}

func qualificationValidatePublicDesign(t *testing.T, ctx context.Context, conn *sql.DB, schema string, c benchCase, report *analysis.AnalyzeResult, runtimeEnabled bool) qualificationPublicValidation {
	t.Helper()
	indexes, err := qualificationApprovedIndexes(report, schema)
	if err != nil {
		t.Fatal(err)
	}
	if c.ID == "complement_both" && len(indexes) != 2 {
		t.Fatal("public complementary design must retain both branch indexes")
	}
	c.CandidateIndexes = indexes
	present, err := existingCandidateIndexes(ctx, conn, schema, indexes)
	if err != nil || len(present) != 0 {
		t.Fatal("public validation refuses existing candidate indexes")
	}
	// Preflight establishes ownership even if a CREATE response is interrupted.
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		present, err := existingCandidateIndexes(cleanupCtx, conn, schema, indexes)
		if err != nil {
			t.Error(err)
			return
		}
		for _, index := range indexes {
			found := false
			for _, name := range present {
				found = found || name == index.Table+"."+index.Name
			}
			if found {
				if _, err := conn.ExecContext(cleanupCtx, "DROP INDEX "+index.Name+" ON "+index.Table); err != nil {
					t.Error(err)
				}
			}
		}
		left, err := existingCandidateIndexes(cleanupCtx, conn, schema, indexes)
		if err != nil || len(left) != 0 {
			t.Errorf("public design cleanup failed: %v %v", left, err)
		}
	})
	o := qualificationPublicValidation{Design: c, RuntimeScope: "not authorized"}
	o.NativeBefore, err = explainJSON(ctx, conn, c.SQL)
	if err != nil {
		t.Fatal(err)
	}
	if runtimeEnabled {
		read, err := qualificationMeasure(ctx, conn, c.SQL)
		if err != nil {
			t.Fatal(err)
		}
		o.ReadBefore = &read
	}
	for _, index := range indexes {
		start := time.Now()
		if err := createIndex(ctx, conn, schema, index); err != nil {
			t.Fatal(err)
		}
		o.CreateIndexMS = append(o.CreateIndexMS, float64(time.Since(start).Microseconds())/1000)
	}
	if err := analyzeTables(ctx, conn, schema, c); err != nil {
		t.Fatal(err)
	}
	o.NativeAfter, err = explainJSON(ctx, conn, c.SQL)
	if err != nil {
		t.Fatal(err)
	}
	o.AllRecommendedIndexesUsed = true
	for _, index := range indexes {
		used := false
		for _, key := range o.NativeAfter.UsedKeys {
			used = used || key == index.Name
		}
		if !used {
			o.AllRecommendedIndexesUsed = false
			t.Errorf("native plan did not use approved index %s", index.Name)
		}
	}
	if runtimeEnabled {
		read, err := qualificationMeasure(ctx, conn, c.SQL)
		if err != nil {
			t.Fatal(err)
		}
		o.ReadAfter = &read
		if read.Rows != o.ReadBefore.Rows || read.Checksum != o.ReadBefore.Checksum {
			t.Fatal("approved design changed query results")
		}
		o.RuntimeScope = "one warmup plus seven SELECT samples per design; approved generated definitions; no library-side DDL"
		o.RuntimeRegressed = read.MedianMS > o.ReadBefore.MedianMS
	}
	return o
}

// qualificationReverseEpochs completes an ABBA sequence without optimizer hints.
// The caller owns the index list and must clean up even after a failed DDL.
func qualificationReverseEpochs(ctx context.Context, conn *sql.DB, schema string, c benchCase, created *[]benchIndex, observation *qualificationObservation) error {
	observation.Epochs = []qualificationEpoch{{"baseline", *observation.ReadBefore}, {"candidate", *observation.ReadAfter}}
	candidate, err := qualificationMeasure(ctx, conn, c.SQL)
	if err != nil {
		return err
	}
	observation.Epochs = append(observation.Epochs, qualificationEpoch{"candidate", candidate})
	for len(*created) > 0 {
		index := (*created)[len(*created)-1]
		start := time.Now()
		if _, err := conn.ExecContext(ctx, "DROP INDEX "+index.Name+" ON "+index.Table); err != nil {
			return err
		}
		observation.DropIndexMS = append(observation.DropIndexMS, float64(time.Since(start).Microseconds())/1000)
		*created = (*created)[:len(*created)-1]
	}
	if err := analyzeTables(ctx, conn, schema, c); err != nil {
		return err
	}
	restored, err := explainJSON(ctx, conn, c.SQL)
	if err != nil {
		return err
	}
	if !baselinePlansEquivalent(observation.NativeBefore, restored) {
		return fmt.Errorf("baseline native plan was not restored")
	}
	present, err := existingCandidateIndexes(ctx, conn, schema, c.CandidateIndexes)
	if err != nil || len(present) > 0 {
		return fmt.Errorf("reverse epoch index audit failed: %v", err)
	}
	baseline, err := qualificationMeasure(ctx, conn, c.SQL)
	if err != nil {
		return err
	}
	observation.Epochs = append(observation.Epochs, qualificationEpoch{"baseline", baseline})
	for _, epoch := range observation.Epochs {
		if epoch.Read.Rows != observation.ReadBefore.Rows || epoch.Read.Checksum != observation.ReadBefore.Checksum {
			return fmt.Errorf("physical design changed results across ABBA epochs")
		}
	}
	observation.ReadBefore.Runs = append(observation.ReadBefore.Runs, baseline.Runs...)
	observation.ReadAfter.Runs = append(observation.ReadAfter.Runs, candidate.Runs...)
	observation.ReadBefore.summarize()
	observation.ReadAfter.summarize()
	observation.RuntimeRegressed = observation.ReadAfter.MedianMS > observation.ReadBefore.MedianMS
	return nil
}

// Public analysis must generate, evaluate and admit its own actions. The harness
// does not feed its supplied index designs into the Agent or execute its DDL.
func qualificationPublicAnalysis(ctx context.Context, dsn, query string, expectRecommendation bool) (*analysis.AnalyzeResult, error) {
	agent, err := gunyumysql.NewAgent(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("initialize public analysis agent failed")
	}
	defer agent.Close()
	report, err := agent.Analyze(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("public analysis failed: %w", err)
	}
	if err := report.ValidateReferences(); err != nil {
		return report, err
	}
	if !expectRecommendation {
		if len(report.Recommendations) != 0 {
			return report, fmt.Errorf("small-table policy unexpectedly admitted a recommendation")
		}
		for _, evaluation := range report.Assessment.Evaluations {
			for _, limitation := range evaluation.Limitations {
				if limitation.Code == "TABLE_BELOW_SIZE_THRESHOLD" {
					return report, nil
				}
			}
		}
		return report, fmt.Errorf("small-table rejection lacks its policy evidence")
	}
	if len(report.Assessment.Candidates) == 0 || len(report.Assessment.Evaluations) == 0 || len(report.Recommendations) == 0 {
		return report, fmt.Errorf("public pipeline did not generate, evaluate and admit an index recommendation")
	}
	evaluated := false
	for _, evaluation := range report.Assessment.Evaluations {
		if evaluation.Baseline == nil || evaluation.Candidate == nil || evaluation.Baseline.Plan == nil || evaluation.Candidate.Plan == nil {
			continue
		}
		before, after := evaluation.Baseline, evaluation.Candidate
		if before.Context.ModelIdentity != after.Context.ModelIdentity || before.Context.StatisticsIdentity != after.Context.StatisticsIdentity || before.Context.LogicalQueryFingerprint != after.Context.LogicalQueryFingerprint {
			return report, fmt.Errorf("public comparison changes its model, logical query or statistics")
		}
		if after.Plan.Summary.TotalCost < before.Plan.Summary.TotalCost {
			evaluated = true
		}
	}
	if !evaluated {
		return report, fmt.Errorf("public recommendation has no improving comparison")
	}
	return report, nil
}
