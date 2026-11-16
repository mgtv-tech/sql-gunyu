package postgresql

import (
	"strconv"

	"git.imgo.tv/ft/sql-gunyu/internal/analysisreport"
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	pgexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser"
)

// recordNativeAccesses retains each native relation occurrence. It never uses
// a flattened table name to guess a self-join or nested-query source binding.
func recordNativeAccesses(plan *pgexplain.NativePlan, bound *parser.BoundStatement, relations []*pgdb.Relation) []analysis.NativeAccess {
	var result []analysis.NativeAccess
	if plan == nil {
		return nil
	}
	var walk func(*pgexplain.PlanNode, string)
	walk = func(node *pgexplain.PlanNode, path string) {
		if node == nil {
			return
		}
		if node.Path != "" {
			path = node.Path
		}
		if node.Relation != "" {
			alias := node.Alias
			if alias == "" {
				alias = node.Relation
			}
			access := analysis.NativeAccess{
				ID:       analysis.SemanticID("native_access", path, node.Schema, node.Relation, alias),
				PlanPath: path, RelationLabel: alias,
				Target:       analysis.SQLTarget{Alias: node.Alias, PlanPath: path, BindingStatus: "UNRESOLVED"},
				NativeMethod: node.NodeType, IndexUsed: node.IndexName,
				StartupCost:   nativeMetric(node, "Startup Cost", node.StartupCost),
				TotalCost:     nativeMetric(node, "Total Cost", node.TotalCost),
				OutputRows:    nativeMetric(node, "Plan Rows", float64(node.PlanRows)),
				BindingReason: "SOURCE_NOT_BOUND",
			}
			var matches []parser.RelationBinding
			if bound != nil {
				for _, binding := range bound.Relations {
					if binding.IsCTE || binding.OID == 0 {
						continue
					}
					ref := binding.Reference
					label := ref.Alias.Value
					if label == "" {
						label = ref.Name.Value
					}
					if label != alias || ref.Name.Value != node.Relation {
						continue
					}
					for _, relation := range relations {
						if relation != nil && relation.OID == binding.OID && relation.Name == node.Relation && node.Schema != "" && relation.Schema == node.Schema && (node.RelationOID == 0 || node.RelationOID == relation.OID) {
							matches = append(matches, binding)
							break
						}
					}
				}
			}
			if len(matches) == 1 {
				tableID := analysisreport.UncollectedTable(analysis.EnginePostgreSQL, node.Schema, node.Relation).ID
				access.Target = postgreSQLReferenceTarget(tableID, matches[0].Reference)
				access.Target.PlanPath = path
				access.BindingReason = ""
			} else if len(matches) > 1 {
				access.BindingReason = "AMBIGUOUS_SOURCE"
			}
			result = append(result, access)
		}
		for i, child := range node.Children {
			walk(child, path+"/"+strconv.Itoa(i))
		}
	}
	walk(plan.Root, "0")
	return result
}

func nativeMetric(node *pgexplain.PlanNode, name string, value float64) *float64 {
	// Decoded EXPLAIN nodes retain field presence. Constructed nodes supply
	// numeric values directly, without a set of raw attributes.
	if _, present := node.NativeAttrs[name]; node.NativeAttrs != nil && !present {
		return nil
	}
	return &value
}

func applyPostgreSQLNativeRecording(report *analysis.AnalyzeResult, recording *analysis.Recording) {
	if report == nil || recording == nil || report.Assessment.NativePlan == nil {
		return
	}
	// Clone through the public report graph so field-message args and nested
	// targets cannot alias private request evidence.
	copy := (&analysis.AnalyzeResult{Assessment: analysis.AssessmentReport{NativePlan: &analysis.NativePlanReport{Accesses: recording.NativeAccesses}}}).Clone()
	report.Assessment.NativePlan.Accesses = copy.Assessment.NativePlan.Accesses
	for i := range report.Assessment.NativePlan.Accesses {
		access := &report.Assessment.NativePlan.Accesses[i]
		for _, issue := range report.Issues {
			matched := false
			for _, target := range issue.Targets {
				if target.PlanPath != "" && target.PlanPath == access.PlanPath {
					matched = true
				}
			}
			if !matched {
				continue
			}
			if access.FieldAnalysis == nil {
				access.FieldAnalysis = map[string]analysis.ExplainFieldAnalysis{}
			}
			field := access.FieldAnalysis["native_method"]
			ref := issue.Description.Ref
			field.Results = append(field.Results, analysis.ExplainFieldResult{MessageRef: &ref, Message: issue.Description.Text, Severity: issue.Severity})
			access.FieldAnalysis["native_method"] = field
		}
	}
}

// retainBoundNativeSummary uses source binding only for the connected report.
// Unmatched raw labels remain in NativeAccess rather than becoming table facts.
func retainBoundNativeSummary(summary *analysis.NativeExplainSummary, accesses []analysis.NativeAccess) {
	if summary == nil {
		return
	}
	retained := summary.Relations[:0]
	for _, relation := range summary.Relations {
		tableID := analysisreport.UncollectedTable(analysis.EnginePostgreSQL, relation.Schema, relation.Relation).ID
		label := relation.Alias
		if label == "" {
			label = relation.Relation
		}
		found := false
		for _, access := range accesses {
			if access.Target.BindingStatus == "BOUND" && access.Target.TableID == tableID && access.RelationLabel == label {
				found = true
			}
		}
		if found {
			retained = append(retained, relation)
		}
	}
	summary.Relations = retained
	for _, access := range accesses {
		if access.Target.BindingStatus != "BOUND" {
			summary.Limitations = append(summary.Limitations, analysis.Diagnostic{Code: analysis.DiagnosticNotEvaluablePlan, Stage: analysis.StageExplain, Feature: access.RelationLabel, Message: "Native access cannot be assigned to one SQL source occurrence."})
		}
	}
}
