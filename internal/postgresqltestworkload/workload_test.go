package postgresqltestworkload

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	pgparser "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

var canonicalManifestPath = filepath.Join("..", "..", "tests", "postgresql", "workloads", "canonical.yaml")

const validManifest = `
version: 1
cases:
  - id: PG-S3-01
    title: Equality plus range and covering projection
    tags: [select, filter, range, index, include]
    profiles: [postgresql/16/v1, postgresql/17/v1]
    sql: SELECT id, amount FROM pg_orders WHERE tenant_id = 42 AND created_at >= DATE '2026-01-01'
    tables: [pg_orders]
    candidate_indexes:
      - table: pg_orders
        name: idx_pg_s3_01_tenant_created
        method: btree
        keys:
          - {column: tenant_id, direction: ASC, nulls: LAST}
          - {column: created_at, direction: ASC, nulls: LAST}
        include: [id, amount]
    expected:
      recommendation: ACTION
      cost_class: CALIBRATED_30_PERCENT
      output_rows_equal: true
      native_candidate_index_required: true
`

func TestLoadCanonicalManifestValid(t *testing.T) {
	manifest, err := Load(strings.NewReader(validManifest))
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Version != FormatVersion || len(manifest.Cases) != 1 {
		t.Fatalf("manifest=%#v", manifest)
	}
	caseDefinition := manifest.Cases[0]
	if caseDefinition.ID != "PG-S3-01" || caseDefinition.Expected.CostClass != CostClassCalibrated30Percent {
		t.Fatalf("case=%#v", caseDefinition)
	}
	if got := caseDefinition.CandidateIndexes[0].Fingerprint(); got == "" {
		t.Fatal("candidate fingerprint is empty")
	}
}

func TestLoadCanonicalManifestRejectsInvalidContracts(t *testing.T) {
	tests := []struct {
		name    string
		replace string
		with    string
		want    string
	}{
		{name: "format version", replace: "version: 1", with: "version: 2", want: "version"},
		{name: "duplicate ID", replace: "cases:\n", with: "cases:\n  - id: PG-S3-01\n    title: duplicate\n    profiles: [postgresql/16/v1]\n    sql: SELECT 1\n    expected: {recommendation: NONE, cost_class: DIRECTION_AND_SHAPE}\n", want: "duplicate case ID"},
		{name: "unknown profile", replace: "postgresql/16/v1", with: "postgresql/18/v1", want: "unknown profile"},
		{name: "unknown cost class", replace: "CALIBRATED_30_PERCENT", with: "FAST_ENOUGH", want: "unknown cost class"},
		{name: "empty SQL", replace: "sql: SELECT id, amount FROM pg_orders WHERE tenant_id = 42 AND created_at >= DATE '2026-01-01'", with: "sql: '   '", want: "SQL is empty"},
		{name: "multiple statements", replace: "sql: SELECT id, amount FROM pg_orders WHERE tenant_id = 42 AND created_at >= DATE '2026-01-01'", with: "sql: SELECT 1; SELECT 2", want: "exactly one statement"},
		{name: "invalid table identifier", replace: "tables: [pg_orders]", with: "tables: ['']", want: "table identifier"},
		{name: "invalid candidate name", replace: "name: idx_pg_s3_01_tenant_created", with: "name: bad-name", want: "index identifier"},
		{name: "undeclared candidate table", replace: "table: pg_orders", with: "table: other_orders", want: "undeclared table"},
		{name: "duplicate key", replace: "- {column: created_at, direction: ASC, nulls: LAST}", with: "- {column: tenant_id, direction: ASC, nulls: LAST}", want: "duplicate key column"},
		{name: "key include overlap", replace: "include: [id, amount]", with: "include: [tenant_id, amount]", want: "both a key and INCLUDE"},
		{name: "duplicate include", replace: "include: [id, amount]", with: "include: [id, id]", want: "duplicate INCLUDE column"},
		{name: "invalid direction", replace: "direction: ASC", with: "direction: SIDEWAYS", want: "direction"},
		{name: "invalid null ordering", replace: "nulls: LAST", with: "nulls: MIDDLE", want: "NULL ordering"},
		{name: "unknown method", replace: "method: btree", with: "method: magic", want: "access method"},
		{name: "calibrated output gate", replace: "output_rows_equal: true", with: "output_rows_equal: false", want: "output_rows_equal"},
		{name: "calibrated candidate gate", replace: "native_candidate_index_required: true", with: "native_candidate_index_required: false", want: "native_candidate_index_required"},
		{name: "missing reason for unused candidate", replace: "cost_class: CALIBRATED_30_PERCENT\n      output_rows_equal: true\n      native_candidate_index_required: true", with: "cost_class: DIRECTION_AND_SHAPE\n      output_rows_equal: true\n      native_candidate_index_required: false", want: "native_candidate_unused_reason"},
		{name: "unused reason conflicts with required adoption", replace: "native_candidate_index_required: true", with: "native_candidate_index_required: true\n      native_candidate_unused_reason: kept baseline", want: "incompatible with required adoption"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			input := strings.Replace(validManifest, test.replace, test.with, 1)
			if input == validManifest {
				t.Fatalf("test replacement %q did not match", test.replace)
			}
			_, err := Load(strings.NewReader(input))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error=%v, want substring %q", err, test.want)
			}
		})
	}
}

func TestLoadCanonicalManifestRejectsUnknownAndDuplicateFields(t *testing.T) {
	for _, input := range []string{
		strings.Replace(validManifest, "title: Equality", "unknown_field: true\n    title: Equality", 1),
		strings.Replace(validManifest, "version: 1", "version: 1\nversion: 1", 1),
	} {
		if _, err := Load(strings.NewReader(input)); err == nil {
			t.Fatal("non-canonical YAML was accepted")
		}
	}
}

func TestCandidateFingerprintIsStableAndShapeSensitive(t *testing.T) {
	manifest, err := Load(strings.NewReader(validManifest))
	if err != nil {
		t.Fatal(err)
	}
	left := manifest.Cases[0].CandidateIndexes[0]
	right := left
	right.Include = append([]string(nil), left.Include...)
	if left.Fingerprint() != right.Fingerprint() {
		t.Fatal("equivalent candidate has unstable fingerprint")
	}
	right.Keys = append([]IndexKey(nil), left.Keys...)
	right.Keys[1].Direction = "DESC"
	if left.Fingerprint() == right.Fingerprint() {
		t.Fatal("direction change did not alter candidate fingerprint")
	}
}

func TestCommittedCanonicalManifestCoversPlanMatrix(t *testing.T) {
	file, err := os.Open(canonicalManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	manifest, err := Load(file)
	if err != nil {
		t.Fatal(err)
	}
	wantIDs := strings.Fields(`
		PG-S1-01 PG-S1-02 PG-S1-03 PG-S1-04 PG-S2-01 PG-S2-02
		PG-S3-01 PG-S3-02 PG-S4-01 PG-S4-02 PG-S4-03 PG-S5-01
		PG-S5-02 PG-S6-01 PG-S7-01 PG-S7-02 PG-S7-03 PG-S8-01
		PG-J1-01 PG-J1-02 PG-J2-01 PG-J3-01 PG-J3-02 PG-J3-03
		PG-J4-01 PG-J4-02 PG-J4-03 PG-J5-01 PG-J6-01
		PG-Q1-01 PG-Q2-01 PG-Q2-02 PG-Q3-01 PG-Q3-02
		PG-C1-01 PG-C1-02 PG-C1-03 PG-C2-01
		PG-O1-01 PG-O1-02 PG-O1-03 PG-A1-01 PG-A1-02 PG-A1-03
		PG-A1-04 PG-W1-01 PG-W1-02 PG-W1-03 PG-DIST-01
		PG-PAR-01 PG-PAR-02 PG-PART-01 PG-PART-02 PG-PART-03
		PG-DML-01 PG-DML-02 PG-DML-03 PG-DML-04 PG-DML-05
		PG-DML-06 PG-DML-07 PG-LOCK-01 PG-X-01 PG-X-02 PG-X-03
		PG-X-04 PG-X-05
		PG-SYNTAX-01 PG-SYNTAX-02 PG-SYNTAX-03 PG-SYNTAX-04
		PG-SYNTAX-05 PG-SYNTAX-06 PG-SYNTAX-07 PG-SYNTAX-08
		PG-SYNTAX-09 PG-SYNTAX-10 PG-SYNTAX-11 PG-SYNTAX-12
		PG-SYNTAX-13 PG-SYNTAX-14 PG-SYNTAX-15 PG-SYNTAX-16
		PG-SYNTAX-17 PG-SYNTAX-18 PG-SYNTAX-19 PG-SYNTAX-20
		PG-SYNTAX-21 PG-SYNTAX-22 PG-SYNTAX-23 PG-SYNTAX-24
		PG-SYNTAX-25 PG-SYNTAX-26 PG-SYNTAX-27 PG-SYNTAX-28
		PG-SYNTAX-29 PG-SYNTAX-30 PG-SYNTAX-31 PG-SYNTAX-32
		PG-SYNTAX-33 PG-SYNTAX-34 PG-SYNTAX-35 PG-SYNTAX-36
		PG-SYNTAX-37 PG-SYNTAX-38 PG-SYNTAX-39 PG-SYNTAX-40
		PG-SYNTAX-41 PG-SYNTAX-42 PG-SYNTAX-43 PG-SYNTAX-44
		PG-SYNTAX-45
	`)
	gotIDs := make([]string, 0, len(manifest.Cases))
	for _, caseDefinition := range manifest.Cases {
		gotIDs = append(gotIDs, caseDefinition.ID)
		if !reflect.DeepEqual(caseDefinition.Profiles, []string{"postgresql/16/v1", "postgresql/17/v1"}) {
			t.Errorf("case %s profiles=%v", caseDefinition.ID, caseDefinition.Profiles)
		}
		if caseDefinition.Expected.CostClass == CostClassCalibrated30Percent && len(caseDefinition.CandidateIndexes) == 0 {
			t.Errorf("calibrated case %s has no candidate design", caseDefinition.ID)
		}
		if (caseDefinition.Expected.CostClass == CostClassLowConfidence ||
			strings.HasPrefix(string(caseDefinition.Expected.CostClass), "NOT_EVALUABLE_")) && caseDefinition.Expected.ReasonCode == "" {
			t.Errorf("case %s has no stable reason_code", caseDefinition.ID)
		}
	}
	sort.Strings(gotIDs)
	sort.Strings(wantIDs)
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("canonical case inventory mismatch\nwant: %v\ngot:  %v", wantIDs, gotIDs)
	}
}

func TestCanonicalDiagnosticCasesDeclareNativeEvidenceAndNoCandidateReason(t *testing.T) {
	file, err := os.Open(canonicalManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	manifest, err := Load(file)
	if err != nil {
		t.Fatal(err)
	}
	wantRoots := map[string]string{
		"PG-S7-03": "Bitmap Heap Scan",
		"PG-S8-01": "Seq Scan",
	}
	for _, definition := range manifest.Cases {
		wantRoot, ok := wantRoots[definition.ID]
		if !ok {
			continue
		}
		delete(wantRoots, definition.ID)
		if len(definition.CandidateIndexes) != 0 || definition.Expected.NativeCandidateIndexRequired {
			t.Fatalf("%s unexpectedly declares an optimization candidate", definition.ID)
		}
		if definition.Expected.NativeBaselineRoot != wantRoot || strings.TrimSpace(definition.Expected.NoCandidateReason) == "" {
			t.Fatalf("%s diagnostic evidence=%#v", definition.ID, definition.Expected)
		}
	}
	if len(wantRoots) != 0 {
		t.Fatalf("missing diagnostic cases: %v", wantRoots)
	}
}

func TestCanonicalPostgreSQLSpecificSyntaxCoverage(t *testing.T) {
	file, err := os.Open(canonicalManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	manifest, err := Load(file)
	if err != nil {
		t.Fatal(err)
	}
	wantFeatures := map[string][]pgparser.Feature{
		"PG-SYNTAX-16": {pgparser.FeatureLateral},
		"PG-SYNTAX-18": {pgparser.FeatureCTE, pgparser.FeatureSubquery, pgparser.FeatureSetOperation},
		"PG-SYNTAX-19": {pgparser.FeatureCTE, pgparser.FeatureSubquery, pgparser.FeatureReturning},
		"PG-SYNTAX-20": {pgparser.FeatureReturning},
		"PG-SYNTAX-21": {pgparser.FeatureMerge},
		"PG-SYNTAX-22": {pgparser.FeatureRowLocking},
		"PG-SYNTAX-24": {pgparser.FeatureSubquery},
		"PG-SYNTAX-28": {pgparser.FeatureSetOperation},
		"PG-SYNTAX-41": {pgparser.FeatureReturning},
		"PG-SYNTAX-42": {pgparser.FeatureOnConflict},
		"PG-SYNTAX-43": {pgparser.FeatureDeleteUsing, pgparser.FeatureReturning},
		"PG-SYNTAX-44": {pgparser.FeatureMerge},
	}
	wantNodes := map[string][]string{
		"PG-SYNTAX-01": {"A_Expr", "TypeCast"},
		"PG-SYNTAX-02": {"A_Expr", "TypeCast"},
		"PG-SYNTAX-03": {"A_Expr"},
		"PG-SYNTAX-04": {"A_Expr", "A_ArrayExpr"},
		"PG-SYNTAX-05": {"A_Indirection", "A_Indices"},
		"PG-SYNTAX-06": {"A_Expr", "TypeCast"},
		"PG-SYNTAX-07": {"A_Expr"},
		"PG-SYNTAX-08": {"A_Expr"},
		"PG-SYNTAX-09": {"A_Expr"},
		"PG-SYNTAX-10": {"RowExpr", "SortBy"},
		"PG-SYNTAX-11": {"FuncCall"},
		"PG-SYNTAX-12": {"FuncCall", "SortBy"},
		"PG-SYNTAX-13": {"GroupingSet"},
		"PG-SYNTAX-14": {"WindowDef"},
		"PG-SYNTAX-15": {"SortBy"},
		"PG-SYNTAX-16": {"RangeFunction"},
		"PG-SYNTAX-17": {"RangeTableSample"},
		"PG-SYNTAX-18": {"CTESearchClause", "CTECycleClause"},
		"PG-SYNTAX-19": {"UpdateStmt", "CommonTableExpr"},
		"PG-SYNTAX-20": {"InsertStmt"},
		"PG-SYNTAX-21": {"MergeStmt", "MergeWhenClause"},
		"PG-SYNTAX-22": {"LockingClause"},
		"PG-SYNTAX-23": {"RangeVar"},
		"PG-SYNTAX-24": {"RangeSubselect"},
		"PG-SYNTAX-25": {"RangeFunction"},
		"PG-SYNTAX-26": {"CollateClause", "SortBy"},
		"PG-SYNTAX-27": {"A_Expr", "TypeCast"},
		"PG-SYNTAX-28": {"SelectStmt"},
		"PG-SYNTAX-29": {"A_Expr"},
		"PG-SYNTAX-30": {"A_Expr", "FuncCall"},
		"PG-SYNTAX-31": {"A_Expr", "TypeCast"},
		"PG-SYNTAX-32": {"A_Expr", "FuncCall"},
		"PG-SYNTAX-33": {"XmlExpr", "FuncCall"},
		"PG-SYNTAX-34": {"FuncCall", "SortBy"},
		"PG-SYNTAX-35": {"GroupingSet"},
		"PG-SYNTAX-36": {"FuncCall", "TypeCast"},
		"PG-SYNTAX-37": {"A_Expr"},
		"PG-SYNTAX-38": {"BooleanTest"},
		"PG-SYNTAX-39": {"RangeFunction"},
		"PG-SYNTAX-40": {"RangeVar"},
		"PG-SYNTAX-41": {"InsertStmt"},
		"PG-SYNTAX-42": {"OnConflictClause"},
		"PG-SYNTAX-43": {"DeleteStmt"},
		"PG-SYNTAX-44": {"MergeWhenClause"},
		"PG-SYNTAX-45": {"SelectStmt"},
	}
	seen := make(map[string]struct{})
	for _, definition := range manifest.Cases {
		if !strings.HasPrefix(definition.ID, "PG-SYNTAX-") {
			continue
		}
		seen[definition.ID] = struct{}{}
		if !reflect.DeepEqual(definition.Tags, []string{"syntax", "postgresql-specific"}) {
			t.Errorf("%s tags=%v", definition.ID, definition.Tags)
		}
		statement, err := pgparser.Parse(definition.SQL)
		if err != nil {
			t.Errorf("%s parse: %v", definition.ID, err)
			continue
		}
		for _, feature := range wantFeatures[definition.ID] {
			if !statement.HasFeature(feature) {
				t.Errorf("%s missing retained feature %s; got %v", definition.ID, feature, statement.Features)
			}
		}
		for _, node := range wantNodes[definition.ID] {
			if !hasNativeNodeSuffix(statement.NativeNodeTypes, node) {
				t.Errorf("%s missing native node %s; got %v", definition.ID, node, statement.NativeNodeTypes)
			}
		}
	}
	if len(seen) != 45 {
		t.Fatalf("PostgreSQL-specific syntax inventory=%d want=45", len(seen))
	}
	for id := range wantNodes {
		if _, ok := seen[id]; !ok {
			t.Errorf("syntax assertion %s has no canonical case", id)
		}
	}
}

func hasNativeNodeSuffix(values []string, suffix string) bool {
	for _, value := range values {
		if value == suffix || strings.HasSuffix(value, "."+suffix) {
			return true
		}
	}
	return false
}

func TestCanonicalSQLUsesTheProjectParserAndBinder(t *testing.T) {
	file, err := os.Open(canonicalManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	manifest, err := Load(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, caseDefinition := range manifest.Cases {
		caseDefinition := caseDefinition
		t.Run(caseDefinition.ID, func(t *testing.T) {
			statement, err := pgparser.Parse(caseDefinition.SQL)
			if err != nil {
				t.Fatalf("project PostgreSQL parser rejected canonical SQL: %v", err)
			}
			if statement.SQL != caseDefinition.SQL || len(statement.QueryBlocks) == 0 {
				t.Fatalf("project parser lost source/query-block identity: %#v", statement)
			}
			catalog := make([]pgparser.RelationMetadata, 0, len(caseDefinition.Tables))
			wantOIDs := make(map[uint32]struct{}, len(caseDefinition.Tables))
			for i, table := range caseDefinition.Tables {
				oid := uint32(100 + i)
				catalog = append(catalog, pgparser.RelationMetadata{OID: oid, NamespaceOID: 2200, Schema: "public", Name: table})
				wantOIDs[oid] = struct{}{}
			}
			bound, err := pgparser.Bind(statement, catalog, []string{"public"})
			if err != nil {
				t.Fatalf("project PostgreSQL binder rejected canonical SQL: %v", err)
			}
			gotOIDs := make(map[uint32]struct{}, len(bound.Relations))
			for _, relation := range bound.Relations {
				if !relation.IsCTE && relation.OID != 0 {
					gotOIDs[relation.OID] = struct{}{}
				}
			}
			if !reflect.DeepEqual(gotOIDs, wantOIDs) {
				t.Fatalf("bound physical relation identities=%v want=%v", gotOIDs, wantOIDs)
			}
		})
	}
}
