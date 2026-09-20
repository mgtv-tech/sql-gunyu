// Package relation defines canonical MySQL physical-relation identities.
package relation

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

const maxIdentifierLength = 64

// ErrInvalidIdentifier reports an identifier that cannot be safely used as a
// MySQL database or table name.
var ErrInvalidIdentifier = errors.New("invalid MySQL identifier")

// Key is the canonical lookup identity of one physical MySQL relation.
type Key struct {
	Database string
	Table    string
}

// Empty reports whether the key does not identify a physical relation.
func (k Key) Empty() bool {
	return k.Database == "" || k.Table == ""
}

// Encode returns an unambiguous, stable representation suitable for cache
// keys. Length prefixes avoid collisions involving dots or other punctuation.
func (k Key) Encode() string {
	return strconv.Itoa(len(k.Database)) + ":" + k.Database + strconv.Itoa(len(k.Table)) + ":" + k.Table
}

// Identity carries canonical lookup identity and display-preserving names.
type Identity struct {
	Key             Key
	DisplayDatabase string
	DisplayTable    string
}

// CaseMode mirrors MySQL lower_case_table_names.
type CaseMode uint8

const (
	// CaseSensitive preserves identifier case in lookup keys.
	CaseSensitive CaseMode = iota
	// CaseLower stores and compares identifier lookup keys in lowercase.
	CaseLower
	// CaseInsensitive compares lowercase lookup keys while preserving display names.
	CaseInsensitive
)

// Canonicalizer applies one frozen lower_case_table_names mode.
type Canonicalizer struct {
	mode CaseMode
}

// NewCanonicalizer constructs a canonicalizer for lower_case_table_names 0, 1, or 2.
func NewCanonicalizer(mode int) (Canonicalizer, error) {
	if mode < int(CaseSensitive) || mode > int(CaseInsensitive) {
		return Canonicalizer{}, fmt.Errorf("lower_case_table_names=%d: %w", mode, ErrInvalidIdentifier)
	}
	return Canonicalizer{mode: CaseMode(mode)}, nil
}

// MustCanonicalizer constructs a canonicalizer and panics for an invalid mode.
func MustCanonicalizer(mode int) Canonicalizer {
	canonicalizer, err := NewCanonicalizer(mode)
	if err != nil {
		panic(err)
	}
	return canonicalizer
}

// Mode returns the frozen lower_case_table_names mode.
func (c Canonicalizer) Mode() CaseMode {
	return c.mode
}

// Identifier returns the canonical lookup form of an identifier.
func (c Canonicalizer) Identifier(name string) string {
	if c.mode == CaseLower || c.mode == CaseInsensitive {
		return strings.ToLower(name)
	}
	return name
}

// Key returns a canonical physical-relation lookup key.
func (c Canonicalizer) Key(database, table string) Key {
	return Key{Database: c.Identifier(database), Table: c.Identifier(table)}
}

// Identity returns canonical lookup identity while retaining display spelling.
func (c Canonicalizer) Identity(database, table string) Identity {
	return Identity{
		Key:             c.Key(database, table),
		DisplayDatabase: database,
		DisplayTable:    table,
	}
}

// ValidateIdentifier validates one non-empty MySQL database or table identifier.
func ValidateIdentifier(name string) error {
	if name == "" {
		return fmt.Errorf("identifier is empty: %w", ErrInvalidIdentifier)
	}
	if strings.IndexByte(name, 0) >= 0 {
		return fmt.Errorf("identifier contains NUL: %w", ErrInvalidIdentifier)
	}
	if utf8.RuneCountInString(name) > maxIdentifierLength {
		return fmt.Errorf("identifier exceeds %d characters: %w", maxIdentifierLength, ErrInvalidIdentifier)
	}
	return nil
}

// QuoteIdentifier validates and quotes one MySQL identifier.
func QuoteIdentifier(name string) (string, error) {
	if err := ValidateIdentifier(name); err != nil {
		return "", err
	}
	return "`" + strings.ReplaceAll(name, "`", "``") + "`", nil
}

// QuoteQualified validates and quotes a database-qualified table name.
func QuoteQualified(database, table string) (string, error) {
	quotedDatabase, err := QuoteIdentifier(database)
	if err != nil {
		return "", err
	}
	quotedTable, err := QuoteIdentifier(table)
	if err != nil {
		return "", err
	}
	return quotedDatabase + "." + quotedTable, nil
}
