package testkit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestStrictDecode(t *testing.T) {
	for _, raw := range []string{`{"schema_version":1,"schema_version":1}`, `{"input":{"sql":"a","sql":"b"}}`, `{"unknown":1}`, `{} {}`, `{"input":{"typo":1}}`} {
		var s Scenario
		if err := Decode([]byte(raw), &s); err == nil {
			t.Fatalf("invalid JSON accepted: %s", raw)
		}
	}
	var s Scenario
	if err := Decode([]byte(`{"input":{"sql":"SELECT 1"}}`), &s); err != nil {
		t.Fatal(err)
	}
}

func writeJSON(t *testing.T, root, path string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, raw, 0644); err != nil {
		t.Fatal(err)
	}
}

func staticCase(t *testing.T) Scenario {
	t.Helper()
	cases, err := Load(Root(), "static", "static.select_star.absent")
	if err != nil {
		t.Fatal(err)
	}
	return cases[0]
}

func TestLoaderRejectsMissingDuplicateAndEmptySelection(t *testing.T) {
	root := t.TempDir()
	if _, err := Load(root, "static", ""); err == nil {
		t.Fatal("missing fixture directory accepted")
	}
	s := staticCase(t)
	writeJSON(t, root, "scenarios/one.json", ScenarioGroup{SchemaVersion: 1, Cases: []Scenario{s}})
	if _, err := Load(root, "static", s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root, "static", "static.*"); err == nil {
		t.Fatal("CASE treated as a regular expression")
	}
	if _, err := Load(root, "analyze", ""); err == nil {
		t.Fatal("zero suite matches accepted")
	}
	writeJSON(t, root, "scenarios/two.json", ScenarioGroup{SchemaVersion: 1, Cases: []Scenario{s}})
	if _, err := Load(root, "static", ""); err == nil {
		t.Fatal("duplicate case accepted")
	}
}

func TestLoaderValidatesUnselectedCases(t *testing.T) {
	root := t.TempDir()
	s := staticCase(t)
	writeJSON(t, root, "scenarios/one.json", ScenarioGroup{SchemaVersion: 1, Cases: []Scenario{s}})
	bad := staticCase(t)
	bad.ID = "other"
	bad.Expectations = nil
	writeJSON(t, root, "scenarios/bad.json", ScenarioGroup{SchemaVersion: 1, Cases: []Scenario{bad}})
	if _, err := Load(root, "static", s.ID); err == nil {
		t.Fatal("invalid unselected fixture accepted")
	}
}

func TestReferenceOwnershipAndSymlinks(t *testing.T) {
	root := t.TempDir()
	writeJSON(t, root, "catalogs/good.json", Catalog{ID: "test"})
	for _, path := range []string{"../catalogs/good.json", "/tmp/test.json", "statistics/good.json", "catalogs/missing.json", "catalogs/../catalogs/good.json"} {
		var c Catalog
		if err := Read(root, path, "catalogs", &c); err == nil {
			t.Fatalf("invalid reference accepted: %s", path)
		}
	}
	if err := os.Symlink(filepath.Join(root, "catalogs/good.json"), filepath.Join(root, "catalogs/link.json")); err != nil {
		t.Fatal(err)
	}
	var c Catalog
	if err := Read(root, "catalogs/link.json", "catalogs", &c); err == nil {
		t.Fatal("symlink accepted")
	}
}

func TestInvalidScenarioContracts(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Scenario)
	}{
		{"unknown suite", func(s *Scenario) { s.Expectations["unknown"] = s.Expectations["static"] }},
		{"empty assertions", func(s *Scenario) { s.Expectations["static"][0].Assertions = nil }},
		{"missing error assertion", func(s *Scenario) { s.Expectations["static"][0].Assertions = s.Expectations["static"][0].Assertions[1:] }},
		{"duplicate assertion", func(s *Scenario) {
			r := &s.Expectations["static"][0]
			r.Assertions = append(r.Assertions, r.Assertions[0])
		}},
		{"duplicate run", func(s *Scenario) {
			s.Expectations["static"] = append(s.Expectations["static"], s.Expectations["static"][0])
		}},
		{"recorded evidence", func(s *Scenario) { s.Provenance.Kind = "recorded" }},
		{"missing connected evidence", func(s *Scenario) { s.Expectations["dynamic"] = s.Expectations["static"] }},
		{"metadata without catalog", func(s *Scenario) {
			s.Input.Execution = "metadata"
			s.Expectations["dynamic"] = s.Expectations["static"]
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := staticCase(t)
			tc.mutate(&s)
			if err := Validate(s); err == nil {
				t.Fatal("invalid scenario accepted")
			}
		})
	}
}

func TestSharedCatalogIsolationAndVariantIdentity(t *testing.T) {
	cases, err := Load(Root(), "dynamic", "metadata.projection.city")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range cases {
		t.Run(s.ID, func(t *testing.T) {
			t.Parallel()
			first, err := Resolve(Root(), s.Input)
			if err != nil {
				t.Fatal(err)
			}
			fingerprint := first.Fingerprint
			first.Catalog.Tables[0].Columns[0].Name = "mutated"
			first.Catalog.Tables[0].Indexes[0].Columns[0] = "mutated"
			*first.Statistics.Tables["fixture.users"].RowEstimate = 999
			again, err := Resolve(Root(), s.Input)
			if err != nil {
				t.Fatal(err)
			}
			if again.Catalog.Tables[0].Columns[0].Name != "id" || again.Catalog.Tables[0].Indexes[0].Columns[0] != "id" || *again.Statistics.Tables["fixture.users"].RowEstimate != 1000 || again.Fingerprint != fingerprint {
				t.Fatal("shared mutable evidence leaked")
			}
		})
	}
	base, _ := Resolve(Root(), cases[0].Input)
	variant, _ := Resolve(Root(), cases[1].Input)
	if len(base.Catalog.Tables[0].Indexes) != 1 || len(variant.Catalog.Tables[0].Indexes) != 2 || base.Fingerprint == variant.Fingerprint {
		t.Fatal("variant identity or materialization lost")
	}
}

func TestCatalogRejectsIncoherentInputs(t *testing.T) {
	cases, err := Load(Root(), "dynamic", "metadata.projection.primary")
	if err != nil {
		t.Fatal(err)
	}
	input := cases[0].Input
	original, err := Resolve(Root(), input)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		mutate func(*Catalog, *Statistics, *Input)
	}{
		{"unknown relation", func(c *Catalog, s *Statistics, i *Input) { i.Relations = []string{"fixture.missing"} }},
		{"version mismatch", func(c *Catalog, s *Statistics, i *Input) { i.Version = "8.0.44" }},
		{"catalog mismatch", func(c *Catalog, s *Statistics, i *Input) { s.CatalogID = "other" }},
		{"missing statistics", func(c *Catalog, s *Statistics, i *Input) { delete(s.Tables, "fixture.users") }},
		{"unknown nullability", func(c *Catalog, s *Statistics, i *Input) { c.Tables[0].Columns[0].Nullable = nil }},
		{"unknown uniqueness", func(c *Catalog, s *Statistics, i *Input) { c.Tables[0].Indexes[0].Unique = nil }},
		{"negative rows", func(c *Catalog, s *Statistics, i *Input) { *s.Tables["fixture.users"].RowEstimate = -1 }},
		{"unknown column", func(c *Catalog, s *Statistics, i *Input) { c.Tables[0].Indexes[0].Columns = []string{"missing"} }},
		{"duplicate index", func(c *Catalog, s *Statistics, i *Input) {
			c.Tables[0].Indexes = append(c.Tables[0].Indexes, c.Tables[0].Indexes[0])
		}},
		{"unsupported column type", func(c *Catalog, s *Statistics, i *Input) { c.Tables[0].Columns[0].Type = "blob" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(original)
			var d Dataset
			if err := json.Unmarshal(raw, &d); err != nil {
				t.Fatal(err)
			}
			i := input
			tc.mutate(&d.Catalog, &d.Statistics, &i)
			root := t.TempDir()
			writeJSON(t, root, input.CatalogRef, d.Catalog)
			writeJSON(t, root, input.StatisticsRef, d.Statistics)
			if _, err := Resolve(root, i); err == nil {
				t.Fatal("incoherent input accepted")
			}
		})
	}
	root := t.TempDir()
	writeJSON(t, root, input.CatalogRef, original.Catalog)
	writeJSON(t, root, input.StatisticsRef, original.Statistics)
	input.VariantRef = "variants/duplicate.json"
	writeJSON(t, root, input.VariantRef, Variant{SchemaVersion: 1, CatalogID: original.Catalog.ID, StatisticsID: original.Statistics.ID, Relation: "fixture.users", AddIndex: original.Catalog.Tables[0].Indexes[0]})
	if _, err := Resolve(root, input); err == nil {
		t.Fatal("conflicting variant accepted")
	}
}

func TestScenarioGroupsPreserveSelectionAndIsolation(t *testing.T) {
	root := t.TempDir()
	first := staticCase(t)
	second := staticCase(t)
	second.ID = "static.group.second"
	writeJSON(t, root, "scenarios/group.json", ScenarioGroup{SchemaVersion: 1, Cases: []Scenario{first, second}})
	got, err := Load(root, "static", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != second.ID || got[1].ID != first.ID {
		t.Fatalf("group discovery or stable ordering changed: %+v", got)
	}
	for _, s := range got {
		if s.Path != "scenarios/group.json" {
			t.Fatalf("missing group path: %s", s.Path)
		}
	}
	selected, err := Load(root, "static", first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(selected) != 1 || !reflect.DeepEqual(selected[0].Expectations, first.Expectations) {
		t.Fatal("group filtering changed runs or assertions")
	}
	got[0].Expectations["static"][0].Assertions[0].ID = "mutated"
	if got[1].Expectations["static"][0].Assertions[0].ID == "mutated" {
		t.Fatal("group cases share mutable assertions")
	}
	again, err := Load(root, "static", second.ID)
	if err != nil {
		t.Fatal(err)
	}
	if again[0].Expectations["static"][0].Assertions[0].ID == "mutated" {
		t.Fatal("group reload leaked state")
	}
}

func TestScenarioGroupsRejectInvalidMembers(t *testing.T) {
	for _, name := range []string{"empty", "version", "duplicate", "invalid unselected", "unknown field", "duplicate key", "trailing document"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			s := staticCase(t)
			group := ScenarioGroup{SchemaVersion: 1, Cases: []Scenario{s}}
			switch name {
			case "empty":
				group.Cases = nil
			case "version":
				group.SchemaVersion = 2
			case "duplicate":
				group.Cases = append(group.Cases, s)
			case "invalid unselected":
				bad := staticCase(t)
				bad.ID = "other"
				bad.Expectations = nil
				group.Cases = append(group.Cases, bad)
			}
			raw, err := json.Marshal(group)
			if err != nil {
				t.Fatal(err)
			}
			switch name {
			case "unknown field":
				raw = []byte(strings.Replace(string(raw), "{", "{\"unknown\":1,", 1))
			case "duplicate key":
				raw = []byte(strings.Replace(string(raw), "{", "{\"schema_version\":1,", 1))
			case "trailing document":
				raw = append(raw, []byte(" {}")...)
			}
			if err := os.MkdirAll(filepath.Join(root, "scenarios"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "scenarios/group.json"), raw, 0644); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(root, "static", s.ID); err == nil {
				t.Fatal("invalid group accepted")
			}
		})
	}
}

func TestLiveAssetsCannotCountAsOfflineAcceptance(t *testing.T) {
	live, err := Load(Root(), "live", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(live) != 142 {
		t.Fatalf("live assets = %d, want 142", len(live))
	}
	if err := Check(live[0], "dynamic", Run{}, Observation{}); err == nil {
		t.Fatal("live-only asset produced a vacuous offline pass")
	}
	for _, s := range live {
		if len(s.Expectations) != 0 || s.Input.Execution != "live" {
			t.Fatalf("live asset claims runs: %s", s.ID)
		}
	}
	if _, err := Load(Root(), "dynamic", "dynamic.live."); err == nil {
		t.Fatal("live assets selected as offline business tests")
	}
	for _, suite := range []string{"static", "dynamic", "analyze"} {
		cases, err := Load(Root(), suite, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range cases {
			if s.Input.Execution == "live" {
				t.Fatalf("live asset leaked into %s", suite)
			}
		}
	}
	for _, name := range []string{"offline expectation", "missing contract", "unknown contract field", "missing index target", "offline evidence"} {
		t.Run(name, func(t *testing.T) {
			s := live[0]
			switch name {
			case "offline expectation":
				s.Expectations = staticCase(t).Expectations
			case "missing contract":
				s.RetainedLiveContract = nil
			case "unknown contract field":
				s.RetainedLiveContract = json.RawMessage(`{"unknown":true}`)
			case "missing index target":
				var c LiveContract
				if err := Decode(s.RetainedLiveContract, &c); err != nil {
					t.Fatal(err)
				}
				c.ExpectedTable = ""
				s.RetainedLiveContract, _ = json.Marshal(c)
			case "offline evidence":
				s.Input.CatalogRef = "catalogs/commerce-v1.json"
			}
			if err := Validate(s); err == nil {
				t.Fatal("invalid live contract accepted")
			}
		})
	}
}
