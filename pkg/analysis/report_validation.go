package analysis

import (
	"fmt"
	"math"
	"reflect"
)

func (r *Report) validateReportSemantics(check func(string, string) error) error {
	// Validate every numeric leaf, including optional node quantities. JSON must
	// never silently turn unavailable/non-finite model values into a zero cost.
	var finite func(reflect.Value) error
	finite = func(v reflect.Value) error {
		switch v.Kind() {
		case reflect.Pointer, reflect.Interface:
			if !v.IsNil() {
				return finite(v.Elem())
			}
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				if err := finite(v.Field(i)); err != nil {
					return err
				}
			}
		case reflect.Slice:
			for i := 0; i < v.Len(); i++ {
				if err := finite(v.Index(i)); err != nil {
					return err
				}
			}
		case reflect.Map:
			it := v.MapRange()
			for it.Next() {
				if err := finite(it.Value()); err != nil {
					return err
				}
			}
		case reflect.Float32, reflect.Float64:
			if math.IsNaN(v.Float()) || math.IsInf(v.Float(), 0) {
				return fmt.Errorf("non-finite report quantity")
			}
		}
		return nil
	}
	if err := finite(reflect.ValueOf(r)); err != nil {
		return err
	}
	graphs := []map[string][]string{{}, {}, {}}
	actionOwners := map[string]string{}
	for _, c := range r.Assessment.Candidates {
		if c.FinalDecision.Subject != (SubjectRef{Kind: "CANDIDATE", ObjectID: c.ID}) {
			return fmt.Errorf("candidate %s has foreign final decision subject", c.ID)
		}
		for _, id := range []string{c.MergedInto, c.SupersededBy} {
			if id != "" {
				graphs[0][c.ID] = append(graphs[0][c.ID], id)
			}
		}
		for _, a := range c.Actions {
			actionOwners[a.ID] = c.ID
			n := 0
			if a.Index != nil {
				n++
			}
			if a.Rewrite != nil {
				n++
			}
			if a.Operational != nil {
				n++
			}
			if n != 1 || (a.Kind != "INDEX" && a.Kind != "REWRITE" && a.Kind != "OPERATIONAL") {
				return fmt.Errorf("action %s has invalid tagged payload", a.ID)
			}
			if a.Rewrite != nil && a.Rewrite.BaselineFingerprint != "" && a.Rewrite.BaselineFingerprint == a.Rewrite.CandidateFingerprint {
				return fmt.Errorf("rewrite candidate %s has no semantic change", c.ID)
			}
		}
	}
	for _, rec := range r.Recommendations {
		for _, relation := range rec.Relations {
			if err := check("RECOMMENDATION", relation.RecommendationID); err != nil {
				return err
			}
			if relation.Kind == "REQUIRES" || relation.Kind == "DEPENDS_ON" {
				graphs[1][rec.ID] = append(graphs[1][rec.ID], relation.RecommendationID)
			}
			if relation.RecommendationID == rec.ID {
				return fmt.Errorf("recommendation refers to itself: %s", rec.ID)
			}
		}
	}
	evidence := append([]EvidenceRecord{}, r.Assessment.Evidence...)
	if r.Diagnostics != nil {
		evidence = append(evidence, r.Diagnostics.Findings...)
	}
	for _, e := range evidence {
		n := 0
		if e.Policy != nil {
			n++
		}
		if e.Finding != nil {
			n++
		}
		if e.Notice != nil {
			n++
		}
		if n != 1 || (e.Kind != "POLICY_FACT" && e.Kind != "FINDING" && e.Kind != "NOTICE") {
			return fmt.Errorf("evidence %s has invalid tagged payload", e.ID)
		}
		if e.Finding != nil && e.Finding.KeeperID != "" {
			if err := check("ISSUE", e.Finding.KeeperID); err != nil {
				return err
			}
		}
		for _, dep := range e.Dependencies {
			graphs[2][e.ID] = append(graphs[2][e.ID], dep.ObjectID)
		}
	}
	for _, graph := range graphs {
		state := map[string]int{}
		var visit func(string) error
		visit = func(id string) error {
			if state[id] == 1 {
				return fmt.Errorf("cyclic report dependency %s", id)
			}
			if state[id] == 2 {
				return nil
			}
			state[id] = 1
			for _, next := range graph[id] {
				if err := visit(next); err != nil {
					return err
				}
			}
			state[id] = 2
			return nil
		}
		for id := range graph {
			if err := visit(id); err != nil {
				return err
			}
		}
	}
	for _, e := range r.Assessment.Evaluations {
		if e.Decision.Subject != (SubjectRef{Kind: "EVALUATION", ObjectID: e.ID}) {
			return fmt.Errorf("evaluation %s has foreign decision subject", e.ID)
		}
		if e.Kind == "PHYSICAL_DESIGN" && e.Status == string(WhatIfFailed) && (e.Candidate != nil || e.Comparison != nil) {
			return fmt.Errorf("failed physical design %s has a candidate plan or comparison", e.ID)
		}
		members := map[string]bool{}
		for _, id := range e.Scenario.CandidateIDs {
			members[id] = true
		}
		actions := map[string]bool{}
		for _, id := range e.Scenario.ActionIDs {
			if !members[actionOwners[id]] {
				return fmt.Errorf("scenario %s references a foreign action %s", e.ID, id)
			}
			actions[id] = true
		}
		for _, change := range e.Scenario.Changes {
			if !actions[change.ActionID] {
				return fmt.Errorf("scenario %s change has no declared action", e.ID)
			}
		}
		if e.Comparison == nil || e.Comparison.Cost == nil {
			continue
		}
		if e.Baseline == nil || e.Candidate == nil || e.Baseline.Plan == nil || e.Candidate.Plan == nil {
			return fmt.Errorf("comparison %s has no paired estimates", e.ID)
		}
		b, c := e.Baseline.Context, e.Candidate.Context
		if b.Provider != c.Provider || b.ModelIdentity != c.ModelIdentity || b.Scope != c.Scope || b.AnalysisIdentity != c.AnalysisIdentity || b.CatalogIdentity != c.CatalogIdentity || b.StatisticsIdentity != c.StatisticsIdentity || (e.Kind != "REWRITE" && b.LogicalQueryFingerprint != c.LogicalQueryFingerprint) {
			return fmt.Errorf("comparison %s crosses cost/evidence spaces", e.ID)
		}
		if e.Baseline.Plan.Summary.TotalCost < 0 || e.Candidate.Plan.Summary.TotalCost < 0 || (e.Baseline.Plan.Summary.TotalCost == 0 && (e.Comparison.Cost.ModelCostRatio != nil || e.Comparison.Cost.ModelCostReductionPercent != nil)) {
			return fmt.Errorf("comparison %s has invalid costs", e.ID)
		}
		for _, match := range e.Comparison.NodeMatches {
			if err := check("PLAN_NODE", match.BaselineID); err != nil {
				return err
			}
			if err := check("PLAN_NODE", match.CandidateID); err != nil {
				return err
			}
		}
	}
	return r.validateRecommendations(check)
}
