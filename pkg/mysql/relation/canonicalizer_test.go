package relation

import (
	"testing"
)

func TestCanonicalizerMode0PreservesOriginalCaseAndDoesNotCollide(t *testing.T) {
	c := MustCanonicalizer(0)

	if got := c.Identifier("Foo"); got != "Foo" {
		t.Fatalf("Identifier(Foo) = %q, want Foo", got)
	}
	if got := c.Identifier("foo"); got != "foo" {
		t.Fatalf("Identifier(foo) = %q, want foo", got)
	}
	if c.Identifier("Foo") == c.Identifier("foo") {
		t.Fatal("mode 0 must not collapse Foo and foo")
	}

	foo := c.Key("Foo", "Users")
	bar := c.Key("foo", "Users")
	if foo == bar {
		t.Fatalf("mode 0 keys collided: %+v", foo)
	}
	if foo != (Key{Database: "Foo", Table: "Users"}) {
		t.Fatalf("mode 0 key = %+v, want {Foo Users}", foo)
	}

	id := c.Identity("Shop", "Order")
	if id.Key != (Key{Database: "Shop", Table: "Order"}) {
		t.Fatalf("mode 0 identity key = %+v", id.Key)
	}
	if id.DisplayDatabase != "Shop" || id.DisplayTable != "Order" {
		t.Fatalf("mode 0 display = {%q %q}, want {Shop Order}", id.DisplayDatabase, id.DisplayTable)
	}
}

func TestCanonicalizerMode1LowercasesLookupKeys(t *testing.T) {
	c := MustCanonicalizer(1)

	if got := c.Identifier("Foo"); got != "foo" {
		t.Fatalf("Identifier(Foo) = %q, want foo", got)
	}
	if c.Identifier("Foo") != c.Identifier("foo") {
		t.Fatal("mode 1 must treat Foo and foo as the same canonical identifier")
	}

	if got := c.Key("DB_A", "Users"); got != (Key{Database: "db_a", Table: "users"}) {
		t.Fatalf("mode 1 key = %+v, want {db_a users}", got)
	}
	if c.Key("DB_A", "Users") != c.Key("db_a", "users") {
		t.Fatal("mode 1 keys must match regardless of input case")
	}

	id := c.Identity("Shop", "Order")
	if id.Key != (Key{Database: "shop", Table: "order"}) {
		t.Fatalf("mode 1 identity key = %+v", id.Key)
	}
	if id.DisplayDatabase != "Shop" || id.DisplayTable != "Order" {
		t.Fatalf("mode 1 must keep original display names, got {%q %q}", id.DisplayDatabase, id.DisplayTable)
	}
}

func TestCanonicalizerMode2LowercasesKeyButPreservesDisplay(t *testing.T) {
	c := MustCanonicalizer(2)

	if got := c.Identifier("Foo"); got != "foo" {
		t.Fatalf("Identifier(Foo) = %q, want foo", got)
	}
	if c.Key("DB_A", "Users") != c.Key("db_a", "users") {
		t.Fatal("mode 2 lookup keys must be case-insensitive")
	}
	if got := c.Key("DB_A", "Users"); got != (Key{Database: "db_a", Table: "users"}) {
		t.Fatalf("mode 2 key = %+v, want {db_a users}", got)
	}

	id := c.Identity("Shop", "Order")
	if id.Key != (Key{Database: "shop", Table: "order"}) {
		t.Fatalf("mode 2 identity key = %+v", id.Key)
	}
	if id.DisplayDatabase != "Shop" || id.DisplayTable != "Order" {
		t.Fatalf("mode 2 must keep display names, got {%q %q}", id.DisplayDatabase, id.DisplayTable)
	}
}

func TestCanonicalizerUsesOriginalIdentifierNotPreLowercasedInput(t *testing.T) {
	c := MustCanonicalizer(0)
	original := "MyTable"
	alreadyLower := "mytable"
	if c.Identifier(original) == c.Identifier(alreadyLower) {
		t.Fatal("mode 0 must canonicalize the original identifier; pre-lowercased input is a different name")
	}

	mode2 := MustCanonicalizer(2)
	idFromOriginal := mode2.Identity("MyDB", original)
	if idFromOriginal.DisplayTable != original {
		t.Fatalf("mode 2 display table = %q, want original %q", idFromOriginal.DisplayTable, original)
	}
	if idFromOriginal.Key.Table != "mytable" {
		t.Fatalf("mode 2 key table = %q, want mytable", idFromOriginal.Key.Table)
	}
}

func TestRelationKeyIsStructuredMapKeyNotDottedString(t *testing.T) {
	c := MustCanonicalizer(1)
	values := map[Key]string{
		c.Key("db_a", "users"): "a",
		c.Key("db_b", "users"): "b",
	}
	if values[c.Key("DB_A", "USERS")] != "a" {
		t.Fatalf("mode 1 map lookup missed db_a.users: %#v", values)
	}
	if values[c.Key("db_b", "users")] != "b" {
		t.Fatalf("mode 1 map lookup missed db_b.users: %#v", values)
	}
	if _, ok := values[c.Key("db_a.users", "")]; ok {
		t.Fatal("dotted concatenation must not be treated as a relation key")
	}
}

func TestCanonicalizerKeepsUnresolvedDatabaseEmpty(t *testing.T) {
	for _, mode := range []int{0, 1, 2} {
		c := MustCanonicalizer(mode)
		id := c.Identity("", "Users")
		if id.Key.Database != "" || id.DisplayDatabase != "" {
			t.Fatalf("mode %d unresolved database leaked into identity: %+v", mode, id)
		}
		if id.Key.Table == "" || id.DisplayTable == "" {
			t.Fatalf("mode %d must still canonicalize the table, got %+v", mode, id)
		}
	}
}

func TestNewCanonicalizerRejectsUnknownLowerCaseTableNames(t *testing.T) {
	if _, err := NewCanonicalizer(3); err == nil {
		t.Fatal("NewCanonicalizer(3) = nil error, want invalid mode")
	}
}
