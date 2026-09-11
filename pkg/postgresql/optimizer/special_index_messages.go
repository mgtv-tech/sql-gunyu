package optimizer

import goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

var (
	specialExpressionMessage        = &goi18n.Message{ID: "PGSpecialExpressionIndex", Other: "A sequential scan uses a direct lower(text) expression. Consider a value-independent expression index when the built-in immutable function, deterministic collation, key width and operator class are verified."}
	specialPartialMessage           = &goi18n.Message{ID: "PGSpecialPartialIndex", Other: "A sequential scan has an implied scalar NULL predicate and equality keys. Consider a partial index only when catalog statistics show a nonempty subset of at most 30%; query frequency and future distribution still require workload validation."}
	specialTrgmMessage              = &goi18n.Message{ID: "PGSpecialTrgmIndex", Other: "A sequential scan uses a leading-wildcard LIKE/ILIKE pattern with extractable trigrams. Consider pg_trgm GIN or GiST alternatives; an installed, accessible extension-owned text operator class and deterministic collation are required. Do not create both alternatives automatically."}
	specialIndexValidationMessage   = &goi18n.Message{ID: "PGSpecialIndexValidation", Other: "This is a reviewable physical-design candidate, not a measured improvement. Validate representative workload frequency, native EXPLAIN, maximum key size, storage and write maintenance before creating it. No automatic execution, extension installation or ordinary B-tree what-if cost is provided for this design."}
	specialIndexMissingProofMessage = &goi18n.Message{ID: "PGSpecialIndexMissingProof", Other: "Required function identity/immutability, collation, compatible pg_trgm extension, width or selective NULL statistics are missing or incompatible. No executable action is emitted; supply the missing catalog evidence and validate the workload."}
	hashAggregateEstimateMessage    = &goi18n.Message{ID: "PGHashAggregateEstimate", Other: "Hash aggregation ({{.Strategy}}) at {{.Path}} estimates {{.Rows}} input rows, {{.Groups}} output groups and {{.Width}} bytes per output row ({{.Bytes}} bytes of estimated output payload). This is not hash-state memory: transition states, overhead and Mixed grouping sets are not modeled. Review grouping cardinality and memory; no node-local spill is proven."}
)
