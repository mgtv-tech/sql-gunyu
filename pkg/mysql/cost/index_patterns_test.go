package cost

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestPatternBoundsAndInputIsolation(t *testing.T) {
	p := IndexPattern{Join: []string{"sku_id"}, Equality: []string{"qty"}, Range: []string{"price"}, Required: []string{"qty", "price", "sku_id"}}
	before := fmt.Sprintf("%v", p)
	result := PatternIndexAlternatives(p, 3)
	found := map[string]bool{}
	for _, cols := range result {
		key := strings.Join(cols, ",")
		if found[key] {
			t.Fatal("duplicate physical shape")
		}
		found[key] = true
	}
	for _, key := range []string{"sku_id", "qty,price", "sku_id,qty,price", "sku_id,price,qty", "qty,price,sku_id"} {
		if !found[key] {
			t.Fatalf("missing shape %s: %v", key, result)
		}
	}
	result[0][0] = "changed"
	if fmt.Sprintf("%v", p) != before {
		t.Fatal("output aliases caller input")
	}
	if got := PatternIndexAlternatives(p, 0); got != nil {
		t.Fatalf("zero width produced %v", got)
	}
	for _, cols := range PatternIndexAlternatives(p, 1) {
		if len(cols) != 1 {
			t.Fatal("column bound exceeded")
		}
	}
	wide := p
	wide.Range = []string{"r6", "r5", "r4", "r3", "r2", "r1"}
	limited := wide
	limited.Range = []string{"r1", "r2", "r3"}
	x := PatternIndexAlternatives(wide, 10)
	y := PatternIndexAlternatives(limited, 10)
	if len(x) > 16 || !reflect.DeepEqual(x, y) {
		t.Fatalf("range leaders or output are unbounded: %v", x)
	}
}
