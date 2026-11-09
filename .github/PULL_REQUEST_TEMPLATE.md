## 1. Summary of Changes
<!-- Briefly describe the problem solved, feature introduced, or background of the refactoring. Link related issues below. -->

Related Issue: Fixes #<!-- Enter related issue number, or N/A -->

### Type of Change
- [ ] 🐛 Bug fix
- [ ] ✨ New feature / rule
- [ ] ⚡ Performance improvement / cost model tuning
- [ ] 📝 Documentation / localization update
- [ ] 🧪 Tests / fixtures / benchmarks
- [ ] 🔨 Infrastructure / CI / tooling

---

## 2. Affected Architectural Layer
> [!NOTE]
> Please confirm that the fix addresses the root cause at its owning layer. Avoid patching higher layers with SQL string pattern matching to work around defects in lower-level parser, metadata, or cost models.

- [ ] `pkg/*/parser` / `binder`: SQL parsing, AST, token/field positions, aliases, query blocks, and name binding
- [ ] `pkg/*/explain`: Native EXPLAIN plan parsing, nodes, fields, and condition mapping
- [ ] `pkg/*/db` (Metadata): Schema, indexes, statistics, sampling, permissions, and cache management
- [ ] `pkg/*/optimizer` (Rules): Rule auditing, issue production, severity evaluation, suggestion deduplication, and stable ordering
- [ ] `pkg/*/cost` (Cost / What-if): Selectivity, access paths, physical operator simulation, and whole-query cost decisions
- [ ] `pkg/analysis` (Public Contract): Public analysis interface, data contracts, serialization, and cross-database models
- [ ] `locales/` / `docs/`: Localization resources, rule reference manuals, and architecture specifications

---

## 3. SQL Semantics & Safety Checklist
> [!IMPORTANT]
> Optimization and rewrites must never compromise SQL result correctness. Please verify the following checklist:

- [ ] **Semantic Equivalence**: The change preserves NULL three-valued logic, implicit type conversion, character sets/collations, and preserved-row semantics for `INNER/LEFT/RIGHT/FULL JOIN`.
- [ ] **Subqueries & Set Operations**: Boundary consistency has been verified for subqueries, `IN/NOT IN/EXISTS`, `DISTINCT`, `GROUP BY`, window functions, and set operations.
- [ ] **Read-Only Safety**: The primary analysis path **only reads metadata and executes read-only `EXPLAIN` without `ANALYZE`**. It never executes caller-provided DML or DDL.
- [ ] **Sanitization & Redaction**: The submitted code, tests, logs, documentation, and golden files contain **no** hardcoded real DSNs, passwords, private IPs, production table names, or confidential business data.

---

## 4. Verification Evidence

### 4.1 Test Coverage
- [ ] **Regression Test**: Defect fixes include regression test cases that reliably reproduce on the previous codebase.
- [ ] **Rule Completeness**: New or modified rules cover positive, negative, and boundary cases.
- [ ] **Determinism**: Assertions check stable semantic fields and issue codes rather than fragile formatted strings or nondeterministic map iteration orders.

### 4.2 Commands Run Locally
<!-- Check and list the commands actually executed locally, starting from the narrowest scope to broader verification -->
- [ ] `gofmt -w <changed-files>`
- [ ] `go test ./pkg/... -count=1`
- [ ] `make ci-fast` (runs all unit tests, contract tests, static checks, and fixture replay)
- [ ] `make test-race` (required when touching concurrent caches, shared statistics, global optimization, or shared state)
- [ ] Real-database integration tests (opt-in, executed in a safe disposable environment, e.g., `make test-mysql` / `make test-postgresql`)

### 4.3 Untested Scope & Justification
<!-- If real-database tests, multi-version matrices, or stress benchmarks were not run, explain why (e.g., pure documentation edit, no real-database dependency) -->


---

## 5. Golden Files, Thresholds & Documentation
- **Golden / Fixture Changes**:
  - [ ] No golden files or fixtures modified
  - [ ] Golden files adjusted (**must explain justification below**: prove that differences stem from intended algorithm or database-version changes rather than masking errors)
- **Documentation & Localization**:
  - [ ] Public API or behavior changes have been synchronized to both English and Chinese READMEs or `docs/api.md`
  - [ ] Rule changes have been updated in `docs/rules/` dialect reference manuals and status tables
  - [ ] New or modified diagnostic messages include default English messages (`i18n.Message`) and Chinese translations (`locales/*/zh.toml`)

---

## 6. Remaining Limitations & Follow-Up Work
<!-- Are there known boundary limitations, unsupported syntax edge cases, or deferred optimization items? -->
