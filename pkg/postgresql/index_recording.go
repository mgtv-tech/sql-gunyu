package postgresql

import (
	"slices"

	"git.imgo.tv/ft/sql-gunyu/internal/analysisinput"
	"git.imgo.tv/ft/sql-gunyu/internal/analysisreport"
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pgoptimizer "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer"
)

// recordPostgreSQLIndexCandidates preserves the generator's typed design at
// its owning boundary. Rendered SQL is never parsed to reconstruct evidence.
func recordPostgreSQLIndexCandidates(groups []pgoptimizer.RelationCandidates) []analysis.RecordedIndexCandidate {
	var records []analysis.RecordedIndexCandidate
	for _, group := range groups {
		if group.Relation == nil {
			continue
		}
		tableID := analysisreport.UncollectedTable(analysis.EnginePostgreSQL, group.Relation.Schema, group.Relation.Name).ID
		for _, candidate := range group.Candidates {
			design := candidate.Design
			if !candidate.Safe || candidate.Suggestion == nil || candidate.Suggestion.ID == "" || design.Schema != group.Relation.Schema || design.Table != group.Relation.Name || len(design.Keys) == 0 || design.Expression != "" || design.Predicate != "" {
				continue
			}
			definition := analysis.IndexDefinition{Name: design.Name, Method: string(design.AccessMethod), Keys: []analysis.IndexKeyPart{}, Include: append([]string{}, design.Include...), PredicateStatus: "NONE", Unique: snapshotBool(false), Primary: snapshotBool(false)}
			columns := make([]string, 0, len(design.Keys))
			for _, key := range design.Keys {
				definition.Keys = append(definition.Keys, analysis.IndexKeyPart{Column: key.Name, Direction: string(key.Direction), NullOrdering: string(key.Nulls)})
				columns = append(columns, key.Name)
			}
			records = append(records, analysis.RecordedIndexCandidate{SuggestionID: candidate.Suggestion.ID, Safe: true, Design: definition, Target: analysis.SQLTarget{TableID: tableID, Columns: columns, BindingStatus: "BOUND"}})
		}
	}
	return records
}

// applyPostgreSQLIndexRecording enriches advisory report objects only. A
// typed persistent design proves neither native adoption nor execution safety.
func applyPostgreSQLIndexRecording(report *analysis.AnalyzeResult, input *analysisinput.Result, recording *analysis.Recording) {
	if report == nil || input == nil || recording == nil {
		return
	}
	records := make(map[string]analysis.RecordedIndexCandidate, len(recording.IndexCandidates))
	duplicates := map[string]bool{}
	for _, record := range recording.IndexCandidates {
		if _, exists := records[record.SuggestionID]; exists {
			duplicates[record.SuggestionID] = true
		}
		records[record.SuggestionID] = record
	}
	tables := make(map[string]bool, len(report.Tables))
	for _, table := range report.Tables {
		tables[table.ID] = true
	}
	for id, record := range records {
		if duplicates[id] || !record.Safe || record.Target.BindingStatus != "BOUND" || !tables[record.Target.TableID] || record.Design.Method == "" || len(record.Design.Keys) == 0 {
			delete(records, id)
		}
	}
	candidateRecords := map[string]analysis.RecordedIndexCandidate{}
	referencedSuggestions := map[string]bool{}
	for _, issue := range input.Issues {
		issueID := analysisreport.IssueID(issue)
		for _, suggestion := range issue.Suggestions {
			if suggestion == nil {
				continue
			}
			record, exists := records[suggestion.ID]
			if !exists {
				continue
			}
			// An unrelated recorded target must not retarget an existing issue.
			issueTable := analysisreport.UncollectedTable(analysis.EnginePostgreSQL, issue.Schema, issue.Table).ID
			if record.Target.TableID != issueTable {
				continue
			}
			candidateRecords[analysisreport.SuggestionCandidateID(issueID, suggestion)] = record
			referencedSuggestions[suggestion.ID] = true
		}
	}
	evaluations := postgreSQLHypoPGEvaluations(report, input.WhatIf)
	for suggestionID, matches := range evaluations {
		record, exists := records[suggestionID]
		if !exists || referencedSuggestions[suggestionID] {
			continue
		}
		// A design can reach HypoPG even when no diagnostic owns its suggestion,
		// for example when a baseline already uses an index on the target table.
		// Record the design without creating a finding or a recommendation.
		id := analysis.SemanticID("candidate", report.Context.Identity, "postgresql_index", suggestionID)
		actionID := analysis.SemanticID("action", id, "index")
		report.Assessment.Candidates = append(report.Assessment.Candidates, analysis.CandidateReport{
			ID: id, Rule: "PG.INDEX_RECOMMENDATION", Disposition: "ADVISORY_ONLY",
			Actions: []analysis.ActionDefinition{{ID: actionID}},
			FinalDecision: analysisreport.Decision(id, "CANDIDATE", "RECOMMENDATION", "ADVISORY_ONLY",
				"INDEX_DESIGN_RECORDED_ADVISORY_ONLY", matches[0].evaluation.Title),
		})
		candidateRecords[id] = record
	}
	actions := map[string]analysis.ActionDefinition{}
	blocked := map[string]bool{}
	for i := range report.Assessment.Candidates {
		candidate := &report.Assessment.Candidates[i]
		record, exists := candidateRecords[candidate.ID]
		if !exists || len(candidate.Actions) != 1 {
			continue
		}
		target := copyRecordedIndexTarget(record.Target)
		definition := copyRecordedIndexDefinition(record.Design)
		candidate.Kind = "INDEX"
		candidate.Targets = []analysis.SQLTarget{target}
		candidate.Actions[0] = analysis.ActionDefinition{ID: candidate.Actions[0].ID, Kind: "INDEX", Target: target, Index: &definition}
		candidate.FinalDecision = analysisreport.Decision(candidate.ID, "CANDIDATE", "RECOMMENDATION", candidate.Disposition, "INDEX_DESIGN_RECORDED_ADVISORY_ONLY", candidate.FinalDecision.Message)
		if postgreSQLIndexNotEvaluable(report, input.WhatIf, record.SuggestionID) {
			candidate.Disposition = "NOT_EVALUABLE"
			candidate.FinalDecision = analysisreport.Decision(candidate.ID, "CANDIDATE", "COST", "NOT_EVALUABLE", "RECORDED_COMPARISON_NOT_EVALUABLE", candidate.FinalDecision.Message)
			blocked[candidate.ID] = true
		}
		actionID := candidate.Actions[0].ID
		for _, match := range evaluations[record.SuggestionID] {
			evaluation := match.evaluation
			candidate.EvaluationIDs = append(candidate.EvaluationIDs, evaluation.ID)
			evaluation.Scenario.CandidateIDs = append(evaluation.Scenario.CandidateIDs, candidate.ID)
			evaluation.Scenario.ActionIDs = append(evaluation.Scenario.ActionIDs, actionID)
			if evaluation.Candidate != nil {
				evaluation.Scenario.Changes = append(evaluation.Scenario.Changes, analysis.ScenarioChange{Kind: "ADD_INDEX", ActionID: actionID})
				if match.used {
					evaluation.Candidate.UsedActionIDs = append(evaluation.Candidate.UsedActionIDs, actionID)
				}
			}
		}
		actions[candidate.Actions[0].ID] = candidate.Actions[0]
	}
	for i := range report.Recommendations {
		recommendation := &report.Recommendations[i]
		changed := false
		for j := range recommendation.Actions {
			action := &recommendation.Actions[j]
			recorded, exists := actions[action.ID]
			if !exists {
				continue
			}
			definition := copyRecordedIndexDefinition(*recorded.Index)
			action.Kind = "INDEX"
			action.Target = copyRecordedIndexTarget(recorded.Target)
			action.Definition = analysis.ActionPayload{Index: &definition}
			// This path never manufactures SQL, quantitative benefit, validation, or
			// an AVAILABLE execution flag from a generator's Safe design flag.
			action.Execution = analysis.ActionExecution{Availability: "ADVISORY_ONLY"}
			changed = true
		}
		if changed {
			recommendation.Kind = "INDEX"
			recommendation.Decision.Code = "INDEX_DESIGN_RECORDED_ADVISORY_ONLY"
			recommendation.Validation.PhysicalIndex.Status = "NOT_VALIDATED"
			notices := recommendation.Limitations[:0]
			for _, notice := range recommendation.Limitations {
				if notice.Code != "STRUCTURED_ACTION_NOT_RECORDED" {
					notices = append(notices, notice)
				}
			}
			recommendation.Limitations = notices
			if len(recommendation.Actions) == 1 {
				recommendation.Targets = []analysis.SQLTarget{recommendation.Actions[0].Target}
			}
		}
	}
	if len(blocked) > 0 {
		recommendations := report.Recommendations[:0]
		for _, recommendation := range report.Recommendations {
			denied := false
			for _, id := range recommendation.Provenance.CandidateIDs {
				denied = denied || blocked[id]
			}
			if !denied {
				recommendations = append(recommendations, recommendation)
			}
		}
		report.Recommendations = recommendations
		for _, issue := range report.Issues {
			affected, remaining := false, false
			for _, candidate := range report.Assessment.Candidates {
				for _, id := range candidate.IssueIDs {
					if id == issue.ID {
						affected = affected || blocked[candidate.ID]
					}
				}
			}
			for _, recommendation := range report.Recommendations {
				for _, id := range recommendation.IssueIDs {
					remaining = remaining || id == issue.ID
				}
			}
			if affected && !remaining {
				issue.Advice = analysis.IssueAdvice{Status: "NOT_EVALUABLE", ReasonCode: "RECORDED_COMPARISON_NOT_EVALUABLE"}
			}
		}
	}
	analysisreport.Finalize(report)
}

type postgreSQLIndexEvaluation struct {
	evaluation *analysis.EvaluationReport
	used       bool
}

func postgreSQLHypoPGEvaluations(report *analysis.AnalyzeResult, whatIf *analysis.WhatIfEvaluation) map[string][]postgreSQLIndexEvaluation {
	if whatIf == nil || whatIf.Provider != analysis.CostProviderPostgreSQLNativeHypoPG {
		return nil
	}
	byID := make(map[string]*analysis.EvaluationReport, len(report.Assessment.Evaluations))
	for i := range report.Assessment.Evaluations {
		evaluation := &report.Assessment.Evaluations[i]
		byID[evaluation.ID] = evaluation
	}
	bySuggestion := make(map[string][]postgreSQLIndexEvaluation)
	for _, result := range whatIf.Candidates {
		id := analysisreport.WhatIfEvaluationID(report.Context.Identity, result.ID, whatIf.AnalysisIdentity)
		if evaluation := byID[id]; evaluation != nil {
			for _, suggestionID := range result.SuggestionIDs {
				used := slices.Contains(result.UsedHypotheticalSuggestionIDs, suggestionID)
				bySuggestion[suggestionID] = append(bySuggestion[suggestionID], postgreSQLIndexEvaluation{evaluation, used})
			}
		}
	}
	return bySuggestion
}

// A failed alternative must not suppress a separately evaluable alternative.
// Only an overall failure or exclusively failed matching comparisons supplies
// the negative evidence; unrelated failures cannot change this design's state.
func postgreSQLIndexNotEvaluable(report *analysis.AnalyzeResult, evaluation *analysis.WhatIfEvaluation, suggestionID string) bool {
	if evaluation == nil {
		return false
	}
	statuses := make(map[string]string, len(report.Assessment.Evaluations))
	for _, observed := range report.Assessment.Evaluations {
		statuses[observed.ID] = observed.Status
	}
	// Consume the validated public status, not a raw COMPLETE flag whose
	// costs, output rows or comparison identity the projector has rejected.
	if len(evaluation.Candidates) == 0 {
		// Provider-level unavailability supplies no evidence against an
		// individual design. Keep the candidate's advisory recommendation.
		if evaluation.Provider == analysis.CostProviderPostgreSQLNativeHypoPG {
			return false
		}
		id := analysis.SemanticID("evaluation", report.Context.Identity, "not_evaluable")
		return statuses[id] == "NOT_EVALUABLE"
	}
	matched := false
	for _, candidate := range evaluation.Candidates {
		for _, id := range candidate.SuggestionIDs {
			if id != suggestionID {
				continue
			}
			evaluationID := analysisreport.WhatIfEvaluationID(report.Context.Identity, candidate.ID, evaluation.AnalysisIdentity)
			status, exists := statuses[evaluationID]
			if !exists || status != "NOT_EVALUABLE" {
				return false
			}
			matched = true
		}
	}
	return matched
}

func copyRecordedIndexDefinition(source analysis.IndexDefinition) analysis.IndexDefinition {
	result := source
	result.Keys = append([]analysis.IndexKeyPart{}, source.Keys...)
	result.Include = append([]string{}, source.Include...)
	copyBool := func(value *bool) *bool {
		if value == nil {
			return nil
		}
		return snapshotBool(*value)
	}
	result.Unique = copyBool(source.Unique)
	result.Primary = copyBool(source.Primary)
	result.Visible = copyBool(source.Visible)
	result.Valid = copyBool(source.Valid)
	for i := range result.Keys {
		if result.Keys[i].PrefixLength != nil {
			value := *result.Keys[i].PrefixLength
			result.Keys[i].PrefixLength = &value
		}
	}
	if source.PostgreSQL != nil {
		value := *source.PostgreSQL
		value.Ready = copyBool(value.Ready)
		value.Live = copyBool(value.Live)
		value.UniqueImmediate = copyBool(value.UniqueImmediate)
		value.NullsNotDistinct = copyBool(value.NullsNotDistinct)
		result.PostgreSQL = &value
	}
	if source.MySQL != nil {
		value := *source.MySQL
		value.Invisible = copyBool(value.Invisible)
		result.MySQL = &value
	}
	return result
}

func copyRecordedIndexTarget(target analysis.SQLTarget) analysis.SQLTarget {
	target.Columns = append([]string(nil), target.Columns...)
	return target
}

func snapshotBool(value bool) *bool { return &value }
