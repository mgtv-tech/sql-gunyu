package explain

import (
	"encoding/json"
	"reflect"
	"testing"
)

// Reviewed synthetic PG plans preserve native operator/occurrence contracts.
// Native PG total/startup costs replace MySQL read/eval component fields; no
// MySQL-to-PG numeric cost equivalence or planner adoption is claimed.
func TestExplainNativeOperator(t *testing.T) {
	childEstimates := map[string]map[string]struct {
		cost float64
		rows int64
	}{
		"join":           {"0/0": {5, 5}, "0/1": {3, 2}},
		"derived":        {"0/0": {12, 100}},
		"aggregate":      {"0/0": {10, 100}},
		"order limit":    {"0/0": {30, 1000}},
		"distinct":       {"0/0": {16, 100}, "0/0/0": {10, 100}},
		"union branches": {"0/0": {10, 100}, "0/1": {10, 100}},
		"scalar subplan": {"0/0": {3, 1}, "0/0/0": {2, 10}},
		"bitmap union":   {"0/0": {4, 20}, "0/0/0": {2, 10}, "0/0/1": {2, 10}},
		"delete":         {"0/0": {3, 1}}, "update": {"0/0": {3, 1}}, "insert": {"0/0": {0.01, 1}},
	}
	for _, tc := range []struct {
		name, raw, root string
		cost            float64
		rows            int64
		access          []string
	}{
		{"seq scan", `{"Node Type":"Seq Scan","Schema":"public","Relation Name":"users","Alias":"users","Startup Cost":0,"Total Cost":12.5,"Plan Rows":100,"Filter":"(age > 25)"}`, "Seq Scan", 12.5, 100, []string{"public.users@users:Seq Scan:"}},
		{"index lookup", `{"Node Type":"Index Scan","Schema":"public","Relation Name":"users","Alias":"users","Index Name":"idx_age","Startup Cost":0.2,"Total Cost":3.5,"Plan Rows":10,"Index Cond":"(age = 25)"}`, "Index Scan", 3.5, 10, []string{"public.users@users:Index Scan:idx_age"}},
		{"join", `{"Node Type":"Nested Loop","Startup Cost":0,"Total Cost":20,"Plan Rows":10,"Plans":[{"Node Type":"Seq Scan","Schema":"public","Relation Name":"users","Alias":"u","Plan Rows":5,"Total Cost":5,"Parent Relationship":"Outer"},{"Node Type":"Index Scan","Schema":"public","Relation Name":"orders","Alias":"o","Index Name":"idx_user_id","Plan Rows":2,"Total Cost":3,"Parent Relationship":"Inner","Index Cond":"(user_id = u.id)"}]}`, "Nested Loop", 20, 10, []string{"public.users@u:Seq Scan:", "public.orders@o:Index Scan:idx_user_id"}},
		{"derived", `{"Node Type":"Subquery Scan","Alias":"active_users","Total Cost":14,"Plan Rows":20,"Filter":"(active_users.age < 50)","Plans":[{"Node Type":"Seq Scan","Schema":"public","Relation Name":"users","Alias":"users","Total Cost":12,"Plan Rows":100,"Filter":"(age > 30)"}]}`, "Subquery Scan", 14, 20, []string{"public.users@users:Seq Scan:"}},
		{"aggregate", `{"Node Type":"Aggregate","Strategy":"Hashed","Group Key":["city"],"Total Cost":15,"Plan Rows":5,"Filter":"(count(*) > 10)","Plans":[{"Node Type":"Seq Scan","Schema":"public","Relation Name":"users","Alias":"users","Plan Rows":100,"Total Cost":10}]}`, "Aggregate", 15, 5, []string{"public.users@users:Seq Scan:"}},
		{"order limit", `{"Node Type":"Limit","Total Cost":4,"Plan Rows":10,"Plans":[{"Node Type":"Index Scan","Scan Direction":"Backward","Schema":"public","Relation Name":"users","Alias":"users","Index Name":"idx_age","Total Cost":30,"Plan Rows":1000}]}`, "Limit", 4, 10, []string{"public.users@users:Index Scan:idx_age"}},
		{"distinct", `{"Node Type":"Unique","Total Cost":18,"Plan Rows":5,"Plans":[{"Node Type":"Sort","Sort Key":["city"],"Total Cost":16,"Plan Rows":100,"Plans":[{"Node Type":"Seq Scan","Schema":"public","Relation Name":"users","Alias":"users","Total Cost":10,"Plan Rows":100}]}]}`, "Unique", 18, 5, []string{"public.users@users:Seq Scan:"}},
		{"union branches", `{"Node Type":"Append","Total Cost":20,"Plan Rows":200,"Plans":[{"Node Type":"Seq Scan","Schema":"public","Relation Name":"users","Alias":"users","Total Cost":10,"Plan Rows":100},{"Node Type":"Seq Scan","Schema":"public","Relation Name":"users","Alias":"users_1","Total Cost":10,"Plan Rows":100}]}`, "Append", 20, 200, []string{"public.users@users:Seq Scan:", "public.users@users_1:Seq Scan:"}},
		{"scalar subplan", `{"Node Type":"Seq Scan","Schema":"public","Relation Name":"users","Alias":"u","Total Cost":40,"Plan Rows":100,"Plans":[{"Node Type":"Aggregate","Parent Relationship":"SubPlan","Subplan Name":"SubPlan 1","Total Cost":3,"Plan Rows":1,"Plans":[{"Node Type":"Index Scan","Schema":"public","Relation Name":"orders","Alias":"o","Index Name":"idx_user_id","Total Cost":2,"Plan Rows":10,"Index Cond":"(user_id = u.id)"}]}]}`, "Seq Scan", 40, 100, []string{"public.users@u:Seq Scan:", "public.orders@o:Index Scan:idx_user_id"}},
		{"bitmap union", `{"Node Type":"Bitmap Heap Scan","Schema":"public","Relation Name":"users","Alias":"users","Total Cost":9,"Plan Rows":20,"Recheck Cond":"((age = 25) OR (city = 'Beijing'::text))","Plans":[{"Node Type":"BitmapOr","Total Cost":4,"Plan Rows":20,"Plans":[{"Node Type":"Bitmap Index Scan","Index Name":"idx_age","Total Cost":2,"Plan Rows":10,"Index Cond":"(age = 25)"},{"Node Type":"Bitmap Index Scan","Index Name":"idx_city","Total Cost":2,"Plan Rows":10,"Index Cond":"(city = 'Beijing'::text)"}]}]}`, "Bitmap Heap Scan", 9, 20, []string{"public.users@users:Bitmap Heap Scan:"}},
		{"delete", `{"Node Type":"ModifyTable","Operation":"Delete","Schema":"public","Relation Name":"logs","Alias":"logs","Total Cost":3,"Plan Rows":0,"Plans":[{"Node Type":"Index Scan","Schema":"public","Relation Name":"logs","Alias":"logs","Index Name":"logs_pkey","Total Cost":3,"Plan Rows":1,"Index Cond":"(id = 999999999)"}]}`, "ModifyTable", 3, 0, []string{"public.logs@logs:ModifyTable:", "public.logs@logs:Index Scan:logs_pkey"}},
		{"update", `{"Node Type":"ModifyTable","Operation":"Update","Schema":"public","Relation Name":"users","Alias":"users","Total Cost":3,"Plan Rows":0,"Plans":[{"Node Type":"Index Scan","Schema":"public","Relation Name":"users","Alias":"users","Index Name":"users_pkey","Total Cost":3,"Plan Rows":1}]}`, "ModifyTable", 3, 0, []string{"public.users@users:ModifyTable:", "public.users@users:Index Scan:users_pkey"}},
		{"insert", `{"Node Type":"ModifyTable","Operation":"Insert","Schema":"public","Relation Name":"logs","Alias":"logs","Total Cost":0.01,"Plan Rows":0,"Plans":[{"Node Type":"Result","Total Cost":0.01,"Plan Rows":1}]}`, "ModifyTable", 0.01, 0, []string{"public.logs@logs:ModifyTable:"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, version := range []string{"16.6", "17.2"} {
				plan, err := Decode([]byte(`[{"Plan":`+tc.raw+`}]`), version)
				if err != nil {
					t.Fatal(err)
				}
				if plan.Root.NodeType != tc.root || plan.Root.TotalCost != tc.cost || plan.Root.PlanRows != tc.rows {
					t.Fatalf("native root changed=%+v", plan.Root)
				}
				var accesses []string
				var indexes []string
				var visit func(*PlanNode, string)
				visit = func(node *PlanNode, path string) {
					if node.Path != path || !node.Known {
						t.Fatalf("native tree path/type=%+v", node)
					}
					if want, ok := childEstimates[tc.name][path]; ok && (node.TotalCost != want.cost || node.PlanRows != want.rows) {
						t.Fatalf("child %s estimate cost=%g rows=%d want=%+v", path, node.TotalCost, node.PlanRows, want)
					}
					if node.Relation != "" {
						accesses = append(accesses, node.Schema+"."+node.Relation+"@"+node.Alias+":"+node.NodeType+":"+node.IndexName)
					}
					if node.IndexName != "" {
						indexes = append(indexes, node.IndexName)
					}
					for i, child := range node.Children {
						visit(child, path+"/"+string(rune('0'+i)))
					}
				}
				visit(plan.Root, "0")
				if !reflect.DeepEqual(accesses, tc.access) {
					t.Fatalf("native occurrences=%v want=%v", accesses, tc.access)
				}
				if tc.name == "bitmap union" && !reflect.DeepEqual(indexes, []string{"idx_age", "idx_city"}) {
					t.Fatalf("bitmap branches lost their separate indexes=%v", indexes)
				}
				summary := Summarize(plan)
				if summary.TotalCost == nil || *summary.TotalCost != tc.cost || summary.RootNodeType != tc.root || summary.EstimatedRows != tc.rows {
					t.Fatalf("public native summary=%+v", summary)
				}
			}
		})
	}
}

func TestExplainWildcardNativeDependencies(t *testing.T) {
	plan, err := Decode([]byte(`[{"Plan":{"Node Type":"Seq Scan","Schema":"public","Relation Name":"users","Alias":"u","Total Cost":10,"Plan Rows":100,"Output":["u.id","u.name","u.age","u.city","u.email"]}}]`), "17.2")
	if err != nil {
		t.Fatal(err)
	}
	var columns []string
	if err := json.Unmarshal(plan.Root.NativeAttrs["Output"], &columns); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(columns, []string{"u.id", "u.name", "u.age", "u.city", "u.email"}) {
		t.Fatalf("native wildcard columns=%v", columns)
	}
}
