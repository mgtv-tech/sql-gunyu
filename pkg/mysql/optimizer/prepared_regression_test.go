package optimizer

import (
	"context"
	"errors"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
)

func TestPreparedJoinFactsGainOnlineIndexEvidence(t *testing.T) {
	const sql = "SELECT u.id FROM users u JOIN orders o ON DATE(o.create_time) = u.create_time"
	for _, indexed := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing_index", true: "existing_index"}[indexed], func(t *testing.T) {
			p, err := NewOptimizer().PrepareAnalysis(context.Background(), sql, "en", WithAnalyzeDefaultDatabase("test"))
			if err != nil {
				t.Fatal(err)
			}
			if !p.completedChecks["join_static.on_op_col"] {
				t.Fatal("JOIN check was not prepared")
			}
			indexes := map[string][]string{}
			if indexed {
				indexes["idx_create_time"] = []string{"create_time"}
			}
			ctx := joinCoordinationContext(t, sql, map[string]joinCoordTable{
				"users":  {columns: []string{"id", "create_time"}, indexes: map[string][]string{"idx_users_create_time": {"create_time"}}},
				"orders": {columns: []string{"id", "create_time"}, indexes: indexes},
			}, map[string]explain.ExplainTableAccess{
				"users":  {AccessType: "ref", RowsExaminedPerScan: 10},
				"orders": {AccessType: "ALL", RowsExaminedPerScan: 20000, Filtered: 100},
			})
			ctx.completedChecks = p.completedChecks
			results := runConnectedRules(ctx, NewOptimizer().registry.executableRules())
			results = append(p.enrichStaticResults(ctx), results...)
			issues := (&diagnosticCoordinator{}).Process(ctx, results)
			ops := issuesOfType(issues, IssueJoinOnOpCol)
			if len(ops) != 1 {
				t.Fatalf("JOIN facts duplicated or lost: %+v", ops)
			}
			blocked := ops[0].DetailRef != nil && ops[0].DetailRef.ID == OptJoinBlockedExistingIndexDetail.ID
			if blocked != indexed {
				t.Fatalf("indexed=%v detail=%+v", indexed, ops[0].DetailRef)
			}
			if indexed && (ops[0].DetailRef.Args["Index"] != "idx_create_time" || ops[0].AccessType != "ALL" || ops[0].Rows != 20000 || len(issuesOfType(issues, IssueJoinFullScan)) != 0) {
				t.Fatalf("lost JOIN evidence or retained duplicate scan: %+v", ops[0])
			}
		})
	}
}

func TestPreparedExplainEvidenceBeforeOnlineContext(t *testing.T) {
	for _, rows := range [][]ExplainRow{{{ID: 1}}, {}} {
		p := &PreparedAnalysis{rows: rows}
		metadata, native := p.OnlineEvidenceStatus()
		if metadata != analysis.ExecutionStatusSkipped || native != analysis.ExecutionStatusPartial {
			t.Fatalf("completed traditional evidence lost: metadata=%s native=%s", metadata, native)
		}
	}
	p := &PreparedAnalysis{}
	_, native := p.OnlineEvidenceStatus()
	if native != analysis.ExecutionStatusSkipped {
		t.Fatalf("invented native evidence: %s", native)
	}
	p.explainErr = errors.New("traditional explain failed")
	_, native = p.OnlineEvidenceStatus()
	if native != analysis.ExecutionStatusFailed {
		t.Fatalf("lost collection failure: %s", native)
	}
}
