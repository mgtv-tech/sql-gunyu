// Package result defines database-neutral optimization result models.
package result

import (
	"sort"

	"git.imgo.tv/ft/sql-gunyu/pkg/internal/core/action"
	"git.imgo.tv/ft/sql-gunyu/pkg/internal/core/resource"
)

// Severity is the database-neutral issue severity.
type Severity int

const (
	SeverityInfo Severity = iota
	SeverityNotice
	SeverityWarning
	SeverityError
	SeverityCritical
)

// String returns a stable uppercase representation of the severity.
func (s Severity) String() string {
	switch s {
	case SeverityInfo:
		return "INFO"
	case SeverityNotice:
		return "NOTICE"
	case SeverityWarning:
		return "WARNING"
	case SeverityError:
		return "ERROR"
	case SeverityCritical:
		return "CRITICAL"
	default:
		return "UNKNOWN"
	}
}

// IssueCategory groups issues without assuming one database family.
type IssueCategory string

const (
	IssueCategoryPerformance     IssueCategory = "performance"
	IssueCategoryReliability     IssueCategory = "reliability"
	IssueCategorySafety          IssueCategory = "safety"
	IssueCategoryMaintainability IssueCategory = "maintainability"
	IssueCategoryCost            IssueCategory = "cost"
	IssueCategoryResource        IssueCategory = "resource"
)

// IssueSource identifies which kind of analysis produced an issue.
type IssueSource string

const (
	IssueSourceStatic   IssueSource = "static"
	IssueSourcePlan     IssueSource = "plan"
	IssueSourceMetadata IssueSource = "metadata"
	IssueSourceRuntime  IssueSource = "runtime"
)

// Issue describes one database optimization or safety finding.
type Issue struct {
	ID          string                `json:"id,omitempty"`
	Rule        string                `json:"rule,omitempty"`
	Source      IssueSource           `json:"source,omitempty"`
	Category    IssueCategory         `json:"category,omitempty"`
	Type        string                `json:"type,omitempty"`
	Severity    Severity              `json:"severity"`
	Resource    *resource.ResourceRef `json:"resource,omitempty"`
	Location    string                `json:"location,omitempty"`
	Message     string                `json:"message,omitempty"`
	Detail      string                `json:"detail,omitempty"`
	Evidence    map[string]any        `json:"evidence,omitempty"`
	Suggestions []*Suggestion         `json:"suggestions,omitempty"`
}

// CostSnapshot is a generic cost shell populated by dialect-specific estimators.
type CostSnapshot struct {
	StartupCost float64        `json:"startup_cost,omitempty"`
	TotalCost   float64        `json:"total_cost,omitempty"`
	PlanRows    int64          `json:"plan_rows,omitempty"`
	PlanWidth   int64          `json:"plan_width,omitempty"`
	Source      string         `json:"source,omitempty"`
	Metrics     map[string]any `json:"metrics,omitempty"`
}

// CostComparison compares cost snapshots before and after a suggestion.
type CostComparison struct {
	Before      *CostSnapshot `json:"before,omitempty"`
	After       *CostSnapshot `json:"after,omitempty"`
	Improvement float64       `json:"improvement,omitempty"`
	RowsReduced float64       `json:"rows_reduced,omitempty"`
}

// Suggestion describes one possible remediation path for an issue.
type Suggestion struct {
	ID       string              `json:"id,omitempty"`
	IssueID  string              `json:"issue_id,omitempty"`
	Message  string              `json:"message,omitempty"`
	Basis    string              `json:"basis,omitempty"`
	Actions  []*action.SugAction `json:"actions,omitempty"`
	Reason   string              `json:"reason,omitempty"`
	Risk     string              `json:"risk,omitempty"`
	Cost     *CostComparison     `json:"cost,omitempty"`
	Priority int                 `json:"priority,omitempty"`
	Meta     map[string]any      `json:"meta,omitempty"`
}

// OptimizeResult is the database-neutral optimization report.
type OptimizeResult struct {
	Engine            string                  `json:"engine,omitempty"`
	Input             string                  `json:"input,omitempty"`
	Issues            []*Issue                `json:"issues,omitempty"`
	CurrentCost       *CostSnapshot           `json:"current_cost,omitempty"`
	GlobalCost        *CostComparison         `json:"global_cost,omitempty"`
	ResourcesAnalyzed []*resource.ResourceRef `json:"resources_analyzed,omitempty"`
	Meta              map[string]any          `json:"meta,omitempty"`
}

// Sort orders issues by severity and suggestions by priority.
func (r *OptimizeResult) Sort() {
	if r == nil {
		return
	}
	sort.SliceStable(r.Issues, func(i, j int) bool {
		if r.Issues[i] == nil {
			return false
		}
		if r.Issues[j] == nil {
			return true
		}
		return r.Issues[i].Severity > r.Issues[j].Severity
	})
	for _, issue := range r.Issues {
		if issue == nil {
			continue
		}
		sort.SliceStable(issue.Suggestions, func(i, j int) bool {
			if issue.Suggestions[i] == nil {
				return false
			}
			if issue.Suggestions[j] == nil {
				return true
			}
			return issue.Suggestions[i].Priority > issue.Suggestions[j].Priority
		})
	}
}
