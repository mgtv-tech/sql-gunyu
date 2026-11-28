package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql"
)

var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

type options struct {
	mode, dialect, input, out, format, gate, lang, dsn string
	threshold                                          analysis.Severity
	timeout                                            time.Duration
}

func flags(mode string, c *options, dsnEnv, duration *string) *flag.FlagSet {
	f := flag.NewFlagSet(mode, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&c.dialect, "dialect", "", "mysql | postgresql (required)")
	f.StringVar(&c.input, "in", "", "UTF-8 SQL file, or - for stdin (required)")
	f.StringVar(&c.out, "out", "", "report file (required)")
	f.StringVar(&c.format, "format", "", "html | json (default from output extension)")
	f.StringVar(&c.gate, "fail-on", "ERROR", "INFO | NOTICE | WARNING | ERROR | CRITICAL | none")
	f.StringVar(&c.lang, "lang", "en", "en | zh")
	if mode == "analyze" {
		f.StringVar(&c.dsn, "dsn", "", "driver DSN (visible in process arguments)")
		f.StringVar(dsnEnv, "dsn-env", "", "environment variable holding the DSN")
		f.StringVar(duration, "timeout", "15s", "initial connection and per-statement deadline")
	}
	return f
}

func (c *options) validate(f *flag.FlagSet, env, duration string) error {
	explicit := map[string]bool{}
	f.Visit(func(v *flag.Flag) { explicit[v.Name] = true })
	if f.NArg() != 0 {
		return errors.New("unexpected positional argument")
	}
	if c.dialect != "mysql" && c.dialect != "postgresql" {
		return errors.New("--dialect requires mysql or postgresql")
	}
	if c.input == "" {
		return errors.New("--in requires a file path or -")
	}
	if c.out == "" || c.out == "-" {
		return errors.New("--out requires a file path")
	}
	ext := strings.ToLower(filepath.Ext(c.out))
	if !explicit["format"] {
		switch ext {
		case "", ".html":
			c.format = "html"
		case ".json":
			c.format = "json"
		default:
			return errors.New("--format is required for this --out extension")
		}
	}
	if c.format != "html" && c.format != "json" {
		return errors.New("--format requires html or json")
	}
	if (ext == ".html" || ext == ".json") && ext != "."+c.format {
		return errors.New("--format conflicts with --out extension")
	}
	if c.lang != "en" && c.lang != "zh" {
		return errors.New("--lang requires en or zh")
	}
	if c.gate != "none" {
		var valid bool
		for i := analysis.SeverityInfo; i <= analysis.SeverityCritical; i++ {
			if i.String() == c.gate {
				c.threshold = i
				valid = true
				break
			}
		}
		if !valid {
			return errors.New("invalid --fail-on threshold")
		}
	}
	if c.mode == "lint" {
		return nil
	}
	timeout, err := time.ParseDuration(duration)
	if err != nil || timeout <= 0 {
		return errors.New("--timeout requires a positive duration")
	}
	c.timeout = timeout
	if explicit["dsn"] && explicit["dsn-env"] {
		return errors.New("--dsn and --dsn-env are mutually exclusive")
	}
	if !explicit["dsn"] {
		if !explicit["dsn-env"] {
			env = "SQL_GUNYU_MYSQL_DSN"
			if c.dialect == "postgresql" {
				env = "SQL_GUNYU_POSTGRES_DSN"
			}
		}
		if env == "" {
			return errors.New("--dsn-env requires a variable name")
		}
		c.dsn = os.Getenv(env)
	}
	if strings.TrimSpace(c.dsn) == "" {
		return errors.New("missing DSN from --dsn or its environment variable")
	}
	return nil
}

type connectedAgent interface {
	analysis.Agent
	Connect(context.Context) error
}

func openAgent(ctx context.Context, c options) (analysis.Agent, error) {
	var a connectedAgent
	var err error
	if c.dialect == "mysql" {
		a, err = mysql.NewAgent(ctx, c.dsn)
	} else {
		a, err = postgresql.NewAnalysisAgent(ctx, c.dsn)
	}
	if err != nil {
		return nil, errors.New("could not initialize agent (check --dialect and DSN configuration)")
	}
	if c.mode == "analyze" {
		if err := a.Connect(ctx); err != nil {
			a.Close()
			return nil, errors.New("could not connect (check dialect, credentials, network and --timeout)")
		}
	}
	return a, nil
}

func prepareOutput(in *os.File, out string) (*os.File, error) {
	input, err := in.Stat()
	if err != nil {
		return nil, err
	}
	if input.IsDir() {
		return nil, fmt.Errorf("input %s is a directory", in.Name())
	}
	dest, err := os.Stat(out)
	switch {
	case err == nil:
		if os.SameFile(input, dest) {
			return nil, errors.New("--in and --out refer to the same file")
		}
		if !dest.Mode().IsRegular() {
			return nil, errors.New("--out requires a regular file")
		}
	case !os.IsNotExist(err):
		return nil, err
	}
	return os.CreateTemp(filepath.Dir(out), ".sql-gunyu-*")
}

func run(ctx context.Context, args []string, stdin *os.File, stdout, stderr io.Writer) int {
	if len(args) == 1 {
		switch args[0] {
		case "--help", "-h":
			fmt.Fprintln(stdout, "Usage: sql-gunyu lint|analyze --dialect mysql|postgresql --in FILE|- --out REPORT\nUse lint --help or analyze --help for options.  --version prints the CLI version.")
			return 0
		case "--version":
			fmt.Fprintln(stdout, "sql-gunyu", version)
			return 0
		}
	}
	if len(args) == 0 || (args[0] != "lint" && args[0] != "analyze") {
		fmt.Fprintln(stderr, "expected lint or analyze (see --help)")
		return 2
	}
	c := options{mode: args[0]}
	var env, duration string
	f := flags(c.mode, &c, &env, &duration)
	if err := f.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(stdout, "%s sql-gunyu %s [options]\n", tr(c.lang, "Usage"), c.mode)
			f.VisitAll(func(v *flag.Flag) { v.Usage = tr(c.lang, v.Usage) })
			f.SetOutput(stdout)
			f.PrintDefaults()
			return 0
		}
		// A flag parser error can contain untrusted arguments or a DSN.
		// Name known options only: a malformed unknown argument can be a secret.
		for _, name := range []string{"dialect", "in", "out", "format", "fail-on", "lang", "dsn", "dsn-env", "timeout"} {
			if strings.HasSuffix(err.Error(), ": -"+name) {
				fmt.Fprintf(stderr, "%s --%s (%s --help)\n", tr(c.lang, "Invalid option"), name, c.mode)
				return 2
			}
		}
		fmt.Fprintf(stderr, "%s (%s --help)\n", tr(c.lang, "Invalid command option"), c.mode)
		return 2
	}
	if err := c.validate(f, env, duration); err != nil {
		fmt.Fprintln(stderr, tr(c.lang, err.Error()))
		return 2
	}
	in := stdin
	if c.input != "-" {
		file, err := os.Open(c.input)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		defer file.Close()
		in = file
	}
	tmp, err := prepareOutput(in, c.out)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", c.out, err)
		return 2
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	connectCtx := ctx
	cancelConnect := func() {}
	if c.mode == "analyze" {
		connectCtx, cancelConnect = context.WithTimeout(ctx, c.timeout)
	}
	a, err := openAgent(connectCtx, c)
	cancelConnect()
	if err != nil && ctx.Err() == nil {
		fmt.Fprintln(stderr, tr(c.lang, err.Error()))
		return 2
	}
	if a != nil {
		defer a.Close()
	}
	// An inherited stdin can be a blocking descriptor that Close cannot
	// interrupt. Let the report reader finish even while its producer waits.
	var reader io.Reader = in
	info, err := in.Stat()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if !info.Mode().IsRegular() && ctx.Err() == nil {
		pr, pw := io.Pipe()
		go func() { _, err := io.Copy(pw, in); pw.CloseWithError(err) }()
		stop := context.AfterFunc(ctx, func() { pr.CloseWithError(ctx.Err()) })
		defer stop()
		defer pr.Close()
		reader = pr
	}
	b, code := audit(ctx, c, reader, a)
	if err := publish(tmp, c, b); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", c.out, err)
		return 2
	}
	fmt.Fprintf(stderr, "%s: %s / %s (%d %s, %d %s)\n", c.out, tr(c.lang, b.Summary.Status), tr(c.lang, b.Summary.Gate), b.Summary.Recognized, tr(c.lang, "statements"), b.Summary.Issues, tr(c.lang, "findings"))
	return code
}

func publish(tmp *os.File, c options, b batch) error {
	if err := render(tmp, c, b); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), c.out)
}
