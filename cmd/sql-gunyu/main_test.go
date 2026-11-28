package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/stretchr/testify/require"
)

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}
func TestLintMatchesOfflineSDK(t *testing.T) {
	ctx := context.Background()
	sql := "SELECT id FROM users WHERE id = NULL"
	for _, dialect := range []string{"mysql", "postgresql"} {
		t.Run(dialect, func(t *testing.T) {
			t.Setenv("SQL_GUNYU_MYSQL_DSN", "invalid:secret")
			t.Setenv("SQL_GUNYU_POSTGRES_DSN", "invalid:secret")
			dir := t.TempDir()
			in := filepath.Join(dir, "queries.sql")
			out := filepath.Join(dir, "report.json")
			require.NoError(t, os.WriteFile(in, []byte("-- input\n"+sql+";"), 0600))
			c := options{mode: "lint", dialect: dialect}
			a, err := openAgent(ctx, c)
			require.NoError(t, err)
			defer a.Close()
			result, err := a.AnalyzeStatic(ctx, sql+";", analysis.WithLanguage("zh"))
			require.NoError(t, err)
			var stdout, stderr bytes.Buffer
			rc := run(ctx, []string{"lint", "--dialect", dialect, "--in", in, "--out", out, "--lang", "zh"}, nil, &stdout, &stderr)
			require.Equal(t, 1, rc)
			require.Empty(t, stdout.String())
			require.Contains(t, stderr.String(), out)
			body := readFile(t, out)
			require.NotContains(t, body, "invalid:secret")
			var b batch
			require.NoError(t, json.Unmarshal([]byte(body), &b))
			require.Equal(t, 1, b.Summary.Completed)
			require.Len(t, b.Statements, 1)
			s := b.Statements[0]
			require.Equal(t, 2, s.Start)
			require.Equal(t, 2, s.End)
			require.Len(t, s.Issues, len(result.Issues))
			for j, i := range result.Issues {
				require.Equal(t, i.Code, s.Issues[j].Code)
				require.Equal(t, i.Severity, s.Issues[j].Severity)
				require.Equal(t, i.Description.Text, s.Issues[j].Message)
			}
			require.NotEmpty(t, s.Issues)
			require.Nil(t, s.Explain)
			require.NoError(t, os.WriteFile(in, []byte(";; -- comment"), 0600))
			rc = run(ctx, []string{"lint", "--dialect", dialect, "--in", in, "--out", out, "--fail-on", "none"}, nil, &stdout, &stderr)
			require.Equal(t, 2, rc)
			require.Contains(t, readFile(t, out), "EMPTY_INPUT")
		})
	}
}

func TestDSNSourcesAndValidation(t *testing.T) {
	for _, d := range []string{"mysql", "postgresql"} {
		def := "SQL_GUNYU_MYSQL_DSN"
		if d == "postgresql" {
			def = "SQL_GUNYU_POSTGRES_DSN"
		}
		t.Setenv(def, "default-secret")
		t.Setenv("CUSTOM_DSN", "custom-secret")
		t.Setenv("EMPTY_DSN", "")
		for _, tt := range []struct {
			args []string
			want string
		}{
			{nil, "default-secret"}, {[]string{"--dsn-env", "CUSTOM_DSN"}, "custom-secret"}, {[]string{"--dsn", "direct-secret"}, "direct-secret"},
			{[]string{"--dsn", "direct-secret", "--dsn-env", "CUSTOM_DSN"}, ""}, {[]string{"--dsn-env", "EMPTY_DSN"}, ""}, {[]string{"--dsn="}, ""}, {[]string{"--dsn-env="}, ""},
		} {
			c := options{mode: "analyze"}
			var env, duration string
			f := flags(c.mode, &c, &env, &duration)
			require.NoError(t, f.Parse(append([]string{"--in", "-", "--out", "report", "--dialect", d}, tt.args...)))
			err := c.validate(f, env, duration)
			if tt.want == "" {
				require.Error(t, err)
				require.NotContains(t, err.Error(), "secret")
			} else {
				require.NoError(t, err)
				require.Equal(t, tt.want, c.dsn)
				require.Equal(t, 15*time.Second, c.timeout)
				require.Equal(t, "html", c.format)
			}
		}
	}
}

func TestPreflightPreservesExistingFiles(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "q.sql")
	out := filepath.Join(dir, "r.html")
	require.NoError(t, os.WriteFile(in, []byte("SELECT 1"), 0600))
	require.NoError(t, os.WriteFile(out, []byte("previous"), 0600))
	alias := filepath.Join(dir, "link")
	require.NoError(t, os.Link(in, alias))
	for _, tt := range []struct {
		mode string
		args []string
	}{
		{"lint", []string{"--out", in}}, {"lint", []string{"--out", alias}}, {"lint", []string{"--out", dir}}, {"lint", []string{"--format", "json"}},
		{"lint", []string{"--timeout", "1s"}}, {"lint", []string{"--dsn", "fake-secret"}}, {"lint", []string{"--dsn-env", "CUSTOM"}},
		{"analyze", []string{"--dsn", "%fake-secret"}}, {"analyze", []string{"--dsn", "fake-secret", "--timeout", "0s"}},
		{"lint", []string{"--out", filepath.Join(dir, "missing", "report.json")}}, {"lint", []string{"--in", filepath.Join(dir, "missing")}},
	} {
		var stdout, stderr bytes.Buffer
		args := append([]string{tt.mode, "--dialect", "mysql", "--in", in, "--out", out}, tt.args...)
		require.Equal(t, 2, run(context.Background(), args, nil, &stdout, &stderr))
		require.Empty(t, stdout.String())
		require.NotContains(t, stderr.String(), "fake-secret")
		require.NotEmpty(t, stderr.String())
		require.Equal(t, "previous", readFile(t, out))
		require.Equal(t, "SELECT 1", readFile(t, in))
	}
	// A failed replacement must leave the directory and its previous contents intact.
	tmp, err := os.CreateTemp(dir, ".sql-gunyu-")
	require.NoError(t, err)
	defer os.Remove(tmp.Name())
	require.Error(t, publish(tmp, options{format: "json", out: dir}, batch{}))
	require.Equal(t, "previous", readFile(t, out))
}

func TestHelpVersion(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"--version"}, {"lint", "--help"}, {"analyze", "--help"}} {
		var out, err bytes.Buffer
		require.Zero(t, run(context.Background(), args, nil, &out, &err))
		require.NotEmpty(t, out.String())
		require.Empty(t, err.String())
	}
}

func TestCancelledStdinDeliversReport(t *testing.T) {
	r, w, err := os.Pipe()
	require.NoError(t, err)
	defer r.Close()
	defer w.Close()
	out := filepath.Join(t.TempDir(), "r.json")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"lint", "--in", "-", "--out", out, "--dialect", "mysql"}, r, &bytes.Buffer{}, &bytes.Buffer{})
	}()
	// More than a pipe buffer forces the first completed statement through the
	// scanner while keeping the writer open and the next statement unfinished.
	_, err = w.WriteString("SELECT 1;\nSELECT '" + strings.Repeat("x", 1<<20))
	require.NoError(t, err)
	cancel()
	select {
	case rc := <-done:
		require.Equal(t, 2, rc)
	case <-time.After(3 * time.Second):
		t.Fatal("CLI waited for EOF after cancellation")
	}
	var b batch
	require.NoError(t, json.Unmarshal([]byte(readFile(t, out)), &b))
	require.Equal(t, 1, b.Summary.Completed)
	require.Equal(t, "CANCELLED", b.Errors[0].Code)
}

func TestInvalidConnectionSourceNeverPublishesOrEchoes(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "q.sql")
	require.NoError(t, os.WriteFile(in, []byte("SELECT 1"), 0600))
	for _, dialect := range []string{"mysql", "postgresql"} {
		dsn := "%broken:FAKE_PASSWORD"
		env := "SQL_GUNYU_MYSQL_DSN"
		if dialect == "postgresql" {
			env = "SQL_GUNYU_POSTGRES_DSN"
		}
		t.Setenv(env, dsn)
		t.Setenv("CUSTOM_DSN", dsn)
		for _, format := range []string{"html", "json"} {
			out := filepath.Join(dir, "existing."+format)
			require.NoError(t, os.WriteFile(out, []byte("previous"), 0600))
			for _, extra := range [][]string{nil, {"--dsn-env", "CUSTOM_DSN"}, {"--dsn", dsn}} {
				var stdout, stderr bytes.Buffer
				args := append([]string{"analyze", "--dialect", dialect, "--in", in, "--out", out}, extra...)
				require.Equal(t, 2, run(context.Background(), args, nil, &stdout, &stderr))
				require.Empty(t, stdout.String())
				require.NotContains(t, stderr.String(), "FAKE_PASSWORD")
				require.Equal(t, "previous", readFile(t, out))
				files, err := filepath.Glob(filepath.Join(dir, ".sql-gunyu-*"))
				require.NoError(t, err)
				require.Empty(t, files)
			}
		}
	}
}

func TestFailedReportWriteKeepsPreviousReport(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "report.json")
	require.NoError(t, os.WriteFile(out, []byte("previous"), 0600))
	tmp, err := os.CreateTemp(dir, ".sql-gunyu-")
	require.NoError(t, err)
	require.NoError(t, tmp.Close())
	require.Error(t, publish(tmp, options{out: out, format: "json"}, batch{}))
	require.Equal(t, "previous", readFile(t, out))
}

func TestOutputFormatSelection(t *testing.T) {
	for _, tt := range []struct{ path, arg, want string }{
		{"report", "", "html"}, {"report.HTML", "", "html"}, {"report.json", "", "json"}, {"report.any", "json", "json"}, {"report.any", "", ""}, {"report.json", "html", ""},
	} {
		c := options{mode: "lint"}
		var env, dur string
		f := flags(c.mode, &c, &env, &dur)
		args := []string{"--dialect", "mysql", "--in", "-", "--out", tt.path}
		if tt.arg != "" {
			args = append(args, "--format", tt.arg)
		}
		require.NoError(t, f.Parse(args))
		err := c.validate(f, env, dur)
		if tt.want == "" {
			require.Error(t, err)
		} else {
			require.NoError(t, err)
			require.Equal(t, tt.want, c.format)
		}
	}
}
