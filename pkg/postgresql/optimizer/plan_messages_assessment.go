package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var (
	largeWindowSortDescriptionMessage = &goi18n.Message{
		ID: "PGLargeWindowSortDescription", Other: "A WindowAgg consumes an explicit sort of approximately {{.Rows}} rows.",
	}
	hashJoinBuildSideLargeDescriptionMessage = &goi18n.Message{
		ID: "PGHashJoinBuildSideLargeDescription", Other: "The Hash Join build input is estimated at {{.Rows}} rows and about {{.Bytes}} payload bytes before hash-table overhead.",
	}
)
