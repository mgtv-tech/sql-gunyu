# PostgreSQL native plan fixture

The immutable PG17.10 capture contains 112 native baseline plans and 53 plans
after creating physical indexes on a disposable database. The original
capture also contains planner/catalog metadata from the historical harness.

`make test-postgresql-fixtures` validates the normalized exact version, profile,
canonical case and candidate IDs, and native plan structure offline. The
capture is historical evidence for PostgreSQL 17.10. Run the connected matrix
for observations on the current server.
