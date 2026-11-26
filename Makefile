GO ?= go
export CASE
MYSQL_FIXTURE_VERSION ?= 8.0.45
FIXTURE_DIR ?= tests/mysql/workloads/fixtures/mysql-$(MYSQL_FIXTURE_VERSION)
MYSQL_CAPTURE_DIR ?=
MYSQL_CAPTURE_FLAGS ?=
MYSQL_LIVE_PLANBENCH_CASES ?= tests/mysql/workloads/canonical.yaml
MYSQL_LIVE_PLANBENCH_OUT ?= /tmp/sql-gunyu-mysql-live-planbench
MYSQL_LIVE_PLANBENCH_FLAGS ?= -explain-only -allow-dml
MYSQL_LIVEIX_OUT ?= /tmp/sql-gunyu-mysql-liveix
MYSQL_PACKAGES ?= ./tests/mysql ./pkg/mysql/cost
MYSQL_INTEGRATION_TAGS ?= mysql_integration
POSTGRES_INTEGRATION_TAGS ?= postgresql_integration
# Active source coverage scope: shared PG behavior and native HypoPG evaluation.
POSTGRES_HYPOPG_PACKAGES = ./pkg/postgresql ./pkg/postgresql/db ./pkg/postgresql/explain ./pkg/postgresql/locale ./pkg/postgresql/optimizer ./pkg/postgresql/parser ./pkg/postgresql/profile ./pkg/postgresql/cost/native_hypopg

define assert_named_tests
	@count=`$(GO) test $(1) -list '$(2)' | awk '/^Test/{count++} END{print count+0}'`; \
		test "$$count" -gt 0 || (echo "no tests matched $(2) in $(1)"; exit 1)
endef

# Go can exit successfully when a test is skipped or the pattern matches
# nothing. Require each named top-level test to pass and reject subtest skips.
define run_required_postgresql_tests
	@output=$$(mktemp) || exit 1; trap 'rm -f "$$output"' EXIT HUP INT TERM; \
		status=0; $(GO) test -json -count=1 -tags $(POSTGRES_INTEGRATION_TAGS) $(1) -run '$(2)' > "$$output" || status=$$?; \
		cat "$$output"; test "$$status" -eq 0 && \
		awk -v pattern='$(2)' -v expected=$(3) '\
			/"Action":"skip"/ { skipped++ } \
			/"Action":"pass"/ && match($$0, /"Test":"[^"]+"/) { \
				name = substr($$0, RSTART + 8, RLENGTH - 9); \
				if (name ~ pattern && !passed[name]++) count++; \
			} \
			END { \
				if (skipped || count != expected) { \
					printf "required PostgreSQL tests %s: %d/%d passed, %d skipped\n", pattern, count, expected, skipped; \
					exit 1; \
				} \
			}' "$$output"
endef

.PHONY: ci ci-fast test test-unit test-offline test-common-contract test-matrix-lint test-golden test-golden-mysql test-golden-postgresql test-fixtures test-race check-no-archive-go vet diff-check mysql-init capture-mysql-fixtures test-mysql test-mysql-offline test-mysql-static test-mysql-explain test-mysql-metadata test-mysql-dynamic test-mysql-advisor test-mysql-cost test-mysql-whatif test-mysql-fixtures test-mysql-smoke test-mysql-matrix test-mysql-qualification test-mysql-planbench-live test-mysql-liveix test-mysql-live test-shadow test-postgresql test-postgresql-offline test-postgresql-static test-postgresql-explain test-postgresql-metadata test-postgresql-dynamic test-postgresql-advisor test-postgresql-whatif test-postgresql-fixtures test-postgresql-smoke test-postgresql-matrix test-postgresql-no-hypopg test-postgresql-hypopg benchmark benchmark-mysql benchmark-postgresql

ci-fast: vet test-offline diff-check

ci: ci-fast test-race

test: test-offline

check-no-archive-go:
	@found=$$( \
		for dir in tests/*/workloads/results; do \
			[ -d "$$dir" ] || continue; \
			find "$$dir" -name '*.go' -print; \
		done | LC_ALL=C sort \
	); \
	if [ -n "$$found" ]; then \
		printf 'error: loose .go files found under tests/*/workloads/results (archive them into .tar.gz or remove them before running go ./...):\n%s\n' "$$found" >&2; \
		exit 1; \
	fi

test-unit: check-no-archive-go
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

test-golden-postgresql: test-postgresql-whatif test-postgresql-fixtures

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

test-postgresql-whatif:
	$(call assert_named_tests,./pkg/postgresql,^TestHypoPGPublicContractGolden$$)
	$(call assert_named_tests,./pkg/postgresql/cost/native_hypopg,^TestNativeProviderUsesOneSessionForBaselineSinglesAndCombination$$)
	$(GO) test ./pkg/postgresql -run '^(TestHypoPG|TestAgentUsesHypoPG)' -count=1
	$(GO) test ./pkg/postgresql/cost/native_hypopg -count=1

test-postgresql-fixtures:
	$(call assert_named_tests,./tests/postgresql,^(TestCanonicalPG17NativePlanFixture|TestCanonicalPG17NativeFixtureRejectsDifferentVersion)$$)
	$(GO) test ./tests/postgresql -run '^(TestCanonicalPG17NativePlanFixture|TestCanonicalPG17NativeFixtureRejectsDifferentVersion)$$' -count=1

.PHONY: test-postgresql-diversity test-postgresql-diversity-live test-postgresql-source-inventory test-postgresql-source-coverage test-postgresql-source-coverage-live test-postgresql-hypopg-missing

test-postgresql-diversity:
	$(call assert_named_tests,./internal/postgresqltestworkload,^TestDiversity)
	$(call assert_named_tests,./pkg/postgresql,^(TestSQLDiversity|TestRelationCatalog))
	$(call assert_named_tests,./pkg/postgresql/optimizer,^(TestSQLDiversity|TestStatementCandidateSQLLiteral))
	$(call assert_named_tests,./tests/postgresql,^TestSQLDiversityPlanbench)
	$(GO) test ./internal/postgresqltestworkload ./pkg/postgresql ./pkg/postgresql/optimizer ./tests/postgresql -run '^(TestDiversity|TestSQLDiversity|TestRelationCatalog|TestStatementCandidateSQLLiteral)' -count=1

test-postgresql-diversity-live:
	@test -n "$$SQL_GUNYU_POSTGRES_TEST_DSN" || (echo "set SQL_GUNYU_POSTGRES_TEST_DSN for a disposable PostgreSQL database"; exit 1)
	$(GO) test -tags $(POSTGRES_INTEGRATION_TAGS) ./tests/postgresql -run '^TestSQLDiversityNativeSemantics$$' -count=1 -v

test-postgresql-source-inventory:
	$(call assert_named_tests,./internal/postgresqltestworkload,^TestSourceCoverageInventory$$)
	$(GO) test ./internal/postgresqltestworkload -run '^TestSourceCoverage' -count=1

# Check source inventory and evidence in the active HypoPG scope.
# Inventory integrity is not proof that the remaining capability gaps are closed.
test-postgresql-source-coverage:
	$(call assert_named_tests,./internal/postgresqltestworkload,^TestSourceCoverageInventory$$)
	$(GO) test ./internal/postgresqltestworkload ./internal/analysisinput ./internal/analysisreport ./pkg/analysis $(POSTGRES_HYPOPG_PACKAGES) ./tests/postgresql -count=1

test-postgresql-source-coverage-live:
	@test -n "$$SQL_GUNYU_POSTGRES_TEST_DSN" || (echo "set SQL_GUNYU_POSTGRES_TEST_DSN for a disposable PostgreSQL database"; exit 1)
	$(MAKE) test-postgresql-hypopg
	$(call run_required_postgresql_tests,./tests/postgresql,^(TestSQLDiversityNativeSemantics|TestNativeScenarioSemantics|TestRealStatsNativeSemantics|TestNativeCleanupFailures|TestExistsOrderAndLimitNativeSemantics)$$,5)
	$(call run_required_postgresql_tests,./pkg/postgresql,^(TestConnectedPipelineExplainsOnce|TestPostgreSQLConnectedRequestIndexSelection|TestPostgreSQLDiagnosticsWithHypoPGDisabled)$$,3)
	$(call run_required_postgresql_tests,./pkg/postgresql,^TestPostgreSQLManagedObjectsAreFullyCleaned$$,1)

test-postgresql-source-coverage-live: export SQL_GUNYU_POSTGRES_VERIFY_RESIDUE = 1

test-postgresql-offline: test-postgresql-static test-postgresql-explain test-postgresql-metadata test-postgresql-dynamic test-postgresql-advisor test-postgresql-whatif test-postgresql-fixtures test-postgresql-diversity test-postgresql-source-inventory

test-race:
	$(GO) test -race ./pkg/mysql/... ./pkg/postgresql/... ./tests/mysql/testkit ./tests/mysql/mysqlfixture ./tests/mysql/static ./tests/mysql/dynamic -count=1

vet: check-no-archive-go
	$(GO) vet ./...

diff-check:
	git diff --check
	git diff --cached --check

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

test-mysql-qualification:
	@dsn="$${SQL_GUNYU_MYSQL_QUALIFICATION_DSN:-$$SQL_GUNYU_MYSQL_TEST_DSN}"; \
		ver="$${SQL_GUNYU_PHASE3D_VERSION:-$$SQL_GUNYU_MYSQL_LIVE_VERSION}"; \
		missing=""; \
		test -n "$$dsn" || missing="$${missing}  - SQL_GUNYU_MYSQL_QUALIFICATION_DSN or SQL_GUNYU_MYSQL_TEST_DSN (dedicated empty sql_gunyu_phase3d_test schema on loopback)\n"; \
		test "$$SQL_GUNYU_PHASE3D_MUTATE" = "1" || missing="$${missing}  - SQL_GUNYU_PHASE3D_MUTATE=1\n"; \
		case "$$ver" in 8.0.*) ;; *) missing="$${missing}  - SQL_GUNYU_PHASE3D_VERSION (or SQL_GUNYU_MYSQL_LIVE_VERSION) exact authorized MySQL 8.0.x patch, e.g. 8.0.45\n" ;; esac; \
		if [ -n "$$missing" ]; then \
			printf "missing required environment variables for test-mysql-qualification:\n%b" "$$missing" >&2; \
			exit 1; \
		fi; \
		SQL_GUNYU_MYSQL_TEST_DSN="$$dsn" SQL_GUNYU_PHASE3D_VERSION="$$ver" \
			$(GO) test -tags $(MYSQL_INTEGRATION_TAGS) ./tests/mysql/mysqlplanbench -run '^TestIndexDesignQualification$$' -count=1 -v || exit $$?; \
		replay="$${SQL_GUNYU_PHASE3D_REPLAY:-$$SQL_GUNYU_PHASE3D_OUTPUT}"; \
		if [ -n "$$replay" ]; then \
			SQL_GUNYU_PHASE3D_REPLAY="$$replay" $(GO) test -tags $(MYSQL_INTEGRATION_TAGS) ./tests/mysql/mysqlplanbench -run '^TestRecordedDesignReplay$$' -count=1 -v; \
		else \
			echo "skipping TestRecordedDesignReplay: set SQL_GUNYU_PHASE3D_OUTPUT or SQL_GUNYU_PHASE3D_REPLAY to verify offline replay"; \
		fi

test-mysql-planbench-live:
	@test -n "$$SQL_GUNYU_MYSQL_TEST_DSN" || (echo "set SQL_GUNYU_MYSQL_TEST_DSN for MySQL live planbench"; exit 1)
	$(GO) run ./tests/mysql/mysqlplanbench \
		-cases "$(MYSQL_LIVE_PLANBENCH_CASES)" \
		-output "$(MYSQL_LIVE_PLANBENCH_OUT)" \
		$(MYSQL_LIVE_PLANBENCH_FLAGS)

test-mysql-liveix:
	@test -n "$$SQL_GUNYU_MYSQL_TEST_DSN" || (echo "set SQL_GUNYU_MYSQL_TEST_DSN for loopback MySQL live index replay"; exit 1)
	@out="$${LIVE_REPLAY_OUT:-$(MYSQL_LIVEIX_OUT)}"; \
		ver="$${SQL_GUNYU_LIVEIX_EXPECT_VERSION:-$$SQL_GUNYU_MYSQL_LIVE_VERSION}"; \
		if [ -n "$$ver" ]; then \
			LIVE_REPLAY_OUT="$$out" SQL_GUNYU_LIVEIX_EXPECT_VERSION="$$ver" \
				$(GO) test -tags liveix ./tests/mysql/indexmatrix -run '^TestLiveIndexReplay$$' -count=1 -v; \
		else \
			LIVE_REPLAY_OUT="$$out" \
				$(GO) test -tags liveix ./tests/mysql/indexmatrix -run '^TestLiveIndexReplay$$' -count=1 -v; \
		fi

# Run all authorized live MySQL integration suites in order.
# Continues independent suites after a failure (except mysql-init) and exits nonzero if any fails.
test-mysql-live:
	@missing=""; \
		test -n "$$SQL_GUNYU_MYSQL_TEST_DSN" || missing="$${missing}  - SQL_GUNYU_MYSQL_TEST_DSN (disposable test schema on loopback, e.g. test_gunyu)\n"; \
		test -n "$$SQL_GUNYU_MYSQL_SHADOW_DSN" || missing="$${missing}  - SQL_GUNYU_MYSQL_SHADOW_DSN (disposable shadow schema, e.g. test_gunyu_shadow)\n"; \
		case "$$SQL_GUNYU_MYSQL_LIVE_VERSION" in 8.0.*) ;; *) missing="$${missing}  - SQL_GUNYU_MYSQL_LIVE_VERSION (exact authorized MySQL 8.0.x patch, e.g. 8.0.45)\n" ;; esac; \
		test "$$SQL_GUNYU_PHASE3D_MUTATE" = "1" || missing="$${missing}  - SQL_GUNYU_PHASE3D_MUTATE=1 (explicit authorization for sql_gunyu_phase3d_test DDL/DML)\n"; \
		if [ -n "$$missing" ]; then \
			printf "missing required environment variables for test-mysql-live:\n%b" "$$missing" >&2; \
			exit 1; \
		fi; \
		test_schema=$$(awk 'BEGIN { \
			dsn = ENVIRON["SQL_GUNYU_MYSQL_TEST_DSN"]; \
			at = 0; \
			for (i = 1; i <= length(dsn); i++) { if (substr(dsn, i, 1) == "@") at = i; } \
			rest = substr(dsn, at + 1); \
			slash = index(rest, "/"); \
			if (slash == 0) exit 1; \
			after = substr(rest, slash + 1); \
			q = index(after, "?"); \
			schema = (q > 0) ? substr(after, 1, q - 1) : after; \
			if (schema == "") exit 1; \
			printf "%s", schema; \
		}') || { echo "failed to parse target schema from SQL_GUNYU_MYSQL_TEST_DSN" >&2; exit 1; }; \
		qual_dsn="$$SQL_GUNYU_MYSQL_QUALIFICATION_DSN"; \
		if [ -z "$$qual_dsn" ]; then \
			qual_dsn=$$(awk 'BEGIN { \
				dsn = ENVIRON["SQL_GUNYU_MYSQL_TEST_DSN"]; \
				at = 0; \
				for (i = 1; i <= length(dsn); i++) { if (substr(dsn, i, 1) == "@") at = i; } \
				rest = substr(dsn, at + 1); \
				slash = index(rest, "/"); \
				if (slash == 0) exit 1; \
				prefix = substr(dsn, 1, at + slash); \
				after = substr(rest, slash + 1); \
				q = index(after, "?"); \
				params = (q > 0) ? substr(after, q) : ""; \
				printf "%ssql_gunyu_phase3d_test%s", prefix, params; \
			}') || { echo "failed to derive sql_gunyu_phase3d_test DSN; set SQL_GUNYU_MYSQL_QUALIFICATION_DSN explicitly" >&2; exit 1; }; \
		fi; \
		qual_runtime="$${SQL_GUNYU_PHASE3D_RUNTIME:-1}"; \
		qual_out="$${SQL_GUNYU_PHASE3D_OUTPUT:-/tmp/sql-gunyu-phase3d-$$(date +%Y%m%d-%H%M%S)-$$$$.json}"; \
		liveix_ver="$${SQL_GUNYU_LIVEIX_EXPECT_VERSION:-$$SQL_GUNYU_MYSQL_LIVE_VERSION}"; \
		planbench_flags="$(MYSQL_LIVE_PLANBENCH_FLAGS)"; \
		case " $$planbench_flags " in \
			*" -prepare-local-from "*|*" -prepare-local-from="*|*" -no-ddl "*) ;; \
			*) planbench_flags="$$planbench_flags -prepare-local-from $$test_schema" ;; \
		esac; \
		$(MAKE) mysql-init || exit $$?; \
		status=0; \
		$(MAKE) test-mysql-smoke || status=1; \
		$(MAKE) test-mysql-matrix || status=1; \
		$(MAKE) test-shadow || status=1; \
		SQL_GUNYU_MYSQL_QUALIFICATION_DSN="$$qual_dsn" \
			SQL_GUNYU_PHASE3D_VERSION="$$SQL_GUNYU_MYSQL_LIVE_VERSION" \
			SQL_GUNYU_PHASE3D_RUNTIME="$$qual_runtime" \
			SQL_GUNYU_PHASE3D_OUTPUT="$$qual_out" \
			$(MAKE) test-mysql-qualification || status=1; \
		MYSQL_LIVE_PLANBENCH_FLAGS="$$planbench_flags" \
			$(MAKE) test-mysql-planbench-live || status=1; \
		SQL_GUNYU_LIVEIX_EXPECT_VERSION="$$liveix_ver" \
			$(MAKE) test-mysql-liveix || status=1; \
		exit $$status

test-shadow:
	@test -n "$$SQL_GUNYU_MYSQL_SHADOW_DSN" || (echo "set SQL_GUNYU_MYSQL_SHADOW_DSN for shadow MySQL integration tests"; exit 1)
	$(GO) test -tags $(MYSQL_INTEGRATION_TAGS) ./pkg/mysql/cost -run '^TestShadowMySQLBackendWithRealInvisibleIndex$$' -count=1 -v

test-postgresql: test-postgresql-smoke

test-postgresql-smoke:
	@test -n "$$SQL_GUNYU_POSTGRES_TEST_DSN" || (echo "set SQL_GUNYU_POSTGRES_TEST_DSN for a disposable PostgreSQL 16/17 database"; exit 1)
	$(GO) test -tags $(POSTGRES_INTEGRATION_TAGS) ./pkg/postgresql -run '^(TestPostgreSQLConnectedCatalogReadOnly|TestPostgreSQLConnectedExplainSmoke)$$' -count=1 -v

test-postgresql-matrix:
	@test -n "$$SQL_GUNYU_POSTGRES_TEST_DSN" || (echo "set SQL_GUNYU_POSTGRES_TEST_DSN for a disposable PostgreSQL 16/17 database"; exit 1)
	$(GO) test -tags $(POSTGRES_INTEGRATION_TAGS) ./pkg/postgresql -run '^(TestPostgreSQLConnectedCatalogReadOnly|TestPostgreSQLConnectedExplainSmoke|TestPostgreSQLDiagnosticsWithHypoPGDisabled)$$' -count=1 -v
	$(GO) test -tags $(POSTGRES_INTEGRATION_TAGS) ./tests/postgresql -run '^TestCanonicalPostgreSQLSyntaxPlansOnRealServer$$' -count=1 -v
	$(MAKE) test-postgresql-diversity-live
	SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1 $(GO) test -tags $(POSTGRES_INTEGRATION_TAGS) ./pkg/postgresql -run '^TestPostgreSQLManagedObjectsAreFullyCleaned$$' -count=1 -v

test-postgresql-no-hypopg:
	@test -n "$$SQL_GUNYU_POSTGRES_TEST_DSN" || (echo "set SQL_GUNYU_POSTGRES_TEST_DSN for a disposable PostgreSQL database"; exit 1)
	$(GO) test -tags $(POSTGRES_INTEGRATION_TAGS) ./pkg/postgresql -run '^(TestPostgreSQLConnectedCatalogReadOnly|TestPostgreSQLDiagnosticsWithHypoPGDisabled)$$' -count=1 -v
	SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1 $(GO) test -tags $(POSTGRES_INTEGRATION_TAGS) ./pkg/postgresql -run '^TestPostgreSQLManagedObjectsAreFullyCleaned$$' -count=1 -v

test-postgresql-hypopg:
	@case "$$SQL_GUNYU_POSTGRES_TEST_DSN" in *[![:space:]]*) ;; *) echo "set SQL_GUNYU_POSTGRES_TEST_DSN for a disposable PostgreSQL database with HypoPG"; exit 1 ;; esac
	@case "$$SQL_GUNYU_POSTGRES_EXPECT_MAJOR" in 16|17) ;; *) echo "set SQL_GUNYU_POSTGRES_EXPECT_MAJOR to 16 or 17"; exit 1 ;; esac
	$(call run_required_postgresql_tests,./pkg/postgresql/cost/native_hypopg,^TestHypoPGSameSessionVisibilityIsolationAndCleanup$$,1)
	$(call run_required_postgresql_tests,./pkg/postgresql,^(TestAgentHypoPGRequiredOnRealServer|TestAgentHypoPGIndexCandidateAttribution|TestAgentHypoPGIndexAlternativesAndBudget|TestAgentHypoPGComplexIndexCandidates|TestAgentHypoPGPredicateAttribution|TestAgentHypoPGRequestBoundaries)$$,6)

test-postgresql-hypopg-missing:
	@case "$$SQL_GUNYU_POSTGRES_TEST_DSN" in *[![:space:]]*) ;; *) echo "set SQL_GUNYU_POSTGRES_TEST_DSN for a disposable PostgreSQL database without HypoPG"; exit 1 ;; esac
	@case "$$SQL_GUNYU_POSTGRES_EXPECT_MAJOR" in 16|17) ;; *) echo "set SQL_GUNYU_POSTGRES_EXPECT_MAJOR to 16 or 17"; exit 1 ;; esac
	$(call run_required_postgresql_tests,./pkg/postgresql,^TestAgentHypoPGOnRealServerWithoutExtension$$,1)

benchmark: benchmark-mysql benchmark-postgresql

benchmark-mysql:
	$(GO) test ./pkg/mysql/parser ./pkg/mysql/db -run '^$$' -bench 'Benchmark(ConvertComplexSelect|TableInfoLayeredCacheGetWithSamples)$$' -benchmem -count=5

benchmark-postgresql:
	$(GO) test ./pkg/postgresql/parser -run '^$$' -bench '^BenchmarkParsePostgreSQLComplexSelect$$' -benchmem -count=5
