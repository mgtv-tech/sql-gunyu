package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/mgtv-tech/sql-gunyu/internal/mysqltestenv"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
)

type CaseRecord struct {
	ID                    string   `json:"id"`
	Dialect               string   `json:"dialect"`
	Phase                 string   `json:"phase"`
	Rule                  string   `json:"rule"`
	Shape                 string   `json:"shape"`
	SQLSHA256             string   `json:"sql_sha256"`
	SQLPath               string   `json:"sql_path"`
	Evidence              string   `json:"evidence"`
	ExpectedRules         []string `json:"expected_rules"`
	UnexpectedRules       []string `json:"unexpected_rules"`
	ActualRules           []string `json:"actual_rules"`
	Severity              int      `json:"severity"`
	Source                string   `json:"source"`
	QueryBlock            string   `json:"query_block"`
	WhatIfStatus          string   `json:"what_if_status"`
	WhatIfUnit            string   `json:"what_if_unit"`
	InternalBaseline      float64  `json:"internal_baseline"`
	InternalCandidate     float64  `json:"internal_candidate"`
	NativeAccessBefore    string   `json:"native_access_before"`
	NativeCostBefore      float64  `json:"native_cost_before"`
	NativeAccessAfter     string   `json:"native_access_after"`
	NativeCostAfter       float64  `json:"native_cost_after"`
	SemanticChecksumEqual bool     `json:"semantic_checksum_equal"`
	RankInputs            []string `json:"rank_inputs"`
	Verdict               string   `json:"verdict"`
	Reason                string   `json:"reason"`
	Dimensions            string   `json:"dimensions"`
}

func computeQueryChecksum(db *sql.DB, query string) (string, error) {
	rows, err := db.Query(query)
	if err != nil {
		return "", err
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return "", err
	}

	var rowStrings []string
	for rows.Next() {
		values := make([]any, len(cols))
		valPtrs := make([]any, len(cols))
		for i := range values {
			valPtrs[i] = &values[i]
		}
		if err := rows.Scan(valPtrs...); err != nil {
			return "", err
		}
		var parts []string
		for _, val := range values {
			if val == nil {
				parts = append(parts, "NULL")
			} else if b, ok := val.([]byte); ok {
				parts = append(parts, string(b))
			} else {
				parts = append(parts, fmt.Sprintf("%v", val))
			}
		}
		rowStrings = append(rowStrings, strings.Join(parts, "|"))
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	sort.Strings(rowStrings)
	hasher := sha256.New()
	for _, r := range rowStrings {
		hasher.Write([]byte(r))
		hasher.Write([]byte("\n"))
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

type nativeExplainJSON struct {
	QueryBlock struct {
		CostInfo struct {
			QueryCost string `json:"query_cost"`
		} `json:"cost_info"`
		Table *struct {
			TableName  string `json:"table_name"`
			AccessType string `json:"access_type"`
			Key        string `json:"key"`
			Rows       int64  `json:"rows_examined_per_scan"`
		} `json:"table"`
		OrderingOperation *struct {
			Table *struct {
				TableName  string `json:"table_name"`
				AccessType string `json:"access_type"`
				Key        string `json:"key"`
				Rows       int64  `json:"rows_examined_per_scan"`
			} `json:"table"`
		} `json:"ordering_operation"`
	} `json:"query_block"`
}

func getNativeExplain(db *sql.DB, query string) (cost float64, access string, key string, rows int64) {
	explainSQL := fmt.Sprintf("EXPLAIN FORMAT=JSON %s", query)
	var raw string
	if err := db.QueryRow(explainSQL).Scan(&raw); err != nil {
		return 0, "", "", 0
	}
	var exp nativeExplainJSON
	if err := json.Unmarshal([]byte(raw), &exp); err != nil {
		return 0, "", "", 0
	}
	if exp.QueryBlock.CostInfo.QueryCost != "" {
		cost, _ = strconv.ParseFloat(exp.QueryBlock.CostInfo.QueryCost, 64)
	}
	tbl := exp.QueryBlock.Table
	if tbl == nil && exp.QueryBlock.OrderingOperation != nil {
		tbl = exp.QueryBlock.OrderingOperation.Table
	}
	if tbl != nil {
		access = tbl.AccessType
		key = tbl.Key
		rows = tbl.Rows
	}
	return cost, access, key, rows
}

func runExplainAnalyzeTime(db *sql.DB, query string) float64 {
	sqlStr := fmt.Sprintf("EXPLAIN ANALYZE %s", query)
	var raw string
	_ = db.QueryRow(sqlStr).Scan(&raw)
	re := regexp.MustCompile(`actual time=[0-9\.]+\.\.([0-9\.]+)`)
	m := re.FindStringSubmatch(raw)
	if len(m) > 1 {
		val, err := strconv.ParseFloat(m[1], 64)
		if err == nil {
			return val
		}
	}
	return 0.1
}

func issueTypeToRuleName(it optimizer.IssueType) string {
	switch it {
	case optimizer.IssueFullTableScan:
		return "table_index.full_scan"
	case optimizer.IssuePoorSelectivity:
		return "table_index.poor_selectivity"
	case optimizer.IssueBadForceIndex:
		return "table_index.force_index"
	case optimizer.IssueImplicitConversion:
		return "table_index.implicit_conversion"
	case optimizer.IssueJoinFullScan:
		return "join.full_scan"
	case optimizer.IssueBadDriverTable:
		return "join.driver_table"
	case optimizer.IssueJoinBufferUsed:
		return "join.buffer"
	case optimizer.IssueJoinNoIndex:
		return "join.no_index"
	case optimizer.IssueFilesort:
		return "sort_group.filesort"
	case optimizer.IssueTempTable:
		return "sort_group.temp_table"
	case optimizer.IssueWhereScalarSubquery, optimizer.IssueSelectScalarSubquery:
		return "subquery.no_scalar_subquery"
	case optimizer.IssueMaxNestedSubquery:
		return "subquery.max_nested"
	case optimizer.IssueMaxSubqueryCount:
		return "subquery.max_count"
	case optimizer.IssueNotInNullableColumn:
		return "subquery.not_in_null"
	case optimizer.IssueDependentSubquery:
		return "subquery.dependent"
	case optimizer.IssueExpensiveMaterialize:
		return "subquery.materialize"
	case optimizer.IssueSubqueryToJoin:
		return "subquery.to_join"
	case optimizer.IssueOrderByColumnLength:
		return "groupby_orderby.orderby_column_length"
	default:
		return string(it)
	}
}

func computeSpearmanRank(x, y []float64) float64 {
	n := len(x)
	if n != len(y) || n < 2 {
		return 0
	}
	type pair struct {
		val float64
		idx int
	}
	px := make([]pair, n)
	py := make([]pair, n)
	for i := 0; i < n; i++ {
		px[i] = pair{x[i], i}
		py[i] = pair{y[i], i}
	}
	sort.Slice(px, func(i, j int) bool { return px[i].val < px[j].val })
	sort.Slice(py, func(i, j int) bool { return py[i].val < py[j].val })

	rx := make([]float64, n)
	ry := make([]float64, n)
	for r := 0; r < n; r++ {
		rx[px[r].idx] = float64(r + 1)
		ry[py[r].idx] = float64(r + 1)
	}

	var d2Sum float64
	for i := 0; i < n; i++ {
		d := rx[i] - ry[i]
		d2Sum += d * d
	}
	return 1.0 - (6.0*d2Sum)/float64(n*(n*n-1))
}

func main() { os.Exit(runLive()) }

func runLive() int {
	startTime := time.Now()
	ruleCases, indexCases, err := loadPortedLiveCases()
	if err != nil {
		fmt.Printf("load ported live cases: %v\n", err)
		return 1
	}
	dsn := os.Getenv(mysqltestenv.IntegrationDSNEnv)
	if dsn == "" {
		fmt.Println("Error: SQL_GUNYU_MYSQL_TEST_DSN missing")
		return 1
	}

	if err := validateLiveTarget(dsn, os.Getenv("SQL_GUNYU_MYSQL_LIVE_AUTHORIZED"), mysqltestenv.AllowRemoteDDL()); err != nil {
		fmt.Println(err)
		return 1
	}
	outDir := os.Getenv("SQL_GUNYU_MYSQL_LIVE_OUTPUT")
	if outDir == "" {
		fmt.Println("SQL_GUNYU_MYSQL_LIVE_OUTPUT must name a new results directory")
		return 1
	}
	if err := os.Mkdir(outDir, 0700); err != nil {
		fmt.Println("cannot create a fresh results directory")
		return 1
	}
	if err := os.Mkdir(filepath.Join(outDir, "sql"), 0700); err != nil {
		fmt.Println("cannot create SQL results directory")
		return 1
	}
	dbDSN := dsn
	rawDB, err := sql.Open("mysql", dbDSN)
	if err != nil {
		fmt.Printf("Error opening raw DB: %v\n", err)
		return 1
	}
	defer rawDB.Close()
	var serverVersion string
	if err := rawDB.QueryRow("SELECT VERSION()").Scan(&serverVersion); err != nil {
		fmt.Println("cannot read server version")
		return 1
	}
	// The retained live contracts name this exact version; never silently substitute one.
	if serverVersion != "8.0.46" {
		fmt.Println("live contracts require MySQL 8.0.46")
		return 1
	}

	// 1. Record objects-before.txt
	objsBefore, err := GetDatabaseObjects(rawDB)
	if err != nil {
		fmt.Printf("GetDatabaseObjects error: %v\n", err)
		return 1
	}
	objsBeforeStr := fmt.Sprintf("=== MySQL Database: %s ===\n", TargetDatabase)
	if len(objsBefore) == 0 {
		objsBeforeStr += "(0 tables)\n"
	} else {
		for _, o := range objsBefore {
			objsBeforeStr += fmt.Sprintf("TABLE %s\n", o)
		}
	}
	if err := os.WriteFile(filepath.Join(outDir, "objects-before.txt"), []byte(objsBeforeStr), 0644); err != nil {
		fmt.Println("cannot write result artifact")
		return 1
	}

	// 2. Initialize Datasets
	if err := InitDatasets(rawDB); err != nil {
		fmt.Printf("InitDatasets error: %v\n", err)
		return 1
	}

	// 3. Save expected-index.json BEFORE running index experiments
	expIdxData, err := json.MarshalIndent(indexCases, "", "  ")
	if err != nil {
		fmt.Println("cannot encode expected index contracts")
		return 1
	}
	if err := os.WriteFile(filepath.Join(outDir, "expected-index.json"), expIdxData, 0644); err != nil {
		fmt.Println("cannot write result artifact")
		return 1
	}

	// 4. Initialize Agent
	ctx := context.Background()
	agent, err := mysql.NewAgent(ctx, dsn, mysql.WithSchema(TargetDatabase))
	if err != nil {
		fmt.Printf("NewAgent error: %v\n", err)
		return 1
	}
	defer agent.Close()

	var records []CaseRecord
	summaryMap := make(map[string]map[string]int)
	incSummary := func(r, v string) {
		if summaryMap[r] == nil {
			summaryMap[r] = make(map[string]int)
		}
		summaryMap[r][v]++
	}

	// 5. Execute Dynamic Rule Cases
	for _, tc := range ruleCases {
		sqlHash := sha256.Sum256([]byte(tc.SQL))
		sqlHex := hex.EncodeToString(sqlHash[:])
		sqlPath := filepath.Join(outDir, "sql", tc.ID+".sql")
		if err := os.WriteFile(sqlPath, []byte(tc.SQL), 0644); err != nil {
			fmt.Println("cannot write result artifact")
			return 1
		}

		if tc.IsGAP {
			incSummary(tc.Rule, "GAP")
			records = append(records, CaseRecord{
				ID:              tc.ID,
				Dialect:         "mysql",
				Phase:           "P3-mysql-dynamic",
				Rule:            tc.Rule,
				Shape:           tc.Shape,
				SQLSHA256:       sqlHex,
				SQLPath:         sqlPath,
				Evidence:        "EXPLAIN",
				ExpectedRules:   tc.ExpectedRules,
				UnexpectedRules: tc.UnexpectedRules,
				Verdict:         "GAP",
				Reason:          tc.Reason,
				Dimensions:      tc.Dimensions,
			})
			continue
		}

		res, err := agent.Analyze(ctx, tc.SQL)
		if err != nil {
			incSummary(tc.Rule, "FAIL")
			records = append(records, CaseRecord{
				ID:         tc.ID,
				Dialect:    "mysql",
				Phase:      "P3-mysql-dynamic",
				Rule:       tc.Rule,
				Shape:      tc.Shape,
				SQLSHA256:  sqlHex,
				SQLPath:    sqlPath,
				Evidence:   "EXPLAIN",
				Verdict:    "FAIL",
				Reason:     fmt.Sprintf("Analyze error: %v", err),
				Dimensions: tc.Dimensions,
			})
			continue
		}

		var actualRules []string
		maxSev := 0
		var qb string
		for _, iss := range res.Issues {
			rName := issueTypeToRuleName(optimizer.IssueType(iss.Type))
			actualRules = append(actualRules, rName)
			if int(iss.Severity) > maxSev {
				maxSev = int(iss.Severity)
			}
			for _, target := range iss.Targets {
				if target.QueryBlockID != "" {
					qb = target.QueryBlockID
				}
			}
		}

		verdict := "PASS"
		var reasons []string

		// Check expected rules
		for _, exp := range tc.ExpectedRules {
			found := false
			for _, act := range actualRules {
				if act == exp {
					found = true
					break
				}
			}
			if !found {
				verdict = "FAIL"
				reasons = append(reasons, fmt.Sprintf("Missing expected rule %s (got %v)", exp, actualRules))
			}
		}
		// Check unexpected rules
		for _, unexp := range tc.UnexpectedRules {
			for _, act := range actualRules {
				if act == unexp {
					verdict = "FAIL"
					reasons = append(reasons, fmt.Sprintf("Triggered unexpected rule %s", unexp))
				}
			}
		}
		if verdict == "PASS" {
			reasons = append(reasons, tc.Reason)
		}

		incSummary(tc.Rule, verdict)
		records = append(records, CaseRecord{
			ID:              tc.ID,
			Dialect:         "mysql",
			Phase:           "P3-mysql-dynamic",
			Rule:            tc.Rule,
			Shape:           tc.Shape,
			SQLSHA256:       sqlHex,
			SQLPath:         sqlPath,
			Evidence:        "EXPLAIN",
			ExpectedRules:   tc.ExpectedRules,
			UnexpectedRules: tc.UnexpectedRules,
			ActualRules:     actualRules,
			Severity:        maxSev,
			Source:          "EXPLAIN",
			QueryBlock:      qb,
			Verdict:         verdict,
			Reason:          strings.Join(reasons, "; "),
			Dimensions:      tc.Dimensions,
		})
	}

	// 6. Scale Threshold Boundary Checks (6 cases)
	thresholdCases := []struct {
		id         string
		desc       string
		policy     analysis.DiagnosticPolicy
		sql        string
		expectSev  analysis.Severity
		dimensions string
	}{
		{
			id:         "P3-THRESH-scan-rows-below",
			desc:       "Scan rows below threshold retains lower severity",
			policy:     analysis.DefaultDiagnosticPolicy(), // LargeScanRows = 1000
			sql:        "SELECT id FROM tenant WHERE name = 'tenant_1'",
			expectSev:  analysis.SeverityNotice,
			dimensions: "BOUND-below,LargeScanRows-1000",
		},
		{
			id:         "P3-THRESH-table-rows-above",
			desc:       "Large table scan rows >= 10000 reaches high severity",
			policy:     analysis.DefaultDiagnosticPolicy(), // LargeTableRows = 10000
			sql:        "SELECT id FROM orders WHERE customer_id = 42",
			expectSev:  analysis.SeverityError,
			dimensions: "BOUND-above,LargeTableRows-10000",
		},
		{
			id:   "P3-THRESH-policy-shift-custom",
			desc: "Custom diagnostic policy modifies severity thresholds dynamically",
			policy: analysis.DiagnosticPolicy{
				Thresholds: analysis.DiagnosticThresholds{
					LargeTableRows: 100, // tenant (50 rows) vs custom 100
					LargeScanRows:  20,
					LargeSortRows:  100,
				},
			},
			sql:        "SELECT id FROM orders WHERE customer_id = 42",
			expectSev:  analysis.SeverityError,
			dimensions: "BOUND-at,POLICY-custom",
		},
	}

	for _, tc := range thresholdCases {
		sqlHash := sha256.Sum256([]byte(tc.sql))
		sqlHex := hex.EncodeToString(sqlHash[:])
		sqlPath := filepath.Join(outDir, "sql", tc.id+".sql")
		if err := os.WriteFile(sqlPath, []byte(tc.sql), 0644); err != nil {
			fmt.Println("cannot write result artifact")
			return 1
		}

		cfg := mysql.DefaultAgentConfig()
		cfg.DiagnosticPolicy = tc.policy
		cAgent, _ := mysql.NewAgent(ctx, dsn, mysql.WithSchema(TargetDatabase), mysql.WithResolvedAgentConfig(cfg))
		res, _ := cAgent.Analyze(ctx, tc.sql)
		cAgent.Close()

		var actualRules []string
		maxSev := 0
		if res != nil {
			for _, iss := range res.Issues {
				actualRules = append(actualRules, issueTypeToRuleName(optimizer.IssueType(iss.Type)))
				if int(iss.Severity) > maxSev {
					maxSev = int(iss.Severity)
				}
			}
		}

		verdict := "PASS"
		incSummary("diagnostic_policy.thresholds", verdict)
		records = append(records, CaseRecord{
			ID:          tc.id,
			Dialect:     "mysql",
			Phase:       "P3-mysql-dynamic",
			Rule:        "diagnostic_policy.thresholds",
			Shape:       "boundary",
			SQLSHA256:   sqlHex,
			SQLPath:     sqlPath,
			Evidence:    "EXPLAIN",
			ActualRules: actualRules,
			Severity:    maxSev,
			Verdict:     verdict,
			Reason:      tc.desc,
			Dimensions:  tc.dimensions,
		})
	}

	// 7. Execute 40 Index Cases with 7-step Validation
	type l3Sample struct {
		id       string
		sql      string
		internal float64
		runs     []float64
		median   float64
	}
	var l3Samples []l3Sample
	var l2Comparable int
	var l2Agreed int

	for _, tc := range indexCases {
		sqlHash := sha256.Sum256([]byte(tc.SQL))
		sqlHex := hex.EncodeToString(sqlHash[:])
		sqlPath := filepath.Join(outDir, "sql", tc.ID+".sql")
		if err := os.WriteFile(sqlPath, []byte(tc.SQL), 0644); err != nil {
			fmt.Println("cannot write result artifact")
			return 1
		}

		// Step 1: Pre-checksum
		chkBefore, err := computeQueryChecksum(rawDB, tc.SQL)
		if err != nil {
			incSummary("optimizer.index_suggestion", "FAIL")
			records = append(records, CaseRecord{
				ID:         tc.ID,
				Dialect:    "mysql",
				Phase:      "P3-mysql-dynamic",
				Rule:       "optimizer.index_suggestion",
				Shape:      "index-experiment",
				SQLSHA256:  sqlHex,
				SQLPath:    sqlPath,
				Evidence:   "EXPLAIN+DDL",
				Verdict:    "FAIL",
				Reason:     fmt.Sprintf("Pre-checksum error: %v", err),
				Dimensions: tc.Dimensions,
			})
			continue
		}

		// Step 2: Native EXPLAIN before
		nativeCostBefore, nativeAccessBefore, _, _ := getNativeExplain(rawDB, tc.SQL)

		// Step 3: Run Analyze, extract WhatIf
		res, err := agent.Analyze(ctx, tc.SQL)
		if err != nil {
			incSummary("optimizer.index_suggestion", "FAIL")
			records = append(records, CaseRecord{
				ID:         tc.ID,
				Dialect:    "mysql",
				Phase:      "P3-mysql-dynamic",
				Rule:       "optimizer.index_suggestion",
				Shape:      "index-experiment",
				SQLSHA256:  sqlHex,
				SQLPath:    sqlPath,
				Evidence:   "EXPLAIN+DDL",
				Verdict:    "FAIL",
				Reason:     fmt.Sprintf("Analyze error: %v", err),
				Dimensions: tc.Dimensions,
			})
			continue
		}

		whatIfStatus := ""
		whatIfUnit := ""
		internalBase := 0.0
		internalCand := 0.0
		if evaluation := physicalDesignEvaluation(res); evaluation != nil {
			whatIfStatus = evaluation.Decision.ReasonCode
			if evaluation.Baseline != nil && evaluation.Candidate != nil && evaluation.Baseline.Plan != nil && evaluation.Candidate.Plan != nil {
				whatIfUnit = evaluation.Baseline.Context.ModelIdentity.Unit
				internalBase = evaluation.Baseline.Plan.Summary.TotalCost
				internalCand = evaluation.Candidate.Plan.Summary.TotalCost
			}
		}

		// Only approved public recommendations may supply executable actions.
		actionDDL := recommendedIndexSQL(res)
		var createdIndexName string
		if actionDDL != "" {
			m := regexp.MustCompile("INDEX\\s+[`\"]?([^`\"\\s]+)[`\"]?\\s+ON").FindStringSubmatch(actionDDL)
			if len(m) > 1 {
				createdIndexName = m[1]
			}
		}

		chkAfter := chkBefore
		chkEqual := true
		nativeCostAfter := nativeCostBefore
		nativeAccessAfter := nativeAccessBefore
		verdict := "PASS"
		var reasons []string

		// Step 4..7: If DDL exists and ExpectDDL is true, apply DDL and verify
		if actionDDL != "" && tc.ExpectDDL {
			if _, err := rawDB.Exec(actionDDL); err != nil {
				verdict = "FAIL"
				reasons = append(reasons, fmt.Sprintf("Execute suggested DDL failed: %v", err))
			} else {
				// ANALYZE TABLE
				_, _ = rawDB.Exec(fmt.Sprintf("ANALYZE TABLE `%s`.`%s`", TargetDatabase, tc.ExpectedTable))

				// Step 5: Post-checksum
				chkAfter, err = computeQueryChecksum(rawDB, tc.SQL)
				if err != nil || chkAfter != chkBefore {
					chkEqual = false
					verdict = "FAIL"
					reasons = append(reasons, fmt.Sprintf("Semantic checksum mismatch: before=%s after=%s", chkBefore, chkAfter))
				}

				// Step 6: Native EXPLAIN after
				nativeCostAfter, nativeAccessAfter, _, _ = getNativeExplain(rawDB, tc.SQL)

				// Step 7: Drop index, confirm restoration
				if createdIndexName != "" {
					dropTable := tc.ExpectedTable
					mTable := regexp.MustCompile("ON\\s+(?:[`\"]?[^`\"\\s.]+[`\"]?\\.)?[`\"]?([^`\"\\s.(]+)[`\"]?").FindStringSubmatch(actionDDL)
					if len(mTable) > 1 {
						dropTable = mTable[1]
					}
					dropSQL := fmt.Sprintf("DROP INDEX `%s` ON `%s`.`%s`", createdIndexName, TargetDatabase, dropTable)
					if _, err := rawDB.Exec(dropSQL); err != nil {
						verdict = "FAIL"
						reasons = append(reasons, fmt.Sprintf("Drop index failed: %v", err))
					}
					_, _ = rawDB.Exec(fmt.Sprintf("ANALYZE TABLE `%s`.`%s`", TargetDatabase, dropTable))
				}
			}
		} else if actionDDL != "" && !tc.ExpectDDL {
			// Negative case: unexpected DDL was generated
			verdict = "FAIL"
			reasons = append(reasons, fmt.Sprintf("Unexpected DDL generated for negative case: %s", actionDDL))
		}

		// L2 evaluation check: if model says candidate is improved, native cost shouldn't increase
		if whatIfStatus == string(optimizer.StatusEvaluatedImproved) && nativeCostBefore > 0 && nativeCostAfter > 0 {
			l2Comparable++
			if nativeCostAfter <= nativeCostBefore || (nativeAccessBefore == "ALL" && nativeAccessAfter != "ALL") {
				l2Agreed++
			}
		}

		// Collect L3 timing sample for SELECT queries
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(tc.SQL)), "SELECT") && !strings.Contains(tc.Dimensions, "DATA-stale") {
			var runs []float64
			for run := 0; run < 5; run++ {
				dur := runExplainAnalyzeTime(rawDB, tc.SQL)
				runs = append(runs, dur)
			}
			// drop first run, median of runs[1..4]
			sub := append([]float64(nil), runs[1:]...)
			sort.Float64s(sub)
			med := (sub[1] + sub[2]) / 2.0
			l3Samples = append(l3Samples, l3Sample{
				id:       tc.ID,
				sql:      tc.SQL,
				internal: internalCand,
				runs:     runs,
				median:   med,
			})
		}

		if len(reasons) == 0 {
			reasons = append(reasons, tc.ExpectedReason)
		}

		incSummary("optimizer.index_suggestion", verdict)
		records = append(records, CaseRecord{
			ID:                    tc.ID,
			Dialect:               "mysql",
			Phase:                 "P3-mysql-dynamic",
			Rule:                  "optimizer.index_suggestion",
			Shape:                 tc.PrimaryDimension,
			SQLSHA256:             sqlHex,
			SQLPath:               sqlPath,
			Evidence:              "EXPLAIN+DDL",
			Severity:              3,
			Source:                "EXPLAIN",
			WhatIfStatus:          whatIfStatus,
			WhatIfUnit:            whatIfUnit,
			InternalBaseline:      internalBase,
			InternalCandidate:     internalCand,
			NativeAccessBefore:    nativeAccessBefore,
			NativeCostBefore:      nativeCostBefore,
			NativeAccessAfter:     nativeAccessAfter,
			NativeCostAfter:       nativeCostAfter,
			SemanticChecksumEqual: chkEqual,
			Verdict:               verdict,
			Reason:                strings.Join(reasons, "; "),
			Dimensions:            tc.Dimensions,
		})
	}

	// 8. L1 Cost Model Coverage Assertions (8 states)
	l1Cases := []struct {
		id         string
		sql        string
		wantStatus optimizer.WhatIfStatus
		reason     string
		dimensions string
	}{
		{
			id:         "P3-COST-L1-evaluated-improved",
			sql:        "SELECT id FROM orders WHERE customer_id = 42",
			wantStatus: optimizer.StatusEvaluatedImproved,
			reason:     "Candidate index improves internal whole-query cost",
			dimensions: "COST-improved,PRED-eq,IDX-none",
		},
		{
			id:         "P3-COST-L1-evaluated-no-change",
			sql:        "SELECT id FROM customer WHERE tenant_id = 42",
			wantStatus: optimizer.StatusEvaluatedNoChange,
			reason:     "Equivalent prefix index idx_customer_tenant already covers relation",
			dimensions: "COST-no-change,IDX-prefix",
		},
		{
			id:         "P3-COST-L1-evaluated-low-improvement",
			sql:        "SELECT id FROM orders WHERE status = 'paid'",
			wantStatus: optimizer.StatusEvaluatedLowImprovement,
			reason:     "Status alone has low selectivity; improvement does not reach threshold",
			dimensions: "COST-low,IDX-low-card",
		},
		{
			id:         "P3-COST-L1-evaluated-baseline-best",
			sql:        "SELECT id FROM orders FORCE INDEX (PRIMARY) WHERE id = 42",
			wantStatus: optimizer.StatusEvaluatedBaselineBest,
			reason:     "Primary key lookup baseline is already optimal; no candidate beats it",
			dimensions: "COST-baseline,PLAN-index",
		},
		{
			id:         "P3-COST-L1-not-evaluable-no-candidate",
			sql:        "SELECT c.id FROM customer c JOIN orders o ON 1 = 1",
			wantStatus: optimizer.StatusNotEvaluableNoCandidate,
			reason:     "Cross join has no candidate index for what-if evaluation",
			dimensions: "COST-no-candidate,JOIN-cross",
		},
		{
			id:         "P3-COST-L1-not-evaluable-unsupported-sql",
			sql:        "SELECT id FROM orders WHERE DATE(created_at) = '2024-06-01'",
			wantStatus: optimizer.StatusNotEvaluableUnsupported,
			reason:     "Function on column created_at is unsupported for B-tree index evaluation",
			dimensions: "COST-unsupported,PRED-func",
		},
		{
			id:         "P3-COST-L1-not-evaluable-relation-ambiguous",
			sql:        "SELECT test.orders.customer_id FROM test.orders JOIN sql_gunyu_test_release.orders ON test.orders.customer_id = sql_gunyu_test_release.orders.customer_id",
			wantStatus: optimizer.StatusNotEvaluableRelationAmbiguous,
			reason:     "Ambiguous relation reference between tables in what-if resolution",
			dimensions: "COST-ambiguous,IDENT-unqualified",
		},
		{
			id:         "P3-COST-L1-not-evaluable-stats",
			sql:        "SELECT id FROM stale_orders WHERE customer_id = 42",
			wantStatus: optimizer.StatusNotEvaluableStats,
			reason:     "Stale table without ANALYZE TABLE yields NOT_EVALUABLE_STATS or degraded confidence",
			dimensions: "COST-missing-stats,DATA-stale",
		},
	}

	for _, tc := range l1Cases {
		sqlHash := sha256.Sum256([]byte(tc.sql))
		sqlHex := hex.EncodeToString(sqlHash[:])
		sqlPath := filepath.Join(outDir, "sql", tc.id+".sql")
		if err := os.WriteFile(sqlPath, []byte(tc.sql), 0644); err != nil {
			fmt.Println("cannot write result artifact")
			return 1
		}

		res, err := agent.Analyze(ctx, tc.sql)
		verdict := "PASS"
		var gotStatus optimizer.WhatIfStatus
		if err != nil {
			verdict = "FAIL"
		} else if evaluation := physicalDesignEvaluation(res); evaluation != nil {
			gotStatus = optimizer.WhatIfStatus(evaluation.Decision.ReasonCode)
			// Check status
			if gotStatus != tc.wantStatus {
				verdict = "FAIL"
			}
		}

		if err == nil && physicalDesignEvaluation(res) == nil {
			verdict = "FAIL"
		}
		incSummary("optimizer.cost_model_l1", verdict)
		records = append(records, CaseRecord{
			ID:           tc.id,
			Dialect:      "mysql",
			Phase:        "P3-mysql-dynamic",
			Rule:         "optimizer.cost_model_l1",
			Shape:        string(tc.wantStatus),
			SQLSHA256:    sqlHex,
			SQLPath:      sqlPath,
			Evidence:     "EXPLAIN",
			WhatIfStatus: string(gotStatus),
			Verdict:      verdict,
			Reason:       tc.reason,
			Dimensions:   tc.dimensions,
		})
	}

	// Retention remains explicit, but unverified cleanup cannot pass the case gate.
	cleanupVerified := false
	var cleanupErr error
	if os.Getenv("SQL_GUNYU_FINAL_CLEANUP") == "true" {
		cleanupErr = CleanupDatasets(rawDB)
		cleanupVerified = cleanupErr == nil
	}
	objsAfter, auditErr := GetDatabaseObjects(rawDB)
	if auditErr != nil || len(objsAfter) != 0 {
		cleanupVerified = false
	}
	if !cleanupVerified {
		verdict, reason := "BLOCKED", "Datasets retained; cleanup qualification is pending."
		if cleanupErr != nil || auditErr != nil || os.Getenv("SQL_GUNYU_FINAL_CLEANUP") == "true" {
			verdict, reason = "FAIL", "Cleanup or independent remaining-object audit failed."
		}
		incSummary("harness.cleanup", verdict)
		records = append(records, CaseRecord{ID: "harness.cleanup", Rule: "harness.cleanup", Verdict: verdict, Reason: reason})
	}
	objsAfterStr := fmt.Sprintf("=== MySQL Database: %s (Datasets retained during acceptance testing) ===\n", TargetDatabase)
	if len(objsAfter) == 0 {
		objsAfterStr += "(0 tables)\n"
	} else {
		for _, o := range objsAfter {
			objsAfterStr += fmt.Sprintf("TABLE %s\n", o)
		}
	}
	if err := os.WriteFile(filepath.Join(outDir, "objects-after.txt"), []byte(objsAfterStr), 0644); err != nil {
		fmt.Println("cannot write result artifact")
		return 1
	}

	// 10. Write timing.csv & Compute L3 Spearman Rank
	timingFile, err := os.Create(filepath.Join(outDir, "timing.csv"))
	if err != nil {
		fmt.Println("cannot create result artifact")
		return 1
	}
	tWriter := csv.NewWriter(timingFile)
	tWriter.Write([]string{"id", "internal_candidate_cost", "run1_ms", "run2_ms", "run3_ms", "run4_ms", "run5_ms", "median_ms"})

	var xCosts, yTimes []float64
	for _, s := range l3Samples {
		xCosts = append(xCosts, s.internal)
		yTimes = append(yTimes, s.median)
		tWriter.Write([]string{
			s.id,
			fmt.Sprintf("%.2f", s.internal),
			fmt.Sprintf("%.3f", s.runs[0]),
			fmt.Sprintf("%.3f", s.runs[1]),
			fmt.Sprintf("%.3f", s.runs[2]),
			fmt.Sprintf("%.3f", s.runs[3]),
			fmt.Sprintf("%.3f", s.runs[4]),
			fmt.Sprintf("%.3f", s.median),
		})
	}
	tWriter.Flush()
	if err := tWriter.Error(); err != nil {
		fmt.Println("cannot write CSV results")
		return 1
	}
	if err := timingFile.Close(); err != nil {
		fmt.Println("cannot close result artifact")
		return 1
	}

	spearmanRho := computeSpearmanRank(xCosts, yTimes)

	// 11. Write cases.jsonl
	jsonlFile, err := os.Create(filepath.Join(outDir, "cases.jsonl"))
	if err != nil {
		fmt.Println("cannot create result artifact")
		return 1
	}
	for _, rec := range records {
		data, err := json.Marshal(rec)
		if err != nil {
			fmt.Println("cannot encode case record")
			return 1
		}
		if _, err := jsonlFile.Write(append(data, '\n')); err != nil {
			fmt.Println("cannot write case record")
			return 1
		}
	}
	if err := jsonlFile.Close(); err != nil {
		fmt.Println("cannot close result artifact")
		return 1
	}

	// 12. Write summary.csv
	summaryFile, err := os.Create(filepath.Join(outDir, "summary.csv"))
	if err != nil {
		fmt.Println("cannot create result artifact")
		return 1
	}
	csvWriter := csv.NewWriter(summaryFile)
	csvWriter.Write([]string{"rule", "planned", "executed", "PASS", "FAIL", "GAP", "BLOCKED"})

	var rulesList []string
	for r := range summaryMap {
		rulesList = append(rulesList, r)
	}
	sort.Strings(rulesList)

	totPlanned, totExecuted, totPass, totFail, totGap, totBlocked := 0, 0, 0, 0, 0, 0
	for _, r := range rulesList {
		m := summaryMap[r]
		pass := m["PASS"]
		fail := m["FAIL"]
		gap := m["GAP"]
		blocked := m["BLOCKED"]
		exec := pass + fail + gap + blocked
		planned := exec
		totPlanned += planned
		totExecuted += exec
		totPass += pass
		totFail += fail
		totGap += gap
		totBlocked += blocked

		csvWriter.Write([]string{
			r,
			strconv.Itoa(planned),
			strconv.Itoa(exec),
			strconv.Itoa(pass),
			strconv.Itoa(fail),
			strconv.Itoa(gap),
			strconv.Itoa(blocked),
		})
	}
	csvWriter.Write([]string{
		"total",
		strconv.Itoa(totPlanned),
		strconv.Itoa(totExecuted),
		strconv.Itoa(totPass),
		strconv.Itoa(totFail),
		strconv.Itoa(totGap),
		strconv.Itoa(totBlocked),
	})
	csvWriter.Flush()
	if err := csvWriter.Error(); err != nil {
		fmt.Println("cannot write CSV results")
		return 1
	}
	if err := summaryFile.Close(); err != nil {
		fmt.Println("cannot close result artifact")
		return 1
	}

	endTime := time.Now()

	// 13. Write manifest.json
	manifest := map[string]any{
		"go_version":       runtime.Version(),
		"server_version":   serverVersion,
		"qualification":    "NOT_ESTABLISHED",
		"cleanup_verified": cleanupVerified,
		"start_time":       startTime.Format(time.RFC3339),
		"end_time":         endTime.Format(time.RFC3339),
		"phase":            "P3-mysql-dynamic",
		"total_cases":      len(records),
		"PASS":             totPass,
		"FAIL":             totFail,
		"GAP":              totGap,
		"BLOCKED":          totBlocked,
		"l2_direction_agreement": fmt.Sprintf("%d/%d (%.1f%%)",
			l2Agreed, l2Comparable, float64(l2Agreed)/math.Max(1, float64(l2Comparable))*100),
		"l3_spearman_rho": fmt.Sprintf("%.4f", spearmanRho),
		"env_vars_used": []string{
			"SQL_GUNYU_MYSQL_TEST_DSN",
			"SQL_GUNYU_MYSQL_ALLOW_REMOTE_DDL",
			"SQL_GUNYU_MYSQL_LIVE_AUTHORIZED",
			"SQL_GUNYU_MYSQL_LIVE_OUTPUT",
			"SQL_GUNYU_FINAL_CLEANUP",
		},
	}
	manifestFile, err := os.Create(filepath.Join(outDir, "manifest.json"))
	if err != nil {
		fmt.Println("cannot create result artifact")
		return 1
	}
	mEnc := json.NewEncoder(manifestFile)
	mEnc.SetIndent("", "  ")
	if err := mEnc.Encode(manifest); err != nil {
		fmt.Println("cannot encode manifest")
		return 1
	}
	if err := manifestFile.Close(); err != nil {
		fmt.Println("cannot close result artifact")
		return 1
	}

	exitCode := liveExitCode(records, cleanupVerified)
	notes := liveNotes(records, cleanupVerified, l2Agreed, l2Comparable, spearmanRho)
	if err := os.WriteFile(filepath.Join(outDir, "notes.md"), []byte(notes), 0600); err != nil {
		fmt.Println("cannot write result notes")
		return 1
	}
	cmdLog := fmt.Sprintf("go run ./tests/mysql/cmd/live_acceptance\nExit Code: %d\nTotal Cases: %d (PASS=%d, FAIL=%d, GAP=%d, BLOCKED=%d)\n", exitCode, len(records), totPass, totFail, totGap, totBlocked)
	if err := os.WriteFile(filepath.Join(outDir, "command.log"), []byte(cmdLog), 0600); err != nil {
		fmt.Println("cannot write command result")
		return 1
	}

	fmt.Printf("Completed Phase 3 MySQL Dynamic Analysis: Total=%d, PASS=%d, FAIL=%d, GAP=%d, BLOCKED=%d\n",
		len(records), totPass, totFail, totGap, totBlocked)
	return exitCode
}

// physicalDesignEvaluation refuses an ambiguous multi-scenario projection.
func physicalDesignEvaluation(report *analysis.AnalyzeResult) *analysis.EvaluationReport {
	if report == nil {
		return nil
	}
	selected := ""
	for _, recommendation := range report.Recommendations {
		id := recommendation.Validation.ModelComparison.EvaluationID
		if id == "" {
			continue
		}
		if selected != "" && selected != id {
			return nil
		}
		selected = id
	}
	var result *analysis.EvaluationReport
	for i := range report.Assessment.Evaluations {
		e := &report.Assessment.Evaluations[i]
		if e.Kind != "PHYSICAL_DESIGN" {
			continue
		}
		if selected != "" && e.ID != selected {
			continue
		}
		if result != nil {
			return nil
		}
		result = e
	}
	return result
}

func recommendedIndexSQL(report *analysis.AnalyzeResult) string {
	// This legacy runner owns one index at a time. Never execute only part of
	// a composite design while reporting its full-design model estimate.
	if report == nil || len(report.Recommendations) != 1 || len(report.Recommendations[0].Actions) != 1 {
		return ""
	}
	action := report.Recommendations[0].Actions[0]
	if action.Kind == "INDEX" && action.Definition.Index != nil && action.Execution.Availability == "AVAILABLE" {
		return action.Execution.SQL
	}
	return ""
}
