package cost

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func TestTopNIndexPatternKeepsFilterAndOrderAlternatives(t *testing.T) {
	pattern := IndexPattern{
		Equality:  []string{"tenant_id"},
		In:        []string{"status"},
		TopNOrder: []string{"created_at"},
		Required:  []string{"tenant_id", "created_at", "status"},
	}
	filterFirst := []string{"tenant_id", "status", "created_at"}
	orderFirst := []string{"tenant_id", "created_at", "status"}
	shapes := PatternIndexAlternatives(pattern, 3)
	for _, want := range [][]string{filterFirst, orderFirst} {
		if !slices.ContainsFunc(shapes, func(cols []string) bool { return slices.Equal(cols, want) }) {
			t.Errorf("missing shape %v in %v", want, shapes)
		}
	}
	withoutLimit := pattern
	withoutLimit.TopNOrder = nil
	for _, shapes := range [][][]string{PatternIndexAlternatives(withoutLimit, 3), PatternIndexAlternatives(pattern, 2)} {
		if slices.ContainsFunc(shapes, func(cols []string) bool { return slices.Equal(cols, orderFirst) }) {
			t.Errorf("ineligible or over-wide order-first key appeared in %v", shapes)
		}
	}
}

func TestFixedInOrderEvidenceDistinguishesNullAndParameters(t *testing.T) {
	info := &db.TableInfo{Meta: &db.TableMeta{Columns: []*db.TableColumnMeta{{Name: "age", NameL: "age", DataType: "int"}}}}
	for _, tc := range []struct {
		list  string
		fixed bool
	}{
		{"25, NULL", true},
		{"25, ?", false},
		{"25, (?)", false},
	} {
		t.Run(tc.list, func(t *testing.T) {
			stmt := testParseSQLToNode(t, "SELECT age FROM users WHERE age IN ("+tc.list+")").(*parser.SelectStmt)
			table := &explain.VirtualTable{WhereDNF: explain.ConvertToDNF(stmt.Where)}
			if got := fixedOrderColumns(table, info)["age"]; got != tc.fixed {
				t.Errorf("fixed order = %t, want %t", got, tc.fixed)
			}
		})
	}
}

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

func TestCorrelatedDriverPatternShapesAndMaxColumns(t *testing.T) {
	p := IndexPattern{
		Equality:        []string{"invoice_id", "tenant_id", "region_code"},
		CorrelatedLocal: []string{"tenant_id", "region_code"},
		CorrelatedKey:   []string{"invoice_id"},
		Required:        []string{"invoice_id", "tenant_id", "region_code", "shipment_code"},
	}
	shapes := PatternIndexAlternatives(p, 4)
	wantCovering := []string{"region_code", "tenant_id", "invoice_id", "shipment_code"}
	wantDriver := []string{"region_code", "tenant_id", "invoice_id"}
	if !slices.ContainsFunc(shapes, func(cols []string) bool { return slices.Equal(cols, wantCovering) }) {
		t.Fatalf("missing covering correlated driver shape %v in %v", wantCovering, shapes)
	}
	if !slices.ContainsFunc(shapes, func(cols []string) bool { return slices.Equal(cols, wantDriver) }) {
		t.Fatalf("missing correlated driver shape %v in %v", wantDriver, shapes)
	}

	// Tight maxColumns=3 keeps the 3-column driver shape without silently
	// truncating the 4-column covering shape, and maxColumns=2 rejects both.
	narrow3 := PatternIndexAlternatives(p, 3)
	if slices.ContainsFunc(narrow3, func(cols []string) bool { return slices.Equal(cols, wantCovering) }) {
		t.Fatalf("over-wide covering shape must not appear under maxColumns=3: %v", narrow3)
	}
	if !slices.ContainsFunc(narrow3, func(cols []string) bool { return slices.Equal(cols, wantDriver) }) {
		t.Fatalf("expected 3-column driver shape under maxColumns=3: %v", narrow3)
	}
	narrow2 := PatternIndexAlternatives(p, 2)
	for _, cols := range narrow2 {
		if len(cols) > 2 {
			t.Fatalf("shape exceeded maxColumns=2: %v", cols)
		}
		if slices.Equal(cols, []string{"region_code", "tenant_id"}) {
			t.Fatalf("must not silently truncate correlated driver to local prefix only: %v", narrow2)
		}
	}
}

func TestCorrelatedProbeKeyPatternShapes(t *testing.T) {
	shapes := PatternIndexAlternatives(IndexPattern{
		CorrelatedProbeKey: []string{"tenant_id", "customer_id"},
		In:                 []string{"status"},
		Range:              []string{"created_at"},
		Required:           []string{"tenant_id", "customer_id", "status", "created_at", "note"},
	}, 5)
	for _, want := range [][]string{
		{"customer_id", "tenant_id", "status", "created_at"},
		{"customer_id", "tenant_id", "status"},
	} {
		if !slices.ContainsFunc(shapes, func(cols []string) bool { return slices.Equal(cols, want) }) {
			t.Fatalf("missing forward probe shape %v in %v", want, shapes)
		}
	}
}
