package postgresql_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestPostgreSQLReleaseDocumentationAndAutomationContract(t *testing.T) {
	root := filepath.Join("..", "..")
	files := map[string][]string{
		"README.md": {
			"PostgreSQL 16 and 17", "postgresql.NewAnalysisAgent", "SQL_GUNYU_POSTGRES_TEST_DSN",
			"sole PostgreSQL what-if provider", "HypoPG is disabled by default", "CGO",
		},
		"README.zh-CN.md": {
			"PostgreSQL 16 和 17", "postgresql.NewAnalysisAgent", "SQL_GUNYU_POSTGRES_TEST_DSN",
			"PostgreSQL 的 what-if 仅使用 HypoPG", "HypoPG 默认关闭", "CGO",
		},
		"docs/api.md": {
			"pkg/analysis", "pkg/postgresql", "NewAnalysisAgent", "POSTGRESQL_NATIVE_HYPOPG", "HYPOPG_UNAVAILABLE", "POSTGRESQL_NATIVE_COST", "UnsupportedParameterizedSQL",
		},
		"docs/postgresql/postgresql_release.md": {
			"SUPPORTED", "DEGRADED", "UNAVAILABLE", "PostgreSQL 16.14", "PostgreSQL 17.10", "POSTGRESQL_NATIVE_COST", "CGO", "SELECT on pg_catalog", "EXPLAIN",
		},
		"tests/postgresql/README.md": {
			"sha256:92620daddcd947f8d5ab5ba66e848702fe443d87fed30c4cea8e389fd78dfc55",
			"sha256:4f736ae292687621d4dbe0d499ffd024a36bd2ee7d8ca6f2ccd4c800f047b394",
			"SQL_GUNYU_POSTGRES_TEST_DSN", "there is no separate HypoPG DSN", "disposable schema", "internal/postgresqltestenv",
		},
		"Makefile": {
			"test-postgresql:", "test-postgresql-hypopg:", "benchmark-postgresql:", "test-race:",
		},
		".github/workflows/postgresql-integration.yml": {
			"postgres:16-bookworm@sha256:92620daddcd947f8d5ab5ba66e848702fe443d87fed30c4cea8e389fd78dfc55",
			"postgres:17-bookworm@sha256:4f736ae292687621d4dbe0d499ffd024a36bd2ee7d8ca6f2ccd4c800f047b394",
			"SQL_GUNYU_POSTGRES_TEST_DSN", "test-postgresql-hypopg-missing", "test-postgresql-source-coverage-live",
		},
	}
	for name, required := range files {
		raw, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Errorf("read %s: %v", name, err)
			continue
		}
		for _, text := range required {
			if !strings.Contains(string(raw), text) {
				t.Errorf("%s omits %q", name, text)
			}
		}
		if strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml") {
			var document map[string]any
			if err := yaml.Unmarshal(raw, &document); err != nil {
				t.Errorf("parse %s as YAML: %v", name, err)
			} else if name == ".github/workflows/postgresql-integration.yml" {
				assertRequiredHypoPGMatrix(t, raw)
			}
		}
	}
}

func assertRequiredHypoPGMatrix(t *testing.T, raw []byte) {
	t.Helper()
	var workflow struct {
		Jobs map[string]struct {
			Strategy struct {
				Matrix struct {
					Include []struct{ Major int }
				}
			}
			Steps []struct {
				Run             string
				If              string
				ContinueOnError bool `yaml:"continue-on-error"`
				Env             map[string]string
			}
		}
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	matrix := workflow.Jobs["fixed-release-matrix"]
	majors := map[int]bool{}
	for _, entry := range matrix.Strategy.Matrix.Include {
		majors[entry.Major] = true
	}
	if !majors[16] || !majors[17] {
		t.Fatalf("fixed HypoPG matrix is missing a supported major: %v", majors)
	}
	missingChecked, installed := false, false
	for _, step := range matrix.Steps {
		if step.If != "" || step.ContinueOnError {
			continue
		}
		if strings.Contains(step.Run, "CREATE EXTENSION hypopg") {
			if !missingChecked {
				t.Fatal("fixed matrix must exercise missing-extension modes before installing HypoPG")
			}
			installed = true
		}
		if step.Env["SQL_GUNYU_POSTGRES_EXPECT_MAJOR"] != "${{ matrix.major }}" {
			continue
		}
		if !installed && strings.Contains(step.Run, "make test-postgresql-hypopg-missing") {
			missingChecked = true
		}
		if installed && strings.Contains(step.Run, "make test-postgresql-source-coverage-live") {
			return
		}
	}
	t.Fatal("fixed matrix must install HypoPG and run strict acceptance for each major")
}

func TestOpenAPIIncludesCommonPostgreSQLContractWithoutChangingMySQLSchemas(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := yaml.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	components, ok := document["components"].(map[string]any)
	if !ok {
		t.Fatalf("components=%T", document["components"])
	}
	schemas, ok := components["schemas"].(map[string]any)
	if !ok {
		t.Fatalf("schemas=%T", components["schemas"])
	}
	for _, name := range []string{"SQLExplainResult", "OptimizeResult", "AnalysisAnalyzeResult", "AnalysisExplainResult", "AnalysisWhatIfEvaluation", "AnalysisCostModelIdentity", "AnalysisDiagnostic", "AnalysisError"} {
		if _, exists := schemas[name]; !exists {
			t.Errorf("OpenAPI schema %s is missing", name)
		}
	}
	entrypoints, ok := document["x-go-entrypoints"].([]any)
	if !ok || len(entrypoints) < 6 {
		t.Fatalf("x-go-entrypoints=%#v", document["x-go-entrypoints"])
	}
	joined := string(raw)
	for _, signature := range []string{"(*postgresql.AnalysisAgent).Analyze", "(*postgresql.AnalysisAgent).AnalyzeStatic", "(*postgresql.AnalysisAgent).Explain"} {
		if !strings.Contains(joined, signature) {
			t.Errorf("OpenAPI entrypoint %q is missing", signature)
		}
	}
}

func TestGo122AndPinnedPostgreSQLParserContract(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, required := range []string{"go 1.22.0", "github.com/pganalyze/pg_query_go/v6 v6.1.0", "github.com/jackc/pgx/v5 v5.7.4"} {
		if !strings.Contains(text, required) {
			t.Errorf("go.mod omits compatible pinned dependency %q", required)
		}
	}
}
