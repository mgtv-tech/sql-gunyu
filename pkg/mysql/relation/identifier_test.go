package relation

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateIdentifierAcceptsMySQLNames(t *testing.T) {
	for _, name := range []string{"users", "DB_A", "Order", strings.Repeat("a", 64), "a`b", "select"} {
		if err := ValidateIdentifier(name); err != nil {
			t.Fatalf("ValidateIdentifier(%q) = %v, want nil", name, err)
		}
	}
}

func TestValidateIdentifierRejectsEmptyNULAndOverlongNames(t *testing.T) {
	tests := []struct {
		name  string
		value string
	}{
		{name: "empty", value: ""},
		{name: "nul", value: "bad\x00name"},
		{name: "too long", value: strings.Repeat("x", 65)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateIdentifier(test.value)
			if err == nil {
				t.Fatalf("ValidateIdentifier(%q) = nil, want error", test.value)
			}
			if !errors.Is(err, ErrInvalidIdentifier) {
				t.Fatalf("ValidateIdentifier(%q) = %v, want ErrInvalidIdentifier", test.value, err)
			}
		})
	}
}

func TestQuoteIdentifierUsesMySQLBackticks(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{in: "users", want: "`users`"},
		{in: "User", want: "`User`"},
		{in: "select", want: "`select`"},
		{in: "a`b", want: "`a``b`"},
		{in: "db-a", want: "`db-a`"},
	}
	for _, test := range tests {
		t.Run(test.in, func(t *testing.T) {
			got, err := QuoteIdentifier(test.in)
			if err != nil {
				t.Fatalf("QuoteIdentifier(%q) error = %v", test.in, err)
			}
			if got != test.want {
				t.Fatalf("QuoteIdentifier(%q) = %q, want %q", test.in, got, test.want)
			}
		})
	}
}

func TestQuoteQualifiedJoinsDatabaseAndTable(t *testing.T) {
	got, err := QuoteQualified("db_a", "users")
	if err != nil {
		t.Fatalf("QuoteQualified error = %v", err)
	}
	if got != "`db_a`.`users`" {
		t.Fatalf("QuoteQualified = %q, want `db_a`.`users`", got)
	}

	got, err = QuoteQualified("db-a", "we`ird")
	if err != nil {
		t.Fatalf("QuoteQualified escaped error = %v", err)
	}
	if got != "`db-a`.`we``ird`" {
		t.Fatalf("QuoteQualified escaped = %q", got)
	}
}

func TestQuoteIdentifierRejectsInvalidNames(t *testing.T) {
	if _, err := QuoteIdentifier(""); !errors.Is(err, ErrInvalidIdentifier) {
		t.Fatalf("QuoteIdentifier empty = %v", err)
	}
	if _, err := QuoteQualified("db_a", "bad\x00"); !errors.Is(err, ErrInvalidIdentifier) {
		t.Fatalf("QuoteQualified NUL = %v", err)
	}
}
