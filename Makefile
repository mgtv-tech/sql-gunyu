GO ?= go
export CASE
MYSQL_FIXTURE_VERSION ?= 8.0.45
FIXTURE_DIR ?= tests/mysql/workloads/fixtures/mysql-$(MYSQL_FIXTURE_VERSION)
POSTGRES_FIXTURE_VERSION ?= 17.10
POSTGRES_FIXTURE_DIR ?= tests/postgresql/workloads/fixtures/postgresql-$(POSTGRES_FIXTURE_VERSION)
MYSQL_CAPTURE_DIR ?=
MYSQL_CAPTURE_FLAGS ?=
MYSQL_PACKAGES ?= ./tests/mysql ./pkg/mysql/cost
MYSQL_INTEGRATION_TAGS ?= mysql_integration
POSTGRES_INTEGRATION_TAGS ?= postgresql_integration

define assert_named_tests
	@count=`$(GO) test $(1) -list '$(2)' | awk '/^Test/{count++} END{print count+0}'`; \
		test "$$count" -gt 0 || (echo "no tests matched $(2) in $(1)"; exit 1)
endef

.PHONY: ci ci-fast test test-unit test-offline test-common-contract test-matrix-lint test-golden test-golden-mysql test-golden-postgresql test-fixtures test-race vet diff-check mysql-init capture-mysql-fixtures capture-postgresql-fixtures test-mysql test-mysql-offline test-mysql-static test-mysql-explain test-mysql-metadata test-mysql-dynamic test-mysql-advisor test-mysql-cost test-mysql-whatif test-mysql-fixtures test-mysql-smoke test-mysql-matrix test-shadow test-postgresql test-postgresql-offline test-postgresql-static test-postgresql-explain test-postgresql-metadata test-postgresql-dynamic test-postgresql-advisor test-postgresql-cost test-postgresql-whatif test-postgresql-fixtures test-postgresql-smoke test-postgresql-matrix test-postgresql-no-hypopg test-postgresql-canonical-real-index test-postgresql-hypopg benchmark benchmark-mysql benchmark-postgresql

ci-fast: vet test-offline diff-check

ci: ci-fast test-race

test: test-offline

test-unit:
	$(GO) test ./... -count=1

test-offline: test-unit test-common-contract test-matrix-lint test-fixtures

test-common-contract:
	$(GO) test ./internal/testdbversion ./pkg/analysis ./pkg/i18n -count=1

test-matrix-lint:
	$(call assert_named_tests,./tests/mysql/mysqlfixture,^(TestFixtureLint|TestCoverageDetectsNewRegistryRules)$$)
	$(GO) test ./tests/mysql/mysqlfixture -run '^(TestFixtureLint|TestCoverageDetectsNewRegistryRules)$$' -count=1

test-golden: test-golden-mysql test-golden-postgresql

test-golden-mysql:
	$(call assert_named_tests,./pkg/mysql/optimizer,^TestGlobalCost(GoldenPlans|WhatIfGolden)$$)
	$(GO) test ./pkg/mysql/optimizer -run '^TestGlobalCost(GoldenPlans|WhatIfGolden)$$' -count=1

test-golden-postgresql:
	$(call assert_named_tests,./pkg/postgresql/cost,^(TestCanonicalGlobalCostMatrixGolden|TestCanonicalPG17PhysicalReplayGolden)$$)
	$(GO) test ./pkg/postgresql/cost -run '^(TestCanonicalGlobalCostMatrixGolden|TestCanonicalPG17PhysicalReplayGolden)$$' -count=1

test-fixtures: test-mysql-fixtures test-postgresql-fixtures

test-mysql-static:
	$(GO) test ./tests/mysql/static -count=1

test-mysql-explain:
	$(GO) test ./pkg/mysql/explain -count=1

test-mysql-metadata:
	$(GO) test ./pkg/mysql/db -count=1
	$(GO) test ./tests/mysql/dynamic -run '^TestAcceptance$$' -count=1

test-mysql-dynamic:
	$(GO) test ./tests/mysql/dynamic -count=1
	$(call assert_named_tests,./pkg/mysql/optimizer,^(TestDiagnosticCoordinatorSerializationContract|TestDiagnosticCoordinatorIsDeterministic|TestWhereCoordinationDynamicExplainRemovesDuplicateStaticCheck|TestExplainRowsToIssues)$$)
	$(GO) test ./pkg/mysql/optimizer -run '^(TestDiagnosticCoordinatorSerializationContract|TestDiagnosticCoordinatorIsDeterministic|TestWhereCoordinationDynamicExplainRemovesDuplicateStaticCheck|TestExplainRowsToIssues)$$' -count=1

test-mysql-advisor:
	$(call assert_named_tests,./pkg/mysql/optimizer,^(TestORIndexSuggestionsDoNotAppendSiblingPredicateColumns|TestORIndexSuggestionsStayCombinableAfterDedup|TestIndexSuggestionSQLIsQualifiedAndQuoted|TestCandidateIndexesForConjunct_EnumeratesRangeLeadingAlternatives)$$)
	$(GO) test ./pkg/mysql/optimizer -run '^(TestORIndexSuggestionsDoNotAppendSiblingPredicateColumns|TestORIndexSuggestionsStayCombinableAfterDedup|TestIndexSuggestionSQLIsQualifiedAndQuoted|TestCandidateIndexesForConjunct_EnumeratesRangeLeadingAlternatives)$$' -count=1

test-mysql-cost: test-mysql-cost-contracts
	$(GO) test ./pkg/mysql/cost -count=1
	$(call assert_named_tests,./pkg/mysql/optimizer,^TestGlobalCostGoldenPlans$$)
	$(GO) test ./pkg/mysql/optimizer -run '^TestGlobalCostGoldenPlans$$' -count=1

test-mysql-whatif:
	$(call assert_named_tests,./pkg/mysql/optimizer,^TestGlobalCostWhatIfGolden$$)
	$(GO) test ./pkg/mysql/optimizer -run '^TestGlobalCostWhatIfGolden$$' -count=1

test-mysql-fixtures:
	@test -d "$(FIXTURE_DIR)" || (echo "missing MySQL $(MYSQL_FIXTURE_VERSION) fixture directory: $(FIXTURE_DIR)"; exit 1)
	$(GO) run ./tests/mysql/mysqlplanbench -replay-fixtures $(FIXTURE_DIR)

.PHONY: test-mysql-analyze test-mysql-fixture-lint test-mysql-cost-contracts

test-mysql-cost-contracts:
	$(call assert_named_tests,./tests/mysql/mysqlplanbench,^Test(Qualification|StageInventory))
	$(GO) test ./tests/mysql/mysqlplanbench -run '^Test(Qualification|StageInventory)' -count=1

test-mysql-analyze:
	$(GO) test ./pkg/mysql -run '^TestAgentOfflineAcceptance$$' -count=1

test-mysql-fixture-lint:
	$(GO) test ./tests/mysql/testkit ./tests/mysql/mysqlfixture -count=1

# Run every offline stage even after a failure, then preserve a nonzero status.
# Live JSON assets are linted, not counted as offline business acceptance.
# The legacy live writer is never executed by this target.
test-mysql-offline:
	@test -z "$$CASE" || (echo "the full offline gate does not accept CASE; use a suite target"; exit 1)
	@status=0; \
	$(MAKE) test-mysql-cost-contracts || status=1; \
	$(GO) test ./pkg/mysql/... ./tests/mysql/testkit ./tests/mysql/mysqlfixture ./tests/mysql/static ./tests/mysql/dynamic ./tests/mysql/cmd/live_acceptance -count=1 || status=1; \
	$(MAKE) test-mysql-fixtures || status=1; \
	exit $$status

capture-mysql-fixtures:
	@test "$$SQL_GUNYU_CAPTURE_MYSQL_FIXTURES" = "1" || (echo "set SQL_GUNYU_CAPTURE_MYSQL_FIXTURES=1 after authorizing a disposable MySQL target"; exit 1)
	@test -n "$$SQL_GUNYU_MYSQL_TEST_DSN" || (echo "set SQL_GUNYU_MYSQL_TEST_DSN for a disposable MySQL schema"; exit 1)
	@test -n "$(MYSQL_CAPTURE_DIR)" || (echo "set MYSQL_CAPTURE_DIR to a new staging directory under tests/mysql/workloads/results/"; exit 1)
	@test ! -e "$(MYSQL_CAPTURE_DIR)" || (echo "capture directory already exists: $(MYSQL_CAPTURE_DIR)"; exit 1)
	$(GO) run ./tests/mysql/mysqlplanbench \
		-cases tests/mysql/workloads/canonical.yaml \
		-output "$(MYSQL_CAPTURE_DIR)/report" \
		-record-fixtures "$(MYSQL_CAPTURE_DIR)/fixtures" \
		-explain-only -allow-dml $(MYSQL_CAPTURE_FLAGS)

test-postgresql-static:
	$(call assert_named_tests,./pkg/postgresql,Static)
	$(GO) test ./pkg/postgresql -run 'Static' -count=1
	$(call assert_named_tests,./pkg/postgresql/optimizer,Static)
	$(GO) test ./pkg/postgresql/optimizer -run 'Static' -count=1

test-postgresql-explain:
	$(GO) test ./pkg/postgresql/explain -count=1

test-postgresql-metadata:
	$(GO) test ./pkg/postgresql/db -count=1

test-postgresql-dynamic:
	$(call assert_named_tests,./pkg/postgresql/optimizer,^(TestDynamicPlanRulesPositiveNegativeAndSemanticFields|TestAdditionalPlanRulesPositiveNegativeBoundaryAndTranslations|TestSequentialScanSeverityUsesPlanAndCatalogEvidence)$$)
	$(GO) test ./pkg/postgresql/optimizer -run '^(TestDynamicPlanRulesPositiveNegativeAndSemanticFields|TestAdditionalPlanRulesPositiveNegativeBoundaryAndTranslations|TestSequentialScanSeverityUsesPlanAndCatalogEvidence)$$' -count=1

test-postgresql-advisor:
	$(call assert_named_tests,./pkg/postgresql/optimizer,^(TestIndexRecommendationGolden|TestIndexRecommendationPlanMatrix|TestCandidateResultsAreStableAcrossInputOrder)$$)
	$(GO) test ./pkg/postgresql/optimizer -run '^(TestIndexRecommendationGolden|TestIndexRecommendationPlanMatrix|TestCandidateResultsAreStableAcrossInputOrder)$$' -count=1

test-postgresql-cost:
	$(GO) test ./pkg/postgresql/cost/internal -count=1
	$(call assert_named_tests,./pkg/postgresql/cost,^TestCanonicalGlobalCostMatrixGolden$$)
	$(GO) test ./pkg/postgresql/cost -run '^TestCanonicalGlobalCostMatrixGolden$$' -count=1

test-postgresql-whatif:
	$(call assert_named_tests,./pkg/postgresql/cost,^(TestPublicWhatIfContractGolden|TestWholeQueryInternalWhatIfGolden)$$)
	$(GO) test ./pkg/postgresql/cost -run '^(TestPublicWhatIfContractGolden|TestWholeQueryInternalWhatIfGolden)$$' -count=1

test-postgresql-fixtures:
	@test -d "$(POSTGRES_FIXTURE_DIR)" || (echo "missing PostgreSQL $(POSTGRES_FIXTURE_VERSION) fixture directory: $(POSTGRES_FIXTURE_DIR)"; exit 1)
	@test "$(POSTGRES_FIXTURE_VERSION)" = "17.10" || (echo "no PostgreSQL physical replay test is registered for $(POSTGRES_FIXTURE_VERSION)"; exit 1)
	$(call assert_named_tests,./pkg/postgresql/cost,^(TestCanonicalPG17PhysicalReplayGolden|TestCanonicalPhysicalReplayRejectsDifferentPostgreSQLVersion)$$)
	$(GO) test ./pkg/postgresql/cost -run '^(TestCanonicalPG17PhysicalReplayGolden|TestCanonicalPhysicalReplayRejectsDifferentPostgreSQLVersion)$$' -count=1

test-postgresql-offline: test-postgresql-static test-postgresql-explain test-postgresql-metadata test-postgresql-dynamic test-postgresql-advisor test-postgresql-cost test-postgresql-whatif test-postgresql-fixtures

capture-postgresql-fixtures:
	@test "$$SQL_GUNYU_CAPTURE_POSTGRES_FIXTURES" = "1" || (echo "set SQL_GUNYU_CAPTURE_POSTGRES_FIXTURES=1 after authorizing a disposable PostgreSQL 17 target"; exit 1)
	@test -n "$$SQL_GUNYU_POSTGRES_TEST_DSN" || (echo "set SQL_GUNYU_POSTGRES_TEST_DSN for a disposable PostgreSQL database"; exit 1)
	@test "$$SQL_GUNYU_POSTGRES_EXPECT_MAJOR" = "17" || (echo "current physical replay capture supports PostgreSQL major 17 only"; exit 1)
	@test "$$SQL_GUNYU_POSTGRES_EXPECT_VERSION" = "17.10" || (echo "set SQL_GUNYU_POSTGRES_EXPECT_VERSION=17.10; capture is bound to the exact registered fixture version"; exit 1)
	SQL_GUNYU_UPDATE_POSTGRES_GOLDEN=1 $(GO) test ./pkg/postgresql/cost -run '^TestCanonicalPG17InternalProviderAgainstRealIndexes$$' -count=1 -v -timeout=10m

test-race:
	$(GO) test -race ./pkg/mysql/... ./pkg/postgresql/... ./tests/mysql/testkit ./tests/mysql/mysqlfixture ./tests/mysql/static ./tests/mysql/dynamic -count=1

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
