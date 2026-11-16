package optimizer

import (
	"reflect"
	"sort"
	"testing"
)

func TestRuleCatalogTagsAndDependencies(t *testing.T) {
	catalog := DefaultRuleCatalog()
	byName := map[string]RuleDescriptor{}
	for i, d := range catalog {
		if i > 0 && catalog[i-1].Name >= d.Name {
			t.Fatal("catalog not strictly ordered")
		}
		byName[d.Name] = d
		if !sort.StringsAreSorted(d.Tags) {
			t.Fatalf("unstable tags=%+v", d)
		}
	}
	for name, want := range map[string][]string{
		"PG.NULL_COMPARISON":           {"safety", "static"},
		"PG.OR_DIFFERENT_RELATIONS":    {"index", "join", "static"},
		"PG.JOIN_COLUMN_WITHOUT_INDEX": {"dynamic", "index", "join", "plan"},
		"PG.JOIN_COLUMN_TYPE_MISMATCH": {"dynamic", "index", "join", "plan"},
		"PG.FORBIDDEN_FUNCTION":        {"safety", "static", "style"},
	} {
		if !reflect.DeepEqual(byName[name].Tags, want) {
			t.Fatalf("%s tags=%v want=%v", name, byName[name].Tags, want)
		}
	}
	for _, d := range catalog {
		if d.Parent != "" {
			parent, ok := byName[d.Parent]
			if !ok || d.Requires != parent.Requires || !reflect.DeepEqual(d.Tags, parent.Tags) {
				t.Fatalf("invalid subrule descriptor=%+v", d)
			}
		}
	}
	if byName["PG.PREDICATE_TYPE_MISMATCH"].Requires != RequiresMetadata || byName["PG.EXPLICIT_SORT"].Requires != RequiresExplain || byName["PG.SELECT_STAR"].Requires != RequiresAST {
		t.Fatal("real evidence requirements lost")
	}
	catalog[0].Tags[0] = "mutated"
	if DefaultRuleCatalog()[0].Tags[0] == "mutated" {
		t.Fatal("catalog tags shared with callers")
	}
}
