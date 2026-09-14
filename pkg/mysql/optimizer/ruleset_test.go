package optimizer

import "testing"

func TestDefaultRuleCatalogSubRuleTags(t *testing.T) {
	c := DefaultRuleCatalog()
	got := map[string][]string{}
	for _, d := range c {
		got[d.Name] = d.Tags
	}
	checks := map[string][]string{
		"where_audit.no_where":      {"safety"},
		"where_audit.or_diff_table": {"index", "join"},
		"join.no_index":             {"join", "index", "plan"},
		"join_static.on_not_index":  {"join", "index"},
		"sql_style.forbid_func":     {"style", "safety"},
	}
	for name, want := range checks {
		if len(got[name]) != len(want) {
			t.Fatalf("%s tags=%v want %v", name, got[name], want)
		}
		for i := range want {
			if got[name][i] != want[i] {
				t.Fatalf("%s tags=%v want %v", name, got[name], want)
			}
		}
	}
}
