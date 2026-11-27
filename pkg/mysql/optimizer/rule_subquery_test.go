package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
)

func TestSubqueryRuleToJoinCandidateSeverity(t *testing.T) {
	ctx := &AnalyzeContext{
		SQL:      "SELECT id FROM users WHERE role_id IN (SELECT id FROM roles WHERE active = 1)",
		Stmt:     parseOptimizerTestStatement(t, "SELECT id FROM users WHERE role_id IN (SELECT id FROM roles WHERE active = 1)"),
		Language: "en",
	}

	issues := (&SubqueryRule{}).checkSubqueryToJoin(ctx)
	issue := findIssueInSlice(issues, IssueSubqueryToJoin)
	if issue == nil {
		t.Fatalf("expected issue type %s", IssueSubqueryToJoin)
	}
	if issue.Severity != analysis.SeverityInfo {
		t.Fatalf("severity = %v, want %v", issue.Severity, analysis.SeverityInfo)
	}
}

func TestSubqueryRuleToJoinCandidateSkipsUnsafeOrNonSubqueryForms(t *testing.T) {
	tests := []string{
		"SELECT id FROM users WHERE role_id NOT IN (SELECT id FROM roles)",
		"SELECT id FROM users WHERE role_id IN (1, 2, 3)",
	}

	for _, sqlText := range tests {
		t.Run(sqlText, func(t *testing.T) {
			ctx := &AnalyzeContext{SQL: sqlText, Stmt: parseOptimizerTestStatement(t, sqlText), Language: "en"}
			issues := (&SubqueryRule{}).checkSubqueryToJoin(ctx)
			if hasIssue(issues, IssueSubqueryToJoin) {
				t.Fatalf("did not expect issue type %s", IssueSubqueryToJoin)
			}
		})
	}
}

func TestExplainPrimaryTableName(t *testing.T) {
	tests := []struct {
		name string
		qb   *explain.ExplainQueryBlock
		want string
	}{
		{
			name: "direct table in query block",
			qb: &explain.ExplainQueryBlock{
				Table: &explain.ExplainTableAccess{TableName: "users"},
			},
			want: "users",
		},
		{
			name: "table from ordering operation",
			qb: &explain.ExplainQueryBlock{
				OrderingOperation: &explain.ExplainOrderingOperation{
					Table: &explain.ExplainTableAccess{TableName: "orders"},
				},
			},
			want: "orders",
		},
		{
			name: "table from duplicates removal nested loop",
			qb: &explain.ExplainQueryBlock{
				DuplicatesRemoval: &explain.ExplainDuplicatesRemoval{
					NestedLoop: []*explain.ExplainNestedLoopItem{
						{
							Table: &explain.ExplainTableAccess{TableName: "payments"},
						},
					},
				},
			},
			want: "payments",
		},
		{
			name: "table from materialized subquery when outer table name is empty",
			qb: &explain.ExplainQueryBlock{
				Table: &explain.ExplainTableAccess{
					MaterializedFromSubquery: &explain.ExplainMaterializedSubquery{
						Explain: &explain.ExplainQueryBlock{
							Table: &explain.ExplainTableAccess{TableName: "items"},
						},
					},
				},
			},
			want: "items",
		},
		{
			name: "table from union query specification",
			qb: &explain.ExplainQueryBlock{
				UnionResult: &explain.ExplainUnionResult{
					QuerySpecifications: []*explain.ExplainUnionQuerySpecification{
						{
							Explain: &explain.ExplainQueryBlock{
								Table: &explain.ExplainTableAccess{TableName: "archive_users"},
							},
						},
					},
				},
			},
			want: "archive_users",
		},
		{
			name: "table from attached subquery",
			qb: &explain.ExplainQueryBlock{
				AttachedSubqueries: []*explain.ExplainAttachedSubquery{
					{
						Explain: &explain.ExplainQueryBlock{
							Table: &explain.ExplainTableAccess{TableName: "comments"},
						},
					},
				},
			},
			want: "comments",
		},
		{
			name: "no table found",
			qb:   &explain.ExplainQueryBlock{},
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := explainPrimaryTableName(tt.qb)
			if got != tt.want {
				t.Fatalf("expected %q, got %q", tt.want, got)
			}
		})
	}
}

func TestExplainDependentIssueTableName(t *testing.T) {
	tests := []struct {
		name    string
		outerQB *explain.ExplainQueryBlock
		subQB   *explain.ExplainQueryBlock
		want    string
	}{
		{
			name: "single outer table matched by ref",
			outerQB: &explain.ExplainQueryBlock{
				Table: &explain.ExplainTableAccess{TableName: "u"},
			},
			subQB: &explain.ExplainQueryBlock{
				Table: &explain.ExplainTableAccess{
					TableName: "o",
					Ref:       []string{"test2.u.id"},
				},
			},
			want: "u",
		},
		{
			name: "multiple outer tables matched to one by ref",
			outerQB: &explain.ExplainQueryBlock{
				NestedLoop: []*explain.ExplainNestedLoopItem{
					{Table: &explain.ExplainTableAccess{TableName: "u"}},
					{Table: &explain.ExplainTableAccess{TableName: "p"}},
				},
			},
			subQB: &explain.ExplainQueryBlock{
				Table: &explain.ExplainTableAccess{
					TableName: "o",
					Ref:       []string{"u.id"},
				},
			},
			want: "u",
		},
		{
			name: "multiple outer tables matched by refs returns first matched",
			outerQB: &explain.ExplainQueryBlock{
				NestedLoop: []*explain.ExplainNestedLoopItem{
					{Table: &explain.ExplainTableAccess{TableName: "u"}},
					{Table: &explain.ExplainTableAccess{TableName: "p"}},
				},
			},
			subQB: &explain.ExplainQueryBlock{
				NestedLoop: []*explain.ExplainNestedLoopItem{
					{
						Table: &explain.ExplainTableAccess{
							TableName: "o",
							Ref:       []string{"u.id"},
						},
					},
					{
						Table: &explain.ExplainTableAccess{
							TableName: "c",
							Ref:       []string{"p.id"},
						},
					},
				},
			},
			want: "u",
		},
		{
			name: "single outer table fallback when no ref",
			outerQB: &explain.ExplainQueryBlock{
				Table: &explain.ExplainTableAccess{TableName: "u"},
			},
			subQB: &explain.ExplainQueryBlock{
				Table: &explain.ExplainTableAccess{
					TableName: "o",
					Ref:       []string{"const"},
				},
			},
			want: "u",
		},
		{
			name: "multiple outer tables with no ref match fallback to first outer table",
			outerQB: &explain.ExplainQueryBlock{
				NestedLoop: []*explain.ExplainNestedLoopItem{
					{Table: &explain.ExplainTableAccess{TableName: "u"}},
					{Table: &explain.ExplainTableAccess{TableName: "p"}},
				},
			},
			subQB: &explain.ExplainQueryBlock{
				Table: &explain.ExplainTableAccess{
					TableName: "o",
					Ref:       []string{"const"},
				},
			},
			want: "u",
		},
		{
			name: "can parse cached ref format",
			outerQB: &explain.ExplainQueryBlock{
				NestedLoop: []*explain.ExplainNestedLoopItem{
					{Table: &explain.ExplainTableAccess{TableName: "u"}},
					{Table: &explain.ExplainTableAccess{TableName: "p"}},
				},
			},
			subQB: &explain.ExplainQueryBlock{
				Table: &explain.ExplainTableAccess{
					TableName: "o",
					Ref:       []string{"<cache>(`test2`.`p`.`id`)"},
				},
			},
			want: "p",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := explainDependentIssueTableName(tt.outerQB, tt.subQB)
			if got != tt.want {
				t.Fatalf("expected %q, got %q", tt.want, got)
			}
		})
	}
}
