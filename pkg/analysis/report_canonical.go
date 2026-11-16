package analysis

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
)

// SemanticID hashes length-delimited, versioned semantic inputs. Callers must
// exclude display text, timestamps and engine-temporary identities.
func SemanticID(kind string, parts ...string) string {
	data, _ := json.Marshal(parts)
	sum := sha256.Sum256(data)
	return kind + "/v1/" + hex.EncodeToString(sum[:16])
}

// Canonicalize normalizes report collections without rewriting ordered index
// keys, plan inputs, SQL targets or other order-sensitive semantic values.
func (r *Report) Canonicalize() {
	if r == nil {
		return
	}
	if r.SchemaVersion == "" {
		r.SchemaVersion = ReportSchemaVersion
	}
	r.Context.Capabilities = canonicalCapabilities(r.Context.Capabilities)
	if r.Context.Capabilities == nil {
		r.Context.Capabilities = []CapabilityStatus{}
	}
	if r.Issues == nil {
		r.Issues = []*Issue{}
	}
	if r.Recommendations == nil {
		r.Recommendations = []Recommendation{}
	}
	if r.Tables == nil {
		r.Tables = []TableSnapshot{}
	}
	if r.Assessment.Candidates == nil {
		r.Assessment.Candidates = []CandidateReport{}
	}
	if r.Assessment.Evaluations == nil {
		r.Assessment.Evaluations = []EvaluationReport{}
	}
	if r.Assessment.Evidence == nil {
		r.Assessment.Evidence = []EvidenceRecord{}
	}
	if r.Assessment.Limitations == nil {
		r.Assessment.Limitations = []Notice{}
	}
	r.Assessment.Limitations = canonicalNotices(r.Assessment.Limitations)
	if r.Assessment.NextActions == nil {
		r.Assessment.NextActions = []NextAction{}
	}
	if r.Diagnostics != nil {
		if r.Diagnostics.Decisions == nil {
			r.Diagnostics.Decisions = []DecisionRecord{}
		}
		if r.Diagnostics.Findings == nil {
			r.Diagnostics.Findings = []EvidenceRecord{}
		}
		if r.Diagnostics.RewriteAttempts == nil {
			r.Diagnostics.RewriteAttempts = []RewriteAttemptDiagnostic{}
		}
		if r.Diagnostics.Omissions == nil {
			r.Diagnostics.Omissions = []Omission{}
		}
	}
	sort.SliceStable(r.Issues, func(i, j int) bool {
		if r.Issues[i].Severity != r.Issues[j].Severity {
			return r.Issues[i].Severity > r.Issues[j].Severity
		}
		return r.Issues[i].ID < r.Issues[j].ID
	})
	sort.SliceStable(r.Recommendations, func(i, j int) bool {
		if r.Recommendations[i].Priority.Score != r.Recommendations[j].Priority.Score {
			return r.Recommendations[i].Priority.Score > r.Recommendations[j].Priority.Score
		}
		return r.Recommendations[i].ID < r.Recommendations[j].ID
	})
	sort.Slice(r.Tables, func(i, j int) bool { return r.Tables[i].ID < r.Tables[j].ID })
	for i := range r.Tables {
		t := &r.Tables[i]
		sort.Slice(t.References, func(i, j int) bool { return t.References[i].ID < t.References[j].ID })
		sort.Slice(t.Structure.Columns, func(i, j int) bool {
			if t.Structure.Columns[i].Position != t.Structure.Columns[j].Position {
				return t.Structure.Columns[i].Position < t.Structure.Columns[j].Position
			}
			return t.Structure.Columns[i].Name < t.Structure.Columns[j].Name
		})
		sort.Slice(t.Structure.Indexes, func(i, j int) bool { return t.Structure.Indexes[i].ID < t.Structure.Indexes[j].ID })
	}
	sort.Slice(r.Assessment.Candidates, func(i, j int) bool { return r.Assessment.Candidates[i].ID < r.Assessment.Candidates[j].ID })
	sort.Slice(r.Assessment.Evaluations, func(i, j int) bool { return r.Assessment.Evaluations[i].ID < r.Assessment.Evaluations[j].ID })
	sort.Slice(r.Assessment.Evidence, func(i, j int) bool { return r.Assessment.Evidence[i].ID < r.Assessment.Evidence[j].ID })
	if r.Diagnostics != nil {
		sort.Slice(r.Diagnostics.RewriteAttempts, func(i, j int) bool {
			if r.Diagnostics.RewriteAttempts[i].Definition.AttemptID != r.Diagnostics.RewriteAttempts[j].Definition.AttemptID {
				return r.Diagnostics.RewriteAttempts[i].Definition.AttemptID < r.Diagnostics.RewriteAttempts[j].Definition.AttemptID
			}
			return r.Diagnostics.RewriteAttempts[i].ID < r.Diagnostics.RewriteAttempts[j].ID
		})
		for i := range r.Diagnostics.RewriteAttempts {
			r.Diagnostics.RewriteAttempts[i].Definition.EvidenceIdentities = canonicalStrings(r.Diagnostics.RewriteAttempts[i].Definition.EvidenceIdentities)
		}
	}
	for i := range r.Assessment.Candidates {
		c := &r.Assessment.Candidates[i]
		c.GenerationReasons = nonNil(c.GenerationReasons)
		sort.Slice(c.Actions, func(i, j int) bool { return c.Actions[i].ID < c.Actions[j].ID })
		c.IssueIDs = canonicalStrings(c.IssueIDs)
		c.EvaluationIDs = canonicalStrings(c.EvaluationIDs)
	}
	for i := range r.Assessment.Evaluations {
		e := &r.Assessment.Evaluations[i]
		e.Scenario.CandidateIDs = nonNil(canonicalStrings(e.Scenario.CandidateIDs))
		e.Scenario.ActionIDs = nonNil(canonicalStrings(e.Scenario.ActionIDs))
		for _, alternative := range []*EvaluationAlternative{e.Baseline, e.Candidate} {
			if alternative != nil {
				alternative.UsedActionIDs = canonicalStrings(alternative.UsedActionIDs)
				sort.Slice(alternative.NativeAccesses, func(i, j int) bool {
					return alternative.NativeAccesses[i].PlanPath < alternative.NativeAccesses[j].PlanPath
				})
			}
		}
		sort.Slice(e.Scenario.Changes, func(i, j int) bool {
			if e.Scenario.Changes[i].ActionID != e.Scenario.Changes[j].ActionID {
				return e.Scenario.Changes[i].ActionID < e.Scenario.Changes[j].ActionID
			}
			return e.Scenario.Changes[i].Kind < e.Scenario.Changes[j].Kind
		})
	}
	for i := range r.Recommendations {
		c := &r.Recommendations[i]
		c.IssueIDs = canonicalStrings(c.IssueIDs)
		c.Provenance.CandidateIDs = canonicalStrings(c.Provenance.CandidateIDs)
		c.Provenance.EvaluationIDs = canonicalStrings(c.Provenance.EvaluationIDs)
		c.Priority.Rank = i + 1
		canonicalRecommendation(c)
	}
}

// canonicalNotices removes exact duplicates without collapsing notices that
// share a code but retain different targets or message arguments.
func canonicalNotices(values []Notice) []Notice {
	if len(values) < 2 {
		return values
	}
	result := make([]Notice, 0, len(values))
	for _, candidate := range values {
		duplicate := false
		for _, existing := range result {
			if reflect.DeepEqual(existing, candidate) {
				duplicate = true
				break
			}
		}
		if !duplicate {
			result = append(result, candidate)
		}
	}
	return result
}

// ValidateReferences rejects dangling references, mismatched tagged payloads,
// duplicate identities and cyclic merge/dependency relations.
func (r *Report) ValidateReferences() error {
	if r == nil {
		return fmt.Errorf("nil analysis report")
	}
	if err := r.Execution.Validate(); err != nil {
		return err
	}
	if r.Execution != nil && r.Execution.ReportStatus != ReportStatusAvailable {
		return fmt.Errorf("analysis report is not available")
	}
	if r.Execution != nil {
		if len(r.Assessment.Coverage.Stages) != len(r.Execution.Stages) {
			return fmt.Errorf("execution coverage mismatch")
		}
		for i, stage := range r.Execution.Stages {
			check := r.Assessment.Coverage.Stages[i]
			if check.Stage != stage.ID || check.Status != stage.Status || check.ReasonCode != stage.ReasonCode {
				return fmt.Errorf("execution coverage mismatch")
			}
		}
	}
	objects := map[string]string{}
	referenceOwners := map[string]string{}
	tableIdentities := map[string]RelationIdentity{}
	tableReferences := map[string]TableReference{}
	type ownedAction struct {
		action    ActionDefinition
		candidate string
	}
	actions := map[string]ownedAction{}
	add := func(kind, id string) error {
		if id == "" {
			return fmt.Errorf("empty %s identity", kind)
		}
		if old, ok := objects[id]; ok {
			return fmt.Errorf("duplicate identity %s (%s/%s)", id, old, kind)
		}
		objects[id] = kind
		return nil
	}
	var walkNode func(*EstimatedPlanNode) error
	walkNode = func(n *EstimatedPlanNode) error {
		if n == nil {
			return nil
		}
		if err := add("PLAN_NODE", n.ID); err != nil {
			return err
		}
		for _, child := range n.Inputs {
			if err := walkNode(child.Node); err != nil {
				return err
			}
		}
		return nil
	}
	for _, t := range r.Tables {
		if err := add("TABLE", t.ID); err != nil {
			return err
		}
		tableIdentities[t.ID] = t.Identity
		for _, ref := range t.References {
			if err := add("TABLE_REFERENCE", ref.ID); err != nil {
				return err
			}
			referenceOwners[ref.ID] = t.ID
			tableReferences[ref.ID] = ref
		}
	}
	if r.Assessment.NativePlan != nil {
		for _, access := range r.Assessment.NativePlan.Accesses {
			if err := add("NATIVE_ACCESS", access.ID); err != nil {
				return err
			}
		}
	}
	for _, i := range r.Issues {
		if i == nil {
			return fmt.Errorf("nil issue")
		}
		if err := add("ISSUE", i.ID); err != nil {
			return err
		}
	}
	for _, c := range r.Assessment.Candidates {
		if err := add("CANDIDATE", c.ID); err != nil {
			return err
		}
		if err := add("DECISION", c.FinalDecision.ID); err != nil {
			return err
		}
		for _, a := range c.Actions {
			if err := add("ACTION", a.ID); err != nil {
				return err
			}
			actions[a.ID] = ownedAction{action: a, candidate: c.ID}
			if (a.Kind == "INDEX" && a.Index == nil) || (a.Kind == "REWRITE" && a.Rewrite == nil) || (a.Kind == "OPERATIONAL" && a.Operational == nil) {
				return fmt.Errorf("action %s has mismatched payload", a.ID)
			}
		}
	}
	for _, e := range r.Assessment.Evaluations {
		if err := add("EVALUATION", e.ID); err != nil {
			return err
		}
		if err := add("DECISION", e.Decision.ID); err != nil {
			return err
		}
		for _, a := range []*EvaluationAlternative{e.Baseline, e.Candidate} {
			if a == nil {
				continue
			}
			for _, access := range a.NativeAccesses {
				if err := add("NATIVE_ACCESS", access.ID); err != nil {
					return err
				}
			}
			if a.Plan != nil {
				if err := add("PLAN", a.Plan.ID); err != nil {
					return err
				}
				if err := walkNode(a.Plan.Root); err != nil {
					return err
				}
				for _, ac := range a.Plan.Accesses {
					if _, ok := objects[ac.ID]; !ok {
						if err := add("PLAN_ACCESS", ac.ID); err != nil {
							return err
						}
					}
				}
			}
		}
	}
	for _, e := range r.Assessment.Evidence {
		if err := add(e.Kind, e.ID); err != nil {
			return err
		}
		if (e.Kind == "POLICY_FACT" && e.Policy == nil) || (e.Kind == "FINDING" && e.Finding == nil) || (e.Kind == "NOTICE" && e.Notice == nil) {
			return fmt.Errorf("evidence %s has mismatched payload", e.ID)
		}
	}
	if r.Diagnostics != nil {
		for _, f := range r.Diagnostics.Findings {
			if err := add("FINDING", f.ID); err != nil {
				return err
			}
		}
		for _, d := range r.Diagnostics.Decisions {
			if err := add("DECISION", d.ID); err != nil {
				return err
			}
		}
		for _, a := range r.Diagnostics.RewriteAttempts {
			if err := add("REWRITE_ATTEMPT", a.ID); err != nil {
				return err
			}
		}
	}
	for _, c := range append(append([]CheckRecord{}, r.Assessment.Coverage.Checks...), r.Assessment.Coverage.Stages...) {
		if err := add("CHECK", c.ID); err != nil {
			return err
		}
	}
	for _, rec := range r.Recommendations {
		if err := add("RECOMMENDATION", rec.ID); err != nil {
			return err
		}
	}
	check := func(kind, id string) error {
		actual, ok := objects[id]
		if !ok {
			return fmt.Errorf("unresolved %s reference %s", kind, id)
		}
		if actual != kind {
			return fmt.Errorf("reference %s expects %s, found %s", id, kind, actual)
		}
		return nil
	}
	var inspect func(reflect.Value) error
	inspect = func(v reflect.Value) error {
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return nil
			}
			return inspect(v.Elem())
		}
		if v.Type() == reflect.TypeOf(EvidenceRef{}) {
			ref := v.Interface().(EvidenceRef)
			return check(ref.Kind, ref.ObjectID)
		}
		if v.Type() == reflect.TypeOf(SubjectRef{}) {
			ref := v.Interface().(SubjectRef)
			if ref.Kind == "" && ref.ObjectID == "" {
				return nil
			}
			return check(ref.Kind, ref.ObjectID)
		}
		if v.Type() == reflect.TypeOf(DecisionRecord{}) {
			d := v.Interface().(DecisionRecord)
			if d.EvaluationID != "" {
				if err := check("EVALUATION", d.EvaluationID); err != nil {
					return err
				}
			}
		}
		if v.Type() == reflect.TypeOf(SQLTarget{}) {
			t := v.Interface().(SQLTarget)
			seenPredicates := map[PredicateSource]bool{}
			for _, source := range t.PredicateSources {
				if source.QueryBlockID == "" || (source.Clause != "WHERE" && source.Clause != "JOIN_ON") || source.ClauseOrdinal < 0 || source.BranchOrdinal < 0 || source.Location.StartOffset < 0 || source.Location.EndOffset <= source.Location.StartOffset || seenPredicates[source] {
					return fmt.Errorf("invalid or duplicate predicate source")
				}
				seenPredicates[source] = true
			}
			if t.TableID != "" {
				if err := check("TABLE", t.TableID); err != nil {
					return err
				}
			}
			if t.ReferenceID != "" {
				if err := check("TABLE_REFERENCE", t.ReferenceID); err != nil {
					return err
				}
				if t.TableID != "" && referenceOwners[t.ReferenceID] != t.TableID {
					return fmt.Errorf("table reference %s belongs to another table", t.ReferenceID)
				}
			}
			return nil
		}
		if v.Type() == reflect.TypeOf(MessageRef{}) {
			return nil
		}
		switch v.Kind() {
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				if err := inspect(v.Field(i)); err != nil {
					return err
				}
			}
		case reflect.Slice:
			for i := 0; i < v.Len(); i++ {
				if err := inspect(v.Index(i)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := inspect(reflect.ValueOf(r)); err != nil {
		return err
	}
	links := map[string]string{}
	for _, c := range r.Assessment.Candidates {
		for _, id := range c.FindingIDs {
			if err := check("FINDING", id); err != nil {
				return err
			}
		}
		for _, id := range c.IssueIDs {
			if err := check("ISSUE", id); err != nil {
				return err
			}
		}
		for _, id := range c.EvaluationIDs {
			if err := check("EVALUATION", id); err != nil {
				return err
			}
		}
		for _, id := range []string{c.MergedInto, c.SupersededBy} {
			if id != "" {
				if err := check("CANDIDATE", id); err != nil {
					return err
				}
				links[c.ID] = id
			}
		}
	}
	for start := range links {
		seen := map[string]bool{}
		for id := start; id != ""; id = links[id] {
			if seen[id] {
				return fmt.Errorf("cyclic candidate relation %s", id)
			}
			seen[id] = true
		}
	}
	for _, e := range r.Assessment.Evaluations {
		for _, id := range e.Scenario.CandidateIDs {
			if err := check("CANDIDATE", id); err != nil {
				return err
			}
		}
		for _, id := range e.Scenario.ActionIDs {
			if err := check("ACTION", id); err != nil {
				return err
			}
		}
		for _, alternative := range []*EvaluationAlternative{e.Baseline, e.Candidate} {
			if alternative == nil {
				continue
			}
			for _, id := range alternative.UsedActionIDs {
				if !slices.Contains(e.Scenario.ActionIDs, id) {
					return fmt.Errorf("evaluation %s references adopted action %s outside its scenario", e.ID, id)
				}
			}
			if len(alternative.NativeAccesses) == 0 {
				continue
			}
			if alternative.Plan == nil {
				return fmt.Errorf("evaluation %s has native access evidence without a plan", e.ID)
			}
			used := map[string]bool{}
			for _, access := range alternative.NativeAccesses {
				if access.PlanPath == "" || access.Target.PlanPath != access.PlanPath ||
					access.ID != SemanticID("native_access", alternative.Plan.ID, access.PlanPath) {
					return fmt.Errorf("native access %s is outside evaluation %s's plan", access.ID, e.ID)
				}
				relation, target := access.PhysicalRelation, access.Target
				if target.BindingStatus == "BOUND" {
					table, ref := tableIdentities[target.TableID], tableReferences[target.ReferenceID]
					if target.TableID == "" || target.ReferenceID == "" || target.QueryBlockID == "" ||
						table.Schema == "" || relation == nil || relation.Schema != table.Schema || relation.Relation != table.Name ||
						target.QueryBlockID != ref.QueryBlockID || target.Alias != ref.Alias || access.BindingReason != "" {
						return fmt.Errorf("native access %s has an invalid SQL source binding", access.ID)
					}
				} else if target.BindingStatus != "UNRESOLVED" || access.BindingReason == "" || target.Alias != "" ||
					target.TableID != "" || target.ReferenceID != "" || target.QueryBlockID != "" || access.SetBranchQueryBlockID != "" {
					return fmt.Errorf("native access %s has invalid unresolved source evidence", access.ID)
				}
				if access.IndexKind == "HYPOTHETICAL" {
					owner := actions[access.ActionID]
					table := tableIdentities[owner.action.Target.TableID]
					if alternative != e.Candidate || access.IndexUsed == "" || access.ActionID == "" || owner.action.Kind != "INDEX" ||
						!slices.Contains(e.Scenario.ActionIDs, access.ActionID) || !slices.Contains(e.Scenario.CandidateIDs, owner.candidate) ||
						table.Schema == "" || relation == nil || relation.Schema != table.Schema || relation.Relation != table.Name {
						return fmt.Errorf("native access %s has an invalid hypothetical action %s", access.ID, access.ActionID)
					}
					used[access.ActionID] = true
				} else if access.ActionID != "" ||
					(access.IndexUsed == "" && access.IndexKind != "") ||
					(access.IndexUsed != "" && access.IndexKind != "PHYSICAL" && access.IndexKind != "UNRESOLVED") {
					return fmt.Errorf("native access %s has invalid index evidence", access.ID)
				}
			}
			if len(used) != len(alternative.UsedActionIDs) {
				return fmt.Errorf("evaluation %s's adopted actions disagree with native accesses", e.ID)
			}
			for _, id := range alternative.UsedActionIDs {
				if !used[id] {
					return fmt.Errorf("evaluation %s's adopted action %s has no native access", e.ID, id)
				}
			}
		}
	}
	for _, rec := range r.Recommendations {
		for _, id := range rec.IssueIDs {
			if err := check("ISSUE", id); err != nil {
				return err
			}
		}
		for _, id := range rec.Provenance.CandidateIDs {
			if err := check("CANDIDATE", id); err != nil {
				return err
			}
		}
		for _, id := range rec.Provenance.EvaluationIDs {
			if err := check("EVALUATION", id); err != nil {
				return err
			}
		}
	}
	return r.validateReportSemantics(check)
}

// RenderMessages re-renders persisted messages in place without re-analysis.
// A renderer must use the template's English default when a translation is absent.
func (r *Report) RenderMessages(language string, render func(MessageRef, string) string) {
	if r == nil || render == nil {
		return
	}
	var walk func(reflect.Value)
	walk = func(v reflect.Value) {
		if v.Kind() == reflect.Pointer {
			if !v.IsNil() {
				walk(v.Elem())
			}
			return
		}
		if v.Type() == reflect.TypeOf(ExplainFieldAnalysis{}) {
			field := v.Addr().Interface().(*ExplainFieldAnalysis)
			if len(field.ToolTipRefs) > 0 {
				tips := make([]string, len(field.ToolTipRefs))
				for i, ref := range field.ToolTipRefs {
					tips[i] = render(ref, language)
				}
				separator := "; "
				if field.ToolTipSeparator != nil {
					separator = render(*field.ToolTipSeparator, language)
				}
				field.ToolTip = strings.Join(tips, separator)
			}
		}
		if v.Type() == reflect.TypeOf(ExplainFieldResult{}) {
			field := v.Addr().Interface().(*ExplainFieldResult)
			if field.MessageRef != nil {
				field.Message = render(*field.MessageRef, language)
			}
		}
		if v.Type() == reflect.TypeOf(Message{}) {
			m := v.Addr().Interface().(*Message)
			if m.Ref.ID != "" || m.Ref.Default != "" {
				m.Text = render(m.Ref, language)
			}
			return
		}
		if v.Type() == reflect.TypeOf(MessageRef{}) {
			return
		}
		switch v.Kind() {
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				walk(v.Field(i))
			}
		case reflect.Map:
			for _, key := range v.MapKeys() {
				value := reflect.New(v.Type().Elem()).Elem()
				value.Set(v.MapIndex(key))
				walk(value)
				v.SetMapIndex(key, value)
			}
		case reflect.Slice:
			for i := 0; i < v.Len(); i++ {
				walk(v.Index(i))
			}
		}
	}
	walk(reflect.ValueOf(r))
	r.Context.Language = language
}

// Clone returns an isolated report snapshot, including template argument maps.
func (r *Report) Clone() *AnalyzeResult {
	if r == nil {
		return nil
	}
	var copyValue func(reflect.Value) reflect.Value
	copyValue = func(v reflect.Value) reflect.Value {
		switch v.Kind() {
		case reflect.Pointer:
			if v.IsNil() {
				return reflect.Zero(v.Type())
			}
			out := reflect.New(v.Type().Elem())
			out.Elem().Set(copyValue(v.Elem()))
			return out
		case reflect.Interface:
			if v.IsNil() {
				return reflect.Zero(v.Type())
			}
			out := reflect.New(v.Type()).Elem()
			out.Set(copyValue(v.Elem()))
			return out
		case reflect.Map:
			if v.IsNil() {
				return reflect.Zero(v.Type())
			}
			out := reflect.MakeMapWithSize(v.Type(), v.Len())
			iter := v.MapRange()
			for iter.Next() {
				out.SetMapIndex(iter.Key(), copyValue(iter.Value()))
			}
			return out
		case reflect.Slice:
			if v.IsNil() {
				return reflect.Zero(v.Type())
			}
			out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
			for i := 0; i < v.Len(); i++ {
				out.Index(i).Set(copyValue(v.Index(i)))
			}
			return out
		case reflect.Struct:
			out := reflect.New(v.Type()).Elem()
			for i := 0; i < v.NumField(); i++ {
				out.Field(i).Set(copyValue(v.Field(i)))
			}
			return out
		default:
			return v
		}
	}
	return copyValue(reflect.ValueOf(r)).Interface().(*AnalyzeResult)
}
