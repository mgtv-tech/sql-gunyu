package mysqlfixture

import (
	"fmt"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
)

// InternalIssues copies observed fields without deriving rule decisions.
func InternalIssues(issues []*optimizer.Issue) ([]map[string]any, error) {
	out := make([]map[string]any, 0, len(issues))
	for _, i := range issues {
		if i == nil {
			return nil, fmt.Errorf("nil internal issue")
		}
		view := map[string]any{"rule": i.Rule, "code": string(i.Type), "source": string(i.Source), "category": string(i.Category), "severity": int(i.Severity), "database": i.Database, "table": i.Table, "alias": i.TableAlias, "query_block": fmt.Sprint(i.QueryBlockID), "clause": i.Clause, "columns": i.Columns, "title": i.Message, "description": i.Detail}
		if i.MessageRef != nil {
			view["message_id"] = i.MessageRef.ID
		}
		out = append(out, view)
	}
	return out, nil
}

// PublicIssues is separate from wire assertions; it does not repair output.
func PublicIssues(issues []*analysis.Issue) ([]map[string]any, error) {
	out := make([]map[string]any, 0, len(issues))
	for _, i := range issues {
		if i == nil {
			return nil, fmt.Errorf("nil public issue")
		}
		view := map[string]any{"rule": i.Rule, "code": i.Code, "source": string(i.Source), "category": i.Category, "severity": int(i.Severity), "database": i.Schema, "table": i.Table, "clause": i.Clause, "title": i.Title.Text, "description": i.Description.Text, "message_id": i.Title.Ref.ID}
		if len(i.Targets) == 1 {
			view["query_block"] = i.Targets[0].QueryBlockID
			view["columns"] = i.Targets[0].Columns
		}
		out = append(out, view)
	}
	return out, nil
}
