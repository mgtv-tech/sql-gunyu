package optimizer

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

// AccessMethod identifies a PostgreSQL index access method.
type AccessMethod string

const (
	maxPostgreSQLIndexColumns = 32
	maxDefaultIndexTupleWidth = 2704

	// AccessMethodBTree is the fully recommended access method in the first
	// PostgreSQL implementation.
	AccessMethodBTree AccessMethod = "btree"
	// AccessMethodGIN is recognized but not automatically rendered.
	AccessMethodGIN AccessMethod = "gin"
	// AccessMethodGiST is recognized but not automatically rendered.
	AccessMethodGiST AccessMethod = "gist"
	// AccessMethodSPGiST is recognized but not automatically rendered.
	AccessMethodSPGiST AccessMethod = "spgist"
	// AccessMethodBRIN is recognized but not automatically rendered.
	AccessMethodBRIN AccessMethod = "brin"
	// AccessMethodHash is recognized but not automatically rendered.
	AccessMethodHash AccessMethod = "hash"
)

// SortDirection is a PostgreSQL B-tree key direction.
type SortDirection string

const (
	// DirectionAsc is ascending B-tree order.
	DirectionAsc SortDirection = "ASC"
	// DirectionDesc is descending B-tree order.
	DirectionDesc SortDirection = "DESC"
)

// NullOrdering is PostgreSQL B-tree NULL placement.
type NullOrdering string

const (
	// NullsFirst places NULL values before non-NULL values.
	NullsFirst NullOrdering = "NULLS FIRST"
	// NullsLast places NULL values after non-NULL values.
	NullsLast NullOrdering = "NULLS LAST"
)

// IndexColumn is one structured B-tree key.
type IndexColumn struct {
	Name      string
	Direction SortDirection
	Nulls     NullOrdering
}

// ColumnModel contains recommendation inputs independent of current literals.
type ColumnModel struct {
	Name         string
	Type         string
	NDistinct    float64
	AverageWidth int32
	Collation    string
}

// IndexModel is the PostgreSQL optimizer's independent existing-index model.
type IndexModel struct {
	Name            string
	AccessMethod    AccessMethod
	Valid           bool
	Keys            []IndexColumn
	Include         []string
	Predicate       string
	Expression      string
	OperatorClasses []string
	Collations      []string
}

// TableModel contains the stable schema facts used to design an index.
type TableModel struct {
	Schema          string
	Name            string
	Columns         []ColumnModel
	ExistingIndexes []IndexModel
}

// RecommendationInput is a value-independent workload shape. Literal values
// are intentionally absent so they cannot alter persistent index design.
type RecommendationInput struct {
	Table                 TableModel
	LookupEqualityColumns []string
	EqualityColumns       []string
	RangeColumns          []string
	OrderColumns          []IndexColumn
	ProjectionColumns     []string
	PreferredAccessMethod AccessMethod
	PartialPredicate      string
	PredicateProvenStable bool
	Expression            string
	ExpressionImmutable   bool
}

// CandidateDesign is a PostgreSQL structured physical design.
type CandidateDesign struct {
	Name         string
	Schema       string
	Table        string
	AccessMethod AccessMethod
	Keys         []IndexColumn
	Include      []string
	Predicate    string
	Expression   string
}

// SuggestionLanguage materializes the summary, reason, and DDL explanation of
// a candidate with the requested language while keeping the stable template
// references. A nil language keeps the English template text, which is the
// language-neutral default for catalog-free index candidate generation.
func (c *IndexCandidate) SuggestionLanguage(catalog *sqli18n.Catalog, language string) {
	if c == nil || c.Suggestion == nil {
		return
	}
	if c.Safe {
		c.Suggestion.Summary, c.Suggestion.SummaryRef = localized(catalog, language, btreeIndexSummaryMessage, nil)
		c.Suggestion.Reason, c.Suggestion.ReasonRef = localized(catalog, language, btreeIndexReasonMessage, nil)
		if c.Suggestion.Action != nil {
			c.Suggestion.Action.Explanation, c.Suggestion.Action.ExplanationRef = localized(catalog, language, btreeIndexActionMessage, nil)
		}
		return
	}
	c.Suggestion.Summary, c.Suggestion.SummaryRef = localized(catalog, language, unsafeIndexSummaryMessage, nil)
	c.Suggestion.Reason, c.Suggestion.ReasonRef = localized(catalog, language, unsafeIndexReasonMessage, map[string]any{"Reason": c.Reason})
}

// IndexCandidate pairs a design with safety and public recommendation output.
type IndexCandidate struct {
	Design     CandidateDesign
	Safe       bool
	Reason     string
	Suggestion *analysis.Suggestion
	Diagnostic analysis.Diagnostic
	sources    []IndexCandidateSource
}

// IndexCandidateSource relates a candidate to a physical SQL reference.
// OccurrencePath distinguishes inline CTE consumers. Its segments are
// /<query block ID>@<byte offset of the CTE reference>, innermost first.
type IndexCandidateSource struct {
	Reference      parser.RelationRef
	OccurrencePath string
	// PredicateSources records only proven input operands, not native adoption.
	PredicateSources []analysis.PredicateSource
}

// SourceOccurrences returns the physical references and their CTE paths.
func (c IndexCandidate) SourceOccurrences() []IndexCandidateSource {
	result := append([]IndexCandidateSource(nil), c.sources...)
	for i := range result {
		result[i].PredicateSources = append([]analysis.PredicateSource(nil), result[i].PredicateSources...)
	}
	return result
}

// SourceReferences returns the physical SQL occurrences used to generate this
// candidate. Actual use is determined separately by the PostgreSQL planner.
func (c IndexCandidate) SourceReferences() []parser.RelationRef {
	var references []parser.RelationRef
	for _, source := range c.sources {
		if len(references) == 0 || references[len(references)-1] != source.Reference {
			references = append(references, source.Reference)
		}
	}
	return references
}

// GenerateIndexCandidates produces at most one deterministic B-tree design for
// a single relation workload shape.
func GenerateIndexCandidates(input RecommendationInput) []IndexCandidate {
	return generateIndexCandidate(input, buildIndexKeys(input), "")
}

func generateIndexCandidate(input RecommendationInput, keys []IndexColumn, nameSuffix string) []IndexCandidate {
	method := input.PreferredAccessMethod
	if method == "" {
		method = AccessMethodBTree
	}
	if len(keys) == 0 {
		return nil
	}
	columns := make(map[string]ColumnModel, len(input.Table.Columns))
	for _, column := range input.Table.Columns {
		columns[column.Name] = column
	}
	for _, key := range keys {
		if key.Name == "" {
			return nil
		}
		if len(columns) > 0 {
			if _, ok := columns[key.Name]; !ok {
				return []IndexCandidate{unsafeCandidate(input, method, keys, nil, "candidate key is not a known table column")}
			}
		}
	}
	include := buildInclude(input.ProjectionColumns, keys, columns)
	design := CandidateDesign{
		Name: generatedIndexNameWithSuffix(input.Table.Name, keys, nameSuffix), Schema: input.Table.Schema, Table: input.Table.Name,
		AccessMethod: method, Keys: keys, Include: include,
		Predicate: input.PartialPredicate, Expression: input.Expression,
	}
	if existingIndexCovers(input.Table.ExistingIndexes, design, columns) {
		return nil
	}
	if err := validateCandidatePhysicalColumns(columns, keys, include); err != nil {
		return []IndexCandidate{unsafeCandidate(input, method, keys, include, err.Error())}
	}
	if len(keys)+len(include) > maxPostgreSQLIndexColumns {
		return []IndexCandidate{unsafeCandidate(input, method, keys, include, "PostgreSQL indexes support at most 32 key and INCLUDE columns")}
	}
	if method != AccessMethodBTree {
		return []IndexCandidate{unsafeCandidate(input, method, keys, include, "non-B-tree access methods are recognized but unavailable for automatic recommendation")}
	}
	if input.PartialPredicate != "" && !input.PredicateProvenStable {
		return []IndexCandidate{unsafeCandidate(input, method, keys, include, "partial-index predicate is not proven stable across the SQL fingerprint")}
	}
	if input.Expression != "" && !input.ExpressionImmutable {
		return []IndexCandidate{unsafeCandidate(input, method, keys, include, "expression index is unsafe until the expression is proven immutable and operator-class compatible")}
	}
	if input.PartialPredicate != "" || input.Expression != "" {
		return []IndexCandidate{unsafeCandidate(input, method, keys, include, "partial or expression index rendering requires a proven structured predicate/expression")}
	}
	rendered, err := RenderCreateIndex(design)
	if err != nil {
		return []IndexCandidate{unsafeCandidate(input, method, keys, include, err.Error())}
	}
	reason := btreeIndexReasonMessage.Other
	suggestion := &analysis.Suggestion{
		ID: design.Identity(), Type: analysis.SuggestionIndex,
		Summary: btreeIndexSummaryMessage.Other, Reason: reason,
		Action: &analysis.Action{Type: analysis.ActionSQL, SQL: rendered, Explanation: btreeIndexActionMessage.Other},
	}
	return []IndexCandidate{{Design: design, Safe: true, Reason: reason, Suggestion: suggestion}}
}

func validateCandidatePhysicalColumns(columns map[string]ColumnModel, keys []IndexColumn, include []string) error {
	width := int64(0)
	for _, key := range keys {
		column, known := columns[key.Name]
		if !known {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(column.Type), "json") {
			return fmt.Errorf("PostgreSQL type json has no proven default B-tree operator class")
		}
		if column.AverageWidth > 0 {
			width += int64(column.AverageWidth)
		}
	}
	for _, name := range include {
		if column, known := columns[name]; known && column.AverageWidth > 0 {
			width += int64(column.AverageWidth)
		}
	}
	if width > maxDefaultIndexTupleWidth {
		return fmt.Errorf("estimated PostgreSQL key/INCLUDE width %d exceeds the conservative default 8 KiB index tuple limit %d", width, maxDefaultIndexTupleWidth)
	}
	return nil
}

func unsafeCandidate(input RecommendationInput, method AccessMethod, keys []IndexColumn, include []string, reason string) IndexCandidate {
	design := CandidateDesign{
		Name: generatedIndexName(input.Table.Name, keys), Schema: input.Table.Schema, Table: input.Table.Name,
		AccessMethod: method, Keys: append([]IndexColumn(nil), keys...), Include: append([]string(nil), include...),
		Predicate: input.PartialPredicate, Expression: input.Expression,
	}
	return IndexCandidate{
		Design: design, Safe: false, Reason: reason,
		Suggestion: &analysis.Suggestion{
			ID: design.Identity(), Type: analysis.SuggestionIndex,
			Summary: unsafeIndexSummaryMessage.Other, Reason: reason,
		},
		Diagnostic: analysis.Diagnostic{
			Code: analysis.DiagnosticUnsafeRecommendation, Stage: analysis.StageRule,
			Feature: "index_suggestion", Message: reason,
		},
	}
}

func buildIndexKeys(input RecommendationInput) []IndexColumn {
	result := make([]IndexColumn, 0, len(input.LookupEqualityColumns)+len(input.EqualityColumns)+len(input.RangeColumns)+len(input.OrderColumns))
	positions := make(map[string]int)
	appendColumn := func(column IndexColumn) {
		if column.Name == "" {
			return
		}
		column = normalizeIndexColumn(column)
		if position, exists := positions[column.Name]; exists {
			if column.Direction != "" {
				result[position].Direction = column.Direction
			}
			if column.Nulls != "" {
				result[position].Nulls = column.Nulls
			}
			return
		}
		positions[column.Name] = len(result)
		result = append(result, column)
	}
	for _, name := range stableEqualityColumns(input.LookupEqualityColumns, input.Table.Columns) {
		appendColumn(IndexColumn{Name: name, Direction: DirectionAsc, Nulls: NullsLast})
	}
	for _, name := range stableEqualityColumns(input.EqualityColumns, input.Table.Columns) {
		appendColumn(IndexColumn{Name: name, Direction: DirectionAsc, Nulls: NullsLast})
	}
	for _, name := range input.RangeColumns {
		appendColumn(IndexColumn{Name: name, Direction: DirectionAsc, Nulls: NullsLast})
	}
	for _, column := range input.OrderColumns {
		appendColumn(column)
	}
	return result
}

// stableEqualityColumns orders value-independent equality keys using catalog
// NDV evidence. Positive NDV sorts high-to-low; ties and unavailable or
// PostgreSQL fractional NDV values use the normalized column name. Range and
// ordering keys retain SQL semantic order and are handled separately.
func stableEqualityColumns(values []string, columns []ColumnModel) []string {
	ndv := make(map[string]float64, len(columns))
	for _, column := range columns {
		ndv[column.Name] = column.NDistinct
	}
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, duplicate := seen[value]; duplicate {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	sort.SliceStable(result, func(i, j int) bool {
		left, right := ndv[result[i]], ndv[result[j]]
		leftKnown, rightKnown := left > 0, right > 0
		if leftKnown != rightKnown {
			return leftKnown
		}
		if leftKnown && left != right {
			return left > right
		}
		leftName, rightName := strings.ToLower(result[i]), strings.ToLower(result[j])
		if leftName != rightName {
			return leftName < rightName
		}
		return result[i] < result[j]
	})
	return result
}

func normalizeIndexColumn(column IndexColumn) IndexColumn {
	if column.Direction == "" {
		column.Direction = DirectionAsc
	}
	if column.Nulls == "" {
		if column.Direction == DirectionDesc {
			column.Nulls = NullsFirst
		} else {
			column.Nulls = NullsLast
		}
	}
	return column
}

func buildInclude(projection []string, keys []IndexColumn, columns map[string]ColumnModel) []string {
	keySet := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		keySet[key.Name] = struct{}{}
	}
	seen := make(map[string]struct{})
	result := make([]string, 0)
	for _, name := range projection {
		if name == "" {
			continue
		}
		if _, key := keySet[name]; key {
			continue
		}
		if _, duplicate := seen[name]; duplicate {
			continue
		}
		if len(columns) > 0 {
			if _, ok := columns[name]; !ok {
				continue
			}
		}
		seen[name] = struct{}{}
		result = append(result, name)
	}
	return result
}

func existingIndexCovers(existing []IndexModel, candidate CandidateDesign, columns map[string]ColumnModel) bool {
	requiredInclude := make(map[string]struct{}, len(candidate.Include))
	for _, column := range candidate.Include {
		requiredInclude[column] = struct{}{}
	}
	for _, index := range existing {
		if !index.Valid || index.AccessMethod != AccessMethodBTree || index.Predicate != "" || index.Expression != "" || len(index.Keys) < len(candidate.Keys) {
			continue
		}
		matches := true
		for i, candidateKey := range candidate.Keys {
			if normalizeIndexColumn(index.Keys[i]) != normalizeIndexColumn(candidateKey) {
				matches = false
				break
			}
			column := columns[candidateKey.Name]
			if i < len(index.Collations) && index.Collations[i] != "" && index.Collations[i] != column.Collation {
				matches = false
				break
			}
			if i < len(index.OperatorClasses) && index.OperatorClasses[i] != "" {
				expected := defaultBTreeOperatorClass(column.Type)
				if expected == "" || index.OperatorClasses[i] != expected {
					matches = false
					break
				}
			}
		}
		if !matches {
			continue
		}
		covered := make(map[string]struct{}, len(index.Keys)+len(index.Include))
		for _, key := range index.Keys {
			covered[key.Name] = struct{}{}
		}
		for _, column := range index.Include {
			covered[column] = struct{}{}
		}
		allIncluded := true
		for column := range requiredInclude {
			if _, ok := covered[column]; !ok {
				allIncluded = false
				break
			}
		}
		if allIncluded {
			return true
		}
	}
	return false
}

func defaultBTreeOperatorClass(typeName string) string {
	switch strings.ToLower(strings.TrimSpace(typeName)) {
	case "int2", "smallint":
		return "int2_ops"
	case "int4", "integer", "int":
		return "int4_ops"
	case "int8", "bigint":
		return "int8_ops"
	case "text", "varchar", "character varying", "char", "character":
		return "text_ops"
	case "date":
		return "date_ops"
	case "timestamp", "timestamp without time zone":
		return "timestamp_ops"
	case "timestamptz", "timestamp with time zone":
		return "timestamptz_ops"
	case "numeric", "decimal":
		return "numeric_ops"
	case "bool", "boolean":
		return "bool_ops"
	case "uuid":
		return "uuid_ops"
	default:
		return ""
	}
}

func generatedIndexName(table string, keys []IndexColumn) string {
	return generatedIndexNameWithSuffix(table, keys, "")
}

func generatedIndexNameWithSuffix(table string, keys []IndexColumn, suffix string) string {
	parts := []string{"idx", sanitizeNamePart(table)}
	for _, key := range keys {
		parts = append(parts, sanitizeNamePart(key.Name))
	}
	name := strings.Join(parts, "_") + suffix
	if utf8.RuneCountInString(name) <= 63 && len(name) <= 63 {
		return name
	}
	hash := sha256.Sum256([]byte(name))
	suffix = "_" + hex.EncodeToString(hash[:4])
	limit := 63 - len(suffix)
	for len(name) > limit {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	return name + suffix
}

func sanitizeNamePart(value string) string {
	var result strings.Builder
	for _, r := range strings.ToLower(value) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			result.WriteRune(r)
		} else {
			result.WriteByte('_')
		}
	}
	return strings.Trim(result.String(), "_")
}

// SortIndexCandidates orders results independently of discovery maps.
func SortIndexCandidates(candidates []IndexCandidate) {
	sort.SliceStable(candidates, func(i, j int) bool {
		return candidateFingerprint(candidates[i]) < candidateFingerprint(candidates[j])
	})
}

// Identity identifies a physical design independently of the displayed DDL name.
func (design CandidateDesign) Identity() string {
	parts := []string{design.Schema, design.Table, string(design.AccessMethod), design.Predicate, design.Expression, strconv.Itoa(len(design.Keys))}
	for _, key := range design.Keys {
		key = normalizeIndexColumn(key)
		parts = append(parts, key.Name, string(key.Direction), string(key.Nulls))
	}
	parts = append(parts, design.Include...)
	return analysis.SemanticID("PG.INDEX", parts...)
}

func candidateFingerprint(candidate IndexCandidate) string {
	parts := []string{candidate.Design.Schema, candidate.Design.Table, candidate.Design.Name, string(candidate.Design.AccessMethod)}
	for _, key := range candidate.Design.Keys {
		parts = append(parts, key.Name, string(key.Direction), string(key.Nulls))
	}
	parts = append(parts, candidate.Design.Include...)
	return strings.Join(parts, "\x00")
}

// ValidateCandidateColumns ensures every key and INCLUDE column exists.
func ValidateCandidateColumns(design CandidateDesign, table TableModel) error {
	known := make(map[string]struct{}, len(table.Columns))
	for _, column := range table.Columns {
		known[column.Name] = struct{}{}
	}
	for _, key := range design.Keys {
		if _, ok := known[key.Name]; !ok {
			return fmt.Errorf("index key %q does not exist on %s.%s", key.Name, table.Schema, table.Name)
		}
	}
	for _, column := range design.Include {
		if _, ok := known[column]; !ok {
			return fmt.Errorf("INCLUDE column %q does not exist on %s.%s", column, table.Schema, table.Name)
		}
	}
	return nil
}
