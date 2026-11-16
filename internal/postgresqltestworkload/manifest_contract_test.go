package postgresqltestworkload

import (
	"reflect"
	"strings"
	"testing"
)

func TestManifestStrictDecode(t *testing.T) {
	for _, tc := range []struct{ name, input string }{
		{"trailing document", validManifest + "\n---\nversion: 1\ncases: []\n"},
		{"empty", ""},
		{"empty cases", "version: 1\ncases: []\n"},
		{"nested unknown", strings.Replace(validManifest, "recommendation: ACTION", "recommendation: ACTION\n      typo: true", 1)},
		{"nested duplicate", strings.Replace(validManifest, "title: Equality", "title: duplicate\n    title: Equality", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Load(strings.NewReader(tc.input)); err == nil {
				t.Fatal("malformed/incomplete manifest accepted")
			}
		})
	}
}

func TestManifestReloadIsolation(t *testing.T) {
	first, err := Load(strings.NewReader(validManifest))
	if err != nil {
		t.Fatal(err)
	}
	again, err := Load(strings.NewReader(validManifest))
	if err != nil {
		t.Fatal(err)
	}
	original := again.Cases[0].CandidateIndexes[0].Fingerprint()
	first.Cases[0].Tags = append(first.Cases[0].Tags, "mutated")
	first.Cases[0].CandidateIndexes[0].Keys[0].Column = "mutated"
	first.Cases[0].CandidateIndexes[0].Include[0] = "mutated"
	first.Cases[0].Profiles[0] = "mutated"
	third, err := Load(strings.NewReader(validManifest))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again, third) || again.Cases[0].CandidateIndexes[0].Fingerprint() != original {
		t.Fatal("independent parsed cases share mutable evidence")
	}
	if first.Cases[0].CandidateIndexes[0].Fingerprint() == original {
		t.Fatal("changed index shape retained evidence identity")
	}
}
