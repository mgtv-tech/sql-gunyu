package testkit

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func copyFixtureRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := filepath.WalkDir(Root(), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(Root(), path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.MkdirAll(filepath.Join(root, rel), 0755)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(root, rel), raw, 0644)
	}); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestCoverageRejectsLostAssetsAndMisleadingLabels(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Coverage, string)
	}{
		{"missing member in group", func(c *Coverage, root string) {
			ref := c.Cases["static.select_star.message"].Path
			var group ScenarioGroup
			if err := Read(root, ref, "scenarios", &group); err != nil {
				t.Fatal(err)
			}
			var kept []Scenario
			for _, s := range group.Cases {
				if s.ID != "static.select_star.message" {
					kept = append(kept, s)
				}
			}
			group.Cases = kept
			writeJSON(t, root, ref, group)
		}},
		{"missing scenario", func(c *Coverage, root string) {
			if err := os.Remove(filepath.Join(root, c.Cases["static.select_star.message"].Path)); err != nil {
				t.Fatal(err)
			}
		}},
		{"missing run", func(c *Coverage, _ string) {
			entry := c.Cases["static.select_star.message"]
			delete(entry.Runs, "static/english")
			c.Cases["static.select_star.message"] = entry
		}},
		{"wrong assertion identity", func(c *Coverage, _ string) {
			r := c.Rules["sql_style.select_star"]
			r.Evidence[0].Assertion = "missing"
			c.Rules["sql_style.select_star"] = r
		}},
		{"false negative label", func(c *Coverage, _ string) {
			r := c.Rules["sql_style.select_star"]
			r.Evidence[0].Dimension = "negative"
			c.Rules["sql_style.select_star"] = r
		}},
		{"hidden pending work", func(c *Coverage, _ string) {
			r := c.Rules["sql_style.select_star"]
			r.Pending = ""
			c.Rules["sql_style.select_star"] = r
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := copyFixtureRoot(t)
			var c Coverage
			if err := Read(root, "coverage/spike.json", "coverage", &c); err != nil {
				t.Fatal(err)
			}
			registered, err := admittedCodes(root, c)
			if err != nil {
				t.Fatal(err)
			}
			if err := ValidateCoverage(root, registered); err != nil {
				t.Fatal(err)
			}
			tc.mutate(&c, root)
			writeJSON(t, root, "coverage/spike.json", c)
			if err := ValidateCoverage(root, registered); err == nil {
				t.Fatal("misleading coverage accepted")
			}
		})
	}
}

// admittedCodes uses codes asserted by the manifest. mysqlfixture lint is the
// authority that those codes are reviewed optimizer issue types.
func admittedCodes(root string, manifest Coverage) (map[string][]string, error) {
	loaded := map[string]Scenario{}
	for _, suite := range []string{"static", "dynamic", "analyze", "live"} {
		cases, err := Load(root, suite, "")
		if err != nil {
			return nil, err
		}
		for _, s := range cases {
			loaded[s.ID] = s
		}
	}
	registered := map[string][]string{}
	for rule, entry := range manifest.Rules {
		seen := map[string]bool{}
		var codes []string
		for _, link := range entry.Evidence {
			s, ok := loaded[link.Case]
			if !ok {
				continue
			}
			for _, run := range s.Expectations[link.Suite] {
				if run.ID != link.Run {
					continue
				}
				for _, a := range run.Assertions {
					if a.ID == link.Assertion && a.Select["code"] != "" && !seen[a.Select["code"]] {
						seen[a.Select["code"]] = true
						codes = append(codes, a.Select["code"])
					}
				}
			}
		}
		registered[rule] = codes
	}
	return registered, nil
}
