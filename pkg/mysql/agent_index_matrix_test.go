package mysql

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"slices"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/mysqlfixture"
)

func TestAgentIndexRecommendationMatrix(t *testing.T) {
	reviewReports := map[string]*analysis.AnalyzeResult{}
	for _, s := range indexmatrix.Select(t, os.Getenv("INDEX_CASE"), true) {
		t.Run(s.ID, func(t *testing.T) {
			if s.Review != nil {
				indexmatrix.LogReview(t, s, "./pkg/mysql", "TestAgentIndexRecommendationMatrix")
				report := runAgentIndexMatrix(t, s, 0)
				reviewReports[s.ID] = report
				checkAgentIndexReview(t, s, report)
				return
			}
			facts := indexmatrix.DataFacts(s)
			t.Logf("%s; profile=%s catalog=%s; visible=%s; facts=%+v; keys=%v; expect=%s; SQL=%s",
				s.ID, s.Profile, s.CatalogID(), indexmatrix.Visible(s), facts, s.Keys, s.Expect, s.SQL)
			report := runAgentIndexMatrix(t, s, facts.Rows)
			checkAgentIndexMatrix(t, s, report)
		})
	}
	checkAgentReviewPairs(t, reviewReports)
}

func runAgentIndexMatrix(t *testing.T, s indexmatrix.Scenario, rows int64) *analysis.AnalyzeResult {
	t.Helper()
	io := mysqlfixture.NewIO(t)
	// An I/O fixture for EXPLAIN plus the ordinary warmed table cache as the
	// metadata boundary. Parser, candidate generation, work model, search,
	// decision policy, and public report all execute in Agent.Analyze.
	cfg := db.DefaultTableInfoCacheConfig()
	cfg.SweepInterval = 0
	cache := db.NewTableInfoLayeredCache(cfg)
	t.Cleanup(cache.Close)
	infos := indexmatrix.Infos(s)
	for _, info := range infos {
		cache.SetTableInfo(info.Meta.Schema, info.Meta.Name, info)
	}
	if s.Review != nil {
		expectIndexReviewExplain(t, io, s, infos, indexmatrix.Version)
		// WHERE EXISTS / NOT EXISTS and positive IN subqueries read the pinned
		// session switches or heap limit during cost evaluation.
		if queryReadsOptimizerSession(t, s.SQL) {
			io.Mock.ExpectQuery("SELECT @@optimizer_switch AS optimizer_switch, @@SESSION.max_heap_table_size AS max_heap_table_size").
				WillReturnRows(sqlmock.NewRows([]string{"optimizer_switch", "max_heap_table_size"}).AddRow(s.SemijoinSwitches(), nil)).RowsWillBeClosed()
		}
	} else {
		mysqlfixture.ExpectCachedIndexMatrix(io, indexmatrix.Database, indexmatrix.Version, s.SQL, s.Access, rows)
	}
	catalog, err := buildLocaleCatalog(nil)
	if err != nil {
		t.Fatal(err)
	}
	agent := &Agent{opts: &agentOptions{language: "en", schema: indexmatrix.Database}, db: io.DB,
		optimizer: optimizer.NewOptimizer(), catalog: catalog, defaultDatabase: indexmatrix.Database,
		canonicalizer: relation.MustCanonicalizer(1), canonicalizerSet: true, tableCache: cache}
	agent.initializeServerVersion(context.Background())
	report, err := agent.Analyze(context.Background(), s.SQL, analysis.WithDiagnosticDetails(true),
		analysis.WithOptimizationTrace(true))
	if ioErr := io.Verify(); ioErr != nil {
		t.Errorf("synthetic I/O (%d calls): %v", io.Calls(), ioErr)
	}
	if err != nil {
		t.Errorf("Analyze: %+v", err)
	}
	if report == nil {
		t.Fatal("Analyze did not produce a report")
	}
	if err = mysqlfixture.CheckPublicReferences(report); err != nil {
		t.Errorf("public references: %v", err)
	}
	logAgentIndexEvidence(t, report)
	return report
}

func queryReadsOptimizerSession(t *testing.T, sql string) bool {
	t.Helper()
	parsed, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse matrix SQL: %v", err)
	}
	stmt, ok := parser.ConvertTiDBStmtToCustom(parsed).(*parser.SelectStmt)
	if !ok || stmt.Where == nil {
		return false
	}
	var hasSessionSubquery func(parser.ExprNode) bool
	hasSessionSubquery = func(expr parser.ExprNode) bool {
		switch node := expr.(type) {
		case nil:
			return false
		case *parser.ExistsSubqueryExpr:
			return true
		case *parser.PatternInExpr:
			return !node.Not && node.Sel != nil
		case *parser.BinaryOperationExpr:
			return hasSessionSubquery(node.L) || hasSessionSubquery(node.R)
		case *parser.UnaryOperationExpr:
			return hasSessionSubquery(node.V)
		case *parser.ParenthesesExpr:
			return hasSessionSubquery(node.Expr)
		default:
			return false
		}
	}
	return hasSessionSubquery(stmt.Where)
}

func logAgentIndexEvidence(t *testing.T, r *analysis.AnalyzeResult) {
	t.Helper()
	for _, c := range r.Assessment.Candidates {
		if c.Kind != "INDEX" {
			continue
		}
		var keys [][]string
		var ids []string
		for _, a := range c.Actions {
			if a.Index != nil {
				keys = append(keys, indexMatrixColumns(a.Index))
				ids = append(ids, a.ID)
			}
		}
		t.Logf("candidate %s actions=%v targets=%+v keys=%v disposition=%s reason=%s evals=%v",
			c.ID, ids, c.Targets, keys, c.Disposition, c.FinalDecision.ReasonCode, c.EvaluationIDs)
	}
	for _, e := range r.Assessment.Evaluations {
		var plans []any
		for _, a := range []*analysis.EvaluationAlternative{e.Baseline, e.Candidate} {
			if a == nil || a.Plan == nil {
				plans = append(plans, nil)
				continue
			}
			var hasSort *bool
			if a.Plan.Root != nil {
				sort := publicHasOperator(a.Plan.Root, "SORT")
				hasSort = &sort
			}
			plans = append(plans, struct {
				Summary     analysis.PlanSummary
				Accesses    []analysis.EstimatedAccess
				HasSort     *bool
				UsedActions []string
			}{a.Plan.Summary, a.Plan.Accesses, hasSort, a.UsedActionIDs})
		}
		raw, _ := json.Marshal(plans)
		t.Logf("evaluation %s status=%s reason=%s actions=%v plans=%s", e.ID, e.Status, e.Decision.ReasonCode, e.Scenario.ActionIDs, raw)
	}
	for _, r := range r.Recommendations {
		for _, a := range r.Actions {
			if a.Kind == "INDEX" {
				t.Logf("recommendation %s keys=%v statement=%+v execution=%+v assessments=%+v", r.ID, indexMatrixColumns(a.Definition.Index), a.Statement, a.Execution, r.Benefit.Assessments)
			}
		}
	}
}

func indexMatrixColumns(def *analysis.IndexDefinition) []string {
	if def == nil {
		return nil
	}
	var columns []string
	for _, key := range def.Keys {
		columns = append(columns, key.Column)
	}
	return columns
}

func matrixTarget(r *analysis.AnalyzeResult, target analysis.SQLTarget, table, block string) bool {
	return target.BindingStatus == "BOUND" && target.QueryBlockID == block && slices.ContainsFunc(r.Tables, func(t analysis.TableSnapshot) bool {
		return t.ID == target.TableID && t.Identity.Name == table && t.Identity.Schema == indexmatrix.Database
	})
}

func matrixCandidate(r *analysis.AnalyzeResult, key indexmatrix.Key) (*analysis.CandidateReport, *analysis.ActionDefinition) {
	for i := range r.Assessment.Candidates {
		c := &r.Assessment.Candidates[i]
		for j := range c.Actions {
			a := &c.Actions[j]
			if matrixTarget(r, a.Target, key.Table, "1") && slices.Equal(indexMatrixColumns(a.Index), key.Columns) {
				return c, a
			}
		}
	}
	return nil, nil
}

func independentMatrixEvaluation(r *analysis.AnalyzeResult, c *analysis.CandidateReport, action string) *analysis.EvaluationReport {
	if c == nil {
		return nil
	}
	for i := range r.Assessment.Evaluations {
		e := &r.Assessment.Evaluations[i]
		if slices.Contains(c.EvaluationIDs, e.ID) && e.Scenario.IndependentEvaluation &&
			slices.Equal(e.Scenario.ActionIDs, []string{action}) {
			return e
		}
	}
	return nil
}

func publicHasOperator(n *analysis.EstimatedPlanNode, op string) bool {
	if n == nil {
		return false
	}
	if n.Operator == op {
		return true
	}
	return slices.ContainsFunc(n.Inputs, func(input analysis.EstimatedPlanInput) bool { return publicHasOperator(input.Node, op) })
}

func matrixPlanAdopts(e *analysis.EvaluationReport, a *analysis.ActionDefinition) bool {
	if e == nil || e.Candidate == nil || e.Candidate.Plan == nil {
		return false
	}
	if len(e.Candidate.UsedActionIDs) > 0 && !slices.Contains(e.Candidate.UsedActionIDs, a.ID) {
		return false
	}
	return slices.ContainsFunc(e.Candidate.Plan.Accesses, func(access analysis.EstimatedAccess) bool {
		// This Agent matrix contains one physical occurrence per request.
		// The evaluation is selected through the block-qualified candidate
		// above. Group 17 separately checks block identity on plan evidence.
		return access.Target.BindingStatus == "BOUND" && access.Target.TableID == a.Target.TableID &&
			slices.Contains(access.UsedIndexes, a.Index.Name)
	})
}

func matrixCompare(t *testing.T, e *analysis.EvaluationReport) (*analysis.EstimatedPlan, *analysis.EstimatedPlan) {
	t.Helper()
	return matrixCompareWithConstraints(t, e, false)
}

func matrixCompareWithConstraints(t *testing.T, e *analysis.EvaluationReport, removesHint bool) (*analysis.EstimatedPlan, *analysis.EstimatedPlan) {
	t.Helper()
	if e == nil || e.Baseline == nil || e.Candidate == nil || e.Baseline.Plan == nil || e.Candidate.Plan == nil || e.Comparison == nil {
		t.Fatalf("missing independent whole-query comparison: %+v", e)
	}
	b, c := e.Baseline, e.Candidate
	candidateContext := c.Context
	if removesHint {
		candidateContext.ConstraintIdentity = b.Context.ConstraintIdentity
	}
	if b.Context != candidateContext || b.Context.Scope != "WHOLE_QUERY" || b.Context.Provider != analysis.CostProviderMySQLInternal ||
		b.Context.ModelIdentity.Revision == "" {
		t.Errorf("unmatched cost contexts: baseline=%+v candidate=%+v", b.Context, c.Context)
	}
	if b.Plan.Summary.OutputRows == nil || c.Plan.Summary.OutputRows == nil ||
		*b.Plan.Summary.OutputRows != *c.Plan.Summary.OutputRows {
		t.Errorf("access design changed logical output: baseline=%+v candidate=%+v", b.Plan.Summary, c.Plan.Summary)
	}
	return b.Plan, c.Plan
}

func matrixRecommendation(t *testing.T, r *analysis.AnalyzeResult, key indexmatrix.Key, want bool) {
	t.Helper()
	found := false
	_, candidateAction := matrixCandidate(r, key)
	for _, rec := range r.Recommendations {
		for _, a := range rec.Actions {
			if !matrixTarget(r, a.Target, key.Table, "1") || !slices.Equal(indexMatrixColumns(a.Definition.Index), key.Columns) {
				continue
			}
			found = true
			ddl := a.Execution.SQL
			parsed, parseErr := parser.ParseOneStmt(ddl)
			if parseErr != nil || a.Execution.Availability != "AVAILABLE" {
				t.Errorf("recommendation DDL for %s unavailable or invalid: %q %v", key, ddl, parseErr)
			} else if stmt, ok := parser.ConvertTiDBStmtToCustom(parsed).(*parser.CreateIndexStmt); !ok ||
				stmt.Table == nil || stmt.Table.Schema.L != indexmatrix.Database || stmt.Table.Name.L != key.Table ||
				!slices.Equal(ddlKeys(stmt), key.Columns) {
				t.Errorf("recommendation DDL target or ordered keys do not match %s: %q", key, ddl)
			}
			if rec.Benefit.Status != "QUANTIFIED" || candidateAction == nil || !slices.ContainsFunc(rec.Benefit.Assessments, func(b analysis.BenefitAssessment) bool {
				if b.Attribution != "EXACT_ACTION_SET" || !slices.Equal(b.ActionIDs, []string{a.ID}) {
					return false
				}
				for _, e := range r.Assessment.Evaluations {
					if e.ID != b.EvaluationID || e.Baseline == nil || e.Baseline.Plan == nil || !slices.Equal(e.Scenario.ActionIDs, []string{candidateAction.ID}) ||
						!matrixPlanAdopts(&e, candidateAction) {
						continue
					}
					return slices.ContainsFunc(b.Metrics, func(m analysis.MetricComparison) bool {
						return m.Metric == "MODEL_COST" && m.Status == "COMPARABLE" && m.Scope.Kind == "WHOLE_QUERY" &&
							m.Baseline != nil && m.Candidate != nil && *m.Candidate < *m.Baseline &&
							*m.Baseline == e.Baseline.Plan.Summary.TotalCost && *m.Candidate == e.Candidate.Plan.Summary.TotalCost &&
							m.Unit == e.Candidate.Context.ModelIdentity.Unit
					})
				}
				return false
			}) {
				t.Errorf("DDL %s lacks a quantified whole-query benefit linked to the exact adopted action: %+v", key, rec.Benefit)
			}
		}
	}
	if found != want {
		t.Errorf("recommendation %s present=%v want=%v", key, found, want)
	}
}

func ddlKeys(stmt *parser.CreateIndexStmt) []string {
	var cols []string
	for _, part := range stmt.IndexPartSpecList {
		if part.Column == nil {
			return nil
		}
		cols = append(cols, part.Column.Name.L)
	}
	return cols
}

func checkAgentIndexMatrix(t *testing.T, s indexmatrix.Scenario, r *analysis.AnalyzeResult) {
	t.Helper()
	pos := s.Role == "positive"
	f := indexmatrix.DataFacts(s)
	// A matrix design is matched by its bound physical relation, key order
	// and query block; the generated IDs are used only to follow references.
	eval := func(key indexmatrix.Key, adopted bool) (*analysis.CandidateReport, *analysis.EstimatedPlan, *analysis.EstimatedPlan) {
		t.Helper()
		c, a := matrixCandidate(r, key)
		if c == nil {
			t.Fatalf("missing bound candidate %s in query block 1", key)
		}
		e := independentMatrixEvaluation(r, c, a.ID)
		b, p := matrixCompare(t, e)
		if got := matrixPlanAdopts(e, a); got != adopted {
			t.Errorf("adoption=%v want %v for %s; decision=%s; evaluation=%s", got, adopted, key, c.FinalDecision.ReasonCode, e.Decision.ReasonCode)
		}
		return c, b, p
	}
	rows := func(p *analysis.EstimatedPlan, expected, examined, tolerance int64) {
		t.Helper()
		if p.Summary.OutputRows == nil || math.Abs(*p.Summary.OutputRows-float64(expected)) > float64(tolerance) ||
			p.Summary.RowsExamined == nil || math.Abs(*p.Summary.RowsExamined-float64(examined)) > float64(tolerance) {
			t.Errorf("wanted output=%d scan=%d (±%d): %+v", expected, examined, tolerance, p.Summary)
		}
	}
	noIndexDDL := func() {
		t.Helper()
		for _, rec := range r.Recommendations {
			for _, a := range rec.Actions {
				if a.Kind == "INDEX" && (a.Execution.Availability == "AVAILABLE" || rec.Benefit.Status == "QUANTIFIED") {
					t.Errorf("unexpected executable or quantified index %v: %+v", indexMatrixColumns(a.Definition.Index), a.Execution)
				}
			}
		}
	}
	evalReason := func(code string) bool {
		return slices.ContainsFunc(r.Assessment.Evaluations, func(e analysis.EvaluationReport) bool { return e.Decision.ReasonCode == code })
	}
	switch s.Group {
	case 2:
		prefix, _, p := eval(indexmatrix.PrefixKey, true)
		_, _, b := eval(indexmatrix.OrderKey, true)
		wantOut, wantScan := int64(20), f.Prefix
		if pos {
			wantScan = 20
		}
		if s.ID == "02-beyond" {
			wantOut = 0
		}
		rows(p, wantOut, f.Prefix, 1)
		rows(b, wantOut, wantScan, 1)
		if b.Summary.TotalCost >= p.Summary.TotalCost || prefix.FinalDecision.ReasonCode != "SUPERSEDED" {
			t.Error("ordered design should beat and supersede the filter-only proposal")
		}
		matrixRecommendation(t, r, indexmatrix.OrderKey, true)
	case 3:
		key := s.Keys[0]
		c, _, p := eval(key, true)
		if pos {
			rows(p, 20, 20, 1)
			matrixRecommendation(t, r, key, true)
		} else {
			rows(p, 20, f.Prefix, 1)
			if c.FinalDecision.ReasonCode != "CANDIDATE_NOT_SELECTED" && c.FinalDecision.ReasonCode != "SUPERSEDED" {
				t.Errorf("expected ascending full key to lose its order advantage: %+v", c.FinalDecision)
			}
			matrixRecommendation(t, r, key, false)
			matrixRecommendation(t, r, indexmatrix.PrefixKey, true)
		}
	case 4:
		_, _, p := eval(indexmatrix.PrefixKey, true)
		rows(p, 12, f.Prefix, 1)
		if p.Summary.StartupCost == nil || *p.Summary.StartupCost != p.Summary.TotalCost {
			t.Error("blocking sort should pay all modeled work before first output")
		}
		if pos {
			_, _, b := eval(indexmatrix.OrderKey, true)
			rows(b, 12, 12, 1)
			if b.Summary.StartupCost == nil || *b.Summary.StartupCost >= b.Summary.TotalCost {
				t.Error("streaming path should retain run cost after startup")
			}
			if b.Summary.TotalCost >= p.Summary.TotalCost {
				t.Error("streaming should consume less modeled work than the blocking path")
			}
		} else if c, _ := matrixCandidate(r, indexmatrix.OrderKey); c != nil {
			t.Errorf("order expression must not be represented as plain created_at ordering: %+v", c.FinalDecision)
		}
		matrixRecommendation(t, r, indexmatrix.OrderKey, pos)
		matrixRecommendation(t, r, indexmatrix.PrefixKey, !pos)
	case 5:
		c, b, p := eval(indexmatrix.EventKey, true)
		rows(p, f.Qualifying, f.Qualifying, 1)
		gain := 1 - p.Summary.TotalCost/b.Summary.TotalCost
		if (gain > 0.5) != pos || (!pos && c.FinalDecision.ReasonCode != "BELOW_RECOMMENDATION_THRESHOLD") {
			t.Errorf("cold/hot modeled reduction=%g; decision=%s", gain, c.FinalDecision.ReasonCode)
		}
		matrixRecommendation(t, r, indexmatrix.EventKey, pos)
		if !pos {
			noIndexDDL()
		}
	case 6:
		if pos {
			_, b, p := eval(indexmatrix.EventKey, true)
			if b.Summary.TotalCost-p.Summary.TotalCost <= 1000 {
				t.Error("large gain should reflect avoiding nearly 100k row evaluations")
			}
			rows(p, f.Qualifying, f.Qualifying, 1)
		} else if !evalReason("NOT_EVALUABLE_NO_CANDIDATE") {
			t.Error("small-table admission should decline to produce a model comparison")
		}
		matrixRecommendation(t, r, indexmatrix.EventKey, pos)
	case 9:
		_, _, p := eval(indexmatrix.EventKey, true)
		rows(p, f.Qualifying, f.Qualifying, 1)
		if rate := p.Summary.TotalCost / float64(f.Qualifying); (rate < 0.15) != pos {
			t.Errorf("projection mismatch: modeled cost per qualifying row=%g", rate)
		}
		if !pos {
			key := indexmatrix.K("events", "event_type", "payload")
			if c, _ := matrixCandidate(r, key); c != nil && c.Disposition == "RECOMMENDED" {
				t.Errorf("TEXT payload cannot be a full BTREE key or cover the projected value; invalid design was selected: %+v", c.FinalDecision)
			}
		}
		// The narrow key is still legal with a payload lookup. Test quantified
		// selection for the covered case; production may choose any legal
		// cheaper access for the wider projection.
		if pos {
			matrixRecommendation(t, r, indexmatrix.EventKey, true)
		}
	case 11:
		if pos {
			_, b, p := eval(indexmatrix.EventKey, true)
			if p.Summary.TotalCost >= b.Summary.TotalCost {
				t.Error("first index should improve the scan baseline")
			}
		} else {
			c, _ := matrixCandidate(r, indexmatrix.EventKey)
			if c != nil && c.FinalDecision.ReasonCode != "EXISTING_INDEX_COVERS" {
				t.Errorf("equivalent candidate must be screened before search: %+v", c.FinalDecision)
			}
			if c == nil && !evalReason("NOT_EVALUABLE_NO_CANDIDATE") {
				t.Error("no existing-index suppression outcome")
			}
			noIndexDDL()
		}
		matrixRecommendation(t, r, indexmatrix.EventKey, pos)
	case 12:
		key, existing := indexmatrix.OrderKey, "existing_tenant_id_status"
		adopt := true
		if !pos {
			key, existing, adopt = indexmatrix.PrefixKey, "existing_tenant_id_status_created_at", false
		}
		c, b, p := eval(key, adopt)
		if !slices.ContainsFunc(b.Accesses, func(a analysis.EstimatedAccess) bool {
			return a.Target.BindingStatus == "BOUND" && slices.Contains(a.UsedIndexes, existing) &&
				slices.ContainsFunc(r.Tables, func(tab analysis.TableSnapshot) bool {
					return tab.ID == a.Target.TableID && tab.Identity.Name == "orders" && tab.Identity.Schema == indexmatrix.Database
				})
		}) {
			t.Errorf("baseline lost its existing physical index %s: %+v", existing, b.Accesses)
		}
		rows(p, 20, 20, 1)
		if pos {
			rows(b, 20, f.Prefix, 1)
			if p.Summary.TotalCost >= b.Summary.TotalCost {
				t.Error("useful suffix should avoid full prefix work")
			}
		} else {
			if p.Summary.TotalCost != b.Summary.TotalCost || c.FinalDecision.ReasonCode != "CANDIDATE_INDEX_NOT_USED" {
				t.Errorf("shorter redundant design must not improve the existing full key: %+v", c.FinalDecision)
			}
			noIndexDDL()
		}
		matrixRecommendation(t, r, indexmatrix.OrderKey, pos)
	case 18:
		if pos {
			_, b, p := eval(indexmatrix.UserKey, true)
			if p.Summary.TotalCost >= b.Summary.TotalCost || p.Summary.RowsExamined == nil || *p.Summary.RowsExamined > 100 {
				t.Error("selective non-NULL value must have a bounded lookup")
			}
			matrixRecommendation(t, r, indexmatrix.UserKey, true)
		} else if s.Role == "boundary" {
			if !evalReason("NOT_EVALUABLE_NO_CANDIDATE") {
				t.Error("IS NULL candidate-generation limitation should be explicit")
			}
			noIndexDDL()
		} else {
			noIndexDDL()
			for _, e := range r.Assessment.Evaluations {
				if e.Candidate != nil && e.Candidate.Plan != nil && e.Candidate.Plan.Summary.OutputRows != nil &&
					*e.Candidate.Plan.Summary.OutputRows > 0 {
					t.Errorf("WHERE user_id = NULL cannot match any row; model estimated %.0f", *e.Candidate.Plan.Summary.OutputRows)
				}
			}
		}
	case 19:
		if pos {
			_, _, p := eval(indexmatrix.EventKey, true)
			rows(p, f.Qualifying, f.Qualifying, 1)
		} else {
			c, _ := matrixCandidate(r, indexmatrix.EventKey)
			if c == nil || c.Disposition != "NOT_EVALUABLE" || c.FinalDecision.ReasonCode != "NOT_EVALUABLE_STATS" ||
				len(c.EvaluationIDs) != 0 || !evalReason("NOT_EVALUABLE_STATS") {
				t.Errorf("candidate should survive with missing-statistics reason and no attempted numerical evaluation: %+v", c)
			}
			noIndexDDL()
		}
		matrixRecommendation(t, r, indexmatrix.EventKey, pos)
	default:
		t.Fatalf("missing Agent checks for group %d", s.Group)
	}
}
