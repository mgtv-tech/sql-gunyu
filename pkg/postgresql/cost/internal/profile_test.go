package internal

import (
	"testing"

	pgprofile "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/profile"
)

func TestCostProfileHasExplicitPG16AndPG17Evidence(t *testing.T) {
	tests := []struct {
		profile  string
		major    int
		evidence string
	}{
		{profile: "postgresql/16/v1", major: 16, evidence: "postgresql16_hash_join.json"},
		{profile: "postgresql/17/v1", major: 17, evidence: "REL_17_10"},
	}
	for _, test := range tests {
		got, err := ProfileFor(test.profile)
		if err != nil {
			t.Fatal(err)
		}
		if got.Major != test.major || got.Revision != pgprofile.CostModelRevision || got.Evidence == "" || got.Evidence != test.evidence {
			t.Fatalf("profile %s=%#v", test.profile, got)
		}
	}
	if _, err := ProfileFor("postgresql/18/v1"); err == nil {
		t.Fatal("unsupported major silently selected a cost profile")
	}
}
