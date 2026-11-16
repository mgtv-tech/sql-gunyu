package postgresqltestworkload

import (
	_ "embed"
	"encoding/json"
)

// CanonicalMigrationContract retains the independent namespace and native
// operator expectations for a migrated canonical query. Relations includes
// each physical occurrence (including self joins), never CTE consumer names.
type CanonicalMigrationContract struct {
	ID           string     `json:"id"`
	Source       string     `json:"source"`
	SQL          string     `json:"sql"`
	ExpectedRows [][]string `json:"expected_rows"`
	Ordered      bool       `json:"ordered"`
	QueryBlocks  int        `json:"query_blocks"`
	Relations    []string   `json:"relations"`
	NativeNodes  []string   `json:"native_nodes"`
}

//go:embed testdata/mysql_canonical.json
var mysqlCanonicalData []byte

// CanonicalMigrationContracts returns fresh reviewed SQL/result/plan contracts.
// The 49 SELECTs preserve the MySQL workload's joins, projection, aggregate,
// correlation, CTE and window structure. Constants are scaled to small data;
// HAVING aliases become aggregate expressions, DESC explicitly places NULLs
// last, and unique tie breakers make peer ordering deterministic. The two
// MySQL UPDATE/DELETE ORDER BY LIMIT statements are separately rejection-tested.
// Results were independently enumerated from the seed using relational
// arithmetic, without calling PostgreSQL or the analyzer. Timestamps use the
// database/sql time.Time-to-string RFC3339 representation. These small seeds
// qualify semantics and native structure, not index adoption or performance.
func CanonicalMigrationContracts() []CanonicalMigrationContract {
	var result []CanonicalMigrationContract
	if err := json.Unmarshal(mysqlCanonicalData, &result); err != nil {
		panic(err)
	}
	return result
}

// CanonicalMigrationCases supplies the migrated SELECTs to the common native
// result oracle without modifying the existing canonical workload or Goldens.
func CanonicalMigrationCases() []DiversityCase {
	contracts := CanonicalMigrationContracts()
	result := make([]DiversityCase, 0, len(contracts))
	for _, c := range contracts {
		result = append(result, DiversityCase{ID: c.ID, Source: c.Source, SQL: c.SQL, ExpectedRows: c.ExpectedRows, Ordered: c.Ordered})
	}
	return result
}

// CanonicalMigrationSetupSQL returns deterministic DDL and seed DML for the
// caller's already selected disposable schema. It neither creates a schema nor
// changes search_path. Events exercise generated JSON attributes, NULL user
// IDs, recursive branching and range partition pruning with out-of-range rows.
func CanonicalMigrationSetupSQL() []string {
	return []string{
		`CREATE TABLE pg_mig_users (id integer PRIMARY KEY, name text NOT NULL, city text NOT NULL, status integer NOT NULL, age integer NOT NULL, created_at timestamp NOT NULL, bio text NOT NULL)`,
		`CREATE TABLE pg_mig_orders (id integer PRIMARY KEY, user_id integer, amount integer, status text NOT NULL, created_at timestamp NOT NULL, note text NOT NULL)`,
		`CREATE TABLE pg_mig_logs (id integer PRIMARY KEY, user_id integer, level text NOT NULL, created_at timestamp NOT NULL)`,
		`CREATE TABLE pg_mig_events (id integer NOT NULL, user_id integer, parent_event_id integer, event_type text NOT NULL, created_at timestamp NOT NULL, payload jsonb NOT NULL, priority text GENERATED ALWAYS AS (payload->>'priority') STORED) PARTITION BY RANGE(created_at)`,
		`CREATE TABLE pg_mig_events_early PARTITION OF pg_mig_events FOR VALUES FROM (MINVALUE) TO ('2024-01-02')`,
		`CREATE TABLE pg_mig_events_recent PARTITION OF pg_mig_events FOR VALUES FROM ('2024-01-02') TO ('2024-01-04')`,
		`CREATE TABLE pg_mig_events_late PARTITION OF pg_mig_events FOR VALUES FROM ('2024-01-04') TO (MAXVALUE)`,
		`INSERT INTO pg_mig_users VALUES (1,'A','city_0042',1,30,'2023-01-01','bio_1'),(2,'B','city_0042',1,20,'2023-02-01','bio_2'),(3,'C','city_0001',1,30,'2023-03-01','bio_3'),(4,'D','city_0001',0,40,'2023-04-01','bio_4'),(5,'E','city_0099',1,50,'2022-01-01','other'),(6,'F','city_0042',0,99,'2022-01-01','other')`,
		`INSERT INTO pg_mig_orders VALUES
 (101,1,10,'PAID','2024-01-01','a'),(102,1,20,'PAID','2024-01-02 12:00','b'),
 (103,1,20,'PAID','2024-01-02 12:00','c'),(104,1,40,'DONE','2024-01-01 06:00','d'),
 (201,2,7,'PAID','2024-01-01','e'),(202,2,NULL,'PAID','2024-01-03','f'),
 (203,2,9,'DONE','2024-01-01 06:00','g'),(301,3,30,'PAID','2024-01-02 12:00','h'),
 (302,3,5,'VOID','2024-01-04','i'),(401,4,50,'PAID','2024-01-02','j'),
 (501,NULL,11,'PAID','2024-01-01','k')`,
		`INSERT INTO pg_mig_logs VALUES (11,1,'ERROR','2024-01-02 13:00'),(12,1,'ERROR','2024-01-03'),(13,1,'INFO','2024-01-04'),(21,2,'ERROR','2024-01-01 12:00'),(22,2,'INFO','2024-01-04'),(31,3,'INFO','2024-01-04'),(41,NULL,'ERROR','2024-01-04')`,
		`INSERT INTO pg_mig_events (id,user_id,parent_event_id,event_type,created_at,payload) VALUES
 (1,1,NULL,'NEW','2024-01-01','{"priority":"LOW"}'),
 (2,1,1,'PAID','2024-01-02','{"priority":"HIGH"}'),
 (3,2,1,'ERROR','2024-01-02 12:00','{"priority":"HIGH"}'),
 (4,NULL,2,'PAID','2024-01-03','{"priority":"LOW"}'),
 (5,3,2,'ERROR','2024-01-04','{"priority":"HIGH"}'),
 (6,3,3,'ERROR','2024-01-03','{"priority":"HIGH"}'),
 (7,5,NULL,'NEW','2024-01-04','{"priority":"LOW"}')`,
	}
}
