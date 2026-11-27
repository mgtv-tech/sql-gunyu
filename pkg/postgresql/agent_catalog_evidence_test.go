package postgresql

import (
	"encoding/json"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	pgoptimizer "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestPublicCatalogEvidence(t *testing.T) {
	for _, id := range []string{"metadata.projection.city", "metadata.projection.city-index", "metadata.projection.primary", "statistics.sampled.mysql8_0_45", "statistics.sampled.mysql8_4_0", "statistics.sampled.existing_index", "statistics.sampled.small_population", "matrix.statistics.unavailable", "matrix.relations.cross_database", "matrix.relations.same_table_aliases"} {
		t.Run(id, func(t *testing.T) {
			sqlText := `SELECT * FROM fixture.users WHERE city='North'`
			if id == "metadata.projection.primary" {
				sqlText = `SELECT * FROM fixture.users WHERE id=1`
			}
			if id == "matrix.relations.cross_database" {
				sqlText = `SELECT a.*,b.* FROM fixture.users a JOIN archive.users b ON a.id=b.id`
			}
			if id == "matrix.relations.same_table_aliases" {
				sqlText = `SELECT a.*,b.* FROM fixture.users a JOIN fixture.users b ON a.id=b.id`
			}
			statement, bound, relations := sharedMigrationCatalog(t, sqlText)
			hasStats := strings.HasPrefix(id, "statistics.")
			if !hasStats {
				for _, r := range relations {
					r.Statistics = nil
					r.Tuples = 1000
				}
			}
			if id == "statistics.sampled.small_population" {
				relations[0].Tuples = 2
				relations[0].Statistics[0].NDistinct = 1
				relations[0].Statistics[0].NullFraction = 0.5
			}
			if id == "metadata.projection.city-index" || id == "statistics.sampled.existing_index" {
				relations[0].Indexes = append(relations[0].Indexes, pgdb.Index{Name: "idx_city", AccessMethod: "btree", Valid: true, Ready: true, Live: true, KeyColumns: []string{"city"}})
			}
			if id == "matrix.relations.cross_database" {
				relations[1].Tuples = 2000
			}
			snapshots := buildPostgreSQLTableSnapshots(bound, relations)
			version, number := "16.6", 160006
			if id == "statistics.sampled.mysql8_4_0" {
				version, number = "17.10", 170010
			}
			agent, err := newAnalysisAgentForVersion(defaultAgentOptions(), version, number)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(agent.Close)
			issues := pgoptimizer.NewDefaultRegistry().Analyze(&pgoptimizer.AnalyzeContext{Statement: statement, Bound: bound, Relations: relations, Language: "en"})
			nativeCost := 201.0
			facts := &analysis.Result{SQL: sqlText, Engine: analysis.EnginePostgreSQL, EngineVersion: version, Language: "en", Status: analysis.AnalysisStatusPartial, Issues: issues, Recording: &analysis.Recording{Tables: snapshots}, NativeExplain: &analysis.NativeExplainSummary{Engine: analysis.EnginePostgreSQL, EngineVersion: version, RootNodeType: "Seq Scan", TotalCost: &nativeCost, EstimatedRows: 10}}
			report := agent.buildReport(facts, "CONNECTED", analysis.RequestOptions{})
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			if report.Context.EngineVersion != version || report.Assessment.NativePlan == nil || report.Assessment.NativePlan.Provider != "POSTGRESQL_NATIVE" || report.Assessment.NativePlan.Summary.TotalCost == nil || *report.Assessment.NativePlan.Summary.TotalCost != 201 {
				t.Fatalf("native/version evidence=%+v", report.Assessment.NativePlan)
			}
			wantTables := 1
			if id == "matrix.relations.cross_database" {
				wantTables = 2
			}
			if len(report.Tables) != wantTables {
				t.Fatalf("tables=%+v", report.Tables)
			}
			for _, table := range report.Tables {
				if table.Identity.Name != "users" || table.Structure.Status == "NOT_COLLECTED" || len(table.Structure.Columns) != 2 || len(table.Structure.Indexes) == 0 {
					t.Fatalf("missing structure: %+v", table)
				}
				wantRows := relations[0].Tuples
				if table.Identity.Schema == "archive" {
					wantRows = 2000
				}
				if table.Statistics.EstimatedRows.Value == nil || *table.Statistics.EstimatedRows.Value != wantRows {
					t.Fatalf("rows=%+v want=%g", table.Statistics.EstimatedRows, wantRows)
				}
				aliases := []string{}
				for _, r := range table.References {
					aliases = append(aliases, r.Alias)
					if r.QueryBlockID == "" || r.ID == "" {
						t.Fatalf("missing physical occurrence: %+v", r)
					}
				}
				sort.Strings(aliases)
				if id == "matrix.relations.same_table_aliases" && !reflect.DeepEqual(aliases, []string{"a", "b"}) {
					t.Fatalf("lost aliases: %v", aliases)
				}
				if id == "matrix.relations.cross_database" {
					wantAlias := "a"
					if table.Identity.Schema == "archive" {
						wantAlias = "b"
					}
					if !reflect.DeepEqual(aliases, []string{wantAlias}) {
						t.Fatalf("schema alias collision: %+v", table)
					}
				}
				expectedIndexes := 1
				if id == "metadata.projection.city-index" || id == "statistics.sampled.existing_index" {
					expectedIndexes = 2
				}
				if len(table.Structure.Indexes) != expectedIndexes {
					t.Fatalf("indexes=%+v", table.Structure.Indexes)
				}
				if hasStats {
					if len(table.Statistics.Columns) != 1 {
						t.Fatalf("stats=%+v", table.Statistics)
					}
					stat := table.Statistics.Columns[0]
					wantNDV := 2.0
					if id == "statistics.sampled.small_population" {
						wantNDV = 1
					}
					if stat.Name != "city" || stat.EstimatedDistinctValues.Value == nil || *stat.EstimatedDistinctValues.Value != wantNDV || stat.HistogramStatus != "AVAILABLE" {
						t.Fatalf("stats projection=%+v", stat)
					}
				}
			}
			encoded, err := json.Marshal(report)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(encoded), "private-north-bucket") || strings.Contains(string(encoded), "private-south-bucket") {
				t.Fatal("raw MCV/histogram values leaked into public report")
			}
		})
	}
}

func sharedMigrationCatalog(t testing.TB, sqlText string) (*parser.Statement, *parser.BoundStatement, []*pgdb.Relation) {
	t.Helper()
	statement, err := parser.Parse(sqlText)
	if err != nil {
		t.Fatal(err)
	}
	relations := []*pgdb.Relation{{OID: 10, NamespaceOID: 2200, Schema: "fixture", Name: "users", Kind: "r", Tuples: 100000, Pages: 1000, AllVisiblePages: 1000,
		Columns:    []pgdb.Column{{AttributeNumber: 1, Name: "id", TypeOID: 20, TypeName: "int8"}, {AttributeNumber: 2, Name: "city", TypeOID: 25, TypeName: "text", Nullable: true}},
		Indexes:    []pgdb.Index{{Name: "users_pkey", AccessMethod: "btree", Primary: true, Unique: true, Valid: true, Ready: true, Live: true, KeyColumns: []string{"id"}}},
		Statistics: []pgdb.ColumnStatistics{{Column: "city", NDistinct: 2, AverageWidth: 16, NullFraction: 0.01, HasMostCommonValues: true, MostCommonValues: []string{"private-north-bucket", "private-south-bucket"}, MostCommonFreqs: []float64{0.001, 0.989}, HasHistogram: true, HistogramBounds: []string{"private-north-bucket", "private-south-bucket"}}},
	}}
	if strings.Contains(sqlText, "archive.users") {
		copy := *relations[0]
		copy.OID = 11
		copy.NamespaceOID = 2201
		copy.Schema = "archive"
		relations = append(relations, &copy)
	}
	var catalog []parser.RelationMetadata
	for _, r := range relations {
		catalog = append(catalog, parser.RelationMetadata{OID: r.OID, NamespaceOID: r.NamespaceOID, Schema: r.Schema, Name: r.Name})
	}
	bound, err := parser.Bind(statement, catalog, []string{"fixture"})
	if err != nil {
		t.Fatal(err)
	}
	return statement, bound, relations
}
