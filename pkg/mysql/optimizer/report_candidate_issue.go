package optimizer

import (
	"sort"
	"strconv"

	"git.imgo.tv/ft/sql-gunyu/internal/analysisreport"
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
)

// projectCandidateIssueDetails joins candidate-only notices to the engine's
// canonical candidates. Diagnostic findings from other rules stay separate.
func (p *publicReportProjector) projectCandidateIssueDetails() {
	byIssue := map[string][]*analysis.CandidateReport{}
	for i := range p.report.Assessment.Candidates {
		c := &p.report.Assessment.Candidates[i]
		for _, id := range c.IssueIDs {
			byIssue[id] = append(byIssue[id], c)
		}
	}
	issues := append([]*analysis.Issue(nil), p.report.Issues...)
	sort.SliceStable(issues, func(i, j int) bool { return issues[i].ID < issues[j].ID })
	canonical := map[string]*analysis.Issue{}
	aliases := map[string]string{}
	for _, issue := range issues {
		old := p.issues[issue.ID]
		candidates := byIssue[issue.ID]
		if old == nil || old.MessageRef == nil || old.MessageRef.ID != OptBetterIndexFoundMessage.ID || len(candidates) != 1 {
			continue
		}
		c := candidates[0]
		if len(c.Actions) != 1 || c.Actions[0].Index == nil {
			continue
		}
		if kept := canonical[c.ID]; kept != nil {
			aliases[issue.ID] = kept.ID
			kept.Targets = append(kept.Targets, issue.Targets...)
			kept.Evidence = append(kept.Evidence, issue.Evidence...)
			continue
		}
		canonical[c.ID] = issue
		index := c.Actions[0].Index
		keys := make([]string, 0, len(index.Keys))
		for _, k := range index.Keys {
			key := k.Column
			if k.PrefixLength != nil {
				key += "(" + strconv.FormatInt(*k.PrefixLength, 10) + ")"
			}
			if k.Direction == "DESC" {
				key += " DESC"
			}
			keys = append(keys, key)
		}
		table := old.Table
		if old.Database != "" {
			table = old.Database + "." + table
		}
		args := map[string]any{
			"Table": table, "Name": index.Name, "Columns": append([]string(nil), keys...),
			"Recommended": c.Disposition == "RECOMMENDED", "Rejected": c.Disposition == "REJECTED",
			"Superseded": c.Disposition == "SUPERSEDED", "Unavailable": c.Disposition == "NOT_EVALUABLE",
		}
		// The problem is the missing column coverage. Query-block and plan-position
		// jargon stays on structured targets; it is not useful in the sentence.
		issue.Title = analysisreport.Message(p.catalog, p.report.Context.Language, "report.mysql.column_index_gap_title",
			"Columns {{range $i, $c := .Columns}}{{if $i}}, {{end}}{{$c}}{{end}} on table {{.Table}} lack a suitable index", args)
		issue.Message = issue.Title.Text
		issue.Description = analysisreport.Message(p.catalog, p.report.Context.Language, "report.mysql.column_index_gap_detail",
			"{{if .Recommended}}Index {{.Name}} ({{range $i, $c := .Columns}}{{if $i}}, {{end}}{{$c}}{{end}}) is included in the selected proposal. Review its combined benefit.{{else if .Rejected}}Not recommended in this analysis: index {{.Name}} ({{range $i, $c := .Columns}}{{if $i}}, {{end}}{{$c}}{{end}}). See the assessment reason.{{else if .Superseded}}Index {{.Name}} ({{range $i, $c := .Columns}}{{if $i}}, {{end}}{{$c}}{{end}}) was replaced by another evaluated design and is not recommended on its own.{{else if .Unavailable}}Index {{.Name}} ({{range $i, $c := .Columns}}{{if $i}}, {{end}}{{$c}}{{end}}) could not be reliably evaluated, so it is not recommended.{{else}}Evaluation of index {{.Name}} ({{range $i, $c := .Columns}}{{if $i}}, {{end}}{{$c}}{{end}}) is incomplete, so no recommendation is confirmed.{{end}}", args)
		message := c.FinalDecision.Message
		issue.Advice.Message = &message
		if c.Disposition != "RECOMMENDED" {
			issue.Advice.Status = "NO_RECOMMENDATION"
			if c.FinalDecision.ReasonCode != "" {
				issue.Advice.ReasonCode = c.FinalDecision.ReasonCode
			}
		}
	}
	if len(aliases) == 0 {
		return
	}
	kept := p.report.Issues[:0]
	for _, issue := range p.report.Issues {
		if aliases[issue.ID] == "" {
			kept = append(kept, issue)
		}
	}
	p.report.Issues = kept
	remap := func(ids []string) []string {
		out, seen := []string{}, map[string]bool{}
		for _, id := range ids {
			if replacement := aliases[id]; replacement != "" {
				id = replacement
			}
			if !seen[id] {
				out = append(out, id)
				seen[id] = true
			}
		}
		sort.Strings(out)
		return out
	}
	for i := range p.report.Assessment.Candidates {
		c := &p.report.Assessment.Candidates[i]
		c.IssueIDs = remap(c.IssueIDs)
	}
	for i := range p.report.Recommendations {
		r := &p.report.Recommendations[i]
		r.IssueIDs = remap(r.IssueIDs)
	}
}
