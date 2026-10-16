package optimizer

import (
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

func TestRunConnectedRulesLoadsExplainBeforeTableIndex(t *testing.T) {
	const sql = "SELECT id, username FROM users WHERE no_index_col = 'value' LIMIT 1"
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL: %v", err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	vtable, err := explain.NewVirtualTableBuilder().
		WithDefaultDatabase(testRelationDatabase()).
		BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build virtual table: %v", err)
	}
	physicalTables := vtable.AllPhysicalTables()
	if len(physicalTables) != 1 {
		t.Fatalf("physical tables = %d, want 1", len(physicalTables))
	}

	info := mockIndexCandidateTableInfo("users", 135316, map[string]int64{
		"id":           135316,
		"username":     10000,
		"no_index_col": 50000,
	})
	info.Meta.Schema = testRelationDatabase()
	ctx := &AnalyzeContext{
		SQL:                sql,
		Stmt:               stmt,
		Schema:             testRelationDatabase(),
		VTable:             vtable,
		AllPhyTables:       physicalTables,
		TableInfos:         keyedTableInfos(map[string]*db.TableInfo{"users": info}),
		OptimizationConfig: DefaultOptimizationConfig(),
		EnabledRules:       map[string]bool{"table_index": true},
	}
	explainLoads := 0
	ctx.fetchExplainFn = func() (*explain.ExplainResult, error) {
		explainLoads++
		access := &explain.ExplainTableAccess{
			TableName:           "users",
			AccessType:          "ALL",
			RowsExaminedPerScan: 135316,
			RowsProducedPerJoin: 13531,
			Filtered:            10,
		}
		physicalTables[0].TableAccess = access
		physicalTables[0].ExplainBinding = &explain.ExplainRelationBinding{
			Status:       explain.ExplainRelationMapped,
			QueryBlockID: physicalTables[0].QueryBlockID,
			TableAccess:  access,
		}
		return &explain.ExplainResult{}, nil
	}

	results := runConnectedRules(ctx, []Rule{&TableIndexRule{}})
	if explainLoads != 1 {
		t.Fatalf("EXPLAIN loads = %d, want 1", explainLoads)
	}
	if len(results) != 1 || len(results[0].Issues) == 0 {
		t.Fatalf("table_index issues = %#v, want a missing-index issue", results)
	}
	if !hasCreateIndexSuggestion(results[0].Issues) {
		t.Fatalf("table_index issues = %#v, want CREATE_INDEX suggestion", results[0].Issues)
	}
	whatIf := computeWhatIfEvaluation(ctx, flattenRuleResults(results))
	if whatIf == nil || whatIf.Status == StatusNotEvaluableNoCandidate {
		t.Fatalf("what-if = %#v, want the generated index candidate to be evaluated", whatIf)
	}
}

func hasCreateIndexSuggestion(issues []*Issue) bool {
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		for _, suggestion := range issue.Suggestions {
			if suggestion == nil {
				continue
			}
			for _, action := range suggestion.Actions {
				if action != nil && action.Type == SugCreateIndex {
					return true
				}
			}
		}
	}
	return false
}
