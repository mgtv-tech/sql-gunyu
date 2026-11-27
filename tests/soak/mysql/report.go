//go:build soak

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	mysql "github.com/mgtv-tech/sql-gunyu/pkg/mysql"
	kit "github.com/mgtv-tech/sql-gunyu/tests/soak/internal/soakkit"
)

type observation struct {
	Kind, Label, Phase, Reason, Metric, Version, Go string
	Clean, Fail, Initial, ClientClosed              bool
	Baseline, Process                               kit.Point
	Agent                                           mysql.SoakSnapshot
	At                                              time.Time
	Duration                                        float64 `json:"duration_seconds"`
	Elapsed                                         float64 `json:"elapsed_seconds"`
	Relative                                        float64 `json:"relative_per_hour"`
	Slope                                           float64 `json:"slope_per_hour"`
	R2                                              float64 `json:"r2"`
	Samples, Concurrency, CPUs, Count               int
	Failures                                        uint64
	Means                                           [4]float64
	Seconds                                         float64
	Counts                                          map[string]uint64
	Histograms                                      map[string]*kit.Histogram
	Status                                          map[string]string
	UserSessions                                    int            `json:"user_sessions"`
	ClientIsClosed                                  bool           `json:"client_closed"`
	Metrics                                         map[string]any `json:"metrics"`
	DiffsCount                                      int            `json:"diffs_count"`
	SameSnapshotChecks                              int            `json:"same_snapshot_checks"`
	CrossResampleChecks                             int            `json:"cross_resample_checks"`
}
type gate struct{ Name, Status, Evidence string }

func generateReport(out string) error {
	f, e := os.Open(filepath.Join(out, "telemetry.jsonl"))
	if e != nil {
		return e
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	var config, finished observation
	var samples, windows, servers, regressions, quartiles []observation
	counts := map[string]uint64{}
	reasons := map[string]int{}
	canaries := 0
	canaryResamples := 0
	maxBaseDriftPct := 0.0
	maxCandDriftPct := 0.0
	for {
		var v observation
		e = dec.Decode(&v)
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		switch v.Kind {
		case "config":
			config = v
		case "sample":
			samples = append(samples, v)
		case "window":
			windows = append(windows, v)
			for k, n := range v.Counts {
				counts[k] += n
			}
		case "server":
			servers = append(servers, v)
		case "fail":
			reasons[v.Reason]++
		case "canary":
			canaries++
		case "canary_resample":
			canaryResamples++
			if d, ok := v.Metrics["baseline_cost_drift_pct"].(float64); ok && d > maxBaseDriftPct {
				maxBaseDriftPct = d
			}
			if d, ok := v.Metrics["candidate_cost_drift_pct"].(float64); ok && d > maxCandDriftPct {
				maxCandDriftPct = d
			}
		case "regression":
			regressions = append(regressions, v)
		case "quartiles":
			quartiles = append(quartiles, v)
		case "finished":
			finished = v
		}
	}
	if finished.Kind != "finished" {
		return errors.New("run has not finished; final report refused")
	}
	var b strings.Builder
	fmt.Fprint(&b, "# MySQL 耐久测试报告\n"+"\n")
	var gates []gate
	add := func(name string, pass bool, evidence string) {
		status := "PASS"
		if !pass {
			status = "FAIL"
		}
		gates = append(gates, gate{name, status, evidence})
	}
	var closed, t0, tend observation
	maxG, maxFD, maxOpen := 0, 0, 0
	var maxRSS uint64
	var maxWait time.Duration
	var lifetime int64
	cacheOK := true
	for _, v := range samples {
		if v.Label == "Tclosed" {
			closed = v
		}
		if v.Label == "T0" {
			t0 = v
		}
		if v.Label == "Tend" {
			tend = v
		}
		maxG = max(maxG, v.Process.Goroutines)
		maxFD = max(maxFD, v.Process.FD)
		maxRSS = max(maxRSS, v.Process.RSS)
		maxOpen = max(maxOpen, v.Agent.Pool.OpenConnections)
		maxWait = max(maxWait, v.Agent.Pool.WaitDuration)
		lifetime = max(lifetime, v.Agent.Pool.MaxLifetimeClosed)
		for k, s := range v.Agent.Tables.Layers {
			limit := 512
			if k == "base" {
				limit = v.Agent.Tables.Config.MaxBaseEntries
			}
			if k == "samples" {
				limit = v.Agent.Tables.Config.MaxSampleEntries
				if s.UsedBytes > v.Agent.Tables.Config.MaxSampleBytes {
					cacheOK = false
				}
			}
			if s.Entries > limit {
				cacheOK = false
			}
		}
		if v.Agent.Optimization.Entries > 256 {
			cacheOK = false
		}
	}
	add("内存回归", len(regressions) == 3 && regressions[0].Samples >= 4, fmt.Sprintf("GC 样本=%d", lenGC(samples)))
	for _, v := range regressions {
		if v.Fail {
			gates[len(gates)-1].Status = "FAIL"
		}
	}
	qpass := len(quartiles) == 3
	for _, v := range quartiles {
		if v.Fail {
			qpass = false
		}
	}
	add("内存四段趋势", qpass, fmt.Sprintf("已评估指标=%d", len(quartiles)))
	add("Close 后 HeapInuse", closed.Label != "" && closed.Process.HeapInuse <= config.Baseline.HeapInuse+20*1024*1024, fmt.Sprintf("空载 %.2f → %.2f MiB", mib(config.Baseline.HeapInuse), mib(closed.Process.HeapInuse)))
	add("缓存容量", cacheOK, "samples 使用 cache weight；其他字节为估算值")
	add("客户端连接上限与回收", maxOpen <= 5 && closed.Label != "" && closed.Agent.Pool.OpenConnections == 0, fmt.Sprintf("峰值 %d，Close 后 %d", maxOpen, closed.Agent.Pool.OpenConnections))
	if config.Duration >= 7200 {
		add("连接 lifetime 换代", lifetime > 0, fmt.Sprintf("MaxLifetimeClosed=%d；主动取消可能提前关闭连接", lifetime))
	} else {
		gates = append(gates, gate{"连接 lifetime 换代", "NOT_RUN", "干跑未覆盖 1h"})
	}
	sessions := 0
	serverClosed := false
	for _, v := range servers {
		sessions = max(sessions, v.UserSessions)
		if v.ClientIsClosed && v.UserSessions <= 1 {
			serverClosed = true
		}
	}
	add("服务端会话上限与回收", sessions <= 6 && serverClosed, fmt.Sprintf("用户会话峰值=%d，Close 后仅监控连接=%v", sessions, serverClosed))
	add("Goroutine 回收", closed.Label != "" && closed.Process.Goroutines <= config.Baseline.Goroutines+2, fmt.Sprintf("%d → 峰值 %d → %d", config.Baseline.Goroutines, maxG, closed.Process.Goroutines))
	add("FD 回收", closed.Label != "" && closed.Process.FD <= config.Baseline.FD+2, fmt.Sprintf("%d → 峰值 %d → %d", config.Baseline.FD, maxFD, closed.Process.FD))
	add("金丝雀与非预期错误",
		canaries >= 2 && counts["unexpected_error"] == 0 &&
			reasons["canary"] == 0 && reasons["canary_same_snapshot"] == 0 && reasons["canary_semantic_drift"] == 0 &&
			reasons["panic"] == 0 && reasons["nonfinite_or_json"] == 0 && reasons["negative_cost"] == 0,
		fmt.Sprintf("完成金丝雀轮数=%d，跨重采校验=%d（最大成本漂移 base=%.2f%%/cand=%.2f%%），非预期错误=%d",
			canaries, canaryResamples, maxBaseDriftPct, maxCandDriftPct, counts["unexpected_error"]))
	// Merge window histograms rather than averaging percentiles.
	phases := map[string]map[string]*kit.Histogram{}
	var steady []observation
	for _, v := range windows {
		if phases[v.Phase] == nil {
			phases[v.Phase] = map[string]*kit.Histogram{}
		}
		for k, h := range v.Histograms {
			if phases[v.Phase][k] == nil {
				phases[v.Phase][k] = &kit.Histogram{}
			}
			phases[v.Phase][k].Merge(h)
		}
		if v.Phase == "steady" && !v.At.Add(-time.Duration(v.Seconds*float64(time.Second))).Before(t0.Process.At) {
			steady = append(steady, v)
		}
	}
	driftOK := len(steady) >= 6
	var drift strings.Builder
	if driftOK {
		n := max(1, int(math.Ceil(float64(len(steady))*.3)))
		for _, entry := range []string{"Analyze", "AnalyzeStatic", "Explain"} {
			var early, late kit.Histogram
			for _, v := range steady[:n] {
				if h := v.Histograms[entry]; h != nil {
					early.Merge(h)
				}
			}
			for _, v := range steady[len(steady)-n:] {
				if h := v.Histograms[entry]; h != nil {
					late.Merge(h)
				}
			}
			a, z := early.Summary(), late.Summary()
			d50, d99 := z["p50"]/a["p50"]-1, z["p99"]/a["p99"]-1
			if a["p50"] == 0 || a["p99"] == 0 || d50 > .15 || d99 > .25 {
				driftOK = false
			}
			fmt.Fprintf(&drift, "%s P50 %+.2f%% / P99 %+.2f%%；", entry, d50*100, d99*100)
		}
	}
	add("稳态延时漂移", driftOK, drift.String())
	// Idle shrink and post-burst recovery must be observed, never inferred from Close.
	idleSeen, idleShrink := false, false
	for _, v := range samples {
		if v.Phase == "idle" {
			idleSeen = true
			if v.Agent.Pool.InUse == 0 && v.Agent.Pool.Idle == 0 && v.Agent.Pool.OpenConnections == 0 {
				idleShrink = true
			}
		}
	}
	add("静默连接缩容", idleSeen && idleShrink, "需在静默样本中观察 InUse=Idle=OpenConnections=0")
	runtimeTrendOK := true
	auxOK := true
	var steadySamples []observation
	for _, v := range samples {
		if v.Phase == "steady" {
			steadySamples = append(steadySamples, v)
		}
		if v.Agent.Tables.LoadCalls > config.Concurrency*3 || v.Agent.Tables.TableGenerations > 163 {
			auxOK = false
		}
	}
	if len(steadySamples) >= 8 {
		for _, kind := range []string{"goroutine", "fd", "generation", "load"} {
			var means [4]float64
			var ns [4]int
			for i, v := range steadySamples {
				j := i * 4 / len(steadySamples)
				value := v.Process.Goroutines
				if kind == "fd" {
					value = v.Process.FD
				}
				if kind == "generation" {
					value = v.Agent.Tables.TableGenerations
				}
				if kind == "load" {
					value = v.Agent.Tables.LoadCalls
				}
				means[j] += float64(value)
				ns[j]++
			}
			for i := range means {
				means[i] /= float64(ns[i])
			}
			increasing := means[0] < means[1] && means[1] < means[2] && means[2] < means[3] && means[3]-means[0] > 2
			if increasing {
				if kind == "goroutine" || kind == "fd" {
					runtimeTrendOK = false
				} else {
					auxOK = false
				}
			}
		}
	}
	add("Goroutine/FD 稳态趋势", len(steadySamples) >= 8 && runtimeTrendOK, "稳态四段均值不得严格递增且总增量超过 2")
	add("辅助 map 有界", auxOK, fmt.Sprintf("LoadCalls<=%d，generation<=163，并检查稳态四段趋势", config.Concurrency*3))
	recoveryObserved := false
	recoveryOK := true
	// The first two post-burst windows include the three-minute idle; low/no load is a recovery observation only.
	for i, v := range windows {
		if i > 0 && windows[i-1].Phase == "burst" && v.Phase != "burst" {
			recoveryObserved = true
			for j := i; j < len(windows) && j < i+2; j++ {
				if windows[j].Phase == "burst" {
					continue
				}
				for entry, h := range windows[j].Histograms {
					ref := phases["steady"][entry]
					if ref == nil {
						recoveryOK = false
						continue
					}
					if h.N > 0 && h.Summary()["p99"] > ref.Summary()["p99"]*1.25 {
						recoveryOK = false
					}
				}
			}
		}
	}
	add("Burst 后两个窗口恢复", recoveryObserved && recoveryOK, "后续窗口 P99 不超过稳态 P99 的 125%；静默窗口需结合下一次负载复核")
	add("零 panic / 非有限 / 负成本", reasons["panic"] == 0 && reasons["nonfinite_or_json"] == 0 && reasons["negative_cost"] == 0, "所有完成的分析结果均检查 JSON 有限性与 cost 字段")
	add("采集与执行零失败", finished.Failures == 0, fmt.Sprintf("失败计数=%d", finished.Failures))
	verdict := "PASS"
	for _, g := range gates {
		if g.Status != "PASS" {
			verdict = "FAIL"
		}
	}
	fmt.Fprintf(&b, "总体结论：**%s**。采集器记录失败计数：%d。未覆盖或证据不足的门禁不计为通过。\n\n", verdict, finished.Failures)
	fmt.Fprint(&b, "|门禁|结果|证据|\n|---|---|---|"+"\n")
	for _, g := range gates {
		fmt.Fprintf(&b, "|%s|%s|%s|\n", g.Name, g.Status, g.Evidence)
	}
	fmt.Fprintf(&b, "\n## 环境与规模\n\nMySQL %s；%s；%d 逻辑 CPU；并发 %d；波形目标 %.0f 分钟；实际 %.1f 秒。仅通过运行时环境变量连接，报告不含连接凭据。\n\n", config.Version, config.Go, config.CPUs, config.Concurrency, config.Duration/60, finished.Elapsed)
	fmt.Fprint(&b, "|请求分类|次数|\n|---|---:|"+"\n")
	var total uint64
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		total += counts[k]
		fmt.Fprintf(&b, "|%s|%d|\n", k, counts[k])
	}
	fmt.Fprintf(&b, "|总计|%d|\n", total)
	fmt.Fprint(&b, "\n## 内存趋势\n\n稳态 GC 样本在短暂停止发起请求并排空在途请求后采集，四段按稳态样本顺序划分。HeapObjects 的绝对阈值不使用 MB，仅使用相对增长。\n"+"\n")
	fmt.Fprint(&b, "|时点|HeapInuse MiB|HeapObjects|RSS MiB|base/sample/fingerprint/virtual/optimization|sample MiB|辅助 generation/load|\n|---|---:|---:|---:|---|---:|---|"+"\n")
	for _, v := range []observation{t0, tend, closed} {
		fmt.Fprintf(&b, "|%s|%.2f|%d|%.2f|%d/%d/%d/%d/%d|%.2f|%d/%d|\n", v.Label, mib(v.Process.HeapInuse), v.Process.HeapObjects, mib(v.Process.RSS), v.Agent.Tables.Layers["base"].Entries, v.Agent.Tables.Layers["samples"].Entries, v.Agent.Tables.Layers["statsFingerprints"].Entries, v.Agent.Tables.Layers["virtualIndexStats"].Entries, v.Agent.Optimization.Entries, float64(v.Agent.Tables.Layers["samples"].UsedBytes)/1048576, v.Agent.Tables.TableGenerations, v.Agent.Tables.LoadCalls)
	}
	fmt.Fprint(&b, "\n|指标|增长/小时|相对/小时|R²|\n|---|---:|---:|---:|"+"\n")
	for _, v := range regressions {
		fmt.Fprintf(&b, "|%s|%.2f|%+.3f%%|%.4f|\n", v.Metric, v.Slope, v.Relative*100, v.R2)
	}
	fmt.Fprint(&b, "\n|指标|Q1|Q2|Q3|Q4|\n|---|---:|---:|---:|---:|"+"\n")
	for _, v := range quartiles {
		fmt.Fprintf(&b, "|%s（原始单位）|%.2f|%.2f|%.2f|%.2f|\n", v.Metric, v.Means[0], v.Means[1], v.Means[2], v.Means[3])
	}
	writeQuartileStorage(&b, samples, config)
	fmt.Fprint(&b, "\n## 延时与连接\n\n分位数由固定 1% 精度桶合并，单位 ms。每分钟原始窗口、QPS（count/seconds）与连接池 WaitDuration 见 telemetry.jsonl。\n\n|阶段|入口|请求数|P50|P95|P99|P99.9|Max|\n|---|---|---:|---:|---:|---:|---:|---:|"+"\n")
	for _, phase := range []string{"warmup", "steady", "burst", "idle", "fault", "cooldown"} {
		for _, entry := range []string{"Analyze", "AnalyzeStatic", "Explain"} {
			h := phases[phase][entry]
			if h == nil {
				continue
			}
			s := h.Summary()
			fmt.Fprintf(&b, "|%s|%s|%d|%.3f|%.3f|%.3f|%.3f|%.3f|\n", phase, entry, h.N, s["p50"], s["p95"], s["p99"], s["p999"], s["max"])
		}
	}
	fmt.Fprintf(&b, "\n连接池累计 WaitDuration 最大 %s；MaxLifetimeClosed=%d；RSS 峰值 %.2f MiB。\n", maxWait, lifetime, mib(maxRSS))
	if len(servers) > 0 {
		fmt.Fprintf(&b, "\n服务端首末状态：%v → %v。Aborted_clients 与注入取消相关，属于全局计数，不能单凭总量判定泄漏。会话按当前监控用户过滤。\n", servers[0].Status, servers[len(servers)-1].Status)
	}
	fmt.Fprint(&b, "\n## pprof 增量 Top 20\n"+"\n")
	cmd := exec.Command("go", "tool", "pprof", "-top", "-nodecount=20", "-diff_base="+filepath.Join(out, "heap_T0.pb.gz"), filepath.Join(out, "heap_Tend.pb.gz"))
	data, pe := cmd.CombinedOutput()
	_ = os.WriteFile(filepath.Join(out, "pprof-diff-top20.txt"), data, 0600)
	fmt.Fprintf(&b, "```text\n%s\n```\n", data)
	if pe != nil {
		fmt.Fprint(&b, "pprof 命令未成功，不能据此定位分配来源。"+"\n")
	}
	fmt.Fprint(&b, "\n## 限制与后续\n\n本报告区分内部模型成本、原生 EXPLAIN 与实测延时；分析路径不执行工作负载 SQL 或推荐 DDL。未修改生产实现、Golden、fixture、默认阈值、skip 或 timeout。\n\n默认连接 lifetime 与主动取消、MaxIdleConns=1 的强连接抖动可能互相遮蔽；只有观测到 MaxLifetimeClosed 才能通过对应门禁。全局服务端状态不能排除其他客户端影响。burst 后恢复、空闲缩容、辅助 map 趋势需结合窗口与样本逐项审阅。缓存 bytes 是预算/估算，不能视为真实 heap。\n"+"\n")
	summary := map[string]any{"verdict": verdict, "gates": gates, "requests": total, "counts": counts, "failure_count": finished.Failures}
	data, e = json.MarshalIndent(summary, "", "  ")
	if e != nil {
		return e
	}
	if e = os.WriteFile(filepath.Join(out, "summary.json"), data, 0600); e != nil {
		return e
	}
	return os.WriteFile(filepath.Join(out, "report.md"), []byte(b.String()), 0600)
}
func mib(n uint64) float64 { return float64(n) / 1048576 }
func lenGC(samples []observation) int {
	n := 0
	for _, v := range samples {
		if v.Clean {
			n++
		}
	}
	return n
}

// writeQuartileStorage reports means over the same clean steady observations used by the memory gates.
func writeQuartileStorage(b *strings.Builder, samples []observation, config observation) {
	var clean []observation
	for _, v := range samples {
		if v.Clean && v.Label != "Tend" && v.Process.At.Sub(config.Baseline.At).Seconds() <= config.Duration*.6 {
			clean = append(clean, v)
		}
	}
	fmt.Fprint(b, "\n|稳态分段均值|HeapInuse MiB|HeapObjects|RSS MiB|base/sample/fingerprint/virtual/optimization 条目|sample MiB|base 估算 MiB|optimization 编码 MiB|generation/load|\n|---|---:|---:|---:|---|---:|---:|---:|---|\n")
	if len(clean) < 4 {
		fmt.Fprint(b, "|不足四个干净样本|—|—|—|—|—|—|—|—|\n")
		return
	}
	var sums [4][13]float64
	var n [4]float64
	for i, v := range clean {
		q := i * 4 / len(clean)
		n[q]++
		a := v.Agent
		vals := [13]float64{mib(v.Process.HeapInuse), float64(v.Process.HeapObjects), mib(v.Process.RSS), float64(a.Tables.Layers["base"].Entries), float64(a.Tables.Layers["samples"].Entries), float64(a.Tables.Layers["statsFingerprints"].Entries), float64(a.Tables.Layers["virtualIndexStats"].Entries), float64(a.Optimization.Entries), float64(a.Tables.Layers["samples"].UsedBytes) / 1048576, float64(a.Tables.EstimatedBytes["base"]) / 1048576, float64(a.OptimizationEncodedBytes) / 1048576, float64(a.Tables.TableGenerations), float64(a.Tables.LoadCalls)}
		for j, x := range vals {
			sums[q][j] += x
		}
	}
	for i, a := range sums {
		for j := range a {
			a[j] /= n[i]
		}
		fmt.Fprintf(b, "|Q%d|%.2f|%.0f|%.2f|%.1f/%.1f/%.1f/%.1f/%.1f|%.2f|%.2f|%.2f|%.2f/%.2f|\n", i+1, a[0], a[1], a[2], a[3], a[4], a[5], a[6], a[7], a[8], a[9], a[10], a[11], a[12])
	}
}
