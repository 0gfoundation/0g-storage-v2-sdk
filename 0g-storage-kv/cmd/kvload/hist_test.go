package main

import (
	"testing"
	"time"
)

// A quantile is within the histogram's 2% steps of the exact one, never
// past the slowest sample; an empty histogram reads 0.
func TestHistQuantiles(t *testing.T) {
	var h hist
	if got := h.quantile(0.5); got != 0 {
		t.Fatalf("an empty histogram's p50 = %v, want 0", got)
	}
	for ms := 1; ms <= 1000; ms++ {
		h.add(time.Duration(ms) * time.Millisecond)
	}
	for _, c := range []struct {
		q    float64
		want time.Duration
	}{{0.5, 500 * time.Millisecond}, {0.95, 950 * time.Millisecond}, {0.99, 990 * time.Millisecond}} {
		got := h.quantile(c.q)
		if got < c.want || got > c.want+c.want/50 {
			t.Errorf("p%v = %v, want %v within 2%%", c.q*100, got, c.want)
		}
	}
	if got := h.quantile(1); got != time.Second {
		t.Errorf("p100 = %v, want the slowest sample, 1s", got)
	}
	if h.n != 1000 {
		t.Errorf("n = %d, want 1000", h.n)
	}
}

// Merging a window into the run's histogram adds its samples, and a reset
// window reads empty.
func TestHistMergeAndReset(t *testing.T) {
	var run, win hist
	win.add(10 * time.Millisecond)
	win.add(time.Hour)
	run.merge(&win)
	if run.n != 2 || run.quantile(1) != time.Hour {
		t.Fatalf("merged: n %d, max %v; want 2 and 1h", run.n, run.quantile(1))
	}
	win = hist{}
	if win.quantile(0.99) != 0 {
		t.Fatal("a reset window is not empty")
	}
	var tiny hist
	tiny.add(0)
	if got := tiny.quantile(0.5); got != 0 {
		t.Fatalf("a zero sample's p50 = %v, want 0", got)
	}
}
