package main

import (
	"fmt"
	"reflect"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost"
)

func qualificationReplayMatrixComplete(designs []benchCase) bool {
	// The original ten-case evidence remains replayable after adding the
	// complementary matrix. Counts alone must not accept duplicates or drift.
	if len(designs) != 10 && len(designs) != len(qualificationCases()) {
		return false
	}
	want := map[string]benchCase{}
	for _, c := range qualificationCases()[:len(designs)] {
		want[c.ID] = c
	}
	for _, design := range designs {
		c, ok := want[design.ID]
		if !ok || c.SQL != design.SQL || !equalStrings(c.Tables, design.Tables) || !equalCandidateIndexes(c.CandidateIndexes, design.CandidateIndexes) {
			return false
		}
		delete(want, design.ID)
	}
	return len(want) == 0
}
func qualificationIndexUsageMatches(c benchCase, internal rawPlan, native mysqlPlan) bool {
	for _, index := range c.CandidateIndexes {
		modelUsed, nativeUsed := false, false
		for _, used := range internal.UsedIndexes {
			modelUsed = modelUsed || used.Name == index.Name
		}
		for _, used := range native.UsedKeys {
			nativeUsed = nativeUsed || used == index.Name
		}
		if modelUsed != nativeUsed {
			return false
		}
	}
	if internal.Root == nil || native.Raw == nil {
		return false
	}
	candidates := map[string]bool{}
	for _, index := range c.CandidateIndexes {
		candidates[index.Name] = true
	}
	modelUses, nativeUses := map[string]bool{}, map[string]bool{}
	var modelWalk func(*cost.PlanNode, string)
	modelWalk = func(node *cost.PlanNode, branch string) {
		if node == nil {
			return
		}
		if len(node.Children) == 0 {
			for _, index := range node.UsedIndexes {
				if candidates[index.Name] {
					modelUses[fmt.Sprint(branch, "/", node.Details["alias"], "/", index.Name)] = true
				}
			}
		}
		for i, child := range node.Children {
			path := branch
			if node.Operator == cost.PlanUnionDistinct || node.Operator == cost.PlanAppend {
				path += fmt.Sprintf("/union/%d", i)
			}
			modelWalk(child, path)
		}
	}
	var nativeWalk func(any, string)
	nativeWalk = func(value any, branch string) {
		switch node := value.(type) {
		case map[string]any:
			if index, ok := node["key"].(string); ok && candidates[index] {
				nativeUses[fmt.Sprint(branch, "/", node["table_name"], "/", index)] = true
			}
			for key, child := range node {
				if key == "query_specifications" {
					if branches, ok := child.([]any); ok {
						for i, query := range branches {
							nativeWalk(query, branch+fmt.Sprintf("/union/%d", i))
						}
					}
				} else {
					nativeWalk(child, branch)
				}
			}
		case []any:
			for _, child := range node {
				nativeWalk(child, branch)
			}
		}
	}
	modelWalk(internal.Root, "root")
	nativeWalk(native.Raw, "root")
	return reflect.DeepEqual(modelUses, nativeUses)
}
