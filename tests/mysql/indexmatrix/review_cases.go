package indexmatrix

import (
	"fmt"
	"strings"
)

// ReviewCase is the registration for an incremental case from the offline
// recommendation review. Unsupported is a predeclared WholeQueryCost reason.
// Capability identifies properties outside the available production evidence.
// DeferredFix records a known gap without changing the case assertions.
type ReviewCase struct {
	Group, Prior, Unsupported, Capability string
	DeferredFix                           string
	Alternate                             bool
}

type reviewPair struct {
	group, claim, control, prior string
	profiles                     [2]string
	sql                          [2]string
	keys                         []Key
	agent                        bool
}

func reviewPairs() []reviewPair {
	return []reviewPair{
		{group: "J01", claim: "Driver-side filter scale changes whole-query JOIN work", control: "NORTH frequency", prior: "join_cardinality_consistency_test.go",
			profiles: [2]string{"join-driver-region-rare", "join-driver-region-common"}, keys: []Key{K("customers", "region"), K("orders", "customer_id", "status"), K("orders", "status", "customer_id")}, agent: true,
			sql: [2]string{`SELECT o.id
FROM customers AS c
JOIN orders AS o ON o.customer_id = c.id
WHERE c.region = 'NORTH' AND o.status = 'CANCELLED'`}},
		{group: "J02", claim: "A three-table JOIN must carry intermediate results and compare both entry directions", control: "SKU 42 frequency", prior: "TestGlobalCostThreeTableJoin",
			profiles: [2]string{"join-chain-sku-rare", "join-chain-sku-hot"}, keys: []Key{K("customers", "region"), K("orders", "customer_id"), K("order_items", "sku_id", "order_id"), K("order_items", "order_id", "sku_id")}, agent: true,
			sql: [2]string{`SELECT c.id, i.price
FROM customers AS c
JOIN orders AS o ON o.customer_id = c.id
JOIN order_items AS i ON i.order_id = o.id
WHERE c.region = 'NORTH' AND i.sku_id = 42`}},
		{group: "J03", claim: "Two one-to-many branches in a four-table join amplify the result", control: "purchase fanout", prior: "index matrix 15",
			profiles: [2]string{"join-branch-event-fanout-1", "join-branch-event-fanout-100"}, keys: []Key{K("customers", "region"), K("orders", "customer_id"), K("order_items", "order_id"), K("events", "tenant_id", "user_id", "event_type")}, agent: true,
			sql: [2]string{`SELECT c.id, o.id, i.id, e.id
FROM customers AS c
JOIN orders AS o ON o.customer_id = c.id
JOIN order_items AS i ON i.order_id = o.id
JOIN events AS e
  ON e.tenant_id = c.tenant_id AND e.user_id = c.id
WHERE c.region = 'NORTH' AND e.event_type = 'purchase'`}},
		{group: "J04", claim: "A multi-tenant composite lookup can use only the prefix that is actually bound", control: "tenant join equality", prior: "join_access_alternatives_test.go",
			profiles: [2]string{"join-tenant-composite"}, keys: []Key{K("customers", "region"), K("orders", "tenant_id", "customer_id"), K("orders", "customer_id")}, agent: true,
			sql: [2]string{`SELECT o.id
FROM customers AS c
JOIN orders AS o
  ON o.tenant_id = c.tenant_id AND o.customer_id = c.id
WHERE c.region = 'NORTH'`, `SELECT o.id
FROM customers AS c
JOIN orders AS o ON o.customer_id = c.id
WHERE c.region = 'NORTH'`}},
		{group: "J05", claim: "LEFT JOIN ON filters and WHERE filters preserve different rows", control: "status predicate clause", prior: "global_cost_join_test.go",
			profiles: [2]string{"join-left-on-where"}, keys: []Key{K("customers", "region"), K("orders", "customer_id", "status")}, agent: true,
			sql: [2]string{`SELECT c.id, o.id
FROM customers AS c
LEFT JOIN orders AS o
  ON o.customer_id = c.id AND o.status = 'PAID'
WHERE c.region = 'NORTH'`, `SELECT c.id, o.id
FROM customers AS c
LEFT JOIN orders AS o ON o.customer_id = c.id
WHERE c.region = 'NORTH' AND o.status = 'PAID'`}},
		{group: "J06", claim: "Parentheses in a mixed INNER/LEFT JOIN decide the preserved side", control: "join parentheses", prior: "global_cost_join_test.go",
			profiles: [2]string{"join-mixed-parentheses"}, keys: []Key{K("customers", "region"), K("orders", "customer_id"), K("order_items", "order_id")}, agent: true,
			sql: [2]string{`SELECT c.id, o.id, i.id
FROM customers AS c
LEFT JOIN (
  orders AS o JOIN order_items AS i ON i.order_id = o.id
) ON o.customer_id = c.id
WHERE c.region = 'NORTH'`, `SELECT c.id, o.id, i.id
FROM (customers AS c LEFT JOIN orders AS o ON o.customer_id = c.id)
JOIN order_items AS i ON i.order_id = o.id
WHERE c.region = 'NORTH'`}},
		{group: "J07", claim: "Driving-table order is not a global order on the probed table", control: "final order owner", prior: "join_ordering_regression_test.go",
			profiles: [2]string{"join-topn-driver-order"}, keys: []Key{K("orders", "tenant_id", "status", "created_at", "id"), K("orders", "tenant_id", "status")}, agent: true,
			sql: [2]string{`SELECT o.id, c.tier
FROM orders AS o
JOIN customers AS c ON c.id = o.customer_id
WHERE o.tenant_id = 1001 AND o.status = 'PAID'
ORDER BY o.created_at DESC, o.id DESC
LIMIT 20`, `SELECT o.id, c.tier
FROM orders AS o
JOIN customers AS c ON c.id = o.customer_id
WHERE o.tenant_id = 1001 AND o.status = 'PAID'
ORDER BY c.tier DESC, o.id DESC
LIMIT 20`}},
		{group: "J08", claim: "A JOIN LIMIT bounds result rows, not the number of outer orders", control: "participating item fanout", prior: "index matrix 15",
			profiles: [2]string{"join-topn-fanout-1", "join-topn-fanout-20"}, keys: []Key{K("orders", "tenant_id", "status", "created_at", "id"), K("order_items", "order_id", "id")}, agent: true,
			sql: [2]string{`SELECT o.id, i.id, i.price
FROM orders AS o
JOIN order_items AS i ON i.order_id = o.id
WHERE o.tenant_id = 1001 AND o.status = 'PAID'
ORDER BY o.created_at DESC, o.id DESC, i.id DESC
LIMIT 20`}},
		{group: "J09", claim: "A covering JOIN index must include join and filter columns beyond the projection", control: "quantity predicate", prior: "join_access_alternatives_test.go",
			profiles: [2]string{"join-cover-filter-column"}, keys: []Key{K("orders", "tenant_id"), K("order_items", "order_id", "sku_id"), K("order_items", "order_id", "sku_id", "quantity")}, agent: true,
			sql: [2]string{`SELECT o.id, i.id
FROM orders AS o
JOIN order_items AS i ON i.order_id = o.id
WHERE o.tenant_id = 1001 AND i.sku_id = 42`, `SELECT o.id, i.id
FROM orders AS o
JOIN order_items AS i ON i.order_id = o.id
WHERE o.tenant_id = 1001 AND i.sku_id = 42 AND i.quantity >= 3`}},
		{group: "J10", claim: "A self-join of one physical table still has two independent adoption sources", control: "existing probe key", prior: "join_ordering_regression_test.go",
			profiles: [2]string{"join-self-no-secondary", "join-self-existing-probe"}, keys: []Key{K("events", "event_type", "tenant_id", "user_id"), K("events", "tenant_id", "user_id", "occurred_at")}, agent: true,
			sql: [2]string{`SELECT p.id, v.id
FROM events AS p
JOIN events AS v
  ON v.tenant_id = p.tenant_id AND v.user_id = p.user_id
WHERE p.event_type = 'purchase' AND v.occurred_at >= '2026-01-01'`}},
		{group: "J11", claim: "A disconnected join graph cannot invent a lookup from a business relationship", control: "join edge presence", prior: "index matrix 15",
			profiles: [2]string{"join-disconnected-graph"}, keys: []Key{K("customers", "region"), K("orders", "customer_id")}, agent: true,
			sql: [2]string{`SELECT c.id, o.id
FROM customers AS c
JOIN orders AS o ON o.customer_id = c.id
WHERE c.region = 'NORTH'`, `SELECT c.id, o.id
FROM customers AS c
CROSS JOIN orders AS o
WHERE c.region = 'NORTH'`}},
		{group: "J12", claim: "A non-equality outer join cannot inherit equality-JOIN evidence", control: "join comparison operator", prior: "global_cost_join_test.go",
			profiles: [2]string{"join-theta-boundary"}, keys: []Key{K("customers", "region"), K("orders", "customer_id")}, agent: true,
			sql: [2]string{`SELECT c.id, o.id
FROM customers AS c
LEFT JOIN orders AS o ON o.customer_id = c.id
WHERE c.region = 'NORTH'`, `SELECT c.id, o.id
FROM customers AS c
LEFT JOIN orders AS o ON o.customer_id > c.id
WHERE c.region = 'NORTH'`}},
		{group: "SQ01", claim: "Correlated EXISTS benefit comes from repeated probes, not a single scan", control: "outer tenant frequency", prior: "TestSubqueryProbeIsNotRejectedBySingleScanThreshold",
			profiles: [2]string{"exists-many-drivers", "exists-few-drivers"}, keys: []Key{K("orders", "customer_id", "status"), K("orders", "customer_id")}, agent: true,
			sql: [2]string{`SELECT c.id
FROM customers AS c
WHERE c.tenant_id = 1001
  AND EXISTS (
    SELECT 1
    FROM orders AS o
    WHERE o.customer_id = c.id
      AND o.status = 'CANCELLED'
  )`}},
		{group: "SQ02", claim: "NOT EXISTS does not have NOT IN NULL-contamination semantics", control: "unmatched event NULL mass", prior: "TestInternalWhatIfNotExistsUsesAntiJoinStrategy",
			profiles: [2]string{"anti-no-null", "anti-with-null"}, keys: []Key{K("events", "user_id", "event_type"), K("events", "user_id")}, agent: true,
			sql: [2]string{`SELECT c.id
FROM customers AS c
WHERE NOT EXISTS (
  SELECT 1
  FROM events AS e
  WHERE e.user_id = c.id
    AND e.event_type = 'purchase'
)`}},
		{group: "SQ03", claim: "Duplicate values in an IN subquery cannot multiply outer rows", control: "PAID membership NDV", prior: "membership candidate tests",
			profiles: [2]string{"in-high-ndv", "in-low-ndv"}, keys: []Key{K("orders", "status", "customer_id"), K("orders", "status")}, agent: true,
			sql: [2]string{`SELECT c.id
FROM customers AS c
WHERE c.id IN (
  SELECT o.customer_id
  FROM orders AS o
  WHERE o.status = 'PAID'
)`}},
		{group: "SQ04", claim: "NOT IN must keep its NULL-aware contract", control: "one inner NULL", prior: "TestInternalWhatIfNotInUsesNullAwareSemantics",
			profiles: [2]string{"not-in-null-free-data", "not-in-one-null"}, keys: []Key{K("events", "user_id")}, agent: true,
			sql: [2]string{`SELECT c.id
FROM customers AS c
WHERE c.id NOT IN (
  SELECT e.user_id
  FROM events AS e
)`}},
		{group: "SQ05", claim: "An uncorrelated scalar is evaluated once; the correlated form keeps repeated work", control: "scalar correlation", prior: "SCALAR_SUBQUERY_ONCE tests",
			profiles: [2]string{"sq05-shared"}, keys: []Key{K("orders", "tenant_id", "amount"), K("orders", "tenant_id")}, agent: false,
			sql: [2]string{`SELECT o.id
FROM orders AS o
WHERE o.amount > (
  SELECT AVG(x.amount)
  FROM orders AS x
  WHERE x.tenant_id = 1001
)`, `SELECT o.id
FROM orders AS o
WHERE o.amount > (
  SELECT AVG(x.amount)
  FROM orders AS x
  WHERE x.tenant_id = o.tenant_id
)`}},
		{group: "SQ06", claim: "A correlated subquery in the SELECT list is still whole-query work", control: "outer LIMIT", prior: "select-list scalar cost",
			profiles: [2]string{"sq06-shared"}, keys: []Key{K("orders", "customer_id", "amount"), K("orders", "customer_id")}, agent: true,
			sql: [2]string{`SELECT c.id,
       (SELECT SUM(o.amount)
        FROM orders AS o
        WHERE o.customer_id = c.id) AS total_amount
FROM customers AS c
WHERE c.tenant_id = 1001
ORDER BY c.id
LIMIT 1`, `SELECT c.id,
       (SELECT SUM(o.amount)
        FROM orders AS o
        WHERE o.customer_id = c.id) AS total_amount
FROM customers AS c
WHERE c.tenant_id = 1001
ORDER BY c.id
LIMIT 100`}},
		{group: "SQ07", claim: "A correlated scalar cannot pose as an outer constant range; AND and OR differ", control: "AND or OR", prior: "correlated scalar access tests",
			profiles: [2]string{"sq07-shared"}, keys: []Key{K("orders", "tenant_id"), K("orders", "customer_id", "amount"), K("orders", "amount")}, agent: false,
			sql: [2]string{`SELECT o.id
FROM orders AS o
WHERE o.tenant_id = 1001
  AND o.amount > (
    SELECT AVG(x.amount)
    FROM orders AS x
    WHERE x.customer_id = o.customer_id
  )
LIMIT 20`, `SELECT o.id
FROM orders AS o
WHERE o.tenant_id = 1001
   OR o.amount > (
     SELECT AVG(x.amount)
     FROM orders AS x
     WHERE x.customer_id = o.customer_id
   )
LIMIT 20`}},
		{group: "SQ08", claim: "A correlated Top-1 must satisfy the full order; LIMIT 1 is not a one-row read", control: "inner tie-break direction", prior: "index matrix 03",
			profiles: [2]string{"sq08-shared"}, keys: []Key{K("orders", "customer_id", "created_at"), K("orders", "customer_id", "created_at", "id", "amount")}, agent: true,
			sql: [2]string{`SELECT c.id,
       (SELECT o.amount
        FROM orders AS o
        WHERE o.customer_id = c.id
        ORDER BY o.created_at DESC, o.id DESC
        LIMIT 1) AS latest_amount
FROM customers AS c
WHERE c.tenant_id = 1001`, `SELECT c.id,
       (SELECT o.amount
        FROM orders AS o
        WHERE o.customer_id = c.id
        ORDER BY o.created_at DESC, o.id ASC
        LIMIT 1) AS latest_amount
FROM customers AS c
WHERE c.tenant_id = 1001`}},
		{group: "SQ09", claim: "Nested EXISTS adoption and benefit must be attributed to the correct level", control: "existing deepest key", prior: "nested EXISTS cost",
			profiles: [2]string{"nested-exists-missing-inner-index", "nested-exists-existing-inner-index"}, keys: []Key{K("orders", "customer_id", "tenant_id", "status"), K("order_items", "order_id", "sku_id")}, agent: true,
			sql: [2]string{`SELECT c.id, c.email
FROM customers AS c
WHERE c.tenant_id = 1001
  AND EXISTS (
    SELECT 1
    FROM orders AS o
    WHERE o.customer_id = c.id
      AND o.tenant_id = c.tenant_id
      AND o.status = 'PAID'
      AND EXISTS (
        SELECT 1
        FROM order_items AS i
        WHERE i.order_id = o.id
          AND i.sku_id = 9001
      )
  )
ORDER BY c.id
LIMIT 50`}},
		{group: "SQ10", claim: "Filter and join candidates inside an IN subquery JOIN cannot be dropped", control: "price expression wrapper", prior: "TestNestedJoinGeneratesPriceLookupCandidate",
			profiles: [2]string{"sq10-shared"}, keys: []Key{K("order_items", "price", "order_id"), K("order_items", "order_id", "price"), K("orders", "status", "customer_id")}, agent: false,
			sql: [2]string{`SELECT c.id
FROM customers AS c
WHERE c.id IN (
  SELECT o.customer_id
  FROM orders AS o
  JOIN order_items AS i ON i.order_id = o.id
  WHERE o.status = 'PAID'
    AND i.price BETWEEN 18 AND 33
)`, `SELECT c.id
FROM customers AS c
WHERE c.id IN (
  SELECT o.customer_id
  FROM orders AS o
  JOIN order_items AS i ON i.order_id = o.id
  WHERE o.status = 'PAID'
    AND ABS(i.price) BETWEEN 18 AND 33
)`}},
		{group: "SQ11", claim: "The same physical table is not a correlated reference", control: "outer reference or literal", prior: "TestSubqueryCorrelationRespectsRelationOccurrence",
			profiles: [2]string{"sq11-shared"}, keys: []Key{K("orders", "tenant_id", "priority")}, agent: false,
			sql: [2]string{`SELECT o.id
FROM orders AS o
WHERE o.id IN (
  SELECT x.id
  FROM orders AS x
  WHERE x.tenant_id = o.tenant_id
    AND x.priority >= 90
)`, `SELECT o.id
FROM orders AS o
WHERE o.id IN (
  SELECT x.id
  FROM orders AS x
  WHERE x.tenant_id = 1001
    AND x.priority >= 90
)`}},
		{group: "SQ12", claim: "A derived-table LIMIT is a predicate-pushdown barrier", control: "producer LIMIT", prior: "TestExpressionSubqueryPreservesLimitBarrier",
			profiles: [2]string{"sq12-shared"}, keys: []Key{K("orders", "tenant_id", "created_at"), K("orders", "tenant_id", "priority")}, agent: true,
			sql: [2]string{`SELECT d.id
FROM (
  SELECT id, priority, created_at
  FROM orders
  WHERE tenant_id = 1001
  ORDER BY created_at DESC
) AS d
WHERE d.priority >= 90`, `SELECT d.id
FROM (
  SELECT id, priority, created_at
  FROM orders
  WHERE tenant_id = 1001
  ORDER BY created_at DESC
  LIMIT 100
) AS d
WHERE d.priority >= 90`}},
		{group: "SQ13", claim: "Nested HAVING must degrade explicitly under the existing contract", control: "nested HAVING", prior: "TestAggregateBoundaries",
			profiles: [2]string{"sq13-shared"}, keys: []Key{K("orders", "status", "customer_id", "amount"), K("orders", "status", "customer_id")}, agent: true,
			sql: [2]string{`SELECT d.customer_id
FROM (
  SELECT customer_id, SUM(amount) AS total
  FROM orders
  WHERE status = 'PAID'
  GROUP BY customer_id
) AS d`, `SELECT d.customer_id
FROM (
  SELECT customer_id, SUM(amount) AS total
  FROM orders
  WHERE status = 'PAID'
  GROUP BY customer_id
  HAVING SUM(amount) > 1000
) AS d`}},
		{group: "SQ14", claim: "A multi-consumer CTE keeps its source; an equivalent physical action is not recommended twice", control: "second CTE consumer", prior: "cte_semantics_test.go",
			profiles: [2]string{"sq14-shared"}, keys: []Key{K("orders", "tenant_id", "priority"), K("orders", "tenant_id", "priority", "customer_id")}, agent: false,
			sql: [2]string{`WITH tenant_orders AS (
  SELECT id, customer_id, priority, created_at
  FROM orders
  WHERE tenant_id = 1001
)
SELECT id, customer_id
FROM tenant_orders
WHERE priority >= 90`, `WITH tenant_orders AS (
  SELECT id, customer_id, priority, created_at
  FROM orders
  WHERE tenant_id = 1001
)
SELECT id, customer_id
FROM tenant_orders
WHERE priority >= 90
UNION ALL
SELECT id, customer_id
FROM tenant_orders
WHERE priority < 10`}},
		{group: "G01", claim: "A complete grouping order is not the same as an unbound middle key", control: "existing middle key", prior: "whole_query_work_test.go",
			profiles: [2]string{"g01-group-contiguous", "g01-group-interrupted"}, keys: []Key{K("orders", "tenant_id", "customer_id"), K("orders", "tenant_id", "status", "customer_id")}, agent: true,
			sql: [2]string{`SELECT customer_id, COUNT(*) AS n
FROM orders
WHERE tenant_id = 1001
GROUP BY customer_id`}},
		{group: "G02", claim: "A scalar aggregate over empty input still returns one row", control: "selected tenant empty", prior: "whole_query_work_test.go",
			profiles: [2]string{"g02-scalar-nonempty", "g02-scalar-empty"}, keys: []Key{K("orders", "tenant_id"), K("orders", "tenant_id", "amount")}, agent: false,
			sql: [2]string{`SELECT COUNT(*) AS n, SUM(amount) AS total,
       MIN(amount) AS lo, MAX(amount) AS hi
FROM orders
WHERE tenant_id = 1001`}},
		{group: "G03", claim: "DISTINCT depends on duplicate degree and is not an ordinary projection", control: "filtered duplicate degree", prior: "whole_query_work_test.go",
			profiles: [2]string{"g03-distinct-high-ndv", "g03-distinct-low-ndv"}, keys: []Key{K("orders", "tenant_id"), K("orders", "tenant_id", "customer_id")}, agent: true,
			sql: [2]string{`SELECT DISTINCT customer_id
FROM orders
WHERE tenant_id = 1001`}},
		{group: "G04", claim: "UNION ALL and UNION have different duplicate semantics", control: "UNION duplicate policy", prior: "index matrix 16/17",
			profiles: [2]string{"g04-shared"}, keys: []Key{K("orders", "status"), K("orders", "status", "customer_id")}, agent: true,
			sql: [2]string{`SELECT customer_id FROM orders WHERE status = 'PAID'
UNION ALL
SELECT customer_id FROM orders WHERE status = 'PENDING'`, `SELECT customer_id FROM orders WHERE status = 'PAID'
UNION
SELECT customer_id FROM orders WHERE status = 'PENDING'`}},
		{group: "G05", claim: "A branch-local order cannot stand in for the top-level order", control: "global Top-N", prior: "index matrix 16/17",
			profiles: [2]string{"g05-shared"}, keys: []Key{K("orders", "status", "created_at")}, agent: false,
			sql: [2]string{`(SELECT id, created_at FROM orders WHERE status = 'PAID'
 ORDER BY created_at DESC, id DESC LIMIT 20)
UNION ALL
(SELECT id, created_at FROM orders WHERE status = 'PENDING'
 ORDER BY created_at DESC, id DESC LIMIT 20)`, `(SELECT id, created_at FROM orders WHERE status = 'PAID'
 ORDER BY created_at DESC, id DESC LIMIT 20)
UNION ALL
(SELECT id, created_at FROM orders WHERE status = 'PENDING'
 ORDER BY created_at DESC, id DESC LIMIT 20)
ORDER BY created_at DESC, id DESC LIMIT 20`}},
		{group: "G06", claim: "Window ordering and the final order are two separate requirements", control: "existing window key order", prior: "global_cost_subquery_set_window_test.go",
			profiles: [2]string{"g06-window-compatible", "g06-window-interleaved"}, keys: []Key{K("events", "tenant_id", "event_type", "user_id", "occurred_at"), K("events", "tenant_id", "event_type", "occurred_at", "user_id")}, agent: true,
			sql: [2]string{`SELECT tenant_id, user_id, occurred_at, id,
       ROW_NUMBER() OVER (
         PARTITION BY tenant_id, user_id
         ORDER BY occurred_at DESC, id DESC
       ) AS rn
FROM events
WHERE tenant_id = 1001 AND event_type = 'purchase'
ORDER BY rn, user_id, id
LIMIT 20`}},
		{group: "G07", claim: "Duplicate order keys make the ROWS and RANGE frame difference visible", control: "window order peers", prior: "global_cost_subquery_set_window_test.go",
			profiles: [2]string{"g07-shared"}, keys: []Key{K("events", "tenant_id", "user_id", "occurred_at")}, agent: false,
			sql: [2]string{`SELECT id, occurred_at,
       SUM(id) OVER (
         PARTITION BY tenant_id, user_id ORDER BY occurred_at
         ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW
       ) AS rows_sum,
       SUM(id) OVER (
         PARTITION BY tenant_id, user_id ORDER BY occurred_at
         RANGE BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW
       ) AS range_sum
FROM events
WHERE tenant_id = 1001 AND user_id = 2000
ORDER BY occurred_at, id`}},
		{group: "G08", claim: "Aggregate syntax support boundaries must be explicit and apply recursively", control: "DISTINCT aggregate", prior: "TestAggregateBoundaries",
			profiles: [2]string{"g08-shared"}, keys: []Key{K("orders", "tenant_id", "customer_id", "amount")}, agent: true,
			sql: [2]string{`SELECT customer_id, SUM(amount) AS total
FROM orders WHERE tenant_id = 1001
GROUP BY customer_id ORDER BY total DESC`, `SELECT customer_id, SUM(DISTINCT amount) AS total
FROM orders WHERE tenant_id = 1001
GROUP BY customer_id ORDER BY total DESC`}},
		{group: "P01", claim: "A multi-value IN does not give a sort suffix global order", control: "IN prefix cardinality", prior: "index matrix 03",
			profiles: [2]string{"p01-shared"}, keys: []Key{K("orders", "tenant_id", "status", "created_at"), K("orders", "tenant_id", "created_at", "status")}, agent: true,
			sql: [2]string{`SELECT id, created_at FROM orders
WHERE tenant_id = 7 AND status IN ('PAID')
ORDER BY created_at DESC LIMIT 20`, `SELECT id, created_at FROM orders
WHERE tenant_id = 7 AND status IN ('PAID', 'PENDING')
ORDER BY created_at DESC LIMIT 20`}},
		{group: "P02", claim: "Adding NULL to a positive IN list preserves the match set", control: "NULL in an IN list", prior: "IN selectivity",
			profiles: [2]string{"p02-shared"}, keys: []Key{K("orders", "tenant_id", "customer_id")}, agent: false,
			sql: [2]string{`SELECT id FROM orders
WHERE tenant_id = 7 AND customer_id IN (101, 102)`, `SELECT id FROM orders
WHERE tenant_id = 7 AND customer_id IN (101, 102, NULL)`}},
		{group: "P03", claim: "The IN probe threshold changes the evidence source, not SQL semantics", control: "IN dive boundary", prior: "index_dive_test.go",
			profiles: [2]string{"p03-shared"}, keys: []Key{K("orders", "tenant_id", "customer_id", "created_at"), K("orders", "tenant_id", "created_at", "customer_id")}, agent: false,
			sql: [2]string{`SELECT id FROM orders
WHERE tenant_id = 7 AND customer_id IN (101, 102, 103)
  AND created_at >= '2026-01-01 00:00:00'`, `SELECT id FROM orders
WHERE tenant_id = 7 AND customer_id IN (101, 102, 103, 104)
  AND created_at >= '2026-01-01 00:00:00'`}},
		{group: "P04", claim: "A literal LIKE prefix and a leading wildcard have different range evidence", control: "LIKE anchoring", prior: "index matrix 14",
			profiles: [2]string{"p04-shared"}, keys: []Key{K("customers", "tenant_id", "email"), K("customers", "email", "tenant_id")}, agent: true,
			sql: [2]string{`SELECT id, email FROM customers
WHERE tenant_id = 7 AND email LIKE 'u012%'`, `SELECT id, email FROM customers
WHERE tenant_id = 7 AND email LIKE '%012%'`}},
		{group: "P05", claim: "Overlapping same-column intervals in a nested OR cannot be counted twice", control: "interval overlap", prior: "index matrix 14",
			profiles: [2]string{"p05-shared"}, keys: []Key{K("orders", "tenant_id", "priority"), K("orders", "priority", "tenant_id")}, agent: false,
			sql: [2]string{`SELECT id FROM orders
WHERE tenant_id = 7
  AND (priority BETWEEN 0 AND 9 OR priority BETWEEN 90 AND 99)`, `SELECT id FROM orders
WHERE tenant_id = 7
  AND (priority BETWEEN 0 AND 9 OR priority BETWEEN 5 AND 14)`}},
		{group: "P06", claim: "A half-open time range and an empty interval keep endpoint semantics", control: "exclusive upper endpoint", prior: "index matrix 13",
			profiles: [2]string{"p06-shared"}, keys: []Key{K("orders", "tenant_id", "created_at"), K("orders", "created_at", "tenant_id")}, agent: false,
			sql: [2]string{`SELECT id FROM orders
WHERE tenant_id = 7
  AND created_at >= '2026-01-01 00:00:00'
  AND created_at <  '2026-01-02 00:00:00'`, `SELECT id FROM orders
WHERE tenant_id = 7
  AND created_at >= '2026-01-01 00:00:00'
  AND created_at <  '2026-01-01 00:00:00'`}},
		{group: "P07", claim: "NULL-safe equality must use the correct NULL mass", control: "null-safe right operand", prior: "index matrix 18",
			profiles: [2]string{"p07-shared"}, keys: []Key{K("events", "tenant_id", "user_id")}, agent: true,
			sql: [2]string{`SELECT id FROM events
WHERE tenant_id = 7 AND user_id <=> 101`, `SELECT id FROM events
WHERE tenant_id = 7 AND user_id <=> NULL`}},
		{group: "P08", claim: "NULL inside NOT IN changes the WHERE three-valued logic", control: "NULL in NOT IN list", prior: "NOT IN subquery coverage",
			profiles: [2]string{"p08-shared"}, keys: []Key{K("orders", "tenant_id", "status"), K("orders", "tenant_id")}, agent: false,
			sql: [2]string{`SELECT id FROM orders
WHERE tenant_id = 7 AND status NOT IN ('CANCELLED')`, `SELECT id FROM orders
WHERE tenant_id = 7 AND status NOT IN ('CANCELLED', NULL)`}},
		{group: "P09", claim: "A string-to-numeric comparison cannot reuse string point-lookup evidence", control: "string or numeric comparison", prior: "implicit-conversion rules",
			profiles: [2]string{"p09-shared"}, keys: []Key{K("customers", "email")}, agent: true,
			sql: [2]string{`SELECT id FROM customers WHERE email = '123'`, `SELECT id FROM customers WHERE email = 123`}},
		{group: "P10", claim: "A composite row comparison keeps lexicographic order and boundary ties", control: "row comparison timestamp ties", prior: "index matrix 03",
			profiles: [2]string{"tuple-boundary-without-ties", "tuple-boundary-with-ties"}, keys: []Key{K("orders", "tenant_id", "created_at"), K("orders", "tenant_id", "created_at", "id")}, agent: true,
			sql: [2]string{`SELECT id, created_at FROM orders
WHERE tenant_id = 7
  AND (created_at, id) > ('2026-01-01 00:00:00', 500)
ORDER BY created_at, id LIMIT 20`}},
		{group: "P11", claim: "A nullable unique composite key has a conditional single-row bound", control: "nullable unique key binding", prior: "index matrix 18",
			profiles: [2]string{"p11-shared"}, keys: []Key{K("customers", "tenant_id")}, agent: false,
			sql: [2]string{`SELECT id FROM customers
WHERE tenant_id = 7 AND email = 'u7@example.test'`, `SELECT id FROM customers
WHERE tenant_id = 7 AND email IS NULL`}},
		{group: "P12", claim: "An index hint constrains whole-query evaluation and benefit adoption", control: "IGNORE INDEX", prior: "index matrix 12",
			profiles: [2]string{"p12-shared"}, keys: []Key{K("orders", "tenant_id", "created_at", "status")}, agent: true,
			sql: [2]string{`SELECT id, created_at FROM orders
WHERE tenant_id = 7 AND status = 'PAID'
ORDER BY created_at DESC LIMIT 20`, `SELECT id, created_at FROM orders IGNORE INDEX (idx_tenant_status_created)
WHERE tenant_id = 7 AND status = 'PAID'
ORDER BY created_at DESC LIMIT 20`}},
		{group: "P13", claim: "A changed collation cannot unconditionally reuse the original string evidence", control: "explicit collation", prior: "implicit-conversion rules",
			profiles: [2]string{"p13-shared"}, keys: []Key{K("customers", "email")}, agent: false,
			sql: [2]string{`SELECT id FROM customers
WHERE email COLLATE utf8mb4_general_ci = 'UserA@example.test'`, `SELECT id FROM customers
WHERE email COLLATE utf8mb4_bin = 'UserA@example.test'`}},
		{group: "P14", claim: "Prefix indexes and full string indexes have different evidence bounds", control: "physical prefix length", prior: "index matrix 11",
			profiles: [2]string{"physical-email-full-key", "physical-email-prefix8-key"}, keys: []Key{K("customers", "email")}, agent: false,
			sql: [2]string{`SELECT email FROM customers
WHERE email = 'abcdefgh001@example.test'`}},
		{group: "P15", claim: "Index visibility absent from the catalog cannot invent a baseline difference", control: "physical index visibility", prior: "index matrix 12",
			profiles: [2]string{"physical-serving-index-visible", "physical-serving-index-invisible"}, keys: []Key{K("orders", "tenant_id", "status", "created_at")}, agent: false,
			sql: [2]string{`SELECT id, created_at FROM orders
WHERE tenant_id = 7 AND status = 'PAID'
ORDER BY created_at DESC LIMIT 20`}},
		{group: "P16", claim: "Physical key direction cannot be replaced by the query sort direction", control: "physical mixed key directions", prior: "index matrix 03",
			profiles: [2]string{"physical-mixed-direction-key", "physical-all-ascending-key"}, keys: []Key{K("orders", "tenant_id", "created_at", "priority")}, agent: false,
			sql: [2]string{`SELECT id, created_at, priority FROM orders
WHERE tenant_id = 7
ORDER BY created_at DESC, priority ASC LIMIT 20`}},
		{group: "P17", claim: "A generated-column index needs a real definition and an expression match", control: "generated column design", prior: "Demo DATE(created_at)",
			profiles: [2]string{"generated-date-defined", "generated-date-absent"}, keys: []Key{K("orders", "tenant_id", "created_at")}, agent: false,
			sql: [2]string{`SELECT id FROM orders
WHERE tenant_id = 7 AND DATE(created_at) = '2026-01-02'`}},
		{group: "P18", claim: "Key-width legality depends on the visible encoding and the real constraint", control: "character encoding width", prior: "index matrix 18",
			profiles: [2]string{"key-width-single-byte", "key-width-four-byte"}, keys: []Key{K("customers", "email")}, agent: false,
			sql: [2]string{`SELECT id FROM customers WHERE email = 'review@example.test'`}},
	}
}

func reviewCases() []Scenario {
	var out []Scenario
	for _, p := range reviewPairs() {
		for i, suffix := range []string{"A", "B"} {
			profile, sql := p.profiles[i], p.sql[i]
			if profile == "" {
				profile = p.profiles[0]
			}
			if sql == "" {
				sql = p.sql[0]
			}
			r := &ReviewCase{Group: p.group, Prior: p.prior, Alternate: i == 1}
			s := Scenario{
				ID: p.group + "-" + suffix, Claim: p.claim, Control: p.control,
				Profile: profile, SQL: sql, Keys: p.keys, Agent: p.agent, Component: true,
				Role: []string{"positive", "negative"}[i], Expect: p.claim, Review: r,
			}
			switch s.ID {
			case "SQ13-B":
				r.Unsupported = "HAVING cardinality"
			case "G08-B":
				r.Unsupported = "DISTINCT aggregate state"
			}
			switch p.group {
			case "SQ04":
				r.DeferredFix = "Agent omits events(user_id) as a covering scan candidate for NOT IN"
			case "P10":
				r.Capability = "row comparison uses scalar selectivity fallback"
			case "P13":
				r.Capability = "explicit COLLATE expression is not mapped to histogram evidence"
			case "P14":
				r.Capability = "index column prefix length absent from this catalog snapshot"
			case "P15":
				r.Capability = "per-index visibility absent from production metadata"
			case "P16":
				r.Capability = "per-key physical direction absent from this catalog snapshot"
			case "P17":
				r.Capability = "automatic DATE to generated column matching outside current contract"
			case "P18":
				r.Capability = "complete applicable key-byte limit unavailable"
			}
			s.Tables = reviewTables(sql)
			s.Baseline = s.CatalogID()
			out = append(out, s)
		}
	}
	return append(out, reviewBoundaries()...)
}

func reviewTables(sql string) []string {
	var out []string
	for _, t := range tables {
		// The registered SQL uses the four unquoted catalog names. The data
		// gate checks this declaration against the bound physical relations.
		sqlWords := strings.FieldsFunc(sql, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r == '_')
		})
		for _, word := range sqlWords {
			if word == t.name {
				out = append(out, word)
				break
			}
		}
	}
	return out
}

func reviewBoundaries() []Scenario {
	var out []Scenario
	add := func(group, name, sql, unsupported string, keys ...Key) {
		for _, p := range reviewPairs() {
			if p.group == group {
				s := Scenario{ID: fmt.Sprintf("%s-%s", group, name), Role: "boundary", Claim: p.claim,
					Control: name, Profile: p.profiles[0], SQL: sql, Keys: keys, Expect: p.claim, Component: true,
					Review: &ReviewCase{Group: group, Prior: p.prior, Unsupported: unsupported}}
				s.Tables = reviewTables(sql)
				s.Baseline = s.CatalogID()
				out = append(out, s)
				return
			}
		}
		panic("unknown boundary group " + group)
	}
	add("J07", "detail-order", `SELECT o.id, i.id, i.price
FROM orders AS o
JOIN order_items AS i ON i.order_id = o.id
WHERE o.tenant_id = 1001 AND o.status = 'PAID'
ORDER BY i.price DESC, o.id DESC, i.id DESC
LIMIT 20`, "", K("order_items", "order_id", "price"))
	add("P14", "prefix-like", `SELECT email FROM customers
WHERE email LIKE 'abcdefgh%'
ORDER BY email`, "", K("customers", "email"))
	out[len(out)-1].Review.Capability = "index column prefix length absent from this catalog snapshot"
	add("P17", "direct-column", "SELECT id FROM orders WHERE tenant_id = 7 AND created_date = '2026-01-02'", "", K("orders", "tenant_id", "created_at"))
	add("P11", "tenant-only", "SELECT id FROM customers WHERE tenant_id = 7", "", K("customers", "tenant_id"))
	g := K("orders", "tenant_id", "customer_id", "amount")
	add("G08", "wrapped", "SELECT customer_id, COALESCE(SUM(amount),0) AS total FROM orders WHERE tenant_id = 1001 GROUP BY customer_id ORDER BY total DESC", "direct aggregate projections", g)
	add("G08", "expression-order", "SELECT customer_id, SUM(amount) AS total FROM orders WHERE tenant_id = 1001 GROUP BY customer_id ORDER BY SUM(amount) DESC", "projected alias", g)
	add("G08", "having", "SELECT customer_id, SUM(amount) AS total FROM orders WHERE tenant_id = 1001 GROUP BY customer_id HAVING SUM(amount)>1000 ORDER BY total DESC", "HAVING cardinality", g)
	add("G08", "nested-distinct", "SELECT d.customer_id FROM (SELECT customer_id, SUM(DISTINCT amount) AS total FROM orders WHERE tenant_id = 1001 GROUP BY customer_id) AS d", "DISTINCT aggregate state", g)
	return out
}
