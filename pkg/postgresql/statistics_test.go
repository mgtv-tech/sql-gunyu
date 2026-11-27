package postgresql

import (
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestStatisticsDiagnosticsDefaultDegradationAndBoundaries(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	relations := []*pgdb.Relation{
		{
			OID: 1, Schema: "public", Name: "missing", Kind: "r", Tuples: -1,
			Columns:               []pgdb.Column{{Name: "id", StatisticsTarget: -1}},
			StatisticsMaintenance: pgdb.StatisticsMaintenance{DefaultStatisticsTarget: 100, AnalyzeThreshold: 50},
		},
		{
			OID: 2, Schema: "public", Name: "disabled", Kind: "r", Tuples: 100,
			Columns:               []pgdb.Column{{Name: "payload", StatisticsTarget: 0}},
			StatisticsMaintenance: pgdb.StatisticsMaintenance{DefaultStatisticsTarget: 100, AnalyzeThreshold: 50},
		},
		{
			OID: 3, Schema: "public", Name: "stale", Kind: "r", Tuples: 1000,
			Columns:               []pgdb.Column{{Name: "id", StatisticsTarget: -1}},
			Statistics:            []pgdb.ColumnStatistics{{Column: "id"}},
			StatisticsMaintenance: pgdb.StatisticsMaintenance{DefaultStatisticsTarget: 100, ModificationsSinceAnalyze: 50, AnalyzeThreshold: 50},
		},
		{
			OID: 4, Schema: "public", Name: "fresh_boundary", Kind: "r", Tuples: 1000,
			Columns:               []pgdb.Column{{Name: "id", StatisticsTarget: -1}},
			Statistics:            []pgdb.ColumnStatistics{{Column: "id"}},
			StatisticsMaintenance: pgdb.StatisticsMaintenance{DefaultStatisticsTarget: 100, ModificationsSinceAnalyze: 49, AnalyzeThreshold: 50},
		},
		{
			OID: 5, Schema: "public", Name: "partitioned", Kind: "p", Tuples: 1000,
			Columns:               []pgdb.Column{{Name: "id", StatisticsTarget: -1}},
			Statistics:            []pgdb.ColumnStatistics{{Column: "id", Inherited: true}},
			StatisticsMaintenance: pgdb.StatisticsMaintenance{DefaultStatisticsTarget: 100, AnalyzeThreshold: 50, ChildStatisticsChanged: true},
		},
		{
			OID: 6, Schema: "public", Name: "empty", Kind: "r", Tuples: 0,
			Columns:               []pgdb.Column{{Name: "id", StatisticsTarget: -1}},
			StatisticsMaintenance: pgdb.StatisticsMaintenance{DefaultStatisticsTarget: 100, AnalyzeThreshold: 50},
		},
	}

	got := statisticsDiagnostics(nil, nil, relations, catalog, "en")
	want := []analysis.DiagnosticCode{
		analysis.DiagnosticStatisticsTargetDisabled,
		analysis.DiagnosticStatisticsMissing,
		analysis.DiagnosticPartitionStatisticsStale,
		analysis.DiagnosticStatisticsStale,
	}
	codes := diagnosticCodes(got)
	if !reflect.DeepEqual(codes, want) {
		t.Fatalf("codes=%v want=%v diagnostics=%#v", codes, want, got)
	}
}

func TestStatisticsDiagnosticsQualifiesExtendedStatisticsAdvice(t *testing.T) {
	statement, err := parser.Parse(`SELECT id FROM orders WHERE tenant_id = 7 AND status = 'open'`)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := parser.Bind(statement, []parser.RelationMetadata{{OID: 42, NamespaceOID: 2200, Schema: "public", Name: "orders"}}, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	relation := &pgdb.Relation{
		OID: 42, Schema: "public", Name: "orders", Kind: "r", Tuples: 1000,
		Columns:               []pgdb.Column{{Name: "tenant_id", StatisticsTarget: -1}, {Name: "status", StatisticsTarget: -1}},
		Statistics:            []pgdb.ColumnStatistics{{Column: "tenant_id"}, {Column: "status"}},
		StatisticsMaintenance: pgdb.StatisticsMaintenance{DefaultStatisticsTarget: 100, AnalyzeThreshold: 250},
	}
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}

	got := statisticsDiagnostics(statement, bound, []*pgdb.Relation{relation}, catalog, "en")
	if codes := diagnosticCodes(got); !reflect.DeepEqual(codes, []analysis.DiagnosticCode{analysis.DiagnosticExtendedStatisticsMissing}) {
		t.Fatalf("missing extended statistics diagnostics=%#v", got)
	}
	if got[0].Message == "" || got[0].Feature != "public.orders:status,tenant_id" {
		t.Fatalf("extended statistics diagnostic=%#v", got[0])
	}

	relation.ExtendedStatistics = []pgdb.ExtendedStatistics{{Name: "orders_tenant_status", Columns: []string{"tenant_id", "status"}, Dependencies: `{"1 => 2": 0.9}`}}
	if got := statisticsDiagnostics(statement, bound, []*pgdb.Relation{relation}, catalog, "en"); len(got) != 0 {
		t.Fatalf("matching extended statistics should suppress advice: %#v", got)
	}
	relation.ExtendedStatistics[0].Dependencies = ""
	if got := statisticsDiagnostics(statement, bound, []*pgdb.Relation{relation}, catalog, "en"); len(got) != 1 || got[0].Code != analysis.DiagnosticExtendedStatisticsMissing {
		t.Fatalf("unpopulated extended statistics should still request ANALYZE advice: %#v", got)
	}
	relation.ExtendedStatistics[0].NDistinct = `{"1, 2": 100}`
	if got := statisticsDiagnostics(statement, bound, []*pgdb.Relation{relation}, catalog, "en"); len(got) != 1 || got[0].Code != analysis.DiagnosticExtendedStatisticsMissing {
		t.Fatalf("ndistinct-only statistics must not claim predicate-correlation coverage: %#v", got)
	}

	onePredicate, err := parser.Parse(`SELECT id FROM orders WHERE tenant_id = 7`)
	if err != nil {
		t.Fatal(err)
	}
	oneBound, err := parser.Bind(onePredicate, []parser.RelationMetadata{{OID: 42, NamespaceOID: 2200, Schema: "public", Name: "orders"}}, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	relation.ExtendedStatistics = nil
	if got := statisticsDiagnostics(onePredicate, oneBound, []*pgdb.Relation{relation}, catalog, "en"); len(got) != 0 {
		t.Fatalf("single predicate must not suggest extended statistics: %#v", got)
	}
}

func TestStatisticsDiagnosticsChineseTranslation(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	relation := &pgdb.Relation{
		Schema: "public", Name: "orders", Tuples: -1,
		StatisticsMaintenance: pgdb.StatisticsMaintenance{DefaultStatisticsTarget: 100},
	}
	got := statisticsDiagnostics(nil, nil, []*pgdb.Relation{relation}, catalog, "zh-CN")
	if len(got) != 1 || got[0].Message == "" || got[0].Message == "Planner statistics are missing for public.orders; the analysis used conservative fallbacks. Ask a DBA to run ANALYZE on the relation." {
		t.Fatalf("Chinese diagnostic=%#v", got)
	}
}

func diagnosticCodes(values []analysis.Diagnostic) []analysis.DiagnosticCode {
	result := make([]analysis.DiagnosticCode, 0, len(values))
	for _, value := range values {
		result = append(result, value.Code)
	}
	return result
}
