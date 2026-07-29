GO ?= go
FIXTURE_DIR ?= tests/mysql/workloads/fixtures/mysql-8.0.45
MYSQL_PACKAGES ?= ./tests/mysql ./pkg/mysql/cost
MYSQL_INTEGRATION_TAGS ?= mysql_integration
POSTGRES_INTEGRATION_TAGS ?= postgresql_integration

.PHONY: ci ci-fast test test-offline test-golden test-fixtures test-race vet diff-check mysql-init test-mysql test-mysql-smoke test-mysql-matrix test-shadow test-postgresql test-postgresql-smoke test-postgresql-matrix test-postgresql-no-hypopg test-postgresql-canonical-real-index test-postgresql-hypopg benchmark benchmark-mysql benchmark-postgresql

ci-fast: vet test-offline test-fixtures diff-check

ci: ci-fast test-race

test: test-offline

test-offline:
	$(GO) test ./... -count=1

test-golden:
	$(GO) test ./pkg/mysql/optimizer -run '^TestGlobalCost(GoldenPlans|WhatIfGolden)$$' -count=1
	$(GO) test ./pkg/postgresql/cost -run '^(TestCanonicalGlobalCostMatrixGolden|TestCanonicalPG17PhysicalReplayGolden)$$' -count=1

test-fixtures:
	$(GO) run ./tests/mysql/mysqlplanbench -replay-fixtures $(FIXTURE_DIR)

test-race:
	$(GO) test -race ./pkg/mysql/... ./pkg/postgresql/... -count=1

vet:
	$(GO) vet ./...

diff-check:
	git diff --check

mysql-init:
	@test -n "$$SQL_GUNYU_MYSQL_TEST_DSN" || (echo "set SQL_GUNYU_MYSQL_TEST_DSN for disposable MySQL test schema"; exit 1)
	$(GO) run ./tests/mysql/mysqltestinit

test-mysql: test-mysql-smoke

test-mysql-smoke:
	@test -n "$$SQL_GUNYU_MYSQL_TEST_DSN" || (echo "set SQL_GUNYU_MYSQL_TEST_DSN for MySQL integration tests"; exit 1)
	$(GO) test -tags $(MYSQL_INTEGRATION_TAGS) ./tests/mysql -run '^TestMySQLConnectedAuditSmoke$$' -count=1 -v

test-mysql-matrix:
	@test -n "$$SQL_GUNYU_MYSQL_TEST_DSN" || (echo "set SQL_GUNYU_MYSQL_TEST_DSN for MySQL integration tests"; exit 1)
	$(GO) test -tags $(MYSQL_INTEGRATION_TAGS) $(MYSQL_PACKAGES) -count=1 -v

test-shadow:
	@test -n "$$SQL_GUNYU_MYSQL_SHADOW_DSN" || (echo "set SQL_GUNYU_MYSQL_SHADOW_DSN for shadow MySQL integration tests"; exit 1)
	$(GO) test -tags $(MYSQL_INTEGRATION_TAGS) ./pkg/mysql/cost -run '^TestShadowMySQLBackendWithRealInvisibleIndex$$' -count=1 -v

test-postgresql: test-postgresql-smoke

test-postgresql-smoke:
	@test -n "$$SQL_GUNYU_POSTGRES_TEST_DSN" || (echo "set SQL_GUNYU_POSTGRES_TEST_DSN for a disposable PostgreSQL 16/17 database"; exit 1)
	$(GO) test -tags $(POSTGRES_INTEGRATION_TAGS) ./pkg/postgresql -run '^(TestPostgreSQLConnectedCatalogReadOnly|TestPostgreSQLConnectedExplainSmoke)$$' -count=1 -v

test-postgresql-matrix:
	@test -n "$$SQL_GUNYU_POSTGRES_TEST_DSN" || (echo "set SQL_GUNYU_POSTGRES_TEST_DSN for a disposable PostgreSQL 16/17 database"; exit 1)
	$(GO) test -tags $(POSTGRES_INTEGRATION_TAGS) ./pkg/postgresql -run '^(TestPostgreSQLConnectedCatalogReadOnly|TestPostgreSQLConnectedExplainSmoke|TestPostgreSQLInternalProviderWithHypoPGDisabled)$$' -count=1 -v
	$(GO) test -tags $(POSTGRES_INTEGRATION_TAGS) ./tests/postgresql -run '^TestCanonicalPostgreSQLSyntaxPlansOnRealServer$$' -count=1 -v
	$(GO) test -tags $(POSTGRES_INTEGRATION_TAGS) ./pkg/postgresql/cost/internal -run '^TestRealIndexCalibrationWithinThirtyPercent$$' -count=1 -v
	$(GO) test -tags $(POSTGRES_INTEGRATION_TAGS) ./pkg/postgresql/cost -run '^TestRealIndexWholeQueryWhatIfDirectionAndCalibration$$' -count=1 -v
	SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1 $(GO) test -tags $(POSTGRES_INTEGRATION_TAGS) ./pkg/postgresql -run '^TestPostgreSQLManagedObjectsAreFullyCleaned$$' -count=1 -v

test-postgresql-no-hypopg:
	@test -n "$$SQL_GUNYU_POSTGRES_TEST_DSN" || (echo "set SQL_GUNYU_POSTGRES_TEST_DSN for a disposable PostgreSQL database"; exit 1)
	$(GO) test -tags $(POSTGRES_INTEGRATION_TAGS) ./pkg/postgresql -run '^(TestPostgreSQLConnectedCatalogReadOnly|TestPostgreSQLInternalProviderWithHypoPGDisabled)$$' -count=1 -v
	$(GO) test -tags $(POSTGRES_INTEGRATION_TAGS) ./pkg/postgresql/cost/internal -run '^TestRealIndexCalibrationWithinThirtyPercent$$' -count=1 -v
	$(GO) test -tags $(POSTGRES_INTEGRATION_TAGS) ./pkg/postgresql/cost -run '^TestRealIndexWholeQueryWhatIfDirectionAndCalibration$$' -count=1 -v
	SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1 $(GO) test -tags $(POSTGRES_INTEGRATION_TAGS) ./pkg/postgresql -run '^TestPostgreSQLManagedObjectsAreFullyCleaned$$' -count=1 -v

test-postgresql-canonical-real-index:
	@test -n "$$SQL_GUNYU_POSTGRES_TEST_DSN" || (echo "set SQL_GUNYU_POSTGRES_TEST_DSN for a disposable PostgreSQL 17 database"; exit 1)
	$(GO) test -tags $(POSTGRES_INTEGRATION_TAGS) ./pkg/postgresql/cost -run '^TestCanonicalPG17InternalProviderAgainstRealIndexes$$' -count=1 -v -timeout=10m
	SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1 $(GO) test -tags $(POSTGRES_INTEGRATION_TAGS) ./pkg/postgresql -run '^TestPostgreSQLManagedObjectsAreFullyCleaned$$' -count=1 -v

test-postgresql-hypopg:
	@test -n "$$SQL_GUNYU_POSTGRES_TEST_DSN" || (echo "set SQL_GUNYU_POSTGRES_TEST_DSN for a disposable PostgreSQL database with HypoPG"; exit 1)
	$(GO) test -tags $(POSTGRES_INTEGRATION_TAGS) ./pkg/postgresql/cost/native_hypopg -run '^TestHypoPGSameSessionVisibilityIsolationAndCleanup$$' -count=1 -v

benchmark: benchmark-mysql benchmark-postgresql

benchmark-mysql:
	$(GO) test ./pkg/mysql/parser ./pkg/mysql/db -run '^$$' -bench 'Benchmark(ConvertComplexSelect|TableInfoLayeredCacheGetWithSamples)$$' -benchmem -count=5

benchmark-postgresql:
	$(GO) test ./pkg/postgresql/parser ./pkg/postgresql/cost -run '^$$' -bench 'Benchmark(ParsePostgreSQLComplexSelect|EvaluateInternalWholeQuery)$$' -benchmem -count=5
