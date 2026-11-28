package main

import (
	"context"
	"errors"
	"io"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

type problem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Stage   string `json:"stage,omitempty"`
	Start   int    `json:"start_line,omitempty"`
}
type finding struct {
	Line     int               `json:"line,omitempty"`
	Code     string            `json:"code"`
	Severity analysis.Severity `json:"severity"`
	Message  string            `json:"message"`
}
type plan struct {
	Rows   []analysis.NativeExplainRow    `json:"rows,omitempty"`
	Native *analysis.NativeExplainSummary `json:"native_explain,omitempty"`
}
type statement struct {
	source
	Number          int                        `json:"number"`
	Status          string                     `json:"status"`
	Issues          []finding                  `json:"issues"`
	Errors          []problem                  `json:"errors"`
	Stages          []analysis.ExecutionStage  `json:"stages,omitempty"`
	Explain         *plan                      `json:"explain,omitempty"`
	Recommendations *[]analysis.Recommendation `json:"recommendations,omitempty"`
	Limitations     []analysis.Notice          `json:"limitations,omitempty"`
	Blocking        int                        `json:"-"`
	Highest         string                     `json:"-"`
}

type summary struct {
	Status     string `json:"status"`
	Gate       string `json:"gate"`
	Recognized int    `json:"recognized"`
	Completed  int    `json:"completed"`
	Partial    int    `json:"partial"`
	Failed     int    `json:"failed"`
	Issues     int    `json:"issues"`
	Blocking   int    `json:"blocking_issues"`
}
type batch struct {
	Version    string      `json:"schema_version"`
	Mode       string      `json:"mode"`
	Dialect    string      `json:"dialect"`
	Input      string      `json:"input"`
	FailOn     string      `json:"fail_on"`
	Summary    summary     `json:"summary"`
	Statements []statement `json:"statements"`
	Errors     []problem   `json:"errors"`
}

func (c options) problem(code, stage string, line int) problem {
	message := errorText[code]
	if message == "" {
		message = "The analysis stage did not complete."
	}
	return problem{code, tr(c.lang, message), stage, line}
}

func (c options) project(src source, number int, r *analysis.AnalyzeResult, err error) statement {
	s := statement{source: src, Number: number, Status: "FAILED", Issues: []finding{}, Errors: []problem{}}
	var available bool
	if r != nil {
		// Older SDK reports can carry evidence without execution metadata.
		// Keep that evidence while leaving completion indeterminate.
		available = r.Execution == nil && (r.Summary.Status != "" || len(r.Issues) > 0 || len(r.Recommendations) > 0)
		if e := r.Execution; e != nil {
			available = e.ReportStatus == analysis.ReportStatusAvailable
			if c.mode == "analyze" {
				s.Stages = e.Stages
			}
			for _, stage := range e.Stages {
				if stage.Status == "FAILED" || stage.Status == "PARTIAL" {
					p := c.problem(stage.ReasonCode, stage.ID, src.Start)
					if stage.Message != nil && stage.Message.Text != "" {
						p.Message = stage.Message.Text
					}
					s.Errors = append(s.Errors, p)
				}
			}
		}
		if c.mode == "analyze" && r.Explain != nil && (r.Explain.NativeExplain != nil || len(r.Explain.Rows) > 0) {
			s.Explain = &plan{Rows: r.Explain.Rows, Native: r.Explain.NativeExplain}
		}
	}
	if available {
		s.Status = "PARTIAL"
		if err == nil && r.Execution != nil && r.Execution.Status == analysis.ExecutionStatusCompleted {
			s.Status = "COMPLETED"
		}
		max := -1
		for _, i := range r.Issues {
			if i == nil {
				continue
			}
			message := i.Description.Text
			if message == "" {
				message = i.Message
			}
			f := finding{Code: i.Code, Severity: i.Severity, Message: message}
			if i.Location != nil && i.Location.Line > 0 && src.Start+i.Location.Line-1 <= src.End {
				f.Line = src.Start + i.Location.Line - 1
			}
			s.Issues = append(s.Issues, f)
			if i.Severity.Level() > max {
				max = i.Severity.Level()
				s.Highest = i.Severity.String()
			}
			if c.gate != "none" && i.Severity >= c.threshold {
				s.Blocking++
			}
		}
		if c.mode == "analyze" {
			s.Limitations = r.Assessment.Limitations
			// A skipped evaluation is distinct from an evaluated empty set.
			if s.Status == "COMPLETED" || len(r.Recommendations) > 0 || stageCompleted(s.Stages, "COST") {
				recs := reportRecommendations(r.Recommendations)
				s.Recommendations = &recs
			}
		}
	}
	if err != nil {
		code, stage := "ANALYSIS_ERROR", ""
		var ae *analysis.AnalysisError
		if errors.As(err, &ae) {
			code, stage = string(ae.Code), string(ae.Stage)
		}
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			code = "TIMEOUT"
		case errors.Is(err, context.Canceled):
			code = "CANCELLED"
		}
		s.Errors = append(s.Errors, c.problem(code, stage, src.Start))
	}
	if s.Status != "COMPLETED" && len(s.Errors) == 0 {
		s.Errors = append(s.Errors, c.problem("INCOMPLETE_ANALYSIS", "", src.Start))
	}
	return s
}

func reportRecommendations(input []analysis.Recommendation) []analysis.Recommendation {
	recs := append([]analysis.Recommendation{}, input...)
	for j := range recs {
		recs[j].Actions = append([]analysis.RecommendedAction{}, recs[j].Actions...)
		for k := range recs[j].Actions {
			a := &recs[j].Actions[k]
			if a.Execution.Availability != "AVAILABLE" {
				a.Execution.SQL = ""
			}
			// Statement may itself contain advisory DDL. Delivery uses Execution.SQL.
			a.Statement = nil
		}
	}
	return recs
}

func stageCompleted(stages []analysis.ExecutionStage, id string) bool {
	for _, s := range stages {
		if s.ID == id {
			return s.Status == analysis.ExecutionStatusCompleted
		}
	}
	return false
}

type analyzer interface {
	Analyze(context.Context, string, ...analysis.RequestOption) (*analysis.AnalyzeResult, error)
	AnalyzeStatic(context.Context, string, ...analysis.RequestOption) (*analysis.AnalyzeResult, error)
}

func (c options) analyze(ctx context.Context, a analyzer, src source, n int) statement {
	call := a.AnalyzeStatic
	if c.mode == "analyze" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
		call = a.Analyze
	}
	r, err := call(ctx, src.SQL, analysis.WithLanguage(c.lang))
	if ctx.Err() != nil {
		err = errors.Join(err, ctx.Err())
	}
	return c.project(src, n, r, err)
}

func audit(ctx context.Context, c options, in io.Reader, a analyzer) (batch, int) {
	b := batch{Version: "sql-gunyu-cli/v1", Mode: c.mode, Dialect: c.dialect, Input: c.input, FailOn: c.gate, Statements: []statement{}, Errors: []problem{}}
	scanner := newLexer(in, c.dialect)
	for {
		if ctx.Err() != nil {
			b.Errors = append(b.Errors, c.problem("CANCELLED", "INPUT", scanner.line))
			break
		}
		src, code := scanner.next()
		if ctx.Err() != nil {
			code = "CANCELLED"
		}
		if code != "" {
			b.Errors = append(b.Errors, c.problem(code, "INPUT", src.Start))
			break
		}
		if src.SQL == "" {
			break
		}
		s := c.analyze(ctx, a, src, len(b.Statements)+1)
		b.Statements = append(b.Statements, s)
		b.Summary.Issues += len(s.Issues)
		b.Summary.Blocking += s.Blocking
		switch s.Status {
		case "COMPLETED":
			b.Summary.Completed++
		case "PARTIAL":
			b.Summary.Partial++
		case "FAILED":
			b.Summary.Failed++
		}
	}
	b.Summary.Recognized = len(b.Statements)
	if len(b.Statements) == 0 && len(b.Errors) == 0 {
		b.Errors = append(b.Errors, c.problem("EMPTY_INPUT", "INPUT", 1))
	}
	if len(b.Errors) > 0 || b.Summary.Completed != b.Summary.Recognized {
		b.Summary.Status, b.Summary.Gate = "INCOMPLETE", "INDETERMINATE"
		return b, 2
	}
	b.Summary.Status = "COMPLETED"
	if b.Summary.Blocking > 0 {
		b.Summary.Gate = "BLOCKED"
		return b, 1
	}
	b.Summary.Gate = "PASSED"
	return b, 0
}
