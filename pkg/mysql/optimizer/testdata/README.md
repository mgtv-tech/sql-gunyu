# GlobalCost Golden tests

`global_cost_golden.json` is the hand-reviewed case manifest. Each case defines
its SQL, synthetic statistics, candidate physical design, and semantic gates
that must remain true independently of the stored snapshot.

`global_cost_golden/*.golden.json` contains one generated snapshot per case.
Snapshots include the normalized before/after plan tree, costs, cardinalities,
physical properties, indexes, confidence, and warnings. Floating-point values
are rounded to six decimal places. Human-readable `cost_details` text is
excluded because it duplicates structured fields and is not a model contract.

`global_cost_what_if_golden/*.golden.json` protects the public
`OptimizeResult.what_if` JSON contract separately from the internal plan tree.
It covers improved and baseline-best evaluations plus explicit no-candidate,
unsupported-SQL, and unavailable-statistics results. Issues are intentionally
empty in these snapshots so localized diagnostic text cannot create unrelated
contract churn. Every snapshot includes `candidate_outcome`: the candidate
funnel, bounded-search coverage, terminal decision records, and relation/statistics
evidence remain reviewable for recommendations and non-recommendations alike.

## Correlated LooseScan access completeness

The correlated `EXISTS` LooseScan branch records both its driving index scan
and its parameterized outer-table lookup. The lookup node represents one probe;
the parent includes the probe cost and rows once per distinct key. Public access
rows remain `PER_INVOCATION`, while the plan summary includes repeated work.
Adding this access evidence does not change the branch's total-cost formula or
logical output cardinality, but its structural fingerprint changes.

`TestComputeWhatIfEvaluationCorrelatedExistsSuffixFilterUsesLooseScan` checks
both access records, public projection, repeated-work accounting and unchanged
logical output rows. This offline contract does not validate a native MySQL
candidate plan or runtime performance.

## Run

Run every Golden case without MySQL:

```bash
go test ./pkg/mysql/optimizer -run '^TestGlobalCostGoldenPlans$' -count=1
go test ./pkg/mysql/optimizer -run '^TestGlobalCostWhatIfGolden$' -count=1
```

The plan test runs every case once in canonical input order and once with table
and candidate order reversed. It rejects order-dependent output before it
compares the committed snapshot. It also rejects invalid plans, NaN/Inf or
negative costs, negative cardinalities, missing digests, stale snapshot files,
unexpected indexes, changed logical output rows, and violated semantic gates.

The public-result test checks status-specific invariants before comparing JSON.
Evaluated results must keep logical output rows and never cost more than the
retained baseline. Not-evaluable results must keep model estimates at zero and
must not claim that baseline alignment was attempted. Evaluated candidate
snapshots also assert stable rejection codes and localized-message references.
Selected suggestions are absent from `rejected_suggestions`, while rejected
candidates preserve statistical evidence where available. Candidate-outcome
counts, candidate flags, summary decisions, and co-candidate design context must
remain consistent with those compatibility projections.

## Review and update

Do not update snapshots merely to make a failing test pass. First inspect the
first reported difference and decide whether the plan, cost, cardinality,
index use, confidence, and warnings changed for an intended algorithmic reason.

Update only the reviewed case:

```bash
go test ./pkg/mysql/optimizer \
  -run '^TestGlobalCostGoldenPlans/single_table_filter_index$' \
  -count=1 \
  -update-global-cost-golden
```

Update one reviewed public `what_if` contract case with:

```bash
go test ./pkg/mysql/optimizer \
  -run '^TestGlobalCostWhatIfGolden/evaluated_improved$' \
  -count=1 \
  -update-global-cost-golden
```

Then review the generated Git diff and rerun the complete Golden suite without
the update flag. The update path still executes manifest validation, numeric
invariants, deterministic replanning, and semantic gates before it writes a
snapshot.

When intentionally changing many cases, the whole snapshot set can be updated
with the following command, but every changed file must still be reviewed:

```bash
go test ./pkg/mysql/optimizer \
  -run '^TestGlobalCostGoldenPlans$' \
  -count=1 \
  -update-global-cost-golden
```

The public result snapshots require a separate explicit update command:

```bash
go test ./pkg/mysql/optimizer \
  -run '^TestGlobalCostWhatIfGolden$' \
  -count=1 \
  -update-global-cost-golden
```

The update command never deletes stale snapshots. Removing one requires a
separate, explicit review so an accidentally deleted manifest case cannot
silently erase regression coverage.

## Add a case

1. Add a unique lower-case case name and its inputs to
   `global_cost_golden.json`.
2. Add strong semantic gates: expected/excluded operators, exact used indexes,
   selected plan details, cost direction, and unchanged logical output rows.
3. Run the single-case update command.
4. Review the new complete before/after plan snapshot.
5. Run the full optimizer and repository test suites.

Golden inputs must model general SQL and statistics behavior. Do not add a case
whose only purpose is to preserve a special-case branch or force agreement with
one historical MySQL cost number.

When a public `WhatIfEvaluation` field or status changes, add or update a case
in `TestGlobalCostWhatIfGolden`, review the status-specific semantic assertions,
and then update only the affected public snapshot.
