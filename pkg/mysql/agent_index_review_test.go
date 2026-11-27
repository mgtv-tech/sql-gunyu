package mysql

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/mysqlfixture"
)

type reviewExplainAccess struct {
	table, alias, condition string
}

type reviewExplainBlock struct {
	accesses                                  []reviewExplainAccess
	attached, selectList, materialized        *reviewExplainBlock
	order, group, distinct, window, dependent bool
}

// reviewExplain describes a synthetic baseline with the same block structure
// and physical occurrences as the SQL. ALL scans are always a possible input;
// estimates here are illustrative and supply no desired what-if winner.
func reviewExplain(s indexmatrix.Scenario) []reviewExplainBlock {
	c := reviewExplainAccess{"customers", "c", "c.region = 'NORTH'"}
	o := reviewExplainAccess{"orders", "o", ""}
	i := reviewExplainAccess{"order_items", "i", ""}
	e := reviewExplainAccess{"events", "e", ""}
	as := func(accesses ...reviewExplainAccess) reviewExplainBlock {
		return reviewExplainBlock{accesses: accesses}
	}
	var root reviewExplainBlock
	switch s.Review.Group {
	case "J01", "J02", "J03", "J04", "J05", "J06", "J11", "J12":
		if s.ID != "J11-B" {
			op := "="
			if s.ID == "J12-B" {
				op = ">"
			}
			o.condition = "o.customer_id " + op + " c.id"
		}
		if s.Review.Group == "J01" {
			o.condition += " AND o.status = 'CANCELLED'"
		}
		if s.Review.Group == "J05" {
			o.condition += " AND o.status = 'PAID'"
		}
		if s.ID == "J04-A" {
			o.condition += " AND o.tenant_id = c.tenant_id"
		}
		root = as(c, o)
		if slices.Contains([]string{"J02", "J03", "J06"}, s.Review.Group) {
			i.condition = "i.order_id = o.id"
			if s.Review.Group == "J02" {
				i.condition += " AND i.sku_id = 42"
			}
			root.accesses = append(root.accesses, i)
		}
		if s.Review.Group == "J03" {
			e.condition = "e.event_type = 'purchase' AND e.tenant_id = c.tenant_id AND e.user_id = c.id"
			root.accesses = append(root.accesses, e)
		}
	case "J07":
		o.condition = "o.tenant_id = 1001 AND o.status = 'PAID'"
		c.condition = "c.id = o.customer_id"
		root = as(o, c)
		root.order = true
	case "J08", "J09":
		o.condition = "o.tenant_id = 1001"
		i.condition = "i.order_id = o.id"
		if s.Review.Group == "J08" {
			o.condition += " AND o.status = 'PAID'"
		} else {
			i.condition += " AND i.sku_id = 42"
			if s.Review.Alternate {
				i.condition += " AND i.quantity >= 3"
			}
		}
		root = as(o, i)
		root.order = s.Review.Group == "J08"
	case "J10":
		root = as(reviewExplainAccess{"events", "p", "p.event_type = 'purchase'"}, reviewExplainAccess{"events", "v", "v.occurred_at >= '2026-01-01' AND v.tenant_id = p.tenant_id AND v.user_id = p.user_id"})
	case "SQ01", "SQ02", "SQ03", "SQ04", "SQ06", "SQ08", "SQ09":
		c.condition = ""
		if slices.Contains([]string{"SQ01", "SQ06", "SQ08", "SQ09"}, s.Review.Group) {
			c.condition = "c.tenant_id = 1001"
		}
		root = as(c)
		sub := as(o)
		sub.dependent = true
		switch s.Review.Group {
		case "SQ01":
			sub.accesses[0].condition = "o.customer_id = c.id AND o.status = 'CANCELLED'"
		case "SQ02":
			e.condition = "e.user_id = c.id AND e.event_type = 'purchase'"
			sub = as(e)
			sub.dependent = true
		case "SQ03":
			sub.accesses[0].condition = "o.status = 'PAID'"
			sub.dependent = false
		case "SQ04":
			sub = as(e)
		case "SQ06", "SQ08":
			sub.accesses[0].condition = "o.customer_id = c.id"
			sub.order = s.Review.Group == "SQ08"
			sub.group = s.Review.Group == "SQ06"
			root.selectList = &sub
			root.order = s.Review.Group == "SQ06"
		case "SQ09":
			sub.accesses[0].condition = "o.customer_id = c.id AND o.tenant_id = c.tenant_id AND o.status = 'PAID'"
			i.condition = "i.order_id = o.id AND i.sku_id = 9001"
			deep := as(i)
			deep.dependent = true
			sub.attached = &deep
			root.order = true
		}
		if root.selectList == nil {
			root.attached = &sub
		}
	case "SQ12", "SQ13":
		root = as(reviewExplainAccess{"", "d", ""})
		sub := as(reviewExplainAccess{"orders", "orders", "tenant_id = 1001"})
		sub.order = s.Review.Group == "SQ12"
		sub.group = s.Review.Group == "SQ13"
		if s.Review.Group == "SQ12" {
			root.accesses[0].condition = "d.priority >= 90"
		} else {
			sub.accesses[0].condition = "status = 'PAID'"
		}
		root.materialized = &sub
	case "G01", "G02", "G03", "G08":
		root = as(reviewExplainAccess{"orders", "orders", "tenant_id = 1001"})
		root.group = s.Review.Group != "G03"
		root.distinct = s.Review.Group == "G03"
		root.order = s.Review.Group == "G08"
	case "G04":
		return []reviewExplainBlock{
			as(reviewExplainAccess{"orders", "orders", "status = 'PAID'"}),
			as(reviewExplainAccess{"orders", "orders", "status = 'PENDING'"}),
		}
	case "G06":
		root = as(reviewExplainAccess{"events", "events", "tenant_id = 1001 AND event_type = 'purchase'"})
		root.window, root.order = true, true
	case "P01", "P04", "P07", "P09", "P10", "P12":
		stmt, err := parser.ParseOneStmt(s.SQL)
		if err != nil {
			panic(err)
		}
		condition := strings.TrimSpace(s.SQL[strings.Index(s.SQL, "WHERE")+len("WHERE"):])
		if order := strings.Index(condition, "ORDER BY"); order >= 0 {
			condition = strings.TrimSpace(condition[:order])
		}
		if _, ok := parser.ConvertTiDBStmtToCustom(stmt).(*parser.SelectStmt); !ok {
			panic("expected SELECT")
		}
		table := s.Tables[0]
		root = as(reviewExplainAccess{table, table, condition})
		root.order = slices.Contains([]string{"P01", "P10", "P12"}, s.Review.Group)
	default:
		panic("missing planned synthetic EXPLAIN for " + s.ID)
	}
	return []reviewExplainBlock{root}
}

func expectIndexReviewExplain(t *testing.T, io *mysqlfixture.IO, s indexmatrix.Scenario, infos []*db.TableInfo, version string) {
	t.Helper()
	rows := map[string]int64{}
	for _, info := range infos {
		rows[info.Meta.Name] = info.Stats.TotalRows
	}
	var tabular []mysqlfixture.IndexMatrixExplainRow
	type object = map[string]any
	var id int
	var render func(reviewExplainBlock, string) object
	render = func(spec reviewExplainBlock, kind string) object {
		id++
		blockID := id
		block := object{"select_id": blockID, "cost_info": object{"query_cost": "1000.00"}}
		var accesses []object
		for _, a := range spec.accesses {
			count := rows[a.table]
			if a.table == "" {
				count = 100
			}
			access := object{"table_name": a.alias, "access_type": "ALL", "rows_examined_per_scan": count, "rows_produced_per_join": count, "filtered": "100.00"}
			if a.condition != "" {
				access["attached_condition"] = a.condition
				access["filtered"] = "10.00"
				access["rows_produced_per_join"] = count / 10
			}
			tabular = append(tabular, mysqlfixture.IndexMatrixExplainRow{ID: blockID, Type: kind, Alias: a.alias, Method: "ALL"})
			accesses = append(accesses, access)
		}
		if spec.materialized != nil {
			accesses[0]["table_name"] = "<derived" + fmt.Sprint(id+1) + ">"
			tabular[len(tabular)-1].Alias = accesses[0]["table_name"].(string)
			accesses[0]["materialized_from_subquery"] = object{"using_temporary_table": true, "dependent": false, "cacheable": true, "query_block": render(*spec.materialized, "DERIVED")}
		}
		body := object{}
		if len(accesses) == 1 {
			body["table"] = accesses[0]
		} else {
			loop := make([]object, len(accesses))
			for i, a := range accesses {
				loop[i] = object{"table": a}
			}
			body["nested_loop"] = loop
		}
		if spec.group {
			body = object{"grouping_operation": withReviewFilesort(body)}
		}
		if spec.distinct {
			body = object{"duplicates_removal": withReviewFilesort(body)}
		}
		if spec.window {
			body = object{"windowing": body}
		}
		if spec.order {
			body = object{"ordering_operation": withReviewFilesort(body)}
		}
		for k, v := range body {
			block[k] = v
		}
		for _, sub := range []struct {
			key   string
			block *reviewExplainBlock
		}{{"attached_subqueries", spec.attached}, {"select_list_subqueries", spec.selectList}} {
			if sub.block == nil {
				continue
			}
			name := "SUBQUERY"
			if sub.block.dependent {
				name = "DEPENDENT SUBQUERY"
			}
			block[sub.key] = []object{{"dependent": sub.block.dependent, "cacheable": !sub.block.dependent, "query_block": render(*sub.block, name)}}
		}
		return block
	}
	specs := reviewExplain(s)
	var root object
	if len(specs) == 1 {
		root = render(specs[0], "PRIMARY")
	} else {
		var union []object
		for j, spec := range specs {
			kind := "PRIMARY"
			if j > 0 {
				kind = "UNION"
			}
			union = append(union, object{"dependent": false, "cacheable": true, "query_block": render(spec, kind)})
		}
		root = object{"union_result": object{"using_temporary_table": s.Review.Alternate, "table_name": "<union1,2>", "access_type": "ALL", "query_specifications": union}}
	}
	mysqlfixture.ExpectIndexMatrixPlan(io, indexmatrix.Database, version, s.SQL, root, tabular)
}

func withReviewFilesort(body map[string]any) map[string]any {
	body["using_filesort"] = true
	return body
}

func checkAgentIndexReview(t *testing.T, s indexmatrix.Scenario, r *analysis.AnalyzeResult) {
	t.Helper()
	if len(r.Assessment.Evaluations) == 0 && len(r.Assessment.Candidates) == 0 {
		t.Error("normal Agent produced neither candidate disposition nor evaluation status")
	}
	if s.Review.Group == "P09" {
		found := slices.ContainsFunc(r.Issues, func(issue *analysis.Issue) bool {
			return issue != nil && (issue.Type == string(optimizer.IssueWhereCheckIndexValType) || issue.Code == string(optimizer.IssueWhereCheckIndexValType)) &&
				(issue.Column == "email" || slices.ContainsFunc(issue.Targets, func(t analysis.SQLTarget) bool { return slices.Contains(t.Columns, "email") }))
		})
		if found != s.Review.Alternate {
			t.Errorf("email type conversion diagnostic=%v want %v", found, s.Review.Alternate)
		}
	}
	type actionEvidence struct {
		c           analysis.CandidateReport
		a           analysis.ActionDefinition
		key         indexmatrix.Key
		virtualName string
	}
	actions := map[string]actionEvidence{}
	for _, c := range r.Assessment.Candidates {
		if c.Kind != "INDEX" && c.Kind != "COMPOSITE" {
			continue
		}
		if c.Disposition == "" || c.FinalDecision.ReasonCode == "" {
			t.Errorf("index candidate has no terminal decision: %+v", c)
		}
		for _, a := range c.Actions {
			if a.Index == nil {
				continue
			}
			table := reviewReportTable(r, a.Target)
			if table == "" || !slices.Contains(s.Tables, table) || a.Target.QueryBlockID == "" || a.Target.BindingStatus != "BOUND" {
				t.Errorf("index action lacks base-table/query-block provenance: %+v", a.Target)
			}
			key := indexmatrix.K(table, indexMatrixColumns(a.Index)...)
			// The cost model builds its virtual index from the ordered key.
			// The executable DDL can use a separately shortened name.
			index, err := db.CreateVirtualIndex(key.Table, key.Columns, nil, false)
			if err != nil {
				t.Errorf("cannot resolve virtual index for action %s (%s): %v", a.ID, key, err)
				continue
			}
			actions[a.ID] = actionEvidence{c, a, key, index.Name}
		}
	}
	evals := map[string]analysis.EvaluationReport{}
	unbound := map[string]bool{}
	var checkedHintRemoval bool
	for _, e := range r.Assessment.Evaluations {
		evals[e.ID] = e
		if e.Candidate == nil || e.Candidate.Plan == nil {
			continue
		}
		var removesHint bool
		if s.ID == "P12-B" {
			removesHint = checkIndexReviewHint(t, r, &e)
			checkedHintRemoval = checkedHintRemoval || removesHint
		}
		_, next := matrixCompareWithConstraints(t, &e, removesHint)
		if s.Review.Unsupported != "" || s.ID == "J11-B" {
			t.Errorf("unsupported case reports a quantified plan in %s", e.ID)
		}
		if s.ID == "P09-B" {
			for _, access := range next.Accesses {
				if reviewReportTable(r, access.Target) == "customers" && (access.Method == "ref" || access.Method == "eq_ref" || access.Method == "range") {
					t.Errorf("numeric coercion uses an unproven VARCHAR range in %s: %+v", e.ID, access)
				}
			}
		}
		for _, id := range e.Scenario.ActionIDs {
			a, ok := actions[id]
			if !ok {
				continue
			}
			used := indexReviewPlanAdopts(next, a.a.Target.TableID, a.virtualName)
			if !used && slices.Contains(e.Candidate.UsedActionIDs, id) {
				t.Errorf("evaluation %s claims adoption without an access for %s", e.ID, a.key)
			}
			if used && !unbound[id] && !slices.ContainsFunc(next.Accesses, func(access analysis.EstimatedAccess) bool {
				if !slices.Contains(access.UsedIndexes, a.virtualName) {
					return false
				}
				if s.Review.Group == "J10" {
					// Both aliases can access any physical index on events. The
					// access must carry its own identity even if the design was
					// suggested by the opposite side's predicates.
					alias, block, bound := reviewOccurrence(r, access.Target)
					return bound && access.Target.ReferenceID != "" && access.Target.TableID == a.a.Target.TableID &&
						block == a.a.Target.QueryBlockID && (alias == "p" || alias == "v")
				}
				return sameReviewOccurrence(r, access.Target, a.a.Target) || slices.ContainsFunc(a.c.Targets, func(target analysis.SQLTarget) bool {
					return sameReviewOccurrence(r, access.Target, target)
				})
			}) {
				unbound[id] = true
				t.Errorf("evaluation %s has no block-qualified adoption for %s on %+v; accesses=%+v", e.ID, a.key, a.a.Target, next.Accesses)
			}
		}
		if (s.ID == "SQ04-B" || s.Review.Group == "SQ02") && (next.Summary.OutputRows == nil || (*next.Summary.OutputRows == 0) != (s.ID == "SQ04-B")) {
			t.Errorf("evaluation %s applied incorrect NULL-aware membership semantics: %+v", e.ID, next.Summary)
		}
	}
	if s.ID == "P12-B" && !checkedHintRemoval {
		t.Error("expected an evaluated IGNORE INDEX removal counterfactual")
	}
	var recommendedSQ09Orders bool
	var checkedSQ09Benefit bool
	for _, rec := range r.Recommendations {
		for _, a := range rec.Actions {
			if a.Kind != "INDEX" || a.Definition.Index == nil {
				continue
			}
			ddl := a.Execution.SQL
			table := reviewReportTable(r, a.Target)
			if s.ID == "SQ09-A" && table == "customers" && reviewHasKey(a.Definition.Index, "tenant_id", "email") {
				t.Errorf("SQ09-A recommended the customer index without incremental benefit: %s", ddl)
			}
			if s.ID == "SQ09-B" && rec.Benefit.Status == "QUANTIFIED" && table == "orders" &&
				reviewHasKey(a.Definition.Index, "customer_id", "tenant_id", "status") {
				// The quantified benefit checks below require the linked candidate plan to adopt this action.
				recommendedSQ09Orders = true
			}
			parsed, err := parser.ParseOneStmt(ddl)
			if err != nil || a.Execution.Availability != "AVAILABLE" {
				t.Errorf("index DDL unavailable or unparseable: %q %v", ddl, err)
				continue
			}
			created, ok := parser.ConvertTiDBStmtToCustom(parsed).(*parser.CreateIndexStmt)
			if !ok || created.Table == nil || created.Table.Name.L != table || created.Table.Schema.L != indexmatrix.Database ||
				!slices.Equal(ddlKeys(created), indexMatrixColumns(a.Definition.Index)) {
				t.Errorf("DDL target disagrees with actual base table and ordered key: %q target=%+v", ddl, a.Target)
			}
			if s.ID == "J10-B" && reviewHasKey(a.Definition.Index, "tenant_id", "user_id", "occurred_at") ||
				s.ID == "SQ09-B" && table == "order_items" && (reviewHasKey(a.Definition.Index, "order_id", "sku_id") || reviewHasKey(a.Definition.Index, "sku_id", "order_id")) ||
				s.ID == "G01-A" && reviewHasKey(a.Definition.Index, "tenant_id", "customer_id") {
				t.Errorf("duplicate recommendation for known existing physical index: %s", ddl)
			}
			if s.Review.Unsupported != "" && rec.Benefit.Status == "QUANTIFIED" {
				t.Errorf("unsupported %s published quantified recommendation %s", s.Review.Unsupported, rec.ID)
			}
			if rec.Benefit.Status == "QUANTIFIED" {
				linked := false
				for _, benefit := range rec.Benefit.Assessments {
					if !slices.Contains(benefit.ActionIDs, a.ID) {
						continue
					}
					linked = true
					e, ok := evals[benefit.EvaluationID]
					if !ok || e.Comparison == nil || e.Candidate == nil || e.Candidate.Plan == nil {
						t.Errorf("benefit %s has no compared plan: %+v", rec.ID, benefit)
						continue
					}
					candidate, ok := actions[a.ID]
					if !ok || !slices.Contains(e.Scenario.ActionIDs, a.ID) ||
						candidate.a.Target.TableID != a.Target.TableID || !slices.Equal(candidate.key.Columns, indexMatrixColumns(a.Definition.Index)) {
						t.Errorf("recommendation %s index action %s does not match its evaluated action in %s", rec.ID, a.ID, e.ID)
						continue
					}
					if s.Review.Group == "SQ09" && table == "orders" &&
						reviewHasKey(a.Definition.Index, "customer_id", "tenant_id", "status") {
						checkedSQ09Benefit = true
						if e.Baseline == nil || e.Baseline.Plan == nil || !sq09PrefixBenefit(s.ID, e.Baseline.Plan, e.Candidate.Plan) {
							t.Errorf("%s expected two bound probes and lower LIMIT work in the recommended evaluation", s.ID)
						}
					}
					if !indexReviewPlanAdopts(e.Candidate.Plan, a.Target.TableID, candidate.virtualName) ||
						len(e.Candidate.UsedActionIDs) > 0 && !slices.Contains(e.Candidate.UsedActionIDs, a.ID) {
						t.Errorf("recommendation %s attributes a benefit to non-adopted %s in %s", rec.ID, ddl, e.ID)
					}
				}
				if !linked {
					t.Errorf("quantified recommendation %s has no benefit assessment for index action %s", rec.ID, a.ID)
				}
			}
		}
	}
	if s.Review.Group == "SQ09" && !checkedSQ09Benefit {
		t.Error("missing quantified SQ09 comparison linked to the orders action")
	}
	if s.ID == "SQ09-B" && !recommendedSQ09Orders {
		t.Error("missing quantified recommendation for orders(customer_id, tenant_id, status)")
	}
	if s.Review.Unsupported != "" || s.ID == "J11-B" {
		want := s.Review.Unsupported
		if s.ID == "J11-B" {
			want = "cartesian JOIN"
		}
		if !slices.ContainsFunc(r.Assessment.Evaluations, func(e analysis.EvaluationReport) bool {
			if e.Status != "NOT_EVALUABLE" {
				return false
			}
			if strings.Contains(e.Decision.ReasonCode, "UNSUPPORTED") || e.Decision.ReasonCode == "NOT_EVALUABLE_SQL" {
				return true
			}
			return false
		}) {
			t.Errorf("missing explicit unsupported recommendation evaluation for %q", want)
		}
		return
	}
	var expected []indexmatrix.Key
	switch s.Review.Group {
	case "J01":
		expected = []indexmatrix.Key{indexmatrix.K("customers", "region")}
	case "J09":
		expected = []indexmatrix.Key{indexmatrix.K("order_items", "order_id", "sku_id")}
		if s.Review.Alternate {
			expected[0] = indexmatrix.K("order_items", "order_id", "sku_id", "quantity")
		}
	case "J10":
		var wantActions []string
		wantIndexes := map[string]string{"v": "existing_event_probe"}
		for i, key := range s.Keys {
			alias := []string{"p", "v"}[i]
			var count int
			for _, a := range actions {
				if a.key.Table != key.Table || !slices.Equal(a.key.Columns, key.Columns) {
					continue
				}
				count++
				wantActions = append(wantActions, a.a.ID)
				wantIndexes[alias] = a.virtualName
				if got, block, bound := reviewOccurrence(r, a.a.Target); !bound || got != alias || block != "1" {
					t.Errorf("candidate %s target alias=%q block=%q, want %s in block 1", key, got, block, alias)
				}
				e := independentMatrixEvaluation(r, &a.c, a.a.ID)
				if e == nil || e.Candidate == nil || e.Candidate.Plan == nil {
					t.Errorf("candidate %s has no independent whole-query plan", key)
				}
			}
			want := 1
			if s.Review.Alternate && i == 1 {
				want = 0
			}
			if count != want {
				t.Errorf("found %d actions for %s on %s, want %d", count, key, alias, want)
			}
		}
		if len(wantIndexes) == 2 {
			checkJ10RecommendedDesign(t, r, evals, wantActions, wantIndexes)
		}
	case "SQ01", "SQ02", "SQ03", "SQ06", "SQ09", "P07":
		expected = append(expected, s.Keys[0])
		if s.ID == "SQ09-A" {
			expected = append(expected, s.Keys[1])
		}
	case "SQ08":
		expected = []indexmatrix.Key{indexmatrix.K("orders", "customer_id", "created_at")}
	case "P01":
		expected = s.Keys
		want := s.Keys[0]
		if s.Review.Alternate {
			want = s.Keys[1]
		}
		var recommended []indexmatrix.Key
		for _, rec := range r.Recommendations {
			for _, action := range rec.Actions {
				if action.Kind == "INDEX" && action.Definition.Index != nil {
					recommended = append(recommended, indexmatrix.K(reviewReportTable(r, action.Target), indexMatrixColumns(action.Definition.Index)...))
				}
			}
		}
		if len(recommended) != 1 || recommended[0].Table != want.Table || !slices.Equal(recommended[0].Columns, want.Columns) {
			t.Errorf("Top-N recommendation=%v, want %s", recommended, want)
		}
	case "G03", "G04":
		expected = []indexmatrix.Key{s.Keys[1]}
	}
	for _, key := range expected {
		var evidence []actionEvidence
		for _, a := range actions {
			if a.key.Table == key.Table && slicesContainsPrefix(a.key.Columns, key.Columns) {
				evidence = append(evidence, a)
			}
		}
		if len(evidence) == 0 {
			t.Errorf("normal Agent candidate generation did not retain %s", key)
			continue
		}
		if !slices.ContainsFunc(evidence, func(a actionEvidence) bool {
			return independentMatrixEvaluation(r, &a.c, a.a.ID) != nil
		}) {
			t.Errorf("candidate %s has no independently linked whole-query evaluation", key)
		}
	}
}

func checkJ10RecommendedDesign(t *testing.T, r *analysis.AnalyzeResult, evals map[string]analysis.EvaluationReport, actions []string, indexes map[string]string) {
	t.Helper()
	slices.Sort(actions)
	for _, rec := range r.Recommendations {
		var offered []string
		for _, action := range rec.Actions {
			if action.Definition.Index != nil {
				offered = append(offered, action.ID)
			}
		}
		slices.Sort(offered)
		if !slices.Equal(offered, actions) {
			continue
		}
		for _, benefit := range rec.Benefit.Assessments {
			e := evals[benefit.EvaluationID]
			applied := slices.Clone(e.Scenario.ActionIDs)
			slices.Sort(applied)
			if !slices.Equal(applied, actions) || e.Baseline == nil || e.Baseline.Plan == nil || e.Candidate == nil || e.Candidate.Plan == nil {
				continue
			}
			if e.Candidate.Plan.Summary.TotalCost >= e.Baseline.Plan.Summary.TotalCost {
				t.Errorf("recommended J10 design does not reduce whole-query cost: %s", e.ID)
			}
			for _, alias := range []string{"p", "v"} {
				index := indexes[alias]
				if !slices.ContainsFunc(e.Candidate.Plan.Accesses, func(access analysis.EstimatedAccess) bool {
					got, block, bound := reviewOccurrence(r, access.Target)
					return bound && access.Target.ReferenceID != "" && got == alias && block == "1" && access.Method == "ref" && slices.Contains(access.UsedIndexes, index)
				}) {
					t.Errorf("J10 design has no reference access on %s using %s: %s", alias, index, e.ID)
				}
			}
			return
		}
	}
	t.Error("missing recommendation linked to the exact J10 index design")
}

func reviewReportTable(r *analysis.AnalyzeResult, target analysis.SQLTarget) string {
	for _, t := range r.Tables {
		if target.TableID == t.ID && t.Identity.Schema == indexmatrix.Database {
			return t.Identity.Name
		}
	}
	return ""
}

func sq09PrefixBenefit(scenarioID string, before, after *analysis.EstimatedPlan) bool {
	if after.Summary.RootOperator != "LIMIT" ||
		publicHasOperator(after.Root, "SORT") || before.Summary.RowsExamined == nil ||
		after.Summary.RowsExamined == nil || after.Summary.OutputRows == nil ||
		*after.Summary.OutputRows != 50 || *after.Summary.RowsExamined >= *before.Summary.RowsExamined {
		return false
	}
	uses := func(block, index string) bool {
		return slices.ContainsFunc(after.Accesses, func(access analysis.EstimatedAccess) bool {
			return access.Target.QueryBlockID == block && access.RowScope == "PER_INVOCATION" &&
				slices.Contains(access.UsedIndexes, index)
		})
	}
	if !uses("2", "idx_orders_customer_id_tenant_id_status") {
		return false
	}
	if scenarioID == "SQ09-B" {
		return uses("3", "existing_item_order_sku")
	}
	return uses("3", "idx_order_items_order_id_sku_id") || uses("3", "idx_order_items_sku_id_order_id")
}

func indexReviewPlanAdopts(p *analysis.EstimatedPlan, tableID, virtualName string) bool {
	return slices.ContainsFunc(p.Accesses, func(access analysis.EstimatedAccess) bool {
		return access.Target.TableID == tableID && slices.Contains(access.UsedIndexes, virtualName)
	})
}

func sameReviewOccurrence(r *analysis.AnalyzeResult, access, target analysis.SQLTarget) bool {
	if access.TableID != target.TableID || access.ReferenceID == "" {
		return false
	}
	accessAlias, accessBlock, accessBound := reviewOccurrence(r, access)
	targetAlias, targetBlock, targetBound := reviewOccurrence(r, target)
	return accessBound && targetBound && accessAlias == targetAlias && accessBlock == targetBlock
}

func reviewOccurrence(r *analysis.AnalyzeResult, target analysis.SQLTarget) (alias, block string, bound bool) {
	if target.BindingStatus != "BOUND" || target.TableID == "" || target.QueryBlockID == "" || target.QueryBlockID == "0" {
		return "", "", false
	}
	if target.ReferenceID == "" {
		return target.Alias, target.QueryBlockID, true
	}
	for _, table := range r.Tables {
		if table.ID != target.TableID {
			continue
		}
		for _, ref := range table.References {
			if ref.ID == target.ReferenceID && ref.QueryBlockID == target.QueryBlockID &&
				(target.Alias == "" || target.Alias == ref.Alias) {
				return ref.Alias, ref.QueryBlockID, true
			}
		}
	}
	return "", "", false
}

func TestIndexReviewOccurrenceResolvesAliasAndChecksBlock(t *testing.T) {
	refs := []analysis.TableReference{
		{ID: "outer", Alias: "o", QueryBlockID: "1"},
		{ID: "inner", Alias: "o", QueryBlockID: "2"},
		{ID: "unknown", Alias: "o", QueryBlockID: "0"},
		{ID: "other", Alias: "p", QueryBlockID: "1"},
	}
	r := &analysis.AnalyzeResult{Tables: []analysis.TableSnapshot{{ID: "orders", References: refs}}}
	target := analysis.SQLTarget{TableID: "orders", Alias: "o", QueryBlockID: "1", BindingStatus: "BOUND"}
	for _, tc := range []struct {
		name, reference, block string
		match                  bool
	}{
		{name: "alias from reference", reference: "outer", block: "1", match: true},
		{name: "same alias in another block", reference: "inner", block: "2"},
		{name: "reference disagrees with target", reference: "inner", block: "1"},
		{name: "unassigned block", reference: "unknown", block: "0"},
		{name: "different alias in same block", reference: "other", block: "1"},
		{name: "missing reference", reference: "absent", block: "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			access := analysis.SQLTarget{TableID: "orders", ReferenceID: tc.reference, QueryBlockID: tc.block, BindingStatus: "BOUND"}
			if got := sameReviewOccurrence(r, access, target); got != tc.match {
				t.Errorf("same occurrence = %v, want %v", got, tc.match)
			}
		})
	}
}

func checkIndexReviewHint(t *testing.T, r *analysis.AnalyzeResult, e *analysis.EvaluationReport) bool {
	t.Helper()
	const ignored = "idx_tenant_status_created"
	if e.Baseline == nil || e.Baseline.Plan == nil {
		t.Fatalf("evaluation %s lacks the baseline with IGNORE INDEX", e.ID)
	}
	usesIgnored := func(p *analysis.EstimatedPlan) bool {
		return slices.ContainsFunc(p.Accesses, func(access analysis.EstimatedAccess) bool {
			return reviewReportTable(r, access.Target) == "orders" && slices.Contains(access.UsedIndexes, ignored)
		})
	}
	baselineConstraints := e.Baseline.Context.ConstraintIdentity
	if baselineConstraints == "" || usesIgnored(e.Baseline.Plan) {
		t.Errorf("evaluation %s baseline did not honor IGNORE INDEX (%s): constraint=%q accesses=%+v",
			e.ID, ignored, baselineConstraints, e.Baseline.Plan.Accesses)
	}
	candidateConstraints := e.Candidate.Context.ConstraintIdentity
	recordsRemoval := slices.ContainsFunc(e.Scenario.Changes, func(change analysis.ScenarioChange) bool {
		return change.Kind == "REMOVE_INDEX_HINT" && slices.Contains(e.Scenario.ActionIDs, change.ActionID)
	})
	if baselineConstraints == candidateConstraints {
		if recordsRemoval || usesIgnored(e.Candidate.Plan) {
			t.Errorf("evaluation %s retaining IGNORE INDEX (%s) reported a removal or used the ignored index", e.ID, ignored)
		}
		return false
	}
	if baselineConstraints == "" || candidateConstraints != "" {
		t.Errorf("evaluation %s must remove exactly the single IGNORE INDEX constraint: %q -> %q", e.ID, baselineConstraints, candidateConstraints)
		return false
	}
	if !recordsRemoval {
		// The legacy projection exposes the changed constraint fingerprint,
		// while leaving the exact action set explicitly unrecorded.
		partialRemoval := e.Status == "PARTIAL" && len(e.Scenario.ActionIDs) == 0 && len(e.Scenario.Changes) == 0 &&
			slices.ContainsFunc(e.Limitations, func(notice analysis.Notice) bool { return notice.Code == "SCENARIO_ACTIONS_NOT_RECORDED" }) &&
			slices.ContainsFunc(r.Issues, func(issue *analysis.Issue) bool {
				return issue != nil && issue.Code == string(optimizer.IssueBadIgnoreIndex)
			})
		quantified := slices.ContainsFunc(r.Recommendations, func(rec analysis.Recommendation) bool {
			return rec.Benefit.Status == "QUANTIFIED" && slices.ContainsFunc(rec.Benefit.Assessments, func(benefit analysis.BenefitAssessment) bool {
				return benefit.EvaluationID == e.ID
			})
		})
		if !partialRemoval || quantified {
			t.Errorf("evaluation %s changed IGNORE INDEX without a recorded removal action or a partial, unquantified removal comparison", e.ID)
			return false
		}
	}
	if !usesIgnored(e.Candidate.Plan) {
		t.Errorf("evaluation %s removing IGNORE INDEX did not use the newly available index %s", e.ID, ignored)
	}
	return true
}

func reviewHasKey(def *analysis.IndexDefinition, cols ...string) bool {
	return slices.Equal(indexMatrixColumns(def), cols)
}

func slicesContainsPrefix(values, prefix []string) bool {
	return len(values) >= len(prefix) && slices.Equal(values[:len(prefix)], prefix)
}

func checkAgentReviewPairs(t *testing.T, reports map[string]*analysis.AnalyzeResult) {
	t.Helper()
	for _, test := range []struct{ group, table string }{{"J01", "orders"}, {"SQ01", "orders"}, {"P01", "orders"}, {"P07", "events"}} {
		a, b := reports[test.group+"-A"], reports[test.group+"-B"]
		if a == nil || b == nil {
			continue
		}
		t.Run(test.group+"-persistent-key-shape", func(t *testing.T) {
			shapes := func(r *analysis.AnalyzeResult) []string {
				var keys []string
				for _, c := range r.Assessment.Candidates {
					for _, action := range c.Actions {
						if action.Index != nil && reviewReportTable(r, action.Target) == test.table {
							keys = append(keys, strings.Join(indexMatrixColumns(action.Index), ","))
						}
					}
				}
				slices.Sort(keys)
				return slices.Compact(keys)
			}
			x, y := shapes(a), shapes(b)
			if !slices.Equal(x, y) {
				t.Errorf("persistent %s keys depended on the review frequency/literal: A=%v B=%v", test.table, x, y)
			}
		})
	}
}
