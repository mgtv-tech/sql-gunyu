package indexmatrix

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// ReviewPeer returns the opposite member of a core pair.
func ReviewPeer(s Scenario) Scenario {
	for _, peer := range reviewCases() {
		if peer.Review.Group == s.Review.Group && peer.Role != "boundary" && peer.ID != s.ID {
			return peer
		}
	}
	panic("no review peer for " + s.ID)
}

// LogReview checks and prints the synthetic facts and the minimal reproduction.
func LogReview(t *testing.T, s Scenario, pkg, entry string) ReviewFacts {
	t.Helper()
	f, err := CountReviewFacts(s)
	t.Logf("id=%s group=%s role=%s profile=%s catalog=%s control=%s changed_fields=%v visible=%s facts=%v baseline=%s keys=%v capability=%q prior=%s\nSQL=%s\nrepro: INDEX_CASE=%s GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local go test %s -run '^%s$' -count=1 -v",
		s.ID, s.Review.Group, s.Role, s.Profile, s.CatalogID(), s.Control, reviewChangedFields(s), Visible(s), f, s.Baseline, s.Keys,
		s.Review.Capability, s.Review.Prior, s.SQL, s.ID, pkg, entry)
	if s.Review.DeferredFix != "" {
		t.Logf("deferred_fix=%q", s.Review.DeferredFix)
	}
	if err != nil {
		t.Fatalf("data contract: %v", err)
	}
	return f
}

func reviewChangedFields(s Scenario) []string {
	if s.Role == "boundary" {
		return []string{"SQL"}
	}
	switch s.Review.Group {
	case "J01":
		return []string{"customers.region", "region margins"}
	case "J02":
		return []string{"order_items.sku_id", "SKU margins"}
	case "J03":
		return []string{"events.tenant_id,user_id,event_type", "event margins"}
	case "J08":
		return []string{"order_items.order_id", "order_id NDV"}
	case "SQ01":
		return []string{"customers.tenant_id", "tenant margins"}
	case "SQ02", "SQ04":
		return []string{"events.user_id", "user_id NULL count"}
	case "SQ03", "G03":
		return []string{"orders.customer_id", "customer_id margins"}
	case "G02":
		return []string{"orders.tenant_id", "tenant margins"}
	case "G07":
		return []string{"events.occurred_at", "time NDV"}
	case "P10":
		return []string{"orders.created_at", "time NDV"}
	case "J10", "SQ09", "G01", "G06":
		return []string{"existing indexes", "index prefix cardinalities"}
	case "P14", "P15", "P16":
		return []string{"physical attribute (independent oracle only)"}
	case "P17":
		return []string{"orders.created_date", "dependent existing index and statistics"}
	case "P18":
		return []string{"email charset, collation and octet length"}
	default:
		return []string{"SQL"}
	}
}

func validateReview(t *testing.T, prefix string, agentOnly bool) {
	t.Helper()
	pairs := map[string][]Scenario{}
	seen := map[string]bool{}
	for _, s := range reviewCases() {
		if seen[s.ID] || s.Profile == "" || s.Claim == "" || s.Control == "" || len(s.Keys) == 0 || s.Review.Prior == "" {
			t.Fatalf("invalid review registration: %+v", s)
		}
		seen[s.ID] = true
		if s.Role != "boundary" {
			pairs[s.Review.Group] = append(pairs[s.Review.Group], s)
		}
	}
	if len(pairs) != 52 {
		t.Fatalf("registered %d review groups, want 52", len(pairs))
	}
	for _, p := range pairs {
		if len(p) != 2 || p[0].ID != p[0].Review.Group+"-A" || p[1].ID != p[0].Review.Group+"-B" ||
			p[0].Agent != p[1].Agent || !reflect.DeepEqual(p[0].Keys, p[1].Keys) {
			t.Fatalf("unpaired review group: %+v", p)
		}
	}
	for _, s := range reviewCases() {
		if agentOnly && !s.Agent {
			continue
		}
		if !strings.HasPrefix(s.ID, prefix) && !strings.HasPrefix(s.Review.Group, prefix) && !strings.HasPrefix(prefix, s.Review.Group) {
			continue
		}
		t.Run("data/"+s.ID, func(t *testing.T) {
			LogReview(t, s, "./tests/mysql/indexmatrix", "TestIndexRecommendationMatrixData")
			validateReviewScenario(t, s)
			if !s.Review.Alternate && s.Role != "boundary" {
				peer := ReviewPeer(s)
				validateReviewPair(t, s, peer)
				if err := compareReviewFacts(s, peer); err != nil {
					t.Error(err)
				}
			}
		})
	}
	if t.Failed() {
		t.FailNow()
	}
}

func validateReviewScenario(t *testing.T, s Scenario) {
	t.Helper()
	stmt, err := parser.ParseOneStmt(s.SQL)
	if err != nil {
		t.Fatal(err)
	}
	switch parser.ConvertTiDBStmtToCustom(stmt).(type) {
	case *parser.SelectStmt, *parser.SetOprStmt:
	default:
		t.Fatalf("only a read-only SELECT or set expression is allowed: %T", stmt)
	}
	infos := Infos(s)
	provider := Provider{Tables: map[string]*db.TableInfo{}}
	for _, info := range infos {
		provider.Tables[info.Meta.Name] = info
		if info.Meta.Schema != Database || info.Meta.Engine != "InnoDB" ||
			info.Meta.Rows != info.Stats.TotalRows || info.Meta.Rows != info.PageConfig.TotalRows ||
			info.PageConfig.EstimatedPages != (info.Meta.Rows+info.PageConfig.RowsPerPage-1)/info.PageConfig.RowsPerPage ||
			info.Stats.TotalPages != info.PageConfig.EstimatedPages || info.Stats.Indexes[0].Columns[0].Name != "id" {
			t.Fatalf("inconsistent shared catalog snapshot: %+v", info.Meta)
		}
		var count int64
		ids := make([]bool, info.Meta.Rows+1)
		nulls := make([]int64, len(info.Columns))
		sets := make([]map[any]int64, len(info.Columns))
		for i := range sets {
			sets[i] = map[any]int64{}
		}
		reviewRows(s, info.Meta.Name, func(row []any) {
			count++
			if id := rowID(row); id <= 0 || id >= int64(len(ids)) || ids[id] {
				t.Fatalf("invalid or duplicate %s ID %d", info.Meta.Name, id)
			} else {
				ids[id] = true
			}
			if len(row) != len(info.Columns) {
				t.Fatalf("%s row has %d values, catalog has %d columns", info.Meta.Name, len(row), len(info.Columns))
			}
			for i, v := range row {
				if v == nil {
					if !info.Columns[i].Meta.IsNullable {
						t.Fatalf("%s.%s unexpectedly NULL", info.Meta.Name, info.Columns[i].Meta.Name)
					}
					nulls[i]++
				} else {
					if s.Review.Group == "P13" && info.Columns[i].Meta.Name == "email" {
						v = strings.ToLower(v.(string))
					}
					sets[i][v]++
				}
			}
		})
		if count != info.Meta.Rows {
			t.Fatalf("%s generated %d rows; metadata says %d", info.Meta.Name, count, info.Meta.Rows)
		}
		for i, c := range info.Columns {
			if c.Stats.DistinctCount != int64(len(sets[i])) || int64(c.Stats.NullCount) != nulls[i] {
				t.Errorf("%s.%s NDV/NULL mismatch: stats=%+v rows=%d nulls=%d", info.Meta.Name, c.Meta.Name, c.Stats, len(sets[i]), nulls[i])
			}
			if h := info.Stats.Histograms[c.Meta.Name]; h != nil {
				var cumulative int64
				used := map[any]bool{}
				for _, b := range h.Buckets {
					value := b.LowerBound
					if b.UpperBound != value || used[value] || sets[i][value] == 0 {
						t.Fatalf("%s.%s inconsistent singleton bucket: %+v", info.Meta.Name, c.Meta.Name, b)
					}
					used[value] = true
					cumulative += sets[i][value]
					if math.Abs(float64(cumulative)/float64(count-nulls[i])-b.Frequency) > 1e-12 {
						t.Errorf("%s.%s histogram mass disagrees with source values: %+v", info.Meta.Name, c.Meta.Name, b)
					}
				}
				if cumulative != count-nulls[i] {
					t.Errorf("%s.%s histogram does not cover all non-null values", info.Meta.Name, c.Meta.Name)
				}
			}
		}
		for _, idx := range info.Indexes {
			for _, c := range idx.Meta.Columns {
				if info.Meta.ColumnMap.Get(c.ColumnName) == nil {
					t.Errorf("%s index %s references absent column %s", info.Meta.Name, idx.Meta.Name, c.ColumnName)
				}
			}
		}
	}
	built, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(Database).WithColumnProvider(provider).
		BuildVirtualTable(parser.ConvertTiDBStmtToCustom(stmt))
	if err != nil {
		t.Fatalf("catalog binding: %v", err)
	}
	refs := map[string]bool{}
	for _, p := range built.AllPhysicalTables() {
		refs[p.RealName.L] = true
	}
	if len(refs) != len(s.Tables) {
		t.Fatalf("physical relations %v, expected %v", refs, s.Tables)
	}
	for _, name := range s.Tables {
		if !refs[name] {
			t.Errorf("physical relation %s was not bound", name)
		}
	}
	for _, k := range s.Keys {
		table := provider.Tables[k.Table]
		if table == nil || len(k.Columns) == 0 {
			t.Fatalf("invalid candidate table or columns: %s", k)
		}
		names := table.GetColumnNames()
		for _, c := range k.Columns {
			if !slices.Contains(names, c) {
				t.Errorf("candidate %s has no column %q", k, c)
			}
		}
	}
	if s.Review.Group == "P03" && (db.IndexDiveLimit(infos[0]) != 4 || len(infos[0].Stats.PageSamples) == 0) {
		t.Error("index dive threshold fixture lost the limit or page samples")
	}
}

func validateReviewPair(t *testing.T, a, b Scenario) {
	t.Helper()
	changed := map[string]bool{}
	namedChanges := reviewChangedFields(a)
	for _, tname := range a.Tables {
		if !slices.Contains(b.Tables, tname) {
			t.Fatalf("peer has no table %s", tname)
		}
		ta := slices.IndexFunc(tables, func(t table) bool { return t.name == tname })
		base := tables[ta]
		pa, pb := scenarioProfile(a).forReviewTable(base), scenarioProfile(b).forReviewTable(base)
		if pa == pb {
			continue
		}
		left, right := reviewTable(base, pa), reviewTable(base, pb)
		for i := int64(0); i < base.rows; i++ {
			l, r := synthRow(left, pa, i), synthRow(right, pb, i)
			for j := range min(len(l), len(r)) {
				if l[j] != r[j] {
					changed[tname+"."+base.columns[j].name] = true
				}
			}
		}
	}
	expected := strings.Split(namedChanges[0], ",")
	if len(expected) > 1 {
		table, _, _ := strings.Cut(expected[0], ".")
		for i := 1; i < len(expected); i++ {
			expected[i] = table + "." + expected[i]
		}
	}
	for c := range changed {
		if !slices.Contains(expected, c) {
			t.Errorf("unexpected row change %s", c)
		}
	}
	if strings.Contains(expected[0], ".") && a.Review.Group != "P17" {
		for _, c := range expected {
			if !changed[c] {
				t.Errorf("declared row change %s did not occur", c)
			}
		}
	}
	if slices.Equal(namedChanges, []string{"SQL"}) && a.SQL == b.SQL {
		t.Error("paired SQL does not vary its declared control")
	}
	if a.Review.Group == "P14" || a.Review.Group == "P15" || a.Review.Group == "P16" {
		for i, info := range Infos(a) {
			peer := Infos(b)[i]
			if a.SQL != b.SQL || !reflect.DeepEqual(info.Stats, peer.Stats) || !reflect.DeepEqual(info.Meta.Columns, peer.Meta.Columns) {
				t.Errorf("unrepresentable physical property changed the production input in %s", info.Meta.Name)
			}
		}
	}
	if a.Review.Group == "P18" {
		for i, s := range []Scenario{a, b} {
			m := Infos(s)[0].Meta.ColumnMap.Get("email")
			if m.CharacterMaximumLength != 1000 || m.CharacterOctetLength != []int64{1000, 4000}[i] {
				t.Errorf("key byte ceiling fixture disagrees with its charset: %+v", m)
			}
		}
	}
}

// compareReviewFacts checks relationships whose exact value is a property of
// the controlled generator rather than a required numerical model estimate.
func compareReviewFacts(a, b Scenario) error {
	af, err := CountReviewFacts(a)
	if err != nil {
		return err
	}
	bf, err := CountReviewFacts(b)
	if err != nil {
		return err
	}
	switch a.Review.Group {
	case "J02":
		if bf["output_rows"] <= af["output_rows"] || bf["matching_orders"] <= af["matching_orders"] {
			return fmt.Errorf("SKU profile did not change both join input and final rows: %v vs %v", af, bf)
		}
	case "J07":
		if af["first_order"] == bf["first_order"] {
			return fmt.Errorf("the two order owners did not produce distinct Top-N: %v vs %v", af, bf)
		}
	case "J10", "SQ10":
		if af["output_rows"] != bf["output_rows"] {
			return fmt.Errorf("paired design changed the independent result: %v vs %v", af, bf)
		}
	}
	return nil
}

// SelectReviewAccessCases returns the review cases with direct access-evidence
// assertions in the cost package.
func SelectReviewAccessCases(prefix string) []Scenario {
	return slices.DeleteFunc(ReviewCasesByPrefix(prefix), func(s Scenario) bool {
		return !slices.Contains([]string{"J09", "P03", "P10", "P13"}, s.Review.Group)
	})
}

// ReviewCasesByPrefix returns review scenarios whose IDs match the literal prefix.
func ReviewCasesByPrefix(prefix string) []Scenario {
	var selected []Scenario
	for _, s := range reviewCases() {
		if strings.HasPrefix(s.ID, prefix) {
			selected = append(selected, s)
		}
	}
	return selected
}
