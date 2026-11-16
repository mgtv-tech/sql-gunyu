package postgresqltestworkload

import "fmt"

// DiversityNull is the unambiguous NULL marker used by the SQL result oracle.
// The deterministic seed never contains this text as a stored value.
const DiversityNull = "<NULL>"

// DiversityCase is a PostgreSQL adaptation of a MySQL SQL-shape regression.
// ExpectedRows are independently derived from DiversitySetupSQL, not captured
// from a database or from the analyzer. Ordered requires exact row order.
type DiversityCase struct {
	ID           string
	Source       string
	SQL          string
	ExpectedRows [][]string
	Ordered      bool
}

// DiversitySetupSQL returns fresh, deterministic table and seed statements.
// The caller must first select its explicitly authorized disposable schema.
// These statements do not create schemas, change search_path, or clean up.
func DiversitySetupSQL() []string {
	return []string{
		`CREATE TABLE pg_div_accounts (id integer PRIMARY KEY, region text NOT NULL, active boolean NOT NULL)`,
		`CREATE TABLE pg_div_orders (id integer PRIMARY KEY, account_id integer, amount integer, state text NOT NULL, happened_at timestamp NOT NULL)`,
		`CREATE TABLE pg_div_logs (id integer PRIMARY KEY, account_id integer, level text NOT NULL, happened_at timestamp NOT NULL)`,
		`CREATE TABLE pg_div_employees (id integer PRIMARY KEY, dept_id integer NOT NULL, salary integer NOT NULL)`,
		`CREATE TABLE pg_div_contractors (id integer PRIMARY KEY, dept_id integer NOT NULL)`,
		`CREATE TABLE pg_div_nodes (id integer PRIMARY KEY, parent_id integer, label text NOT NULL)`,
		`INSERT INTO pg_div_accounts VALUES (1,'north',true),(2,'north',true),(3,'south',true),(4,'south',false),(5,'west',true)`,
		`INSERT INTO pg_div_orders VALUES
 (101,1,10,'paid','2024-01-01'),(102,1,20,'paid','2024-01-02 12:00'),
 (103,1,20,'paid','2024-01-02 12:00'),(104,1,40,'done','2024-01-01 06:00'),
 (201,2,7,'paid','2024-01-01'),(202,2,NULL,'paid','2024-01-03'),
 (203,2,9,'done','2024-01-01 06:00'),(301,3,30,'paid','2024-01-02 12:00'),
 (302,3,5,'void','2024-01-04'),(401,4,50,'paid','2024-01-02'),
 (501,NULL,11,'paid','2024-01-01')`,
		`INSERT INTO pg_div_logs VALUES
 (11,1,'error','2024-01-02 13:00'),(12,1,'error','2024-01-03'),(13,1,'info','2024-01-04'),
 (21,2,'error','2024-01-01 12:00'),(22,2,'info','2024-01-04'),
 (31,3,'info','2024-01-04'),(41,NULL,'error','2024-01-04')`,
		`INSERT INTO pg_div_employees VALUES (1,10,100),(2,10,100),(3,20,80)`,
		`INSERT INTO pg_div_contractors VALUES (1,10),(4,20)`,
		`INSERT INTO pg_div_nodes VALUES (1,NULL,'root'),(2,1,'left'),(3,1,'right'),(4,2,'leaf'),(5,2,'leaf'),(6,3,'leaf'),(7,NULL,'lonely')`,
	}
}

// DiversityCases returns independent SQL/result assets for offline semantic
// checks and explicitly opted-in native SELECT/EXPLAIN tests. All SQL is read
// only. These small data sets qualify result semantics, not performance or
// native index-selection quality. Every call returns independently owned rows.
func DiversityCases() []DiversityCase {
	sharedCTE := `WITH paid AS %s (SELECT account_id, amount FROM pg_div_orders WHERE state='paid')
SELECT a.id,
 (SELECT count(*) FROM paid p1 WHERE p1.account_id=a.id),
 (SELECT sum(amount) FROM paid p2 WHERE p2.account_id=a.id),
 (SELECT max(amount) FROM paid p3 WHERE p3.account_id=a.id)
FROM pg_div_accounts a WHERE a.active ORDER BY a.id`
	// Keep SQL variants explicit: materialization changes the physical boundary,
	// while the independently enumerated count/sum/max results remain identical.
	cteSQL := func(mode string) string {
		return fmt.Sprintf(sharedCTE, mode)
	}
	cteRows := func() [][]string {
		return [][]string{{"1", "3", "50", "20"}, {"2", "2", "7", "7"}, {"3", "1", "30", "30"}, {"5", "0", DiversityNull, DiversityNull}}
	}
	return []DiversityCase{
		{ID: "PG-DIV-JOIN-CORR", Source: "GCX-JS-01", Ordered: true,
			SQL: `SELECT a.id, o.id FROM pg_div_accounts a JOIN pg_div_orders o ON o.account_id=a.id
WHERE a.active AND o.state='paid' AND EXISTS (SELECT 1 FROM pg_div_logs l
 WHERE l.account_id=a.id AND l.level='error' AND l.happened_at>=o.happened_at)
ORDER BY o.id LIMIT 10`,
			ExpectedRows: [][]string{{"1", "101"}, {"1", "102"}, {"1", "103"}, {"2", "201"}}},
		{ID: "PG-DIV-NESTED-EXISTS", Source: "GCX-Q-04", Ordered: true,
			SQL: `SELECT a.id FROM pg_div_accounts a WHERE a.active AND EXISTS (
 SELECT 1 FROM pg_div_orders o WHERE o.account_id=a.id AND o.state='paid' AND o.amount>=15
 AND EXISTS (SELECT 1 FROM pg_div_logs l WHERE l.account_id=o.account_id
 AND l.account_id=a.id AND l.level='error' AND l.happened_at>=o.happened_at)) ORDER BY a.id`,
			ExpectedRows: [][]string{{"1"}}},
		{ID: "PG-DIV-CTE-SCALARS", Source: "GCX-CTE-02", SQL: cteSQL(""), ExpectedRows: cteRows(), Ordered: true},
		{ID: "PG-DIV-CTE-MATERIALIZED", Source: "GCX-CTE-02", SQL: cteSQL("MATERIALIZED"), ExpectedRows: cteRows(), Ordered: true},
		{ID: "PG-DIV-CTE-INLINED", Source: "GCX-CTE-02", SQL: cteSQL("NOT MATERIALIZED"), ExpectedRows: cteRows(), Ordered: true},
		{ID: "PG-DIV-SELF-JOIN", Source: "GCX-SELF-01", Ordered: true,
			SQL: `SELECT recent.id, previous.id FROM pg_div_orders recent JOIN pg_div_orders previous
ON previous.account_id=recent.account_id AND previous.happened_at<recent.happened_at
AND previous.state='done' WHERE recent.state='paid' ORDER BY recent.id, previous.id`,
			ExpectedRows: [][]string{{"102", "104"}, {"103", "104"}, {"202", "203"}}},
		{ID: "PG-DIV-CTE-WINDOW-UNION", Source: "static.legacy.robustness.60-complex-cte-window-union", Ordered: true,
			SQL: `WITH ranked AS (
 SELECT id, row_number() OVER (PARTITION BY dept_id ORDER BY salary DESC,id) AS rn FROM pg_div_employees
 UNION ALL SELECT id,0 AS rn FROM pg_div_contractors)
SELECT c1.id,c2.rn FROM ranked c1 JOIN ranked c2 ON c1.id=c2.id WHERE c1.rn=1 ORDER BY c1.id,c2.rn`,
			ExpectedRows: [][]string{{"1", "0"}, {"1", "1"}, {"3", "1"}}},
		{ID: "PG-DIV-MULTI-DISTINCT", Source: "GCX-JS-02", Ordered: true,
			SQL: `SELECT a.region,count(DISTINCT o.id),count(DISTINCT l.id),sum(o.amount)
FROM pg_div_accounts a JOIN pg_div_orders o ON o.account_id=a.id JOIN pg_div_logs l ON l.account_id=a.id
WHERE a.active AND o.state='paid' AND l.level='error' GROUP BY a.region
HAVING count(DISTINCT o.id)>=2 ORDER BY a.region`,
			// Account 1's 50 is repeated for two logs; account 2 adds 7.
			ExpectedRows: [][]string{{"north", "5", "3", "107"}}},
		{ID: "PG-DIV-OUTER-ANTI", Source: "GCX-JS-03", Ordered: true,
			SQL: `SELECT a.region,count(*) FROM pg_div_accounts a LEFT JOIN pg_div_logs l
ON l.account_id=a.id AND l.level='error' AND l.happened_at>=TIMESTAMP '2024-01-02'
WHERE a.active AND l.id IS NULL GROUP BY a.region ORDER BY a.region`,
			ExpectedRows: [][]string{{"north", "1"}, {"south", "1"}, {"west", "1"}}},
		{ID: "PG-DIV-OUTER-WHERE", Source: "GCX-JS-03", Ordered: true,
			SQL: `SELECT a.region,count(*) FROM pg_div_accounts a LEFT JOIN pg_div_logs l
ON l.account_id=a.id AND l.happened_at>=TIMESTAMP '2024-01-02'
WHERE a.active AND l.level='error' GROUP BY a.region ORDER BY a.region`,
			ExpectedRows: [][]string{{"north", "2"}}},
		{ID: "PG-DIV-IN-HAVING", Source: "GCX-Q-03", Ordered: true,
			SQL: `SELECT a.id FROM pg_div_accounts a WHERE a.active AND a.id IN (
SELECT account_id FROM pg_div_orders WHERE state='paid' GROUP BY account_id HAVING sum(amount)>=20)
ORDER BY a.id LIMIT 3`, ExpectedRows: [][]string{{"1"}, {"3"}}},
		{ID: "PG-DIV-DERIVED-HAVING", Source: "GCX-CTE-03", Ordered: true,
			SQL: `SELECT a.id,recent.n,recent.total FROM pg_div_accounts a JOIN (
SELECT account_id,count(*) AS n,sum(amount) AS total FROM pg_div_orders WHERE state='paid'
GROUP BY account_id HAVING count(*)>=2) recent ON recent.account_id=a.id WHERE a.active ORDER BY a.id`,
			ExpectedRows: [][]string{{"1", "3", "50"}, {"2", "2", "7"}}},
		{ID: "PG-DIV-UNION-ALL-AGG", Source: "GCX-O-02", Ordered: true,
			SQL: `SELECT account_id,count(*) FROM (
SELECT account_id FROM pg_div_orders WHERE state='paid' UNION ALL
SELECT account_id FROM pg_div_logs WHERE level='error') events
GROUP BY account_id HAVING count(*)>=2 ORDER BY account_id NULLS LAST`,
			ExpectedRows: [][]string{{"1", "5"}, {"2", "3"}, {DiversityNull, "2"}}},
		{ID: "PG-DIV-UNION-DISTINCT-AGG", Source: "GCX-O-02", Ordered: true,
			SQL: `SELECT account_id,count(*) FROM (
SELECT account_id FROM pg_div_orders WHERE state='paid' UNION
SELECT account_id FROM pg_div_logs WHERE level='error') events
GROUP BY account_id HAVING count(*)>=2 ORDER BY account_id NULLS LAST`,
			// UNION removes all duplicates, including the two NULL occurrences.
			ExpectedRows: [][]string{}},
		{ID: "PG-DIV-SLIDING-WINDOW", Source: "GCX-W-02", Ordered: true,
			SQL: `SELECT id,sum(amount) OVER (PARTITION BY account_id ORDER BY happened_at,id
ROWS BETWEEN 1 PRECEDING AND CURRENT ROW) FROM pg_div_orders
WHERE state='paid' AND account_id=1 ORDER BY happened_at,id LIMIT 3`,
			ExpectedRows: [][]string{{"101", "10"}, {"102", "30"}, {"103", "40"}}},
		{ID: "PG-DIV-PER-GROUP-TOPN", Source: "GCX-W-03", Ordered: true,
			SQL: `SELECT ranked.account_id,ranked.id,ranked.rn FROM (
SELECT o.account_id,o.id,row_number() OVER (PARTITION BY o.account_id ORDER BY o.amount DESC NULLS LAST,o.id) rn
FROM pg_div_orders o JOIN pg_div_accounts a ON a.id=o.account_id WHERE o.state='paid' AND a.active) ranked
WHERE ranked.rn<=2 ORDER BY ranked.account_id,ranked.rn LIMIT 10`,
			ExpectedRows: [][]string{{"1", "102", "1"}, {"1", "103", "2"}, {"2", "201", "1"}, {"2", "202", "2"}, {"3", "301", "1"}}},
		{ID: "PG-DIV-KEYSET-OR", Source: "GCX-PAGE-01", Ordered: true,
			SQL: `SELECT id FROM pg_div_orders WHERE state='paid' AND account_id IS NOT NULL
AND (happened_at<TIMESTAMP '2024-01-02 12:00' OR (happened_at=TIMESTAMP '2024-01-02 12:00' AND id<301))
ORDER BY happened_at DESC,id DESC LIMIT 3`, ExpectedRows: [][]string{{"103"}, {"102"}, {"401"}}},
		{ID: "PG-DIV-KEYSET-ROW", Source: "GCX-RANGE-01", Ordered: true,
			SQL: `SELECT id FROM pg_div_orders WHERE state='paid' AND account_id IS NOT NULL
AND (happened_at,id)<(TIMESTAMP '2024-01-02 12:00',301)
ORDER BY happened_at DESC,id DESC LIMIT 3`, ExpectedRows: [][]string{{"103"}, {"102"}, {"401"}}},
		{ID: "PG-DIV-ROW-RANGE", Source: "GCX-RANGE-01", Ordered: true,
			SQL: `SELECT id FROM pg_div_orders WHERE state='paid' AND account_id IS NOT NULL
AND (happened_at,id)>(TIMESTAMP '2024-01-02 12:00',102)
ORDER BY happened_at,id LIMIT 3`, ExpectedRows: [][]string{{"103"}, {"301"}, {"202"}}},
		{ID: "PG-DIV-RECURSIVE-TREE", Source: "GCX-RCTE-01", Ordered: true,
			SQL: `WITH RECURSIVE tree AS (
SELECT id,parent_id,1 AS depth FROM pg_div_nodes WHERE parent_id IS NULL
UNION ALL SELECT n.id,n.parent_id,t.depth+1 FROM tree t JOIN pg_div_nodes n ON n.parent_id=t.id WHERE t.depth<3)
SELECT id,depth FROM tree WHERE depth>=2 ORDER BY id LIMIT 10`,
			ExpectedRows: [][]string{{"2", "2"}, {"3", "2"}, {"4", "3"}, {"5", "3"}, {"6", "3"}}},
		{ID: "PG-DIV-DEEP-DERIVED", Source: "static.legacy.robustness.59-complex-3tier-nested", Ordered: true,
			SQL: `SELECT t3.region,count(*) FROM (SELECT t2.id,t2.region FROM (
SELECT t1.id,t1.region FROM (SELECT a.id,a.region FROM pg_div_accounts a WHERE a.active
AND EXISTS (SELECT 1 FROM pg_div_orders o WHERE o.account_id=a.id AND o.state='paid' AND o.amount>=15)) t1) t2) t3
GROUP BY t3.region ORDER BY t3.region`, ExpectedRows: [][]string{{"north", "1"}, {"south", "1"}}},
		{ID: "PG-DIV-NOT-IN-NULL", Source: "GCX-NULL-01", Ordered: true,
			SQL: `SELECT a.id FROM pg_div_accounts a WHERE a.active
AND a.id NOT IN (SELECT account_id FROM pg_div_logs WHERE level='error') ORDER BY a.id`,
			ExpectedRows: [][]string{}},
		{ID: "PG-DIV-NOT-IN-GUARDED", Source: "GCX-NULL-01", Ordered: true,
			SQL: `SELECT a.id FROM pg_div_accounts a WHERE a.active
AND a.id NOT IN (SELECT account_id FROM pg_div_logs WHERE level='error' AND account_id IS NOT NULL) ORDER BY a.id`,
			ExpectedRows: [][]string{{"3"}, {"5"}}},
		{ID: "PG-DIV-NOT-EXISTS", Source: "GCX-ANTI-01", Ordered: true,
			SQL: `SELECT a.id FROM pg_div_accounts a WHERE a.active AND NOT EXISTS (
SELECT 1 FROM pg_div_logs l WHERE l.level='error' AND l.account_id=a.id) ORDER BY a.id`,
			ExpectedRows: [][]string{{"3"}, {"5"}}},
	}
}
