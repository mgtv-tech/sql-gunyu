//go:build soak

package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

// semanticRawBytes strips only volatile timing/cache telemetry keys without
// rewriting object IDs or order, for Gate A same-snapshot exact comparison.
func semanticRawBytes(v *analysis.AnalyzeResult) []byte {
	b, _ := json.Marshal(v)
	var x any
	_ = json.Unmarshal(b, &x)
	var clean func(any)
	clean = func(node any) {
		switch t := node.(type) {
		case map[string]any:
			for k, val := range t {
				lower := strings.ToLower(k)
				if strings.Contains(lower, "duration") || strings.Contains(lower, "elapsed") || strings.Contains(lower, "timestamp") || strings.Contains(lower, "cache") {
					delete(t, k)
					continue
				}
				clean(val)
			}
		case []any:
			for _, val := range t {
				clean(val)
			}
		}
	}
	clean(x)
	b, _ = json.Marshal(x)
	return b
}

type canarySignature struct {
	ExactDigest          string
	StatisticsIdentities []string
	TableSnapshotIDs     []string
	Status               string
	NativePlan           string
	IssueKeys            []string
	Recommendations      []canaryRecommendation
	HasPrimaryEval       bool
	PrimaryEval          canaryEvalSummary
}

type canaryRecommendation struct {
	Outcome string
	Code    string
	Kind    string
	Actions []canaryActionSignature
}

type canaryActionSignature struct {
	Kind         string
	Target       string
	IndexName    string
	Keys         []string
	Availability string
}

type canaryEvalSummary struct {
	Comparable           bool
	BaselineRootOp       string
	CandidateRootOp      string
	BaselineUsedIndexes  []string
	CandidateUsedIndexes []string
	BaselineCost         float64
	CandidateCost        float64
	HasRatio             bool
	CostRatio            float64
}

func extractCanarySignature(v *analysis.AnalyzeResult) canarySignature {
	if v == nil {
		return canarySignature{}
	}
	raw := semanticRawBytes(v)
	sig := canarySignature{
		ExactDigest: fmt.Sprintf("%x", sha256.Sum256(raw)),
		Status:      string(v.Summary.Status),
	}

	// Table snapshot IDs and tableID -> schema.name lookup.
	tableNames := make(map[string]string, len(v.Tables))
	for _, tbl := range v.Tables {
		relName := tbl.Identity.Name
		if tbl.Identity.Schema != "" {
			relName = tbl.Identity.Schema + "." + tbl.Identity.Name
		}
		if tbl.ID != "" && relName != "" {
			tableNames[tbl.ID] = relName
		}
		sig.TableSnapshotIDs = append(sig.TableSnapshotIDs, relName+"="+tbl.Statistics.SnapshotID)
	}
	sort.Strings(sig.TableSnapshotIDs)

	// Statistics identities across all evaluation alternatives.
	statsSet := make(map[string]struct{})
	for _, ev := range v.Assessment.Evaluations {
		for _, alt := range []*analysis.EvaluationAlternative{ev.Baseline, ev.Candidate} {
			if alt != nil && alt.Context.StatisticsIdentity != "" {
				statsSet[alt.Context.StatisticsIdentity] = struct{}{}
			}
		}
	}
	for id := range statsSet {
		sig.StatisticsIdentities = append(sig.StatisticsIdentities, id)
	}
	sort.Strings(sig.StatisticsIdentities)

	// Native plan canonical summary.
	if np := v.Assessment.NativePlan; np != nil {
		rels := make([]string, 0, len(np.Summary.Relations))
		for _, rel := range np.Summary.Relations {
			rels = append(rels, fmt.Sprintf("%s.%s(%s):%s:%s", rel.Schema, rel.Relation, rel.Alias, rel.NativeMethod, rel.IndexUsed))
		}
		var lims []string
		for _, d := range np.Summary.Limitations {
			lims = append(lims, string(d.Code))
		}
		for _, n := range np.Limitations {
			lims = append(lims, n.Code)
		}
		sort.Strings(lims)
		sig.NativePlan = fmt.Sprintf("%s|rels=[%s]|lims=%d:[%s]", np.Provider, strings.Join(rels, ","), len(lims), strings.Join(lims, ","))
	}

	// Issue keys (sorted).
	for _, iss := range v.Issues {
		if iss == nil {
			continue
		}
		colSet := make(map[string]struct{})
		clause := iss.Clause
		queryBlock := ""
		tableName := iss.Table
		if iss.Schema != "" && iss.Table != "" {
			tableName = iss.Schema + "." + iss.Table
		}
		for _, tgt := range iss.Targets {
			for _, col := range tgt.Columns {
				if col != "" {
					colSet[col] = struct{}{}
				}
			}
			if clause == "" && tgt.Clause != "" {
				clause = tgt.Clause
			}
			if queryBlock == "" && tgt.QueryBlockID != "" {
				queryBlock = tgt.QueryBlockID
			}
			if tableName == "" && tgt.TableID != "" {
				if resolved := tableNames[tgt.TableID]; resolved != "" {
					tableName = resolved
				} else {
					tableName = tgt.TableID
				}
			}
		}
		if len(colSet) == 0 && iss.Column != "" {
			colSet[iss.Column] = struct{}{}
		}
		cols := make([]string, 0, len(colSet))
		for c := range colSet {
			cols = append(cols, c)
		}
		sort.Strings(cols)
		sig.IssueKeys = append(sig.IssueKeys, strings.Join([]string{
			iss.Rule, iss.Code, iss.Type, tableName, strings.Join(cols, ","), clause, queryBlock,
		}, "|"))
	}
	sort.Strings(sig.IssueKeys)

	// Ordered recommendations and ordered actions.
	for _, rec := range v.Recommendations {
		cr := canaryRecommendation{
			Outcome: rec.Decision.Outcome,
			Code:    rec.Decision.Code,
			Kind:    rec.Kind,
			Actions: make([]canaryActionSignature, 0, len(rec.Actions)),
		}
		for _, act := range rec.Actions {
			target := act.Target.TableID
			if resolved := tableNames[act.Target.TableID]; resolved != "" {
				target = resolved
			}
			ca := canaryActionSignature{
				Kind:         act.Kind,
				Target:       target,
				Availability: act.Execution.Availability,
			}
			if act.Definition.Index != nil {
				ca.IndexName = act.Definition.Index.Name
				ca.Keys = make([]string, 0, len(act.Definition.Index.Keys))
				for _, kp := range act.Definition.Index.Keys {
					pref := ""
					if kp.PrefixLength != nil {
						pref = fmt.Sprintf("%d", *kp.PrefixLength)
					}
					ca.Keys = append(ca.Keys, fmt.Sprintf("%s:%s:%s", kp.Column, kp.Direction, pref))
				}
			}
			cr.Actions = append(cr.Actions, ca)
		}
		sig.Recommendations = append(sig.Recommendations, cr)
	}

	// Primary evaluation summary (evaluations[0]).
	if len(v.Assessment.Evaluations) > 0 {
		ev := v.Assessment.Evaluations[0]
		sig.HasPrimaryEval = true
		pe := canaryEvalSummary{Comparable: ev.Comparable()}
		if ev.Baseline != nil {
			pe.BaselineUsedIndexes = append([]string(nil), ev.Baseline.UsedIndexes...)
			sort.Strings(pe.BaselineUsedIndexes)
			if ev.Baseline.Plan != nil {
				pe.BaselineRootOp = ev.Baseline.Plan.Summary.RootOperator
				pe.BaselineCost = ev.Baseline.Plan.Summary.TotalCost
			}
		}
		if ev.Candidate != nil {
			pe.CandidateUsedIndexes = append([]string(nil), ev.Candidate.UsedIndexes...)
			sort.Strings(pe.CandidateUsedIndexes)
			if ev.Candidate.Plan != nil {
				pe.CandidateRootOp = ev.Candidate.Plan.Summary.RootOperator
				pe.CandidateCost = ev.Candidate.Plan.Summary.TotalCost
			}
		}
		if ev.Comparison != nil && ev.Comparison.Cost != nil && ev.Comparison.Cost.ModelCostRatio != nil {
			pe.HasRatio = true
			pe.CostRatio = *ev.Comparison.Cost.ModelCostRatio
		} else if pe.BaselineCost > 0 {
			pe.HasRatio = true
			pe.CostRatio = pe.CandidateCost / pe.BaselineCost
		}
		sig.PrimaryEval = pe
	}

	return sig
}

func relativeCostDrift(baseVal, actualVal float64) float64 {
	if baseVal == actualVal {
		return 0
	}
	if baseVal == 0 {
		return math.Inf(1)
	}
	return math.Abs(actualVal-baseVal) / math.Abs(baseVal)
}

// compareCanaryCrossResample validates Gate B semantic stability across
// statistics resamples: structure, diagnoses, ordered recommendations/actions,
// plan root/index adoption, and cost direction must match, while bounded
// sampling noise on internal model costs is tolerated.
func compareCanaryCrossResample(base, actual canarySignature) (diffs []string, metrics map[string]any) {
	metrics = map[string]any{
		"snapshot_id_changed":      !slices.Equal(base.TableSnapshotIDs, actual.TableSnapshotIDs),
		"baseline_cost_drift_pct":  0.0,
		"candidate_cost_drift_pct": 0.0,
		"ratio_delta":              0.0,
	}

	if base.Status != actual.Status {
		diffs = append(diffs, fmt.Sprintf("status: %q -> %q", base.Status, actual.Status))
	}
	if base.NativePlan != actual.NativePlan {
		diffs = append(diffs, fmt.Sprintf("native_plan: %q -> %q", base.NativePlan, actual.NativePlan))
	}
	if !slices.Equal(base.IssueKeys, actual.IssueKeys) {
		diffs = append(diffs, fmt.Sprintf("issues: %v -> %v", base.IssueKeys, actual.IssueKeys))
	}

	if len(base.Recommendations) != len(actual.Recommendations) {
		diffs = append(diffs, fmt.Sprintf("recommendations_count: %d -> %d", len(base.Recommendations), len(actual.Recommendations)))
	} else {
		for i := range base.Recommendations {
			br, ar := base.Recommendations[i], actual.Recommendations[i]
			if br.Outcome != ar.Outcome || br.Code != ar.Code || br.Kind != ar.Kind {
				diffs = append(diffs, fmt.Sprintf("recommendation[%d]: (%s,%s,%s) -> (%s,%s,%s)",
					i, br.Outcome, br.Code, br.Kind, ar.Outcome, ar.Code, ar.Kind))
			}
			if len(br.Actions) != len(ar.Actions) {
				diffs = append(diffs, fmt.Sprintf("recommendation[%d].actions_count: %d -> %d", i, len(br.Actions), len(ar.Actions)))
				continue
			}
			for j := range br.Actions {
				ba, aa := br.Actions[j], ar.Actions[j]
				if ba.Kind != aa.Kind || ba.Target != aa.Target || ba.IndexName != aa.IndexName ||
					!slices.Equal(ba.Keys, aa.Keys) || ba.Availability != aa.Availability {
					diffs = append(diffs, fmt.Sprintf("recommendation[%d].action[%d]: (%s,%s,%s,%v,%s) -> (%s,%s,%s,%v,%s)",
						i, j, ba.Kind, ba.Target, ba.IndexName, ba.Keys, ba.Availability,
						aa.Kind, aa.Target, aa.IndexName, aa.Keys, aa.Availability))
				}
			}
		}
	}

	if base.HasPrimaryEval != actual.HasPrimaryEval {
		diffs = append(diffs, fmt.Sprintf("has_primary_eval: %v -> %v", base.HasPrimaryEval, actual.HasPrimaryEval))
	} else if base.HasPrimaryEval {
		bp, ap := base.PrimaryEval, actual.PrimaryEval
		if bp.Comparable != ap.Comparable {
			diffs = append(diffs, fmt.Sprintf("eval.comparable: %v -> %v", bp.Comparable, ap.Comparable))
		}
		if bp.BaselineRootOp != ap.BaselineRootOp {
			diffs = append(diffs, fmt.Sprintf("eval.baseline_root_op: %q -> %q", bp.BaselineRootOp, ap.BaselineRootOp))
		}
		if bp.CandidateRootOp != ap.CandidateRootOp {
			diffs = append(diffs, fmt.Sprintf("eval.candidate_root_op: %q -> %q", bp.CandidateRootOp, ap.CandidateRootOp))
		}
		if !slices.Equal(bp.BaselineUsedIndexes, ap.BaselineUsedIndexes) {
			diffs = append(diffs, fmt.Sprintf("eval.baseline_used_indexes: %v -> %v", bp.BaselineUsedIndexes, ap.BaselineUsedIndexes))
		}
		if !slices.Equal(bp.CandidateUsedIndexes, ap.CandidateUsedIndexes) {
			diffs = append(diffs, fmt.Sprintf("eval.candidate_used_indexes: %v -> %v", bp.CandidateUsedIndexes, ap.CandidateUsedIndexes))
		}
		if (bp.CandidateCost < bp.BaselineCost) != (ap.CandidateCost < ap.BaselineCost) {
			diffs = append(diffs, fmt.Sprintf("eval.cost_direction: (cand=%.4f<base=%.4f) -> (cand=%.4f<base=%.4f)",
				bp.CandidateCost, bp.BaselineCost, ap.CandidateCost, ap.BaselineCost))
		}
		baseDrift := relativeCostDrift(bp.BaselineCost, ap.BaselineCost)
		candDrift := relativeCostDrift(bp.CandidateCost, ap.CandidateCost)
		metrics["baseline_cost_drift_pct"] = baseDrift * 100
		metrics["candidate_cost_drift_pct"] = candDrift * 100
		if baseDrift > 0.35 {
			diffs = append(diffs, fmt.Sprintf("eval.baseline_cost_drift: %.2f%% > 35%% (%.4f -> %.4f)", baseDrift*100, bp.BaselineCost, ap.BaselineCost))
		}
		if candDrift > 0.35 {
			diffs = append(diffs, fmt.Sprintf("eval.candidate_cost_drift: %.2f%% > 35%% (%.4f -> %.4f)", candDrift*100, bp.CandidateCost, ap.CandidateCost))
		}
		if bp.HasRatio != ap.HasRatio {
			diffs = append(diffs, fmt.Sprintf("eval.has_ratio: %v -> %v", bp.HasRatio, ap.HasRatio))
		} else if bp.HasRatio {
			ratioDelta := math.Abs(ap.CostRatio - bp.CostRatio)
			metrics["ratio_delta"] = ratioDelta
			ratioTol := math.Max(0.05, math.Abs(bp.CostRatio)*0.25)
			if ratioDelta > ratioTol {
				diffs = append(diffs, fmt.Sprintf("eval.cost_ratio_drift: |%.4f-%.4f|=%.4f > %.4f", ap.CostRatio, bp.CostRatio, ratioDelta, ratioTol))
			}
		}
	}

	return diffs, metrics
}

// canonicalIDs removes invocation-specific ID spellings while preserving references
// to objects with distinct payloads. Costs, rules, SQL, targets and statistics stay intact.
func canonicalIDs(v any) any {
	objects := map[string][]map[string]any{}
	var collect func(any)
	collect = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if id, ok := x["id"].(string); ok {
				objects[id] = append(objects[id], x)
			}
			for _, v := range x {
				collect(v)
			}
		case []any:
			for _, v := range x {
				collect(v)
			}
		}
	}
	collect(v)
	var shape func(any) any
	shape = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			y := map[string]any{}
			for k, v := range x {
				if k == "id" {
					continue
				}
				y[k] = shape(v)
			}
			return y
		case []any:
			y := make([]any, len(x))
			for i, v := range x {
				y[i] = shape(v)
			}
			return y
		case string:
			if _, ok := objects[x]; ok {
				return "<object-reference>"
			}
		}
		return v
	}
	ids := map[string]string{}
	for id, variants := range objects {
		unique := map[string]bool{}
		for _, obj := range variants {
			b, _ := json.Marshal(shape(obj))
			unique[string(b)] = true
		}
		keys := make([]string, 0, len(unique))
		for key := range unique {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		b, _ := json.Marshal(keys)
		ids[id] = fmt.Sprintf("semantic-object/%x", sha256.Sum256(b))
	}
	var rewrite func(any) any
	rewrite = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			y := map[string]any{}
			for k, v := range x {
				if newKey, ok := ids[k]; ok {
					k = newKey
				}
				y[k] = rewrite(v)
			}
			return y
		case []any:
			y := make([]any, len(x))
			for i, v := range x {
				y[i] = rewrite(v)
			}
			return y
		case string:
			if id, ok := ids[x]; ok {
				return id
			}
		}
		return v
	}
	return rewrite(v)
}
