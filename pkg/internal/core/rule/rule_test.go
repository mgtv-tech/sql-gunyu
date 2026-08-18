package rule

import (
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/internal/core/result"
)

type testRule struct {
	desc Descriptor
}

func (r testRule) Name() string {
	return r.desc.ID
}

func (r testRule) Descriptor() Descriptor {
	return r.desc
}

func (r testRule) Analyze(ctx Context) *RuleResult {
	return &RuleResult{
		Rule: r.desc.ID,
		Issues: []*result.Issue{{
			Type: r.desc.ID,
		}},
	}
}

func TestRegistrySelectorMatchesRequestScope(t *testing.T) {
	registry := NewRegistry(
		testRule{desc: Descriptor{
			ID:        "sql.select_star",
			Engine:    "sql",
			Phase:     "static",
			Requires:  []Capability{CapabilityFacts},
			DefaultOn: true,
		}},
		testRule{desc: Descriptor{
			ID:        "pg.seq_scan_large_table",
			Aliases:   []string{"seq_scan_large_table"},
			Engine:    "postgresql",
			Phase:     "plan",
			Requires:  []Capability{CapabilityPlan},
			DefaultOn: true,
		}},
	)

	ctx := Context{
		Engine: "postgresql",
		Capabilities: map[Capability]bool{
			CapabilityFacts: true,
			CapabilityPlan:  true,
		},
	}
	selected := registry.Match(Selector{
		Engines: []string{"postgresql", "sql"},
		Include: []string{"pg.seq_scan_large_table"},
	}, ctx)
	if len(selected) != 1 || selected[0].Name() != "pg.seq_scan_large_table" {
		t.Fatalf("unexpected selected rules: %#v", selected)
	}

	selected = registry.Match(Selector{
		Engines: []string{"postgresql", "sql"},
		Exclude: []string{"pg.*"},
	}, ctx)
	if len(selected) != 1 || selected[0].Name() != "sql.select_star" {
		t.Fatalf("unexpected selected rules after exclude: %#v", selected)
	}
}
