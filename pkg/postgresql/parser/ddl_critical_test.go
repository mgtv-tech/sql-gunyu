package parser

import (
	"errors"
	"strings"
	"testing"
)

func TestParseDDLDropDatabaseUsesNativeDropdbStmt(t *testing.T) {
	for _, tc := range []struct {
		name, sql, database string
		missingOK           bool
	}{
		{name: "plain", sql: `DROP DATABASE appdb`, database: "appdb"},
		{name: "if exists quoted", sql: `DROP DATABASE IF EXISTS "AppDB"`, database: "AppDB", missingOK: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := ParseDDL(tc.sql)
			if err != nil {
				t.Fatalf("ParseDDL: %v", err)
			}
			if statement.Kind != DDLDropDatabase || statement.SQL != tc.sql || statement.Cascade || statement.MissingOK != tc.missingOK {
				t.Fatalf("statement=%#v", statement)
			}
			if len(statement.Relations) != 0 {
				t.Fatalf("DROP DATABASE must not expose table relations for catalog enumeration: %#v", statement.Relations)
			}
			if len(statement.Commands) != 0 || len(statement.Objects) != 1 || statement.Objects[0].Value != tc.database {
				t.Fatalf("objects=%#v", statement.Objects)
			}
			if strings.Contains(tc.sql, `"`) && !statement.Objects[0].Quoted {
				t.Fatalf("quoted database name lost: %#v", statement.Objects[0])
			}
			assertHonestDDLLocation(t, tc.sql, statement.Location, tc.database)
			if statement.Location.Line < 1 || statement.Location.Column < 1 {
				t.Fatalf("display coordinates=%#v", statement.Location)
			}
		})
	}
}

func TestParseDDLDropNotNullIsDropConstraint(t *testing.T) {
	sql := `ALTER TABLE accounts ALTER COLUMN email DROP NOT NULL`
	statement, err := ParseDDL(sql)
	if err != nil {
		t.Fatal(err)
	}
	if statement.Kind != DDLAlterTable || len(statement.Relations) != 1 || statement.Relations[0].Name.Value != "accounts" {
		t.Fatalf("alter target=%#v", statement)
	}
	if len(statement.Commands) != 1 {
		t.Fatalf("commands=%#v", statement.Commands)
	}
	command := statement.Commands[0]
	if command.Kind != DDLDropConstraint || command.Column.Value != "email" || command.Constraint.Value != "" {
		t.Fatalf("DROP NOT NULL must be DROP_CONSTRAINT with the column, not a constraint name: %#v", command)
	}
	assertHonestDDLLocation(t, sql, command.Location, "email")
}

func TestParseDDLRejectsAlterViewAndNoncriticalRoots(t *testing.T) {
	for _, sql := range []string{
		`ALTER VIEW reports ALTER COLUMN total SET DEFAULT 0`,
		`ALTER VIEW reports RENAME TO report_rows`,
		`ALTER TABLE accounts ADD COLUMN email text`,
		`ALTER TABLE accounts RENAME COLUMN email TO addr`,
		`ALTER TABLE accounts ALTER COLUMN email SET NOT NULL`,
		`DROP INDEX accounts_email_idx`,
		`CREATE TABLE accounts(id int)`,
		`SELECT 1`,
		`DELETE FROM accounts`,
		`VACUUM accounts`,
	} {
		t.Run(sql, func(t *testing.T) {
			_, err := ParseDDL(sql)
			var unsupported *UnsupportedStatementError
			if !errors.As(err, &unsupported) || unsupported.NodeType == "" {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

func TestParseDDLDropTableQuotedNamesAndByteLocations(t *testing.T) {
	sql := `DROP TABLE IF EXISTS "My Table", public."Odd.Name"`
	statement, err := ParseDDL(sql)
	if err != nil {
		t.Fatal(err)
	}
	if statement.Kind != DDLDropTable || !statement.MissingOK || statement.Cascade || len(statement.Relations) != 2 {
		t.Fatalf("statement=%#v", statement)
	}
	first, second := statement.Relations[0], statement.Relations[1]
	if first.Name.Value != "My Table" || !first.Name.Quoted || first.Schema.Value != "" {
		t.Fatalf("first relation=%#v", first)
	}
	if second.Schema.Value != "public" || second.Name.Value != "Odd.Name" || !second.Name.Quoted {
		t.Fatalf("second relation=%#v", second)
	}
	if first.QueryBlockID != 0 || second.QueryBlockID != 0 {
		t.Fatalf("DDL objects must stay on root query block: %#v", statement.Relations)
	}
	assertHonestDDLLocation(t, sql, first.Location, `"My Table"`)
	assertHonestDDLLocation(t, sql, second.Location, `"Odd.Name"`)
	if first.Location.StartOffset == second.Location.StartOffset && first.Location.EndOffset == second.Location.EndOffset && first.Location.EndOffset-first.Location.StartOffset != len(sql) {
		t.Fatal("distinct quoted tables share a non-fallback location")
	}
}

func TestParseDDLAlterKeepsCriticalCommandsAndSkipsUnknown(t *testing.T) {
	sql := `ALTER TABLE accounts DROP COLUMN IF EXISTS email, ADD COLUMN extra text, ALTER COLUMN amount TYPE numeric(10,2) USING amount::numeric, DROP CONSTRAINT accounts_amount_check`
	statement, err := ParseDDL(sql)
	if err != nil {
		t.Fatal(err)
	}
	if statement.Kind != DDLAlterTable || len(statement.Commands) != 3 {
		t.Fatalf("commands=%#v", statement.Commands)
	}
	dropColumn, alterType, dropConstraint := statement.Commands[0], statement.Commands[1], statement.Commands[2]
	if dropColumn.Kind != DDLDropColumn || dropColumn.Column.Value != "email" || !dropColumn.MissingOK {
		t.Fatalf("drop column=%#v", dropColumn)
	}
	if alterType.Kind != DDLAlterColumnType || alterType.Column.Value != "amount" || !alterType.HasUsing || !alterType.HasTypeModifier || !strings.Contains(alterType.NewType, "numeric") {
		t.Fatalf("alter type=%#v", alterType)
	}
	if dropConstraint.Kind != DDLDropConstraint || dropConstraint.Constraint.Value != "accounts_amount_check" {
		t.Fatalf("drop constraint=%#v", dropConstraint)
	}
	assertHonestDDLLocation(t, sql, dropColumn.Location, "email")
	assertHonestDDLLocation(t, sql, alterType.Location, "amount")
	assertHonestDDLLocation(t, sql, dropConstraint.Location, "accounts_amount_check")
}

func TestParseDDLTruncateAndSingleTableDrop(t *testing.T) {
	truncate, err := ParseDDL(`TRUNCATE ONLY public.accounts, staging RESTART IDENTITY CASCADE`)
	if err != nil {
		t.Fatal(err)
	}
	if truncate.Kind != DDLTruncate || !truncate.Cascade || len(truncate.Relations) != 2 || truncate.Relations[0].Name.Value != "accounts" || truncate.Relations[1].Name.Value != "staging" {
		t.Fatalf("truncate=%#v", truncate)
	}
	assertHonestDDLLocation(t, truncate.SQL, truncate.Location, "TRUNCATE")

	drop, err := ParseDDL(`DROP TABLE IF EXISTS accounts CASCADE`)
	if err != nil {
		t.Fatal(err)
	}
	if drop.Kind != DDLDropTable || !drop.MissingOK || !drop.Cascade || len(drop.Relations) != 1 || drop.Relations[0].Name.Value != "accounts" {
		t.Fatalf("drop=%#v", drop)
	}
}

func TestParseKeepsQueryContractForDestructiveDDL(t *testing.T) {
	_, err := Parse(`DROP TABLE accounts`)
	var unsupported *UnsupportedStatementError
	if !errors.As(err, &unsupported) {
		t.Fatalf("Parse must keep rejecting DDL: %v", err)
	}
}

func TestParseDDLRejectsMultipleStatementsAndParameters(t *testing.T) {
	_, err := ParseDDL(`DROP TABLE accounts; DROP TABLE staging`)
	var multiple *MultipleStatementsError
	if !errors.As(err, &multiple) || multiple.Count != 2 {
		t.Fatalf("err=%v", err)
	}
	_, err = ParseDDL(`ALTER TABLE accounts DROP COLUMN email WHERE id = $1`)
	if err == nil {
		t.Fatal("expected parameter or syntax rejection")
	}
}

func assertHonestDDLLocation(t *testing.T, sql string, location Location, token string) {
	t.Helper()
	if location.StartOffset < 0 || location.EndOffset > len(sql) || location.EndOffset <= location.StartOffset {
		t.Fatalf("invalid location %#v sql=%q", location, sql)
	}
	span := sql[location.StartOffset:location.EndOffset]
	wholeStatement := location.StartOffset == 0 && location.EndOffset == len(sql)
	if !wholeStatement && token != "" && !strings.Contains(span, token) {
		t.Fatalf("location span %q is neither the whole statement nor a recovered span containing %q", span, token)
	}
}

func TestParseDDLQuotedAlterColumnTypeCanonicalName(t *testing.T) {
	statement, err := ParseDDL(`ALTER TABLE accounts ALTER COLUMN amount TYPE "App"."Qty"`)
	if err != nil {
		t.Fatal(err)
	}
	if len(statement.Commands) != 1 || statement.Commands[0].Kind != DDLAlterColumnType {
		t.Fatalf("commands=%#v", statement.Commands)
	}
	if statement.Commands[0].NewType != `"App"."Qty"` {
		t.Fatalf("canonical type=%q", statement.Commands[0].NewType)
	}
}

func TestParseDDLThreePartCatalogNames(t *testing.T) {
	for _, sql := range []string{
		`ALTER TABLE extra.public.accounts DROP COLUMN email`,
		`DROP TABLE extra.public.accounts`,
		`TRUNCATE extra.public.accounts`,
	} {
		t.Run(sql, func(t *testing.T) {
			statement, err := ParseDDL(sql)
			if err != nil {
				var unsupported *UnsupportedStatementError
				if !errors.As(err, &unsupported) || unsupported.NodeType == "" {
					t.Fatalf("three-part catalog names must be rejected or isolated, err=%v", err)
				}
				return
			}
			if len(statement.Relations) != 1 {
				t.Fatalf("relations=%#v", statement.Relations)
			}
			rel := statement.Relations[0]
			if rel.Name.Value != "accounts" || rel.Schema.Value == "extra" || (rel.Catalog.Value != "" && rel.Catalog.Value != "extra") {
				t.Fatalf("catalog name must not be used as schema: %#v", rel)
			}
		})
	}
}

func TestParseDDLUsingAndDropColumnSameNameLocations(t *testing.T) {
	sql := `ALTER TABLE accounts ALTER COLUMN amount TYPE integer USING amount::integer, DROP COLUMN amount`
	statement, err := ParseDDL(sql)
	if err != nil {
		t.Fatal(err)
	}
	if len(statement.Commands) != 2 {
		t.Fatalf("commands=%#v", statement.Commands)
	}
	alterType, drop := statement.Commands[0], statement.Commands[1]
	if alterType.Kind != DDLAlterColumnType || !alterType.HasUsing || alterType.Column.Value != "amount" {
		t.Fatalf("alter type=%#v", alterType)
	}
	if drop.Kind != DDLDropColumn || drop.Column.Value != "amount" {
		t.Fatalf("drop=%#v", drop)
	}
	if alterType.Location.EndOffset > drop.Location.StartOffset {
		t.Fatalf("USING command scope overlaps DROP COLUMN: type=%#v drop=%#v", alterType.Location, drop.Location)
	}
	typeSpan := sql[alterType.Location.StartOffset:alterType.Location.EndOffset]
	dropSpan := sql[drop.Location.StartOffset:drop.Location.EndOffset]
	if strings.Contains(strings.ToUpper(typeSpan), "DROP COLUMN") {
		t.Fatalf("USING/type location captured later DROP COLUMN: %q", typeSpan)
	}
	if !strings.Contains(strings.ToUpper(dropSpan), "DROP COLUMN") && !strings.Contains(dropSpan, "amount") {
		t.Fatalf("DROP COLUMN location=%q", dropSpan)
	}
}
