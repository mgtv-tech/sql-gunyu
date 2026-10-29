# PostgreSQL physical replay fixtures

This directory contains sanitized, version-specific evidence captured from a
disposable PostgreSQL database. It is the PostgreSQL counterpart of
`tests/mysql/workloads/fixtures`.

`postgresql-17.10/canonical_pg17_physical_replay.input.json` contains the
shared planner settings and catalog/statistics snapshot plus all 112 canonical
before plans and 53 physical-index after plans. The shared catalog is stored
once instead of being duplicated in every case file. The adjacent
`canonical_pg17_physical_replay.golden.json` contains the reviewed per-case
PostgreSQL/internal-model cost and plan comparisons.

The normal Golden test is completely offline:

```bash
go test ./pkg/postgresql/cost \
  -run '^TestCanonicalPG17PhysicalReplayGolden$' -count=1

make test-postgresql-fixtures POSTGRES_FIXTURE_VERSION=17.10
```

The test implementation remains in `pkg/postgresql/cost` because the replay
must exercise the package's unexported physical-plan model. Keeping that
assertion close to the model avoids adding a testing-only public API; keeping
the captured evidence here preserves the same workload/fixture boundary used
by MySQL.

The replay validates the exact normalized server version as well as the
`postgresql/17/v1` profile and model revision. A PostgreSQL 16 capture cannot
use PostgreSQL 17 expectations; it requires a separate versioned fixture set
and test profile.

Only the opt-in connected PG17.10 matrix may refresh these files. Review every
plan, cost, status, candidate identity, and metadata/statistics change before
accepting an update.
