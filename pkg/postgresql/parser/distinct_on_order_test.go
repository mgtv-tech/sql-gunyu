package parser

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseDistinctOnOrderFingerprintsMatchContract(t *testing.T) {
	sql := `SELECT DISTINCT ON (account_id) account_id, created_at FROM events ORDER BY account_id DESC, created_at`
	statement, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	clause := mustDistinctOnClause(t, statement)
	if clause.QueryBlockID != 0 || !clause.DistinctOn || !clause.HasOrderBy {
		t.Fatalf("clause=%#v", clause)
	}
	if !reflect.DeepEqual(clause.DistinctOnFingerprints, []string{"account_id"}) {
		t.Fatalf("distinct on fingerprints=%#v", clause.DistinctOnFingerprints)
	}
	if !reflect.DeepEqual(clause.OrderByFingerprints, []string{"account_id", "created_at"}) {
		t.Fatalf("order fingerprints=%#v", clause.OrderByFingerprints)
	}
	assertCollapsedFingerprints(t, clause)
}

func TestParseDistinctOnFingerprintsFoldIdentifiersAndCollapseWhitespace(t *testing.T) {
	sql := `SELECT DISTINCT ON ( Account_Id  ,  lower(  email  ) ) Account_Id, email
FROM events
ORDER BY account_id ASC NULLS LAST, lower(email)`
	statement, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	clause := mustDistinctOnClause(t, statement)
	if !reflect.DeepEqual(clause.DistinctOnFingerprints, []string{"account_id", "lower(email)"}) {
		t.Fatalf("folded distinct on=%#v", clause.DistinctOnFingerprints)
	}
	if !reflect.DeepEqual(clause.OrderByFingerprints, []string{"account_id", "lower(email)"}) {
		t.Fatalf("folded order=%#v", clause.OrderByFingerprints)
	}
	assertCollapsedFingerprints(t, clause)
}

func TestParseDistinctOnFingerprintsPreserveQuotedIdentifiers(t *testing.T) {
	sql := `SELECT DISTINCT ON ("AccountId") "AccountId" FROM events ORDER BY "AccountId" DESC NULLS FIRST`
	statement, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	clause := mustDistinctOnClause(t, statement)
	if !reflect.DeepEqual(clause.DistinctOnFingerprints, []string{`"AccountId"`}) {
		t.Fatalf("quoted distinct on=%#v", clause.DistinctOnFingerprints)
	}
	if !reflect.DeepEqual(clause.OrderByFingerprints, []string{`"AccountId"`}) {
		t.Fatalf("quoted order=%#v", clause.OrderByFingerprints)
	}
	assertCollapsedFingerprints(t, clause)
}

func TestParseDistinctOnFingerprintsExcludeDirection(t *testing.T) {
	sql := `SELECT DISTINCT ON (account_id) account_id FROM events ORDER BY account_id DESC NULLS LAST`
	statement, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	clause := mustDistinctOnClause(t, statement)
	if !reflect.DeepEqual(clause.OrderByFingerprints, []string{"account_id"}) {
		t.Fatalf("order fingerprints=%#v", clause.OrderByFingerprints)
	}
	assertCollapsedFingerprints(t, clause)
}

func TestParseDistinctOnWithoutOrderLeavesOrderFingerprintsEmpty(t *testing.T) {
	sql := `SELECT DISTINCT ON (account_id) account_id FROM events`
	statement, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	clause := mustDistinctOnClause(t, statement)
	if !clause.DistinctOn || clause.HasOrderBy || len(clause.OrderByFingerprints) != 0 {
		t.Fatalf("without order=%#v", clause)
	}
	if !reflect.DeepEqual(clause.DistinctOnFingerprints, []string{"account_id"}) {
		t.Fatalf("distinct on fingerprints=%#v", clause.DistinctOnFingerprints)
	}
}

func TestParseDistinctOnFingerprintsBelongToOwningQueryBlock(t *testing.T) {
	sql := `SELECT s.account_id FROM (
		SELECT DISTINCT ON (account_id) account_id, created_at FROM events ORDER BY created_at, account_id
	) s`
	statement, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	clause := mustDistinctOnClause(t, statement)
	if clause.QueryBlockID == 0 {
		t.Fatalf("DISTINCT ON must stay on the derived query block: %#v blocks=%#v", clause, statement.QueryBlocks)
	}
	if !reflect.DeepEqual(clause.DistinctOnFingerprints, []string{"account_id"}) {
		t.Fatalf("inner distinct on=%#v", clause.DistinctOnFingerprints)
	}
	if !reflect.DeepEqual(clause.OrderByFingerprints, []string{"created_at", "account_id"}) {
		t.Fatalf("inner order=%#v", clause.OrderByFingerprints)
	}
	for _, block := range statement.QueryBlocks {
		if block.ID == clause.QueryBlockID && block.Origin == QueryBlockRoot {
			t.Fatalf("derived DISTINCT ON attached to root: %#v", block)
		}
	}
}

func TestParseDistinctOnQualifiedColumnFingerprints(t *testing.T) {
	sql := `SELECT DISTINCT ON (e.account_id) e.account_id FROM events e ORDER BY e.account_id, e.created_at`
	statement, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	clause := mustDistinctOnClause(t, statement)
	if !reflect.DeepEqual(clause.DistinctOnFingerprints, []string{"e.account_id"}) {
		t.Fatalf("qualified distinct on=%#v", clause.DistinctOnFingerprints)
	}
	if !reflect.DeepEqual(clause.OrderByFingerprints, []string{"e.account_id", "e.created_at"}) {
		t.Fatalf("qualified order=%#v", clause.OrderByFingerprints)
	}
}

func TestParseDistinctOnFingerprintsAreDeterministic(t *testing.T) {
	sql := `SELECT DISTINCT ON (account_id, created_at) account_id, created_at FROM events ORDER BY account_id, created_at DESC`
	first, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(mustDistinctOnClause(t, first), mustDistinctOnClause(t, second)) {
		t.Fatalf("unstable fingerprints first=%#v second=%#v", first.SelectClauses, second.SelectClauses)
	}
}

func TestParsePlainDistinctHasNoDistinctOnFingerprints(t *testing.T) {
	statement, err := Parse(`SELECT DISTINCT account_id FROM events ORDER BY account_id`)
	if err != nil {
		t.Fatal(err)
	}
	if len(statement.SelectClauses) != 1 {
		t.Fatalf("clauses=%#v", statement.SelectClauses)
	}
	clause := statement.SelectClauses[0]
	if clause.DistinctOn || len(clause.DistinctOnFingerprints) != 0 {
		t.Fatalf("plain DISTINCT must not populate DISTINCT ON fingerprints: %#v", clause)
	}
}

func mustDistinctOnClause(t *testing.T, statement *Statement) SelectClause {
	t.Helper()
	for _, clause := range statement.SelectClauses {
		if clause.DistinctOn {
			return clause
		}
	}
	t.Fatalf("missing DISTINCT ON clause: %#v", statement.SelectClauses)
	return SelectClause{}
}

func assertCollapsedFingerprints(t *testing.T, clause SelectClause) {
	t.Helper()
	for _, fingerprint := range append(append([]string{}, clause.DistinctOnFingerprints...), clause.OrderByFingerprints...) {
		if fingerprint != strings.TrimSpace(fingerprint) || strings.Contains(fingerprint, "  ") {
			t.Fatalf("fingerprint not collapsed: %q", fingerprint)
		}
		upper := strings.ToUpper(" " + fingerprint + " ")
		if strings.Contains(upper, " DESC ") || strings.Contains(upper, " ASC ") || strings.Contains(upper, " NULLS ") {
			t.Fatalf("direction leaked into fingerprint: %q", fingerprint)
		}
	}
}
