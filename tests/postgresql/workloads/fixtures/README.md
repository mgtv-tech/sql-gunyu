# PostgreSQL native plan fixture

The immutable PG17.10 capture contains 112 native baseline plans and 53 plans
after creating physical indexes on a disposable database. The original
capture also contains planner/catalog metadata from the historical harness.

`make test-postgresql-fixtures` validates the exact version, profile, canonical
case and candidate IDs, native plan structure, and the exact subset of created
indexes used in each recorded plan. Of the 53 candidate plans, 37 adopted the
design and lowered native cost. The other 16 plans, covering 15 SQL cases,
retained the baseline root operator, cost and estimated rows. Their reasons
are declared in `canonical.yaml`. The partition cases check the actual child
index names. `PG-A1-02` checks the remaining sort and `PG-S2-02` checks the
different row estimates on the two sides.

The capture records physical indexes on PostgreSQL 17.10. The independent
PG16/17 Agent acceptance runs native HypoPG on controlled data, including
combined evaluation and cleanup after a candidate failure.
