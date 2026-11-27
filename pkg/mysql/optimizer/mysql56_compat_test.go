package optimizer

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

func testFloat64(v float64) *float64 {
	return &v
}

func mysql56DBContext() *db.DBContext {
	return &db.DBContext{Version: util.ParseVersion("5.6.23")}
}

func TestBuildNativeExplainBaselineOmitsMissingMySQL56QueryCost(t *testing.T) {
	ctx := &AnalyzeContext{
		NativeCost: &cost.QueryCost{TotalCost: 42},
		ExplainJSON: &explain.ExplainResult{QueryBlock: &explain.ExplainQueryBlock{
			Table: &explain.ExplainTableAccess{TableName: "orders", AccessType: "ALL"},
		}},
		DBCtx: mysql56DBContext(),
	}
	baseline := buildNativeExplainBaseline(ctx)
	if baseline == nil || baseline.QueryCost != nil {
		t.Fatalf("query cost = %#v, want omitted", baseline)
	}
	payload, err := json.Marshal(baseline)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), "query_cost") {
		t.Fatalf("missing native cost encoded as a number: %s", payload)
	}
	if baseline.EngineVersion != "5.6.23" {
		t.Fatalf("engine version = %q", baseline.EngineVersion)
	}
}

func TestBuildNativeExplainBaselineKeepsReportedZeroQueryCost(t *testing.T) {
	ctx := &AnalyzeContext{
		NativeCost: &cost.QueryCost{TotalCost: 42},
		ExplainJSON: &explain.ExplainResult{QueryBlock: &explain.ExplainQueryBlock{
			CostInfo: &explain.ExplainCostInfo{QueryCost: 0},
			Table:    &explain.ExplainTableAccess{TableName: "orders", AccessType: "ALL"},
		}},
		DBCtx: &db.DBContext{Version: util.ParseVersion("8.0.36")},
	}
	baseline := buildNativeExplainBaseline(ctx)
	if baseline == nil || baseline.QueryCost == nil || *baseline.QueryCost != 0 {
		t.Fatalf("query cost = %#v, want a reported zero", baseline)
	}
	payload, err := json.Marshal(baseline)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(payload), `"query_cost":0`) {
		t.Fatalf("reported zero was omitted: %s", payload)
	}
}

func TestInternalCostModelIdentityLabelsMySQL56(t *testing.T) {
	identity := internalCostModelIdentity(&AnalyzeContext{DBCtx: mysql56DBContext()})
	if identity.Name != internalCostModelName || identity.Unit != internalCostUnit || identity.Profile != cost.InternalCostProfileMySQL56 {
		t.Fatalf("identity = %+v", identity)
	}
	mysql80 := internalCostModelIdentity(&AnalyzeContext{DBCtx: &db.DBContext{Version: util.ParseVersion("8.0.36")}})
	if mysql80.Profile != "" || mysql80.Name != internalCostModelName || mysql80.Unit != internalCostUnit {
		t.Fatalf("mysql 8.0 identity = %+v", mysql80)
	}
	if internalCostModelIdentity(nil).Profile != "" {
		t.Fatal("unknown context must stay unlabeled")
	}
}

func TestSelectScalarSubquerySuggestionOmitsCTEOnMySQL56(t *testing.T) {
	stmt := parseOptimizerTestStatement(t, selectScalarSubquerySQL)
	issues := (&SubqueryRule{}).checkNoScalarSubquery(&AnalyzeContext{
		SQL:                selectScalarSubquerySQL,
		Stmt:               stmt,
		Language:           "en",
		DBCtx:              mysql56DBContext(),
		OptimizationConfig: DefaultOptimizationConfig(),
	})
	actionSQL := selectScalarActionSQL(t, issues)
	if strings.Contains(strings.ToUpper(actionSQL), "WITH ") || strings.Contains(strings.ToUpper(actionSQL), "CTE") {
		t.Fatalf("mysql 5.6 action still mentions CTE: %s", actionSQL)
	}
	if !strings.Contains(actionSQL, "LEFT JOIN") {
		t.Fatalf("mysql 5.6 action = %q, want LEFT JOIN", actionSQL)
	}

	modern := (&SubqueryRule{}).checkNoScalarSubquery(&AnalyzeContext{
		SQL:                selectScalarSubquerySQL,
		Stmt:               stmt,
		Language:           "en",
		OptimizationConfig: DefaultOptimizationConfig(),
	})
	modernSQL := selectScalarActionSQL(t, modern)
	if !strings.Contains(modernSQL, "WITH sub AS") {
		t.Fatalf("default action = %q, want the existing MySQL 8.0 CTE example", modernSQL)
	}

	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatal(err)
	}
	chinese := (&SubqueryRule{}).checkNoScalarSubquery(&AnalyzeContext{
		SQL:                selectScalarSubquerySQL,
		Stmt:               stmt,
		Language:           "zh-CN",
		Catalog:            catalog,
		DBCtx:              mysql56DBContext(),
		OptimizationConfig: DefaultOptimizationConfig(),
	})
	chineseSQL := selectScalarActionSQL(t, chinese)
	if strings.Contains(chineseSQL, "CTE") || strings.Contains(strings.ToUpper(chineseSQL), "WITH ") {
		t.Fatalf("chinese mysql 5.6 action = %q", chineseSQL)
	}
	if !strings.Contains(chineseSQL, "LEFT JOIN") {
		t.Fatalf("chinese mysql 5.6 action = %q", chineseSQL)
	}
}

func selectScalarActionSQL(t *testing.T, issues []*Issue) string {
	t.Helper()
	for _, issue := range issues {
		if issue != nil && issue.Type == IssueSelectScalarSubquery && len(issue.Suggestions) == 1 && len(issue.Suggestions[0].Actions) == 1 {
			return issue.Suggestions[0].Actions[0].SQL
		}
	}
	t.Fatalf("SELECT scalar action not found: %#v", issues)
	return ""
}
