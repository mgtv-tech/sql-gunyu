package optimizer

import (
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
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
	whatIf := evaluateIssueSuggestions(ctx, flattenRuleResults(results))
	if whatIf == nil || whatIf.Status == StatusNotEvaluableNoCandidate {
		t.Fatalf("what-if = %#v, want the generated index candidate to be evaluated", whatIf)
	}
}

func TestRunConnectedRulesEvaluatesIndexCandidateFromMySQL56Explain(t *testing.T) {
	const sql = "SELECT * FROM stream_runtime_log WHERE app_name = 'live_test-100001' AND stream_id = 'ZVjlJ1' ORDER BY id DESC LIMIT 2"
	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL: %v", err)
	}
	stmt := parser.ConvertTiDBStmtToCustom(tidbStmt)
	vtable, err := explain.NewVirtualTableBuilder().
		WithDefaultDatabase(testRelationDatabase()).
		WithColumnProvider(streamRuntimeColumnProvider{}).
		BuildVirtualTable(stmt)
	if err != nil {
		t.Fatalf("build virtual table: %v", err)
	}
	physicalTables := vtable.AllPhysicalTables()
	if len(physicalTables) != 1 {
		t.Fatalf("physical tables = %d, want 1", len(physicalTables))
	}

	info := mockIndexCandidateTableInfo("stream_runtime_log", 96_300_000, map[string]int64{
		"id": 96_300_000, "app_name": 100, "stream_id": 1_000,
	})
	info.Meta.Schema = testRelationDatabase()
	config := DefaultOptimizationConfig()
	config.MinColumnSelectivity = 0
	ctx := &AnalyzeContext{
		SQL: sql, Stmt: stmt, Schema: testRelationDatabase(), VTable: vtable, AllPhyTables: physicalTables,
		TableInfos:         keyedTableInfos(map[string]*db.TableInfo{"stream_runtime_log": info}),
		OptimizationConfig: config, EnabledRules: map[string]bool{"table_index": true},
	}
	ctx.fetchExplainFn = func() (*explain.ExplainResult, error) {
		plan := parseNativeExplainJSON(t, `{
  "query_block": {
    "select_id": 1,
    "table": {
      "table_name": "stream_runtime_log",
      "access_type": "index",
      "possible_keys": null,
      "key": "PRIMARY",
      "used_key_parts": ["id"],
      "key_length": "8",
      "rows": 96300000,
      "filtered": 0.01,
      "attached_condition": "((stream_runtime_log.app_name = 'live_test-100001') and (stream_runtime_log.stream_id = 'ZVjlJ1'))"
    }
  }
}`)
		vtable.MapToExplain(*plan)
		return plan, nil
	}

	results := runConnectedRules(ctx, []Rule{&TableIndexRule{}})
	access := physicalTables[0].TableAccess
	if access == nil || access.RowsExaminedPerScan != 96_300_000 || access.RowsProducedPerJoin != 9_630 || access.Filtered != 0.01 {
		t.Fatalf("normalized MySQL 5.6 access = %#v, want rows 96300000/9630 and filtered 0.01", access)
	}
	issues := flattenRuleResults(results)
	if !hasCreateIndexSuggestion(issues) {
		t.Fatalf("table_index issues = %#v, want CREATE_INDEX suggestion", issues)
	}
	whatIf := evaluateIssueSuggestions(ctx, issues)
	if whatIf == nil || whatIf.Status == StatusNotEvaluableNoCandidate || len(whatIf.CandidateIndexes) == 0 {
		t.Fatalf("what-if = %#v, want the MySQL 5.6 candidate to be evaluated", whatIf)
	}
	foundComposite := false
	for _, candidate := range whatIf.CandidateIndexes {
		if reflect.DeepEqual(candidate.Columns, []string{"stream_id", "app_name"}) {
			foundComposite = true
			break
		}
	}
	if !foundComposite {
		t.Fatalf("candidate indexes = %#v, want (stream_id, app_name)", whatIf.CandidateIndexes)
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
