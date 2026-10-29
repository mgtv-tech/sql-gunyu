package testdbversion

import "testing"

func TestParseNormalizesVendorVersions(t *testing.T) {
	tests := []struct {
		dialect Dialect
		raw     string
		want    string
	}{
		{MySQL, "8.0.45-0ubuntu0.24.04.1", "8.0.45"},
		{MySQL, "MySQL 8.4.3-commercial", "8.4.3"},
		{PostgreSQL, "17.10 (Debian 17.10-1)", "17.10"},
	}
	for _, test := range tests {
		got, err := Parse(test.dialect, test.raw)
		if err != nil {
			t.Fatalf("Parse(%s, %q): %v", test.dialect, test.raw, err)
		}
		if got.Canonical() != test.want {
			t.Fatalf("Parse(%s, %q)=%s, want %s", test.dialect, test.raw, got.Canonical(), test.want)
		}
	}
}

func TestConstraintBoundaries(t *testing.T) {
	rangeConstraint := Constraint{MinInclusive: "8.0.36", MaxExclusive: "8.4.0"}
	for _, test := range []struct {
		version string
		want    bool
	}{
		{"8.0.35", false},
		{"8.0.36", true},
		{"8.3.9", true},
		{"8.4.0", false},
	} {
		got, err := rangeConstraint.Match(MySQL, test.version)
		if err != nil {
			t.Fatal(err)
		}
		if got != test.want {
			t.Fatalf("version %s match=%t, want %t", test.version, got, test.want)
		}
	}
}

func TestSelectRequiresOneVersionExpectation(t *testing.T) {
	candidates := []Expectation[string]{
		{Versions: Constraint{Exact: "8.0.45"}, Value: "mysql-8.0"},
		{Versions: Constraint{MinInclusive: "8.4.0", MaxExclusive: "9.0.0"}, Value: "mysql-8.4"},
	}
	got, err := Select(MySQL, "8.4.3-commercial", candidates)
	if err != nil {
		t.Fatal(err)
	}
	if got != "mysql-8.4" {
		t.Fatalf("selected %q, want mysql-8.4", got)
	}
	if _, err := Select(MySQL, "8.0.44", candidates); err == nil {
		t.Fatal("version without an expectation was accepted")
	}
}

func TestSelectRejectsOverlappingExpectations(t *testing.T) {
	candidates := []Expectation[string]{
		{Versions: Constraint{MinInclusive: "17.0", MaxExclusive: "18.0"}, Value: "major"},
		{Versions: Constraint{Exact: "17.10"}, Value: "patch"},
	}
	if _, err := Select(PostgreSQL, "17.10", candidates); err == nil {
		t.Fatal("overlapping expectations were accepted")
	}
}
