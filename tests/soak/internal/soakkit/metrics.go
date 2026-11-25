//go:build soak

// Package soakkit supplies bounded telemetry for opt-in endurance runners.
package soakkit

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"sort"
	"strings"
	"sync"
	"time"
)

// Point is a process memory and resource observation.
type Point struct {
	At                                     time.Time
	HeapInuse, HeapAlloc, HeapObjects, RSS uint64
	NumGC                                  uint32
	PauseTotalNs                           uint64
	LastGCPauseNs, MaxRecentGCPauseNs      uint64
	Goroutines, FD                         int
}

// Read samples the current process; unavailable Linux metrics are zero.
func Read() Point {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	p := Point{At: time.Now(), HeapInuse: m.HeapInuse, HeapAlloc: m.HeapAlloc, HeapObjects: m.HeapObjects, NumGC: m.NumGC, PauseTotalNs: m.PauseTotalNs, Goroutines: runtime.NumGoroutine()}
	if m.NumGC > 0 {
		p.LastGCPauseNs = m.PauseNs[(m.NumGC-1)%256]
	}
	for _, pause := range m.PauseNs {
		if pause > p.MaxRecentGCPauseNs {
			p.MaxRecentGCPauseNs = pause
		}
	}
	b, _ := os.ReadFile("/proc/self/status")
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "VmRSS:") {
			var k uint64
			fmt.Sscanf(l, "VmRSS: %d kB", &k)
			p.RSS = k * 1024
		}
	}
	f, e := os.ReadDir("/proc/self/fd")
	if e == nil {
		p.FD = len(f)
	}
	return p
}

// Snapshot saves a heap profile and complete goroutine stacks.
func Snapshot(out, label string) error {
	f, e := os.Create(filepath.Join(out, "heap_"+label+".pb.gz"))
	if e != nil {
		return e
	}
	e = pprof.WriteHeapProfile(f)
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	f, e = os.Create(filepath.Join(out, "goroutine_"+label+".txt"))
	if e != nil {
		return e
	}
	e = pprof.Lookup("goroutine").WriteTo(f, 2)
	ce = f.Close()
	if e != nil {
		return e
	}
	return ce
}

// Histogram bounds collector memory independently of request count (1% buckets).
type Histogram struct {
	Buckets [2048]uint64
	N       uint64
	Max     float64
}

// Add records milliseconds with approximately one percent precision.
func (h *Histogram) Add(ms float64) {
	i := int(math.Log1p(ms*1000) / math.Log(1.01))
	if i < 0 {
		i = 0
	}
	if i >= len(h.Buckets) {
		i = len(h.Buckets) - 1
	}
	h.Buckets[i]++
	h.N++
	if ms > h.Max {
		h.Max = ms
	}
}

// Summary returns percentile upper bounds in milliseconds.
func (h *Histogram) Summary() map[string]float64 {
	r := map[string]float64{"count": float64(h.N), "max": h.Max}
	for k, q := range map[string]float64{"p50": .5, "p95": .95, "p99": .99, "p999": .999} {
		target := uint64(math.Ceil(float64(h.N) * q))
		var n uint64
		for i, b := range h.Buckets {
			n += b
			if n >= target && target > 0 {
				r[k] = (math.Pow(1.01, float64(i+1)) - 1) / 1000
				break
			}
		}
	}
	return r
}

// Recorder serializes JSONL writes with bounded latency aggregation.
type Recorder struct {
	mu     sync.Mutex
	f      *os.File
	hist   map[string]*Histogram
	counts map[string]uint64
}

// New opens an append-only telemetry file.
func New(path string) (*Recorder, error) {
	f, e := os.Create(path)
	return &Recorder{f: f, hist: map[string]*Histogram{}, counts: map[string]uint64{}}, e
}

// Event writes a structured observation.
func (r *Recorder) Event(v any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return json.NewEncoder(r.f).Encode(v)
}

// Request records a classification and latency without storing request objects.
func (r *Recorder) Request(entry, class string, d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := r.hist[entry]
	if h == nil {
		h = &Histogram{}
		r.hist[entry] = h
	}
	h.Add(float64(d) / float64(time.Millisecond))
	r.counts[class]++
}

// Window drains the bounded counters to disk.
func (r *Recorder) Window(phase string, elapsed time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	keys := make([]string, 0, len(r.hist))
	for k := range r.hist {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	stats := map[string]any{}
	for _, k := range keys {
		stats[k] = r.hist[k].Summary()
	}
	e := json.NewEncoder(r.f).Encode(map[string]any{"kind": "window", "at": time.Now(), "phase": phase, "seconds": elapsed.Seconds(), "latency": stats, "histograms": r.hist, "counts": r.counts})
	r.hist = map[string]*Histogram{}
	r.counts = map[string]uint64{}
	return e
}

// Close releases the telemetry file.
func (r *Recorder) Close() error { return r.f.Close() }

// Regression returns the slope per hour and coefficient of determination.
func Regression(x, y []float64) (float64, float64) {
	if len(x) != len(y) || len(x) < 3 {
		return 0, 0
	}
	var sx, sy float64
	for i := range x {
		sx += x[i]
		sy += y[i]
	}
	mx, my := sx/float64(len(x)), sy/float64(len(y))
	var xx, xy, yy float64
	for i := range x {
		dx, dy := x[i]-mx, y[i]-my
		xx += dx * dx
		xy += dx * dy
		yy += dy * dy
	}
	if xx == 0 || yy == 0 {
		return 0, 0
	}
	return xy / xx * 3600, xy * xy / (xx * yy)
}

// Merge combines bounded histograms from disjoint windows.
func (h *Histogram) Merge(other *Histogram) {
	for i, n := range other.Buckets {
		h.Buckets[i] += n
	}
	h.N += other.N
	if other.Max > h.Max {
		h.Max = other.Max
	}
}
