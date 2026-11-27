package optimizer

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisreport"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
)

type publicReportProjector struct {
	catalog      *sqli18n.Catalog
	report       *analysis.AnalyzeResult
	facts        *OptimizeResult
	tables       map[RelationRef]string
	issues       map[string]*Issue
	options      analysis.RequestOptions
	qualifiedSQL map[string]string
}

// buildPublicReport projects optimizer facts into the stable report contract.
// Engine metadata must come from the caller's actual server observation.
func buildPublicReport(facts *OptimizeResult, engine analysis.AnalysisContext, options analysis.RequestOptions, catalog *sqli18n.Catalog, mode string) *analysis.AnalyzeResult {
	if facts == nil {
		return nil
	}
	if catalog == nil {
		catalog = sqli18n.NewCatalog()
	}
	if engine.SQL == "" {
		engine.SQL = facts.SQL
	}
	if engine.Language == "" {
		engine.Language = facts.Language
	}
	if engine.Database == "" {
		engine.Database = facts.Database
	}
	if mode == "" {
		mode = engine.Mode
	}
	if mode == "" {
		mode = "STATIC"
	}
	language := options.Language
	if language == "" {
		language = engine.Language
	}
	if language == "" {
		language = facts.Language
	}
	if language == "" {
		language = "en"
	}
	context := analysis.AnalysisContext{
		SQL: facts.SQL, Engine: analysis.EngineMySQL, EngineVersion: engine.EngineVersion,
		Database: facts.Database, Profile: engine.Profile,
		Capabilities: engine.Capabilities, Language: language, Mode: mode,
	}
	report := analysisreport.New(context, publicAnalysisStatus(facts.Status), options, catalog)
	projector := &publicReportProjector{
		catalog: catalog, report: report, facts: facts,
		tables: map[RelationRef]string{}, issues: map[string]*Issue{},
		options: options,
	}
	projector.projectTables()
	projector.projectIssues()
	projector.projectNativePlan()
	projector.projectEvaluation()
	projector.projectCandidates()
	projector.projectScenario()
	projector.projectCandidateScenarios()
	projector.projectEvidenceLimitations()
	projector.projectCoverage()
	projector.projectDiagnostics()
	projector.projectCandidateReasons()
	selectedEvaluationID := ""
	if len(report.Assessment.Evaluations) > 0 {
		selectedEvaluationID = report.Assessment.Evaluations[0].ID
	}
	analysisreport.ProjectProposalBenefits(report, catalog, selectedEvaluationID, canPublishMySQLBenefit)
	projector.projectOpportunityImprovementIssues()
	projector.projectQualifiedExecutions()
	analysisreport.Finalize(report)
	return report
}

// BuildPublicReport projects MySQL optimizer facts into the stable public report.
// Engine metadata must come from the caller's actual server observation.
func BuildPublicReport(facts *OptimizeResult, engine analysis.AnalysisContext, options analysis.RequestOptions, catalog *sqli18n.Catalog) *analysis.AnalyzeResult {
	return buildPublicReport(facts, engine, options, catalog, engine.Mode)
}

func publicAnalysisStatus(status AnalysisStatus) analysis.AnalysisStatus {
	switch status {
	case AnalysisStatusComplete:
		return analysis.AnalysisStatusComplete
	case AnalysisStatusUnsupported:
		return analysis.AnalysisStatusUnsupported
	default:
		return analysis.AnalysisStatusPartial
	}
}

func tableID(schema, table string) string {
	return analysis.SemanticID("table", string(analysis.EngineMySQL), schema, table)
}

func referenceID(schema, table, alias, queryBlock, planPath string) string {
	return analysis.SemanticID("table-reference", string(analysis.EngineMySQL), schema, table, alias, queryBlock, planPath)
}

func (p *publicReportProjector) projectTables() {
	seen := map[string]bool{}
	for _, ref := range p.facts.TablesAnalyzed {
		if ref.Table == "" {
			continue
		}
		id := tableID(ref.Database, ref.Table)
		if seen[id] {
			continue
		}
		seen[id] = true
		p.tables[ref] = id
		snapshot := analysisreport.UncollectedTable(analysis.EngineMySQL, ref.Database, ref.Table)
		for _, structure := range p.facts.TableStructures {
			if structure.Database == ref.Database && structure.Table == ref.Table && structure.snapshot != nil {
				snapshot = (&analysis.AnalyzeResult{Tables: []analysis.TableSnapshot{*structure.snapshot}}).Clone().Tables[0]
				break
			}
			if structure.Database == ref.Database && structure.Table == ref.Table && structure.CreateTableSQL != "" {
				snapshot.Structure.Status = "SUMMARY_ONLY"
				snapshot.Structure.SnapshotID = analysis.SemanticID("schema-snapshot", id, structure.CreateTableSQL)
				snapshot.Structure.Scope = []string{"SERVER_DEFINITION"}
				break
			}
		}
		p.report.Tables = append(p.report.Tables, snapshot)
	}
	if p.facts.NativeExplain != nil {
		for _, access := range p.facts.NativeExplain.Accesses {
			p.addTableReference(access.Database, access.PhysicalTable, access.Alias, strconv.Itoa(access.QueryBlockID), access.PlanPath, access.BindingStatus)
		}
	}
	if p.facts.WhatIf != nil {
		for _, plan := range []*ModelPlanEstimate{&p.facts.WhatIf.Baseline, &p.facts.WhatIf.Candidate} {
			for _, access := range plan.Accesses {
				p.addTableReference(access.Database, access.PhysicalTable, access.Alias, strconv.Itoa(access.QueryBlockID), access.PlanPath, "MAPPED")
			}
		}
	}
}

func (p *publicReportProjector) addTableReference(schema, table, alias, queryBlock, planPath, binding string) {
	if schema == "" || table == "" {
		return
	}
	id := tableID(schema, table)
	for i := range p.report.Tables {
		if p.report.Tables[i].ID != id {
			continue
		}
		refID := referenceID(schema, table, alias, queryBlock, planPath)
		for _, ref := range p.report.Tables[i].References {
			if ref.ID == refID {
				return
			}
		}
		p.report.Tables[i].References = append(p.report.Tables[i].References, analysis.TableReference{
			ID: refID, QueryBlockID: queryBlock, Alias: alias, Role: "ACCESS",
		})
		return
	}
	p.tables[RelationRef{Database: schema, Table: table}] = id
	snapshot := analysisreport.UncollectedTable(analysis.EngineMySQL, schema, table)
	snapshot.References = []analysis.TableReference{{
		ID:           referenceID(schema, table, alias, queryBlock, planPath),
		QueryBlockID: queryBlock, Alias: alias, Role: "ACCESS",
	}}
	p.report.Tables = append(p.report.Tables, snapshot)
}

func (p *publicReportProjector) target(issue *Issue) analysis.SQLTarget {
	columns := append([]string(nil), issue.Columns...)
	target := analysis.SQLTarget{
		Clause: issue.Clause, Columns: columns, BindingStatus: "UNRESOLVED",
		PlanPath: issue.PlanPath, Alias: issue.TableAlias,
	}
	if issue.StartOffset != 0 || issue.EndOffset != 0 || issue.StartLine != 0 || issue.StartColumn != 0 {
		target.Location = &analysis.Location{
			StartOffset: issue.StartOffset, EndOffset: issue.EndOffset,
			Line: issue.StartLine, Column: issue.StartColumn,
		}
	}
	if issue.QueryBlockID != 0 {
		target.QueryBlockID = strconv.Itoa(issue.QueryBlockID)
	}
	if issue.Database == "" {
		return target
	}
	id, ok := p.tables[RelationRef{Database: issue.Database, Table: issue.Table}]
	if !ok || id == "" {
		return target
	}
	target.TableID, target.BindingStatus = id, "BOUND"
	for _, table := range p.report.Tables {
		if table.ID != id {
			continue
		}
		candidate := referenceID(issue.Database, issue.Table, issue.TableAlias, target.QueryBlockID, issue.PlanPath)
		for _, reference := range table.References {
			if reference.ID == candidate {
				target.ReferenceID = candidate
				break
			}
		}
	}
	return target
}

func (p *publicReportProjector) projectIssues() {
	for _, old := range p.facts.Issues {
		if old == nil {
			continue
		}
		target := p.target(old)
		issueID := reportIssueID(old)
		title := analysisreport.FromRef(p.catalog, p.report.Context.Language, publicMessageRef(old.MessageRef, old.Message), "report.issue.description", "A SQL diagnostic was reported by this rule.")
		description := title
		if old.DetailRef != nil || strings.TrimSpace(old.Detail) != "" {
			description = analysisreport.FromRef(p.catalog, p.report.Context.Language, publicMessageRef(old.DetailRef, old.Detail), "report.issue.detail", "Additional SQL diagnostic context.")
		}
		issue := ToPublicIssue(old)
		issue.ID, issue.Title, issue.Description = issueID, title, description
		issue.Message, issue.Targets, issue.Location = title.Text, []analysis.SQLTarget{target}, target.Location
		if len(old.Columns) == 1 {
			issue.Column = old.Columns[0]
		}
		issue.Suggestions = p.publicIssueSuggestions(old, issue.ID)
		findingID := analysis.SemanticID("evidence", issue.ID, "rule_finding")
		dependencies := []analysis.EvidenceRef{}
		if target.TableID != "" {
			dependencies = append(dependencies, analysis.EvidenceRef{Kind: "TABLE", ObjectID: target.TableID})
		}
		p.report.Assessment.Evidence = append(p.report.Assessment.Evidence, analysis.EvidenceRecord{
			ID: findingID, Kind: "FINDING", Source: string(old.Source), Quality: "RULE_REPORTED",
			ClaimStrength: "FACT", Dependencies: dependencies,
			Finding: &analysis.FindingFact{Rule: old.Rule, Code: string(old.Type), Targets: []analysis.SQLTarget{target}},
		})
		issue.Evidence = append(issue.Evidence, analysis.EvidenceRef{Kind: "FINDING", ObjectID: findingID})
		p.report.Issues = append(p.report.Issues, issue)
		p.issues[issue.ID] = old
	}
}

// ToPublicIssue projects one MySQL rule finding into the engine-neutral issue
// shape without inventing physical bindings. Callers that own table snapshots
// replace Targets and Location with the resolved SQL targets.
func ToPublicIssue(old *Issue) *analysis.Issue {
	if old == nil {
		return nil
	}
	issue := &analysis.Issue{
		ID: old.ID, Code: string(old.Type), Rule: old.Rule, Source: analysis.IssueSource(old.Source),
		Category: string(old.Category), Severity: old.Severity, Clause: old.Clause,
		Type: string(old.Type), Schema: old.Database, Table: old.Table,
		Message: old.Message, Title: analysis.Message{Text: old.Message}, Description: analysis.Message{Text: old.Message},
		Targets: []analysis.SQLTarget{}, Location: nil, Evidence: []analysis.EvidenceRef{},
		Suggestions: []*analysis.Suggestion{}, Advice: analysis.IssueAdvice{Status: "NOT_EVALUATED"},
	}
	if len(old.Columns) > 0 {
		issue.Column = old.Columns[0]
	}
	if old.StartOffset != 0 || old.EndOffset != 0 || old.StartLine != 0 || old.StartColumn != 0 {
		issue.Location = &analysis.Location{StartOffset: old.StartOffset, EndOffset: old.EndOffset, Line: old.StartLine, Column: old.StartColumn}
	}
	issue.Suggestions = ToPublicSuggestions(old)
	return issue
}

// ToPublicSuggestions projects MySQL guidance without promoting its SQL text
// into an executable action.
func ToPublicSuggestions(old *Issue) []*analysis.Suggestion {
	out := make([]*analysis.Suggestion, 0, len(old.Suggestions))
	for _, suggestion := range old.Suggestions {
		if suggestion == nil {
			continue
		}
		suggestionType := analysis.SuggestionRewrite
		if suggestion.Index != nil || suggestion.HasIndexAction() {
			suggestionType = analysis.SuggestionIndex
		}
		summary := analysis.Message{Text: suggestion.Message}
		if suggestion.MessageRef != nil {
			summary.Ref = analysis.MessageRef{ID: suggestion.MessageRef.ID, Default: suggestion.MessageRef.Default}
			for key, value := range suggestion.MessageRef.Args {
				if summary.Ref.Args == nil {
					summary.Ref.Args = map[string]any{}
				}
				summary.Ref.Args[key] = value
			}
		}
		out = append(out, &analysis.Suggestion{
			ID: suggestion.ID, Type: suggestionType,
			Summary: summary.Text, SummaryRef: &summary.Ref,
			Reason: suggestion.Reason, Target: &analysis.RelationRef{Schema: old.Database, Relation: old.Table},
		})
	}
	return out
}

func (p *publicReportProjector) publicIssueSuggestions(old *Issue, issueID string) []*analysis.Suggestion {
	out := make([]*analysis.Suggestion, 0, len(old.Suggestions))
	for _, suggestion := range old.Suggestions {
		if suggestion == nil {
			continue
		}
		suggestionType := analysis.SuggestionRewrite
		if suggestion.Index != nil || suggestion.HasIndexAction() {
			suggestionType = analysis.SuggestionIndex
		}
		summary := analysisreport.FromRef(p.catalog, p.report.Context.Language, publicMessageRef(suggestion.MessageRef, suggestion.Message), "report.mysql.suggestion", "SQL guidance")
		out = append(out, &analysis.Suggestion{
			ID: reportIssueSuggestionID(issueID, suggestion), Type: suggestionType,
			Summary: summary.Text, SummaryRef: &summary.Ref,
			Reason: suggestion.Reason, Target: &analysis.RelationRef{Schema: old.Database, Relation: old.Table},
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func reportSuggestionPhysicalKey(s *Suggestion) string {
	if s == nil {
		return ""
	}
	type hintKey struct {
		HintID     string   `json:"hint_id,omitempty"`
		Operation  string   `json:"operation,omitempty"`
		Table      string   `json:"table,omitempty"`
		HintType   string   `json:"hint_type,omitempty"`
		HintScope  string   `json:"hint_scope,omitempty"`
		IndexNames []string `json:"index_names,omitempty"`
	}
	var hints []hintKey
	if len(s.HintChanges) > 0 {
		hints = make([]hintKey, len(s.HintChanges))
		for i, h := range s.HintChanges {
			names := append([]string(nil), h.IndexNames...)
			sort.Strings(names)
			hints[i] = hintKey{
				HintID:     h.HintID,
				Operation:  string(h.Operation),
				Table:      h.Table,
				HintType:   h.HintType,
				HintScope:  h.HintScope,
				IndexNames: names,
			}
		}
		sort.Slice(hints, func(i, j int) bool {
			a, b := hints[i], hints[j]
			if a.HintID != b.HintID {
				return a.HintID < b.HintID
			}
			if a.Operation != b.Operation {
				return a.Operation < b.Operation
			}
			if a.Table != b.Table {
				return a.Table < b.Table
			}
			if a.HintType != b.HintType {
				return a.HintType < b.HintType
			}
			if a.HintScope != b.HintScope {
				return a.HintScope < b.HintScope
			}
			return strings.Join(a.IndexNames, ",") < strings.Join(b.IndexNames, ",")
		})
	}
	payload := struct {
		Database string     `json:"database,omitempty"`
		Table    string     `json:"table,omitempty"`
		Index    *IndexSpec `json:"index,omitempty"`
		Columns  []string   `json:"columns,omitempty"`
		Actions  string     `json:"actions,omitempty"`
		Hints    []hintKey  `json:"hints,omitempty"`
	}{
		Database: s.Database,
		Table:    s.Table,
		Index:    s.Index,
		Columns:  s.IndexColumns,
		Actions:  s.ActionTypesKey(),
		Hints:    hints,
	}
	b, _ := json.Marshal(payload)
	return string(b)
}

func reportCandidateID(originID string, s *Suggestion) string {
	return analysis.SemanticID("candidate", originID, "INDEX", reportSuggestionPhysicalKey(s))
}

func reportIssueSuggestionID(issueID string, s *Suggestion) string {
	if s == nil {
		return analysis.SemanticID("suggestion", issueID)
	}
	suggestionType := string(analysis.SuggestionRewrite)
	if s.Index != nil || s.HasIndexAction() {
		suggestionType = string(analysis.SuggestionIndex)
	}
	type actionKey struct {
		Type SuggestionType `json:"type"`
		SQL  string         `json:"sql,omitempty"`
	}
	var actions []actionKey
	for _, a := range s.Actions {
		if a == nil {
			continue
		}
		actions = append(actions, actionKey{
			Type: a.Type,
			SQL:  strings.TrimSpace(a.SQL),
		})
	}
	actionsJSON := ""
	if len(actions) > 0 {
		b, _ := json.Marshal(actions)
		actionsJSON = string(b)
	}
	msgRefID := ""
	msgRefArgsJSON := ""
	if s.MessageRef != nil {
		msgRefID = s.MessageRef.ID
		if len(s.MessageRef.Args) > 0 {
			b, _ := json.Marshal(s.MessageRef.Args)
			msgRefArgsJSON = string(b)
		}
	}
	reason := strings.TrimSpace(s.Reason)
	fallbackMsg := ""
	if s.Index == nil && len(actions) == 0 && msgRefID == "" && reason == "" {
		fallbackMsg = strings.TrimSpace(s.Message)
	}
	return analysis.SemanticID("suggestion", issueID, suggestionType, reportSuggestionPhysicalKey(s), actionsJSON, reason, msgRefID, msgRefArgsJSON, fallbackMsg)
}

// reportIssueID creates an opaque report-local reference.
// IDs are not a cross-mode or cross-task correlation contract.
func reportIssueID(issue *Issue) string {
	columns := append([]string(nil), issue.Columns...)
	sort.Strings(columns)
	start, end := "", ""
	if issue.StartOffset != 0 || issue.EndOffset != 0 || issue.StartLine != 0 || issue.StartColumn != 0 {
		start, end = strconv.Itoa(issue.StartOffset), strconv.Itoa(issue.EndOffset)
	}
	// Rule, table, and columns do not identify an occurrence. The same finding
	// can be raised in different query blocks or EXPLAIN rows, and the public
	// contract rejects duplicate issue identities.
	database, table := issue.Database, issue.Table
	if !issue.relationKey.Empty() {
		database, table = issue.relationKey.Database, issue.relationKey.Table
	}
	parts := []string{issue.Rule, string(issue.Type), database,
		table, strings.ToLower(strings.TrimSpace(issue.TableAlias)),
		strconv.Itoa(issue.QueryBlockID), strconv.Itoa(issue.ExplainLine), strings.TrimSpace(issue.PlanPath),
		strings.Join(columns, ","), issue.Clause, start, end}
	if start == "" && end == "" {
		if expr := normalizeIssueExpr(issue.ExprSQL); expr != "" {
			parts = append(parts, expr)
		}
	}

	return analysis.SemanticID("issue", parts...)
}

func publicMessageRef(ref *MessageRef, fallback string) *analysis.MessageRef {
	if ref == nil {
		return nil
	}
	out := &analysis.MessageRef{ID: ref.ID, Default: ref.Default, Args: map[string]any{}}
	if ref.Default == "" {
		out.Default = fallback
	}
	for key, value := range ref.Args {
		out.Args[key] = value
	}
	return out
}

func (p *publicReportProjector) projectNativePlan() {
	native := publicNativePlan(p.catalog, p.report.Context.Language, p.facts.NativeExplain)
	if native == nil {
		return
	}
	p.report.Assessment.NativePlan = native
}

func publicNativePlan(catalog *sqli18n.Catalog, lang string, native *NativeExplainBaseline) *analysis.NativePlanReport {
	if native == nil {
		return nil
	}
	summary := analysis.NativeExplainSummary{
		Engine: analysis.EngineMySQL, EngineVersion: native.EngineVersion,
		TotalCost: native.QueryCost, Relations: []analysis.NativeRelationAccess{},
		Limitations: []analysis.Diagnostic{},
	}
	for _, access := range native.Accesses {
		if access.PhysicalTable == "" || access.BindingStatus != "MAPPED" {
			summary.Limitations = append(summary.Limitations, analysis.Diagnostic{
				Code: analysis.DiagnosticNotEvaluablePlan, Stage: analysis.StageExplain,
				Feature: access.Table,
				Message: analysisreport.Render(catalog, lang, analysis.MessageRef{
					ID:      "report.explain.native_access_unbound",
					Default: "native access has no unique physical relation binding",
				}),
			})
			continue
		}
		rows := access.OutputRows
		if rows <= 0 {
			rows = access.RowsExamined
		}
		summary.Relations = append(summary.Relations, analysis.NativeRelationAccess{
			Schema: access.Database, Relation: access.PhysicalTable, Alias: access.Alias,
			NativeMethod: access.AccessMethod, IndexUsed: access.IndexUsed, EstimatedRows: rows,
		})
		if rows > summary.EstimatedRows {
			summary.EstimatedRows = rows
		}
	}
	return &analysis.NativePlanReport{
		Source: "EXPLAIN", Engine: analysis.EngineMySQL, EngineVersion: native.EngineVersion,
		Provider: "MYSQL_NATIVE", Unit: "NATIVE_PLANNER_COST", Summary: summary,
		StructureStatus: "SUMMARY_ONLY", Limitations: []analysis.Notice{},
	}
}

func (p *publicReportProjector) change(kind string, identity string, text string) analysis.Message {
	return analysisreport.Message(p.catalog, p.report.Context.Language, "report.mysql."+kind, text, map[string]any{"Identity": identity})
}

func (p *publicReportProjector) projectEvaluation() {
	w := p.facts.WhatIf
	if w == nil {
		return
	}
	p.report.Assessment.Evaluations = append(p.report.Assessment.Evaluations, p.publicEvaluation(w))
}

// ToPublicEvaluation projects one MySQL whole-query evaluation without
// claiming a native planner cost or a runtime prediction.
func ToPublicEvaluation(w *WhatIfEvaluation, context analysis.AnalysisContext) analysis.EvaluationReport {
	if w == nil {
		return analysis.EvaluationReport{}
	}
	id := analysis.SemanticID("evaluation", context.Identity, "mysql-what-if")
	title := analysis.Message{Text: "Whole-query internal model comparison", Ref: analysis.MessageRef{ID: "report.mysql.evaluation_title", Default: "Whole-query internal model comparison"}}
	limitations := []analysis.Notice{}
	status := "NOT_EVALUABLE"
	evaluated := false
	switch w.Status {
	case StatusEvaluatedImproved, StatusEvaluatedNoChange, StatusEvaluatedLowImprovement, StatusEvaluatedBaselineBest:
		status, evaluated = "PARTIAL", true
	}
	decision := analysisreport.Decision(id, "EVALUATION", "COST", status, strings.TrimSpace(string(w.Status)), title)
	evaluation := analysis.EvaluationReport{
		ID: id, Kind: "PHYSICAL_DESIGN", Status: status, Title: title,
		Scenario: analysis.EvaluationScenario{
			Scope: analysis.CostScopeWholeQuery, CandidateIDs: []string{}, ActionIDs: []string{},
			Changes: []analysis.ScenarioChange{}, SearchMode: "ENGINE_RECORDED",
		},
		Decision: decision, Limitations: limitations,
	}
	model := publicModelIdentity(w.Model, context)
	evaluationContext := analysis.EvaluationContext{
		Provider: analysis.CostProviderMySQLInternal, ModelIdentity: model,
		Scope:                   analysis.CostScopeWholeQuery,
		AnalysisIdentity:        w.Model.Name,
		LogicalQueryFingerprint: context.Identity,
		CatalogIdentity:         "mysql-catalog", StatisticsIdentity: "mysql-statistics",
		ConstraintIdentity: fmt.Sprintf("%d", len(w.CandidateIndexes)),
	}
	if evaluated && !validModelComparison(w) {
		evaluation.Status = "NOT_EVALUABLE"
		evaluation.Decision.Outcome = "NOT_EVALUABLE"
		evaluation.Decision.ReasonCode = "INVALID_MODEL_COMPARISON"
		evaluated = false
	}
	if evaluated {
		evaluation.Baseline = publicPlanAlternative(&w.Baseline, evaluationContext, "baseline")
		evaluation.Candidate = publicPlanAlternative(&w.Candidate, evaluationContext, "candidate")
		evaluation.Baseline.Context.ConstraintIdentity = w.BaselineConstraints
		evaluation.Candidate.Context.ConstraintIdentity = w.CandidateConstraints
		if w.CandidateOutcome != nil && w.CandidateOutcome.SelectedDesign != nil {
			scenario := w.CandidateOutcome.SelectedDesign
			for _, a := range []*analysis.EvaluationAlternative{evaluation.Baseline, evaluation.Candidate} {
				a.Context.StatisticsIdentity = scenario.StatisticsIdentity
				a.Context.CatalogIdentity = scenario.BaselineDesignFingerprint
			}
		}

		comparison := &analysis.EvaluationComparison{
			Status: "COMPARABLE", PlanChanged: nil, NodeMatches: []analysis.NodeMatch{},
			StructureStatus: "SUMMARY_ONLY", Summary: analysis.Message{Text: "Comparison within one declared internal model; not a runtime prediction."},
		}
		ratio, reduction := 1.0, 0.0
		if w.Baseline.TotalCost > 0 {
			ratio = w.Candidate.TotalCost / w.Baseline.TotalCost
			reduction = (1 - ratio) * 100
		}
		if w.Baseline.TotalCost > 0 {
			comparison.Cost = &analysis.RelativeModelCost{
				ModelCostRatio: &ratio, ModelCostReductionPercent: &reduction,
				Interpretation: analysis.CostInterpretationRelativeInternalModelOnly,
			}
		}
		evaluation.Comparison = comparison
	}
	return evaluation
}

func (p *publicReportProjector) publicEvaluation(w *WhatIfEvaluation) analysis.EvaluationReport {
	evaluation := ToPublicEvaluation(w, p.report.Context)
	for _, code := range w.benefitPublicationNoticeCodes() {
		evaluation.Limitations = append(evaluation.Limitations, p.lookupPublicationNotice(code))
	}
	if w.CandidateOutcome != nil && w.CandidateOutcome.Search.Truncated {
		message := analysisreport.FromRef(p.catalog, p.report.Context.Language, publicMessageRef(NewMessageRef(OptCandidateSearchIncomplete, nil), ""), "OptCandidateSearchIncomplete", OptCandidateSearchIncomplete.Other)
		evaluation.Limitations = append(evaluation.Limitations, analysis.Notice{ID: analysis.SemanticID("notice", evaluation.ID, "SEARCH_INCOMPLETE"), Code: "SEARCH_INCOMPLETE", Message: message, Targets: []analysis.SQLTarget{}})
	}
	evaluation.Title = p.change("evaluation_title", p.report.Context.Identity, evaluation.Title.Text)
	evaluation.Decision.Message = evaluation.Title
	if evaluation.Decision.ReasonCode == "INVALID_MODEL_COMPARISON" {
		evaluation.Limitations = append(evaluation.Limitations, analysisreport.Notice(p.catalog, p.report.Context.Language, "INVALID_MODEL_COMPARISON", "The model estimates are invalid or disagree on logical output rows; no quantitative comparison is published."))
	}
	if w.Alignment.Attempted && !w.Alignment.Matched {
		evaluation.Limitations = append(evaluation.Limitations, analysisreport.Notice(p.catalog, p.report.Context.Language, "NATIVE_BASELINE_DIVERGENCE", "The internal baseline differs from the native plan. The comparison is between internal model plans, not an improvement measured against the native plan."))
	}
	unresolvedAccess := false
	for _, alternative := range []*analysis.EvaluationAlternative{evaluation.Baseline, evaluation.Candidate} {
		if alternative == nil || alternative.Plan == nil {
			continue
		}
		for _, access := range alternative.Plan.Accesses {
			unresolvedAccess = unresolvedAccess || access.Target.BindingStatus != "BOUND"
		}
	}
	if unresolvedAccess {
		evaluation.Limitations = append(evaluation.Limitations, analysisreport.Notice(p.catalog, p.report.Context.Language, "ACCESS_OCCURRENCE_UNRESOLVED", "Some model accesses lack a unique recorded relation occurrence; their targets have not been guessed."))
	}
	if evaluation.Baseline != nil {
		evaluation.Limitations = append(evaluation.Limitations, analysisreport.Notice(p.catalog, p.report.Context.Language, "MODEL_ROWS_SCOPE", "Access rows describe one scan; whole-query rows include repeated scans under joins. A lower model cost does not necessarily mean fewer scanned rows or faster execution."))
	}
	if evaluation.Status == "PARTIAL" {
		evaluation.Limitations = append(evaluation.Limitations, analysisreport.Notice(p.catalog, p.report.Context.Language, "SCENARIO_ACTIONS_NOT_RECORDED", "The legacy report does not record the exact evaluated action set; whole-query benefit cannot be attributed to individual proposals."))
	}
	for group, messages := range [][]string{w.Warnings, w.Unsupported} {
		refs := w.WarningRefs
		code := "MODEL_WARNING"
		if group == 1 {
			refs, code = w.UnsupportedRefs, "MODEL_UNSUPPORTED"
		}
		for i, text := range messages {
			ref := whatIfDiagnosticRef(text)
			if i < len(refs) && refs[i] != nil {
				ref = refs[i]
			}
			message := analysisreport.FromRef(p.catalog, p.report.Context.Language, publicMessageRef(ref, text), "OptWhatIfDiagnosticLiteral", text)
			evaluation.Limitations = append(evaluation.Limitations, analysis.Notice{ID: analysis.SemanticID("notice", evaluation.ID, code, strconv.Itoa(i)), Code: code, Message: message, Targets: []analysis.SQLTarget{}})
		}
	}
	if evaluation.Comparison != nil {
		evaluation.Comparison.Summary = p.change("model_comparison", evaluation.ID, evaluation.Comparison.Summary.Text)
	}
	return evaluation
}

func publicModelIdentity(model CostModelIdentity, context analysis.AnalysisContext) analysis.CostModelIdentity {
	revision := model.Version
	if revision == "" {
		revision = "mysql-internal-v1"
	}
	return analysis.CostModelIdentity{
		Engine: analysis.EngineMySQL, Provider: analysis.CostProviderMySQLInternal,
		Profile: model.Profile, Revision: revision, Unit: model.Unit,
		ServerVersion: context.EngineVersion,
	}
}

func publicPlanAlternative(plan *ModelPlanEstimate, context analysis.EvaluationContext, side string) *analysis.EvaluationAlternative {
	if plan == nil {
		return nil
	}
	accesses := []analysis.EstimatedAccess{}
	used := []string{}
	occurrences := map[string]int{}
	for _, access := range plan.Accesses {
		occurrences[referenceID(access.Database, access.PhysicalTable, access.Alias, strconv.Itoa(access.QueryBlockID), access.PlanPath)]++
	}
	for index, access := range plan.Accesses {
		target := analysis.SQLTarget{
			BindingStatus: "UNRESOLVED", QueryBlockID: strconv.Itoa(access.QueryBlockID),
		}
		if access.Database != "" && access.PhysicalTable != "" {
			target.BindingStatus = "BOUND"
			target.TableID = tableID(access.Database, access.PhysicalTable)
			ref := referenceID(access.Database, access.PhysicalTable, access.Alias, strconv.Itoa(access.QueryBlockID), access.PlanPath)
			if occurrences[ref] == 1 {
				target.ReferenceID = ref
			} else {
				target.BindingStatus = "UNRESOLVED"
			}
		}
		indexes := []string{}
		if access.IndexUsed != "" {
			indexes = append(indexes, access.IndexUsed)
			used = append(used, access.IndexUsed)
		}
		rows := float64(access.RowsExamined)
		accesses = append(accesses, analysis.EstimatedAccess{
			ID:     analysis.SemanticID("access", side, plan.PlanDigest, access.Database, access.PhysicalTable, strconv.Itoa(index)),
			Target: target, Method: access.AccessMethod, UsedIndexes: indexes,
			RowsExamined: &rows, RowScope: "PER_INVOCATION",
		})
	}
	startup := plan.StartupCost
	outputRows := float64(plan.OutputRows)
	rowsExamined := float64(plan.RowsExamined)
	summary := analysis.PlanSummary{
		TotalCost: plan.TotalCost, StartupCost: &startup, OutputRows: &outputRows,
		RowsExamined: &rowsExamined, RootOperator: plan.RootOperator,
	}
	estimated := &analysis.EstimatedPlan{
		ID:          analysis.SemanticID("plan", side, plan.PlanDigest, fmt.Sprintf("%f", plan.TotalCost)),
		Fingerprint: plan.PlanDigest, Origin: "INTERNAL_MODEL", Summary: summary,
		Accesses: accesses, StructureStatus: "SUMMARY_ONLY", Limitations: []analysis.Notice{},
	}
	return &analysis.EvaluationAlternative{
		Status: "AVAILABLE", Context: context, Plan: estimated, UsedIndexes: used,
		Limitations: []analysis.Notice{},
	}
}

func (p *publicReportProjector) projectCandidates() {
	aliases := map[string]string{}
	merged := map[string][]CandidateSource{}
	if w := p.facts.WhatIf; w != nil && w.CandidateOutcome != nil {
		for _, record := range w.CandidateOutcome.Candidates {
			merged[record.SuggestionID] = record.Sources
			for _, source := range record.Sources {
				if source.SuggestionID != record.SuggestionID {
					aliases[source.SuggestionID] = record.SuggestionID
				}
			}
		}
	}
	inputs := collectEvaluationInputs(p.facts.Issues, p.facts.opportunities)
	origins := map[string]*evaluationOrigin{}
	for i := range inputs {
		origin := &inputs[i].Origin
		origins[string(origin.Kind)+":"+origin.ID] = origin
	}
	for _, input := range inputs {
		origin, suggestion := &input.Origin, input.Suggestion
		issueID := origin.reportID()
		{
			if suggestion == nil || suggestion.Index == nil {
				continue
			}
			if aliases[suggestion.ID] != "" {
				continue
			}
			if !suggestion.HasIndexAction() {
				continue
			}
			target := p.originTarget(origin)
			if target.TableID == "" {
				continue
			}
			candidateID := reportCandidateID(issueID, suggestion)
			actionID := analysis.SemanticID("action", candidateID, "INDEX")
			index := publicIndexDefinition(suggestion.Index, target)
			if p.recordedIndex(suggestion) && target.TableID == tableID(suggestion.Index.Schema, suggestion.Index.Table) {
				index.Primary = publicBool(false)
			}
			action := analysis.ActionDefinition{ID: actionID, Kind: "INDEX", Target: target, Index: index}
			disposition := "ADVISORY_ONLY"
			if p.isSelected(suggestion.ID) {
				disposition = "RECOMMENDED"
			}
			message := analysisreport.FromRef(p.catalog, p.report.Context.Language, publicMessageRef(suggestion.MessageRef, suggestion.Message), "report.mysql.candidate", "Index candidate")
			// Decision derives its own ID from the subject. The subject must be this candidate.
			decision := analysisreport.Decision(candidateID, "CANDIDATE", "RULE", disposition, disposition, message)
			candidate := analysis.CandidateReport{
				ID: candidateID, Kind: "INDEX", IssueIDs: []string{issueID}, FindingIDs: []string{},
				Rule: origin.Rule, Targets: []analysis.SQLTarget{target}, Actions: []analysis.ActionDefinition{action},
				Evidence: []analysis.EvidenceRef{}, Disposition: disposition, FinalDecision: decision,
				EvaluationIDs: []string{}, GenerationReasons: []analysis.RationaleClaim{},
			}
			if len(suggestion.HintChanges) > 0 && p.recordedIndex(suggestion) {
				candidate.Kind = "COMPOSITE"
				for _, hint := range suggestion.HintChanges {
					message := analysisreport.Message(p.catalog, p.report.Context.Language, "report.mysql.remove_index_hint", "Remove the recorded {{.HintType}} index hint on {{.Table}} ({{.Indexes}}) as part of the complete evaluated design.", map[string]any{"HintType": hint.HintType, "Table": hint.Table, "Indexes": strings.Join(hint.IndexNames, ", ")})
					candidate.Actions = append(candidate.Actions, analysis.ActionDefinition{ID: analysis.SemanticID("action", candidateID, "REMOVE_INDEX_HINT", hint.HintID), Kind: "OPERATIONAL", Target: target, Operational: &message})
				}
			}
			candidate.IssueIDs = []string{}
			hasOpportunity := origin.Kind == evaluationOriginOpportunity
			if origin.Kind == evaluationOriginIssue {
				candidate.IssueIDs = append(candidate.IssueIDs, issueID)
			}
			for _, source := range merged[suggestion.ID] {
				key := string(evaluationOriginIssue) + ":" + source.IssueID
				if source.OpportunityID != "" {
					key = string(evaluationOriginOpportunity) + ":" + source.OpportunityID
				}
				if other := origins[key]; other != nil {
					if other.ID != origin.ID || other.Kind != origin.Kind {
						candidate.Targets = append(candidate.Targets, p.originTarget(other))
					}
					if other.Kind == evaluationOriginIssue {
						candidate.IssueIDs = append(candidate.IssueIDs, other.reportID())
					} else {
						hasOpportunity = true
					}
				}
			}
			if hasOpportunity {
				message := analysisreport.Message(p.catalog, p.report.Context.Language, "report.mysql.index_design_exploration",
					"An alternative index design was explored. Candidate generation alone does not establish a missing-index problem; review the evaluation and final decision.", nil)
				evidenceID := analysis.SemanticID("evidence", candidate.ID, "index-exploration")
				ref := analysis.EvidenceRef{Kind: "NOTICE", ObjectID: evidenceID}
				p.report.Assessment.Evidence = append(p.report.Assessment.Evidence, analysis.EvidenceRecord{
					ID: evidenceID, Kind: "NOTICE", Source: "RULE", Quality: "RULE_REPORTED", ClaimStrength: "FACT", Dependencies: []analysis.EvidenceRef{},
					Notice: &analysis.Notice{ID: analysis.SemanticID("notice", evidenceID), Code: "INDEX_DESIGN_EXPLORATION", Message: message, Targets: candidate.Targets},
				})
				candidate.Evidence = append(candidate.Evidence, ref)
				candidate.GenerationReasons = append(candidate.GenerationReasons, analysis.RationaleClaim{Code: "INDEX_DESIGN_EXPLORATION", Basis: "RULE_EVIDENCE", ClaimStrength: "OBSERVED_FACT", Message: message, EvidenceRefs: []analysis.EvidenceRef{ref}})
			}
			p.publishIndexCandidate(candidate, suggestion)
		}
	}
}

func (p *publicReportProjector) isSelected(suggestionID string) bool {
	if p.facts.WhatIf == nil {
		return false
	}
	for _, selected := range p.facts.WhatIf.SelectedSuggestions {
		if selected == suggestionID {
			return true
		}
	}
	return false
}

func publicIndexDefinition(spec *IndexSpec, target analysis.SQLTarget) *analysis.IndexDefinition {
	keys := []analysis.IndexKeyPart{}
	for _, key := range spec.KeyParts {
		part := analysis.IndexKeyPart{Column: key.Column, Direction: "ASC"}
		if key.Descending {
			part.Direction = "DESC"
		}
		if key.PrefixLength > 0 {
			length := int64(key.PrefixLength)
			part.PrefixLength = &length
			part.PrefixUnit = "UNKNOWN"
		}
		if key.Expression != "" {
			part.ExpressionStatus = "NOT_RECORDED"
		}
		keys = append(keys, part)
	}
	return &analysis.IndexDefinition{
		ID:   analysis.SemanticID("index", target.TableID, spec.Table, spec.Name, strings.Join(spec.CoveringColumns, ",")),
		Name: spec.Name, Method: spec.Method, Unique: publicBool(spec.Unique),
		// CoveringColumns annotates keys already present in this MySQL index.
		Keys: keys, Include: []string{},
		PredicateStatus: "NOT_APPLICABLE",
	}
}

func publicBool(value bool) *bool {
	return &value
}

func (p *publicReportProjector) projectCoverage() {
	coverage := &p.report.Assessment.Coverage
	coverage.Status = analysis.AnalysisStatusPartial
	if p.report.Summary.Status == analysis.AnalysisStatusComplete {
		p.report.Summary.Status = analysis.AnalysisStatusPartial
	}
	coverage.Scope = []string{"REGISTERED_RULE_ENTRYPOINTS"}
	if p.facts.WhatIf != nil {
		coverage.Scope = append(coverage.Scope, "WHOLE_QUERY_PHYSICAL_DESIGN")
	}
	for _, rule := range p.facts.RulesUsed {
		coverage.Checks = append(coverage.Checks, analysis.CheckRecord{
			ID: analysis.SemanticID("check", "RULE", rule), Stage: "RULE", Status: "COMPLETED",
		})
	}
	coverage.Stages = []analysis.CheckRecord{
		{ID: analysis.SemanticID("check", "PARSE"), Stage: "PARSE", Status: "COMPLETED"},
		{ID: analysis.SemanticID("check", "RULE"), Stage: "RULE", Status: "COMPLETED"},
	}
	if p.report.Context.Mode == "CONNECTED" {
		coverage.Stages = append(coverage.Stages,
			analysis.CheckRecord{ID: analysis.SemanticID("check", "METADATA"), Stage: "METADATA", Status: publicStageStatus(len(p.facts.TableStructures) > 0)},
			analysis.CheckRecord{ID: analysis.SemanticID("check", "EXPLAIN"), Stage: "EXPLAIN", Status: publicStageStatus(p.facts.NativeExplain != nil)},
			analysis.CheckRecord{ID: analysis.SemanticID("check", "COST"), Stage: "COST", Status: publicStageStatus(p.facts.WhatIf != nil)},
		)
	} else {
		coverage.Stages = append(coverage.Stages,
			analysis.CheckRecord{ID: analysis.SemanticID("check", "METADATA"), Stage: "METADATA", Status: "NOT_APPLICABLE"},
			analysis.CheckRecord{ID: analysis.SemanticID("check", "COST"), Stage: "COST", Status: "NOT_APPLICABLE"},
		)
	}
	p.report.Context.Recording.Status = analysis.AnalysisStatusComplete
	p.report.Context.Recording.Collections = []analysis.CollectionCount{{
		Scope: "candidates", Observed: len(p.report.Assessment.Candidates), Returned: len(p.report.Assessment.Candidates),
	}}
	if p.report.Context.Recording.EffectiveLevel == "DETAILS" {
		coverage.Status = analysis.AnalysisStatusPartial
		p.report.Context.Recording.Status = analysis.AnalysisStatusPartial
	}
}

func (p *publicReportProjector) projectDiagnostics() {
	if p.facts == nil {
		return
	}
	for _, diagnostic := range p.facts.Warnings {
		p.report.Assessment.Limitations = append(p.report.Assessment.Limitations, analysisreport.Notice(p.catalog, p.report.Context.Language, diagnostic.Code, massageDiagnostic(diagnostic)))
	}
	for _, diagnostic := range p.facts.Unsupported {
		p.report.Assessment.Limitations = append(p.report.Assessment.Limitations, analysisreport.Notice(p.catalog, p.report.Context.Language, diagnostic.Code, massageDiagnostic(diagnostic)))
	}
}

func massageDiagnostic(d Diagnostic) string {
	if strings.TrimSpace(d.Message) != "" {
		return d.Message
	}
	if d.Code != "" {
		return d.Code
	}
	return "The analysis has a declared limitation."
}

func dispositionCounts(facts *OptimizeResult) map[string]int {
	counts := map[string]int{}
	if facts == nil || facts.WhatIf == nil {
		return counts
	}
	for _, suggestion := range facts.WhatIf.SelectedSuggestions {
		if suggestion != "" {
			counts["RECOMMENDED"]++
		}
	}
	for _, rejected := range facts.WhatIf.RejectedSuggestions {
		if rejected.SuggestionID != "" {
			counts["REJECTED"]++
		}
	}
	return counts
}

func publicStageStatus(observed bool) string {
	if observed {
		return "PARTIAL"
	}
	return "NOT_RECORDED"
}
