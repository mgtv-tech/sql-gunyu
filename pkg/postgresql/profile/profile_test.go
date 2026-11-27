package profile

import (
	"errors"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestForServerVersionNumBoundaries(t *testing.T) {
	tests := []struct {
		version   int
		wantID    string
		wantMajor int
		wantErr   bool
	}{
		{version: 159999, wantErr: true},
		{version: 160000, wantID: "postgresql/16/v1", wantMajor: 16},
		{version: 169999, wantID: "postgresql/16/v1", wantMajor: 16},
		{version: 170000, wantID: "postgresql/17/v1", wantMajor: 17},
		{version: 179999, wantID: "postgresql/17/v1", wantMajor: 17},
		{version: 180000, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(versionName(tt.version), func(t *testing.T) {
			got, err := ForServerVersionNum(tt.version)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ForServerVersionNum(%d) succeeded: %#v", tt.version, got)
				}
				var unsupported *UnsupportedVersionError
				if !errors.As(err, &unsupported) || unsupported.VersionNum != tt.version {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ForServerVersionNum(%d): %v", tt.version, err)
			}
			if got.ID != tt.wantID || got.Major != tt.wantMajor {
				t.Fatalf("got %#v", got)
			}
			if got.Reference != (tt.wantMajor == 17) {
				t.Fatalf("reference=%v for major %d", got.Reference, got.Major)
			}
			public := got.Public()
			if public.ID != got.ID || public.Major != got.Major {
				t.Fatalf("public profile mismatch: %#v", public)
			}
			if public.CostModelRevision != "" {
				t.Fatalf("unexpected PostgreSQL cost model revision %q", public.CostModelRevision)
			}
		})
	}
}

func TestProfileCapabilitiesAreCopied(t *testing.T) {
	profile, err := ForServerVersionNum(170000)
	if err != nil {
		t.Fatal(err)
	}
	first := profile.Capabilities()
	first[analysis.CapabilityParser] = analysis.CapabilityStatus{
		ID: analysis.CapabilityParser, Status: analysis.CapabilityUnavailable,
	}
	second := profile.Capabilities()
	if got := second[analysis.CapabilityParser].Status; got != analysis.CapabilitySupported {
		t.Fatalf("profile capability mutated through returned map: %s", got)
	}
}

func versionName(version int) string {
	const digits = "0123456789"
	if version == 0 {
		return "0"
	}
	var buffer [20]byte
	i := len(buffer)
	for version > 0 {
		i--
		buffer[i] = digits[version%10]
		version /= 10
	}
	return string(buffer[i:])
}
