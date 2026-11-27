package optimizer

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func queryAccessContext(t testing.TB, sql string) *AnalyzeContext {
	t.Helper()
	statement, err := parser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	relation := &pgdb.Relation{
		OID: 10, Schema: "public", Name: "events", Kind: "r", Tuples: 10000,
		Columns: []pgdb.Column{
			{AttributeNumber: 1, Name: "id", TypeOID: 23, TypeName: "int4"},
			{AttributeNumber: 2, Name: "label", TypeOID: 25, TypeName: "text"},
			{AttributeNumber: 3, Name: "created_at", TypeOID: 1114, TypeName: "timestamp"},
		},
	}
	bound, err := parser.Bind(statement, []parser.RelationMetadata{{OID: 10, Schema: "public", Name: "events"}}, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	return &AnalyzeContext{Statement: statement, Bound: bound, Relations: []*pgdb.Relation{relation}, Language: "en"}
}

func queryAccessIndex(method string, columns ...string) pgdb.Index {
	return pgdb.Index{AccessMethod: method, Valid: true, Ready: true, Live: true, KeyColumns: columns}
}

func filterAccessIssues(ctx *AnalyzeContext) []*analysis.Issue {
	return (filterColumnWithoutUsableIndexRule{minimumRows: 10000, maximumFraction: 0.1}).Analyze(ctx)
}

func TestFilterColumnWithoutUsableIndexRequiresExactSelectiveLargeSeqFilter(t *testing.T) {
	context := func() *AnalyzeContext {
		ctx := queryAccessContext(t, `SELECT id FROM events WHERE id = 7`)
		ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{
			NodeType: "Seq Scan", RelationOID: 10, Schema: "public", Relation: "events", Alias: "events", PlanRows: 1000,
			Conditions: []explain.Condition{{Kind: "Filter", Expression: "(id = 7)"}},
		}}
		return ctx
	}
	issue := filterAccessIssues(context())
	if len(issue) != 1 {
		t.Fatalf("positive issues=%#v", issue)
	}
	got := issue[0]
	if got.Rule != "PG.FILTER_COLUMN_WITHOUT_USABLE_INDEX" || got.Source != analysis.IssueSourceCombined ||
		got.Category != "PERFORMANCE" || got.Type != "FILTER_COLUMN_WITHOUT_USABLE_INDEX" || got.Severity != analysis.SeverityWarning ||
		got.Clause != "WHERE" || got.Schema != "public" || got.Table != "events" || got.Column != "id" ||
		got.Location == nil || got.Location.EndOffset <= got.Location.StartOffset || got.Description.Text == "" || len(got.Suggestions) != 0 {
		t.Fatalf("stable fields=%#v", got)
	}

	for _, test := range []struct {
		name   string
		mutate func(*AnalyzeContext)
	}{
		{"output fraction above boundary", func(c *AnalyzeContext) { c.Plan.Root.PlanRows = 1001 }},
		{"missing output estimate", func(c *AnalyzeContext) { c.Plan.Root.PlanRows = 0 }},
		{"small relation", func(c *AnalyzeContext) { c.Relations[0].Tuples = 9999 }},
		{"unknown relation size", func(c *AnalyzeContext) { c.Relations[0].Tuples = math.NaN() }},
		{"filter absent", func(c *AnalyzeContext) { c.Plan.Root.Conditions = nil }},
		{"index condition is not filter", func(c *AnalyzeContext) { c.Plan.Root.Conditions[0].Kind = "Index Cond" }},
		{"different filter column", func(c *AnalyzeContext) { c.Plan.Root.Conditions[0].Expression = "label = 'x'::text" }},
		{"compound filter attribution", func(c *AnalyzeContext) { c.Plan.Root.Conditions[0].Expression = "id = 7 AND label = 'rare'::text" }},
		{"expression filter", func(c *AnalyzeContext) { c.Plan.Root.Conditions[0].Expression = "abs(id) = 7" }},
		{"wrong relation", func(c *AnalyzeContext) { c.Plan.Root.Relation = "other" }},
		{"wrong alias", func(c *AnalyzeContext) { c.Plan.Root.Alias = "other" }},
		{"non sequential path", func(c *AnalyzeContext) { c.Plan.Root.NodeType = "Bitmap Heap Scan" }},
		{"missing bound", func(c *AnalyzeContext) { c.Bound = nil }},
		{"missing catalog", func(c *AnalyzeContext) { c.Relations = nil }},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context()
			test.mutate(ctx)
			if issues := filterAccessIssues(ctx); len(issues) != 0 {
				t.Fatalf("issues=%#v", issues)
			}
		})
	}
}

func TestFilterColumnWithoutUsableIndexUnresolvedAndColumnAliasFactsDegrade(t *testing.T) {
	for _, test := range []struct {
		name, sql, alias, filter string
	}{
		{"missing column", `SELECT id FROM events WHERE missing = 7`, "events", `missing = 7`},
		{"ambiguous self join", `SELECT a.id FROM events a JOIN events b ON a.id = b.id WHERE id = 7`, "a", `id = 7`},
		{"relation column aliases", `SELECT e.id FROM events AS e(id, label, created_at) WHERE e.id = 7`, "e", `e.id = 7`},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := queryAccessContext(t, test.sql)
			ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{
				NodeType: "Seq Scan", RelationOID: 10, Schema: "public", Relation: "events", Alias: test.alias, PlanRows: 1,
				Conditions: []explain.Condition{{Kind: "Filter", Expression: test.filter}},
			}}
			if issues := filterAccessIssues(ctx); len(issues) != 0 {
				t.Fatalf("issues=%#v", issues)
			}
		})
	}
}

func TestFilterColumnWithoutUsableIndexDirectPredicateShapes(t *testing.T) {
	for _, test := range []struct {
		name, sql, filter string
	}{
		{"reversed range", `SELECT id FROM events WHERE 7 < id`, `7 < events.id`},
		{"between", `SELECT id FROM events WHERE id BETWEEN 1 AND 7`, `events.id BETWEEN 1 AND 7`},
		{"in list", `SELECT id FROM events WHERE id IN (1, 7)`, `events.id IN (1, 7)`},
		{"null test", `SELECT id FROM events WHERE id IS NULL`, `events.id IS NULL`},
		{"schema qualified", `SELECT id FROM public.events WHERE id = 7`, `public.events.id = 7`},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := queryAccessContext(t, test.sql)
			ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{
				NodeType: "Seq Scan", RelationOID: 10, Schema: "public", Relation: "events", Alias: "events", PlanRows: 1000,
				Conditions: []explain.Condition{{Kind: "Filter", Expression: test.filter}},
			}}
			if issues := filterAccessIssues(ctx); len(issues) != 1 || issues[0].Column != "id" {
				t.Fatalf("issues=%#v", issues)
			}
		})
	}
}

func TestFilterColumnWithoutUsableIndexCatalogPathBoundaries(t *testing.T) {
	for _, test := range []struct {
		name    string
		sql     string
		indexes []pgdb.Index
		want    int
	}{
		{"no index", `SELECT id FROM events WHERE id = 7`, nil, 1},
		{"leading btree", `SELECT id FROM events WHERE id = 7`, []pgdb.Index{queryAccessIndex("btree", "id")}, 0},
		{"usable multicolumn", `SELECT id FROM events WHERE label = 'x' AND id = 7`, []pgdb.Index{queryAccessIndex("btree", "label", "id")}, 0},
		{"nonleading without prefix", `SELECT id FROM events WHERE id = 7`, []pgdb.Index{queryAccessIndex("btree", "label", "id")}, 1},
		{"include is not search key", `SELECT id FROM events WHERE id = 7`, []pgdb.Index{func() pgdb.Index {
			i := queryAccessIndex("btree", "label")
			i.IncludeColumns = []string{"id"}
			return i
		}()}, 1},
		{"hash uncertainty", `SELECT id FROM events WHERE id = 7`, []pgdb.Index{queryAccessIndex("hash", "id")}, 0},
		{"brin uncertainty", `SELECT id FROM events WHERE id > 7`, []pgdb.Index{queryAccessIndex("brin", "id")}, 0},
		{"gist uncertainty", `SELECT id FROM events WHERE id > 7`, []pgdb.Index{queryAccessIndex("gist", "id")}, 0},
		{"gin uncertainty", `SELECT id FROM events WHERE id = 7`, []pgdb.Index{queryAccessIndex("gin", "id")}, 0},
		{"target expression uncertainty", `SELECT id FROM events WHERE id = 7`, []pgdb.Index{func() pgdb.Index { i := queryAccessIndex("btree", ""); i.Expression = "abs(id)"; return i }()}, 0},
		{"unrelated expression", `SELECT id FROM events WHERE id = 7`, []pgdb.Index{func() pgdb.Index { i := queryAccessIndex("btree", ""); i.Expression = "lower(label)"; return i }()}, 1},
		{"target partial uncertainty", `SELECT id FROM events WHERE id = 7`, []pgdb.Index{func() pgdb.Index { i := queryAccessIndex("btree", "id"); i.Predicate = "id > 0"; return i }()}, 0},
		{"unrelated partial", `SELECT id FROM events WHERE id = 7`, []pgdb.Index{func() pgdb.Index {
			i := queryAccessIndex("btree", "label")
			i.Predicate = "label IS NOT NULL"
			return i
		}()}, 1},
		{"custom opclass uncertainty", `SELECT id FROM events WHERE id = 7`, []pgdb.Index{func() pgdb.Index {
			i := queryAccessIndex("btree", "id")
			i.OperatorClasses = []string{"custom_ops"}
			return i
		}()}, 0},
		{"invalid index", `SELECT id FROM events WHERE id = 7`, []pgdb.Index{func() pgdb.Index { i := queryAccessIndex("btree", "id"); i.Valid = false; return i }()}, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := queryAccessContext(t, test.sql)
			ctx.Relations[0].Indexes = test.indexes
			ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{
				NodeType: "Seq Scan", RelationOID: 10, Schema: "public", Relation: "events", Alias: "events", PlanRows: 1000,
				Conditions: []explain.Condition{{Kind: "Filter", Expression: strings.Split(test.sql, " WHERE ")[1]}},
			}}
			if got := len(filterAccessIssues(ctx)); got != test.want {
				t.Fatalf("issues=%d want=%d", got, test.want)
			}
		})
	}
}

func TestFilterColumnWithoutUsableIndexAliasScopeDedupAndParallelRows(t *testing.T) {
	selfJoin := queryAccessContext(t, `SELECT a.id FROM events a JOIN events b ON a.id = b.id WHERE a.id = 7 OR a.id = 8`)
	selfJoin.Plan = &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Seq Scan", RelationOID: 10, Schema: "public", Relation: "events", Alias: "a", PlanRows: 1000, Conditions: []explain.Condition{{Kind: "Filter", Expression: "(a.id = 7) OR (a.id = 8)"}}}}
	if issues := filterAccessIssues(selfJoin); len(issues) != 1 || issues[0].Column != "id" {
		t.Fatalf("self join issues=%#v", issues)
	}
	selfJoin.Plan.Root.Conditions[0].Expression = "b.id = 7"
	if issues := filterAccessIssues(selfJoin); len(issues) != 0 {
		t.Fatalf("wrong predicate alias issues=%#v", issues)
	}
	selfJoin.Plan.Root.Conditions[0].Expression = "id = 7"
	if issues := filterAccessIssues(selfJoin); len(issues) != 0 {
		t.Fatalf("unqualified self-join predicate issues=%#v", issues)
	}
	selfJoin.Plan.Root.Conditions[0].Expression = "a.id = 7"
	selfJoin.Plan.Root.Alias = ""
	if issues := filterAccessIssues(selfJoin); len(issues) != 0 {
		t.Fatalf("ambiguous plan alias issues=%#v", issues)
	}

	parallel := queryAccessContext(t, `SELECT id FROM events WHERE id = 7`)
	parallel.Relations[0].Tuples = 24000
	parallel.Plan = &explain.NativePlan{Root: &explain.PlanNode{
		NodeType: "Gather", NativeAttrs: map[string]json.RawMessage{"Workers Planned": json.RawMessage("2")},
		Children: []*explain.PlanNode{{NodeType: "Parallel Seq Scan", ParallelAware: true, RelationOID: 10, Schema: "public", Relation: "events", Alias: "events", PlanRows: 1000, Conditions: []explain.Condition{{Kind: "Filter", Expression: "id = 7"}}}},
	}}
	if issues := filterAccessIssues(parallel); len(issues) != 1 {
		t.Fatalf("parallel boundary issues=%#v", issues)
	}
	parallel.Plan.Root.Children[0].PlanRows = 1001
	if issues := filterAccessIssues(parallel); len(issues) != 0 {
		t.Fatalf("parallel normalized rows issues=%#v", issues)
	}
	delete(parallel.Plan.Root.NativeAttrs, "Workers Planned")
	parallel.Plan.Root.Children[0].PlanRows = 1
	if issues := filterAccessIssues(parallel); len(issues) != 0 {
		t.Fatalf("unknown worker count issues=%#v", issues)
	}

	nested := queryAccessContext(t, `SELECT id FROM events WHERE id IN (SELECT id FROM events WHERE label = 'x')`)
	nested.Plan = &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Seq Scan", RelationOID: 10, Schema: "public", Relation: "events", PlanRows: 1, Conditions: []explain.Condition{{Kind: "Filter", Expression: "label = 'x'::text"}}}}
	if issues := filterAccessIssues(nested); len(issues) != 0 {
		t.Fatalf("query-block uncertainty issues=%#v", issues)
	}
}

func partitionAccessContext(t testing.TB, sql string, leaves int) *AnalyzeContext {
	t.Helper()
	ctx := queryAccessContext(t, sql)
	relation := ctx.Relations[0]
	relation.Kind = "p"
	relation.PartitionInventory = []pgdb.Partition{{RelationOID: relation.OID, Schema: relation.Schema, Name: relation.Name, Strategy: "r", KeyDefinition: "RANGE (created_at)"}}
	appendNode := &explain.PlanNode{NodeType: "Append"}
	for i := 1; i <= leaves; i++ {
		oid := uint32(10 + i)
		name := "events_" + string(rune('0'+i))
		relation.PartitionInventory = append(relation.PartitionInventory, pgdb.Partition{RelationOID: oid, ParentOID: relation.OID, Schema: "public", Name: name})
		appendNode.Children = append(appendNode.Children, &explain.PlanNode{NodeType: "Seq Scan", RelationOID: oid, Schema: "public", Relation: name, Alias: name})
	}
	ctx.Plan = &explain.NativePlan{Root: appendNode}
	return ctx
}

func partitionAccessIssues(ctx *AnalyzeContext) []*analysis.Issue {
	return (partitionKeyNotFilteredRule{}).Analyze(ctx)
}

func TestPartitionKeyNotFilteredRequiresInventoryMappingAndMissingKeyPredicate(t *testing.T) {
	ctx := partitionAccessContext(t, `SELECT id FROM events WHERE label = 'open'`, 4)
	issues := partitionAccessIssues(ctx)
	if len(issues) != 1 {
		t.Fatalf("positive issues=%#v", issues)
	}
	issue := issues[0]
	if issue.Rule != "PG.PARTITION_KEY_NOT_FILTERED" || issue.Source != analysis.IssueSourceCombined || issue.Category != "PERFORMANCE" ||
		issue.Type != "PARTITION_KEY_NOT_FILTERED" || issue.Severity != analysis.SeverityWarning || issue.Clause != "WHERE" ||
		issue.Schema != "public" || issue.Table != "events" || issue.Column != "created_at" || issue.Location == nil ||
		issue.Description.Text == "" || !strings.Contains(issue.Description.Text, "Runtime or generic-plan") || len(issue.Suggestions) != 0 {
		t.Fatalf("stable fields=%#v", issue)
	}

	filtered := partitionAccessContext(t, `SELECT id FROM events WHERE created_at >= DATE '2026-01-01'`, 4)
	if got := partitionAccessIssues(filtered); len(got) != 0 {
		t.Fatalf("partition-key filter issues=%#v", got)
	}
	pruned := partitionAccessContext(t, `SELECT id FROM events WHERE label = 'open'`, 4)
	pruned.Plan.Root.Children = pruned.Plan.Root.Children[:3]
	if got := partitionAccessIssues(pruned); len(got) != 0 {
		t.Fatalf("plan-time pruned issues=%#v", got)
	}
	removed := partitionAccessContext(t, `SELECT id FROM events WHERE label = 'open'`, 4)
	removed.Plan.Root.NativeAttrs = map[string]json.RawMessage{"Subplans Removed": json.RawMessage("1")}
	if got := partitionAccessIssues(removed); len(got) != 0 {
		t.Fatalf("initial pruning issues=%#v", got)
	}
}

func TestPartitionKeyNotFilteredStrategyAwarePredicateProof(t *testing.T) {
	for _, test := range []struct {
		name, sql, definition string
		want                  int
	}{
		{"range leading key", `SELECT id FROM events WHERE created_at >= DATE '2026-01-01'`, "RANGE (created_at, id)", 0},
		{"range suffix only", `SELECT id FROM events WHERE id = 7`, "RANGE (created_at, id)", 1},
		{"hash all equality keys", `SELECT id FROM events WHERE created_at = DATE '2026-01-01' AND id = 7`, "HASH (created_at, id)", 0},
		{"hash missing key", `SELECT id FROM events WHERE created_at = DATE '2026-01-01'`, "HASH (created_at, id)", 1},
		{"hash range is not equality", `SELECT id FROM events WHERE created_at > DATE '2026-01-01' AND id = 7`, "HASH (created_at, id)", 1},
		{"list direct key", `SELECT id FROM events WHERE id > 7`, "LIST (id)", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := partitionAccessContext(t, test.sql, 4)
			ctx.Relations[0].PartitionInventory[0].KeyDefinition = test.definition
			issues := partitionAccessIssues(ctx)
			if len(issues) != test.want {
				t.Fatalf("issues=%#v want=%d", issues, test.want)
			}
			if len(issues) > 0 && !strings.Contains(issues[0].Description.Text, "proved usable for pruning") {
				t.Fatalf("description=%q", issues[0].Description.Text)
			}
		})
	}
}

func TestPartitionKeyNotFilteredRuntimeAndUnknownEvidence(t *testing.T) {
	runtime := partitionAccessContext(t, `SELECT id FROM events WHERE label = 'open'`, 4)
	for _, scan := range runtime.Plan.Root.Children {
		scan.NativeAttrs = map[string]json.RawMessage{"Actual Loops": json.RawMessage("1")}
	}
	issues := partitionAccessIssues(runtime)
	if len(issues) != 1 || !strings.Contains(issues[0].Description.Text, "supplied runtime plan starts") || strings.Contains(issues[0].Description.Text, "generic-plan") {
		t.Fatalf("runtime issues=%#v", issues)
	}

	for _, test := range []struct {
		name   string
		mutate func(*AnalyzeContext)
	}{
		{"runtime pruned", func(c *AnalyzeContext) { c.Plan.Root.Children[0].NativeAttrs["Actual Loops"] = json.RawMessage("0") }},
		{"partial runtime", func(c *AnalyzeContext) { c.Plan.Root.Children[0].NativeAttrs = nil }},
		{"runtime only on append", func(c *AnalyzeContext) {
			for _, scan := range c.Plan.Root.Children {
				scan.NativeAttrs = nil
			}
			c.Plan.Root.NativeAttrs = map[string]json.RawMessage{"Actual Loops": json.RawMessage("1")}
		}},
		{"malformed runtime", func(c *AnalyzeContext) { c.Plan.Root.Children[0].NativeAttrs["Actual Loops"] = json.RawMessage(`"1"`) }},
		{"malformed removed", func(c *AnalyzeContext) {
			c.Plan.Root.NativeAttrs = map[string]json.RawMessage{"Subplans Removed": json.RawMessage(`"0"`)}
		}},
		{"null removed", func(c *AnalyzeContext) {
			c.Plan.Root.NativeAttrs = map[string]json.RawMessage{"Subplans Removed": json.RawMessage(` null `)}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := partitionAccessContext(t, `SELECT id FROM events WHERE label = 'open'`, 4)
			for _, scan := range ctx.Plan.Root.Children {
				scan.NativeAttrs = map[string]json.RawMessage{"Actual Loops": json.RawMessage("1")}
			}
			test.mutate(ctx)
			if got := partitionAccessIssues(ctx); len(got) != 0 {
				t.Fatalf("issues=%#v", got)
			}
		})
	}
}

func TestPartitionKeyNotFilteredConservativeCatalogAndPlanBoundaries(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*AnalyzeContext)
	}{
		{"ordinary table", func(c *AnalyzeContext) { c.Relations[0].Kind = "r" }},
		{"missing root key", func(c *AnalyzeContext) { c.Relations[0].PartitionInventory[0].KeyDefinition = "" }},
		{"expression key", func(c *AnalyzeContext) {
			c.Relations[0].PartitionInventory[0].KeyDefinition = "RANGE ((created_at::date))"
		}},
		{"one leaf", func(c *AnalyzeContext) {
			c.Relations[0].PartitionInventory = c.Relations[0].PartitionInventory[:2]
			c.Plan.Root.Children = c.Plan.Root.Children[:1]
		}},
		{"unknown child", func(c *AnalyzeContext) { c.Plan.Root.Children[0].RelationOID = 99 }},
		{"duplicate child", func(c *AnalyzeContext) { c.Plan.Root.Children[1].RelationOID = c.Plan.Root.Children[0].RelationOID }},
		{"unrelated scan", func(c *AnalyzeContext) {
			c.Plan.Root.Children = append(c.Plan.Root.Children, &explain.PlanNode{NodeType: "Seq Scan", RelationOID: 99, Schema: "public", Relation: "other"})
		}},
		{"missing bound", func(c *AnalyzeContext) { c.Bound = nil }},
		{"relation column aliases", func(c *AnalyzeContext) {
			aliased := partitionAccessContext(t, `SELECT e.id FROM events AS e(id, label, created_at) WHERE e.label = 'open'`, 4)
			for i, scan := range aliased.Plan.Root.Children {
				scan.Alias = "e_" + string(rune('1'+i))
			}
			c.Statement, c.Bound, c.Plan = aliased.Statement, aliased.Bound, aliased.Plan
		}},
		{"nested query block", func(c *AnalyzeContext) {
			nested := queryAccessContext(t, `SELECT id FROM events WHERE id IN (SELECT id FROM events)`)
			c.Statement, c.Bound = nested.Statement, nested.Bound
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := partitionAccessContext(t, `SELECT id FROM events WHERE label = 'open'`, 4)
			test.mutate(ctx)
			if got := partitionAccessIssues(ctx); len(got) != 0 {
				t.Fatalf("issues=%#v", got)
			}
		})
	}
}

func TestPartitionKeyNotFilteredAliasMappingCompositeKeyAndDedup(t *testing.T) {
	ctx := partitionAccessContext(t, `SELECT a.id FROM events a JOIN events b ON a.id = b.id WHERE a.label = 'open' AND b.created_at >= DATE '2026-01-01'`, 4)
	ctx.Relations[0].PartitionInventory[0].KeyDefinition = "RANGE (created_at, id)"
	aAppend := ctx.Plan.Root
	for i, scan := range aAppend.Children {
		scan.Alias = "a_" + string(rune('1'+i))
	}
	bAppend := &explain.PlanNode{NodeType: "Append"}
	for i, scan := range aAppend.Children {
		copy := *scan
		copy.Alias = "b_" + string(rune('1'+i))
		bAppend.Children = append(bAppend.Children, &copy)
	}
	ctx.Plan.Root = &explain.PlanNode{NodeType: "Nested Loop", Children: []*explain.PlanNode{aAppend, bAppend}}
	issues := partitionAccessIssues(ctx)
	if len(issues) != 1 || issues[0].Location.StartOffset != ctx.Bound.Relations[0].Reference.Location.StartOffset || issues[0].Column != "" {
		t.Fatalf("self-join/composite issues=%#v", issues)
	}

	registry := NewRegistry(append(QueryAccessRules(), partitionPruningIneffectiveRule{minimumPartitions: 2, minimumFraction: 0.8})...)
	plain := partitionAccessContext(t, `SELECT id FROM events WHERE label = 'open'`, 4)
	got := registry.Analyze(plain)
	var names []string
	for _, issue := range got {
		if strings.Contains(issue.Rule, "PARTITION") {
			names = append(names, issue.Rule)
		}
	}
	if !reflect.DeepEqual(names, []string{"PG.PARTITION_KEY_NOT_FILTERED"}) {
		t.Fatalf("partition dedup rules=%v all=%#v", names, got)
	}

	filtered := partitionAccessContext(t, `SELECT id FROM events WHERE created_at >= DATE '2026-01-01'`, 4)
	got = registry.Analyze(filtered)
	names = names[:0]
	for _, issue := range got {
		if strings.Contains(issue.Rule, "PARTITION") {
			names = append(names, issue.Rule)
		}
	}
	if !reflect.DeepEqual(names, []string{"PG.PARTITION_PRUNING_INEFFECTIVE"}) {
		t.Fatalf("broad partition rule was suppressed outside precise overlap: %v", names)
	}
}

func TestQueryAccessRulesRegistrationAndLanguages(t *testing.T) {
	rules := QueryAccessRules()
	if len(rules) != 2 || rules[0].Name() != "PG.FILTER_COLUMN_WITHOUT_USABLE_INDEX" || rules[1].Name() != "PG.PARTITION_KEY_NOT_FILTERED" {
		t.Fatalf("rules=%#v", rules)
	}
	for _, rule := range rules {
		if rule.Requirements() != RequiresBoth || len(rule.SubRules()) != 0 {
			t.Fatalf("rule=%s requirement=%s subrules=%v", rule.Name(), rule.Requirements(), rule.SubRules())
		}
	}
	registered := map[string]bool{}
	for _, rule := range NewDefaultRegistry().rules {
		registered[rule.Name()] = true
	}
	for _, name := range []string{"PG.FILTER_COLUMN_WITHOUT_USABLE_INDEX", "PG.PARTITION_KEY_NOT_FILTERED"} {
		if !registered[name] {
			t.Fatalf("default registry missing %s", name)
		}
	}
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	filter := queryAccessContext(t, `SELECT id FROM events WHERE id = 7`)
	filter.Plan = &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Seq Scan", RelationOID: 10, Schema: "public", Relation: "events", Alias: "events", PlanRows: 1, Conditions: []explain.Condition{{Kind: "Filter", Expression: "id = 7"}}}}
	filter.Catalog = catalog
	filter.Language = "en"
	en := filterAccessIssues(filter)
	filter.Language = "zh-CN"
	zh := filterAccessIssues(filter)
	if len(en) != 1 || len(zh) != 1 || en[0].Description.Text == zh[0].Description.Text || !strings.Contains(zh[0].Description.Text, "不生成 DDL") {
		t.Fatalf("localized filter en=%#v zh=%#v", en, zh)
	}

	partition := partitionAccessContext(t, `SELECT id FROM events WHERE label = 'open'`, 4)
	partition.Catalog = catalog
	partition.Language = "zh-CN"
	localized := partitionAccessIssues(partition)
	if len(localized) != 1 || !strings.Contains(localized[0].Description.Text, "通用计划裁剪") {
		t.Fatalf("localized partition=%#v", localized)
	}
}
