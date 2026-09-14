package parser

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestParseDDLAcceptsCriticalGovernanceRoots(t *testing.T) {
	tests := []struct {
		name string
		sql  string
		kind DDLKind
	}{
		{name: "copy from file", sql: `COPY accounts FROM '/tmp/accounts.csv'`, kind: DDLCopy},
		{name: "copy to file", sql: `COPY public.accounts TO '/tmp/out.csv'`, kind: DDLCopy},
		{name: "copy program", sql: `COPY accounts FROM PROGRAM 'rm -rf /tmp/secret'`, kind: DDLCopy},
		{name: "copy stdin", sql: `COPY accounts FROM STDIN`, kind: DDLCopy},
		{name: "copy stdout", sql: `COPY accounts TO STDOUT`, kind: DDLCopy},
		{name: "vacuum full relation", sql: `VACUUM FULL accounts`, kind: DDLVacuum},
		{name: "vacuum full parenthesized", sql: `VACUUM (FULL) accounts`, kind: DDLVacuum},
		{name: "vacuum full all tables", sql: `VACUUM FULL`, kind: DDLVacuum},
		{name: "create index", sql: `CREATE INDEX ON accounts (email)`, kind: DDLCreateIndex},
		{name: "create unique index concurrently", sql: `CREATE UNIQUE INDEX CONCURRENTLY accounts_email_idx ON accounts (email)`, kind: DDLCreateIndex},
		{name: "refresh matview concurrently", sql: `REFRESH MATERIALIZED VIEW CONCURRENTLY reports`, kind: DDLRefreshMatView},
		{name: "create unlogged table", sql: `CREATE UNLOGGED TABLE cache (id int)`, kind: DDLCreateTable},
		{name: "create unlogged if not exists", sql: `CREATE UNLOGGED TABLE IF NOT EXISTS cache (id int)`, kind: DDLCreateTable},
		{name: "create function", sql: `CREATE FUNCTION unsafe_fn() RETURNS integer LANGUAGE sql SECURITY DEFINER AS $$SELECT 1$$`, kind: DDLCreateFunction},
		{name: "create procedure", sql: `CREATE PROCEDURE unsafe_proc() LANGUAGE sql SECURITY DEFINER AS $$SELECT 1$$`, kind: DDLCreateFunction},
		{name: "create extension", sql: `CREATE EXTENSION hstore`, kind: DDLCreateExtension},
		{name: "alter set logged", sql: `ALTER TABLE accounts SET LOGGED`, kind: DDLAlterTable},
		{name: "alter set unlogged", sql: `ALTER TABLE accounts SET UNLOGGED`, kind: DDLAlterTable},
		{name: "add primary key", sql: `ALTER TABLE accounts ADD PRIMARY KEY (id)`, kind: DDLAlterTable},
		{name: "add unique constraint", sql: `ALTER TABLE accounts ADD UNIQUE (email)`, kind: DDLAlterTable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := ParseDDL(tc.sql)
			if err != nil {
				t.Fatalf("ParseDDL: %v", err)
			}
			if statement.Kind != tc.kind || statement.SQL != tc.sql {
				t.Fatalf("statement=%#v want kind=%s", statement, tc.kind)
			}
			if statement.Location.Line < 1 || statement.Location.Column < 1 {
				t.Fatalf("display coordinates=%#v", statement.Location)
			}
		})
	}
}

func TestParseDDLCopyFlagsDistinguishFileProgramAndStdio(t *testing.T) {
	fileSQL := `COPY accounts FROM '/tmp/accounts.csv'`
	fileStmt, err := ParseDDL(fileSQL)
	if err != nil {
		t.Fatal(err)
	}
	if fileStmt.Kind != DDLCopy || fileStmt.CopyProgram || fileStmt.CopyStdIO || fileStmt.VacuumFull {
		t.Fatalf("file copy flags=%#v", fileStmt)
	}
	if len(fileStmt.Relations) != 1 || fileStmt.Relations[0].Name.Value != "accounts" {
		t.Fatalf("copy relation=%#v", fileStmt.Relations)
	}
	assertHonestDDLLocation(t, fileSQL, fileStmt.Location, "COPY")
	assertHonestDDLLocation(t, fileSQL, fileStmt.Relations[0].Location, "accounts")

	programSQL := `COPY accounts FROM PROGRAM 'cat /etc/passwd'`
	programStmt, err := ParseDDL(programSQL)
	if err != nil {
		t.Fatal(err)
	}
	if !programStmt.CopyProgram || programStmt.CopyStdIO {
		t.Fatalf("program flags=%#v", programStmt)
	}

	for _, sql := range []string{`COPY accounts FROM STDIN`, `COPY accounts TO STDOUT`} {
		t.Run(sql, func(t *testing.T) {
			statement, err := ParseDDL(sql)
			if err != nil {
				t.Fatal(err)
			}
			if statement.Kind != DDLCopy || !statement.CopyStdIO || statement.CopyProgram {
				t.Fatalf("stdio flags=%#v", statement)
			}
		})
	}
}

func TestParseDDLVacuumFullFlagAndQuotedTarget(t *testing.T) {
	sql := `VACUUM FULL "My Schema"."Odd.Name"`
	statement, err := ParseDDL(sql)
	if err != nil {
		t.Fatal(err)
	}
	if statement.Kind != DDLVacuum || !statement.VacuumFull {
		t.Fatalf("vacuum=%#v", statement)
	}
	if len(statement.Relations) != 1 {
		t.Fatalf("relations=%#v", statement.Relations)
	}
	rel := statement.Relations[0]
	if rel.Schema.Value != "My Schema" || !rel.Schema.Quoted || rel.Name.Value != "Odd.Name" || !rel.Name.Quoted {
		t.Fatalf("quoted vacuum target=%#v", rel)
	}
	assertHonestDDLLocation(t, sql, rel.Location, `"Odd.Name"`)
}

func TestParseDDLCreateIndexFlagsColumnsMethodAndVolatility(t *testing.T) {
	plain, err := ParseDDL(`CREATE INDEX ON accounts (email, id)`)
	if err != nil {
		t.Fatal(err)
	}
	if plain.Kind != DDLCreateIndex || plain.Concurrent || plain.Unique || plain.Primary || plain.IndexHasExpression || plain.IndexAccessMethod != "" {
		t.Fatalf("plain index=%#v", plain)
	}
	if !identifiersEqual(plain.IndexColumns, []Identifier{{Value: "email"}, {Value: "id"}}) {
		t.Fatalf("index columns=%#v", plain.IndexColumns)
	}

	uniqueConcurrent, err := ParseDDL(`CREATE UNIQUE INDEX CONCURRENTLY accounts_email_idx ON public.accounts (email)`)
	if err != nil {
		t.Fatal(err)
	}
	if !uniqueConcurrent.Unique || !uniqueConcurrent.Concurrent || uniqueConcurrent.Primary {
		t.Fatalf("unique concurrent=%#v", uniqueConcurrent)
	}
	if len(uniqueConcurrent.Relations) != 1 || uniqueConcurrent.Relations[0].Schema.Value != "public" || uniqueConcurrent.Relations[0].Name.Value != "accounts" {
		t.Fatalf("index relation=%#v", uniqueConcurrent.Relations)
	}

	hash, err := ParseDDL(`CREATE INDEX ON accounts USING hash (email)`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(hash.IndexAccessMethod, "hash") {
		t.Fatalf("hash access method=%q", hash.IndexAccessMethod)
	}

	expr, err := ParseDDL(`CREATE INDEX ON accounts ((lower(email)))`)
	if err != nil {
		t.Fatal(err)
	}
	if !expr.IndexHasExpression || len(expr.VolatileFunctionNames) != 0 {
		t.Fatalf("immutable expression index=%#v", expr)
	}

	volatile, err := ParseDDL(`CREATE INDEX ON accounts ((random()))`)
	if err != nil {
		t.Fatal(err)
	}
	if !volatile.IndexHasExpression || !containsFoldedName(volatile.VolatileFunctionNames, "random") {
		t.Fatalf("volatile expression names=%#v", volatile.VolatileFunctionNames)
	}

	predicate, err := ParseDDL(`CREATE INDEX ON accounts (email) WHERE created_at > now()`)
	if err != nil {
		t.Fatal(err)
	}
	if predicate.IndexHasExpression || !containsFoldedName(predicate.VolatileFunctionNames, "now") {
		t.Fatalf("predicate volatility=%#v", predicate)
	}

	unknown, err := ParseDDL(`CREATE INDEX ON accounts ((my_volatile(email)))`)
	if err != nil {
		t.Fatal(err)
	}
	if containsFoldedName(unknown.VolatileFunctionNames, "my_volatile") {
		t.Fatalf("unknown user function must not be proven volatile: %#v", unknown.VolatileFunctionNames)
	}

	absIndex, err := ParseDDL(`CREATE INDEX ON accounts ((abs(id)))`)
	if err != nil {
		t.Fatal(err)
	}
	if containsFoldedName(absIndex.VolatileFunctionNames, "abs") || containsFoldedName(absIndex.VolatileFunctionNames, "lower") {
		t.Fatalf("immutable builtins leaked: %#v", absIndex.VolatileFunctionNames)
	}
}

func TestParseDDLCreateIndexProvenVolatileBuiltins(t *testing.T) {
	tests := []struct {
		sql  string
		name string
	}{
		{sql: `CREATE INDEX ON accounts ((clock_timestamp()))`, name: "clock_timestamp"},
		{sql: `CREATE INDEX ON accounts ((timeofday()))`, name: "timeofday"},
		{sql: `CREATE INDEX ON accounts ((statement_timestamp()))`, name: "statement_timestamp"},
		{sql: `CREATE INDEX ON accounts ((now()))`, name: "now"},
		{sql: `CREATE INDEX ON accounts ((current_timestamp))`, name: "current_timestamp"},
		{sql: `CREATE INDEX ON accounts ((current_date))`, name: "current_date"},
		{sql: `CREATE INDEX ON accounts ((current_time))`, name: "current_time"},
		{sql: `CREATE INDEX ON accounts ((nextval('accounts_id_seq')))`, name: "nextval"},
		{sql: `CREATE INDEX ON accounts ((currval('accounts_id_seq')))`, name: "currval"},
		{sql: `CREATE INDEX ON accounts ((lastval()))`, name: "lastval"},
		{sql: `CREATE INDEX ON accounts ((pg_sleep(0)))`, name: "pg_sleep"},
		{sql: `CREATE INDEX ON accounts ((txid_current()))`, name: "txid_current"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := ParseDDL(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			if !containsFoldedName(statement.VolatileFunctionNames, tc.name) {
				t.Fatalf("VolatileFunctionNames=%#v want %q", statement.VolatileFunctionNames, tc.name)
			}
			for _, name := range statement.VolatileFunctionNames {
				if name != strings.ToLower(name) {
					t.Fatalf("volatile name must be lowercased: %q", name)
				}
			}
		})
	}
}

func TestParseDDLQuotedCreateIndexNamesAndLocations(t *testing.T) {
	sql := `CREATE INDEX ON "My Schema"."Odd.Name" ("Email")`
	statement, err := ParseDDL(sql)
	if err != nil {
		t.Fatal(err)
	}
	if statement.Kind != DDLCreateIndex || len(statement.Relations) != 1 {
		t.Fatalf("statement=%#v", statement)
	}
	rel := statement.Relations[0]
	if rel.Schema.Value != "My Schema" || !rel.Schema.Quoted || rel.Name.Value != "Odd.Name" || !rel.Name.Quoted {
		t.Fatalf("quoted index relation=%#v", rel)
	}
	if len(statement.IndexColumns) != 1 || statement.IndexColumns[0].Value != "Email" || !statement.IndexColumns[0].Quoted {
		t.Fatalf("quoted index column=%#v", statement.IndexColumns)
	}
	assertHonestDDLLocation(t, sql, rel.Location, `"Odd.Name"`)
	assertHonestDDLLocation(t, sql, statement.Location, "CREATE")
}

func TestParseDDLRefreshMatViewConcurrentFlag(t *testing.T) {
	sql := `REFRESH MATERIALIZED VIEW CONCURRENTLY public."Reports"`
	statement, err := ParseDDL(sql)
	if err != nil {
		t.Fatal(err)
	}
	if statement.Kind != DDLRefreshMatView || !statement.Concurrent {
		t.Fatalf("refresh=%#v", statement)
	}
	if len(statement.Relations) != 1 || statement.Relations[0].Schema.Value != "public" || statement.Relations[0].Name.Value != "Reports" || !statement.Relations[0].Name.Quoted {
		t.Fatalf("refresh relation=%#v", statement.Relations)
	}
	assertHonestDDLLocation(t, sql, statement.Relations[0].Location, `"Reports"`)
}

func TestParseDDLCreateUnloggedTableAndLoggedStillRejected(t *testing.T) {
	sql := `CREATE UNLOGGED TABLE "Cache" (id int)`
	statement, err := ParseDDL(sql)
	if err != nil {
		t.Fatal(err)
	}
	if statement.Kind != DDLCreateTable || !statement.Unlogged {
		t.Fatalf("unlogged table=%#v", statement)
	}
	if len(statement.Relations) != 1 || statement.Relations[0].Name.Value != "Cache" || !statement.Relations[0].Name.Quoted {
		t.Fatalf("unlogged relation=%#v", statement.Relations)
	}
	assertHonestDDLLocation(t, sql, statement.Relations[0].Location, `"Cache"`)

	loggedTable, err := ParseDDL(`CREATE TABLE accounts(id int)`)
	if err != nil {
		t.Fatal(err)
	}
	if loggedTable.Kind != DDLCreateTable || loggedTable.Unlogged {
		t.Fatalf("logged CREATE TABLE=%#v", loggedTable)
	}
}

func TestParseDDLAlterSetLoggedUnloggedAndAddUnique(t *testing.T) {
	logged, err := ParseDDL(`ALTER TABLE accounts SET LOGGED`)
	if err != nil {
		t.Fatal(err)
	}
	if logged.Kind != DDLAlterTable || len(logged.Commands) != 1 || logged.Commands[0].Kind != DDLSetLogged || logged.Unlogged {
		t.Fatalf("set logged=%#v", logged)
	}

	unlogged, err := ParseDDL(`ALTER TABLE accounts SET UNLOGGED`)
	if err != nil {
		t.Fatal(err)
	}
	if len(unlogged.Commands) != 1 || unlogged.Commands[0].Kind != DDLSetUnlogged || !unlogged.Unlogged {
		t.Fatalf("set unlogged=%#v", unlogged)
	}

	mixed, err := ParseDDL(`ALTER TABLE accounts SET UNLOGGED, ADD COLUMN extra text`)
	if err != nil {
		t.Fatal(err)
	}
	if mixed.Kind != DDLAlterTable || len(mixed.Commands) != 2 || mixed.Commands[0].Kind != DDLSetUnlogged || mixed.Commands[1].Kind != DDLAddColumn {
		t.Fatalf("mixed set unlogged commands=%#v", mixed.Commands)
	}

	primary, err := ParseDDL(`ALTER TABLE accounts ADD PRIMARY KEY (tenant_id, id)`)
	if err != nil {
		t.Fatal(err)
	}
	if !primary.Primary || !primary.Unique || len(primary.Commands) != 1 || primary.Commands[0].Kind != DDLAddUniqueConstraint {
		t.Fatalf("add primary key=%#v", primary)
	}
	if !identifiersEqual(primary.IndexColumns, []Identifier{{Value: "tenant_id"}, {Value: "id"}}) {
		t.Fatalf("primary key columns=%#v", primary.IndexColumns)
	}

	unique, err := ParseDDL(`ALTER TABLE accounts ADD CONSTRAINT accounts_email_key UNIQUE (email)`)
	if err != nil {
		t.Fatal(err)
	}
	if !unique.Unique || unique.Primary || unique.Commands[0].Kind != DDLAddUniqueConstraint {
		t.Fatalf("add unique=%#v", unique)
	}
	if !identifiersEqual(unique.IndexColumns, []Identifier{{Value: "email"}}) {
		t.Fatalf("unique columns=%#v", unique.IndexColumns)
	}
}

func TestParseDDLCreateFunctionSecurityAndSearchPath(t *testing.T) {
	unsafeSQL := `CREATE FUNCTION unsafe_fn() RETURNS integer LANGUAGE sql SECURITY DEFINER AS $$SELECT 1$$`
	unsafe, err := ParseDDL(unsafeSQL)
	if err != nil {
		t.Fatal(err)
	}
	if unsafe.Kind != DDLCreateFunction || !unsafe.SecurityDefiner || unsafe.SearchPathSet || unsafe.FunctionName.Value != "unsafe_fn" {
		t.Fatalf("unsafe function=%#v", unsafe)
	}
	assertHonestDDLLocation(t, unsafeSQL, unsafe.Location, "unsafe_fn")

	quotedSQL := `CREATE FUNCTION "Unsafe Fn"() RETURNS integer LANGUAGE sql SECURITY DEFINER AS $$SELECT 1$$`
	quoted, err := ParseDDL(quotedSQL)
	if err != nil {
		t.Fatal(err)
	}
	if quoted.FunctionName.Value != "Unsafe Fn" || !quoted.FunctionName.Quoted || !quoted.SecurityDefiner {
		t.Fatalf("quoted function=%#v", quoted)
	}
	assertHonestDDLLocation(t, quotedSQL, quoted.Location, `"Unsafe Fn"`)

	safe, err := ParseDDL(`CREATE FUNCTION safe_fn() RETURNS integer LANGUAGE sql SECURITY DEFINER SET search_path TO pg_catalog, pg_temp AS $$SELECT 1$$`)
	if err != nil {
		t.Fatal(err)
	}
	if !safe.SecurityDefiner || !safe.SearchPathSet {
		t.Fatalf("search_path function=%#v", safe)
	}

	invoker, err := ParseDDL(`CREATE FUNCTION invoker_fn() RETURNS integer LANGUAGE sql SECURITY INVOKER AS $$SELECT 1$$`)
	if err != nil {
		t.Fatal(err)
	}
	if invoker.SecurityDefiner || invoker.SearchPathSet {
		t.Fatalf("invoker function=%#v", invoker)
	}

	workMem, err := ParseDDL(`CREATE FUNCTION mem_fn() RETURNS integer LANGUAGE sql SECURITY DEFINER SET work_mem TO '8MB' AS $$SELECT 1$$`)
	if err != nil {
		t.Fatal(err)
	}
	if !workMem.SecurityDefiner || workMem.SearchPathSet {
		t.Fatalf("unrelated SET must not count as search_path: %#v", workMem)
	}

	proc, err := ParseDDL(`CREATE PROCEDURE unsafe_proc() LANGUAGE sql SECURITY DEFINER AS $$SELECT 1$$`)
	if err != nil {
		t.Fatal(err)
	}
	if proc.Kind != DDLCreateFunction || !proc.SecurityDefiner || proc.SearchPathSet || proc.FunctionName.Value != "unsafe_proc" {
		t.Fatalf("procedure=%#v", proc)
	}
}

func TestParseDDLCreateExtensionSchemaOption(t *testing.T) {
	plain, err := ParseDDL(`CREATE EXTENSION hstore`)
	if err != nil {
		t.Fatal(err)
	}
	if plain.Kind != DDLCreateExtension || plain.ExtensionSchema.Value != "" {
		t.Fatalf("plain extension=%#v", plain)
	}

	schemaSQL := `CREATE EXTENSION hstore SCHEMA "My Schema"`
	withSchema, err := ParseDDL(schemaSQL)
	if err != nil {
		t.Fatal(err)
	}
	if withSchema.ExtensionSchema.Value != "My Schema" || !withSchema.ExtensionSchema.Quoted {
		t.Fatalf("extension schema=%#v", withSchema.ExtensionSchema)
	}
	assertHonestDDLLocation(t, schemaSQL, withSchema.Location, `"My Schema"`)
}

func TestParseDDLGovernanceFlagsStayZeroOnExistingDestructiveStatements(t *testing.T) {
	statement, err := ParseDDL(`DROP TABLE accounts`)
	if err != nil {
		t.Fatal(err)
	}
	if statement.Concurrent || statement.Unique || statement.Primary || statement.Unlogged || statement.VacuumFull || statement.CopyProgram || statement.CopyStdIO || statement.SecurityDefiner || statement.SearchPathSet || statement.IndexAccessMethod != "" || len(statement.IndexColumns) != 0 || statement.IndexHasExpression || len(statement.VolatileFunctionNames) != 0 || statement.ExtensionSchema.Value != "" || statement.FunctionName.Value != "" {
		t.Fatalf("existing DDL must leave new flags zero: %#v", statement)
	}
}

func TestParseDDLStillRejectsNoncriticalGovernanceRoots(t *testing.T) {
	for _, sql := range []string{
		`VACUUM accounts`,
		`VACUUM (ANALYZE) accounts`,
		`SELECT 1`,
		`DELETE FROM accounts`,
		`INSERT INTO accounts VALUES (1)`,
		`UPDATE accounts SET email = 'x'`,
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

func TestParseKeepsRejectingGovernanceDDL(t *testing.T) {
	for _, sql := range []string{
		`COPY accounts FROM '/tmp/accounts.csv'`,
		`VACUUM FULL accounts`,
		`CREATE INDEX ON accounts (email)`,
		`CREATE EXTENSION hstore`,
		`CREATE UNLOGGED TABLE cache (id int)`,
		`REFRESH MATERIALIZED VIEW CONCURRENTLY reports`,
	} {
		t.Run(sql, func(t *testing.T) {
			_, err := Parse(sql)
			var unsupported *UnsupportedStatementError
			if !errors.As(err, &unsupported) {
				t.Fatalf("Parse must keep rejecting DDL: %v", err)
			}
		})
	}
}

func TestParseDDLGovernanceIdentifiersDoNotDependOnMapOrder(t *testing.T) {
	sql := `CREATE INDEX ON accounts (email, id)`
	first, err := ParseDDL(sql)
	if err != nil {
		t.Fatal(err)
	}
	second, err := ParseDDL(sql)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first.IndexColumns, second.IndexColumns) || !reflect.DeepEqual(first.VolatileFunctionNames, second.VolatileFunctionNames) {
		t.Fatalf("unstable parse first=%#v second=%#v", first, second)
	}
}

func identifiersEqual(got []Identifier, want []Identifier) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i].Value != want[i].Value {
			return false
		}
		if want[i].Quoted && !got[i].Quoted {
			return false
		}
	}
	return true
}

func containsFoldedName(names []string, want string) bool {
	for _, name := range names {
		if name == want {
			return true
		}
	}
	return false
}
