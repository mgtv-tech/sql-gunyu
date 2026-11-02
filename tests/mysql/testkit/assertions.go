package testkit

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var identifier = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*$`)
var sqlFunction = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)
var issueFields = map[string]bool{"rule": true, "code": true, "source": true, "category": true, "severity": true, "database": true, "table": true, "alias": true, "query_block": true, "clause": true, "columns": true, "title": true, "description": true, "message_id": true}
var selectorFields = map[string]bool{"rule": true, "code": true, "database": true, "table": true, "alias": true, "query_block": true, "clause": true, "message_id": true}
var proposalFields = map[string]bool{"kind": true, "rule": true, "disposition": true, "reason": true, "targets": true, "issue_codes": true, "columns": true, "availability": true, "action_kinds": true, "model_cost_decreased": true, "same_output_rows": true, "same_cost_space": true, "candidate_index_used": true}

// Wire paths are deliberately bounded until a concrete case needs more fields.
var wireFields = map[string]bool{
	"/tables/0/statistics/columns/0/name":                            true,
	"/tables/0/statistics/columns/0/estimated_distinct_values/value": true,
	"/tables/0/statistics/columns/0/histogram_status":                true,
	"/recommendations": true, "/assessment/candidates": true,
	"/summary/recommendation_count": true, "/diagnostics": true,
	"/assessment/evaluations/0/status":               true,
	"/execution/stages/5/status":                     true,
	"/assessment/evaluations/0/decision/reason_code": true,
	"/tables/0/identity/schema":                      true, "/tables/1/identity/schema": true,
	"/tables/1/identity/name": true, "/tables/2": true,
	"/tables/0/structure/status":         true,
	"/context/recording/requested_level": true,
	"/context/recording/effective_level": true,
	"/schema_version":                    true, "/context/database": true, "/context/language": true,
	"/context/mode": true, "/context/engine_version": true,
	"/summary/status": true, "/summary/issue_count": true,
	"/assessment/native_plan": true, "/assessment/native_plan/provider": true,
	"/assessment/native_plan/summary/total_cost": true,
	"/tables/0/identity/name":                    true, "/tables/0/statistics/status": true,
	"/tables/0/statistics/estimated_rows/value": true,
	"/tables/0/structure/indexes/0/name":        true,
	"/tables/0/structure/indexes/1/name":        true,
}

// Validate rejects unsupported contracts rather than silently weakening them.
func Validate(s Scenario) error {
	if s.SchemaVersion != 1 || !identifier.MatchString(s.ID) || strings.TrimSpace(s.Description) == "" || strings.TrimSpace(s.Input.SQL) == "" || len(s.Tags) == 0 {
		return fmt.Errorf("invalid scenario identity or input")
	}
	if (s.Provenance.Kind != "synthetic" && s.Provenance.Kind != "historical") || s.Provenance.Rationale == "" {
		return fmt.Errorf("spike requires reviewed provenance")
	}
	if s.Provenance.Kind == "historical" && (s.Input.Execution != "live" || len(s.RetainedLiveContract) == 0) {
		return fmt.Errorf("historical case requires retained live evidence")
	}
	if s.Input.Execution == "live" {
		if s.Provenance.Kind != "historical" || s.Provenance.LegacyID == "" || len(s.Expectations) != 0 {
			return fmt.Errorf("live assets require historical identity and must not claim offline runs")
		}
		if s.Input.Version == "" || s.Input.Database == "" || s.Input.CatalogRef != "" || s.Input.StatisticsRef != "" || s.Input.VariantRef != "" || len(s.Input.Relations) != 0 || len(s.Input.Explain) != 0 || s.Input.Fault != "" || len(s.Input.ForbiddenFunctions) != 0 {
			return fmt.Errorf("live assets require a server identity and forbid offline evidence")
		}
		var contract LiveContract
		if err := Decode(s.RetainedLiveContract, &contract); err != nil {
			return fmt.Errorf("invalid retained live contract: %w", err)
		}
		if contract.ExpectedRules == nil || contract.UnexpectedRules == nil || contract.HistoricalVerdict == "" {
			return fmt.Errorf("incomplete retained live contract")
		}
		switch {
		case strings.HasPrefix(s.Provenance.LegacyID, "P3-RULE-"):
			if len(s.Tags) < 2 || s.Tags[1] == "" {
				return fmt.Errorf("live rule identity is missing")
			}
		case strings.HasPrefix(s.Provenance.LegacyID, "P3-IDX-"):
			if contract.ExpectedTable == "" || contract.ExpectedColumns == nil {
				return fmt.Errorf("live index contract is incomplete")
			}
		default:
			return fmt.Errorf("unknown live contract identity")
		}
		return nil
	}
	if len(s.RetainedLiveContract) != 0 {
		return fmt.Errorf("offline cases cannot own live-only contracts")
	}
	if len(s.Expectations) == 0 {
		return fmt.Errorf("empty expectations")
	}
	switch s.Input.Fault {
	case "", "use_permission", "use_canceled", "use_deadline", "explain_permission", "explain_canceled", "explain_deadline", "explain_malformed", "metadata_permission":
	default:
		return fmt.Errorf("unknown fault %q", s.Input.Fault)
	}
	switch s.Input.Execution {
	case "", "metadata", "preflight", "session_only", "no_explain", "base_only", "base_native", "live":
	default:
		return fmt.Errorf("unknown execution %q", s.Input.Execution)
	}
	if s.Input.Execution == "metadata" && len(s.Expectations["static"]) > 0 {
		return fmt.Errorf("metadata execution cannot be static")
	}
	seenFunction := map[string]bool{}
	for _, name := range s.Input.ForbiddenFunctions {
		if !sqlFunction.MatchString(name) || seenFunction[name] {
			return fmt.Errorf("invalid or duplicate forbidden function %q", name)
		}
		seenFunction[name] = true
	}
	if len(s.Input.ForbiddenFunctions) > 0 && len(s.Expectations["static"]) == 0 {
		return fmt.Errorf("forbidden functions require static expectations")
	}
	for suite, runs := range s.Expectations {
		if s.Input.Fault != "" && (suite == "static" || s.Input.Execution != "") {
			return fmt.Errorf("fault requires a connected Dynamic or Analyze run")
		}
		if suite != "static" && suite != "dynamic" && suite != "analyze" {
			return fmt.Errorf("unknown suite %q", suite)
		}
		if len(runs) == 0 {
			return fmt.Errorf("empty runs")
		}
		if err := validateSuiteEvidence(suite, s.Input); err != nil {
			return err
		}
		if suite != "analyze" && strings.HasPrefix(s.Input.Fault, "use_") {
			return fmt.Errorf("session faults require Analyze")
		}
		ids := map[string]bool{}
		for _, run := range runs {
			if suite != "analyze" && (run.AgentDatabase != nil || len(run.RequestDatabases) > 0 || len(run.AgentRules) > 0 || run.DiagnosticDetails || run.OptimizationTrace || run.ExecutableRewrites) {
				return fmt.Errorf("public request options require Analyze")
			}
			if !identifier.MatchString(run.ID) || ids[run.ID] {
				return fmt.Errorf("invalid or duplicate run %q", run.ID)
			}
			ids[run.ID] = true
			if suite != "analyze" && run.AgentLanguage != "" {
				return fmt.Errorf("agent_language requires Analyze")
			}
			if s.Input.Execution == "metadata" && len(run.Rules) != 1 {
				return fmt.Errorf("metadata execution requires exactly one rule family selector")
			}
			if len(run.Assertions) == 0 {
				return fmt.Errorf("empty assertions")
			}
			assertions := map[string]bool{}
			errors := 0
			for _, a := range run.Assertions {
				if !identifier.MatchString(a.ID) || assertions[a.ID] {
					return fmt.Errorf("invalid or duplicate assertion %q", a.ID)
				}
				assertions[a.ID] = true
				if err := validateAssertion(a); err != nil {
					return fmt.Errorf("%s/%s: %w", run.ID, a.ID, err)
				}
				if a.Kind == "error" {
					errors++
				}
				if suite != "analyze" && (a.Kind == "report" || a.Kind == "candidate" || a.Kind == "recommendation" || a.Kind == "table") {
					return fmt.Errorf("wire assertions require Analyze")
				}
			}
			if errors != 1 {
				return fmt.Errorf("each run requires exactly one explicit error assertion")
			}
		}
	}
	return nil
}

func validateSuiteEvidence(suite string, input Input) error {
	if input.Execution == "preflight" || input.Execution == "session_only" {
		if suite != "analyze" || input.Version != "8.0.45" || input.CatalogRef != "" || len(input.Explain) != 0 || input.Fault != "" {
			return fmt.Errorf("request-only execution requires Analyze and forbids evidence/faults")
		}
		return nil
	}
	if suite == "static" {
		if input.Execution != "" {
			return fmt.Errorf("static execution cannot use %q", input.Execution)
		}
		return nil
	}
	if input.Execution == "metadata" {
		if suite != "dynamic" || input.CatalogRef == "" || len(input.Explain) != 0 || input.Fault != "" {
			return fmt.Errorf("metadata execution requires a dynamic catalog and forbids EXPLAIN or session faults")
		}
		return nil
	}
	if input.Execution == "no_explain" || input.Execution == "base_only" {
		if input.CatalogRef == "" || len(input.Explain) != 0 || input.Fault != "" {
			return fmt.Errorf("no_explain requires catalog and forbids native evidence/faults")
		}
		return nil
	}
	if input.CatalogRef == "" || len(input.Explain) == 0 || string(input.Explain) == "null" {
		return fmt.Errorf("connected suites require catalog and explicit synthetic EXPLAIN evidence")
	}
	return nil
}

func validateSelector(s map[string]string) error {
	if len(s) == 0 {
		return fmt.Errorf("empty selector")
	}
	for k, v := range s {
		if !selectorFields[k] || v == "" {
			return fmt.Errorf("invalid selector %q", k)
		}
	}
	if s["rule"] == "" && s["code"] == "" && s["message_id"] == "" {
		return fmt.Errorf("selector lacks diagnostic identity")
	}
	return nil
}

func validateAssertion(a Assertion) error {
	switch a.Kind {
	case "table":
		if len(a.Select) != 2 || a.Select["database"] == "" || a.Select["table"] == "" || a.Count == nil || a.Exact != nil || a.Error != nil {
			return fmt.Errorf("table requires database/table selector and count")
		}
	case "candidate", "recommendation":
		if len(a.Select) == 0 || a.Select["kind"] == "" || a.Count == nil || a.Exact != nil || a.Error != nil {
			return fmt.Errorf("proposal requires kind selector and count only")
		}
		switch a.Select["kind"] {
		case "INDEX", "REWRITE", "OPERATIONAL", "COMPOSITE":
		default:
			return fmt.Errorf("unknown proposal kind")
		}
		for k, v := range a.Select {
			if (k != "kind" && (a.Kind != "candidate" || (k != "rule" && k != "disposition"))) || v == "" {
				return fmt.Errorf("invalid proposal selector %q", k)
			}
		}
	case "issue":
		if err := validateSelector(a.Select); err != nil {
			return err
		}
		if a.Count == nil || a.Exact != nil || a.Error != nil {
			return fmt.Errorf("issue requires count and forbids exact/error")
		}
	case "collection":
		if a.Exact == nil || a.Count != nil || a.Select != nil || a.Fields != nil || a.Error != nil {
			return fmt.Errorf("collection requires exact and no other operators")
		}
		for _, s := range a.Exact {
			if err := validateSelector(s); err != nil {
				return err
			}
		}
	case "report":
		if len(a.Fields) == 0 || a.Count != nil || a.Select != nil || a.Exact != nil || a.Error != nil {
			return fmt.Errorf("report requires only fields")
		}
	case "error":
		if a.Error == nil || a.Count != nil || a.Select != nil || a.Exact != nil || a.Fields != nil {
			return fmt.Errorf("error requires only an error code")
		}
		switch *a.Error {
		case "none", "parse", "database.invalid", "database.required", "database_switch.permission", "database_switch.canceled", "database_switch.deadline", "explain.permission", "explain.canceled", "explain.deadline", "explain.malformed":
		default:
			return fmt.Errorf("unknown error code %q", *a.Error)
		}
	case "io":
		if a.Count == nil || a.Select != nil || a.Exact != nil || a.Fields != nil || a.Error != nil {
			return fmt.Errorf("io requires only count")
		}
	default:
		return fmt.Errorf("unsupported assertion kind %q", a.Kind)
	}
	if a.Count != nil {
		c := a.Count
		if (c.Eq == nil) == (c.GTE == nil) {
			return fmt.Errorf("count requires exactly one operator")
		}
		n := 0
		if c.Eq != nil {
			n = *c.Eq
		} else {
			n = *c.GTE
		}
		if n < 0 || (c.GTE != nil && n == 0) {
			return fmt.Errorf("invalid/vacuous count")
		}
		if len(a.Fields) > 0 && n == 0 {
			return fmt.Errorf("absence cannot check fields")
		}
	}
	for name, p := range a.Fields {
		if a.Kind == "report" {
			if !wireFields[name] {
				return fmt.Errorf("unknown public field %q", name)
			}
		} else if a.Kind == "table" {
			if name != "aliases" && name != "statistics_status" && name != "structure_status" && name != "estimated_rows" {
				return fmt.Errorf("unknown table field %q", name)
			}
		} else if a.Kind == "candidate" || a.Kind == "recommendation" {
			if !proposalFields[name] || (a.Kind == "candidate" && (name == "availability" || name == "action_kinds" || name == "model_cost_decreased" || name == "same_output_rows" || name == "same_cost_space" || name == "candidate_index_used")) || (a.Kind == "recommendation" && (name == "rule" || name == "disposition" || name == "reason")) {
				return fmt.Errorf("unknown proposal field %q", name)
			}
		} else if !issueFields[name] {
			return fmt.Errorf("unknown issue field %q", name)
		}
		if p.Eq == nil && p.Contains == nil && p.NotContains == nil && p.Present == nil {
			return fmt.Errorf("empty field predicate")
		}
		if p.Present != nil && (p.Eq != nil || p.Contains != nil || p.NotContains != nil) {
			return fmt.Errorf("presence cannot mix with value predicates")
		}
		if p.Eq != nil && (p.Contains != nil || p.NotContains != nil) {
			return fmt.Errorf("equality cannot mix with text predicates")
		}
		if p.Contains != nil && *p.Contains == "" || p.NotContains != nil && *p.NotContains == "" {
			return fmt.Errorf("empty text predicate")
		}
		if p.Contains != nil && p.NotContains != nil && strings.Contains(*p.Contains, *p.NotContains) {
			return fmt.Errorf("contradictory text predicates")
		}
	}
	return nil
}

func matches(issue map[string]any, selector map[string]string) bool {
	for k, v := range selector {
		if fmt.Sprint(issue[k]) != v {
			return false
		}
	}
	return true
}

// Check executes validated assertions and includes stable identities in errors.
func Check(s Scenario, suite string, run Run, got Observation) error {
	if s.Input.Execution == "live" || len(run.Assertions) == 0 {
		return fmt.Errorf("case=%s suite=%s: no offline acceptance assertions", s.ID, suite)
	}
	for _, a := range run.Assertions {
		if err := checkAssertion(a, got); err != nil {
			return fmt.Errorf("case=%s run=%s assertion=%s suite=%s input=%s catalog=%s statistics=%s variant=%s SQL=%q: %w", s.ID, run.ID, a.ID, suite, s.Path, s.Input.CatalogRef, s.Input.StatisticsRef, s.Input.VariantRef, s.Input.SQL, err)
		}
	}
	return nil
}

func checkAssertion(a Assertion, got Observation) error {
	if err := validateAssertion(a); err != nil {
		return err
	}
	switch a.Kind {
	case "error":
		if got.Error != *a.Error {
			return fmt.Errorf("error: got %q, want %q", got.Error, *a.Error)
		}
	case "io":
		return checkCount(*a.Count, got.Calls)
	case "issue", "candidate", "recommendation", "table":
		var selected []map[string]any
		items := got.Issues
		if a.Kind == "candidate" {
			items = got.Candidates
		} else if a.Kind == "recommendation" {
			items = got.Recommendations
		} else if a.Kind == "table" {
			items = got.Tables
		}
		for _, i := range items {
			if matches(i, a.Select) {
				selected = append(selected, i)
			}
		}
		if err := checkCount(*a.Count, len(selected)); err != nil {
			return fmt.Errorf("selector=%v: %w; items=%v", a.Select, err, items)
		}
		for _, i := range selected {
			if err := checkFields(a.Fields, func(k string) (any, bool) { v, ok := i[k]; return v, ok }); err != nil {
				return err
			}
		}
	case "collection":
		if len(a.Exact) != len(got.Issues) {
			return fmt.Errorf("collection size: got %d, want %d", len(got.Issues), len(a.Exact))
		}
		// Augmenting paths avoid greedy matching errors for overlapping selectors.
		assigned := make([]int, len(got.Issues))
		for i := range assigned {
			assigned[i] = -1
		}
		var assign func(int, []bool) bool
		assign = func(e int, seen []bool) bool {
			for i, v := range got.Issues {
				if !seen[i] && matches(v, a.Exact[e]) {
					seen[i] = true
					if assigned[i] < 0 || assign(assigned[i], seen) {
						assigned[i] = e
						return true
					}
				}
			}
			return false
		}
		for e := range a.Exact {
			if !assign(e, make([]bool, len(got.Issues))) {
				return fmt.Errorf("no one-to-one match for %v; issues=%v", a.Exact[e], got.Issues)
			}
		}
	case "report":
		var wire any
		if err := json.Unmarshal(got.Wire, &wire); err != nil {
			return err
		}
		return checkFields(a.Fields, func(k string) (any, bool) { return pointer(wire, k) })
	}
	return nil
}

func checkCount(c Count, n int) error {
	if c.Eq != nil && n != *c.Eq {
		return fmt.Errorf("count: got %d, want exactly %d", n, *c.Eq)
	}
	if c.GTE != nil && n < *c.GTE {
		return fmt.Errorf("count: got %d, want at least %d", n, *c.GTE)
	}
	return nil
}

func checkFields(fields map[string]Predicate, get func(string) (any, bool)) error {
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		p := fields[k]
		v, ok := get(k)
		if p.Present != nil {
			if ok != *p.Present {
				return fmt.Errorf("%s: presence got %v, want %v", k, ok, *p.Present)
			}
			continue
		}
		if !ok {
			return fmt.Errorf("missing field %s", k)
		}
		if p.Eq != nil {
			var want, normalized any
			if err := json.Unmarshal(p.Eq, &want); err != nil {
				return err
			}
			raw, err := json.Marshal(v)
			if err != nil {
				return err
			}
			if err = json.Unmarshal(raw, &normalized); err != nil {
				return err
			}
			if !reflect.DeepEqual(normalized, want) {
				return fmt.Errorf("%s: got %#v, want %#v", k, v, want)
			}
		}
		if p.Contains != nil || p.NotContains != nil {
			text, ok := v.(string)
			if !ok {
				return fmt.Errorf("%s: not a string", k)
			}
			if p.Contains != nil && !strings.Contains(text, *p.Contains) {
				return fmt.Errorf("%s: %q does not contain %q", k, text, *p.Contains)
			}
			if p.NotContains != nil && strings.Contains(text, *p.NotContains) {
				return fmt.Errorf("%s: %q contains forbidden %q", k, text, *p.NotContains)
			}
		}
	}
	return nil
}

func pointer(v any, path string) (any, bool) {
	for _, key := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		switch x := v.(type) {
		case map[string]any:
			var ok bool
			v, ok = x[key]
			if !ok {
				return nil, false
			}
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(x) {
				return nil, false
			}
			v = x[i]
		default:
			return nil, false
		}
	}
	return v, true
}
