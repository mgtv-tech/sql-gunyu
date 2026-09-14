# PostgreSQL 17 internal-provider test report

## Scope

This report covers the connected PostgreSQL path when HypoPG is not used. The
test target was PostgreSQL 17.10. PostgreSQL 16 was intentionally not run.
HypoPG was installed on the server, but both tested Agent configurations
disabled it before provider initialization; this verifies the same internal
provider path used when the extension is absent.

## Command

```bash
make test-postgresql-no-hypopg
```

The DSN and expected major were supplied through environment variables and are
not recorded in this report.

## Results

| Test area | Evidence | Result |
|---|---|---|
| Provider selection | Default configuration and explicit `HypoPGDisabled` | PASS |
| Extension isolation | HypoPG provider remained uninitialized; disabled-mode fake provider received zero calls | PASS |
| Missing-extension behavior | Preferred-mode probe failure recomputed the complete internal baseline and candidates | PASS |
| Public identity | `SQL_GUNYU_POSTGRESQL_INTERNAL` / `INTERNAL_COST_UNIT` | PASS |
| Connected Agent pipeline | Parser, binding, metadata/statistics, native EXPLAIN, recommendation, and what-if completed | PASS |
| Candidate evaluation | Internal baseline and at least one index candidate were present | PASS |
| Diagnostics | No provider-fallback warning in disabled mode | PASS |
| Database safety | Agent analysis created zero physical indexes | PASS |
| Access-path calibration | Model/native baseline `194.0000/194.0000`; candidate `8.3025/8.3000` | PASS |
| Whole-query calibration | Model/native baseline `219.0000/219.0000`; candidate `8.3025/8.3000`; relative error `0.03%` | PASS |
| Cleanup | No `sql_gunyu_*` schema or `idx_pg_*` index remained | PASS |

## Defect found and fixed

The first connected run failed during statistics collection. PostgreSQL emits
numeric histogram values as JSON numbers, while the collector previously
decoded every `pg_stats` value directly into `[]string`. The collector now
retains strings as unquoted text and preserves non-string values using their
compact JSON spelling. Offline tests cover empty, numeric, boolean, null,
nested, escaped, and malformed inputs.

## Interpretation and limitations

The costs above are PostgreSQL planner estimates and internal model units, not
execution time. The test proves that disabling HypoPG selects the internal
provider and does not touch the extension. It does not prove behavior on a
PostgreSQL installation where the extension files are physically absent;
missing-extension fallback is covered deterministically with a failing provider
probe. No canonical case is promoted to dual-version calibrated status because
PostgreSQL 16 was outside this test cycle.
