package analysis

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestOpenAPIPublicResultContract(t *testing.T) {
	raw, err := os.ReadFile("../../docs/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	const schemaPrefix = "#/components/schemas/"
	var doc struct {
		Entrypoints []struct {
			Signature string `yaml:"signature"`
			Schema    string `yaml:"responseSchema"`
		} `yaml:"x-go-entrypoints"`
		Components struct {
			Schemas map[string]struct {
				Required   []string                  `yaml:"required"`
				Properties map[string]map[string]any `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, engine := range []struct {
		receiver string
		option   string
	}{
		{"(*mysql.Agent)", "mysql.RequestOption"},
		{"(*postgresql.AnalysisAgent)", "analysis.RequestOption"},
	} {
		for _, method := range []struct{ name, result, schema string }{
			{"Analyze", "AnalyzeResult", "AnalysisReport"},
			{"AnalyzeStatic", "AnalyzeResult", "AnalysisReport"},
			{"Explain", "ExplainResult", "AnalysisExplainResult"},
		} {
			signature := engine.receiver + "." + method.name +
				"(context.Context, string, ..." + engine.option + ") (*analysis." + method.result + ", error)"
			count := 0
			for _, entry := range doc.Entrypoints {
				if entry.Signature == signature {
					count++
					if entry.Schema != schemaPrefix+method.schema {
						t.Errorf("%s references %q, want %s", signature, entry.Schema, method.schema)
					}
				}
			}
			if count != 1 {
				t.Errorf("found %d entrypoints for %s, want one", count, signature)
			}
		}
	}
	for _, field := range []struct{ model, name, ref string }{
		{"AnalysisReport", "execution", "ExecutionReport"},
		{"AnalysisReport", "explain", "AnalysisExplainResult"},
		{"AnalysisReport", "assessment", "AssessmentReport"},
		{"AnalysisExplainResult", "execution", "ExecutionReport"},
	} {
		property := doc.Components.Schemas[field.model].Properties[field.name]
		if property["$ref"] != schemaPrefix+field.ref {
			t.Errorf("%s.%s references %v, want %s", field.model, field.name, property["$ref"], field.ref)
		}
	}
	version, _ := doc.Components.Schemas["AnalysisReport"].Properties["schema_version"]["enum"].([]any)
	if !slices.Equal(version, []any{ReportSchemaVersion}) {
		t.Errorf("AnalysisReport schema versions are %v, want [%s]", version, ReportSchemaVersion)
	}
	for _, model := range []struct {
		name  string
		value any
	}{
		{"AnalysisReport", AnalyzeResult{}},
		{"AnalysisExplainResult", ExplainResult{}},
		{"ExecutionReport", *failureExecution()},
		{"NativeExplainRow", NativeExplainRow{}},
		{"ReportIssue", Issue{}},
		{"MetricComparison", MetricComparison{}},
		{"AssessmentReport", AssessmentReport{}},
		{"Recommendation", Recommendation{}},
		{"IntegerMetric", Metric[int64]{}},
		{"NumberMetric", Metric[float64]{}},
	} {
		t.Run(model.name, func(t *testing.T) {
			schema, ok := doc.Components.Schemas[model.name]
			if !ok {
				t.Fatalf("missing schema %s", model.name)
			}
			data, err := json.Marshal(model.value)
			if err != nil {
				t.Fatal(err)
			}
			var object map[string]json.RawMessage
			if err := json.Unmarshal(data, &object); err != nil {
				t.Fatal(err)
			}
			if len(schema.Required) != len(object) {
				t.Errorf("required fields %v differ from JSON %s", schema.Required, data)
			}
			typ := reflect.TypeOf(model.value)
			for i := 0; i < typ.NumField(); i++ {
				field := typ.Field(i)
				name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
				property, documented := schema.Properties[name]
				if name == "-" {
					if documented || slices.Contains(schema.Required, name) {
						t.Errorf("internal Go field %s is documented", field.Name)
					}
					continue
				}
				if !documented {
					t.Errorf("JSON field %q is missing from the schema", name)
					continue
				}
				value, emitted := object[name]
				if slices.Contains(schema.Required, name) != emitted {
					t.Errorf("required flag for %q differs from JSON presence", name)
				}
				if string(value) == "null" && property["nullable"] != true {
					t.Errorf("schema for %q does not allow JSON null", name)
				}
			}
		})
	}
}
