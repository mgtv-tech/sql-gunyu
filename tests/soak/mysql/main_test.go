//go:build soak

package main

import (
	"testing"
	"time"
)

func TestAbsoluteCostFields(t *testing.T) {
	for _, k := range []string{"cost", "total_cost", "startup_cost", "self_cost", "model_cost_ratio"} {
		if !isAbsoluteCost(k) {
			t.Fatal(k)
		}
	}
	for _, k := range []string{"cost_reduction_percent", "model_cost_reduction_percent", "cost_delta", "cost_model_revision"} {
		if isAbsoluteCost(k) {
			t.Fatal(k)
		}
	}
}

func TestWaveformBoundaries(t *testing.T) {
	r := runner{duration: 150 * time.Minute, concurrency: 12}
	for _, tc := range []struct {
		at      time.Duration
		phase   string
		workers int
	}{{0, "warmup", 12}, {15*time.Minute - time.Nanosecond, "warmup", 12}, {15 * time.Minute, "steady", 12}, {90 * time.Minute, "burst", 30}, {93 * time.Minute, "idle", 0}, {96 * time.Minute, "burst", 30}, {120 * time.Minute, "fault", 12}, {135 * time.Minute, "cooldown", 12}} {
		phase, n := r.wave(tc.at)
		if phase != tc.phase || n != tc.workers {
			t.Fatalf("at %v got %s/%d want %s/%d", tc.at, phase, n, tc.phase, tc.workers)
		}
	}
}
func TestLoadGateReleasesAfterPanic(t *testing.T) {
	r := runner{}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("missing injected panic")
			}
		}()
		r.underLoadGate(func() { panic("injected analysis panic") })
	}()
	done := make(chan struct{})
	go func() { r.loadGate.Lock(); r.loadGate.Unlock(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("analysis panic leaked load admission read lock")
	}
}
