package optimizer

import (
	"math"
	"strconv"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/internal/analysisreport"
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
)

// recordedDesign is captured at search selection, not inferred from used indexes
// or recommendation policy. Hint mutations remain explicitly unprojectable.
type recordedDesign struct {
	SuggestionID, Database, Table, Name string
	Columns                             []string
	Unique, Primary, HasHints           bool
}

func recordEvaluatedDesign(design []*globalIndexCandidate) []recordedDesign {
	result := make([]recordedDesign, 0, len(design))
	for _, c := range design {
		if c == nil {
			continue
		}
		d := recordedDesign{SuggestionID: c.SuggestionID, Database: c.Database, Table: c.Table, HasHints: len(c.HintChanges) > 0}
		if c.Index != nil {
			d.Name = c.Index.Name
			d.Columns = append([]string(nil), c.Index.ColumnsO...)
			d.Unique = c.Index.IsUnique
			d.Primary = c.Index.IsPrimary
		}
		result = append(result, d)
	}
	return result
}

func (d recordedDesign) matches(s *Suggestion) bool {
	if s == nil || s.Index == nil || s.ID != d.SuggestionID || d.HasHints || d.Primary {
		return false
	}
	if len(s.Actions) != 1 || s.Actions[0] == nil || s.Actions[0].Type != SugCreateIndex || len(s.HintChanges) > 0 {
		return false
	}
	spec := s.Index
	// MySQL implements covering columns as ordinary physical key parts, not
	// INCLUDE columns. Qualify only annotations already represented by the keys.
	seenCovering := map[string]bool{}
	for _, column := range spec.CoveringColumns {
		matches := 0
		for _, key := range spec.KeyParts {
			if key.Column == column && column != "" {
				matches++
			}
		}
		if matches != 1 || seenCovering[column] {
			return false
		}
		seenCovering[column] = true
	}
	if spec.Schema != d.Database || spec.Table != d.Table || spec.Name != d.Name || spec.Unique != d.Unique || !strings.EqualFold(spec.Method, "BTREE") || len(spec.KeyParts) != len(d.Columns) {
		return false
	}
	for i, k := range spec.KeyParts {
		if k.Column != d.Columns[i] || k.Expression != "" || k.PrefixLength != 0 || k.Descending {
			return false
		}
	}
	return true
}

func (p *publicReportProjector) recordedIndex(s *Suggestion) bool {
	if p.facts.WhatIf == nil {
		return false
	}
	matches := 0
	for _, d := range appliedScenarioDesign(p.facts.WhatIf) {
		if d.matches(s) {
			matches++
		}
	}
	return matches == 1
}

// projectScenario publishes only a complete one-to-one mapping of actual overlay
// mutations. Partial mappings must never attribute a combined benefit to a subset.
func (p *publicReportProjector) projectScenario() {
	w := p.facts.WhatIf
	if w == nil || appliedScenarioDesign(w) == nil || len(p.report.Assessment.Evaluations) != 1 {
		return
	}
	e := &p.report.Assessment.Evaluations[0]
	p.projectScenarioInto(w, e)
}

func (p *publicReportProjector) projectScenarioInto(w *WhatIfEvaluation, e *analysis.EvaluationReport) {
	candidates, actions := []string{}, []string{}
	seen := map[string]bool{}
	byID := map[string]*analysis.CandidateReport{}
	for i := range p.report.Assessment.Candidates {
		c := &p.report.Assessment.Candidates[i]
		byID[c.ID] = c
	}
	type source struct {
		suggestion  *Suggestion
		candidateID string
	}
	sources := map[string][]source{}
	for _, issue := range p.facts.Issues {
		if issue == nil {
			continue
		}
		issueID := reportIssueID(issue)
		for _, suggestion := range issue.Suggestions {
			if suggestion != nil {
				sources[suggestion.ID] = append(sources[suggestion.ID], source{suggestion, analysis.SemanticID("candidate", issueID, "INDEX", suggestion.ID)})
			}
		}
	}
	for _, d := range appliedScenarioDesign(w) {
		var matched *analysis.CandidateReport
		for _, source := range sources[d.SuggestionID] {
			if !d.matches(source.suggestion) {
				continue
			}
			if c := byID[source.candidateID]; c != nil {
				if matched != nil {
					return
				}
				matched = c
			}
		}
		if matched == nil || len(matched.Actions) != 1 || matched.Actions[0].Target.TableID != tableID(d.Database, d.Table) || seen[matched.Actions[0].ID] {
			return
		}
		seen[matched.Actions[0].ID] = true
		candidates = append(candidates, matched.ID)
		actions = append(actions, matched.Actions[0].ID)
	}
	e.Scenario.CandidateIDs = candidates
	e.Scenario.ActionIDs = actions
	e.Scenario.IndependentEvaluation = len(actions) == 1
	for _, id := range actions {
		e.Scenario.Changes = append(e.Scenario.Changes, analysis.ScenarioChange{Kind: "ADD_HYPOTHETICAL_INDEX", ActionID: id})
	}
	if e.Comparison != nil && e.Comparison.Status == "COMPARABLE" {
		e.Status = "COMPLETE"
		e.Decision.Outcome = "COMPLETE"
	}
	kept := e.Limitations[:0]
	for _, notice := range e.Limitations {
		if notice.Code != "SCENARIO_ACTIONS_NOT_RECORDED" {
			kept = append(kept, notice)
		}
	}
	e.Limitations = kept
}

func validModelComparison(w *WhatIfEvaluation) bool {
	if w.Baseline.TotalCost > 0 {
		reduction := (1 - w.Candidate.TotalCost/w.Baseline.TotalCost) * 100
		if math.IsInf(reduction, 0) || math.IsNaN(reduction) {
			return false
		}
	}
	if w.Baseline.OutputRows != w.Candidate.OutputRows {
		return false
	}
	for _, plan := range []ModelPlanEstimate{w.Baseline, w.Candidate} {
		if math.IsNaN(plan.TotalCost) || math.IsInf(plan.TotalCost, 0) || plan.TotalCost < 0 || math.IsNaN(plan.StartupCost) || math.IsInf(plan.StartupCost, 0) || plan.StartupCost < 0 || plan.StartupCost > plan.TotalCost || plan.OutputRows < 0 || plan.RowsExamined < 0 {
			return false
		}
		for _, a := range plan.Accesses {
			if a.RowsExamined < 0 {
				return false
			}
		}
	}
	return true
}

func (p *publicReportProjector) projectEvidenceLimitations() {
	for i := range p.report.Tables {
		t := &p.report.Tables[i]
		if t.Structure.Status == "PARTIAL" {
			t.Structure.Limitations = append(t.Structure.Limitations, analysisreport.Notice(p.catalog, p.report.Context.Language, "INDEX_PROPERTIES_NOT_RECORDED", "Index method, direction, prefix and visibility details are not fully recorded; review the declared collection scope."))
		}
		if t.Statistics.Status == "PARTIAL" {
			t.Statistics.Limitations = append(t.Statistics.Limitations, analysisreport.Notice(p.catalog, p.report.Context.Language, "METADATA_NULLABILITY_NOT_RECORDED", "Some statistics cannot distinguish missing data from an actual zero, so they are shown as unknown rather than zero."))
		}
	}
}

// qualifiedIndexSQL renders a deliberately narrow, proven subset from structured
// definitions. It never promotes caller-supplied legacy SQL into an executable action.
func (p *publicReportProjector) qualifiedIndexSQL(c analysis.CandidateReport, s *Suggestion) string {
	if !p.recordedIndex(s) || s.Index.Unique || len(s.Index.KeyParts) == 0 || len(s.Index.KeyParts) > 16 || len(c.Actions) != 1 {
		return ""
	}
	for _, t := range p.report.Tables {
		if t.ID != c.Actions[0].Target.TableID || t.Identity.Schema != s.Index.Schema || t.Identity.Name != s.Index.Table || t.Structure.Properties == nil || !strings.EqualFold(t.Structure.Properties.StorageEngine, "InnoDB") {
			continue
		}
		indexesCollected := false
		for _, scope := range t.Structure.Scope {
			indexesCollected = indexesCollected || scope == "INDEX_KEYS"
		}
		if !indexesCollected || len(t.Structure.Indexes) >= 64 {
			return ""
		}
		for _, existing := range t.Structure.Indexes {
			if strings.EqualFold(existing.Name, s.Index.Name) {
				return ""
			}
			if len(existing.Keys) >= len(s.Index.KeyParts) {
				same := true
				for i, k := range s.Index.KeyParts {
					same = same && strings.EqualFold(existing.Keys[i].Column, k.Column)
				}
				if same {
					return ""
				}
			}
		}
		columns := make([]string, 0, len(s.Index.KeyParts))
		seen := map[string]bool{}
		for _, key := range s.Index.KeyParts {
			supported := false
			for _, col := range t.Structure.Columns {
				if col.Name != key.Column {
					continue
				}
				parts := strings.Fields(col.Type)
				if len(parts) == 0 {
					continue
				}
				typ := strings.ToLower(parts[0])
				if i := strings.IndexByte(typ, '('); i >= 0 {
					typ = typ[:i]
				}
				supported = btreeIndexColumnType(typ)
			}
			if !supported || seen[strings.ToLower(key.Column)] {
				return ""
			}
			seen[strings.ToLower(key.Column)] = true
			columns = append(columns, key.Column)
		}
		sql, err := renderCreateIndexSQL(relation.Identity{DisplayDatabase: t.Identity.Schema, DisplayTable: t.Identity.Name}, s.Index.Name, columns)
		if err == nil {
			return sql
		}
	}
	return ""
}

// Execution is enabled only for the complete qualified action set after benefit
// attribution has combined joint proposals. Never expose an executable subset.
func (p *publicReportProjector) projectQualifiedExecutions() {
	for i := range p.report.Recommendations {
		r := &p.report.Recommendations[i]
		if r.Decision.Outcome != "RECOMMEND" || r.Validation.SemanticSafety.Status != "PASSED" || len(r.Benefit.Assessments) != 1 {
			continue
		}
		assessment := r.Benefit.Assessments[0]
		if assessment.Attribution != "EXACT_ACTION_SET" || len(assessment.ActionIDs) != len(r.Actions) {
			continue
		}
		ids := map[string]bool{}
		for _, id := range assessment.ActionIDs {
			ids[id] = true
		}
		qualified := len(r.Actions) > 0
		for _, a := range r.Actions {
			qualified = qualified && ids[a.ID] && p.qualifiedSQL[a.ID] != ""
		}
		if !qualified {
			continue
		}
		for j := range r.Actions {
			r.Actions[j].Execution = analysis.ActionExecution{Availability: "AVAILABLE", SQL: p.qualifiedSQL[r.Actions[j].ID]}
		}
	}
	p.projectIndexStatements()
}

func btreeIndexColumnType(typ string) bool {
	switch typ {
	case "tinyint", "smallint", "mediumint", "int", "integer", "bigint", "decimal", "numeric", "float", "double", "date", "datetime", "timestamp", "time", "year", "char", "varchar", "binary", "varbinary", "enum", "set", "bit", "bool", "boolean":
		return true
	default:
		return false
	}
}

// projectIndexStatements keeps a reviewable CREATE INDEX on actions whose
// executable SQL is still closed. The statement is not an execution grant.
func (p *publicReportProjector) projectIndexStatements() {
	identities := map[string]analysis.RelationIdentity{}
	for _, table := range p.report.Tables {
		identities[table.ID] = table.Identity
	}
	for i := range p.report.Recommendations {
		rec := &p.report.Recommendations[i]
		for j := range rec.Actions {
			action := &rec.Actions[j]
			if action.Execution.SQL != "" || action.Kind != "INDEX" || action.Definition.Index == nil {
				continue
			}
			identity, ok := identities[action.Target.TableID]
			if !ok {
				continue
			}
			sql := advisoryCreateIndexSQL(identity.Schema, identity.Name, action.Definition.Index)
			if sql == "" {
				continue
			}
			columns := make([]string, 0, len(action.Definition.Index.Keys))
			for _, key := range action.Definition.Index.Keys {
				label := key.Column
				if key.PrefixLength != nil && *key.PrefixLength > 0 {
					label += "(" + strconv.FormatInt(*key.PrefixLength, 10) + ")"
				}
				if key.Direction == "DESC" {
					label += " DESC"
				}
				columns = append(columns, label)
			}
			tableName := identity.Name
			if identity.Schema != "" {
				tableName = identity.Schema + "." + identity.Name
			}
			message := analysisreport.Message(p.catalog, p.report.Context.Language, "report.proposal.index_statement",
				"Create index {{.Name}} on {{.Table}} ({{range $i, $c := .Columns}}{{if $i}}, {{end}}{{$c}}{{end}}):\n{{.SQL}}",
				map[string]any{"Name": action.Definition.Index.Name, "Table": tableName, "Columns": columns, "SQL": sql})
			action.Statement = &message
		}
	}
}

func advisoryCreateIndexSQL(schema, table string, index *analysis.IndexDefinition) string {
	if index == nil || index.Name == "" || schema == "" || table == "" || len(index.Keys) == 0 || index.Unique == nil || *index.Unique || index.Primary == nil || *index.Primary {
		return ""
	}
	quotedIndex, err := relation.QuoteIdentifier(index.Name)
	if err != nil {
		return ""
	}
	quotedTable, err := relation.QuoteQualified(schema, table)
	if err != nil {
		return ""
	}
	quotedColumns := make([]string, 0, len(index.Keys))
	for _, key := range index.Keys {
		if key.Column == "" || key.ExpressionStatus != "" {
			return ""
		}
		quotedColumn, err := relation.QuoteIdentifier(key.Column)
		if err != nil {
			return ""
		}
		if key.PrefixLength != nil {
			if *key.PrefixLength <= 0 {
				return ""
			}
			quotedColumn += "(" + strconv.FormatInt(*key.PrefixLength, 10) + ")"
		}
		if key.Direction == "DESC" {
			quotedColumn += " DESC"
		}
		quotedColumns = append(quotedColumns, quotedColumn)
	}
	return "CREATE INDEX " + quotedIndex + " ON " + quotedTable + " (" + strings.Join(quotedColumns, ", ") + ")"
}

// appliedScenarioDesign also supports persisted Phase 2 facts; legacy facts without
// an exact recorded action set remain deliberately unqualified.
func appliedScenarioDesign(w *WhatIfEvaluation) []recordedDesign {
	if w == nil {
		return nil
	}
	if w.appliedDesign != nil {
		return w.appliedDesign
	}
	if w.CandidateOutcome == nil {
		return nil
	}
	s := w.CandidateOutcome.SelectedDesign
	if s == nil || s.Status != "EVALUATED" || s.Plan == nil || s.DesignFingerprint == "" || s.Plan.TotalCost != w.Candidate.TotalCost || s.Plan.PlanDigest != w.Candidate.PlanDigest {
		return nil
	}
	return recordedScenarioDesign(s)
}

func recordedScenarioDesign(s *CandidateScenario) []recordedDesign {
	design := make([]recordedDesign, 0, len(s.Actions))
	for _, a := range s.Actions {
		d := recordedDesign{SuggestionID: a.CandidateID, Database: a.Database, Table: a.Table, HasHints: len(a.HintChanges) > 0}
		if a.Index != nil {
			d.Name = a.Index.Name
			d.Columns = append([]string(nil), a.Index.Columns...)
		}
		design = append(design, d)
	}
	return design
}
