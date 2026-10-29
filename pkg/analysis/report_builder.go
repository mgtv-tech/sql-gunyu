package analysis

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
)

// NewReportContext creates a deterministic report context for one provider
// request. The identity is derived from the complete validated request input.
func NewReportContext(context AnalysisContext, mode string) AnalysisContext {
	context.SQL = strings.TrimSpace(context.SQL)
	context.Mode = mode
	context.Capabilities = canonicalCapabilities(append([]CapabilityStatus(nil), context.Capabilities...))
	context.Recording = RecordingReport{
		RequestedLevel: "SUMMARY",
		EffectiveLevel: "SUMMARY",
		Status:         AnalysisStatusComplete,
		Collections:    []CollectionCount{},
		Omissions:      []Omission{},
	}
	if context.Engine == "" {
		context.Engine = EngineMySQL
	}
	if context.Profile.ID == "" {
		context.Profile.ID = "mysql/offline"
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{string(context.Engine), context.EngineVersion, context.Database, context.SQL, context.Language}, "\x00")))
	context.Identity = "analysis:" + hex.EncodeToString(sum[:16])
	return context
}

// NewReport creates an empty report whose required refs remain explicit.
func NewReport(context AnalysisContext, status AnalysisStatus) *Report {
	context.Recording.Status = status
	conclusion := "Analysis completed within the declared coverage; estimates are not runtime predictions."
	if status == AnalysisStatusPartial {
		conclusion = "Analysis completed with recorded limitations; unavailable evidence was not inferred."
	} else if status == AnalysisStatusUnsupported {
		conclusion = "Analysis is unsupported; no requested conclusion was inferred."
	}
	return &AnalyzeResult{
		SchemaVersion:   ReportSchemaVersion,
		Context:         context,
		Issues:          []*Issue{},
		Recommendations: []Recommendation{},
		Tables:          []TableSnapshot{},
		Summary: AnalysisSummary{
			Status:                status,
			CandidateDispositions: []DispositionCount{},
			Conclusion:            PlainMessage(conclusion),
		},
		Assessment: AssessmentReport{
			Coverage: CoverageReport{
				Status:         status,
				Scope:          []string{},
				PolicyIdentity: "analysis/default-v2",
				Stages:         []CheckRecord{},
				Checks:         []CheckRecord{},
				Gaps:           []Notice{},
			},
			Candidates:  []CandidateReport{},
			Evaluations: []EvaluationReport{},
			Evidence:    []EvidenceRecord{},
			Limitations: []Notice{},
			NextActions: []NextAction{},
		},
	}
}

// PlainMessage returns a rendered message without a template reference.
func PlainMessage(text string) Message {
	return Message{Text: text}
}

// RefsMessage returns a rendered message and its persistable template reference.
func RefsMessage(text string, ref MessageRef) Message {
	if ref.Default == "" {
		ref.Default = text
	}
	return Message{Text: text, Ref: ref}
}

// UncollectedTable records a relation identity without fabricating metadata.
func UncollectedTable(engine Engine, schema, name string) TableSnapshot {
	return TableSnapshot{
		ID:         TableID(engine, schema, name),
		Identity:   RelationIdentity{Schema: schema, Name: name, Kind: "TABLE"},
		References: []TableReference{},
		Structure: TableStructure{
			Status: StructureNotCollected, Scope: []string{}, Columns: []ColumnDefinition{},
			Indexes: []IndexDefinition{}, Constraints: []ConstraintDefinition{}, Limitations: []Notice{},
		},
		Statistics: TableStatistics{
			Status: StructureNotCollected, Scope: []string{}, Freshness: "UNKNOWN",
			EstimatedRows: Metric[float64]{Status: MetricUnavailable},
			DataBytes:     Metric[int64]{Status: MetricUnavailable},
			IndexBytes:    Metric[int64]{Status: MetricUnavailable},
			Columns:       []ColumnStatistics{}, Indexes: []IndexStatistics{}, Limitations: []Notice{},
		},
	}
}

// TableID creates a stable identity that preserves schema and identifier case.
func TableID(engine Engine, schema, name string) string {
	sum := sha256.Sum256([]byte(string(engine) + "\x00" + schema + "\x00" + name))
	return "table-" + hex.EncodeToString(sum[:12])
}

// EvidenceID creates a stable identity from a provider-owned source and key.
func EvidenceID(kind, key string) string {
	sum := sha256.Sum256([]byte(kind + "\x00" + key))
	return "evidence-" + hex.EncodeToString(sum[:12])
}

// NoticeFor creates a typed limitation without inferring a relationship.
func NoticeFor(code, text string, targets ...SQLTarget) Notice {
	return Notice{ID: code, Code: code, Message: PlainMessage(text), Targets: append([]SQLTarget(nil), targets...)}
}

// MarshalStable encodes a report after canonicalizing an isolated copy.
func (r *Report) MarshalStable() ([]byte, error) {
	if r == nil {
		return json.Marshal(nil)
	}
	return json.Marshal(r.Clone())
}
