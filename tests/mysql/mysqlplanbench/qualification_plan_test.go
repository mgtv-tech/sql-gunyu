package main

import (
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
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
func qualificationIndexUsageSets(c benchCase, internal rawPlan, native mysqlPlan) (modelUses, nativeUses []string, ok bool) {
	if internal.Root == nil || native.Raw == nil {
		return nil, nil, false
	}
	candidates := map[string]bool{}
	for _, index := range c.CandidateIndexes {
		candidates[index.Name] = true
	}
	modelMap, nativeMap := map[string]bool{}, map[string]bool{}
	var modelWalk func(*cost.PlanNode, string)
	modelWalk = func(node *cost.PlanNode, branch string) {
		if node == nil {
			return
		}
		if len(node.Children) == 0 {
			for _, index := range node.UsedIndexes {
				if candidates[index.Name] {
					modelMap[fmt.Sprint(branch, "/", node.Details["alias"], "/", index.Name)] = true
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
				nativeMap[fmt.Sprint(branch, "/", node["table_name"], "/", index)] = true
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
	modelUses = make([]string, 0, len(modelMap))
	for k := range modelMap {
		modelUses = append(modelUses, k)
	}
	nativeUses = make([]string, 0, len(nativeMap))
	for k := range nativeMap {
		nativeUses = append(nativeUses, k)
	}
	sort.Strings(modelUses)
	sort.Strings(nativeUses)
	return modelUses, nativeUses, true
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
	modelUses, nativeUses, ok := qualificationIndexUsageSets(c, internal, native)
	return ok && reflect.DeepEqual(modelUses, nativeUses)
}

func formatQualificationMismatchDiagnostic(c benchCase, internal rawPlan, native mysqlPlan,
	runtimeEnabled bool, readBefore, readAfter *timing, epochs []qualificationEpoch) string {
	var msg strings.Builder
	msg.WriteString("native/internal candidate index usage mismatch")
	if modelUses, nativeUses, ok := qualificationIndexUsageSets(c, internal, native); ok {
		fmt.Fprintf(&msg, ": model=%v native=%v", modelUses, nativeUses)
	} else {
		var modelTop, nativeTop []string
		for _, used := range internal.UsedIndexes {
			modelTop = append(modelTop, used.Name)
		}
		nativeTop = append(nativeTop, native.UsedKeys...)
		sort.Strings(modelTop)
		sort.Strings(nativeTop)
		fmt.Fprintf(&msg, ": incomplete plan tree (model_keys=%v native_keys=%v)", modelTop, nativeTop)
	}
	switch {
	case !runtimeEnabled:
		msg.WriteString("; ABBA runtime adjudication disabled (set SQL_GUNYU_PHASE3D_RUNTIME=1 to verify whether native adoption regressed latency)")
	case readBefore != nil && readAfter != nil:
		fmt.Fprintf(&msg, "; ABBA median %.3f -> %.3f ms (epochs=%d, did not qualify as consistent native regression)",
			readBefore.MedianMS, readAfter.MedianMS, len(epochs))
	default:
		msg.WriteString("; ABBA runtime measurements unavailable")
	}
	return msg.String()
}

type qualificationEpoch struct {
	Design string
	Read   timing
}

// qualificationNativeRegressionAvoided reports whether a native/internal
// candidate-index mismatch is backed by consistent ABBA runtime evidence
// showing that native adoption of candidate index(es) regressed latency and
// the internal model avoided every native-adopted candidate index.
func qualificationNativeRegressionAvoided(c benchCase, internal rawPlan, native mysqlPlan,
	nativePlanChanged bool, readBefore, readAfter *timing, epochs []qualificationEpoch) bool {
	if !nativePlanChanged || internal.Root == nil || native.Raw == nil || qualificationIndexUsageMatches(c, internal, native) {
		return false
	}
	if readBefore == nil || readAfter == nil || readBefore.MedianMS <= 0 || readAfter.MedianMS <= readBefore.MedianMS {
		return false
	}
	if readBefore.Rows != readAfter.Rows || readBefore.Checksum != readAfter.Checksum {
		return false
	}
	candidates := map[string]bool{}
	for _, index := range c.CandidateIndexes {
		candidates[index.Name] = true
	}
	nativeAdopted := map[string]bool{}
	for _, key := range native.UsedKeys {
		if candidates[key] {
			nativeAdopted[key] = true
		}
	}
	var walkNativeKeys func(any)
	walkNativeKeys = func(value any) {
		switch node := value.(type) {
		case map[string]any:
			if index, ok := node["key"].(string); ok && candidates[index] {
				nativeAdopted[index] = true
			}
			for _, child := range node {
				walkNativeKeys(child)
			}
		case []any:
			for _, child := range node {
				walkNativeKeys(child)
			}
		}
	}
	walkNativeKeys(native.Raw)
	if len(nativeAdopted) == 0 {
		return false
	}
	for _, used := range internal.UsedIndexes {
		if nativeAdopted[used.Name] {
			return false
		}
	}
	overlap := false
	var walkModelKeys func(*cost.PlanNode)
	walkModelKeys = func(node *cost.PlanNode) {
		if node == nil || overlap {
			return
		}
		for _, used := range node.UsedIndexes {
			if nativeAdopted[used.Name] {
				overlap = true
				return
			}
		}
		for _, child := range node.Children {
			walkModelKeys(child)
		}
	}
	walkModelKeys(internal.Root)
	if overlap {
		return false
	}
	var baselineMedians, candidateMedians []float64
	for _, epoch := range epochs {
		if epoch.Read.MedianMS <= 0 {
			return false
		}
		switch epoch.Design {
		case "baseline":
			baselineMedians = append(baselineMedians, epoch.Read.MedianMS)
		case "candidate":
			candidateMedians = append(candidateMedians, epoch.Read.MedianMS)
		default:
			return false
		}
	}
	if len(baselineMedians) != 2 || len(candidateMedians) != 2 {
		return false
	}
	for _, cand := range candidateMedians {
		for _, base := range baselineMedians {
			if cand <= base {
				return false
			}
		}
	}
	return true
}
