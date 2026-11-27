package mysqlfixture

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
)

// SameIssues compares the legacy deterministic issue contract.
// Display identifiers are removed because they are process-global.
func SameIssues(first, second []*optimizer.Issue) error {
	left, err := stableIssueJSON(first)
	if err != nil {
		return err
	}
	right, err := stableIssueJSON(second)
	if err != nil {
		return err
	}
	if !bytes.Equal(left, right) {
		return fmt.Errorf("issue output is not deterministic\nfirst: %s\nsecond: %s", left, right)
	}
	return nil
}

func stableIssueJSON(issues []*optimizer.Issue) ([]byte, error) {
	raw, err := json.Marshal(issues)
	if err != nil {
		return nil, err
	}
	var normalized []map[string]any
	if err := json.Unmarshal(raw, &normalized); err != nil {
		return nil, err
	}
	for _, issue := range normalized {
		delete(issue, "id")
		if suggestions, ok := issue["suggestions"].([]any); ok {
			for _, value := range suggestions {
				if suggestion, ok := value.(map[string]any); ok {
					delete(suggestion, "id")
					delete(suggestion, "issue_id")
				}
			}
		}
	}
	return json.Marshal(normalized)
}

// IssueContracts checks the stable fields required by the legacy matrix.
func IssueContracts(issues []*optimizer.Issue) error {
	for index, issue := range issues {
		if issue == nil {
			return fmt.Errorf("issue[%d] is nil", index)
		}
		if issue.Type == "" || issue.Category == "" || issue.Source == "" {
			return fmt.Errorf("issue[%d] lacks stable type/category/source", index)
		}
		if !issue.Severity.Valid() {
			return fmt.Errorf("issue[%d] has invalid severity %d", index, issue.Severity)
		}
		if issue.Message == "" {
			return fmt.Errorf("issue[%d] has an empty message", index)
		}
		if issue.MessageRef == nil || issue.MessageRef.ID == "" {
			return fmt.Errorf("issue[%d] lacks a stable MessageRef", index)
		}
	}
	return nil
}
