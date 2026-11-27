package optimizer

import (
	"fmt"
	"sort"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// CandidateSource identifies a diagnostic or opportunity and its bound generation context,
// not predicates proven consumed by an access path. Unknown binding stays empty.
type CandidateSource struct {
	OpportunityID string                     `json:"opportunity_id,omitempty"`
	IssueID       string                     `json:"issue_id"`
	SuggestionID  string                     `json:"suggestion_id"`
	Rule          string                     `json:"rule,omitempty"`
	TableAlias    string                     `json:"table_alias,omitempty"`
	QueryBlockID  int                        `json:"query_block_id,omitempty"`
	Clause        string                     `json:"clause,omitempty"`
	Expression    string                     `json:"expression,omitempty"`
	Predicates    []CandidateSourcePredicate `json:"predicates,omitempty"`
}

// CandidateSourcePredicate locates the original bound predicate. Expression is
// display-only and may be empty for unsupported rendering; Location is retained.
type CandidateSourcePredicate struct {
	Location   string `json:"location"`
	Expression string `json:"expression,omitempty"`
	expr       parser.ExprNode
}

func candidateSource(origin *evaluationOrigin, suggestion *Suggestion) CandidateSource {
	source := CandidateSource{IssueID: origin.issueID(), SuggestionID: suggestion.ID, Rule: origin.Rule,
		TableAlias: origin.Target.TableAlias, QueryBlockID: origin.Target.QueryBlockID, Clause: origin.Target.Clause, Expression: origin.Target.ExprSQL}
	if origin.Kind == evaluationOriginOpportunity {
		source.OpportunityID = origin.ID
	}
	pt := origin.binding.sourceTable
	if pt == nil {
		return source
	}
	source.TableAlias, source.QueryBlockID = relationAlias(pt), queryBlockID(pt)
	if pt.WhereDNF != nil {
		for i, conj := range pt.WhereDNF.Conjuncts {
			if conj == nil {
				continue
			}
			for j, expr := range conj.Conditions {
				source.Predicates = append(source.Predicates, CandidateSourcePredicate{Location: fmt.Sprintf("where/conjunct/%d/condition/%d", i, j), Expression: expressionText(expr), expr: expr})
			}
		}
	}
	if pt.JoinLookupFields != nil {
		for i, field := range pt.JoinLookupFields.All() {
			source.Predicates = append(source.Predicates, CandidateSourcePredicate{Location: fmt.Sprintf("join/%d/field/%d", field.JoinID, i), Expression: expressionText(field.Expr), expr: field.Expr})
		}
	}
	return source
}

func mergeCandidateSources(candidate, duplicate *globalIndexCandidate) {
	candidate.Sources = append(candidate.Sources, duplicate.Sources...)
	sort.SliceStable(candidate.Sources, func(i, j int) bool {
		a, b := candidate.Sources[i], candidate.Sources[j]
		if a.SuggestionID != b.SuggestionID {
			return a.SuggestionID < b.SuggestionID
		}
		if a.IssueID != b.IssueID {
			return a.IssueID < b.IssueID
		}
		return a.OpportunityID < b.OpportunityID
	})
	// Use a stable representative regardless of diagnostic traversal order.
	if candidateIDForGlobal(duplicate) < candidateIDForGlobal(candidate) {
		candidate.SuggestionID, candidate.IssueID = duplicate.SuggestionID, duplicate.IssueID
		candidate.TableAlias, candidate.QueryBlockID = duplicate.TableAlias, duplicate.QueryBlockID
	}
}

func mergedCandidateAliases(groups []globalCandidateGroup) map[string]string {
	aliases := map[string]string{}
	for _, g := range groups {
		for _, c := range g.Candidates {
			for _, source := range c.Sources {
				if source.SuggestionID != c.SuggestionID {
					aliases[source.SuggestionID] = candidateIDForGlobal(c)
				}
			}
		}
	}
	return aliases
}

func cloneCandidateSources(sources []CandidateSource) []CandidateSource {
	result := append([]CandidateSource(nil), sources...)
	for i := range result {
		result[i].Predicates = append([]CandidateSourcePredicate(nil), sources[i].Predicates...)
	}
	return result
}
