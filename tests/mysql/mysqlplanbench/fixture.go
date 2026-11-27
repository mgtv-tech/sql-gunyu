package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/internal/mysqltestworkload"
	"github.com/mgtv-tech/sql-gunyu/internal/testdbversion"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	gunyudb "github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

const replayFixtureVersion = 2

func tableRelationKey(schema, table string) relation.Key {
	return relation.MustCanonicalizer(1).Key(strings.TrimSpace(schema), strings.TrimSpace(table))
}

func tableRelationKeyFromInfo(table string, info *gunyudb.TableInfo) relation.Key {
	schema := ""
	if info != nil && info.Meta != nil {
		schema = info.Meta.Schema
	}
	if schema == "" && info != nil && info.Stats != nil {
		schema = info.Stats.Database
	}
	if table == "" && info != nil && info.Meta != nil {
		table = info.Meta.Name
	}
	return tableRelationKey(schema, table)
}

func relationTableInfosFromBare(bare map[string]*gunyudb.TableInfo) map[relation.Key]*gunyudb.TableInfo {
	out := make(map[relation.Key]*gunyudb.TableInfo, len(bare))
	for table, info := range bare {
		out[tableRelationKeyFromInfo(table, info)] = info
	}
	return out
}

func uniqueInfosSchema(infos map[relation.Key]*gunyudb.TableInfo) string {
	schema := ""
	for key := range infos {
		if schema == "" {
			schema = key.Database
			continue
		}
		if schema != key.Database {
			return ""
		}
	}
	return schema
}

func lookupTableInfo(infos map[relation.Key]*gunyudb.TableInfo, table string) *gunyudb.TableInfo {
	table = strings.ToLower(strings.TrimSpace(table))
	if schema := uniqueInfosSchema(infos); schema != "" {
		return infos[tableRelationKey(schema, table)]
	}
	var match *gunyudb.TableInfo
	matches := 0
	for key, info := range infos {
		if key.Table == table {
			matches++
			match = info
		}
	}
	if matches == 1 {
		return match
	}
	return nil
}

func lookupDesignTable(design *cost.PhysicalDesign, infos map[relation.Key]*gunyudb.TableInfo, table string) *cost.TablePhysicalDesign {
	if design == nil {
		return nil
	}
	table = strings.ToLower(strings.TrimSpace(table))
	if schema := uniqueInfosSchema(infos); schema != "" {
		return design.Tables[tableRelationKey(schema, table)]
	}
	var match *cost.TablePhysicalDesign
	matches := 0
	for key, td := range design.Tables {
		if key.Table == table {
			matches++
			match = td
		}
	}
	if matches == 1 {
		return match
	}
	return nil
}

func bindVirtualTable(infos map[relation.Key]*gunyudb.TableInfo, stmt parser.StmtNode) (*explain.VirtualTable, error) {
	builder := explain.NewVirtualTableBuilder().
		WithColumnProvider(providerFromInfos(infos)).
		WithCanonicalizer(relation.MustCanonicalizer(1))
	if schema := uniqueInfosSchema(infos); schema != "" {
		builder = builder.WithDefaultDatabase(schema)
	}
	return builder.BuildVirtualTable(stmt)
}

type replayFixture struct {
	Version                   int                          `json:"version"`
	Source                    replayFixtureSource          `json:"source"`
	Case                      benchCase                    `json:"case"`
	CandidateIndexFingerprint string                       `json:"candidate_index_fingerprint"`
	Tables                    map[string]tableInfoSnapshot `json:"tables"`
	Candidates                []candidateIndexSnapshot     `json:"candidates"`
	MySQLBefore               mysqlPlan                    `json:"mysql_before"`
	MySQLAfter                mysqlPlan                    `json:"mysql_after"`
	Expected                  replayExpectation            `json:"expected"`
}

type replayFixtureSource struct {
	MySQLVersion string `json:"mysql_version"`
	VCSRevision  string `json:"vcs_revision,omitempty"`
	RecordedAt   string `json:"recorded_at"`
	StatsMode    string `json:"stats_mode"`
}

type tableInfoSnapshot struct {
	Meta               *gunyudb.TableMeta         `json:"meta"`
	Stats              *gunyudb.TableStats        `json:"stats"`
	PageConfig         *gunyudb.PageConfig        `json:"page_config"`
	Columns            []*gunyudb.TableColumnInfo `json:"columns"`
	Indexes            []*indexInfoSnapshot       `json:"indexes"`
	OmittedSamplePages int                        `json:"omitted_sample_pages"`
}

type indexInfoSnapshot struct {
	*gunyudb.TableIndexInfo
	CatalogParts map[string]gunyudb.CatalogIndexPart `json:"catalog_parts,omitempty"`
}

type candidateIndexSnapshot struct {
	Table    string              `json:"table"`
	Name     string              `json:"name"`
	Columns  []string            `json:"columns"`
	IsUnique bool                `json:"is_unique"`
	Stats    *gunyudb.IndexStats `json:"stats"`
}

type replayExpectation struct {
	DatabaseVersions       *testdbversion.Constraint `json:"database_versions,omitempty"`
	InternalBeforeCost     float64                   `json:"internal_before_cost"`
	InternalAfterCost      float64                   `json:"internal_after_cost"`
	BeforePlanDigest       string                    `json:"before_plan_digest"`
	AfterPlanDigest        string                    `json:"after_plan_digest"`
	BeforeOutputRows       int64                     `json:"before_output_rows"`
	AfterOutputRows        int64                     `json:"after_output_rows"`
	InternalUsedCandidates []string                  `json:"internal_used_candidate_indexes,omitempty"`
	MySQLCostUnavailable   bool                      `json:"mysql_cost_unavailable,omitempty"`
	DirectionMatch         bool                      `json:"direction_match"`
	IndexUsageMatch        bool                      `json:"index_usage_match"`
	OutputRowsEqual        bool                      `json:"output_rows_equal"`
	MaxModelCostDriftPct   float64                   `json:"max_model_cost_drift_pct"`
}

type replayReport struct {
	CaseID string
	Result caseResult
	Errors []string
}

func captureReplayInputs(c benchCase, infos map[relation.Key]*gunyudb.TableInfo) (map[string]tableInfoSnapshot, []candidateIndexSnapshot, error) {
	tables := make(map[string]tableInfoSnapshot, len(infos))
	seen := map[string]relation.Key{}
	for key, info := range infos {
		table := key.Table
		if prev, ok := seen[table]; ok && prev.Database != key.Database {
			return nil, nil, fmt.Errorf("refusing to flatten table %s across databases %q and %q", table, prev.Database, key.Database)
		}
		seen[table] = key
		if info == nil || info.Meta == nil || info.Stats == nil {
			return nil, nil, fmt.Errorf("table %s has incomplete metadata or statistics", table)
		}
		tables[strings.ToLower(table)] = snapshotTableInfo(info)
	}
	candidates := make([]candidateIndexSnapshot, 0, len(c.CandidateIndexes))
	for _, spec := range c.CandidateIndexes {
		info := lookupTableInfo(infos, spec.Table)
		if info == nil {
			return nil, nil, fmt.Errorf("missing table info for candidate %s.%s", spec.Table, spec.Name)
		}
		index, err := info.BuildVirtualIndex(spec.Table, spec.Columns, spec.Unique)
		if err != nil {
			return nil, nil, fmt.Errorf("build candidate %s.%s: %w", spec.Table, spec.Name, err)
		}
		index.Name = spec.Name
		stats := *index.Statistics
		candidates = append(candidates, candidateIndexSnapshot{
			Table: strings.ToLower(spec.Table), Name: spec.Name,
			Columns: append([]string(nil), spec.Columns...), IsUnique: index.IsUnique, Stats: &stats,
		})
	}
	sort.Slice(candidates, func(i, j int) bool {
		return normalizedIndexRef(candidates[i].Table, candidates[i].Name) <
			normalizedIndexRef(candidates[j].Table, candidates[j].Name)
	})
	return tables, candidates, nil
}

func snapshotTableInfo(info *gunyudb.TableInfo) tableInfoSnapshot {
	var meta *gunyudb.TableMeta
	if info.Meta != nil {
		copyMeta := *info.Meta
		copyMeta.Schema = "${SCHEMA}"
		copyMeta.ColumnMap = nil
		copyMeta.Indexes = nil
		copyMeta.Columns = make([]*gunyudb.TableColumnMeta, 0, len(info.Meta.Columns))
		for _, column := range info.Meta.Columns {
			if column == nil {
				continue
			}
			copyColumn := *column
			copyColumn.TableSchema = "${SCHEMA}"
			copyMeta.Columns = append(copyMeta.Columns, &copyColumn)
		}
		meta = &copyMeta
	}
	var stats *gunyudb.TableStats
	omitted := 0
	if info.Stats != nil {
		copyStats := *info.Stats
		omitted = len(copyStats.PageSamples)
		copyStats.Database = "${SCHEMA}"
		copyStats.PageSamples = nil
		copyStats.Columns = append([]*gunyudb.ColumnStats(nil), info.Stats.Columns...)
		copyStats.Indexes = append([]*gunyudb.IndexStats(nil), info.Stats.Indexes...)
		stats = &copyStats
	}
	var pageConfig *gunyudb.PageConfig
	if info.PageConfig != nil {
		copyPageConfig := *info.PageConfig
		pageConfig = &copyPageConfig
	}
	columns := make([]*gunyudb.TableColumnInfo, 0, len(info.Columns))
	for _, column := range info.Columns {
		if column == nil {
			continue
		}
		copyColumn := *column
		if column.Meta != nil {
			copyMeta := *column.Meta
			copyMeta.TableSchema = "${SCHEMA}"
			copyColumn.Meta = &copyMeta
		}
		columns = append(columns, &copyColumn)
	}
	indexes := make([]*indexInfoSnapshot, 0, len(info.Indexes))
	for _, index := range info.Indexes {
		if index == nil {
			continue
		}
		copyIndex := *index
		indexes = append(indexes, &indexInfoSnapshot{TableIndexInfo: &copyIndex, CatalogParts: index.CatalogPartSnapshot()})
	}
	return tableInfoSnapshot{
		Meta: meta, Stats: stats, PageConfig: pageConfig,
		Columns: columns, Indexes: indexes, OmittedSamplePages: omitted,
	}
}

func restoreTableInfos(snapshots map[string]tableInfoSnapshot) (map[relation.Key]*gunyudb.TableInfo, error) {
	infos := make(map[relation.Key]*gunyudb.TableInfo, len(snapshots))
	for table, snapshot := range snapshots {
		if snapshot.Meta == nil || snapshot.Stats == nil {
			return nil, fmt.Errorf("table %s snapshot is missing metadata or statistics", table)
		}
		snapshot.Stats.PageSamples = nil
		snapshot.Stats.InitColumnsMap()
		info := gunyudb.NewTableInfo(snapshot.Meta)
		info.Stats = snapshot.Stats
		info.PageConfig = snapshot.PageConfig
		info.Columns = append(info.Columns, snapshot.Columns...)
		restoredStatsByName := make(map[string]*gunyudb.IndexStats, len(snapshot.Indexes))
		for _, index := range snapshot.Indexes {
			if index != nil {
				restored := index.TableIndexInfo.WithCatalogPartSnapshot(index.CatalogParts)
				info.Indexes = append(info.Indexes, restored)
				if restored != nil && restored.Stats != nil && restored.Stats.Name != "" {
					restoredStatsByName[strings.ToLower(restored.Stats.Name)] = restored.Stats
				}
			}
		}
		for i, idxStats := range info.Stats.Indexes {
			if idxStats == nil {
				continue
			}
			if restored, ok := restoredStatsByName[strings.ToLower(idxStats.Name)]; ok {
				info.Stats.Indexes[i] = restored
			}
		}
		for _, index := range info.Indexes {
			if index == nil || index.Meta == nil || len(index.Meta.Columns) == 0 {
				continue
			}
			if first := index.GetFirstColumnL(); first != "" {
				info.FirstColIndexes[first] = append(info.FirstColIndexes[first], index)
			}
			for _, column := range index.Meta.Columns {
				if column == nil || column.IsExpression() || column.ColumnNameL == "" {
					continue
				}
				info.ColIndexes[column.ColumnNameL] = append(info.ColIndexes[column.ColumnNameL], index)
				if len(index.Meta.Columns) > 1 {
					info.CompositeIndexCols[column.ColumnNameL] = append(info.CompositeIndexCols[column.ColumnNameL], index)
				}
			}
		}
		infos[tableRelationKeyFromSnapshot(table, snapshot)] = info
	}
	return infos, nil
}

func tableRelationKeyFromSnapshot(table string, snapshot tableInfoSnapshot) relation.Key {
	schema := ""
	if snapshot.Meta != nil {
		schema = snapshot.Meta.Schema
	}
	if schema == "" && snapshot.Stats != nil {
		schema = snapshot.Stats.Database
	}
	return tableRelationKey(schema, table)
}

func buildReplayFixture(ctx context.Context, env environment, result caseResult) (replayFixture, error) {
	if len(result.replayTables) == 0 || len(result.replayCandidates) == 0 {
		return replayFixture{}, fmt.Errorf("replay inputs were not captured")
	}
	mysqlCostUnavailable, err := mysqlCostAvailability(result.Case, result.MySQLBefore, result.MySQLAfter)
	if err != nil {
		return replayFixture{}, err
	}
	fixture := replayFixture{
		Version: replayFixtureVersion,
		Source: replayFixtureSource{
			MySQLVersion: env.MySQL, VCSRevision: env.VCSRevision,
			RecordedAt: env.StartedAt,
			StatsMode:  "SANITIZED_TABLE_STATS_WITH_DERIVED_CANDIDATE_INDEXES_NO_PAGE_SAMPLES",
		},
		Case: result.Case, CandidateIndexFingerprint: candidateIndexFingerprint(result.Case.CandidateIndexes),
		Tables: result.replayTables, Candidates: result.replayCandidates,
		MySQLBefore: sanitizeMySQLPlan(result.MySQLBefore, env.Schema),
		MySQLAfter:  sanitizeMySQLPlan(result.MySQLAfter, env.Schema),
	}
	serialized, err := json.Marshal(fixture)
	if err != nil {
		return replayFixture{}, fmt.Errorf("serialize sanitized replay inputs: %w", err)
	}
	if err := json.Unmarshal(serialized, &fixture); err != nil {
		return replayFixture{}, fmt.Errorf("restore sanitized replay inputs: %w", err)
	}
	before, after, err := optimizeReplayPlans(ctx, fixture)
	if err != nil {
		return replayFixture{}, fmt.Errorf("evaluate sanitized replay inputs: %w", err)
	}
	mysqlUsed := mysqlUsedCandidateIndexes(fixture.MySQLAfter.Accesses, fixture.Case.CandidateIndexes)
	internalUsed := internalUsedCandidateIndexes(after.UsedIndexes, fixture.Case.CandidateIndexes)
	databaseVersion, err := testdbversion.Parse(testdbversion.MySQL, env.MySQL)
	if err != nil {
		return replayFixture{}, fmt.Errorf("capture MySQL version: %w", err)
	}
	fixture.Expected = replayExpectation{
		DatabaseVersions:       &testdbversion.Constraint{Exact: databaseVersion.Canonical()},
		InternalBeforeCost:     before.TotalCost,
		InternalAfterCost:      after.TotalCost,
		BeforePlanDigest:       before.PlanDigest,
		AfterPlanDigest:        after.PlanDigest,
		BeforeOutputRows:       before.OutputRows,
		AfterOutputRows:        after.OutputRows,
		InternalUsedCandidates: internalUsed,
		MySQLCostUnavailable:   mysqlCostUnavailable,
		DirectionMatch: mysqlCostUnavailable || sign(fixture.MySQLBefore.QueryCost-fixture.MySQLAfter.QueryCost) ==
			sign(before.TotalCost-after.TotalCost),
		IndexUsageMatch:      equalStrings(mysqlUsed, internalUsed),
		OutputRowsEqual:      before.OutputRows == after.OutputRows,
		MaxModelCostDriftPct: 0.000001,
	}
	if report := replayOneFixture(ctx, fixture); len(report.Errors) > 0 {
		return replayFixture{}, fmt.Errorf("sanitized replay fixture does not satisfy its gates: %s", strings.Join(report.Errors, "; "))
	}
	return fixture, nil
}

func sanitizeMySQLPlan(plan mysqlPlan, schema string) mysqlPlan {
	if schema == "" || plan.Raw == nil {
		return plan
	}
	pattern := regexp.MustCompile(`(?i)` + regexp.QuoteMeta(schema))
	plan.Raw = sanitizeFixtureValue(plan.Raw, pattern)
	return plan
}

func sanitizeFixtureValue(value any, schemaPattern *regexp.Regexp) any {
	switch typed := value.(type) {
	case map[string]any:
		result := make(map[string]any, len(typed))
		for key, child := range typed {
			result[key] = sanitizeFixtureValue(child, schemaPattern)
		}
		return result
	case []any:
		result := make([]any, len(typed))
		for i, child := range typed {
			result[i] = sanitizeFixtureValue(child, schemaPattern)
		}
		return result
	case string:
		return schemaPattern.ReplaceAllString(typed, "${SCHEMA}")
	default:
		return value
	}
}

func writeReplayFixture(directory string, fixture replayFixture) error {
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	return writeJSON(filepath.Join(directory, fixture.Case.ID+".json"), fixture)
}

func loadReplayFixture(path string) (replayFixture, error) {
	file, err := os.Open(path)
	if err != nil {
		return replayFixture{}, err
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	decoder.UseNumber()
	var fixture replayFixture
	if err := decoder.Decode(&fixture); err != nil {
		return replayFixture{}, fmt.Errorf("decode %s: %w", path, err)
	}
	if fixture.Version != replayFixtureVersion {
		return replayFixture{}, fmt.Errorf("fixture %s has version %d, want %d", path, fixture.Version, replayFixtureVersion)
	}
	if err := validateReplayFixtureVersion(path, fixture); err != nil {
		return replayFixture{}, err
	}
	validatedCase, err := mysqltestworkload.ValidateCase(fixture.Case)
	if err != nil {
		return replayFixture{}, fmt.Errorf("fixture %s has invalid workload case: %w", path, err)
	}
	fixture.Case = validatedCase
	expectedFingerprint := candidateIndexFingerprint(fixture.Case.CandidateIndexes)
	if fixture.CandidateIndexFingerprint != expectedFingerprint {
		return replayFixture{}, fmt.Errorf("fixture %s candidate fingerprint=%s, want %s", path, fixture.CandidateIndexFingerprint, expectedFingerprint)
	}
	mysqlCostUnavailable, err := mysqlCostAvailability(fixture.Case, fixture.MySQLBefore, fixture.MySQLAfter)
	if err != nil {
		return replayFixture{}, fmt.Errorf("fixture %s: %w", path, err)
	}
	if fixture.Expected.MySQLCostUnavailable != mysqlCostUnavailable {
		return replayFixture{}, fmt.Errorf("fixture %s MySQL cost availability does not match its expectation", path)
	}
	seenIndexNames := make(map[string]bool, len(fixture.Case.CandidateIndexes))
	for _, index := range fixture.Case.CandidateIndexes {
		name := strings.ToLower(strings.TrimSpace(index.Name))
		if name == "" || seenIndexNames[name] {
			return replayFixture{}, fmt.Errorf("fixture %s has empty or duplicate candidate index name %q", path, index.Name)
		}
		seenIndexNames[name] = true
	}
	if fixture.Expected.InternalBeforeCost <= 0 || fixture.Expected.InternalAfterCost <= 0 ||
		fixture.Expected.BeforePlanDigest == "" || fixture.Expected.AfterPlanDigest == "" {
		return replayFixture{}, fmt.Errorf("fixture %s is missing internal model expectations", path)
	}
	wantCandidates := candidateIndexNames(fixture.Case.CandidateIndexes)
	gotCandidates := make(map[string]bool, len(fixture.Candidates))
	for _, candidate := range fixture.Candidates {
		gotCandidates[normalizedIndexRef(candidate.Table, candidate.Name)] = true
	}
	if len(fixture.Candidates) != len(wantCandidates) || !equalStrings(sortedSetKeys(wantCandidates), sortedSetKeys(gotCandidates)) {
		return replayFixture{}, fmt.Errorf("fixture %s candidate snapshots=%v, want %v", path,
			sortedSetKeys(gotCandidates), sortedSetKeys(wantCandidates))
	}
	for table, snapshot := range fixture.Tables {
		if snapshot.Stats != nil && len(snapshot.Stats.PageSamples) > 0 {
			return replayFixture{}, fmt.Errorf("fixture %s table %s contains forbidden raw page samples", path, table)
		}
	}
	return fixture, nil
}

func validateReplayFixtureVersion(path string, fixture replayFixture) error {
	version, err := testdbversion.Parse(testdbversion.MySQL, fixture.Source.MySQLVersion)
	if err != nil {
		return fmt.Errorf("fixture %s has invalid source version: %w", path, err)
	}
	if fixture.Expected.DatabaseVersions != nil {
		matches, err := fixture.Expected.DatabaseVersions.Match(testdbversion.MySQL, fixture.Source.MySQLVersion)
		if err != nil {
			return fmt.Errorf("fixture %s has invalid expectation version constraint: %w", path, err)
		}
		if !matches {
			return fmt.Errorf("fixture %s expectation does not apply to captured MySQL %s", path, version.Canonical())
		}
	}

	directory := filepath.Base(filepath.Dir(path))
	if !strings.HasPrefix(directory, "mysql-") {
		if fixture.Expected.DatabaseVersions == nil {
			return fmt.Errorf("fixture %s must declare database_versions outside a versioned mysql-* directory", path)
		}
		return nil
	}
	want := strings.TrimPrefix(directory, "mysql-")
	if want != version.Canonical() {
		return fmt.Errorf("fixture %s captured MySQL %s but is stored under %s", path, version.Canonical(), directory)
	}
	return nil
}

func optimizeReplayPlans(ctx context.Context, fixture replayFixture) (*cost.QueryPlanEstimate, *cost.QueryPlanEstimate, error) {
	serialized, err := json.Marshal(fixture)
	if err != nil {
		return nil, nil, fmt.Errorf("clone replay inputs: %w", err)
	}
	var isolated replayFixture
	if err := json.Unmarshal(serialized, &isolated); err != nil {
		return nil, nil, fmt.Errorf("restore cloned replay inputs: %w", err)
	}
	fixture = isolated

	infos, err := restoreTableInfos(fixture.Tables)
	if err != nil {
		return nil, nil, err
	}
	stmt, err := parser.ParseOneStmt(fixture.Case.SQL)
	if err != nil {
		return nil, nil, fmt.Errorf("parse SQL: %w", err)
	}
	custom := parser.ConvertTiDBStmtToCustom(stmt)
	virtualTable, err := bindVirtualTable(infos, custom)
	if err != nil {
		return nil, nil, fmt.Errorf("build virtual table: %w", err)
	}
	logical, err := cost.BuildLogicalQuery(custom, virtualTable)
	if err != nil {
		return nil, nil, fmt.Errorf("build logical query: %w", err)
	}
	backend := cost.NewInternalWhatIfBackend(nil, infos)
	baseline := cost.NewPhysicalDesign(infos)
	before, err := backend.Optimize(ctx, logical, baseline, cost.DefaultGlobalOptimizeOptions())
	if err != nil || before == nil || !before.Valid {
		return nil, nil, fmt.Errorf("optimize baseline: plan=%v err=%v", before, err)
	}
	candidate := baseline.Clone()
	for _, snapshot := range fixture.Candidates {
		if snapshot.Stats == nil {
			return nil, nil, fmt.Errorf("candidate %s.%s has no statistics", snapshot.Table, snapshot.Name)
		}
		tableDesign := lookupDesignTable(candidate, infos, snapshot.Table)
		if tableDesign == nil {
			return nil, nil, fmt.Errorf("candidate table %s is unavailable", snapshot.Table)
		}
		index := gunyudb.NewVirtualIndex(snapshot.Table, snapshot.Name, snapshot.Columns, snapshot.Stats)
		index.IsUnique = snapshot.IsUnique
		tableDesign.AddedIndexes = append(tableDesign.AddedIndexes, index)
	}
	after, err := backend.Optimize(ctx, logical, candidate, cost.DefaultGlobalOptimizeOptions())
	if err != nil || after == nil || !after.Valid {
		return nil, nil, fmt.Errorf("optimize candidate: plan=%v err=%v", after, err)
	}
	return before, after, nil
}

func replayOneFixture(ctx context.Context, fixture replayFixture) replayReport {
	report := replayReport{CaseID: fixture.Case.ID}
	before, after, err := optimizeReplayPlans(ctx, fixture)
	if err != nil {
		report.Errors = append(report.Errors, err.Error())
		return report
	}
	result := caseResult{
		Case: fixture.Case, MySQLBefore: fixture.MySQLBefore, MySQLAfter: fixture.MySQLAfter,
		InternalBaselineRaw: rawFromEstimate(before), InternalCandidateRaw: rawFromEstimate(after),
		MySQLCostUnavailable: fixture.Expected.MySQLCostUnavailable,
	}
	result.DirectionMatch = result.MySQLCostUnavailable || sign(result.MySQLBefore.QueryCost-result.MySQLAfter.QueryCost) ==
		sign(before.TotalCost-after.TotalCost)
	result.MySQLUsedCandidates = mysqlUsedCandidateIndexes(result.MySQLAfter.Accesses, fixture.Case.CandidateIndexes)
	result.InternalUsedCandidates = internalUsedCandidateIndexes(after.UsedIndexes, fixture.Case.CandidateIndexes)
	result.IndexUsageMatch = equalStrings(result.MySQLUsedCandidates, result.InternalUsedCandidates)
	result.OutputRowsEqual = before.OutputRows == after.OutputRows
	report.Result = result

	expected := fixture.Expected
	if drift := ratioError(before.TotalCost, expected.InternalBeforeCost); drift > expected.MaxModelCostDriftPct {
		report.Errors = append(report.Errors, fmt.Sprintf("baseline model cost drift %.6f%% exceeds %.6f%%", drift, expected.MaxModelCostDriftPct))
	}
	if drift := ratioError(after.TotalCost, expected.InternalAfterCost); drift > expected.MaxModelCostDriftPct {
		report.Errors = append(report.Errors, fmt.Sprintf("candidate model cost drift %.6f%% exceeds %.6f%%", drift, expected.MaxModelCostDriftPct))
	}
	if before.PlanDigest != expected.BeforePlanDigest {
		report.Errors = append(report.Errors, fmt.Sprintf("baseline plan digest=%s, want %s", before.PlanDigest, expected.BeforePlanDigest))
	}
	if after.PlanDigest != expected.AfterPlanDigest {
		report.Errors = append(report.Errors, fmt.Sprintf("candidate plan digest=%s, want %s", after.PlanDigest, expected.AfterPlanDigest))
	}
	if before.OutputRows != expected.BeforeOutputRows || after.OutputRows != expected.AfterOutputRows {
		report.Errors = append(report.Errors, fmt.Sprintf("output rows=%d/%d, want %d/%d", before.OutputRows, after.OutputRows, expected.BeforeOutputRows, expected.AfterOutputRows))
	}
	if !equalStrings(result.InternalUsedCandidates, expected.InternalUsedCandidates) {
		report.Errors = append(report.Errors, fmt.Sprintf("internal candidates=%v, want %v", result.InternalUsedCandidates, expected.InternalUsedCandidates))
	}
	if result.DirectionMatch != expected.DirectionMatch {
		report.Errors = append(report.Errors, fmt.Sprintf("direction match=%t, want %t", result.DirectionMatch, expected.DirectionMatch))
	}
	if result.MySQLCostUnavailable != expected.MySQLCostUnavailable {
		report.Errors = append(report.Errors, fmt.Sprintf("MySQL cost unavailable=%t, want %t", result.MySQLCostUnavailable, expected.MySQLCostUnavailable))
	}
	if result.IndexUsageMatch != expected.IndexUsageMatch {
		report.Errors = append(report.Errors, fmt.Sprintf("index usage match=%t, want %t", result.IndexUsageMatch, expected.IndexUsageMatch))
	}
	if result.OutputRowsEqual != expected.OutputRowsEqual {
		report.Errors = append(report.Errors, fmt.Sprintf("output rows equal=%t, want %t", result.OutputRowsEqual, expected.OutputRowsEqual))
	}
	return report
}

func replayFixtureDirectory(ctx context.Context, directory string) error {
	var paths []string
	err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !entry.IsDir() && strings.EqualFold(filepath.Ext(path), ".json") {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		return fmt.Errorf("no JSON fixtures found in %s", directory)
	}
	failed := 0
	for _, path := range paths {
		fixture, err := loadReplayFixture(path)
		if err != nil {
			return err
		}
		report := replayOneFixture(ctx, fixture)
		if len(report.Errors) == 0 {
			fmt.Printf("%s PASS raw %.2f -> %.2f mysql %s -> %s\n", report.CaseID,
				report.Result.InternalBaselineRaw.TotalCost, report.Result.InternalCandidateRaw.TotalCost,
				mysqlCostLabel(report.Result.MySQLBefore.QueryCost, report.Result.MySQLCostUnavailable),
				mysqlCostLabel(report.Result.MySQLAfter.QueryCost, report.Result.MySQLCostUnavailable))
			continue
		}
		failed++
		fmt.Printf("%s FAIL %s\n", report.CaseID, strings.Join(report.Errors, "; "))
	}
	if failed > 0 {
		return fmt.Errorf("%d/%d replay fixtures failed", failed, len(paths))
	}
	return nil
}
