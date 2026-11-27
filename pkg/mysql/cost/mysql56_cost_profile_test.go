package cost

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

func TestNewCostModelMySQL56UsesLabeled57Constants(t *testing.T) {
	version56 := util.ParseVersion("5.6.23")
	version57 := util.ParseVersion("5.7.44")
	version80 := util.ParseVersion("8.0.36")

	model56 := newCostModel(&version56)
	model57 := newCostModel(&version57)
	model80 := newCostModel(&version80)

	if model56.RowEvaluateCost != 0.2 || model56.KeyCompareCost != 0.1 || model56.DiskTempTableCreateCost != 40 || model56.DiskTempTableRowCost != 1 {
		t.Fatalf("mysql 5.6 constants = %+v", model56)
	}
	if model56.RowEvaluateCost != model57.RowEvaluateCost || model56.KeyCompareCost != model57.KeyCompareCost {
		t.Fatalf("5.6/5.7 constants diverged: %+v vs %+v", model56, model57)
	}
	if model56.Profile != InternalCostProfileMySQL56 {
		t.Fatalf("profile = %q", model56.Profile)
	}
	if model57.Profile != "" || model80.Profile != "" {
		t.Fatalf("non-5.6 profiles = %q %q", model57.Profile, model80.Profile)
	}
	if model80.RowEvaluateCost != 0.1 || model80.KeyCompareCost != 0.05 {
		t.Fatalf("mysql 8.0 constants changed: %+v", model80)
	}
}

func TestMatchCompositeIndexUsesMySQL56IndexDiveLimit(t *testing.T) {
	index := &db.VirtualIndex{TableL: "orders", Name: "idx_status", ColumnsL: []string{"status"}}
	nine := inValues(9)
	ten := inValues(10)
	limited := &db.TableInfo{Stats: &db.TableStats{EqRangeIndexDiveLimit: db.EqRangeIndexDiveLimit56}}
	unspecified := &db.TableInfo{}

	if got := matchCompositeIndexForConjunct(inConjunct(nine), index, limited); got.MatchedPrefixLen != 1 {
		t.Fatalf("9 values prefix = %d, want 1", got.MatchedPrefixLen)
	}
	if got := matchCompositeIndexForConjunct(inConjunct(ten), index, limited); got.MatchedPrefixLen != 0 || got.RangeColumn != "status" {
		t.Fatalf("10 values match = %+v, want range fallback below the 5.6 limit", got)
	}
	if got := matchCompositeIndexForConjunct(inConjunct(ten), index, unspecified); got.MatchedPrefixLen != 1 {
		t.Fatalf("unspecified version prefix = %d, want the 200 default to still dive", got.MatchedPrefixLen)
	}
}

func inValues(count int) []any {
	values := make([]any, count)
	for i := range values {
		values[i] = i
	}
	return values
}

func inConjunct(values []any) *explain.Conjunct {
	return &explain.Conjunct{
		OpConditions: collections.NewSliceFromData([]*explain.OpCondition{{
			ColumnL: "status", TableL: "orders", RealTableL: "orders",
			Code: explain.OpConditionCodeIn, Value: values,
		}}),
	}
}
