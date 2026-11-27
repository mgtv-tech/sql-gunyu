package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	gunyudb "github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func TestQualificationCleanupFailureIsNotSuccess(t *testing.T) {
	for _, tc := range []struct {
		name      string
		dropError bool
		remaining int
		fail      bool
	}{
		{"clean", false, 0, false}, {"drop_failed", true, 0, true}, {"leftovers", false, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			drop := mock.ExpectExec("DROP TABLE IF EXISTS p3d_items")
			if tc.dropError {
				drop.WillReturnError(fmt.Errorf("injected cleanup failure"))
			} else {
				drop.WillReturnResult(sqlmock.NewResult(0, 0))
			}
			mock.ExpectExec("DROP TABLE IF EXISTS p3d_orders").WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectQuery("SELECT COUNT").WithArgs("sql_gunyu_phase3d_test").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(tc.remaining))
			err = qualificationCleanup(context.Background(), conn, "sql_gunyu_phase3d_test")
			if (err != nil) != tc.fail {
				t.Fatalf("cleanup error=%v expected failure=%t", err, tc.fail)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Permanent IDs describe design intent, not a claim of native plan adoption.
var qualificationDesignIDs = map[string]string{
	"low_ndv_covering":   "cost.design.low_ndv_covering",
	"high_ndv_unhelpful": "cost.design.high_ndv_broad_range",
	"skew_noncovering":   "cost.design.skew_noncovering",
	"skew_covering":      "cost.design.skew_covering",
	"join_branch_a":      "cost.design.join_range_branch",
	"join_branch_b":      "cost.design.join_lookup_branch",
	"union_sku":          "cost.design.union_lookup",
	"union_price":        "cost.design.union_range",
	"union_both":         "cost.design.union_two_indexes",
	"union_composite":    "cost.design.union_composite",
	"complement_sku":     "cost.design.complement_lookup",
	"complement_price":   "cost.design.complement_range",
	"complement_both":    "cost.design.complement_two_indexes",
}

func TestQualificationDesignContracts(t *testing.T) {
	cases := qualificationCases()
	if len(cases) != 13 || len(qualificationDesignIDs) != len(cases) {
		t.Fatal("qualification matrix changed")
	}
	seen := make(map[string]bool)
	for _, c := range cases {
		id := qualificationDesignIDs[c.ID]
		if id == "" || seen[id] {
			t.Fatalf("missing or duplicate permanent design ID for %s", c.ID)
		}
		seen[id] = true
		t.Run(id, func(t *testing.T) {
			if _, err := parser.ParseOneStmt(c.SQL); err != nil {
				t.Fatalf("%s: %v", c.ID, err)
			}
			if len(c.CandidateIndexes) == 0 || len(c.CandidateIndexes) > 2 {
				t.Fatal("unbounded or empty design")
			}
		})
	}
	for _, table := range []string{qualificationOrders, qualificationItems} {
		if _, err := parser.ParseOneStmt(qualificationInsert(table, 1, 200)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestQualificationReplayRequiresExactUniqueCases(t *testing.T) {
	for _, count := range []int{10, 13} {
		cases := qualificationCases()[:count]
		if !qualificationReplayMatrixComplete(cases) {
			t.Fatal("supported historical matrix was rejected")
		}
		cases[1] = cases[0]
		if qualificationReplayMatrixComplete(cases) {
			t.Fatal("duplicate cases hid missing evidence")
		}
	}
	if qualificationReplayMatrixComplete(qualificationCases()[:11]) {
		t.Fatal("partial matrix was accepted")
	}
}

func TestQualificationCandidateInputsRoundTrip(t *testing.T) {
	info := replayTestTableInfo()
	infos := relationTableInfosFromBare(map[string]*gunyudb.TableInfo{"gc_users": info})
	c := benchCase{Tables: []string{"gc_users"}, SQL: "SELECT id FROM gc_users WHERE city = 'city_0042'", CandidateIndexes: []benchIndex{{Table: "gc_users", Name: "idx_city", Columns: []string{"city"}}}}
	_, inputs, err := captureReplayInputs(c, infos)
	if err != nil {
		t.Fatal(err)
	}
	_, before, err := internalRawWithCandidates(context.Background(), nil, c, infos, cost.RecommendationOptimizeOptions(), inputs)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(inputs)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []candidateIndexSnapshot
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	_, after, err := internalRawWithCandidates(context.Background(), nil, c, infos, cost.RecommendationOptimizeOptions(), decoded)
	if err != nil {
		t.Fatal(err)
	}
	if before.TotalCost != after.TotalCost || before.PlanDigest != after.PlanDigest {
		t.Fatal("recorded candidate inputs changed during JSON round trip")
	}
	decoded[0].Columns = []string{"id"}
	if _, _, err := internalRawWithCandidates(context.Background(), nil, c, infos, cost.RecommendationOptimizeOptions(), decoded); err == nil {
		t.Fatal("mismatched physical candidate inputs were accepted")
	}
}

func TestQualificationBranchIndexAttribution(t *testing.T) {
	c := qualificationCases()[7]
	leaf := func(index string) *cost.PlanNode {
		node := &cost.PlanNode{Operator: cost.PlanTableScan, Details: map[string]any{"alias": "i"}}
		if index != "" {
			node.UsedIndexes = []cost.IndexRef{{Table: qualificationItems, Name: index}}
		}
		return node
	}
	nativeLeaf := func(index string) any { return map[string]any{"table_name": "i", "key": index} }
	native := mysqlPlan{UsedKeys: []string{"p3d_price"}, Raw: map[string]any{"query_block": map[string]any{"union_result": map[string]any{"query_specifications": []any{nativeLeaf("p3d_price"), nativeLeaf("")}}}}}
	for _, swapped := range []bool{false, true} {
		children := []*cost.PlanNode{leaf("p3d_price"), leaf("")}
		if swapped {
			children[0], children[1] = children[1], children[0]
		}
		internal := rawPlan{UsedIndexes: []cost.IndexRef{{Table: qualificationItems, Name: "p3d_price"}}, Root: &cost.PlanNode{Operator: cost.PlanUnionDistinct, Children: children}}
		if got := qualificationIndexUsageMatches(c, internal, native); got == swapped {
			t.Fatalf("branch attribution match=%t swapped=%t", got, swapped)
		}
	}

	regressedBefore := &timing{MedianMS: 1.5, Rows: 472, Checksum: "ok"}
	regressedAfter := &timing{MedianMS: 3.4, Rows: 472, Checksum: "ok"}
	consistentEpochs := []qualificationEpoch{
		{Design: "baseline", Read: timing{MedianMS: 1.6}},
		{Design: "candidate", Read: timing{MedianMS: 3.5}},
		{Design: "candidate", Read: timing{MedianMS: 3.2}},
		{Design: "baseline", Read: timing{MedianMS: 1.4}},
	}
	joinB := qualificationCases()[5]
	unionBoth := qualificationCases()[8]
	variantCase := benchCase{
		ID:               "custom_variant",
		CandidateIndexes: []benchIndex{{Table: "orders_alt", Name: "idx_alt_lookup", Columns: []string{"cust_id"}}},
	}

	for _, tc := range []struct {
		name              string
		bench             benchCase
		internal          rawPlan
		native            mysqlPlan
		nativePlanChanged bool
		readBefore        *timing
		readAfter         *timing
		epochs            []qualificationEpoch
		want              bool
	}{
		{
			name:              "avoided_native_regression_no_internal_candidate",
			bench:             joinB,
			internal:          rawPlan{Root: leaf("")},
			native:            mysqlPlan{UsedKeys: []string{"p3d_sku"}, Raw: nativeLeaf("p3d_sku")},
			nativePlanChanged: true,
			readBefore:        regressedBefore,
			readAfter:         regressedAfter,
			epochs:            consistentEpochs,
			want:              true,
		},
		{
			name:  "avoided_native_regression_disjoint_internal_candidate",
			bench: unionBoth,
			internal: rawPlan{
				UsedIndexes: []cost.IndexRef{{Table: qualificationItems, Name: "p3d_price"}},
				Root:        &cost.PlanNode{Operator: cost.PlanUnionDistinct, Children: []*cost.PlanNode{leaf("p3d_price"), leaf("p3d_price")}},
			},
			native: mysqlPlan{
				UsedKeys: []string{"p3d_sku"},
				Raw:      map[string]any{"query_block": map[string]any{"union_result": map[string]any{"query_specifications": []any{nativeLeaf("p3d_sku"), nativeLeaf("p3d_sku")}}}},
			},
			nativePlanChanged: true,
			readBefore:        regressedBefore,
			readAfter:         regressedAfter,
			epochs:            consistentEpochs,
			want:              true,
		},
		{
			name:              "avoided_native_regression_variant_unrelated_schema",
			bench:             variantCase,
			internal:          rawPlan{Root: &cost.PlanNode{Operator: cost.PlanHashJoin, Details: map[string]any{"alias": "a"}}},
			native:            mysqlPlan{UsedKeys: []string{"idx_alt_lookup"}, Raw: map[string]any{"table_name": "a", "key": "idx_alt_lookup"}},
			nativePlanChanged: true,
			readBefore:        &timing{MedianMS: 10.0, Rows: 50, Checksum: "sig"},
			readAfter:         &timing{MedianMS: 18.0, Rows: 50, Checksum: "sig"},
			epochs: []qualificationEpoch{
				{Design: "baseline", Read: timing{MedianMS: 10.2}},
				{Design: "candidate", Read: timing{MedianMS: 17.5}},
				{Design: "candidate", Read: timing{MedianMS: 18.4}},
				{Design: "baseline", Read: timing{MedianMS: 9.8}},
			},
			want: true,
		},
		{
			name:              "already_matched_index_usage",
			bench:             joinB,
			internal:          rawPlan{UsedIndexes: []cost.IndexRef{{Table: qualificationItems, Name: "p3d_sku"}}, Root: leaf("p3d_sku")},
			native:            mysqlPlan{UsedKeys: []string{"p3d_sku"}, Raw: nativeLeaf("p3d_sku")},
			nativePlanChanged: true,
			readBefore:        regressedBefore,
			readAfter:         regressedAfter,
			epochs:            consistentEpochs,
			want:              false,
		},
		{
			name:              "native_plan_unchanged",
			bench:             joinB,
			internal:          rawPlan{Root: leaf("")},
			native:            mysqlPlan{UsedKeys: []string{"p3d_sku"}, Raw: nativeLeaf("p3d_sku")},
			nativePlanChanged: false,
			readBefore:        regressedBefore,
			readAfter:         regressedAfter,
			epochs:            consistentEpochs,
			want:              false,
		},
		{
			name:              "native_adopted_no_candidate_index",
			bench:             joinB,
			internal:          rawPlan{Root: leaf("")},
			native:            mysqlPlan{UsedKeys: []string{"idx_user"}, Raw: nativeLeaf("idx_user")},
			nativePlanChanged: true,
			readBefore:        regressedBefore,
			readAfter:         regressedAfter,
			epochs:            consistentEpochs,
			want:              false,
		},
		{
			name:              "overlapping_candidate_index_like_union_price",
			bench:             c,
			internal:          rawPlan{UsedIndexes: []cost.IndexRef{{Table: qualificationItems, Name: "p3d_price"}}, Root: &cost.PlanNode{Operator: cost.PlanUnionDistinct, Children: []*cost.PlanNode{leaf("p3d_price"), leaf("p3d_price")}}},
			native:            native,
			nativePlanChanged: true,
			readBefore:        regressedBefore,
			readAfter:         regressedAfter,
			epochs:            consistentEpochs,
			want:              false,
		},
		{
			name:              "leaf_only_overlapping_candidate_index",
			bench:             joinB,
			internal:          rawPlan{Root: leaf("p3d_sku")},
			native:            mysqlPlan{UsedKeys: []string{"p3d_sku"}, Raw: nativeLeaf("p3d_sku")},
			nativePlanChanged: true,
			readBefore:        regressedBefore,
			readAfter:         regressedAfter,
			epochs:            consistentEpochs,
			want:              false,
		},
		{
			name:              "missing_runtime_measurement",
			bench:             joinB,
			internal:          rawPlan{Root: leaf("")},
			native:            mysqlPlan{UsedKeys: []string{"p3d_sku"}, Raw: nativeLeaf("p3d_sku")},
			nativePlanChanged: true,
			readBefore:        nil,
			readAfter:         nil,
			epochs:            nil,
			want:              false,
		},
		{
			name:              "runtime_not_regressed",
			bench:             joinB,
			internal:          rawPlan{Root: leaf("")},
			native:            mysqlPlan{UsedKeys: []string{"p3d_sku"}, Raw: nativeLeaf("p3d_sku")},
			nativePlanChanged: true,
			readBefore:        &timing{MedianMS: 3.4, Rows: 472, Checksum: "ok"},
			readAfter:         &timing{MedianMS: 1.5, Rows: 472, Checksum: "ok"},
			epochs:            consistentEpochs,
			want:              false,
		},
		{
			name:              "inconsistent_abba_epochs",
			bench:             joinB,
			internal:          rawPlan{Root: leaf("")},
			native:            mysqlPlan{UsedKeys: []string{"p3d_sku"}, Raw: nativeLeaf("p3d_sku")},
			nativePlanChanged: true,
			readBefore:        regressedBefore,
			readAfter:         regressedAfter,
			epochs: []qualificationEpoch{
				{Design: "baseline", Read: timing{MedianMS: 2.0}},
				{Design: "candidate", Read: timing{MedianMS: 3.5}},
				{Design: "candidate", Read: timing{MedianMS: 1.9}},
				{Design: "baseline", Read: timing{MedianMS: 1.4}},
			},
			want: false,
		},
		{
			name:              "incomplete_abba_epochs",
			bench:             joinB,
			internal:          rawPlan{Root: leaf("")},
			native:            mysqlPlan{UsedKeys: []string{"p3d_sku"}, Raw: nativeLeaf("p3d_sku")},
			nativePlanChanged: true,
			readBefore:        regressedBefore,
			readAfter:         regressedAfter,
			epochs:            consistentEpochs[:2],
			want:              false,
		},
		{
			name:              "checksum_mismatch",
			bench:             joinB,
			internal:          rawPlan{Root: leaf("")},
			native:            mysqlPlan{UsedKeys: []string{"p3d_sku"}, Raw: nativeLeaf("p3d_sku")},
			nativePlanChanged: true,
			readBefore:        regressedBefore,
			readAfter:         &timing{MedianMS: 3.4, Rows: 472, Checksum: "different"},
			epochs:            consistentEpochs,
			want:              false,
		},
		{
			name:              "nil_plan_root",
			bench:             joinB,
			internal:          rawPlan{},
			native:            mysqlPlan{UsedKeys: []string{"p3d_sku"}, Raw: nativeLeaf("p3d_sku")},
			nativePlanChanged: true,
			readBefore:        regressedBefore,
			readAfter:         regressedAfter,
			epochs:            consistentEpochs,
			want:              false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := qualificationNativeRegressionAvoided(tc.bench, tc.internal, tc.native,
				tc.nativePlanChanged, tc.readBefore, tc.readAfter, tc.epochs)
			if got != tc.want {
				t.Fatalf("qualificationNativeRegressionAvoided()=%t want=%t", got, tc.want)
			}
		})
	}
}

func TestQualificationRejectsUnownedAndComplexActions(t *testing.T) {
	for _, mutation := range []string{"none", "schema", "table", "name", "column", "prefix", "unique", "candidate_only"} {
		t.Run(mutation, func(t *testing.T) {
			report := &analysis.AnalyzeResult{Tables: []analysis.TableSnapshot{{ID: "table", Identity: analysis.RelationIdentity{Schema: "fixture", Name: qualificationItems}}}}
			index := &analysis.IndexDefinition{Name: "idx_p3d_items_price", Method: "BTREE", PredicateStatus: "NOT_APPLICABLE", Keys: []analysis.IndexKeyPart{{Column: "price", Direction: "ASC"}}}
			report.Recommendations = []analysis.Recommendation{{Actions: []analysis.RecommendedAction{{Kind: "INDEX", Target: analysis.SQLTarget{TableID: "table"}, Definition: analysis.ActionPayload{Index: index}, Execution: analysis.ActionExecution{Availability: "AVAILABLE"}}}}}
			switch mutation {
			case "schema":
				report.Tables[0].Identity.Schema = "other"
			case "table":
				report.Tables[0].Identity.Name = "other"
			case "name":
				index.Name = "unowned"
			case "column":
				index.Keys[0].Column = "other"
			case "prefix":
				n := int64(3)
				index.Keys[0].PrefixLength = &n
			case "unique":
				b := true
				index.Unique = &b
			case "candidate_only":
				report.Recommendations = nil
				report.Assessment.Candidates = []analysis.CandidateReport{{Kind: "INDEX"}}
			}
			got, err := qualificationApprovedIndexes(report, "fixture")
			if mutation == "none" {
				if err != nil || len(got) != 1 || got[0].Columns[0] != "price" {
					t.Fatalf("approved index lost: %v", err)
				}
			} else if err == nil {
				t.Fatal("unsafe recommendation was accepted")
			}
		})
	}
}

func TestQualificationPreflightAggregatesMissingRequirements(t *testing.T) {
	const secret = "s3cr3t_qualification_pw"
	for _, tc := range []struct {
		name        string
		in          qualificationPreflightConfig
		wantErr     bool
		wantContain []string
	}{
		{
			name: "all_missing_reported_together",
			in: qualificationPreflightConfig{
				DSN:             "root:" + secret + "@tcp(127.0.0.1:13306)/test_gunyu",
				Mutate:          "",
				ExpectedVersion: "",
			},
			wantErr: true,
			wantContain: []string{
				"SQL_GUNYU_PHASE3D_MUTATE=1",
				"sql_gunyu_phase3d_test",
				"SQL_GUNYU_PHASE3D_VERSION",
			},
		},
		{
			name: "remote_host_still_reports_other_missing_flags",
			in: qualificationPreflightConfig{
				DSN:             "root:" + secret + "@tcp(10.0.0.2:3306)/sql_gunyu_phase3d_test",
				Mutate:          "0",
				ExpectedVersion: "8.4.0",
			},
			wantErr: true,
			wantContain: []string{
				"SQL_GUNYU_PHASE3D_MUTATE=1",
				"remote",
				"SQL_GUNYU_PHASE3D_VERSION",
			},
		},
		{
			name: "wrong_schema_only",
			in: qualificationPreflightConfig{
				DSN:             "root:" + secret + "@tcp(127.0.0.1:13306)/test_gunyu",
				Mutate:          "1",
				ExpectedVersion: "8.0.45",
			},
			wantErr:     true,
			wantContain: []string{"sql_gunyu_phase3d_test", "test_gunyu"},
		},
		{
			name: "valid_preflight",
			in: qualificationPreflightConfig{
				DSN:             "root:" + secret + "@tcp(127.0.0.1:13306)/sql_gunyu_phase3d_test",
				Mutate:          "1",
				ExpectedVersion: "8.0.45",
			},
			wantErr: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := validateQualificationPreflight(tc.in)
			if (err != nil) != tc.wantErr {
				t.Fatalf("validateQualificationPreflight() err=%v wantErr=%t", err, tc.wantErr)
			}
			if !tc.wantErr {
				if cfg == nil || cfg.DBName != qualificationSchema {
					t.Fatalf("unexpected parsed config: %+v", cfg)
				}
				return
			}
			msg := err.Error()
			if strings.Contains(msg, secret) {
				t.Fatalf("preflight error leaked credential: %s", msg)
			}
			for _, want := range tc.wantContain {
				if !strings.Contains(msg, want) {
					t.Errorf("preflight error %q missing %q", msg, want)
				}
			}
		})
	}
}

func TestQualificationMismatchDiagnosticReportsBranchDiffAndRuntimeState(t *testing.T) {
	leaf := func(index string) *cost.PlanNode {
		node := &cost.PlanNode{Operator: cost.PlanTableScan, Details: map[string]any{"alias": "i"}}
		if index != "" {
			node.UsedIndexes = []cost.IndexRef{{Table: qualificationItems, Name: index}}
		}
		return node
	}
	nativeLeaf := func(index string) any { return map[string]any{"table_name": "i", "key": index} }
	joinB := qualificationCases()[5]
	unionBoth := qualificationCases()[8]

	t.Run("runtime_disabled", func(t *testing.T) {
		msg := formatQualificationMismatchDiagnostic(
			joinB,
			rawPlan{Root: leaf("")},
			mysqlPlan{UsedKeys: []string{"p3d_sku"}, Raw: nativeLeaf("p3d_sku")},
			false, nil, nil, nil,
		)
		for _, want := range []string{
			"native/internal candidate index usage mismatch",
			"model=[]",
			"native=[root/i/p3d_sku]",
			"SQL_GUNYU_PHASE3D_RUNTIME=1",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("diagnostic %q missing %q", msg, want)
			}
		}
	})

	t.Run("runtime_enabled_non_regressing", func(t *testing.T) {
		epochs := []qualificationEpoch{
			{Design: "baseline", Read: timing{MedianMS: 3.2}},
			{Design: "candidate", Read: timing{MedianMS: 1.5}},
			{Design: "candidate", Read: timing{MedianMS: 1.5}},
			{Design: "baseline", Read: timing{MedianMS: 3.1}},
		}
		msg := formatQualificationMismatchDiagnostic(
			joinB,
			rawPlan{Root: leaf("")},
			mysqlPlan{UsedKeys: []string{"p3d_sku"}, Raw: nativeLeaf("p3d_sku")},
			true,
			&timing{MedianMS: 3.2, Rows: 472, Checksum: "ok"},
			&timing{MedianMS: 1.5, Rows: 472, Checksum: "ok"},
			epochs,
		)
		for _, want := range []string{"model=[]", "native=[root/i/p3d_sku]", "3.200 -> 1.500 ms"} {
			if !strings.Contains(msg, want) {
				t.Errorf("diagnostic %q missing %q", msg, want)
			}
		}
		if strings.Contains(msg, "SQL_GUNYU_PHASE3D_RUNTIME=1") {
			t.Errorf("diagnostic %q should not ask to set SQL_GUNYU_PHASE3D_RUNTIME=1 when enabled", msg)
		}
	})

	t.Run("union_multi_branch_sorted", func(t *testing.T) {
		internal := rawPlan{
			UsedIndexes: []cost.IndexRef{{Table: qualificationItems, Name: "p3d_price"}},
			Root:        &cost.PlanNode{Operator: cost.PlanUnionDistinct, Children: []*cost.PlanNode{leaf("p3d_price"), leaf("")}},
		}
		native := mysqlPlan{
			UsedKeys: []string{"p3d_sku"},
			Raw: map[string]any{
				"query_block": map[string]any{
					"union_result": map[string]any{
						"query_specifications": []any{nativeLeaf("p3d_sku"), nativeLeaf("p3d_sku")},
					},
				},
			},
		}
		msg := formatQualificationMismatchDiagnostic(unionBoth, internal, native, false, nil, nil, nil)
		for _, want := range []string{
			"model=[root/union/0/i/p3d_price]",
			"native=[root/union/0/i/p3d_sku root/union/1/i/p3d_sku]",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("diagnostic %q missing %q", msg, want)
			}
		}
	})
}
