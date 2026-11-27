package analysisinput

import (
	"encoding/json"
	"sort"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

// IssueScopeIdentity returns a stable key for explicitly observed occurrences.
// Empty structural scope preserves the historical identity of producers that
// have never recorded alias/query-block/native-plan occurrence information.
func IssueScopeIdentity(targets []analysis.SQLTarget) string {
	scopes := make([]string, 0, len(targets))
	for _, target := range targets {
		if target.PlanPath == "" && target.Alias == "" && target.QueryBlockID == "" && target.QueryBlockPath == "" && target.OccurrencePath == "" && target.ReferenceID == "" {
			continue
		}
		scope := struct{ Plan, Alias, Block, BlockPath, Occurrence, Reference string }{target.PlanPath, target.Alias, target.QueryBlockID, target.QueryBlockPath, target.OccurrencePath, target.ReferenceID}
		data, _ := json.Marshal(scope)
		scopes = append(scopes, string(data))
	}
	if len(scopes) == 0 {
		return ""
	}
	sort.Strings(scopes)
	unique := scopes[:0]
	for _, scope := range scopes {
		if len(unique) == 0 || unique[len(unique)-1] != scope {
			unique = append(unique, scope)
		}
	}
	data, _ := json.Marshal(unique)
	return string(data)
}

// CopyIssueTargets copies nested columns and source locations so projectors and
// post-processors cannot mutate concurrently readable producer facts.
func CopyIssueTargets(targets []analysis.SQLTarget) []analysis.SQLTarget {
	copied := append([]analysis.SQLTarget(nil), targets...)
	for i := range copied {
		copied[i].PredicateSources = append([]analysis.PredicateSource(nil), copied[i].PredicateSources...)
		copied[i].Columns = append([]string(nil), copied[i].Columns...)
		if copied[i].Location != nil {
			location := *copied[i].Location
			copied[i].Location = &location
		}
	}
	return copied
}
