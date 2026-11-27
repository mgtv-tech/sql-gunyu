//go:build soak

// MySQL soak runs opt-in analysis workloads without executing supplied SQL.
package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	sqldriver "database/sql/driver"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	_ "net/http/pprof"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	driver "github.com/go-sql-driver/mysql"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	mysql "github.com/mgtv-tech/sql-gunyu/pkg/mysql"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	kit "github.com/mgtv-tech/sql-gunyu/tests/soak/internal/soakkit"
	"gopkg.in/yaml.v3"
)

type workload struct {
	Cases []struct{ ID, SQL string } `yaml:"cases"`
}
type runner struct {
	a           *mysql.Agent
	monitor     *sql.DB
	rec         *kit.Recorder
	out, schema string
	duration    time.Duration
	concurrency int
	seq         atomic.Uint64
	phase       atomic.Value
	failures    atomic.Uint64
	canaries    map[string]canarySignature
	gcPoints    []kit.Point
	start       time.Time
	loadGate    sync.RWMutex
	failMu      sync.Mutex
	failedKinds map[string]bool
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "soak failed:", err)
		os.Exit(1)
	}
}
func run() error {
	duration := flag.Duration("duration", 150*time.Minute, "total waveform duration")
	concurrency := flag.Int("concurrency", 12, "steady workers")
	interval := flag.Duration("sample-interval", 15*time.Second, "resource sampling cadence")
	fast := flag.Bool("fast-ttl", false, "shorten cache TTLs for diagnostic runs only")
	out := flag.String("out", "", "absolute artifact directory under /tmp/sql-gunyu-soak-mysql-*")
	addr := flag.String("pprof-addr", "127.0.0.1:6069", "loopback pprof address; empty disables")
	canonical := flag.String("workload", "tests/mysql/workloads/canonical.yaml", "canonical YAML")
	canaryProbe := flag.Bool("canary-probe", false, "diagnose canary stability across metadata invalidation")
	reportOnly := flag.Bool("report-only", false, "regenerate report from existing output without database access")
	flag.Parse()
	if *reportOnly {
		return generateReport(*out)
	}
	if *duration < time.Minute || *concurrency < 1 || *interval <= 0 {
		return errors.New("invalid duration/concurrency/interval")
	}
	if !strings.HasPrefix(filepath.Clean(*out), "/tmp/sql-gunyu-soak-mysql-") {
		return errors.New("output must be under approved /tmp prefix")
	}
	if err := os.MkdirAll(*out, 0700); err != nil {
		return err
	}
	rec, err := kit.New(filepath.Join(*out, "telemetry.jsonl"))
	if err != nil {
		return err
	}
	defer rec.Close()
	b, err := os.ReadFile(*canonical)
	if err != nil {
		return err
	}
	var w workload
	if yaml.Unmarshal(b, &w) != nil {
		return errors.New("invalid workload YAML")
	}
	wanted := map[string]bool{"GC-J1-01": true, "GC-J2-01": true, "GC-O1-01": true, "GC-Q1-01": true, "GC-Q2-01": true, "GC-S5-01": true, "GCX-SG-01": true, "GCX-DML-01": true, "GCX-DML-02": true, "GC-S1-01": true}
	var hot []string
	for _, c := range w.Cases {
		if wanted[c.ID] {
			hot = append(hot, c.SQL)
		}
	}
	if len(hot) != len(wanted) {
		return errors.New("missing canonical cases")
	}
	dsn := os.Getenv("SQL_GUNYU_MYSQL_TEST_DSN")
	cfg, err := driver.ParseDSN(dsn)
	if err != nil || dsn == "" {
		return errors.New("missing or invalid runtime DSN")
	}
	if cfg.DBName != "sql_gunyu_soak_test" && cfg.DBName != "test_gunyu" {
		return errors.New("schema is not allowlisted disposable schema")
	}
	cfg.MultiStatements = false
	cfg.AllowAllFiles = false
	connector, err := driver.NewConnector(cfg)
	if err != nil {
		return errors.New("monitor connector invalid")
	}
	monitor := sql.OpenDB(connector)
	monitor.SetMaxOpenConns(1)
	monitor.SetMaxIdleConns(1)
	defer monitor.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var version string
	if err = monitor.QueryRowContext(ctx, "SELECT VERSION()").Scan(&version); err != nil {
		return errors.New("monitor connection failed")
	}
	if !strings.HasPrefix(version, "8.") {
		return errors.New("this workload requires MySQL 8")
	}
	base := kit.Read()
	tc := db.DefaultTableInfoCacheConfig()
	oc := cost.DefaultOptimizationCacheConfig()
	oc.PersistencePath = filepath.Join(*out, "optimization-cache.json")
	if *fast {
		tc.BaseTTL = time.Minute
		tc.SampleTTL = 30 * time.Second
		tc.SweepInterval = 5 * time.Second
		oc.TTL = time.Minute
	}
	a, err := mysql.NewAgent(context.Background(), dsn, mysql.WithTableInfoCacheConfig(tc), mysql.WithOptimizationCacheConfig(oc))
	if err != nil {
		return errors.New("Agent creation failed")
	}
	defer a.Close()
	var server *http.Server
	var serveWG sync.WaitGroup
	if *addr != "" {
		host, _, e := net.SplitHostPort(*addr)
		if e != nil || host != "127.0.0.1" {
			return errors.New("pprof must bind IPv4 loopback")
		}
		ln, e := net.Listen("tcp", *addr)
		if e != nil {
			return errors.New("pprof listen failed")
		}
		server = &http.Server{ReadHeaderTimeout: 5 * time.Second}
		serveWG.Add(1)
		go func() { defer serveWG.Done(); _ = server.Serve(ln) }()
	}
	r := &runner{a: a, monitor: monitor, rec: rec, out: *out, schema: cfg.DBName, duration: *duration, concurrency: *concurrency, start: time.Now(), canaries: map[string]canarySignature{}}
	r.phase.Store("warmup")
	rec.Event(map[string]any{"kind": "config", "version": version, "go": runtime.Version(), "cpus": runtime.NumCPU(), "duration_seconds": duration.Seconds(), "concurrency": *concurrency, "fast_ttl": *fast, "baseline": base, "hot_sql_count": len(hot), "workload_sha256": fmt.Sprintf("%x", sha256.Sum256(b))})
	// Preflight all hot SQL: errors are fatal, never silently excluded.
	for _, q := range hot {
		c, cc := context.WithTimeout(context.Background(), 30*time.Second)
		_, e := a.Analyze(c, q)
		cc()
		if e != nil {
			return errors.New("canonical preflight failed (details intentionally redacted)")
		}
	}
	if err = r.canary(hot[:5], true); err != nil {
		return err
	}
	if *canaryProbe {
		for _, t := range []string{"gc_users", "gc_orders", "gc_logs"} {
			a.InvalidateTableCacheAll(cfg.DBName, t)
		}
		return r.canary(hot[:5], false)
	}
	r.sample("startup", false)
	workers := *concurrency * 3
	var wg sync.WaitGroup
	workctx, stop := context.WithCancel(context.Background())
	for id := 0; id < workers; id++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			defer func() {
				if recover() != nil {
					r.fail("panic")
				}
			}()
			for {
				select {
				case <-workctx.Done():
					return
				default:
				}
				elapsed := time.Since(r.start)
				p, n := r.wave(elapsed)
				r.phase.Store(p)
				if id >= n {
					select {
					case <-workctx.Done():
						return
					case <-time.After(100 * time.Millisecond):
					}
					continue
				}
				r.phase.Store(p)
				r.underLoadGate(func() { r.request(hot) })
			}
		}(id)
	}
	tick := time.NewTicker(*interval)
	defer tick.Stop()
	window := time.NewTicker(time.Minute)
	defer window.Stop()
	gcTick := time.NewTicker(5 * time.Minute)
	defer gcTick.Stop()
	monitorTick := time.NewTicker(30 * time.Second)
	defer monitorTick.Stop()
	end := time.NewTimer(*duration * 9 / 10)
	defer end.Stop()
	warm := time.NewTimer(*duration / 10)
	defer warm.Stop()
	mid := time.NewTimer(*duration / 2)
	defer mid.Stop()
	lastWindow := time.Now()
	warmDone := false
	nextInvalidate, nextLifecycle := r.start.Add(10*time.Minute), r.start.Add(15*time.Minute)
	onWindow := func() {
		rec.Window(r.phase.Load().(string), time.Since(lastWindow))
		lastWindow = time.Now()
		r.control(dsn, hot, &nextInvalidate, &nextLifecycle)
	}
	onGC := func() {
		if warmDone {
			r.sample("clean", true)
			if e := r.canary(hot[:5], false); e != nil {
				r.fail("canary")
			}
		}
	}
loop:
	for {
		select {
		case <-warm.C:
			warmDone = true
			if e := r.canary(hot[:5], true); e != nil {
				r.fail("canary")
			}
			r.sample("T0", true)
			r.snapshot("T0")
			// Start the five-minute clean series at T0, avoiding a coincident warmup tick.
			gcTick.Stop()
			select {
			case <-gcTick.C:
			default:
			}
			gcTick.Reset(5 * time.Minute)
		case <-mid.C:
			r.snapshot("Tmid")
		case <-tick.C:
			r.sample("regular", false)
		case <-window.C:
			onWindow()
		case <-gcTick.C:
			onGC()
		case <-monitorTick.C:
			r.serverSample()
		case <-end.C:
			break loop
		}
	}
	// Cooldown first runs steady for up to five minutes, then drains the remaining time.
	r.phase.Store("cooldown")
	cool := 5 * time.Minute
	if *duration/20 < cool {
		cool = *duration / 20
	}
	timer := time.NewTimer(cool)
cooldownLoop:
	for {
		select {
		case <-timer.C:
			break cooldownLoop
		case <-tick.C:
			r.sample("regular", false)
		case <-window.C:
			onWindow()
		case <-gcTick.C:
			onGC()
		case <-monitorTick.C:
			r.serverSample()
		}
	}
	stop()
	wg.Wait()
	rec.Window("cooldown", time.Since(lastWindow))
	lastWindow = time.Now()
	if e := r.canary(hot[:5], false); e != nil {
		r.fail("canary")
	}
	r.sample("Tend", true)
	r.snapshot("Tend")
	r.serverSample()
	a.Close()
	r.serverSample()
	if server != nil {
		c, cc := context.WithTimeout(context.Background(), 5*time.Second)
		_ = server.Shutdown(c)
		cc()
		serveWG.Wait()
	}
	monitor.Close()
	time.Sleep(5 * time.Second)
	runtime.GC()
	closed := r.sample("Tclosed", false)
	r.snapshot("Tclosed")
	if closed.HeapInuse > base.HeapInuse+20*1024*1024 {
		r.fail("close_heap")
	}
	if closed.Goroutines > base.Goroutines+2 {
		r.fail("close_goroutines")
	}
	if closed.FD > base.FD+2 {
		r.fail("close_fd")
	}
	if a.SoakInspect().Pool.OpenConnections != 0 {
		r.fail("close_pool")
	}
	r.memoryGates()
	r.phase.Store("drain")
	if remaining := r.duration - time.Since(r.start); remaining > 0 {
		drain := time.NewTimer(remaining)
	drainLoop:
		for {
			select {
			case <-drain.C:
				break drainLoop
			case <-tick.C:
				r.sample("drain", false)
			case <-window.C:
				rec.Window("drain", time.Since(lastWindow))
				lastWindow = time.Now()
			case <-gcTick.C:
				r.sample("drain_clean", true)
			}
		}
	}
	r.sample("Tfinal", true)
	rec.Event(map[string]any{"kind": "finished", "failures": r.failures.Load(), "elapsed_seconds": time.Since(r.start).Seconds()})
	rec.Close()
	return generateReport(*out)
}
func (r *runner) wave(e time.Duration) (string, int) {
	f := float64(e) / float64(r.duration)
	switch {
	case f < .1:
		return "warmup", r.concurrency
	case f < .6:
		return "steady", r.concurrency
	case f < .8:
		if e%(6*time.Minute) >= 3*time.Minute {
			return "idle", 0
		}
		return "burst", (r.concurrency*5 + 1) / 2
	case f < .9:
		return "fault", r.concurrency
	default:
		return "cooldown", r.concurrency
	}
}
func (r *runner) fail(reason string) {
	n := r.failures.Add(1)
	r.failMu.Lock()
	if r.failedKinds == nil {
		r.failedKinds = map[string]bool{}
	}
	first := !r.failedKinds[reason]
	r.failedKinds[reason] = true
	r.failMu.Unlock()
	if first || n <= 100 || n%1000 == 0 {
		r.rec.Event(map[string]any{"kind": "fail", "at": time.Now(), "reason": reason, "failure_count": n})
	}
	if first {
		r.snapshot("FAIL_" + reason)
	}
}
func (r *runner) snapshot(label string) {
	if err := kit.Snapshot(r.out, label); err != nil {
		r.rec.Event(map[string]any{"kind": "artifact_error", "label": label})
		r.failures.Add(1)
	}
}
func (r *runner) sample(label string, gc bool) kit.Point {
	if gc {
		r.loadGate.Lock()
		defer r.loadGate.Unlock()
		runtime.GC()
	}
	p := kit.Read()
	s := r.a.SoakInspect()
	r.rec.Event(map[string]any{"kind": "sample", "label": label, "phase": r.phase.Load(), "clean": gc, "process": p, "agent": s})
	if gc && label != "Tend" && time.Since(r.start) <= r.duration*6/10 {
		r.gcPoints = append(r.gcPoints, p)
	}
	if s.Pool.OpenConnections > 5 {
		r.fail("pool_limit")
	}
	for name, v := range s.Tables.Layers {
		limit := 512
		if name == "base" {
			limit = s.Tables.Config.MaxBaseEntries
		}
		if name == "samples" {
			limit = s.Tables.Config.MaxSampleEntries
			if v.UsedBytes > s.Tables.Config.MaxSampleBytes {
				r.fail("sample_bytes")
			}
		}
		if v.Entries > limit {
			r.fail("cache_entries")
		}
	}
	if s.Optimization.Entries > 256 {
		r.fail("optimization_entries")
	}
	return p
}
func (r *runner) request(hot []string) {
	n := r.seq.Add(1)
	group := n % 100
	q := hot[n%uint64(len(hot))]
	entry := "Analyze"
	expect := false
	cancelPath := false
	if r.phase.Load() == "fault" {
		group = 65 + n%35
	}
	switch {
	case group < 40:
	case group < 65:
		var b strings.Builder
		for i := 0; i < 16+int(n%128); i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, "%d", (n*127+uint64(i))%50000+1)
		}
		q = fmt.Sprintf("SELECT a%d.id,a%d.name FROM gc_users a%d WHERE a%d.id IN (%s)", n, n, n, n, b.String())
		if n%4 == 1 {
			q = fmt.Sprintf("SELECT a%d.id,a%d.name FROM gc_users a%d WHERE a%d.city = 'city_%04d' AND a%d.age >= %d ORDER BY a%d.created_at LIMIT 20", n, n, n, n, n%1000, n, 18+n%50, n)
		}
		if n%2 == 0 {
			q = fmt.Sprintf("SELECT id,name FROM gc_soak_%03d WHERE id IN (%s)", (n/2)%160, b.String())
		}
	case group < 80:
		if n%3 == 0 {
			entry = "AnalyzeStatic"
		} else if n%3 == 1 {
			entry = "Explain"
		} else {
			q = "SELECT * FROM gc_soak_missing_table"
			expect = true
			if n%2 == 0 {
				q = "SELECT FROM WHERE"
			}
		}
	case group < 90:
		cancelPath = true
	default:
		if n%10 == 0 && r.phase.Load() == "fault" {
			r.a.InvalidateTableCacheAll(r.schema, "gc_users")
		}
		if n%2 == 0 {
			entry = "AnalyzeStatic"
		} else {
			entry = "Explain"
		}
	}
	timeout := 15 * time.Second
	if cancelPath {
		timeout = time.Duration(5+n%46) * time.Millisecond
	}
	c, cc := context.WithTimeout(context.Background(), timeout)
	defer cc()
	var cancelTimer *time.Timer
	if cancelPath && n%2 == 0 {
		cancelTimer = time.AfterFunc(time.Duration(1+n%8)*time.Millisecond, cc)
		defer cancelTimer.Stop()
	}
	lang := "en"
	if n%2 == 0 {
		lang = "zh"
	}
	opts := []mysql.RequestOption{mysql.WithRequestLanguage(lang), mysql.WithRequestDatabase(r.schema)}
	start := time.Now()
	var result any
	var err error
	switch entry {
	case "AnalyzeStatic":
		result, err = r.a.AnalyzeStatic(c, q, opts...)
	case "Explain":
		result, err = r.a.Explain(c, q, opts...)
	default:
		result, err = r.a.Analyze(c, q, opts...)
	}
	latency := time.Since(start)
	class := "ok"
	if err != nil {
		switch {
		case cancelPath && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || c.Err() != nil):
			class = "expected_cancel"
		case expect && expectedSQLError(err):
			class = "expected_sql_error"
		default:
			class = "unexpected_error"
			analysisCode, analysisStage, causeKind := analysisErrorDetails(err)
			r.rec.Event(map[string]any{
				"kind":           "request_error",
				"entry":          entry,
				"type":           fmt.Sprintf("%T", err),
				"cancel_path":    cancelPath,
				"code":           errorCode(err),
				"analysis_code":  analysisCode,
				"analysis_stage": analysisStage,
				"cause_kind":     causeKind,
			})
			r.fail("unexpected_error")
		}
	} else if expect {
		class = "error_as_report"
	}
	if result != nil {
		if _, e := json.Marshal(result); e != nil {
			r.fail("nonfinite_or_json")
		}
		checkCosts(result, r)
	}
	r.rec.Request(entry, class, latency)
}
func checkCosts(v any, r *runner) {
	b, e := json.Marshal(v)
	if e != nil {
		return
	}
	var x any
	if json.Unmarshal(b, &x) != nil {
		return
	}
	var walk func(any)
	walk = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			for k, v := range t {
				if f, ok := v.(float64); ok && isAbsoluteCost(k) && f < 0 {
					r.fail("negative_cost")
				}
				walk(v)
			}
		case []any:
			for _, v := range t {
				walk(v)
			}
		}
	}
	walk(x)
}
func (r *runner) canary(queries []string, initial bool) error {
	mismatch := false
	sameSnapshotChecks := 0
	crossResampleChecks := 0
	for i, q := range queries {
		c1, cc1 := context.WithTimeout(context.Background(), 30*time.Second)
		v1, e1 := r.a.Analyze(c1, q, mysql.WithRequestLanguage("en"))
		cc1()
		if e1 != nil {
			return errors.New("canary analysis failed")
		}
		c2, cc2 := context.WithTimeout(context.Background(), 30*time.Second)
		v2, e2 := r.a.Analyze(c2, q, mysql.WithRequestLanguage("en"))
		cc2()
		if e2 != nil {
			return errors.New("canary analysis failed")
		}
		sig1 := extractCanarySignature(v1)
		sig2 := extractCanarySignature(v2)
		key := fmt.Sprint(i)

		// Gate A1: back-to-back calls on the same statistics snapshot must match byte-for-byte.
		if slices.Equal(sig1.StatisticsIdentities, sig2.StatisticsIdentities) {
			sameSnapshotChecks++
			if sig1.ExactDigest != sig2.ExactDigest {
				r.rec.Event(map[string]any{
					"kind":     "canary_mismatch",
					"gate":     "same_snapshot_back_to_back",
					"index":    i,
					"expected": sig1.ExactDigest,
					"actual":   sig2.ExactDigest,
				})
				r.fail("canary_same_snapshot")
				mismatch = true
				if err := writeFirst(filepath.Join(r.out, fmt.Sprintf("canary_mismatch_%s_%d.json", key, time.Since(r.start)/time.Second)), semanticRawBytes(v2)); err != nil {
					return err
				}
			}
		}

		if initial {
			r.canaries[key] = sig1
			if err := os.WriteFile(filepath.Join(r.out, "canary_T0_"+key+".json"), semanticRawBytes(v1), 0600); err != nil {
				return err
			}
			continue
		}

		base := r.canaries[key]
		if slices.Equal(sig1.StatisticsIdentities, base.StatisticsIdentities) {
			// Gate A2: cross-round comparison under the same statistics snapshot must match byte-for-byte.
			sameSnapshotChecks++
			if sig1.ExactDigest != base.ExactDigest {
				r.rec.Event(map[string]any{
					"kind":     "canary_mismatch",
					"gate":     "same_snapshot",
					"index":    i,
					"expected": base.ExactDigest,
					"actual":   sig1.ExactDigest,
				})
				r.fail("canary_same_snapshot")
				mismatch = true
				if err := writeFirst(filepath.Join(r.out, fmt.Sprintf("canary_mismatch_%s_%d.json", key, time.Since(r.start)/time.Second)), semanticRawBytes(v1)); err != nil {
					return err
				}
			}
		} else {
			// Gate B: cross-resample semantic stability comparison.
			crossResampleChecks++
			diffs, metrics := compareCanaryCrossResample(base, sig1)
			r.rec.Event(map[string]any{
				"kind":         "canary_resample",
				"index":        i,
				"base_stats":   base.StatisticsIdentities,
				"actual_stats": sig1.StatisticsIdentities,
				"metrics":      metrics,
				"diffs_count":  len(diffs),
			})
			if len(diffs) > 0 {
				r.rec.Event(map[string]any{
					"kind":     "canary_mismatch",
					"gate":     "cross_resample",
					"index":    i,
					"expected": base.ExactDigest,
					"actual":   sig1.ExactDigest,
					"diffs":    diffs,
				})
				r.fail("canary_semantic_drift")
				mismatch = true
				if err := writeFirst(filepath.Join(r.out, fmt.Sprintf("canary_mismatch_%s_%d.json", key, time.Since(r.start)/time.Second)), semanticRawBytes(v1)); err != nil {
					return err
				}
			}
		}
	}
	if mismatch {
		return errors.New("canary mismatch")
	}
	r.rec.Event(map[string]any{
		"kind":                  "canary",
		"at":                    time.Now(),
		"initial":               initial,
		"count":                 len(queries),
		"same_snapshot_checks":  sameSnapshotChecks,
		"cross_resample_checks": crossResampleChecks,
	})
	return nil
}
func (r *runner) serverSample() {
	c, cc := context.WithTimeout(context.Background(), 5*time.Second)
	defer cc()
	rows, e := r.monitor.QueryContext(c, "SHOW GLOBAL STATUS WHERE Variable_name IN ('Threads_connected','Aborted_clients','Aborted_connects')")
	if e != nil {
		r.fail("monitor_status")
		return
	}
	stats := map[string]string{}
	for rows.Next() {
		var k, v string
		if rows.Scan(&k, &v) == nil {
			stats[k] = v
		}
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		r.fail("monitor_rows")
	}
	var total, busy, maxAge int
	e = r.monitor.QueryRowContext(c, "SELECT COUNT(*), COALESCE(SUM(COMMAND <> 'Sleep'),0), COALESCE(MAX(TIME),0) FROM information_schema.processlist WHERE USER=SUBSTRING_INDEX(CURRENT_USER(),'@',1)").Scan(&total, &busy, &maxAge)
	if e != nil {
		r.fail("monitor_processlist")
	}
	if total > 6 {
		r.fail("server_session_limit")
	}
	r.rec.Event(map[string]any{"kind": "server", "at": time.Now(), "status": stats, "user_sessions": total, "client_closed": r.a.SoakInspect().Pool.OpenConnections == 0, "busy": busy, "oldest_seconds": maxAge})
}
func (r *runner) memoryGates() {
	x := []float64{}
	ys := map[string][]float64{"HeapInuse": {}, "HeapObjects": {}, "RSS": {}}
	for _, p := range r.gcPoints {
		x = append(x, p.At.Sub(r.start).Seconds())
		ys["HeapInuse"] = append(ys["HeapInuse"], float64(p.HeapInuse))
		ys["HeapObjects"] = append(ys["HeapObjects"], float64(p.HeapObjects))
		ys["RSS"] = append(ys["RSS"], float64(p.RSS))
	}
	for name, y := range ys {
		slope, r2 := kit.Regression(x, y)
		relative := 0.
		if len(y) > 0 && y[0] > 0 {
			relative = slope / y[0]
		}
		failed := len(y) >= 4 && r2 >= .6 && (relative > .05 || (name != "HeapObjects" && slope > 10*1024*1024))
		r.rec.Event(map[string]any{"kind": "regression", "metric": name, "samples": len(y), "slope_per_hour": slope, "relative_per_hour": relative, "r2": r2, "fail": failed})
		if failed {
			r.fail("memory_regression_" + name)
		}
		if len(y) >= 8 {
			var q [4]float64
			var count [4]int
			for i, v := range y {
				j := i * 4 / len(y)
				q[j] += v
				count[j]++
			}
			for i := range q {
				q[i] /= float64(count[i])
			}
			fail := q[0] < q[1] && q[1] < q[2] && q[2] < q[3] && q[0] > 0 && (q[3]-q[0])/q[0] > .15
			r.rec.Event(map[string]any{"kind": "quartiles", "metric": name, "means": q, "fail": fail})
			if fail {
				r.fail("memory_quartiles_" + name)
			}
		}
	}
}

func errorCode(err error) string {
	var d *driver.MySQLError
	if errors.As(err, &d) {
		return fmt.Sprintf("mysql_%d", d.Number)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "deadline"
	}
	if errors.Is(err, context.Canceled) {
		return "cancel"
	}
	return "other"
}

func analysisErrorDetails(err error) (analysisCode, analysisStage, causeKind string) {
	if err == nil {
		return "", "", ""
	}
	var ae *analysis.AnalysisError
	if errors.As(err, &ae) {
		analysisCode = string(ae.Code)
		analysisStage = string(ae.Stage)
	}
	root := err
	for {
		unwrapped := errors.Unwrap(root)
		if unwrapped == nil {
			break
		}
		root = unwrapped
	}
	var mysqlErr *driver.MySQLError
	switch {
	case errors.As(err, &mysqlErr):
		causeKind = fmt.Sprintf("mysql_%d", mysqlErr.Number)
	case errors.Is(err, context.DeadlineExceeded):
		causeKind = "deadline"
	case errors.Is(err, context.Canceled):
		causeKind = "cancel"
	case errors.Is(err, sqldriver.ErrBadConn) || errors.Is(err, driver.ErrInvalidConn):
		causeKind = "bad_conn"
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		causeKind = "eof"
	case errors.Is(err, net.ErrClosed) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE):
		causeKind = "net"
	default:
		var netErr net.Error
		if errors.As(err, &netErr) {
			causeKind = "net"
		} else {
			causeKind = fmt.Sprintf("%T", root)
		}
	}
	return analysisCode, analysisStage, causeKind
}

func expectedSQLError(err error) bool {
	var d *driver.MySQLError
	if errors.As(err, &d) {
		return d.Number == 1146 || d.Number == 1064
	}
	var a *analysis.AnalysisError
	return errors.As(err, &a) && a.Code == analysis.ErrParseError
}

// Percent reductions are signed comparisons, not absolute plan costs.
func isAbsoluteCost(key string) bool {
	switch strings.ToLower(key) {
	case "cost", "total_cost", "startup_cost", "self_cost", "model_cost_ratio", "cost_ratio":
		return true
	}
	return false
}

func writeFirst(path string, b []byte) error {
	f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if os.IsExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	_, e = f.Write(b)
	ce := f.Close()
	if e != nil {
		return e
	}
	return ce
}

// underLoadGate releases admission even when an analysis panics.
func (r *runner) underLoadGate(fn func()) { r.loadGate.RLock(); defer r.loadGate.RUnlock(); fn() }

func (r *runner) control(dsn string, hot []string, nextInvalidate, nextLifecycle *time.Time) {
	now := time.Now()
	if !now.Before(*nextInvalidate) {
		r.a.InvalidateTableInfoCache(r.schema, "gc_users")
		r.a.InvalidateTableCacheAll(r.schema, "gc_orders")
		r.rec.Event(map[string]any{"kind": "control", "at": now, "action": "invalidate", "count": 2})
		for !nextInvalidate.After(now) {
			*nextInvalidate = nextInvalidate.Add(10 * time.Minute)
		}
	}
	if e := r.a.SoakFlush(); e != nil {
		r.fail("flush")
	}
	r.rec.Event(map[string]any{"kind": "control", "at": time.Now(), "action": "flush"})
	if !now.Before(*nextLifecycle) {
		r.loadGate.Lock()
		closed := 0
		for i := 0; i < 5; i++ {
			short, e := mysql.NewAgent(context.Background(), dsn)
			if e != nil {
				r.fail("short_agent_create")
				continue
			}
			c, cc := context.WithTimeout(context.Background(), time.Second)
			_, e = short.Explain(c, hot[0])
			cc()
			short.Close()
			closed++
			if e != nil {
				r.fail("short_agent_request")
			}
		}
		r.loadGate.Unlock()
		r.rec.Event(map[string]any{"kind": "control", "at": time.Now(), "action": "short_agents", "count": closed})
		for !nextLifecycle.After(now) {
			*nextLifecycle = nextLifecycle.Add(15 * time.Minute)
		}
	}
}
