package optimizer

import (
	"testing"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
)

func TestAssessmentRuleMessagesHavePostgreSQLChineseTranslations(t *testing.T) {
	catalog, err := locale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	messages := []*goi18n.Message{
		forbiddenFunctionDescriptionMessage, forbiddenFunctionSummaryMessage, forbiddenFunctionReasonMessage,
		identityColumnExplicitValueDescriptionMessage, identityColumnExplicitValueSummaryMessage, identityColumnExplicitValueReasonMessage,
		cteMaterializedSingleRefDescriptionMessage, cteMaterializedSingleRefSummaryMessage, cteMaterializedSingleRefReasonMessage,
		orderByWideValueDescriptionMessage, joinColumnTypeMismatchDescriptionMessage, selectWithoutFilterDescriptionMessage,
		joinColumnWithoutIndexDescriptionMessage, jsonbGINCandidateDescriptionMessage, collationMismatchDescriptionMessage,
		inefficientIndexFilterRuntimeMessage, lossyBitmapRecheckRuntimeMessage, sortDiskSpillRuntimeMessage,
		hashBatchSpillRuntimeMessage, cardinalityMisestimateRuntimeMessage, nestedLoopRepeatedScanRuntimeMessage,
		subplanHighLoopsRuntimeMessage, largeWindowSortDescriptionMessage, hashJoinBuildSideLargeDescriptionMessage,
		partitionPruningIneffectiveDescriptionMessage, poorIndexScanSelectivityDescriptionMessage,
		predicateTypeMismatchDescriptionMessage,
		predicateExistingBTreeMessage, whereColumnWithoutIndexMessage, compositeIndexLeadingColumnMessage,
		filterColumnWithoutUsableIndexDescriptionMessage,
		partitionKeyNotFilteredEstimateDescriptionMessage, partitionKeyNotFilteredRuntimeDescriptionMessage,
	}
	for _, group := range assessmentMessages {
		messages = append(messages, group[:]...)
	}
	data := map[string]any{
		"Function": "f", "Kind": "identity", "Rows": 1000, "Column": "c", "Width": 256,
		"LeftType": "numeric", "RightType": "text-like", "Table": "public.t", "Work": 10000,
		"Operator": "@>", "Path": "0/1", "Loops": 100, "Removed": 1000, "Rechecked": 1000,
		"EstimatedRows": 10, "TimeMS": 1000, "Bytes": 1048576, "Scanned": 8, "Total": 8,
		"TableRows": 10000, "Percent": 50, "Node": "Sort", "Keys": "id",
	}
	for _, message := range messages {
		t.Run(message.ID, func(t *testing.T) {
			english := localize(catalog, "en", message, data)
			chinese := localize(catalog, "zh-CN", message, data)
			if english == "" || chinese == "" || english == chinese {
				t.Fatalf("English=%q Chinese=%q", english, chinese)
			}
		})
	}
}
