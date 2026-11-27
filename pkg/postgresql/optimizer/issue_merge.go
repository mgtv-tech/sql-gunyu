package optimizer

import (
	"encoding/json"
	"sort"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisinput"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func copyDiagnosticIssue(source *analysis.Issue) *analysis.Issue {
	copied := *source
	copied.Targets = analysisinput.CopyIssueTargets(source.Targets)
	copied.Evidence = append([]analysis.EvidenceRef(nil), source.Evidence...)
	copied.Suggestions = make([]*analysis.Suggestion, 0, len(source.Suggestions))
	for _, suggestion := range source.Suggestions {
		if suggestion == nil {
			continue
		}
		s := *suggestion
		if s.Target != nil {
			target := *s.Target
			s.Target = &target
		}
		if s.Action != nil {
			action := *s.Action
			s.Action = &action
		}
		copied.Suggestions = append(copied.Suggestions, &s)
	}
	return &copied
}

// mergeDiagnosticIssue is used only after full semantic/occurrence identity
// matches. It retains evidence and independent advice, then resolves same-key
// advice payload collisions deterministically. Policy overrides run afterward.
func mergeDiagnosticIssue(left, right *analysis.Issue) *analysis.Issue {
	winner := left
	if preferableDiagnosticIssue(right, left) {
		winner = right
	}
	merged := copyDiagnosticIssue(winner)
	if left.Severity > merged.Severity {
		merged.Severity = left.Severity
	}
	if right.Severity > merged.Severity {
		merged.Severity = right.Severity
	}
	references := map[analysis.EvidenceRef]bool{}
	for _, issue := range []*analysis.Issue{left, right} {
		for _, ref := range issue.Evidence {
			references[ref] = true
		}
	}
	merged.Evidence = make([]analysis.EvidenceRef, 0, len(references))
	for ref := range references {
		merged.Evidence = append(merged.Evidence, ref)
	}
	sort.Slice(merged.Evidence, func(i, j int) bool {
		if merged.Evidence[i].Kind != merged.Evidence[j].Kind {
			return merged.Evidence[i].Kind < merged.Evidence[j].Kind
		}
		return merged.Evidence[i].ObjectID < merged.Evidence[j].ObjectID
	})
	advice := map[string]*analysis.Suggestion{}
	for _, issue := range []*analysis.Issue{left, right} {
		for _, suggestion := range issue.Suggestions {
			if suggestion == nil {
				continue
			}
			key := diagnosticSuggestionIdentity(suggestion)
			existing := advice[key]
			if existing == nil || suggestion.Priority > existing.Priority || (suggestion.Priority == existing.Priority && diagnosticPayload(suggestion) < diagnosticPayload(existing)) {
				copy := *suggestion
				advice[key] = &copy
			}
		}
	}
	keys := make([]string, 0, len(advice))
	for key := range advice {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	merged.Suggestions = make([]*analysis.Suggestion, 0, len(keys))
	for _, key := range keys {
		merged.Suggestions = append(merged.Suggestions, advice[key])
	}
	return merged
}

func preferableDiagnosticIssue(left, right *analysis.Issue) bool {
	executable := func(issue *analysis.Issue) bool {
		for _, s := range issue.Suggestions {
			if s != nil && s.Action != nil && s.Action.Type == analysis.ActionSQL && s.Action.SQL != "" {
				return true
			}
		}
		return false
	}
	l, r := executable(left), executable(right)
	if l != r {
		return l
	}
	if left.Severity != right.Severity {
		return left.Severity > right.Severity
	}
	return diagnosticPayload(left) < diagnosticPayload(right)
}

func diagnosticSuggestionIdentity(s *analysis.Suggestion) string {
	summary := s.Summary
	if s.SummaryRef != nil {
		summary = diagnosticPayload(s.SummaryRef)
	}
	var actionType, actionSQL string
	if s.Action != nil {
		actionType, actionSQL = string(s.Action.Type), s.Action.SQL
	}
	return diagnosticPayload(struct {
		ID         string
		Type       analysis.SuggestionType
		Target     *analysis.RelationRef
		Summary    string
		ActionType string
		ActionSQL  string
	}{s.ID, s.Type, s.Target, summary, actionType, actionSQL})
}

func diagnosticPayload(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(data)
}
