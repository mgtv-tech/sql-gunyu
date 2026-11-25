# MySQL Cost Engine Refactoring Specification: Correlated Subqueries, Ordering, and LIMIT

**Status: Implemented.** This specification establishes the architecture for the `pkg/mysql/cost/` whole-query index recommendation model. The core objective is to enable the optimizer to compare two distinct plan classes under the same candidate physical design: plans that minimize total processing work, and plans that minimize the work required to produce the first $N$ rows in a requested order. The SQ09 benchmark query serves as the driving design case.

The refactoring follows a three-stage roadmap: **Physical Order Properties & Candidate Retention $\to$ Input-Specific Early-Stopping Work Estimation $\to$ Bounded Semijoin Normalization & Enumeration**. The first stage is derived in a read-only manner from the plan tree with minimal regression risk. All stages obey a fundamental invariant: *before pruning competing candidates, the planner must retain any path that could win due to ancestor ordering requirements, row goals (LIMIT), or parameterized outer bindings.*

---

## 1. Design Constraints Established by SQ09

```sql
SELECT c.id, c.email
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
        WHERE i.order_id = o.id AND i.sku_id = 9001
      )
  )
ORDER BY c.id
LIMIT 50
```

Both test scenarios share this query text. In both, the customer table has `customers(tenant_id)`. Scenario B additionally has the detail key `order_items(order_id, sku_id)`. Evaluating the addition of the order key `orders(customer_id, tenant_id, status)` across both designs isolates the impact of the deepest access path on middle-tier index benefit. (See [Scenario Definitions](../../../tests/mysql/indexmatrix/review_cases.go)).

| Evidence | Observed Result | Requirement for Refactoring |
|---|---|---|
| SQ09-B, MySQL 8.0.36, Live Replay (2026-11-22 snapshot) | Baseline scans orders, joins, de-duplicates, and sorts. Adding the candidate order key enables an ordered scan on `customers` for 50 rows, with exactly 50 probes each into orders and items. Output remains 50 rows; median wall-clock drops from 182.6 ms to 1.02 ms; handler read counts drop from 305,002 to 150. | The customer-driven candidate must represent middle-tier parameterized lookups, deep existence tests, and outer early-stopping. |
| SQ09-A, Same Replay (2026-11-22 snapshot) | Deep detail key is absent. Adding the order key alone eliminates filesort, but median runtime only drops from ~71 ms to ~69 ms. | Each physical design must independently price both probe levels. Combinations must verify adoption positions and marginal benefit for each added index. |
| Legacy Offline Model vs. Current Tree (2026-11-25) | The legacy model generated the order key, but evaluated B's candidate total cost as 37,044 $\to$ 50,323 (worse). In the current tree (verified 2026-11-25 offline), the quantified Agent recommendation evaluates B's candidate: internal model cost drops from 147,285.54 to 195.69, and estimated rows examined drop from 576,158 to 556, producing identical 50 output rows and emitting DDL `CREATE INDEX idx_orders_customer_i_tenant_id_status ON index_fixture.orders (customer_id, tenant_id, status)`. | Preserve restored recommendations and their attribution. Internal model work units (`INTERNAL_COST_UNIT`), estimated rows examined, storage engine handler read counts, and wall-clock times must be explicitly qualified in their respective native units. |

The replay records session delta counters for `Handler_read_key`, `Handler_read_next`, `Handler_read_prev`, and `Handler_read_rnd_next`. Candidate B's 150 reads comprise 101 key reads and 49 next reads, measuring storage engine requests during live replay (median wall-clock drops from 182.6 ms to 1.02 ms). In contrast, the 556 examined rows and 195.69 cost represent internal model cumulative row processing and work estimates (`INTERNAL_COST_UNIT`), not MySQL native EXPLAIN cost or live wall-clock runtime.

---

## 2. Root Causes of Candidate Pruning in Legacy Implementation

| Subsystem | Legacy Behavior | Required Architectural Change |
|---|---|---|
| **Subqueries** | `attachOneSubqueryPlan` optimizes the inner query block in isolation. When encountering nested operators, general single-table parameterized lookups are bypassed. Dedicated `buildFlattenedNestedExistsPlan` exits early on success, retaining only the first customer correlation on reverse lookups. | Generate candidates for the **entire right subtree** with external correlation parameters, admitting both customer-driven and order-driven paths into whole-query cost comparison. Avoid isolated heuristics that omit intermediate bindings or deep probe work. (See [Subquery Optimizer](../../../pkg/mysql/cost/subquery_optimizer.go)). |
| **Ordering** | Plan properties (`PhysicalProperties.Ordering`), NLJ/FirstMatch outer order propagation, and order-aware join memos exist. However, single-table ordered path comparison excluded blocks with subqueries, and subsequent sort elimination skipped single-outer-table query blocks. | Introduce ordering requirements before base access path selection. Otherwise, even if order preservation is provable downstream, pruned index scans on the driver cannot be recovered. (See [Plan Properties](../../../pkg/mysql/cost/plan.go), [Query Optimizer](../../../pkg/mysql/cost/query_optimizer.go), [Join Ordering](../../../pkg/mysql/cost/join_ordering.go)). |
| **LIMIT** | `buildLimitPlanWithCostPolicy` only restricted leaf prefix statistics updates when child nodes were absent. While compound plans supported startup vs. run cost amortization, activation depended on specific call sites, lacking uniform input consumption tracking. | Model read volume and probe invocations per operator and input stream, distinguishing one-time startup, repeated startup, short-circuit on hit, and exhaustive traversal on miss. (See [Query Optimizer](../../../pkg/mysql/cost/query_optimizer.go), [Plan Model](../../../pkg/mysql/cost/plan.go)). |

The new algorithm resides in `pkg/mysql/cost/`, reusing bound ASTs, `VirtualTable`, and metadata snapshots. A single read-only transformation is performed at entry and shared across baseline and hypothetical designs. The recommendation mode continues to use `WholeQueryCost`, while native EXPLAIN calibration maintains its own estimation semantics. (See [VirtualTable](../../../pkg/mysql/explain/virtual_table.go), [Field Binding](../../../pkg/mysql/parser/fix_fields.go), [Whole-Query Cost](../../../pkg/mysql/cost/whole_query_cost.go)).

---

## 3. Physical Order Properties and Candidate Retention

An index provides physical ordering when its leading keys match the `ORDER BY` list in direction and collation, or when prefix equality predicates fix the variance of preceding keys. For example, `WHERE tenant_id = 1001 ORDER BY id` can leverage index `(tenant_id, id)`. In contrast, `WHERE tenant_id IN (1, 2)` produces interleaved ranges that break global ordering without explicit sorting.

When an ancestor operator requires ordering, candidate generation and pruning must satisfy:
1. **Never prune order-providing paths before global plan comparison**: A full table scan or non-covering range scan that requires a downstream `filesort` may appear cheaper locally, but can lose to an order-providing index once Top-N LIMIT early stopping is accounted for.
2. **Order preservation across joins**: Nested Loop Join (NLJ) and FirstMatch preserve the iteration order of the outer relation. The driver relation's physical ordering properties must propagate up the plan tree.
3. **Compound sort elimination with constants**: When equality predicates bind preceding columns to constants, an index whose suffix matches the remaining ordering columns must be recognized as order-providing.

---

## 4. Input-Specific Early-Stopping Work Estimation

When a query specifies `ORDER BY ... LIMIT N`, execution can terminate early once $N$ qualifying rows have been produced.

### 4.1 Cost Formulation
Let $C_{\text{startup}}$ be the startup cost, $C_{\text{run}}$ be the total processing cost, $R_{\text{total}}$ be the total input rows, and $S_{\text{filter}}$ be the cumulative selectivity of post-index predicates. The estimated rows examined to obtain $N$ output rows is:

$$\text{RowsExamined} = \min\left(R_{\text{total}}, \frac{N}{S_{\text{filter}}}\right)$$

The discounted execution cost becomes:

$$\text{Cost} = C_{\text{startup}} + C_{\text{run}} \times \left(\frac{\text{RowsExamined}}{R_{\text{total}}}\right)$$

### 4.2 Guardrails and Fallbacks
1. **Filesort Invalidation**: If the plan cannot provide physical ordering and must perform a Filesort, early stopping does not apply to input row reads—all input rows must be read into the sort buffer (except when Top-N priority queue optimization applies, which still requires reading all input rows).
2. **`SQL_CALC_FOUND_ROWS`**: When present, the engine must count all matching rows. Early stopping is completely disabled, and full scan costs are retained.
3. **Uniform Distribution Assumption**: Early-stopping estimates assume matching rows are uniformly distributed across the index range. When skew is suspected, conservative bounds must be evaluated.

---

## 5. Bounded Semijoin Normalization & Right-Subtree Enumeration

For `EXISTS (SELECT 1 FROM ...)` and `IN (SELECT ...)`, the optimizer evaluates semijoin strategies:

1. **FirstMatch**: Short-circuits inner relation scanning on the first matching tuple for each outer row. Preserves outer ordering.
2. **LooseScan**: Leverages inner index grouping to read the first key occurrence, driving the outer table.
3. **DuplicateWeedout**: Joins relations normally and uses a temporary table or bitset to eliminate duplicate outer rows. Breaks outer ordering unless explicit sorting is applied.
4. **Materialization**: Evaluates the subquery into a hash index temporary table.

### 5.1 Multi-Level Parameterized Right Subtree
For multi-level correlated existence checks (such as customer $\to$ orders $\to$ order_items), the planner models the right subtree as a parameterized probe pipeline:
- Each outer row invokes an index lookup on `orders(customer_id, tenant_id, status)`.
- Each matching order invokes an index lookup on `order_items(order_id, sku_id)`.
- If both probes succeed, the customer row is emitted immediately, short-circuiting further order scans for that customer.

---

## 6. Migration Stages and Acceptance Verification

| Phase | Scope | Exit Gate |
|---|---|---|
| **0. Baseline & Calibration** | Freeze SQ09-A/B outputs; distinguish EXPLAIN calibration from whole-query recommendations; record candidate generation, pruning reasons, and order origin. | Trace differences to binding, enumeration, order proof, early-stop estimation, or publication policy. |
| **1. Order Properties** | Read-only derivation on existing plan tree; enable property-aware candidate retention on scans, filters, and serial NLJ/FirstMatch. | Constant prefix and reverse scans eliminate sorting; mismatched directions, truncated indexes, and partitioned scans retain sorting. |
| **2. Early-Stopping Cost** | Connect input-specific estimation to ordered scans, filters, and correlated probes; cover hash build/probe and blocking boundaries. | Work is monotonic with row demand; startup, miss, and full-build assertions pass; identical logical output across physical designs. |
| **3. Semijoin Enumeration** | Migrate single-level EXISTS/IN, support multi-level parameterized subtrees, and enable LooseScan/Weedout with strict budget bounds ($\le 5$ tables). | B recommends order key via standard Agent entry; A differentiates order key vs. combination without zero-benefit keys; self-join and multi-branch regressions pass. |
| **4. Deprecate Dedicated Paths** | Retire specialized `orderedNestedExistsLimit` branches; enforce model version cache isolation. | Independent semantic, adoption, and direction verification passes with old paths disabled; all Golden diffs map to general rules. |

---

## 7. Verification Commands

```bash
# Unit verification for cost package
go test ./pkg/mysql/cost -count=1

# Specific matrix case verification
INDEX_CASE=SQ09 go test ./pkg/mysql/optimizer -run '^TestWholeQueryIndexRecommendationMatrix$' -count=1
INDEX_CASE=SQ09 go test ./pkg/mysql -run '^TestAgentIndexRecommendationMatrix$' -count=1

# Full offline matrix
make test-mysql-offline
```
