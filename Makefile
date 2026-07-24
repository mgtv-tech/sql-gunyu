GO ?= go
FIXTURE_DIR ?= tests/mysql/workloads/fixtures/mysql-8.0.45
MYSQL_PACKAGES ?= ./tests/mysql ./pkg/mysql/cost
MYSQL_INTEGRATION_TAGS ?= mysql_integration

.PHONY: ci test test-offline test-golden test-fixtures test-race vet diff-check mysql-init test-mysql test-shadow

ci: vet test-offline test-fixtures diff-check

test: test-offline

test-offline:
	$(GO) test ./... -count=1

test-golden:
	$(GO) test ./pkg/mysql/optimizer -run '^TestGlobalCost(GoldenPlans|WhatIfGolden)$$' -count=1

test-fixtures:
	$(GO) run ./tests/mysql/mysqlplanbench -replay-fixtures $(FIXTURE_DIR)

test-race:
	$(GO) test -race ./pkg/mysql/... -count=1

vet:
	$(GO) vet ./...

diff-check:
	git diff --check

mysql-init:
	@test -n "$$SQL_GUNYU_MYSQL_TEST_DSN" || (echo "set SQL_GUNYU_MYSQL_TEST_DSN for disposable MySQL test schema"; exit 1)
	$(GO) run ./tests/mysql/mysqltestinit

test-mysql:
	@test -n "$$SQL_GUNYU_MYSQL_TEST_DSN" || (echo "set SQL_GUNYU_MYSQL_TEST_DSN for MySQL integration tests"; exit 1)
	$(GO) test -tags $(MYSQL_INTEGRATION_TAGS) $(MYSQL_PACKAGES) -count=1 -v

test-shadow:
	@test -n "$$SQL_GUNYU_MYSQL_SHADOW_DSN" || (echo "set SQL_GUNYU_MYSQL_SHADOW_DSN for shadow MySQL integration tests"; exit 1)
	$(GO) test -tags $(MYSQL_INTEGRATION_TAGS) ./pkg/mysql/cost -run '^TestShadowMySQLBackendWithRealInvisibleIndex$$' -count=1 -v
