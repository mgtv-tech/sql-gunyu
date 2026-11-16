# PostgreSQL integration and fixture workflow


Use PostgreSQL 16 or 17 and a disposable schema. See `internal/postgresqltestenv` and the [fixture guide](workloads/fixtures/README.md) for safety and fixture version checks.

| Profile | Patch evidence | Image |
|---|---|---|
| `postgresql/16/v1` | PostgreSQL 16.14 | `postgres:16-bookworm@sha256:92620daddcd947f8d5ab5ba66e848702fe443d87fed30c4cea8e389fd78dfc55` |
| `postgresql/17/v1` | PostgreSQL 17.10 | `postgres:17-bookworm@sha256:4f736ae292687621d4dbe0d499ffd024a36bd2ee7d8ca6f2ccd4c800f047b394` |

The scheduled workflow also checks floating `postgres:16-bookworm` and `postgres:17-bookworm` tags for new patch behavior; floating results do not rewrite committed fixtures or block offline tests.

## Run tests

Run `make test-postgresql-offline` without a DSN. It validates static and plan
diagnostics, the HypoPG contract and the recorded PG17.10 plans.

For connected checks, configure `SQL_GUNYU_POSTGRES_TEST_DSN` for an
authorized disposable database and set `SQL_GUNYU_POSTGRES_EXPECT_MAJOR` to
16 or 17.

- `make test-postgresql` checks catalog access and native EXPLAIN.
- `make test-postgresql-matrix` adds connected diagnostics, native syntax
  coverage and a managed-object residue audit.
- `make test-postgresql-no-hypopg` checks that diagnostics survive with what-if
  disabled and verifies cleanup.
- `make test-postgresql-hypopg` checks same-session visibility, isolation and
  cleanup. Install the extension on the test database before running the
  target. There is no dedicated HypoPG database or DSN.

Experimental model tests and the original calibration workflow are available on
`dev/pg_cost_model`.
