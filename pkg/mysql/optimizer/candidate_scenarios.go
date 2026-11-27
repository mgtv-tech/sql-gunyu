package optimizer

import (
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
)

// CandidateScenario preserves one exact design without retaining its full plan tree.
// NOT_EVALUATED has no numerical plan. All costs share the enclosing baseline/model.
type CandidateScenario struct {
	Status                    string                    `json:"status"`
	DesignFingerprint         string                    `json:"design_fingerprint,omitempty"`
	ConstraintFingerprint     string                    `json:"constraint_fingerprint,omitempty"`
	StatisticsIdentity        string                    `json:"statistics_identity,omitempty"`
	BaselineDesignFingerprint string                    `json:"baseline_design_fingerprint,omitempty"`
	Model                     CostModelIdentity         `json:"model"`
	Actions                   []CandidateScenarioAction `json:"actions"`
	UsedCandidateIDs          []string                  `json:"used_candidate_ids"`
	Plan                      *ModelPlanEstimate        `json:"plan,omitempty"`
	Limitations               []string                  `json:"limitations,omitempty"`
}

// CandidateScenarioAction is an atomic candidate mutation plus its originating occurrence.
// An index and hint changes in one candidate must be applied together.
type CandidateScenarioAction struct {
	Sources      []CandidateSource       `json:"sources,omitempty"`
	CandidateID  string                  `json:"candidate_id"`
	Database     string                  `json:"database"`
	Table        string                  `json:"table"`
	TableAlias   string                  `json:"table_alias,omitempty"`
	QueryBlockID int                     `json:"query_block_id,omitempty"`
	Index        *WhatIfCandidateIndex   `json:"index,omitempty"`
	HintChanges  []ConstraintChangeTrace `json:"hint_changes,omitempty"`
}

type scenarioEvidenceContext struct {
	model                     CostModelIdentity
	statisticsIdentity        string
	baselineDesignFingerprint string
}

func newScenarioEvidenceContext(ctx *AnalyzeContext) *scenarioEvidenceContext {
	if ctx == nil {
		return nil
	}
	infos := ctx.EnsureTableInfos()
	return &scenarioEvidenceContext{
		model:                     internalCostModelIdentity(ctx),
		statisticsIdentity:        cost.AnalysisTableStatsVersion(ctx.DBCtx, infos),
		baselineDesignFingerprint: cost.NewPhysicalDesign(infos).Fingerprint(),
	}
}

func scenarioEvidence(ctx *AnalyzeContext, e *globalCandidateSearchEvaluation) *CandidateScenario {
	return scenarioEvidenceWithContext(ctx, e, nil)
}

func scenarioEvidenceWithContext(ctx *AnalyzeContext, e *globalCandidateSearchEvaluation, shared *scenarioEvidenceContext) *CandidateScenario {
	s := &CandidateScenario{Status: "NOT_EVALUATED", Actions: []CandidateScenarioAction{}, UsedCandidateIDs: []string{}}
	if e == nil {
		return s
	}
	s.Status = "NOT_EVALUABLE"
	s.DesignFingerprint = e.DesignFingerprint
	s.ConstraintFingerprint = e.ConstraintFingerprint
	if shared != nil {
		s.Model = shared.model
		s.StatisticsIdentity = shared.statisticsIdentity
		s.BaselineDesignFingerprint = shared.baselineDesignFingerprint
	} else if ctx != nil {
		s.Model = internalCostModelIdentity(ctx)
		s.StatisticsIdentity = cost.AnalysisTableStatsVersion(ctx.DBCtx, ctx.EnsureTableInfos())
		s.BaselineDesignFingerprint = cost.NewPhysicalDesign(ctx.EnsureTableInfos()).Fingerprint()
	}
	for _, c := range e.Candidates {
		a := CandidateScenarioAction{CandidateID: candidateIDForGlobal(c), Database: c.Database, Table: c.Table, TableAlias: c.TableAlias, QueryBlockID: c.QueryBlockID, HintChanges: nil}
		if len(c.Sources) > 1 || (len(c.Sources) == 1 && c.Sources[0].OpportunityID != "") {
			a.Sources = cloneCandidateSources(c.Sources)
		}
		for _, h := range c.HintChanges {
			a.HintChanges = append(a.HintChanges, ConstraintChangeTrace{HintID: h.HintID, Operation: string(h.Operation), Table: h.Table, HintType: h.HintType, HintScope: h.HintScope, IndexNames: append([]string(nil), h.IndexNames...)})
		}
		if c.Index != nil {
			a.Index = &WhatIfCandidateIndex{SuggestionID: c.SuggestionID, Database: c.Database, Table: c.Table, Name: c.Index.Name, Columns: append([]string(nil), c.Index.ColumnsO...)}
		}
		s.Actions = append(s.Actions, a)
		if validCandidateSearchEvaluation(*e) && globalCandidateUsedByPlan(c, e.Plan) {
			s.UsedCandidateIDs = append(s.UsedCandidateIDs, a.CandidateID)
		}
	}
	sort.Slice(s.Actions, func(i, j int) bool { return s.Actions[i].CandidateID < s.Actions[j].CandidateID })
	sort.Strings(s.UsedCandidateIDs)
	if e.Plan != nil {
		s.Limitations = append(append([]string(nil), e.Plan.Unsupported...), e.Plan.Warnings...)
	}
	if validCandidateSearchEvaluation(*e) {
		s.Status = "EVALUATED"
		plan := e.Snapshot
		if plan.PlanDigest == "" && plan.TotalCost == 0 {
			plan = modelPlanEstimateFromPlan(e.Plan)
		}
		s.Plan = &plan
	}
	return s
}

// unsupportedRecommendationScope rejects known non-whole-query accounting without changing cost formulas.
func unsupportedRecommendationScope(plan *cost.QueryPlanEstimate) bool {
	if plan == nil {
		return false
	}
	var visit func(*cost.PlanNode) bool
	visit = func(n *cost.PlanNode) bool {
		if n == nil {
			return false
		}
		if accounting, _ := n.Details["cost_accounting"].(string); strings.HasPrefix(accounting, "MYSQL_ROOT_EXCLUDES_") {
			return true
		}
		for _, c := range n.Children {
			if visit(c) {
				return true
			}
		}
		return false
	}
	return visit(plan.Root)
}

// A failed independent run does not erase valid combined evidence, or vice versa.
func decisionSearchEvaluation(e globalCandidateSearchEvaluation) globalCandidateSearchEvaluation {
	if !validCandidateSearchEvaluation(e) && e.BestUsed != nil && validCandidateSearchEvaluation(*e.BestUsed) {
		chosen := *e.BestUsed
		chosen.Independent = e.Independent
		chosen.BestUsed = e.BestUsed
		return chosen
	}
	return e
}
