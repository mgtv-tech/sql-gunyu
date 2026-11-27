// Package analysisreport assembles reports from engine-owned computation facts.
package analysisreport

import (
	"encoding/json"
	"fmt"
	"github.com/mgtv-tech/sql-gunyu/internal/analysisinput"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
	"math"
	"sort"
	"strconv"
)

// Message renders a controlled template reference with an English fallback.
func Message(catalog *sqli18n.Catalog, lang, id, english string, args map[string]any) analysis.Message {
	ref := analysis.MessageRef{ID: id, Default: english, Args: args}
	return analysis.Message{Text: Render(catalog, lang, ref), Ref: ref}
}

// Render renders a persisted message without executing analysis.
func Render(catalog *sqli18n.Catalog, lang string, ref analysis.MessageRef) string {
	// JSON restores interface-valued integers as float64. Render integral values
	// consistently without modifying the persisted arguments or losing fractions.
	args := make(map[string]any, len(ref.Args))
	for key, value := range ref.Args {
		if n, ok := value.(float64); ok && math.Abs(n) <= 1<<53 && math.Trunc(n) == n && !(n == 0 && math.Signbit(n)) {
			value = int64(n)
		}
		args[key] = value
	}
	return sqli18n.LocalizeWithCatalog(catalog, lang, &goi18n.Message{ID: ref.ID, Other: ref.Default}, args)
}

// FromRef copies message arguments without redacting engine-provided values.
func FromRef(catalog *sqli18n.Catalog, lang string, ref *analysis.MessageRef, fallbackID, english string) analysis.Message {
	if ref == nil {
		return Message(catalog, lang, fallbackID, english, nil)
	}
	args := map[string]any{}
	for k, v := range ref.Args {
		args[k] = v
	}
	return Message(catalog, lang, ref.ID, ref.Default, args)
}

// IssueID deliberately excludes localized strings and process-scoped IDs.
func IssueID(i *analysisinput.Issue) string {
	start, end := "", ""
	if i.Location != nil {
		start = strconv.Itoa(i.Location.StartOffset)
		end = strconv.Itoa(i.Location.EndOffset)
	}
	parts := []string{i.Rule, i.Type, i.Schema, i.Table, i.Column, i.Clause, start, end}
	if scope := analysisinput.IssueScopeIdentity(i.Targets); scope != "" {
		parts = append(parts, scope)
	}
	return analysis.SemanticID("issue", parts...)
}

// SuggestionCandidateID returns the legacy identity of one producer suggestion.
// Use SuggestionCandidateIDs when projecting a complete Issue's suggestions so
// distinct payloads sharing this legacy identity can be disambiguated.
func SuggestionCandidateID(issueID string, s *analysisinput.Suggestion) string {
	definition := ""
	if s.Action != nil {
		definition = string(s.Action.Type)
	}
	if s.SummaryRef != nil {
		definition += ":" + s.SummaryRef.ID
	}
	parts := []string{issueID, "OPERATIONAL", definition}
	if s.ID != "" {
		parts = append(parts, s.ID)
	}
	return analysis.SemanticID("candidate", parts...)
}

// SuggestionCandidateIDs preserves unambiguous legacy identities and separates
// conflicting payloads deterministically. Message references use their ID and
// arguments, never their localized rendering. Text is a last-resort identity
// only when otherwise indistinguishable suggestions have no message reference.
func SuggestionCandidateIDs(issueID string, suggestions []*analysisinput.Suggestion) map[*analysisinput.Suggestion]string {
	type entry struct {
		suggestion *analysisinput.Suggestion
		structure  string
		text       string
	}
	groups := map[string][]*analysisinput.Suggestion{}
	for _, suggestion := range suggestions {
		if suggestion == nil {
			continue
		}
		id := SuggestionCandidateID(issueID, suggestion)
		groups[id] = append(groups[id], suggestion)
	}
	result := make(map[*analysisinput.Suggestion]string, len(suggestions))
	for legacy, group := range groups {
		if len(group) == 1 {
			result[group[0]] = legacy
			continue
		}
		entries := make([]entry, 0, len(group))
		texts := map[string]map[string]bool{}
		for _, suggestion := range group {
			structure, text := suggestionIdentityPayload(suggestion)
			item := entry{suggestion, structure, text}
			entries = append(entries, item)
			if texts[item.structure] == nil {
				texts[item.structure] = map[string]bool{}
			}
			texts[item.structure][item.text] = true
		}
		ambiguous := len(texts) > 1
		for _, values := range texts {
			ambiguous = ambiguous || len(values) > 1
		}
		for _, item := range entries {
			id := legacy
			if ambiguous {
				parts := []string{legacy, "producer-payload", item.structure}
				if len(texts[item.structure]) > 1 {
					parts = append(parts, item.text)
				}
				id = analysis.SemanticID("candidate", parts...)
			}
			result[item.suggestion] = id
		}
	}
	return result
}

func suggestionIdentityPayload(s *analysisinput.Suggestion) (string, string) {
	type messageIdentity struct {
		ID   string
		Args map[string]any
	}
	message := func(ref *analysis.MessageRef, text string) (messageIdentity, string) {
		if ref != nil && ref.ID != "" {
			var args map[string]any
			if len(ref.Args) > 0 {
				args = ref.Args
			}
			return messageIdentity{ref.ID, args}, ""
		}
		if ref != nil && ref.Default != "" {
			text = ref.Default
		}
		return messageIdentity{}, text
	}
	summary, summaryText := message(s.SummaryRef, s.Summary)
	reason, reasonText := message(s.ReasonRef, s.Reason)
	var actionType analysis.ActionType
	var sql, explanationText string
	var explanation messageIdentity
	if s.Action != nil {
		actionType, sql = s.Action.Type, s.Action.SQL
		explanation, explanationText = message(s.Action.ExplanationRef, s.Action.Explanation)
	}
	structure, _ := json.Marshal(struct {
		Type                         analysis.SuggestionType
		Target                       *analysis.RelationRef
		ActionType                   analysis.ActionType
		SQL                          string
		Summary, Reason, Explanation messageIdentity
	}{s.Type, s.Target, actionType, sql, summary, reason, explanation})
	text, _ := json.Marshal([]string{summaryText, reasonText, explanationText})
	return string(structure), string(text)
}

func distinctReportSuggestions(suggestions []*analysisinput.Suggestion, ids map[*analysisinput.Suggestion]string) []*analysisinput.Suggestion {
	selected := make(map[string]*analysisinput.Suggestion, len(ids))
	for _, suggestion := range suggestions {
		if suggestion == nil {
			continue
		}
		id := ids[suggestion]
		existing := selected[id]
		if existing == nil || suggestion.Priority > existing.Priority {
			selected[id] = suggestion
		} else if suggestion.Priority == existing.Priority {
			// Equivalent producer payloads may carry different display fallbacks.
			// Pick a stable representative, independent of discovery order.
			left, _ := json.Marshal(suggestion)
			right, _ := json.Marshal(existing)
			if string(left) < string(right) {
				selected[id] = suggestion
			}
		}
	}
	keys := make([]string, 0, len(selected))
	for id := range selected {
		keys = append(keys, id)
	}
	sort.Strings(keys)
	result := make([]*analysisinput.Suggestion, 0, len(keys))
	for _, id := range keys {
		result = append(result, selected[id])
	}
	return result
}

// CanonicalSuggestions selects the same deterministic representatives used by
// Build, allowing dialect adapters to retain matching legacy guidance without
// reintroducing duplicates. Neither suggestions nor their payloads are mutated.
func CanonicalSuggestions(issueID string, suggestions []*analysisinput.Suggestion) []*analysisinput.Suggestion {
	return distinctReportSuggestions(suggestions, SuggestionCandidateIDs(issueID, suggestions))
}

// UncollectedTable is identity-only; it never claims an empty physical catalog.
func UncollectedTable(engine analysis.Engine, schema, name string) analysis.TableSnapshot {
	return analysis.TableSnapshot{ID: analysis.SemanticID("table", string(engine), schema, name), Identity: analysis.RelationIdentity{Schema: schema, Name: name, Kind: "TABLE"}, References: []analysis.TableReference{},
		Structure:  analysis.TableStructure{Status: "NOT_COLLECTED", Scope: []string{}, Columns: []analysis.ColumnDefinition{}, Indexes: []analysis.IndexDefinition{}, Constraints: []analysis.ConstraintDefinition{}, Limitations: []analysis.Notice{}},
		Statistics: analysis.TableStatistics{Status: "NOT_COLLECTED", Scope: []string{}, Freshness: "UNKNOWN", EstimatedRows: analysis.Metric[float64]{Status: "NOT_COLLECTED"}, DataBytes: analysis.Metric[int64]{Status: "NOT_COLLECTED"}, IndexBytes: analysis.Metric[int64]{Status: "NOT_COLLECTED"}, Columns: []analysis.ColumnStatistics{}, Indexes: []analysis.IndexStatistics{}, Limitations: []analysis.Notice{}}}
}

// New initializes one report without constructing intermediate engine results.
func New(context analysis.AnalysisContext, status analysis.AnalysisStatus, opts analysis.RequestOptions, catalog *sqli18n.Catalog) *analysis.AnalyzeResult {
	level := "SUMMARY"
	if opts.DiagnosticDetails {
		level = "DETAILS"
	}
	effective := level
	if opts.OptimizationTrace {
		effective = "DETAILS"
	}
	r := &analysis.AnalyzeResult{SchemaVersion: analysis.ReportSchemaVersion, Context: analysis.AnalysisContext{SQL: context.SQL, Engine: context.Engine, EngineVersion: context.EngineVersion, Database: context.Database, DefaultSchema: context.DefaultSchema, Profile: context.Profile, Capabilities: append([]analysis.CapabilityStatus(nil), context.Capabilities...), Language: context.Language, Mode: context.Mode, Identity: analysis.SemanticID("analysis", string(context.Engine), context.SQL, context.Database, context.Profile.ID), Recording: analysis.RecordingReport{RequestedLevel: level, EffectiveLevel: effective, Status: analysis.AnalysisStatusPartial, Collections: []analysis.CollectionCount{}, Omissions: []analysis.Omission{}}}, Summary: analysis.AnalysisSummary{Status: status, CandidateDispositions: []analysis.DispositionCount{}, Conclusion: Message(catalog, context.Language, "report.conclusion", "Analysis completed within the declared coverage; estimates are not runtime predictions.", nil)}}
	if context.DefaultSchema != "" {
		r.Context.Identity = analysis.SemanticID("analysis", string(context.Engine), context.SQL, context.Database, context.Profile.ID, "default_schema", context.DefaultSchema)
	}
	r.Assessment.Coverage = analysis.CoverageReport{Status: analysis.AnalysisStatusPartial, Scope: []string{context.Mode}, Stages: []analysis.CheckRecord{}, Checks: []analysis.CheckRecord{}, Gaps: []analysis.Notice{}}
	gap := Notice(catalog, context.Language, "EXECUTION_NOT_OBSERVED", "Complete check execution recording is not available for this analysis.")
	r.Assessment.Coverage.Gaps = append(r.Assessment.Coverage.Gaps, gap)
	if r.Context.Recording.EffectiveLevel == "DETAILS" {
		r.Diagnostics = &analysis.DiagnosticReport{Status: analysis.AnalysisStatusPartial, Decisions: []analysis.DecisionRecord{}, Findings: []analysis.EvidenceRecord{}, RewriteAttempts: []analysis.RewriteAttemptDiagnostic{}, Omissions: []analysis.Omission{{Scope: "decisions", ReasonCode: "EXECUTION_NOT_OBSERVED"}}}
	}
	if opts.OptimizationTrace {
		r.DebugTrace = &analysis.DebugTraceReport{SchemaVersion: "analysis-debug/v1", Status: analysis.AnalysisStatusPartial, Events: []analysis.DebugEvent{}, SearchSummary: analysis.ObservationCount{Status: "UNAVAILABLE"}, CacheDiagnostics: analysis.ObservationCount{Status: "UNAVAILABLE"}, Omissions: []analysis.Omission{{Scope: "search/cache", ReasonCode: "EXECUTION_NOT_OBSERVED"}}}
	}
	return r
}

// Build projects existing engine facts. Missing instrumentation is declared,
// never inferred from the absence of issues or selected recommendations.
func Build(in *analysisinput.Result, mode string, opts analysis.RequestOptions, catalog *sqli18n.Catalog) *analysis.AnalyzeResult {
	if in == nil {
		return nil
	}
	r := New(analysis.AnalysisContext{SQL: in.SQL, Engine: in.Engine, EngineVersion: in.EngineVersion, Database: in.Database, DefaultSchema: in.DefaultSchema, Profile: in.Profile, Capabilities: in.Capabilities, Language: in.Language, Mode: mode}, in.Status, opts, catalog)
	if in.Engine == analysis.EnginePostgreSQL {
		r.Context.Recording.Omissions = append(r.Context.Recording.Omissions, analysis.Omission{Scope: "postgresql/report_recording", ReasonCode: "EXECUTION_NOT_OBSERVED"})
	}
	tableIDs := map[analysis.RelationRef]string{}
	for _, ref := range in.TablesAnalyzed {
		if ref.Schema == "" || ref.Relation == "" {
			continue
		}
		if _, ok := tableIDs[ref]; ok {
			continue
		}
		t := UncollectedTable(in.Engine, ref.Schema, ref.Relation)
		tableIDs[ref] = t.ID
		r.Tables = append(r.Tables, t)
	}
	knownEvidence := map[analysis.EvidenceRef]bool{}
	for _, id := range tableIDs {
		knownEvidence[analysis.EvidenceRef{Kind: "TABLE", ObjectID: id}] = true
	}
	for _, old := range in.Issues {
		if old != nil {
			knownEvidence[analysis.EvidenceRef{Kind: "FINDING", ObjectID: analysis.SemanticID("evidence", IssueID(old), "rule_finding")}] = true
		}
	}
	evidenceGap := false
	for _, old := range in.Issues {
		if old == nil {
			continue
		}
		targets := analysisinput.CopyIssueTargets(old.Targets)
		if len(targets) == 0 {
			targets = []analysis.SQLTarget{{BindingStatus: "UNRESOLVED", Location: old.Location, Clause: old.Clause}}
		}
		for i := range targets {
			target := &targets[i]
			if target.Clause == "" {
				target.Clause = old.Clause
			}
			if target.Location == nil && old.Location != nil {
				location := *old.Location
				target.Location = &location
			}
			if target.TableID == "" {
				target.TableID = tableIDs[analysis.RelationRef{Schema: old.Schema, Relation: old.Table}]
			}
			if target.TableID != "" && knownEvidence[analysis.EvidenceRef{Kind: "TABLE", ObjectID: target.TableID}] {
				target.BindingStatus = "BOUND"
			} else {
				target.TableID = ""
				target.BindingStatus = "UNRESOLVED"
			}
			if len(target.Columns) == 0 && old.Column != "" {
				target.Columns = []string{old.Column}
			}
		}
		// Sorting copies makes multi-target findings deterministic without
		// changing the producer's occurrence/column slices.
		sort.SliceStable(targets, func(i, j int) bool {
			a, _ := json.Marshal(targets[i])
			b, _ := json.Marshal(targets[j])
			return string(a) < string(b)
		})
		target := targets[0]
		evidence := []analysis.EvidenceRef{}
		for _, ref := range old.Evidence {
			if knownEvidence[ref] {
				evidence = append(evidence, ref)
			} else {
				evidenceGap = true
			}
		}
		issue := &analysis.Issue{ID: IssueID(old), Code: old.Type, Rule: old.Rule, Source: old.Source, Category: old.Category, Severity: old.Severity, Location: old.Location, Targets: targets, Evidence: evidence, Advice: analysis.IssueAdvice{Status: "NOT_EVALUATED"}}
		issue.Description = FromRef(catalog, in.Language, old.DescriptionRef, "report.issue.description", "A SQL diagnostic was reported by this rule.")
		issue.Title = issue.Description
		issue.Suggestions = []*analysis.Suggestion{}
		findingID := analysis.SemanticID("evidence", issue.ID, "rule_finding")
		dependencies := append([]analysis.EvidenceRef{}, evidence...)
		if target.TableID != "" {
			dependencies = append(dependencies, analysis.EvidenceRef{Kind: "TABLE", ObjectID: target.TableID})
		}
		r.Assessment.Evidence = append(r.Assessment.Evidence, analysis.EvidenceRecord{ID: findingID, Kind: "FINDING", Source: string(old.Source), Quality: "RULE_REPORTED", ClaimStrength: "FACT", Dependencies: dependencies, Finding: &analysis.FindingFact{Rule: old.Rule, Code: old.Type, Targets: analysisinput.CopyIssueTargets(targets)}})
		issue.Evidence = append(issue.Evidence, analysis.EvidenceRef{Kind: "FINDING", ObjectID: findingID})
		candidateIDs := SuggestionCandidateIDs(issue.ID, old.Suggestions)
		for _, s := range distinctReportSuggestions(old.Suggestions, candidateIDs) {
			kind := "OPERATIONAL"
			cID := candidateIDs[s]
			// Generic suggestions do not prove a structured design. A dialect may
			// replace this guidance using its separately recorded design evidence.
			msg := FromRef(catalog, in.Language, s.SummaryRef, "report.advice", "Review this SQL analysis recommendation.")
			aID := analysis.SemanticID("action", cID, "advice")
			action := analysis.ActionDefinition{ID: aID, Kind: "OPERATIONAL", Target: target, Operational: &msg}
			c := analysis.CandidateReport{ID: cID, Kind: kind, Rule: old.Rule, IssueIDs: []string{issue.ID}, FindingIDs: []string{}, Targets: analysisinput.CopyIssueTargets(targets), Actions: []analysis.ActionDefinition{action}, Evidence: append([]analysis.EvidenceRef{}, issue.Evidence...), Disposition: "ADVISORY_ONLY", EvaluationIDs: []string{}, GenerationReasons: []analysis.RationaleClaim{}}
			c.FinalDecision = Decision(cID, "CANDIDATE", "RECOMMENDATION", "ADVISORY_ONLY", "STRUCTURED_ACTION_NOT_RECORDED", msg)
			r.Assessment.Candidates = append(r.Assessment.Candidates, c)
			var reason *analysis.Message
			if s.ReasonRef != nil {
				m := FromRef(catalog, in.Language, s.ReasonRef, "report.advice.reason", "")
				reason = &m
			}
			rec := Proposal(c, s.Priority, msg, reason, in.Language, catalog)
			// Preserve advice without releasing SQL from unstructured facts.
			rec.Limitations = append(rec.Limitations, Notice(catalog, in.Language, "STRUCTURED_ACTION_NOT_RECORDED", "Required operation details or applicability information are missing, so executable SQL is unavailable."))
			r.Recommendations = append(r.Recommendations, rec)
			issue.Advice.Status = "ADVISORY_ONLY"
		}
		r.Issues = append(r.Issues, issue)
	}
	if evidenceGap {
		r.Assessment.Limitations = append(r.Assessment.Limitations, Notice(catalog, in.Language, "EVIDENCE_REFERENCE_NOT_RECORDED", "A producer referenced evidence that was not recorded; the missing reference was not promoted to a report fact."))
	}
	if in.NativeExplain != nil {
		source := "EXPLAIN"
		if mode == "PROVIDED_RUNTIME_PLAN" {
			source = mode
		}
		native := *in.NativeExplain
		native.Relations = append([]analysis.NativeRelationAccess(nil), native.Relations...)
		native.Limitations = nil
		r.Assessment.NativePlan = &analysis.NativePlanReport{Source: source, Engine: in.Engine, EngineVersion: in.EngineVersion, Provider: string(in.Engine) + "_NATIVE", Unit: "NATIVE_PLANNER_COST", Summary: native, StructureStatus: "SUMMARY_ONLY", Limitations: []analysis.Notice{}}
		for _, d := range in.NativeExplain.Limitations {
			r.Assessment.NativePlan.Limitations = append(r.Assessment.NativePlan.Limitations, Notice(catalog, in.Language, string(d.Code), "Some native plan evidence is unavailable."))
		}
	}
	for _, d := range append(append([]analysis.Diagnostic(nil), in.Warnings...), in.Unsupported...) {
		r.Assessment.Limitations = append(r.Assessment.Limitations, Notice(catalog, in.Language, string(d.Code), "Some requested evidence is unavailable; inspect the declared analysis coverage."))
	}
	projectWhatIf(r, in.WhatIf, catalog)
	ProjectRewrites(r, in.LogicalRewrites, opts.ExecutableRewrites, catalog)
	Finalize(r)
	return r
}

// Notice creates a stable, localizable gap without exposing raw engine errors.
func Notice(catalog *sqli18n.Catalog, lang, code, english string) analysis.Notice {
	if code == "MODEL_PLAN_TREE_NOT_RECORDED" {
		english = "The model has not recorded a physical tree for this plan."
	}
	return analysis.Notice{ID: analysis.SemanticID("notice", code), Code: code, Message: Message(catalog, lang, "report.notice."+code, english, nil), Targets: []analysis.SQLTarget{}}
}

// Decision builds a uniquely scoped final or intermediate decision.
func Decision(id, kind, stage, outcome, code string, msg analysis.Message) analysis.DecisionRecord {
	return analysis.DecisionRecord{ID: analysis.SemanticID("decision", id, stage, outcome, code), Stage: stage, Subject: analysis.SubjectRef{Kind: kind, ObjectID: id}, Outcome: outcome, ReasonCode: code, Message: msg, Evidence: []analysis.EvidenceRef{}}
}

// Finalize derives counts from observed business facts and normalizes ordering.
func Finalize(r *analysis.AnalyzeResult, observed ...map[string]int) {
	r.Summary.IssueCount = len(r.Issues)
	r.Summary.RecommendationCount = len(r.Recommendations)
	counts := map[string]int{}
	for _, c := range r.Assessment.Candidates {
		counts[c.Disposition]++
	}
	if len(observed) > 0 && observed[0] != nil {
		counts = map[string]int{}
		for disposition, count := range observed[0] {
			counts[disposition] = count
		}
		for _, c := range r.Assessment.Candidates {
			if c.Kind == "REWRITE" {
				counts[c.Disposition]++
			}
		}
	}
	r.Summary.CandidateDispositions = []analysis.DispositionCount{}
	for _, d := range []string{"RECOMMENDED", "REJECTED", "NOT_EVALUABLE", "NOT_EVALUATED", "MERGED", "SUPERSEDED", "ADVISORY_ONLY"} {
		if counts[d] > 0 {
			r.Summary.CandidateDispositions = append(r.Summary.CandidateDispositions, analysis.DispositionCount{Disposition: d, Count: counts[d]})
		}
	}
	r.Canonicalize()
}

func alternative(e analysis.CostEstimate, ctx analysis.EvaluationContext, id, side string) *analysis.EvaluationAlternative {
	rows := e.OutputRows
	return &analysis.EvaluationAlternative{Status: "AVAILABLE", Context: ctx, UsedIndexes: []string{}, Limitations: []analysis.Notice{}, Plan: &analysis.EstimatedPlan{ID: analysis.SemanticID("plan", id, side), Origin: "SQL_GUNYU_MODEL", Summary: analysis.PlanSummary{TotalCost: e.Cost, OutputRows: &rows, Confidence: &e.Confidence}, Accesses: []analysis.EstimatedAccess{}, StructureStatus: "SUMMARY_ONLY", Limitations: []analysis.Notice{}}}
}

// WhatIfEvaluationID identifies a recorded alternative in the public report.
func WhatIfEvaluationID(reportIdentity, alternativeID, analysisIdentity string) string {
	return analysis.SemanticID("evaluation", reportIdentity, alternativeID, analysisIdentity)
}

func projectWhatIf(r *analysis.AnalyzeResult, w *analysis.WhatIfEvaluation, catalog *sqli18n.Catalog) {
	if w == nil {
		return
	}
	for _, code := range w.Limitations {
		r.Assessment.Limitations = append(r.Assessment.Limitations, Notice(catalog, r.Context.Language, string(code), "The model comparison is subject to this recorded limitation."))
	}
	for _, d := range append(append([]analysis.Diagnostic{}, w.Warnings...), w.Unsupported...) {
		message := "Some requested evidence is unavailable; inspect the declared analysis coverage."
		if d.Code == analysis.DiagnosticHypoPGUnavailable && d.Message != "" {
			message = d.Message
		}
		if d.Code == analysis.DiagnosticSearchIncomplete {
			message = "The HypoPG search budget was reached. Some index designs or combinations were not evaluated."
		}
		if d.Code == analysis.DiagnosticHypoPGScenarioFailed {
			message = "One or more HypoPG scenarios failed. See their decisions for details."
		}
		r.Assessment.Limitations = append(r.Assessment.Limitations, Notice(catalog, r.Context.Language, string(d.Code), message))
	}
	ctx := analysis.EvaluationContext{Provider: w.Provider, ModelIdentity: w.ModelIdentity, Scope: w.Scope, AnalysisIdentity: w.AnalysisIdentity, LogicalQueryFingerprint: w.LogicalQueryFingerprint, CatalogIdentity: w.CatalogIdentity, StatisticsIdentity: w.StatisticsIdentity}
	for _, c := range w.Candidates {
		if c.Status == analysis.WhatIfNotEvaluated {
			continue
		}
		id := WhatIfEvaluationID(r.Context.Identity, c.ID, w.AnalysisIdentity)
		msg := Message(catalog, r.Context.Language, "report.model_comparison", "Comparison within one declared model; not a runtime prediction.", nil)
		e := analysis.EvaluationReport{ID: id, Kind: "PHYSICAL_DESIGN", Status: string(c.Status), Title: msg, Scenario: analysis.EvaluationScenario{Scope: w.Scope, CandidateIDs: []string{}, ActionIDs: []string{}, Changes: []analysis.ScenarioChange{}, SearchMode: "ENGINE_RECORDED"}, Limitations: []analysis.Notice{Notice(catalog, r.Context.Language, "MODEL_PLAN_TREE_NOT_RECORDED", "The engine has not recorded a complete physical plan tree.")}}
		if c.Status == analysis.WhatIfFailed && w.Provider == analysis.CostProviderPostgreSQLNativeHypoPG {
			// Cleanup confirmed the baseline was collected in a trustworthy
			// snapshot. The failed attempt has no candidate plan or comparison.
			if nativeHypoPGCostSpace(w) && validRecordedEstimate(w.Baseline) && w.Baseline.Cost > 0 {
				e.Baseline = alternative(*w.Baseline, ctx, id, "baseline")
				e.Baseline.Plan.Origin = "POSTGRESQL_NATIVE_HYPOPG"
			}
			msg := Message(catalog, r.Context.Language, "report.not_evaluable", "The requested model comparison could not be evaluated.", nil)
			e.Decision = Decision(id, "EVALUATION", "COST", e.Status, c.Reason, msg)
			r.Summary.Status = analysis.AnalysisStatusPartial
			r.Assessment.Evaluations = append(r.Assessment.Evaluations, e)
			continue
		}
		failure := recordedComparisonFailure(w, c)
		if failure == "" && w.Baseline != nil {
			e.Baseline = alternative(*w.Baseline, ctx, id, "baseline")
		}
		if failure == "" && c.Estimate != nil {
			e.Candidate = alternative(*c.Estimate, ctx, id, "candidate")
			if w.Provider == analysis.CostProviderPostgreSQLNativeHypoPG {
				e.Candidate.UsedIndexes = append(e.Candidate.UsedIndexes, c.UsedHypotheticalIndexes...)
			}
		}
		e.Decision = Decision(id, "EVALUATION", "COST", e.Status, "ENGINE_COMPARISON_RECORDED", msg)
		if failure != "" {
			e.Status = string(analysis.WhatIfNotEvaluable)
			unavailable := Message(catalog, r.Context.Language, "report.not_evaluable", "The requested model comparison could not be evaluated.", nil)
			e.Decision = Decision(id, "EVALUATION", "COST", e.Status, failure, unavailable)
			r.Summary.Status = analysis.AnalysisStatusPartial
		} else if e.Baseline != nil && e.Candidate != nil {
			e.Comparison = &analysis.EvaluationComparison{Status: "COMPARABLE", StructureStatus: "UNAVAILABLE", NodeMatches: []analysis.NodeMatch{}, Summary: msg}
			if w.Baseline.Cost > 0 {
				e.Comparison.Cost = &analysis.RelativeModelCost{ModelCostRatio: c.ModelCostRatio, ModelCostReductionPercent: c.ModelCostReductionPercent, Interpretation: c.Interpretation}
			}
		}
		if w.Provider == analysis.CostProviderPostgreSQLNativeHypoPG {
			for _, a := range []*analysis.EvaluationAlternative{e.Baseline, e.Candidate} {
				if a != nil && a.Plan != nil {
					a.Plan.Origin = "POSTGRESQL_NATIVE_HYPOPG"
				}
			}
		}
		r.Assessment.Evaluations = append(r.Assessment.Evaluations, e)
	}
	if len(w.Candidates) == 0 && w.Status == analysis.WhatIfNotEvaluable {
		id := analysis.SemanticID("evaluation", r.Context.Identity, "not_evaluable")
		title := Message(catalog, r.Context.Language, "report.evaluation.not_evaluable_title", "Optimization comparison was not evaluated.", nil)
		msg := Message(catalog, r.Context.Language, "report.not_evaluable", "The requested model comparison could not be evaluated.", nil)
		r.Assessment.Evaluations = append(r.Assessment.Evaluations, analysis.EvaluationReport{ID: id, Kind: "PHYSICAL_DESIGN", Status: "NOT_EVALUABLE", Title: title, Scenario: analysis.EvaluationScenario{Scope: w.Scope, CandidateIDs: []string{}, ActionIDs: []string{}, Changes: []analysis.ScenarioChange{}}, Decision: Decision(id, "EVALUATION", "COST", "NOT_EVALUABLE", "MODEL_UNSUPPORTED", msg), Limitations: []analysis.Notice{}})
	}
}

// ProjectRewrites projects actionable rewrite attempts as candidates and keeps
// no-op attempts in diagnostics when detailed recording was requested.
func ProjectRewrites(r *analysis.AnalyzeResult, report *analysis.LogicalRewriteReport, executable bool, catalog *sqli18n.Catalog) {
	if report == nil {
		return
	}
	for _, a := range report.Attempts {
		id := analysis.SemanticID("candidate", r.Context.Identity, a.AttemptID)
		actionID := analysis.SemanticID("action", id, "rewrite")
		definition := analysis.RewriteDefinition{AttemptID: a.AttemptID, Strategy: a.Strategy, Qualified: a.Qualified, Executable: a.Executable, Selected: a.Selected, SafetyStatus: a.SafetyStatus, Diff: a.DiffSummary, BaselineFingerprint: a.BaselineFingerprint, CandidateFingerprint: a.CandidateFingerprint, EvidenceIdentities: append([]string(nil), a.EvidenceIdentities...)}
		if rewriteHasNoSemanticChange(a) {
			if r.Diagnostics != nil {
				msg := rewriteDecisionMessage(catalog, r.Context.Language, "NO_SEMANTIC_CHANGE", a.Strategy)
				r.Diagnostics.RewriteAttempts = append(r.Diagnostics.RewriteAttempts, analysis.RewriteAttemptDiagnostic{
					ID:         analysis.SemanticID("rewrite_attempt", r.Context.Identity, a.AttemptID),
					Definition: definition,
					Stage:      "SEMANTIC_GATE",
					Outcome:    "NOT_PROMOTED",
					ReasonCode: "NO_SEMANTIC_CHANGE",
					Message:    msg,
				})
			}
			continue
		}

		disposition, code := "ADVISORY_ONLY", "SEMANTIC_QUALIFICATION_FAILED"
		if a.Qualified {
			code = "NOT_SELECTED"
		}
		if a.Selected && a.Qualified && !a.Executable {
			code = "REWRITE_NOT_RENDERABLE"
		}
		if a.Selected && a.Qualified && a.Executable {
			disposition = "RECOMMENDED"
			code = "RECOMMENDATION_POLICY_PASSED"
		}
		candidateMsg := rewriteDecisionMessage(catalog, r.Context.Language, code, a.Strategy)
		c := analysis.CandidateReport{ID: id, Kind: "REWRITE", Rule: a.Strategy, IssueIDs: []string{}, FindingIDs: []string{}, Targets: []analysis.SQLTarget{}, Evidence: []analysis.EvidenceRef{}, Disposition: disposition, EvaluationIDs: []string{}, Actions: []analysis.ActionDefinition{{ID: actionID, Kind: "REWRITE", Target: analysis.SQLTarget{BindingStatus: "NOT_APPLICABLE"}, Rewrite: &definition}}}
		c.FinalDecision = Decision(id, "CANDIDATE", "SEMANTIC_GATE", disposition, code, candidateMsg)
		if cost := a.CostComparison; cost != nil {
			args := map[string]any{"Strategy": a.Strategy}
			title := Message(catalog, r.Context.Language, "report.rewrite.evaluation_title", "Model comparison for rewrite strategy {{.Strategy}}.", args)
			evaluationMsg := Message(catalog, r.Context.Language, "report.rewrite.evaluation_decision", "The rewrite strategy {{.Strategy}} was compared under the declared internal model.", args)
			summary := Message(catalog, r.Context.Language, "report.rewrite.evaluation_summary", "This rewrite comparison uses the declared internal model and is not a runtime prediction.", args)
			eid := analysis.SemanticID("evaluation", id, cost.AnalysisIdentity)
			ctx := analysis.EvaluationContext{Provider: cost.Provider, ModelIdentity: cost.ModelIdentity, Scope: cost.Scope, AnalysisIdentity: cost.AnalysisIdentity, LogicalQueryFingerprint: cost.LogicalQueryFingerprint, CatalogIdentity: cost.CatalogIdentity, StatisticsIdentity: cost.StatisticsIdentity}
			e := analysis.EvaluationReport{ID: eid, Kind: "REWRITE", Status: string(cost.Status), Title: title, Scenario: analysis.EvaluationScenario{Scope: cost.Scope, CandidateIDs: []string{id}, ActionIDs: []string{actionID}, RewriteAttemptID: a.AttemptID, Changes: []analysis.ScenarioChange{{Kind: "QUALIFIED_REWRITE", ActionID: actionID}}, SearchMode: "ENGINE_RECORDED", IndependentEvaluation: true}, Decision: Decision(eid, "EVALUATION", "COST", string(cost.Status), cost.ReasonCode, evaluationMsg), Limitations: []analysis.Notice{}}
			if cost.Status != analysis.WhatIfNotEvaluable {
				for _, code := range cost.Limitations {
					e.Limitations = append(e.Limitations, Notice(catalog, r.Context.Language, string(code), "The model comparison is subject to this recorded limitation."))
				}
				e.Baseline = alternative(cost.Baseline, ctx, eid, "baseline")
				ctx.LogicalQueryFingerprint = a.CandidateFingerprint
				e.Candidate = alternative(cost.Candidate, ctx, eid, "candidate")
				e.Comparison = &analysis.EvaluationComparison{Status: "COMPARABLE", Cost: &analysis.RelativeModelCost{ModelCostRatio: cost.ModelCostRatio, ModelCostReductionPercent: cost.ModelCostReductionPercent, Interpretation: cost.Interpretation}, NodeMatches: []analysis.NodeMatch{}, StructureStatus: "UNAVAILABLE", Summary: summary}
			}
			r.Assessment.Evaluations = append(r.Assessment.Evaluations, e)
			c.EvaluationIDs = []string{eid}
			c.FinalDecision.EvaluationID = eid
		}
		r.Assessment.Candidates = append(r.Assessment.Candidates, c)
		if disposition == "RECOMMENDED" {
			rec := Proposal(c, 0, candidateMsg, nil, r.Context.Language, catalog)
			rec.Actions[0].Execution.Availability = "NOT_REQUESTED"
			if executable && a.SQL != "" && rec.Validation.SemanticSafety.Status == "PASSED" {
				rec.Actions[0].Execution = analysis.ActionExecution{Availability: "AVAILABLE", SQL: a.SQL}
			}
			r.Recommendations = append(r.Recommendations, rec)
		}
	}
}

func rewriteHasNoSemanticChange(a analysis.LogicalRewriteAttempt) bool {
	if a.NoSemanticChange {
		return true
	}
	return a.BaselineFingerprint != "" && a.BaselineFingerprint == a.CandidateFingerprint
}

func rewriteDecisionMessage(catalog *sqli18n.Catalog, lang, code, strategy string) analysis.Message {
	args := map[string]any{"Strategy": strategy}
	switch code {
	case "NO_SEMANTIC_CHANGE":
		return Message(catalog, lang, "report.rewrite.no_semantic_change", "Rewrite strategy {{.Strategy}} produced no logical semantic change and was not promoted to a candidate.", args)
	case "SEMANTIC_QUALIFICATION_FAILED":
		return Message(catalog, lang, "report.rewrite.semantic_qualification_failed", "Rewrite strategy {{.Strategy}} did not pass semantic qualification.", args)
	case "REWRITE_NOT_RENDERABLE":
		return Message(catalog, lang, "report.rewrite.not_renderable", "Rewrite strategy {{.Strategy}} was selected but could not be rendered safely.", args)
	case "NOT_SELECTED":
		return Message(catalog, lang, "report.rewrite.not_selected", "Rewrite strategy {{.Strategy}} passed semantic qualification but was not selected.", args)
	case "RECOMMENDATION_POLICY_PASSED":
		return Message(catalog, lang, "report.rewrite.recommended", "Rewrite strategy {{.Strategy}} passed semantic qualification and recommendation policy.", args)
	default:
		return Message(catalog, lang, "report.rewrite", "Logical rewrite strategy {{.Strategy}} was considered under its recorded semantic qualification.", args)
	}
}

// Validate turns programming errors in report assembly into explicit errors.
func Validate(r *analysis.AnalyzeResult) error {
	if err := r.ValidateReferences(); err != nil {
		return fmt.Errorf("assemble analysis report: %w", err)
	}
	return nil
}
