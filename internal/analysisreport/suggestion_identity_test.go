package analysisreport

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"sync"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisinput"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestSuggestionIdentityPreservesDistinctAndDuplicateAdvice(t *testing.T) {
	for _, tc := range []struct {
		name        string
		left, right *analysisinput.Suggestion
		want        int
	}{
		{"anonymous_summary", &analysisinput.Suggestion{Summary: "first"}, &analysisinput.Suggestion{Summary: "second"}, 2},
		{"anonymous_reason", &analysisinput.Suggestion{Summary: "review", Reason: "first reason"}, &analysisinput.Suggestion{Summary: "review", Reason: "second reason"}, 2},
		{"same_id_target", &analysisinput.Suggestion{ID: "advice", Target: &analysis.RelationRef{Schema: "public", Relation: "a"}}, &analysisinput.Suggestion{ID: "advice", Target: &analysis.RelationRef{Schema: "public", Relation: "b"}}, 2},
		{"same_id_action", &analysisinput.Suggestion{ID: "advice", Action: &analysisinput.Action{Type: analysis.ActionSQL, SQL: "SELECT 1"}}, &analysisinput.Suggestion{ID: "advice", Action: &analysisinput.Action{Type: analysis.ActionSQL, SQL: "SELECT 2"}}, 2},
		{"same_message_args", &analysisinput.Suggestion{ID: "advice", SummaryRef: &analysis.MessageRef{ID: "review", Default: "Review {{.Column}}", Args: map[string]any{"Column": "a"}}}, &analysisinput.Suggestion{ID: "advice", SummaryRef: &analysis.MessageRef{ID: "review", Default: "Review {{.Column}}", Args: map[string]any{"Column": "b"}}}, 2},
		{"same_reason_args", &analysisinput.Suggestion{ID: "advice", ReasonRef: &analysis.MessageRef{ID: "reason", Default: "Reason {{.Column}}", Args: map[string]any{"Column": "a"}}}, &analysisinput.Suggestion{ID: "advice", ReasonRef: &analysis.MessageRef{ID: "reason", Default: "Reason {{.Column}}", Args: map[string]any{"Column": "b"}}}, 2},
		{"message_equivalent_rendering", &analysisinput.Suggestion{ID: "same", Summary: "English", SummaryRef: &analysis.MessageRef{ID: "review", Default: "Review"}}, &analysisinput.Suggestion{ID: "same", Summary: "中文", SummaryRef: &analysis.MessageRef{ID: "review", Default: "Review", Args: map[string]any{}}}, 1},
		{"exact_duplicate", &analysisinput.Suggestion{Summary: "same"}, &analysisinput.Suggestion{Summary: "same"}, 1},
		{"priority_duplicate", &analysisinput.Suggestion{ID: "same", Summary: "same", Priority: 1}, &analysisinput.Suggestion{ID: "same", Summary: "same", Priority: 9}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var first []byte
			for _, suggestions := range [][]*analysisinput.Suggestion{{tc.left, tc.right}, {tc.right, tc.left}, {tc.right, tc.left, tc.left, tc.right}} {
				issue := &analysisinput.Issue{Rule: "PG.TEST", Type: "TEST", Suggestions: suggestions}
				before, _ := json.Marshal(issue)
				report := Build(&analysisinput.Result{Engine: analysis.EnginePostgreSQL, Language: "en", Issues: []*analysisinput.Issue{issue}}, "STATIC", analysis.RequestOptions{}, nil)
				if err := report.ValidateReferences(); err != nil {
					t.Fatal(err)
				}
				if len(report.Assessment.Candidates) != tc.want || len(report.Recommendations) != tc.want {
					t.Fatalf("candidates=%d recommendations=%d want=%d", len(report.Assessment.Candidates), len(report.Recommendations), tc.want)
				}
				if tc.want == 1 && report.Assessment.Candidates[0].ID != SuggestionCandidateID(IssueID(issue), tc.left) {
					t.Fatal("equivalent duplicates changed legacy identity")
				}
				if tc.name == "priority_duplicate" && report.Recommendations[0].Priority.Score != 9 {
					t.Fatalf("priority=%+v", report.Recommendations[0].Priority)
				}
				after, _ := json.Marshal(issue)
				if string(before) != string(after) {
					t.Fatal("projector mutated producer suggestions")
				}
				raw, err := json.Marshal(report)
				if err != nil {
					t.Fatal(err)
				}
				if first == nil {
					first = raw
				} else if string(first) != string(raw) {
					t.Fatal("input order or exact duplication changed public output")
				}
			}
		})
	}
}

func TestSuggestionIdentityLanguageAndLegacyCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name       string
		suggestion *analysisinput.Suggestion
		definition string
	}{
		{"id", &analysisinput.Suggestion{ID: "stable"}, ""},
		{"message", &analysisinput.Suggestion{SummaryRef: &analysis.MessageRef{ID: "stable.message", Default: "Review"}}, ":stable.message"},
		{"id_message_action", &analysisinput.Suggestion{ID: "stable", SummaryRef: &analysis.MessageRef{ID: "stable.message", Default: "Review"}, Action: &analysisinput.Action{Type: analysis.ActionSQL, SQL: "SELECT 1"}}, string(analysis.ActionSQL) + ":stable.message"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := &analysisinput.Issue{Rule: "PG.TEST", Type: "TEST", Suggestions: []*analysisinput.Suggestion{tc.suggestion}}
			parts := []string{IssueID(issue), "OPERATIONAL", tc.definition}
			if tc.suggestion.ID != "" {
				parts = append(parts, tc.suggestion.ID)
			}
			want := analysis.SemanticID("candidate", parts...)
			for _, lang := range []string{"en", "zh"} {
				tc.suggestion.Summary = map[string]string{"en": "English text", "zh": "中文描述"}[lang]
				report := Build(&analysisinput.Result{Engine: analysis.EnginePostgreSQL, Language: lang, Issues: []*analysisinput.Issue{issue}}, "STATIC", analysis.RequestOptions{}, nil)
				if err := report.ValidateReferences(); err != nil {
					t.Fatal(err)
				}
				if report.Assessment.Candidates[0].ID != want {
					t.Fatal("unambiguous legacy ID changed")
				}
			}
		})
	}
	var identity []string
	for _, lang := range []string{"en", "zh"} {
		var suggestions []*analysisinput.Suggestion
		for _, column := range []string{"a", "b"} {
			suggestions = append(suggestions, &analysisinput.Suggestion{ID: "same", Summary: map[string]string{"en": "Review ", "zh": "检查 "}[lang] + column, SummaryRef: &analysis.MessageRef{ID: "review", Default: "Review {{.Column}}", Args: map[string]any{"Column": column}}})
		}
		report := Build(&analysisinput.Result{Engine: analysis.EnginePostgreSQL, Language: lang, Issues: []*analysisinput.Issue{{Rule: "PG.TEST", Type: "TEST", Suggestions: suggestions}}}, "STATIC", analysis.RequestOptions{}, nil)
		if err := report.ValidateReferences(); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, candidate := range report.Assessment.Candidates {
			ids = append(ids, candidate.ID)
		}
		sort.Strings(ids)
		if identity == nil {
			identity = ids
		} else if !reflect.DeepEqual(identity, ids) {
			t.Fatal("rendered language changed collision IDs")
		}
	}
}

func TestSuggestionIdentityStructuredLanguageAndJSONArguments(t *testing.T) {
	for _, kind := range []string{"target", "action", "nested_message_args"} {
		t.Run(kind, func(t *testing.T) {
			var expected []string
			for _, lang := range []string{"en", "zh"} {
				var suggestions []*analysisinput.Suggestion
				for i, name := range []string{"a", "b"} {
					s := &analysisinput.Suggestion{ID: "same", Summary: lang + " summary " + name, Reason: lang + " reason " + name}
					switch kind {
					case "target":
						s.Target = &analysis.RelationRef{Schema: "public", Relation: name}
					case "action":
						s.Action = &analysisinput.Action{Type: analysis.ActionSQL, SQL: "SELECT " + name, Explanation: lang + " explanation " + name}
					case "nested_message_args":
						s.SummaryRef = &analysis.MessageRef{ID: "review", Default: "Review", Args: map[string]any{"nested": map[string]any{"column": name, "count": i + 1}}}
						s.ReasonRef = &analysis.MessageRef{ID: "reason", Default: "Reason"}
					}
					suggestions = append(suggestions, s)
				}
				for _, roundTrip := range []bool{false, true} {
					if roundTrip {
						raw, err := json.Marshal(suggestions)
						if err != nil {
							t.Fatal(err)
						}
						if err := json.Unmarshal(raw, &suggestions); err != nil {
							t.Fatal(err)
						}
					}
					issue := &analysisinput.Issue{Rule: "PG.TEST", Type: "TEST", Suggestions: suggestions}
					report := Build(&analysisinput.Result{Engine: analysis.EnginePostgreSQL, Language: lang, Issues: []*analysisinput.Issue{issue}}, "STATIC", analysis.RequestOptions{}, nil)
					if err := report.ValidateReferences(); err != nil {
						t.Fatal(err)
					}
					var got []string
					for _, candidate := range report.Assessment.Candidates {
						got = append(got, candidate.ID)
					}
					sort.Strings(got)
					if expected == nil {
						expected = got
					} else if !reflect.DeepEqual(expected, got) {
						t.Fatal("structured identity changed after language/JSON conversion")
					}
				}
			}
		})
	}
}

func BenchmarkSuggestionCandidateIDs(b *testing.B) {
	for _, count := range []int{1, 16, 256} {
		for _, collide := range []bool{false, true} {
			b.Run(fmt.Sprintf("n=%d/collide=%v", count, collide), func(b *testing.B) {
				var suggestions []*analysisinput.Suggestion
				for i := 0; i < count; i++ {
					id := fmt.Sprintf("advice-%d", i)
					if collide {
						id = "same"
					}
					suggestions = append(suggestions, &analysisinput.Suggestion{ID: id, Target: &analysis.RelationRef{Schema: "fixture", Relation: fmt.Sprintf("table_%d", i)}})
				}
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					if len(SuggestionCandidateIDs("issue", suggestions)) != count {
						b.Fatal("lost identity")
					}
				}
			})
		}
	}
}

func TestSuggestionIdentityConcurrentProjection(t *testing.T) {
	in := &analysisinput.Result{Engine: analysis.EnginePostgreSQL, Language: "en", Issues: []*analysisinput.Issue{{
		Rule: "PG.TEST", Type: "TEST", Suggestions: []*analysisinput.Suggestion{
			{ID: "same", SummaryRef: &analysis.MessageRef{ID: "review", Default: "Review {{.Column}}", Args: map[string]any{"Column": "a"}}},
			{ID: "same", SummaryRef: &analysis.MessageRef{ID: "review", Default: "Review {{.Column}}", Args: map[string]any{"Column": "b"}}},
		},
	}}}
	want, err := json.Marshal(Build(in, "STATIC", analysis.RequestOptions{}, nil))
	if err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	for i := 0; i < 8; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for j := 0; j < 20; j++ {
				report := Build(in, "STATIC", analysis.RequestOptions{}, nil)
				if err := report.ValidateReferences(); err != nil {
					t.Error(err)
					return
				}
				got, err := json.Marshal(report)
				if err != nil || string(got) != string(want) {
					t.Errorf("concurrent projection changed: %v", err)
					return
				}
			}
		}()
	}
	workers.Wait()
}

func TestSuggestionIdentityKeepsOccurrenceScope(t *testing.T) {
	var issues []*analysisinput.Issue
	for _, alias := range []string{"a", "b"} {
		issues = append(issues, &analysisinput.Issue{Rule: "PG.TEST", Type: "TEST", Targets: []analysis.SQLTarget{{Alias: alias, QueryBlockID: "qb:0"}}, Suggestions: []*analysisinput.Suggestion{{ID: "same"}}})
	}
	report := Build(&analysisinput.Result{Engine: analysis.EnginePostgreSQL, Language: "en", Issues: issues}, "STATIC", analysis.RequestOptions{}, nil)
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(report.Assessment.Candidates) != 2 || report.Assessment.Candidates[0].ID == report.Assessment.Candidates[1].ID {
		t.Fatal("separate occurrences collapsed")
	}
}
