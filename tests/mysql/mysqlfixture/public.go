package mysqlfixture

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

// PublicTables preserves physical identity and every occurrence without deduplication.
func PublicTables(report *analysis.AnalyzeResult) []map[string]any {
	out := []map[string]any{}
	for _, table := range report.Tables {
		aliases := []string{}
		for _, ref := range table.References {
			aliases = append(aliases, ref.Alias)
		}
		sort.Strings(aliases)
		out = append(out, map[string]any{"database": table.Identity.Schema, "table": table.Identity.Name, "aliases": aliases, "structure_status": table.Structure.Status, "statistics_status": table.Statistics.Status, "estimated_rows": table.Statistics.EstimatedRows.Value})
	}
	return out
}

// AnalysisError classifies actual causes without consulting fixture expectations.
func AnalysisError(err error) string {
	if err == nil {
		return "none"
	}
	if strings.HasPrefix(err.Error(), "parse SQL failed:") {
		return "parse"
	}
	if strings.HasPrefix(err.Error(), "execute EXPLAIN failed:") {
		switch {
		case errors.Is(err, PermissionDenied):
			return "explain.permission"
		case errors.Is(err, context.Canceled):
			return "explain.canceled"
		case errors.Is(err, context.DeadlineExceeded):
			return "explain.deadline"
		}
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			return "explain.malformed"
		}
	}
	return "unexpected: " + err.Error()
}

// CheckPublicReferences checks live and serialized graphs without repairing them.
func CheckPublicReferences(report *analysis.AnalyzeResult) error {
	if err := report.ValidateReferences(); err != nil {
		return fmt.Errorf("public references: %w", err)
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return err
	}
	var restored analysis.AnalyzeResult
	if err := json.Unmarshal(raw, &restored); err != nil {
		return err
	}
	if err := restored.ValidateReferences(); err != nil {
		return fmt.Errorf("serialized references: %w", err)
	}
	return nil
}

// PublicProposals resolves report-owned identities, never optimizer decisions.
func PublicProposals(report *analysis.AnalyzeResult) ([]map[string]any, []map[string]any, error) {
	issues := map[string]string{}
	for _, issue := range report.Issues {
		if issue == nil {
			return nil, nil, fmt.Errorf("nil public issue")
		}
		issues[issue.ID] = issue.Code
	}
	codes := func(ids []string) ([]string, error) {
		out := []string{}
		for _, id := range ids {
			code, ok := issues[id]
			if !ok {
				return nil, fmt.Errorf("unresolved proposal issue %s", id)
			}
			out = append(out, code)
		}
		sort.Strings(out)
		return out, nil
	}
	targets := func(values []analysis.SQLTarget) ([]map[string]string, error) {
		out := []map[string]string{}
		for _, target := range values {
			view := map[string]string{"binding_status": target.BindingStatus}
			if target.TableID != "" {
				found := false
				for _, table := range report.Tables {
					if table.ID == target.TableID {
						view["database"], view["table"] = table.Identity.Schema, table.Identity.Name
						found = true
					}
				}
				if !found {
					return nil, fmt.Errorf("unresolved proposal table %s", target.TableID)
				}
			}
			out = append(out, view)
		}
		return out, nil
	}
	candidates, recommendations := []map[string]any{}, []map[string]any{}
	for _, c := range report.Assessment.Candidates {
		issueCodes, err := codes(c.IssueIDs)
		if err != nil {
			return nil, nil, err
		}
		bound, err := targets(c.Targets)
		if err != nil {
			return nil, nil, err
		}
		columns := [][]string{}
		for _, action := range c.Actions {
			if action.Index != nil {
				keys := []string{}
				for _, key := range action.Index.Keys {
					keys = append(keys, key.Column)
				}
				columns = append(columns, keys)
			}
		}
		candidates = append(candidates, map[string]any{"kind": c.Kind, "rule": c.Rule, "disposition": c.Disposition, "reason": c.FinalDecision.ReasonCode, "issue_codes": issueCodes, "targets": bound, "columns": columns})
	}
	for _, r := range report.Recommendations {
		issueCodes, err := codes(r.IssueIDs)
		if err != nil {
			return nil, nil, err
		}
		bound, err := targets(r.Targets)
		if err != nil {
			return nil, nil, err
		}
		availability, kinds := []string{}, []string{}
		columns := [][]string{}
		for _, action := range r.Actions {
			availability = append(availability, action.Execution.Availability)
			kinds = append(kinds, action.Kind)
			if action.Definition.Index != nil {
				keys := []string{}
				for _, key := range action.Definition.Index.Keys {
					keys = append(keys, key.Column)
				}
				columns = append(columns, keys)
			}
		}
		view := map[string]any{"kind": r.Kind, "issue_codes": issueCodes, "targets": bound, "availability": availability, "action_kinds": kinds, "columns": columns}
		for _, e := range report.Assessment.Evaluations {
			if e.ID != r.Validation.ModelComparison.EvaluationID || e.ID == "" {
				continue
			}
			if e.Baseline == nil || e.Candidate == nil || e.Baseline.Plan == nil || e.Candidate.Plan == nil {
				continue
			}
			b, c := e.Baseline.Plan.Summary, e.Candidate.Plan.Summary
			finite := func(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 }
			view["model_cost_decreased"] = finite(b.TotalCost) && finite(c.TotalCost) && c.TotalCost < b.TotalCost
			indexCount, usedCount := 0, 0
			for _, action := range r.Actions {
				if action.Definition.Index == nil {
					continue
				}
				indexCount++
				for _, used := range e.Candidate.UsedIndexes {
					if used != "" && used == action.Definition.Index.Name {
						usedCount++
						break
					}
				}
			}
			view["candidate_index_used"] = indexCount > 0 && usedCount == indexCount
			view["same_output_rows"] = b.OutputRows != nil && c.OutputRows != nil && finite(*b.OutputRows) && finite(*c.OutputRows) && *b.OutputRows == *c.OutputRows
			bc, cc := e.Baseline.Context, e.Candidate.Context
			view["same_cost_space"] = bc.Provider != "" && bc.Scope != "" && bc.ModelIdentity.Unit != "" && bc.Provider == cc.Provider && bc.Scope == cc.Scope && reflect.DeepEqual(bc.ModelIdentity, cc.ModelIdentity) && bc.LogicalQueryFingerprint != "" && bc.LogicalQueryFingerprint == cc.LogicalQueryFingerprint && bc.StatisticsIdentity != "" && bc.StatisticsIdentity == cc.StatisticsIdentity
		}
		recommendations = append(recommendations, view)
	}
	return candidates, recommendations, nil
}
