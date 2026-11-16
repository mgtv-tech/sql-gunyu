package analysis

import "testing"

func TestPredicateSourceValidation(t *testing.T) {
	valid := PredicateSource{QueryBlockID: "qb:0", Clause: "WHERE", Location: Location{StartOffset: 4, EndOffset: 8}}
	for _, tc := range []struct {
		name   string
		mutate func(*PredicateSource)
	}{
		{"missing query block", func(s *PredicateSource) { s.QueryBlockID = "" }},
		{"unknown clause", func(s *PredicateSource) { s.Clause = "PLAN" }},
		{"negative clause", func(s *PredicateSource) { s.ClauseOrdinal = -1 }},
		{"negative branch", func(s *PredicateSource) { s.BranchOrdinal = -1 }},
		{"empty location", func(s *PredicateSource) { s.Location.EndOffset = s.Location.StartOffset }},
		{"negative location", func(s *PredicateSource) { s.Location.StartOffset = -1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := &AnalyzeResult{Issues: []*Issue{{ID: "issue", Targets: []SQLTarget{{BindingStatus: BindingUnresolved, PredicateSources: []PredicateSource{valid}}}}}}
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			tc.mutate(&report.Issues[0].Targets[0].PredicateSources[0])
			if err := report.ValidateReferences(); err == nil {
				t.Fatal("invalid source accepted")
			}
		})
	}
	report := &AnalyzeResult{Issues: []*Issue{{ID: "issue", Targets: []SQLTarget{{BindingStatus: BindingUnresolved, PredicateSources: []PredicateSource{valid, valid}}}}}}
	if err := report.ValidateReferences(); err == nil {
		t.Fatal("duplicate source accepted")
	}
}
