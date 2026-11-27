package optimizer

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

const (
	globalCostGoldenManifestVersion = 1
	globalCostGoldenSnapshotVersion = 1
	globalCostGoldenFloatDigits     = 6
	globalCostGoldenCaseFile        = "testdata/global_cost_golden.json"
	globalCostGoldenSnapshotDir     = "testdata/global_cost_golden"
)

var (
	updateGlobalCostGolden = flag.Bool(
		"update-global-cost-golden",
		false,
		"rewrite reviewed GlobalCost golden snapshots after semantic checks pass",
	)
	globalCostGoldenNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_]*$`)
)

type globalCostGoldenManifest struct {
	FormatVersion int                    `json:"format_version"`
	Cases         []globalCostGoldenCase `json:"cases"`
}

type globalCostGoldenTable struct {
	Rows    int64            `json:"rows"`
	Columns map[string]int64 `json:"columns"`
}

type globalCostGoldenCandidate struct {
	Table   string   `json:"table"`
	Columns []string `json:"columns"`
	Unique  bool     `json:"unique,omitempty"`
}

type globalCostGoldenDetail struct {
	Operator   cost.PlanOperator `json:"operator"`
	Occurrence int               `json:"occurrence,omitempty"`
	Key        string            `json:"key"`
	Value      json.RawMessage   `json:"value"`
}

type globalCostGoldenCase struct {
	Name              string                           `json:"name"`
	SQL               string                           `json:"sql"`
	Tables            map[string]globalCostGoldenTable `json:"tables"`
	Candidates        []globalCostGoldenCandidate      `json:"candidates"`
	BeforeContains    []cost.PlanOperator              `json:"before_contains"`
	BeforeExcludes    []cost.PlanOperator              `json:"before_excludes,omitempty"`
	BeforeUsedIndexes []string                         `json:"before_used_indexes,omitempty"`
	BeforeDetails     []globalCostGoldenDetail         `json:"before_details,omitempty"`
	AfterContains     []cost.PlanOperator              `json:"after_contains"`
	AfterExcludes     []cost.PlanOperator              `json:"after_excludes,omitempty"`
	AfterUsedIndexes  []string                         `json:"after_used_indexes"`
	AfterDetails      []globalCostGoldenDetail         `json:"after_details"`
	CostRelation      string                           `json:"cost_relation"`
	OutputRowsEqual   bool                             `json:"output_rows_equal"`
}

type globalCostGoldenSnapshot struct {
	FormatVersion int                          `json:"format_version"`
	Case          string                       `json:"case"`
	Before        globalCostGoldenPlanSnapshot `json:"before"`
	After         globalCostGoldenPlanSnapshot `json:"after"`
}

type globalCostGoldenPlanSnapshot struct {
	PlanDigest   string                        `json:"plan_digest"`
	StartupCost  float64                       `json:"startup_cost"`
	TotalCost    float64                       `json:"total_cost"`
	OutputRows   int64                         `json:"output_rows"`
	RowsExamined int64                         `json:"rows_examined"`
	Confidence   float64                       `json:"confidence"`
	UsedIndexes  []string                      `json:"used_indexes"`
	Warnings     []string                      `json:"warnings,omitempty"`
	Unsupported  []string                      `json:"unsupported,omitempty"`
	Root         *globalCostGoldenNodeSnapshot `json:"root"`
}

type globalCostGoldenNodeSnapshot struct {
	Operator     cost.PlanOperator                `json:"operator"`
	StartupCost  float64                          `json:"startup_cost"`
	RunCost      float64                          `json:"run_cost"`
	TotalCost    float64                          `json:"total_cost"`
	OutputRows   int64                            `json:"output_rows"`
	CostRows     int64                            `json:"cost_rows"`
	RowsExamined int64                            `json:"rows_examined"`
	RowWidth     int64                            `json:"row_width"`
	Pipeline     bool                             `json:"pipeline"`
	Properties   globalCostGoldenPropertySnapshot `json:"properties"`
	UsedIndexes  []string                         `json:"used_indexes"`
	Details      any                              `json:"details,omitempty"`
	Children     []*globalCostGoldenNodeSnapshot  `json:"children,omitempty"`
}

type globalCostGoldenPropertySnapshot struct {
	Ordering        []globalCostGoldenOrderKey `json:"ordering,omitempty"`
	Partitioning    string                     `json:"partitioning,omitempty"`
	ParameterizedBy []string                   `json:"parameterized_by,omitempty"`
	Materialized    bool                       `json:"materialized,omitempty"`
}

type globalCostGoldenOrderKey struct {
	Table     string `json:"table"`
	Column    string `json:"column"`
	Direction string `json:"direction"`
}

type globalCostGoldenRun struct {
	Before   *cost.QueryPlanEstimate
	After    *cost.QueryPlanEstimate
	Snapshot globalCostGoldenSnapshot
}

type globalCostGoldenInputOrder struct {
	ReverseTables     bool
	ReverseCandidates bool
}

func TestGlobalCostGoldenPlans(t *testing.T) {
	manifest := loadGlobalCostGoldenManifest(t)
	validateGlobalCostGoldenManifest(t, manifest)

	expectedFiles := make(map[string]struct{}, len(manifest.Cases))
	for i := range manifest.Cases {
		test := manifest.Cases[i]
		filename := test.Name + ".golden.json"
		expectedFiles[filename] = struct{}{}

		t.Run(test.Name, func(t *testing.T) {
			first := runGlobalCostGoldenCase(t, test, globalCostGoldenInputOrder{})
			second := runGlobalCostGoldenCase(t, test, globalCostGoldenInputOrder{
				ReverseTables: true, ReverseCandidates: true,
			})

			firstJSON := marshalGlobalCostGoldenSnapshot(t, first.Snapshot)
			secondJSON := marshalGlobalCostGoldenSnapshot(t, second.Snapshot)
			if !bytes.Equal(firstJSON, secondJSON) {
				t.Fatalf("GlobalCost planning depends on table/candidate input order:\n%s",
					firstGlobalCostGoldenDifference(firstJSON, secondJSON))
			}

			assertGlobalCostGoldenSemantics(t, test, first.Before, first.After)
			path := filepath.Join(globalCostGoldenSnapshotDir, filename)
			if *updateGlobalCostGolden {
				if err := os.MkdirAll(globalCostGoldenSnapshotDir, 0o755); err != nil {
					t.Fatalf("create golden snapshot directory: %v", err)
				}
				if err := os.WriteFile(path, firstJSON, 0o644); err != nil {
					t.Fatalf("write golden snapshot %s: %v", path, err)
				}
				t.Logf("updated reviewed golden snapshot %s", path)
				return
			}

			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read golden snapshot %s: %v; initialize it with %s",
					path, err, globalCostGoldenUpdateCommand(test.Name))
			}
			if !bytes.Equal(want, firstJSON) {
				t.Fatalf("golden snapshot changed:\n%s\nReview the semantic change, then run: %s",
					firstGlobalCostGoldenDifference(want, firstJSON),
					globalCostGoldenUpdateCommand(test.Name))
			}
		})
	}

	assertNoStaleGlobalCostGoldenSnapshots(t, expectedFiles)
}

func loadGlobalCostGoldenManifest(t *testing.T) globalCostGoldenManifest {
	t.Helper()
	data, err := os.ReadFile(globalCostGoldenCaseFile)
	if err != nil {
		t.Fatal(err)
	}
	var manifest globalCostGoldenManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatalf("decode %s: %v", globalCostGoldenCaseFile, err)
	}
	return manifest
}

func validateGlobalCostGoldenManifest(t *testing.T, manifest globalCostGoldenManifest) {
	t.Helper()
	if manifest.FormatVersion != globalCostGoldenManifestVersion {
		t.Fatalf("golden manifest format_version=%d, want %d", manifest.FormatVersion, globalCostGoldenManifestVersion)
	}
	if len(manifest.Cases) == 0 {
		t.Fatal("golden manifest has no cases")
	}

	names := make(map[string]struct{}, len(manifest.Cases))
	for i, test := range manifest.Cases {
		casePath := fmt.Sprintf("cases[%d]", i)
		if !globalCostGoldenNamePattern.MatchString(test.Name) {
			t.Fatalf("%s.name=%q must match %s", casePath, test.Name, globalCostGoldenNamePattern)
		}
		if _, exists := names[test.Name]; exists {
			t.Fatalf("duplicate golden case name %q", test.Name)
		}
		names[test.Name] = struct{}{}
		if strings.TrimSpace(test.SQL) == "" {
			t.Fatalf("%s %q has empty SQL", casePath, test.Name)
		}
		if !test.OutputRowsEqual {
			t.Fatalf("%s %q must require output_rows_equal for physical-design what-if", casePath, test.Name)
		}
		switch test.CostRelation {
		case "less", "equal", "greater":
		default:
			t.Fatalf("%s %q has invalid cost_relation %q", casePath, test.Name, test.CostRelation)
		}
		if len(test.Candidates) == 0 && test.CostRelation != "equal" {
			t.Fatalf("%s %q has no candidate design, so cost_relation must be equal", casePath, test.Name)
		}
		if len(test.AfterContains) == 0 {
			t.Fatalf("%s %q must declare at least one after_contains operator", casePath, test.Name)
		}

		for table, spec := range test.Tables {
			if table == "" || table != strings.ToLower(table) {
				t.Fatalf("%s %q has non-canonical table name %q", casePath, test.Name, table)
			}
			if spec.Rows <= 0 {
				t.Fatalf("%s %q table %s rows=%d must be positive", casePath, test.Name, table, spec.Rows)
			}
			if len(spec.Columns) == 0 {
				t.Fatalf("%s %q table %s has no column statistics", casePath, test.Name, table)
			}
			for column, ndv := range spec.Columns {
				if column == "" || column != strings.ToLower(column) {
					t.Fatalf("%s %q table %s has non-canonical column %q", casePath, test.Name, table, column)
				}
				if ndv <= 0 || ndv > spec.Rows {
					t.Fatalf("%s %q column %s.%s NDV=%d must be in [1,%d]", casePath, test.Name, table, column, ndv, spec.Rows)
				}
			}
		}

		candidateKeys := make(map[string]struct{}, len(test.Candidates))
		for candidateIndex, candidate := range test.Candidates {
			spec, ok := test.Tables[candidate.Table]
			if !ok {
				t.Fatalf("%s %q candidate[%d] references unavailable table %q", casePath, test.Name, candidateIndex, candidate.Table)
			}
			if len(candidate.Columns) == 0 {
				t.Fatalf("%s %q candidate[%d] has no columns", casePath, test.Name, candidateIndex)
			}
			columns := make(map[string]struct{}, len(candidate.Columns))
			for _, column := range candidate.Columns {
				if _, ok := spec.Columns[column]; !ok {
					t.Fatalf("%s %q candidate[%d] references unavailable column %s.%s", casePath, test.Name, candidateIndex, candidate.Table, column)
				}
				if _, duplicate := columns[column]; duplicate {
					t.Fatalf("%s %q candidate[%d] repeats column %s", casePath, test.Name, candidateIndex, column)
				}
				columns[column] = struct{}{}
			}
			key := candidate.Table + "|" + strings.Join(candidate.Columns, ",") + "|" + strconv.FormatBool(candidate.Unique)
			if _, duplicate := candidateKeys[key]; duplicate {
				t.Fatalf("%s %q repeats candidate %s", casePath, test.Name, key)
			}
			candidateKeys[key] = struct{}{}
		}

		validateGlobalCostGoldenOperators(t, test.Name, "before_contains", test.BeforeContains)
		validateGlobalCostGoldenOperators(t, test.Name, "before_excludes", test.BeforeExcludes)
		validateGlobalCostGoldenOperators(t, test.Name, "after_contains", test.AfterContains)
		validateGlobalCostGoldenOperators(t, test.Name, "after_excludes", test.AfterExcludes)
		validateGlobalCostGoldenDetails(t, test.Name, "before_details", test.BeforeDetails)
		validateGlobalCostGoldenDetails(t, test.Name, "after_details", test.AfterDetails)
	}
}

func validateGlobalCostGoldenOperators(t *testing.T, caseName, field string, operators []cost.PlanOperator) {
	t.Helper()
	seen := make(map[cost.PlanOperator]struct{}, len(operators))
	for _, operator := range operators {
		if operator == "" {
			t.Fatalf("golden case %q has empty operator in %s", caseName, field)
		}
		if _, duplicate := seen[operator]; duplicate {
			t.Fatalf("golden case %q repeats operator %s in %s", caseName, operator, field)
		}
		seen[operator] = struct{}{}
	}
}

func validateGlobalCostGoldenDetails(t *testing.T, caseName, field string, details []globalCostGoldenDetail) {
	t.Helper()
	for i, detail := range details {
		if detail.Operator == "" || strings.TrimSpace(detail.Key) == "" || len(detail.Value) == 0 {
			t.Fatalf("golden case %q has incomplete %s[%d]", caseName, field, i)
		}
		if detail.Occurrence < 0 {
			t.Fatalf("golden case %q has negative %s[%d].occurrence", caseName, field, i)
		}
		var value any
		if err := json.Unmarshal(detail.Value, &value); err != nil {
			t.Fatalf("golden case %q has invalid %s[%d].value: %v", caseName, field, i, err)
		}
	}
}

func runGlobalCostGoldenCase(t *testing.T, test globalCostGoldenCase, inputOrder globalCostGoldenInputOrder) globalCostGoldenRun {
	t.Helper()
	infos := make(map[string]*db.TableInfo, len(test.Tables))
	tables := make([]string, 0, len(test.Tables))
	for table := range test.Tables {
		tables = append(tables, table)
	}
	sort.Strings(tables)
	if inputOrder.ReverseTables {
		slices.Reverse(tables)
	}
	for _, table := range tables {
		spec := test.Tables[table]
		infos[table] = globalCostTableInfo(table, spec.Rows, spec.Columns)
	}
	ctx := buildGlobalCostContext(t, test.SQL, infos)
	logical, err := cost.BuildLogicalQuery(ctx.Stmt, ctx.VTable)
	if err != nil {
		t.Fatal(err)
	}
	backend := cost.NewInternalWhatIfBackend(nil, keyedTableInfos(infos))
	baseline := cost.NewPhysicalDesign(keyedTableInfos(infos))

	optimizeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	before, err := backend.Optimize(optimizeCtx, logical, baseline, cost.DefaultGlobalOptimizeOptions())
	if err != nil {
		t.Fatalf("optimize baseline: %v", err)
	}
	assertValidGlobalCostGoldenEstimate(t, "before", before)

	candidate := baseline.Clone()
	candidates := append([]globalCostGoldenCandidate(nil), test.Candidates...)
	if inputOrder.ReverseCandidates {
		slices.Reverse(candidates)
	}
	for _, spec := range candidates {
		info := infos[spec.Table]
		index, err := info.BuildVirtualIndex(spec.Table, spec.Columns, spec.Unique)
		if err != nil {
			t.Fatalf("build candidate %s(%s): %v", spec.Table, strings.Join(spec.Columns, ","), err)
		}
		candidate.Tables[tableKey(spec.Table)].AddedIndexes = append(candidate.Tables[tableKey(spec.Table)].AddedIndexes, index)
	}
	after, err := backend.Optimize(optimizeCtx, logical, candidate, cost.DefaultGlobalOptimizeOptions())
	if err != nil {
		t.Fatalf("optimize candidate: %v", err)
	}
	assertValidGlobalCostGoldenEstimate(t, "after", after)

	snapshot := globalCostGoldenSnapshot{
		FormatVersion: globalCostGoldenSnapshotVersion,
		Case:          test.Name,
		Before:        snapshotGlobalCostGoldenPlan(t, before),
		After:         snapshotGlobalCostGoldenPlan(t, after),
	}
	return globalCostGoldenRun{Before: before, After: after, Snapshot: snapshot}
}

func assertValidGlobalCostGoldenEstimate(t *testing.T, phase string, estimate *cost.QueryPlanEstimate) {
	t.Helper()
	if estimate == nil || !estimate.Valid || estimate.Root == nil {
		t.Fatalf("%s estimate is invalid: %#v", phase, estimate)
	}
	if estimate.PlanDigest == "" {
		t.Fatalf("%s estimate has empty plan digest", phase)
	}
	assertFiniteNonNegativeGlobalCostGoldenFloat(t, phase+".startup_cost", estimate.StartupCost)
	assertFiniteNonNegativeGlobalCostGoldenFloat(t, phase+".total_cost", estimate.TotalCost)
	if estimate.OutputRows < 0 || estimate.RowsExamined < 0 {
		t.Fatalf("%s estimate has negative cardinality: output=%d examined=%d", phase, estimate.OutputRows, estimate.RowsExamined)
	}
	if !globalCostGoldenFloatsEqual(estimate.TotalCost, estimate.Root.TotalCost) ||
		!globalCostGoldenFloatsEqual(estimate.StartupCost, estimate.Root.StartupCost) {
		t.Fatalf("%s estimate/root costs disagree: estimate=%f/%f root=%f/%f",
			phase, estimate.StartupCost, estimate.TotalCost, estimate.Root.StartupCost, estimate.Root.TotalCost)
	}
	if estimate.OutputRows != estimate.Root.OutputRows || estimate.RowsExamined != estimate.Root.RowsExamined {
		t.Fatalf("%s estimate/root cardinalities disagree: estimate=%d/%d root=%d/%d",
			phase, estimate.OutputRows, estimate.RowsExamined, estimate.Root.OutputRows, estimate.Root.RowsExamined)
	}
	assertValidGlobalCostGoldenNode(t, phase+".root", estimate.Root)
}

func assertValidGlobalCostGoldenNode(t *testing.T, path string, node *cost.PlanNode) {
	t.Helper()
	if node == nil {
		t.Fatalf("%s is nil", path)
	}
	if node.Operator == "" {
		t.Fatalf("%s has empty operator", path)
	}
	assertFiniteNonNegativeGlobalCostGoldenFloat(t, path+".startup_cost", node.StartupCost)
	assertFiniteNonNegativeGlobalCostGoldenFloat(t, path+".run_cost", node.RunCost)
	assertFiniteNonNegativeGlobalCostGoldenFloat(t, path+".total_cost", node.TotalCost)
	if node.StartupCost > node.TotalCost+globalCostGoldenTolerance(node.TotalCost) {
		t.Fatalf("%s startup cost %f exceeds total cost %f", path, node.StartupCost, node.TotalCost)
	}
	if node.OutputRows < 0 || node.CostRows < 0 || node.RowsExamined < 0 || node.RowWidth < 0 {
		t.Fatalf("%s has negative cardinality/width: output=%d cost_rows=%d examined=%d width=%d",
			path, node.OutputRows, node.CostRows, node.RowsExamined, node.RowWidth)
	}
	if _, err := normalizeGlobalCostGoldenValue(node.Details); err != nil {
		t.Fatalf("%s details are not snapshot-safe: %v", path, err)
	}
	for i, child := range node.Children {
		assertValidGlobalCostGoldenNode(t, fmt.Sprintf("%s.children[%d]", path, i), child)
	}
}

func assertFiniteNonNegativeGlobalCostGoldenFloat(t *testing.T, path string, value float64) {
	t.Helper()
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		t.Fatalf("%s=%v must be finite and non-negative", path, value)
	}
}

func snapshotGlobalCostGoldenPlan(t *testing.T, estimate *cost.QueryPlanEstimate) globalCostGoldenPlanSnapshot {
	t.Helper()
	root, err := snapshotGlobalCostGoldenNode(estimate.Root)
	if err != nil {
		t.Fatal(err)
	}
	return globalCostGoldenPlanSnapshot{
		PlanDigest:   estimate.PlanDigest,
		StartupCost:  roundGlobalCostGoldenFloat(estimate.StartupCost),
		TotalCost:    roundGlobalCostGoldenFloat(estimate.TotalCost),
		OutputRows:   estimate.OutputRows,
		RowsExamined: estimate.RowsExamined,
		Confidence:   roundGlobalCostGoldenFloat(estimate.Confidence),
		UsedIndexes:  sortedGlobalCostGoldenIndexRefs(estimate.UsedIndexes),
		Warnings:     append([]string(nil), estimate.Warnings...),
		Unsupported:  append([]string(nil), estimate.Unsupported...),
		Root:         root,
	}
}

func snapshotGlobalCostGoldenNode(node *cost.PlanNode) (*globalCostGoldenNodeSnapshot, error) {
	if node == nil {
		return nil, nil
	}
	details, err := normalizeGlobalCostGoldenValue(node.Details)
	if err != nil {
		return nil, fmt.Errorf("normalize %s details: %w", node.Operator, err)
	}
	// Human-readable cost_details repeats the structured cost fields and changes
	// whenever diagnostic wording is improved. Keep the golden focused on plan
	// semantics and numeric model output rather than presentation text.
	if detailMap, ok := details.(map[string]any); ok {
		delete(detailMap, "cost_details")
	}
	properties := globalCostGoldenPropertySnapshot{
		Partitioning:    node.Properties.Partitioning,
		ParameterizedBy: append([]string(nil), node.Properties.ParameterizedBy...),
		Materialized:    node.Properties.Materialized,
	}
	sort.Strings(properties.ParameterizedBy)
	for _, key := range node.Properties.Ordering {
		properties.Ordering = append(properties.Ordering, globalCostGoldenOrderKey{
			Table: key.Table, Column: key.Column, Direction: key.Direction,
		})
	}
	snapshot := &globalCostGoldenNodeSnapshot{
		Operator:     node.Operator,
		StartupCost:  roundGlobalCostGoldenFloat(node.StartupCost),
		RunCost:      roundGlobalCostGoldenFloat(node.RunCost),
		TotalCost:    roundGlobalCostGoldenFloat(node.TotalCost),
		OutputRows:   node.OutputRows,
		CostRows:     node.CostRows,
		RowsExamined: node.RowsExamined,
		RowWidth:     node.RowWidth,
		Pipeline:     node.Pipeline,
		Properties:   properties,
		UsedIndexes:  sortedGlobalCostGoldenIndexRefs(node.UsedIndexes),
		Details:      details,
	}
	for _, child := range node.Children {
		childSnapshot, err := snapshotGlobalCostGoldenNode(child)
		if err != nil {
			return nil, err
		}
		snapshot.Children = append(snapshot.Children, childSnapshot)
	}
	return snapshot, nil
}

func normalizeGlobalCostGoldenValue(value any) (any, error) {
	if value == nil {
		return nil, nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return nil, err
	}
	return roundGlobalCostGoldenJSONNumbers(decoded)
}

func roundGlobalCostGoldenJSONNumbers(value any) (any, error) {
	switch typed := value.(type) {
	case json.Number:
		if !strings.ContainsAny(typed.String(), ".eE") {
			return typed, nil
		}
		parsed, err := typed.Float64()
		if err != nil {
			return nil, err
		}
		if math.IsNaN(parsed) || math.IsInf(parsed, 0) {
			return nil, fmt.Errorf("non-finite JSON number %q", typed)
		}
		return roundGlobalCostGoldenFloat(parsed), nil
	case []any:
		for i := range typed {
			normalized, err := roundGlobalCostGoldenJSONNumbers(typed[i])
			if err != nil {
				return nil, err
			}
			typed[i] = normalized
		}
		return typed, nil
	case map[string]any:
		for key, item := range typed {
			normalized, err := roundGlobalCostGoldenJSONNumbers(item)
			if err != nil {
				return nil, err
			}
			typed[key] = normalized
		}
		return typed, nil
	default:
		return value, nil
	}
}

func roundGlobalCostGoldenFloat(value float64) float64 {
	formatted := strconv.FormatFloat(value, 'f', globalCostGoldenFloatDigits, 64)
	rounded, err := strconv.ParseFloat(formatted, 64)
	if err != nil {
		return value
	}
	return rounded
}

func sortedGlobalCostGoldenIndexRefs(indexes []cost.IndexRef) []string {
	result := make([]string, 0, len(indexes))
	for _, index := range indexes {
		result = append(result, index.Table+"."+index.Name)
	}
	sort.Strings(result)
	return result
}

func marshalGlobalCostGoldenSnapshot(t *testing.T, snapshot globalCostGoldenSnapshot) []byte {
	t.Helper()
	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(data, '\n')
}

func assertGlobalCostGoldenSemantics(t *testing.T, test globalCostGoldenCase, before, after *cost.QueryPlanEstimate) {
	t.Helper()
	assertGlobalCostGoldenOperators(t, "before", before.Root, test.BeforeContains, true)
	assertGlobalCostGoldenOperators(t, "before", before.Root, test.BeforeExcludes, false)
	assertGlobalCostGoldenOperators(t, "after", after.Root, test.AfterContains, true)
	assertGlobalCostGoldenOperators(t, "after", after.Root, test.AfterExcludes, false)
	assertGlobalCostGoldenCostRelation(t, test.CostRelation, before.TotalCost, after.TotalCost)
	if before.OutputRows != after.OutputRows {
		t.Fatalf("physical design changed logical output rows: before=%d after=%d", before.OutputRows, after.OutputRows)
	}
	if !slices.Equal(sortedGlobalCostGoldenIndexRefs(before.UsedIndexes), sortedStringsCopy(test.BeforeUsedIndexes)) {
		t.Fatalf("before used indexes=%v, want %v", sortedGlobalCostGoldenIndexRefs(before.UsedIndexes), test.BeforeUsedIndexes)
	}
	if !slices.Equal(sortedGlobalCostGoldenIndexRefs(after.UsedIndexes), sortedStringsCopy(test.AfterUsedIndexes)) {
		t.Fatalf("after used indexes=%v, want %v", sortedGlobalCostGoldenIndexRefs(after.UsedIndexes), test.AfterUsedIndexes)
	}
	assertGlobalCostGoldenDetails(t, "before", before.Root, test.BeforeDetails)
	assertGlobalCostGoldenDetails(t, "after", after.Root, test.AfterDetails)
}

func assertGlobalCostGoldenOperators(t *testing.T, phase string, root *cost.PlanNode, operators []cost.PlanOperator, wantPresent bool) {
	t.Helper()
	for _, operator := range operators {
		present := planHasOperator(root, operator)
		if present != wantPresent {
			t.Fatalf("%s plan operator %s presence=%t, want %t; root=%s", phase, operator, present, wantPresent, root)
		}
	}
}

func assertGlobalCostGoldenDetails(t *testing.T, phase string, root *cost.PlanNode, details []globalCostGoldenDetail) {
	t.Helper()
	for _, expected := range details {
		node := findNthGlobalCostGoldenPlanNode(root, expected.Operator, expected.Occurrence)
		if node == nil {
			t.Fatalf("%s operator %s occurrence %d missing for detail %s", phase, expected.Operator, expected.Occurrence, expected.Key)
		}
		actual, exists := node.Details[expected.Key]
		if !exists {
			t.Fatalf("%s %s[%d] detail %q is missing", phase, expected.Operator, expected.Occurrence, expected.Key)
		}
		actualJSON, err := json.Marshal(actual)
		if err != nil {
			t.Fatalf("marshal %s %s detail %q: %v", phase, expected.Operator, expected.Key, err)
		}
		if !jsonSemanticallyEqual(expected.Value, actualJSON) {
			t.Fatalf("%s %s[%d].%s=%s, want %s", phase, expected.Operator, expected.Occurrence, expected.Key, actualJSON, expected.Value)
		}
	}
}

func findNthGlobalCostGoldenPlanNode(root *cost.PlanNode, operator cost.PlanOperator, occurrence int) *cost.PlanNode {
	seen := 0
	var walk func(*cost.PlanNode) *cost.PlanNode
	walk = func(node *cost.PlanNode) *cost.PlanNode {
		if node == nil {
			return nil
		}
		if node.Operator == operator {
			if seen == occurrence {
				return node
			}
			seen++
		}
		for _, child := range node.Children {
			if found := walk(child); found != nil {
				return found
			}
		}
		return nil
	}
	return walk(root)
}

func jsonSemanticallyEqual(left, right []byte) bool {
	var leftValue any
	var rightValue any
	if json.Unmarshal(left, &leftValue) != nil || json.Unmarshal(right, &rightValue) != nil {
		return false
	}
	leftJSON, leftErr := json.Marshal(leftValue)
	rightJSON, rightErr := json.Marshal(rightValue)
	return leftErr == nil && rightErr == nil && bytes.Equal(leftJSON, rightJSON)
}

func assertGlobalCostGoldenCostRelation(t *testing.T, relation string, before, after float64) {
	t.Helper()
	tolerance := math.Max(globalCostGoldenTolerance(before), globalCostGoldenTolerance(after))
	switch relation {
	case "less":
		if after >= before-tolerance {
			t.Fatalf("after=%v, want less than before=%v", after, before)
		}
	case "greater":
		if after <= before+tolerance {
			t.Fatalf("after=%v, want greater than before=%v", after, before)
		}
	case "equal":
		if math.Abs(after-before) > tolerance {
			t.Fatalf("after=%v, want equal to before=%v", after, before)
		}
	default:
		t.Fatalf("unknown cost relation %q", relation)
	}
}

func globalCostGoldenFloatsEqual(left, right float64) bool {
	return math.Abs(left-right) <= math.Max(globalCostGoldenTolerance(left), globalCostGoldenTolerance(right))
}

func globalCostGoldenTolerance(value float64) float64 {
	return math.Max(1, math.Abs(value)) * 1e-9
}

func sortedStringsCopy(values []string) []string {
	result := append([]string(nil), values...)
	sort.Strings(result)
	return result
}

func assertNoStaleGlobalCostGoldenSnapshots(t *testing.T, expected map[string]struct{}) {
	assertNoStaleGlobalCostGoldenSnapshotsInDir(t, globalCostGoldenSnapshotDir, expected)
}

func assertNoStaleGlobalCostGoldenSnapshotsInDir(t *testing.T, snapshotDir string, expected map[string]struct{}) {
	t.Helper()
	entries, err := os.ReadDir(snapshotDir)
	if err != nil {
		if os.IsNotExist(err) && *updateGlobalCostGolden {
			return
		}
		t.Fatalf("read golden snapshot directory: %v", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".golden.json") {
			continue
		}
		if _, ok := expected[entry.Name()]; !ok {
			t.Errorf("stale golden snapshot %s is not referenced by the manifest; review and remove it manually",
				filepath.Join(snapshotDir, entry.Name()))
		}
	}
}

func globalCostGoldenUpdateCommand(caseName string) string {
	return fmt.Sprintf("go test ./pkg/mysql/optimizer -run '^TestGlobalCostGoldenPlans/%s$' -count=1 -update-global-cost-golden", caseName)
}

func firstGlobalCostGoldenDifference(want, got []byte) string {
	wantLines := strings.Split(string(want), "\n")
	gotLines := strings.Split(string(got), "\n")
	limit := min(len(wantLines), len(gotLines))
	line := 0
	for line < limit && wantLines[line] == gotLines[line] {
		line++
	}
	if line == limit && len(wantLines) == len(gotLines) {
		return "snapshots differ in bytes but not decoded lines"
	}
	start := max(0, line-2)
	end := min(max(len(wantLines), len(gotLines)), line+3)
	var result strings.Builder
	fmt.Fprintf(&result, "first difference at line %d\n", line+1)
	for i := start; i < end; i++ {
		if i < len(wantLines) {
			fmt.Fprintf(&result, "- %4d %s\n", i+1, wantLines[i])
		}
		if i < len(gotLines) {
			fmt.Fprintf(&result, "+ %4d %s\n", i+1, gotLines[i])
		}
	}
	return strings.TrimSuffix(result.String(), "\n")
}
