package internal

import "testing"

func TestBitmapAndOrAndIndexOnlyVisibilityBoundaries(t *testing.T) {
	settings := DefaultSettings()
	left := CostBitmapIndex(settings, BitmapIndexInput{Index: IndexStats{Pages: 100, Tuples: 10000, TreeHeight: 2}, RelationRows: 10000, Selectivity: 0.01, QualOperators: 1})
	right := CostBitmapIndex(settings, BitmapIndexInput{Index: IndexStats{Pages: 120, Tuples: 10000, TreeHeight: 2}, RelationRows: 10000, Selectivity: 0.02, QualOperators: 1})
	if left.Status != StatusEvaluable || right.Status != StatusEvaluable {
		t.Fatalf("bitmap index children left=%#v right=%#v", left, right)
	}
	and := CostBitmapAnd(settings, BitmapCombineInput{Children: []Estimate{left, right}, RelationRows: 10000, Selectivity: 0.002})
	or := CostBitmapOr(settings, BitmapCombineInput{Children: []Estimate{left, right}, RelationRows: 10000, Selectivity: 0.028})
	if and.Status != StatusEvaluable || and.Path != PathBitmapAnd || and.Rows != 20 || and.TotalCost <= left.TotalCost+right.TotalCost {
		t.Fatalf("bitmap AND=%#v", and)
	}
	if or.Status != StatusEvaluable || or.Path != PathBitmapOr || or.Rows != 280 || or.TotalCost <= left.TotalCost+right.TotalCost {
		t.Fatalf("bitmap OR=%#v", or)
	}

	base := BTreeIndexInput{
		Relation:    RelationStats{Pages: 1000, Tuples: 100000},
		Index:       IndexStats{Pages: 300, Tuples: 100000, TreeHeight: 2},
		Selectivity: 0.01, QualOperators: 1, IndexOnly: true,
	}
	none := base
	none.Relation.AllVisiblePages = 0
	partial := base
	partial.Relation.AllVisiblePages = 500
	all := base
	all.Relation.AllVisiblePages = 1000
	noneCost := CostBTreeIndex(settings, none)
	partialCost := CostBTreeIndex(settings, partial)
	allCost := CostBTreeIndex(settings, all)
	if noneCost.Status != StatusEvaluable || partialCost.Status != StatusEvaluable || allCost.Status != StatusEvaluable ||
		!(allCost.TotalCost < partialCost.TotalCost && partialCost.TotalCost < noneCost.TotalCost) ||
		noneCost.Rows != partialCost.Rows || partialCost.Rows != allCost.Rows {
		t.Fatalf("visibility costs none=%#v partial=%#v all=%#v", noneCost, partialCost, allCost)
	}
}

func TestBitmapCombinationPropagatesUnavailableAndRejectsLossyUnknowns(t *testing.T) {
	bad := NotEvaluable(PathBTreeIndexScan, StatusNotEvaluableStats, "index statistics unavailable")
	got := CostBitmapAnd(DefaultSettings(), BitmapCombineInput{
		Children:     []Estimate{{Path: PathBTreeIndexScan, Status: StatusEvaluable, TotalCost: 1, Rows: 10}, bad},
		RelationRows: 100, Selectivity: 0.1,
	})
	if got.Status != StatusNotEvaluableStats || got.Reason == "" {
		t.Fatalf("bitmap child status was not propagated: %#v", got)
	}
	lossy := CostBitmapOr(DefaultSettings(), BitmapCombineInput{
		Children:     []Estimate{{Path: PathBTreeIndexScan, Status: StatusEvaluable, TotalCost: 1, Rows: 10}},
		RelationRows: 100, Selectivity: 0.1, Lossy: true,
	})
	if lossy.Status != StatusNotEvaluableOperator || lossy.Reason == "" {
		t.Fatalf("lossy bitmap was presented as evaluable: %#v", lossy)
	}
}
