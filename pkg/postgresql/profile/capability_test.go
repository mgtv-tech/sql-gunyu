package profile

import (
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestMergeCapabilitiesUsesMostRestrictiveSourceAndStableOrder(t *testing.T) {
	profileSource := CapabilitySet{
		analysis.CapabilityJSONExplain:      capability(analysis.CapabilityJSONExplain, analysis.CapabilitySupported, ""),
		analysis.CapabilityParameterizedSQL: capability(analysis.CapabilityParameterizedSQL, analysis.CapabilityUnavailable, "profile does not support ParamRef"),
		analysis.CapabilityHypoPG:           capability(analysis.CapabilityHypoPG, analysis.CapabilitySupported, ""),
	}
	buildSource := CapabilitySet{
		analysis.CapabilityJSONExplain: capability(analysis.CapabilityJSONExplain, analysis.CapabilityDegraded, "decoder subset"),
	}
	runtimeSource := CapabilitySet{
		analysis.CapabilityHypoPG: capability(analysis.CapabilityHypoPG, analysis.CapabilityUnavailable, "extension missing"),
	}
	configSource := CapabilitySet{
		analysis.CapabilityHypoPG: capability(analysis.CapabilityHypoPG, analysis.CapabilityUnavailable, "disabled by configuration"),
	}

	got := MergeCapabilities(profileSource, buildSource, runtimeSource, configSource)
	want := []analysis.CapabilityStatus{
		{ID: analysis.CapabilityHypoPG, Status: analysis.CapabilityUnavailable, Reason: "disabled by configuration; extension missing"},
		{ID: analysis.CapabilityJSONExplain, Status: analysis.CapabilityDegraded, Reason: "decoder subset"},
		{ID: analysis.CapabilityParameterizedSQL, Status: analysis.CapabilityUnavailable, Reason: "profile does not support ParamRef"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected merged capabilities\nwant: %#v\ngot:  %#v", want, got)
	}
}

func TestMergeCapabilitiesDoesNotAliasInputs(t *testing.T) {
	source := CapabilitySet{
		analysis.CapabilityParser: capability(analysis.CapabilityParser, analysis.CapabilitySupported, ""),
	}
	got := MergeCapabilities(source)
	source[analysis.CapabilityParser] = capability(analysis.CapabilityParser, analysis.CapabilityUnavailable, "changed")
	if got[0].Status != analysis.CapabilitySupported {
		t.Fatalf("merged result aliases source: %#v", got)
	}
}

func capability(id analysis.CapabilityID, status analysis.CapabilitySupport, reason string) analysis.CapabilityStatus {
	return analysis.CapabilityStatus{ID: id, Status: status, Reason: reason}
}
