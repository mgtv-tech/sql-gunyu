package main

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	pgtestenv "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestenv"
)

var safeDatabaseName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$-]*$`)

type fixtureCounts struct {
	Items             int64
	Orders            int64
	Accounts          int64
	Tenants           int64
	LargeEvents       int64
	PartitionedOrders int64
	Auxiliary         int64
}

type schemaStatement struct {
	Name string
	SQL  string
}

func canonicalLargeCounts() fixtureCounts {
	return fixtureCounts{
		Items: 2_000_000, Orders: 5_000_000, Accounts: 2_000_000,
		Tenants: 20_000, LargeEvents: 6_000_000, PartitionedOrders: 3_500_000,
		Auxiliary: 100_000,
	}
}

func buildSchemaStatements(schema, databaseName, socketDirectory string, counts fixtureCounts) ([]schemaStatement, error) {
	if err := pgtestenv.ValidateManagedObjectName(schema); err != nil {
		return nil, fmt.Errorf("bulk schema: %w", err)
	}
	if !safeDatabaseName.MatchString(databaseName) {
		return nil, fmt.Errorf("unsafe PostgreSQL database name")
	}
	socketDirectory = strings.TrimSpace(strings.Split(socketDirectory, ",")[0])
	if socketDirectory == "" || strings.ContainsAny(socketDirectory, "'\x00\r\n") {
		return nil, fmt.Errorf("safe PostgreSQL socket directory is required")
	}
	if counts.Items <= 0 || counts.Orders <= 0 || counts.Accounts <= 0 || counts.Tenants <= 0 || counts.LargeEvents <= 0 || counts.PartitionedOrders <= 0 || counts.Auxiliary <= 0 {
		return nil, fmt.Errorf("all PostgreSQL bulk fixture counts must be positive")
	}

	qSchema := pgx.Identifier{schema}.Sanitize()
	q := func(table string) string { return pgx.Identifier{schema, table}.Sanitize() }
	serverName := schema + "_loopback"
	if err := pgtestenv.ValidateManagedObjectName(serverName); err != nil {
		return nil, fmt.Errorf("bulk foreign server: %w", err)
	}
	qServer := pgx.Identifier{serverName}.Sanitize()
	literal := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	series := func(count int64) string { return fmt.Sprintf("generate_series(1, %d) AS g", count) }

	statements := []schemaStatement{
		{Name: "drop managed foreign server", SQL: `DROP SERVER IF EXISTS ` + qServer + ` CASCADE`},
		{Name: "drop old bulk schema", SQL: `DROP SCHEMA IF EXISTS ` + qSchema + ` CASCADE`},
		{Name: "install postgres_fdw", SQL: `CREATE EXTENSION IF NOT EXISTS postgres_fdw`},
		{Name: "create bulk schema", SQL: `CREATE SCHEMA ` + qSchema},
		{Name: "raise statistics target", SQL: `SET default_statistics_target = 1000`},

		{Name: "create tenants", SQL: `CREATE TABLE ` + q("pg_tenants") + ` (
id bigint NOT NULL, slug text NOT NULL, name text NOT NULL, region text NOT NULL,
active boolean NOT NULL, created_at timestamptz NOT NULL)`},
		{Name: "create accounts", SQL: `CREATE TABLE ` + q("pg_accounts") + ` (
id bigint NOT NULL, tenant_id bigint NOT NULL, created_at timestamptz NOT NULL,
disabled boolean NOT NULL, display_name text NOT NULL, optional_code text,
previous_code text, active boolean, email text NOT NULL, status text NOT NULL,
credit_limit numeric(14,2) NOT NULL)`},
		{Name: "create items", SQL: `CREATE TABLE ` + q("pg_items") + ` (
id bigint NOT NULL, tenant_id bigint NOT NULL, payload text NOT NULL,
active boolean NOT NULL, status text NOT NULL, optional_code text,
sku text NOT NULL, category text NOT NULL, price numeric(14,2) NOT NULL,
attributes jsonb NOT NULL, created_at timestamptz NOT NULL)`},
		{Name: "create orders", SQL: `CREATE TABLE ` + q("pg_orders") + ` (
id bigint NOT NULL, tenant_id bigint NOT NULL, region_id bigint NOT NULL,
account_id bigint NOT NULL, nullable_account_id bigint, status text NOT NULL,
created_at timestamptz NOT NULL, amount numeric(14,2) NOT NULL,
payload text NOT NULL, tag_ids integer[] NOT NULL)`},
		{Name: "create large events", SQL: `CREATE TABLE ` + q("pg_large_events") + ` (
id bigint NOT NULL, tenant_id bigint NOT NULL, account_id bigint NOT NULL,
event_type text NOT NULL, payload jsonb NOT NULL, created_at timestamptz NOT NULL)`},
		{Name: "create partitioned orders", SQL: `CREATE TABLE ` + q("pg_partitioned_orders") + ` (
id bigint NOT NULL, tenant_id bigint NOT NULL, account_id bigint NOT NULL,
status text NOT NULL, amount numeric(14,2) NOT NULL, created_at timestamptz NOT NULL)
PARTITION BY RANGE (created_at)`},
		{Name: "create partition 2023", SQL: `CREATE TABLE ` + q("pg_partitioned_orders_2023") + ` PARTITION OF ` + q("pg_partitioned_orders") + ` FOR VALUES FROM ('2023-01-01') TO ('2024-01-01')`},
		{Name: "create partition 2024", SQL: `CREATE TABLE ` + q("pg_partitioned_orders_2024") + ` PARTITION OF ` + q("pg_partitioned_orders") + ` FOR VALUES FROM ('2024-01-01') TO ('2025-01-01')`},
		{Name: "create partition 2025", SQL: `CREATE TABLE ` + q("pg_partitioned_orders_2025") + ` PARTITION OF ` + q("pg_partitioned_orders") + ` FOR VALUES FROM ('2025-01-01') TO ('2026-01-01')`},
		{Name: "create partition 2026", SQL: `CREATE TABLE ` + q("pg_partitioned_orders_2026") + ` PARTITION OF ` + q("pg_partitioned_orders") + ` FOR VALUES FROM ('2026-01-01') TO ('2027-01-01')`},
		{Name: "create default partition", SQL: `CREATE TABLE ` + q("pg_partitioned_orders_default") + ` PARTITION OF ` + q("pg_partitioned_orders") + ` DEFAULT`},

		{Name: "create order archive", SQL: `CREATE UNLOGGED TABLE ` + q("pg_order_archive") + ` (id bigint, tenant_id bigint, payload text)`},
		{Name: "create order status updates", SQL: `CREATE UNLOGGED TABLE ` + q("pg_order_status_updates") + ` (order_id bigint, status text)`},
		{Name: "create foreign source", SQL: `CREATE TABLE ` + q("pg_foreign_orders_source") + ` (id bigint NOT NULL, tenant_id bigint NOT NULL)`},
		{Name: "create custom boundary table", SQL: `CREATE UNLOGGED TABLE ` + q("pg_custom_orders") + ` (id bigint NOT NULL, tenant_id bigint NOT NULL)`},
		{Name: "create unanalyzed table", SQL: `CREATE TABLE ` + q("pg_unanalyzed_orders") + ` (id bigint NOT NULL, tenant_id bigint NOT NULL) WITH (autovacuum_enabled=false, toast.autovacuum_enabled=false)`},
		{Name: "create events", SQL: `CREATE TABLE ` + q("pg_events") + ` (id bigint NOT NULL, metadata jsonb NOT NULL, tag_ids integer[] NOT NULL, created_at timestamptz NOT NULL)`},
		{Name: "create campaigns", SQL: `CREATE TABLE ` + q("pg_campaigns") + ` (id bigint NOT NULL, active_period daterange NOT NULL)`},
		{Name: "create account updates", SQL: `CREATE UNLOGGED TABLE ` + q("pg_account_updates") + ` (id bigint NOT NULL, tenant_id bigint NOT NULL)`},
		{Name: "create nodes", SQL: `CREATE TABLE ` + q("pg_nodes") + ` (id bigint NOT NULL, parent_id bigint)`},
		{Name: "create documents", SQL: `CREATE TABLE ` + q("pg_documents") + ` (id bigint NOT NULL, body text NOT NULL)`},
		{Name: "create network events", SQL: `CREATE TABLE ` + q("pg_network_events") + ` (id bigint NOT NULL, network cidr NOT NULL, ip_address inet NOT NULL)`},
		{Name: "create places", SQL: `CREATE TABLE ` + q("pg_places") + ` (id bigint NOT NULL, location point NOT NULL)`},
		{Name: "create XML messages", SQL: `CREATE TABLE ` + q("pg_xml_messages") + ` (payload text NOT NULL, parsed_payload xml NOT NULL)`},
		{Name: "create reservations", SQL: `CREATE TABLE ` + q("pg_reservations") + ` (id bigint NOT NULL, starts_at timestamptz NOT NULL, ends_at timestamptz NOT NULL, during tstzrange NOT NULL)`},
		{Name: "create audit identity table", SQL: `CREATE TABLE ` + q("pg_audit_events") + ` (id bigint GENERATED BY DEFAULT AS IDENTITY, created_at timestamptz DEFAULT clock_timestamp())`},
		{Name: "disable fixture autovacuum", SQL: `DO $bulk$
DECLARE fixture record;
BEGIN
  FOR fixture IN
    SELECT c.relname FROM pg_catalog.pg_class c
    JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
    WHERE n.nspname=` + literal(schema) + ` AND c.relkind='r'
    ORDER BY c.relname
  LOOP
    EXECUTE format('ALTER TABLE %I.%I SET (autovacuum_enabled=false, toast.autovacuum_enabled=false)', ` + literal(schema) + `, fixture.relname);
  END LOOP;
END
$bulk$`},

		{Name: "load tenants", SQL: `INSERT INTO ` + q("pg_tenants") + ` SELECT g,
CASE WHEN g=42 THEN 'selected' ELSE 'tenant-'||g END,
'Tenant '||g, 'region-'||(g%20), g%10<>0,
TIMESTAMPTZ '2020-01-01 00:00:00+00' + (g%2000)*INTERVAL '1 day' FROM ` + series(counts.Tenants)},
		{Name: "load accounts", SQL: fmt.Sprintf(`INSERT INTO %s SELECT g, (g%%%d)+1,
TIMESTAMPTZ '2021-01-01 00:00:00+00' + (g%%1800)*INTERVAL '1 day',
g%%20=0, CASE WHEN g%%2=0 THEN 'Acme_' ELSE 'Example ' END||g,
CASE WHEN g%%7=0 THEN NULL ELSE (g%%500)::text END,
CASE WHEN g%%11=0 THEN NULL ELSE (g%%500)::text END,
CASE WHEN g%%3=0 THEN NULL ELSE g%%2=0 END,
'account-'||g||'@example.test', CASE WHEN g%%5=0 THEN 'disabled' ELSE 'active' END,
((g%%1000000)::numeric/100)::numeric(14,2) FROM %s`, q("pg_accounts"), counts.Tenants, series(counts.Accounts))},
		{Name: "load items", SQL: fmt.Sprintf(`INSERT INTO %s SELECT g, (g%%%d)+1, repeat(chr(97+(g%%20)::int),48),
g%%10<>0, CASE WHEN g%%1000=0 THEN 'rare' WHEN g%%2=0 THEN 'open' ELSE 'closed' END,
CASE WHEN g%%10=0 THEN NULL ELSE 'code-'||(g%%1000) END,
'sku-'||g, 'category-'||(g%%100), ((g%%100000)::numeric/100)::numeric(14,2),
jsonb_build_object('kind',CASE WHEN g%%2=0 THEN 'stock' ELSE 'service' END,'rank',g%%100,'source','bulk'),
TIMESTAMPTZ '2022-01-01 00:00:00+00' + (g%%1800)*INTERVAL '1 day' FROM %s`, q("pg_items"), counts.Tenants, series(counts.Items))},
		{Name: "load orders", SQL: fmt.Sprintf(`INSERT INTO %s SELECT g, (g%%%d)+1, g%%10, (g%%%d)+1,
CASE WHEN g%%20=0 THEN NULL ELSE (g%%%d)+1 END,
CASE WHEN g%%5=0 THEN 'closed' ELSE 'open' END,
TIMESTAMPTZ '2023-01-01 00:00:00+00' + (g%%1460)*INTERVAL '1 day',
((g%%1000000)::numeric/100)::numeric(14,2), repeat(chr(97+(g%%20)::int),48),
ARRAY[(g%%100)::int,((g+1)%%100)::int,((g+2)%%100)::int] FROM %s`, q("pg_orders"), counts.Tenants, counts.Accounts, counts.Accounts, series(counts.Orders))},
		{Name: "load large events", SQL: fmt.Sprintf(`INSERT INTO %s SELECT g, (g%%%d)+1, (g%%%d)+1,
CASE g%%4 WHEN 0 THEN 'login' WHEN 1 THEN 'purchase' WHEN 2 THEN 'view' ELSE 'logout' END,
jsonb_build_object('sequence',g,'source','bulk','flags',ARRAY[g%%5,g%%7]),
TIMESTAMPTZ '2023-01-01 00:00:00+00' + (g%%1460)*INTERVAL '1 hour' FROM %s`, q("pg_large_events"), counts.Tenants, counts.Accounts, series(counts.LargeEvents))},
		{Name: "load partitioned orders", SQL: fmt.Sprintf(`INSERT INTO %s SELECT g, (g%%%d)+1, (g%%%d)+1,
CASE WHEN g%%5=0 THEN 'closed' ELSE 'open' END,
((g%%1000000)::numeric/100)::numeric(14,2),
TIMESTAMPTZ '2023-01-01 00:00:00+00' + (g%%1460)*INTERVAL '1 day' FROM %s`, q("pg_partitioned_orders"), counts.Tenants, counts.Accounts, series(counts.PartitionedOrders))},

		{Name: "load order status updates", SQL: `INSERT INTO ` + q("pg_order_status_updates") + ` SELECT g, CASE WHEN g%2=0 THEN 'open' ELSE 'closed' END FROM ` + series(counts.Auxiliary)},
		{Name: "load foreign source", SQL: fmt.Sprintf(`INSERT INTO %s SELECT g, (g%%%d)+1 FROM %s`, q("pg_foreign_orders_source"), counts.Tenants, series(counts.Auxiliary))},
		{Name: "load custom boundary table", SQL: fmt.Sprintf(`INSERT INTO %s SELECT g, (g%%%d)+1 FROM %s`, q("pg_custom_orders"), counts.Tenants, series(counts.Auxiliary))},
		{Name: "load unanalyzed table", SQL: fmt.Sprintf(`INSERT INTO %s SELECT g, (g%%%d)+1 FROM %s`, q("pg_unanalyzed_orders"), counts.Tenants, series(counts.Auxiliary))},
		{Name: "load events", SQL: `INSERT INTO ` + q("pg_events") + ` SELECT g,
jsonb_build_object('kind',CASE WHEN g%2=0 THEN 'login' ELSE 'purchase' END,'amount',g%200,'source','canonical'),
ARRAY[(g%100)::int,((g+1)%100)::int,((g+2)%100)::int],
TIMESTAMPTZ '2025-01-01 00:00:00+00' + g*INTERVAL '1 minute' FROM ` + series(counts.Auxiliary)},
		{Name: "load campaigns", SQL: `INSERT INTO ` + q("pg_campaigns") + ` SELECT g,
daterange(DATE '2026-01-01'+(g%20)::int,DATE '2026-02-01'+(g%20)::int,'[)') FROM ` + series(counts.Auxiliary)},
		{Name: "load account updates", SQL: fmt.Sprintf(`INSERT INTO %s SELECT g, (g%%%d)+1 FROM %s`, q("pg_account_updates"), counts.Tenants, series(counts.Auxiliary))},
		{Name: "load nodes", SQL: `INSERT INTO ` + q("pg_nodes") + ` SELECT g, CASE WHEN g=1 THEN NULL ELSE g/2 END FROM ` + series(counts.Auxiliary)},
		{Name: "load documents", SQL: `INSERT INTO ` + q("pg_documents") + ` SELECT g,
CASE WHEN g%2=0 THEN 'database tuning and query planning' ELSE 'ordinary document' END FROM ` + series(counts.Auxiliary)},
		{Name: "load network events", SQL: `INSERT INTO ` + q("pg_network_events") + ` SELECT g, cidr '10.0.0.0/8', inet '10.0.0.1'+(g%16000000) FROM ` + series(counts.Auxiliary)},
		{Name: "load places", SQL: `INSERT INTO ` + q("pg_places") + ` SELECT g, point((g%200)::float8,(g%200)::float8) FROM ` + series(counts.Auxiliary)},
		{Name: "load XML messages", SQL: `INSERT INTO ` + q("pg_xml_messages") + ` SELECT payload, XMLPARSE(DOCUMENT payload) FROM (
SELECT '<order><id>'||g||'</id></order>' AS payload FROM ` + series(counts.Auxiliary) + `) AS source`},
		{Name: "load reservations", SQL: `INSERT INTO ` + q("pg_reservations") + ` SELECT g, starts_at, starts_at+INTERVAL '2 hours', tstzrange(starts_at,starts_at+INTERVAL '2 hours','[)') FROM (
SELECT g,TIMESTAMPTZ '2026-01-01 00:00:00+00'+g*INTERVAL '5 minutes' AS starts_at FROM ` + series(counts.Auxiliary) + `) AS source`},

		{Name: "create tenant primary key", SQL: `ALTER TABLE ` + q("pg_tenants") + ` ADD PRIMARY KEY (id)`},
		{Name: "create account primary key", SQL: `ALTER TABLE ` + q("pg_accounts") + ` ADD PRIMARY KEY (id)`},
		{Name: "create item primary key", SQL: `ALTER TABLE ` + q("pg_items") + ` ADD PRIMARY KEY (id)`},
		{Name: "create order primary key", SQL: `ALTER TABLE ` + q("pg_orders") + ` ADD PRIMARY KEY (id)`},
		{Name: "create large-event primary key", SQL: `ALTER TABLE ` + q("pg_large_events") + ` ADD PRIMARY KEY (id)`},
		{Name: "create partitioned primary key", SQL: `ALTER TABLE ` + q("pg_partitioned_orders") + ` ADD PRIMARY KEY (id,created_at)`},

		{Name: "create loopback foreign server", SQL: `CREATE SERVER ` + qServer + ` FOREIGN DATA WRAPPER postgres_fdw OPTIONS (host ` + literal(socketDirectory) + `, dbname ` + literal(databaseName) + `)`},
		{Name: "create loopback user mapping", SQL: `CREATE USER MAPPING FOR CURRENT_USER SERVER ` + qServer},
		{Name: "create foreign table", SQL: `CREATE FOREIGN TABLE ` + q("pg_foreign_orders") + ` (id bigint, tenant_id bigint) SERVER ` + qServer + ` OPTIONS (schema_name ` + literal(schema) + `, table_name 'pg_foreign_orders_source')`},

		{Name: "vacuum tenants", SQL: `VACUUM (ANALYZE) ` + q("pg_tenants")},
		{Name: "vacuum accounts", SQL: `VACUUM (ANALYZE) ` + q("pg_accounts")},
		{Name: "vacuum orders", SQL: `VACUUM (ANALYZE) ` + q("pg_orders")},
		{Name: "vacuum large events", SQL: `VACUUM (ANALYZE) ` + q("pg_large_events")},
		{Name: "vacuum partition 2023", SQL: `VACUUM (ANALYZE) ` + q("pg_partitioned_orders_2023")},
		{Name: "vacuum partition 2024", SQL: `VACUUM (ANALYZE) ` + q("pg_partitioned_orders_2024")},
		{Name: "vacuum partition 2025", SQL: `VACUUM (ANALYZE) ` + q("pg_partitioned_orders_2025")},
		{Name: "vacuum partition 2026", SQL: `VACUUM (ANALYZE) ` + q("pg_partitioned_orders_2026")},
		{Name: "vacuum default partition", SQL: `VACUUM (ANALYZE) ` + q("pg_partitioned_orders_default")},
		{Name: "analyze partitioned orders", SQL: `ANALYZE ` + q("pg_partitioned_orders")},
		{Name: "vacuum order status updates", SQL: `VACUUM (ANALYZE) ` + q("pg_order_status_updates")},
		{Name: "vacuum foreign source", SQL: `VACUUM (ANALYZE) ` + q("pg_foreign_orders_source")},
		{Name: "analyze foreign table", SQL: `ANALYZE ` + q("pg_foreign_orders")},
		{Name: "vacuum custom boundary", SQL: `VACUUM (ANALYZE) ` + q("pg_custom_orders")},
		{Name: "vacuum events", SQL: `VACUUM (ANALYZE) ` + q("pg_events")},
		{Name: "vacuum campaigns", SQL: `VACUUM (ANALYZE) ` + q("pg_campaigns")},
		{Name: "vacuum account updates", SQL: `VACUUM (ANALYZE) ` + q("pg_account_updates")},
		{Name: "vacuum nodes", SQL: `VACUUM (ANALYZE) ` + q("pg_nodes")},
		{Name: "vacuum documents", SQL: `VACUUM (ANALYZE) ` + q("pg_documents")},
		{Name: "vacuum network events", SQL: `VACUUM (ANALYZE) ` + q("pg_network_events")},
		{Name: "vacuum places", SQL: `VACUUM (ANALYZE) ` + q("pg_places")},
		{Name: "vacuum XML messages", SQL: `VACUUM (ANALYZE) ` + q("pg_xml_messages")},
		{Name: "vacuum reservations", SQL: `VACUUM (ANALYZE) ` + q("pg_reservations")},
		{Name: "vacuum items for visibility map", SQL: `VACUUM (ANALYZE) ` + q("pg_items")},
	}
	return statements, nil
}

func statementSQL(statements []schemaStatement) []string {
	result := make([]string, 0, len(statements))
	for _, statement := range statements {
		result = append(result, statement.SQL)
	}
	return result
}
