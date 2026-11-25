---
title: Cost-Driven Index Recommendation - Subsystem Implementation
status: Implemented offline; verified across candidate, access, cost, and report layers
last_verified: 2026-10-29
---

# Cost-Driven Index Recommendation: Subsystem Implementation

This document provides a comprehensive technical reference for the four core
subsystems comprising the cost-driven index recommendation architecture in `sql-gunyu`.

---

## 1. Candidate Generation and Bounded Search

### 1.1 Removal of NDV-Based Admission Vetoes

Historically, candidate admission rejected single-column and composite index
candidates whose distinct ratio (`NDV / table_rows`) fell below `MinColumnSelectivity`
(default `0.05` or 5%).

- **Deprecation**: `MinColumnSelectivity` in `pkg/mysql/optimizer/types.go` is deprecated
  for candidate admission. It remains parseable for configuration backward compatibility,
  but omitted, zero, or custom values have no filtering effect during admission.
- **Cost-Driven Admission**: Structurally legal candidates (single-column equality/IN,
  composite shapes, JOIN lookups) are admitted directly to what-if cost evaluation.
  Low NDV remains statistical input to selectivity and ordering, not an admission veto.
- **Structural Guards Retained**: Engine capability checks, unsupported column types
  (e.g., JSON columns), maximum index key lengths, expression validity, and exact duplicate
  matching remain active guards against illegal indexes.

### 1.2 Bounded Shape Generation (`index_patterns.go`)

Candidate generation in `pkg/mysql/cost/index_patterns.go` and
`pkg/mysql/optimizer/candidate_sources.go` creates deterministic physical candidate
shapes from bound query roles:

- **Input Roles**: Extracts bound equality keys, range conjuncts, JOIN lookup keys,
  ordering columns, and projection/residual payload fields.
- **Generation Limits**:
  - Emits at most 16 candidate shapes per conjunct.
  - Considers at most 3 range leaders.
  - Respects `MaxIndexColumns` (default 5).
  - Existing ESR/ERS (Equality-Sort-Range / Equality-Range-Sort) families contribute
    at most 6 shapes per conjunct.
  - Normal DNF construction caps conjuncts at 64; no unbounded combinatorial expansion
    is performed.
- **Competing Shape Families**:
  - *Narrow indices*: Single-column or minimal prefix lookups.
  - *JOIN-first indices*: Join keys leading equality filters.
  - *Filter-first indices*: Local equality filters leading join keys.
  - *Order-first Top-N indices* place ordering keys between equality and `IN`
    keys for simple `ORDER BY ... LIMIT` queries with positive `IN` predicates.
    The same shapes enter what-if for single-value and multi-value lists. The
    current values affect ordering proof and work estimates.
  - *Covering payload indices*: Appending residual filter or projected columns.
- **Range & Gap Termination**: A trailing column placed after an open range or an
  unconstrained column does not narrow access range bounds. Fast candidate filtering
  stops prefix evaluation at the first unconstrained boundary.

### 1.3 Action Compatibility and Merged Provenance

- **Decoupled Issue Groups**: Diagnostic issue IDs (`issue_id`) represent reporting
  provenance, not physical mutual exclusion. Multiple candidates generated from the
  same diagnostic issue can combine if their physical actions do not conflict.
- **Action Conflicts**: Conflicting definitions (e.g., duplicate index names with differing
  column lists on the same relation) or contradictory hint changes are prevented from
  forming combined designs.
- **Atomic Hints**: Structured index-plus-hint proposals remain atomic actions.
- **Physical Deduplication & Merged Sources**: When identical physical indexes are
  suggested across different query blocks, branches, or issues, they are deduplicated into
  a single `CandidateScenarioAction`. The `sources` array retains all originating issues,
  query blocks, aliases, targets, and predicate display strings.

### 1.4 Multi-Phase Combination Search (`global_search.go`)

Search is orchestrated in `pkg/mysql/optimizer/global_search.go` across three phases:

1. **Precomputed Baseline**: The baseline physical design ($D_0$) is evaluated once
   outside search attempt budgets.
2. **Independent Evaluation Pass**: Every admitted candidate $I_k$ is evaluated
   independently in isolation ($D_0 + I_k$), recording standalone benefit and plan usage.
3. **Combination Search Pass**:
   - *Exhaustive strategy* for small sets ($\le 4$ candidates): Evaluates all legal
     subsets up to `MaxNewIndexesPerTable`.
   - *Greedy strategy* for larger sets: Seeds search with deterministic two-candidate
     pairs before greedy extension. A candidate with zero independent benefit remains
     eligible for pair seeding to discover complementary index synergies.
- **Attempt Budgets & Memoization**:
  - The design cache is bounded by `MaxGlobalDesigns = 12`.
  - Hard limit on candidate backend calls (`MaxCandidatesToTry`).
  - Failed/invalid evaluation attempts consume budget to prevent runaways.
  - `context.Context` cancellation immediately halts search.

---

## 2. Semantic Access-Path Analysis

### 2.1 Partial OR Pushdown Correctness

Pushing disjunctions down to individual tables previously risked semantic corruption.
For example, projecting `u.age = 25 OR o.amount > 10` onto `u` dropped the second arm,
falsely requiring `u.age = 25`.

- **Correction**: In `pkg/mysql/explain/virtual_pushdown.go`, if an arm of a disjunction
  cannot be pushed to relation $R$ because it references other relations, the projected
  condition for that arm on $R$ becomes `TRUE`. If any arm evaluates to `TRUE`, no
  restrictive DNF is pushed to $R$.

### 2.2 DNF Overflow Preservation

When boolean expressions exceed expansion limits (64 conjuncts), DNF conversion sets
`Overflow = true`.

- **Correction**: DNF pushdown and AND-merge operations preserve the `Overflow` flag.
  Access-path enumeration retains conservative full-table-scan fallbacks and emits
  explicit warnings rather than treating truncated DNF conditions as exhaustive.

### 2.3 Range Endpoint Intersections and Exclusivity

When intersecting overlapping range conditions in `pkg/mysql/cost/conjunct_match.go`:

- **Exclusivity Dominance**: When upper or lower bounds coincide at the exact same value,
  strict exclusivity wins:
  $$\text{Bound}(< x) \cap \text{Bound}(\le x) \implies \text{Bound}(< x)$$
- Reordered predicates, reversed inequalities, and BETWEEN clauses combined with strict
  bounds produce identical canonical range intervals.

### 2.4 BETWEEN Cardinality and Singleton Boundaries

- **Single Conjunct Counting**: In DNF, `col BETWEEN a AND b` is represented as two
  access bounds (`col >= a` AND `col <= b`) referencing the same underlying expression.
  Selectivity estimation now counts the expression exactly once per conjunct, preventing
  squared-selectivity underestimations (`0.25^2`).
- **Singleton Histogram Boundaries**: A singleton histogram bucket matching a strict
  greater-than bound contributes zero rows. Inclusive comparisons and BETWEEN clauses
  add the singleton equality mass exactly once.

### 2.5 Prefix LIKE Estimations

In `pkg/mysql/explain/dnf.go`, prefix LIKE conditions (`col LIKE 'prefix%'`) retain
their expression representation in both the DNF `Expr` and `Value` fields. DNF access
estimation utilizes min-max and histogram estimators instead of falling back to a fixed
25% selectivity default.

### 2.6 Full Field Dependency Collection (`AllColumns`)

`AllColumns` in `pkg/mysql/explain/virtual_table_build.go` extracts field dependencies
across SELECT, WHERE, JOIN ON, ORDER BY, GROUP BY, and HAVING clauses for each bound
relation occurrence. Covering checks verify that an index satisfies all required columns,
preventing non-covering indexes from being mislabeled as covering index scans.

### 2.7 Parameterized Lookup Legality

In `pkg/mysql/cost/join_optimizer.go`, parameterized lookup plans verify that constant
prefixes and range suffixes originate from a single conjunction. Constants from distinct
disjunctive OR arms (e.g., `age = 1 OR city > 2`) are prohibited from being combined into
a single lookup prefix.

### 2.8 Plan Cache Identity and Isolation

- Leaf access cache identity incorporates pushed predicates, required dependency columns,
  occurrence block IDs, and overflow state.
- Caches strictly partition `DefaultGlobalOptimizeOptions()` (display mode) from
  `RecommendationOptimizeOptions()` (work mode), preventing cache contamination.

---

## 3. Whole-Query Work Cost Model

### 3.1 Dual-Objective Cost Architecture

`sql-gunyu` maintains two distinct cost objectives in `pkg/mysql/cost/`:

1. **Native Display Calibration** (`DefaultGlobalOptimizeOptions`): Replicates MySQL
   EXPLAIN `query_cost` block accounting.
2. **Recommendation Work Accounting** (`RecommendationOptimizeOptions`): Implements
   revision `whole-query-work-v3`. Evaluates total physical query work including subquery
   producers, materialization, deduplication, and aggregation.

For a simple single-table `ORDER BY ... LIMIT`, the work model compares complete
plans, including access paths that supply the entire order. An ordered index
scan preserves its startup cost and scales its remaining cost by the fraction
of estimated post-filter rows needed for `OFFSET + LIMIT`. The access and
LIMIT both report the resulting scan estimate. The estimate assumes that the
residual pass rate is uniform along the ordered scan. If the requested prefix
exhausts the input estimate, the scan keeps its full cost.

Filesort still consumes all filtered input and uses the existing full-input
sort estimate. This change does not introduce a Top-N heap cost formula or
predict MySQL's sort algorithm, memory use, or runtime. The classic display
objective keeps its existing Top-N cost convention.

The work model uses the same ordering proof with and without LIMIT. It checks
fixed equality keys and scan direction; hypothetical indexes have ascending,
full-length keys. Existing index metadata does not describe directions or
prefix lengths. When those missing details could determine whether an existing
index supplies the order, the comparison is not evaluable rather than charging
a speculative filesort to the baseline. A single varying numeric or temporal
key can still prove ordering in either traversal direction.

`SQL_CALC_FOUND_ROWS` keeps the complete input scan and cost, even though LIMIT
reduces the logical result rows. This requirement survives root-operator
reapplication around correlated filters. Other blocking operators do not gain
the simple ordered-scan early-stop discount.

For two nested positive equality-correlated `EXISTS` filters, the work model
can also compare an ordered outer scan with two parameterized index lookups.
Both lookup prefixes must bind their correlations and local equality filters
without competing bindings on the same key. The model charges complete probes,
including misses, and uses known outer equality values to scope the hit-rate
estimate. A bound value outside the recorded inner domain keeps the full
probe cost. Implicit InnoDB primary-key suffixes require a captured
`use_index_extensions=on`. The original strategies remain available and
account for sorting when the ordered path cannot prove the requested order.

### 3.2 Derived Relation Materialization Accounting

For derived relations, standalone query blocks include complete lifecycle costs:

$$\text{Work}_{\text{derived}} = \text{Work}_{\text{producer}} + \text{Cost}_{\text{tmp\_create}} + U \cdot \text{Cost}_{\text{tmp\_write}} + U \cdot \text{Cost}_{\text{tmp\_read}}$$

where $U$ is the estimated output row count. If a derived relation directly consumes a
materialized UNION producer, duplicate temporary table writes are omitted.

### 3.3 UNION DISTINCT Work Accounting

UNION DISTINCT incurs input processing, duplicate check hashing, and temporary result writes:

$$\text{Work}_{\text{UNION}} = \sum \text{Work}_{\text{branch}} + N \cdot \text{Cost}_{\text{key\_compare}} + U \cdot \text{Cost}_{\text{tmp\_write}}$$

where $N$ is total input rows and $U$ is estimated distinct output rows.

### 3.4 Scalar Aggregation Work

Scalar aggregation (e.g., `COUNT(*)`, `SUM()`, `AVG()`) over derived or table inputs models:

$$\text{Work}_{\text{agg}} = N_{\text{in}} \cdot N_{\text{aggregates}} \cdot \text{Cost}_{\text{row\_eval}}$$

Scalar aggregations return exactly 1 row even over empty inputs, ensuring correct upper-operator
cardinality.

### 3.5 Inner Hash Join Work Equation (`inner_hash_work.go`)

In recommendation mode, pure equijoins evaluated via hash join use the following equation:

$$\begin{aligned}
\text{Total} = &\; \text{Cost}_{\text{probe\_access}} + \text{Cost}_{\text{build\_access}} \\
&+ R_{\text{build}} \cdot (K \cdot \text{Cost}_{\text{key\_compare}} + \text{Cost}_{\text{mem\_row}}) \\
&+ R_{\text{probe}} \cdot K \cdot \text{Cost}_{\text{key\_compare}} \\
&+ R_{\text{join}} \cdot \text{Cost}_{\text{row\_eval}}
\end{aligned}$$

where:
- $R_{\text{build}}, R_{\text{probe}}$: Filtered logical output rows of build and probe inputs.
- $K$: Number of join key columns.
- $R_{\text{join}}$: Filtered logical join output rows.
- Each input table access is charged exactly once (including range build inputs).

### 3.6 Work-Mode Access Path Improvements

- **Sample Priority**: Work mode prioritizes collected histogram/sample data over synthetic
  low-NDV heuristic adjustments.
- **Cutoff Removal**: Pre-cost selectivity cutoffs (0.5 and 0.8) are removed in work mode,
  allowing broad covering range scans to reach full cost competition.
- **Residency Costing**: Covering index reads use collected leaf-page counts and memory-residency
  models rather than assuming full VARCHAR column lengths.
- **Cardinality Clamping**: Logical output rows are capped at total table row count ($R_{\text{out}} \le R_{\text{table}}$).
- **Empty Filters**: Provably impossible predicates produce zero rows without a table or index read.
  An absent value in a complete numeric singleton histogram can estimate zero matches while retaining the scan.
- **Order and Scan Work**: A single distinct, type-compatible IN value can fix a key part for ordering.
  Non-covering full index scans account for all base-row reads because their modeled path has no index condition pushdown.

---

## 4. Public Result Model and Attribution

### 4.1 Multi-Scenario Evaluation Architecture

The result contract exposes three distinct scenario fields on candidate decision objects:

```text
candidate_outcome
├── candidates[]
│   ├── independent_evaluation    <- Baseline + Candidate only (standalone benefit)
│   ├── best_used_evaluation       <- Cheapest scenario where candidate is active
│   ├── decision                   <- RECOMMENDED | SUPERSEDED | etc.
│   └── sources[]                  <- Merged diagnostic origins
└── selected_design                <- Final recommended combination design
```

Each scenario is represented by a `CandidateScenario` structure containing:
- `status`: `EVALUATED`, `NOT_EVALUATED`, or `NOT_EVALUABLE`
- `actions`: Exact set of atomic candidate actions included in the design
- `used_candidate_ids`: IDs of candidates actively utilized by the chosen execution plan
- `model_identity`: Engine and revision identity (`whole-query-work-v3`)
- `total_cost`: Internal model cost of the scenario
- `plan_digest`: Compact plan structure digest

### 4.2 Candidate Decision Codes

| Decision Code | Meaning |
|---|---|
| `RECOMMENDED` | Candidate is used in the selected design, satisfies minimum improvement thresholds, and has valid evaluation evidence. |
| `BENEFICIAL_BELOW_POLICY` | Modeled cost improves, but the reduction is below the configured `MinImprovementPercent`. |
| `SUPERSEDED` | Candidate exhibits independent benefit ($C^*(D_0 + I) < C^*(D_0)$), but a superior combination design displaces it without using it. |
| `CANDIDATE_NOT_SELECTED` | Validly evaluated, but the optimizer's best plan in the scenario does not use the index. |
| `EVALUATION_FAILED` | Plan evaluation failed due to unsupported query features, negative/infinite cost, or missing statistics (`NOT_EVALUABLE`). |
| `SEARCH_INCOMPLETE` | Candidate was admitted, but search attempt budget or cancellation prevented evaluation. |

### 4.3 Merged Source Schema

When physical actions merge, the `sources` field records all contributing origins:

```json
{
  "sources": [
    {
      "issue_id": "mysql_join_missing_index_orders_order_items",
      "target": "order_items",
      "rule": "join_rule",
      "query_block": "select_1",
      "alias": "i",
      "predicate_text": "i.sku_id = o.user_id"
    },
    {
      "issue_id": "mysql_join_missing_index_orders_order_items_branch2",
      "target": "order_items",
      "rule": "join_rule",
      "query_block": "select_2",
      "alias": "i",
      "predicate_text": "i.sku_id = o.user_id"
    }
  ]
}
```

### 4.4 Backward Compatibility and Release Tools

- **Legacy Result Compatibility**: Unselected records map their legacy `evaluation` field
  from the independent scenario; selected records map from the selected design.
- **Localization**: User-facing rejection reasons and decision texts support English defaults,
  Chinese translations, and per-request locale overrides (`RenderResult`).
- **Release Tools** (`tests/release/cmd/mysql_static`, `mysql_dynamic`): Modernized to
  consume structured scenario contexts and target identities, enforcing unambiguous
  candidate selection and refusing partial execution of composite designs.
