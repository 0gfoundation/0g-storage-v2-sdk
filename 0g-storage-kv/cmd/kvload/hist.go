package main

import (
	"math"
	"time"
)

// histGrowth is the ratio of a bucket's bounds: a quantile reads within 2%
// of the exact one.
const histGrowth = 1.02

// histBuckets reaches past an hour in steps of histGrowth from 1µs; a
// slower sample lands in the last bucket, and the slowest is kept exactly.
const histBuckets = 1200

// hist is a latency histogram of fixed size, however long the run: bucket
// 0 holds samples under 1µs, bucket i > 0 those in [g^(i-1), g^i) µs.
type hist struct {
	n      uint64
	max    time.Duration
	counts [histBuckets]uint64
}

func (h *hist) add(d time.Duration) {
	h.n++
	h.max = max(h.max, d)
	h.counts[bucket(d)]++
}

// merge adds o's samples to h.
func (h *hist) merge(o *hist) {
	h.n += o.n
	h.max = max(h.max, o.max)
	for i, c := range o.counts {
		h.counts[i] += c
	}
}

// quantile is the upper bound of the bucket holding the q-th sample, at
// most the slowest sample; 0 for an empty histogram.
func (h *hist) quantile(q float64) time.Duration {
	if h.n == 0 {
		return 0
	}
	rank := max(uint64(math.Ceil(q*float64(h.n))), 1)
	var seen uint64
	for i, c := range h.counts {
		if seen += c; seen >= rank {
			return min(upper(i), h.max)
		}
	}
	return h.max
}

func bucket(d time.Duration) int {
	us := float64(d) / float64(time.Microsecond)
	if us < 1 {
		return 0
	}
	return min(int(math.Log(us)/math.Log(histGrowth))+1, histBuckets-1)
}

func upper(i int) time.Duration {
	return time.Duration(math.Pow(histGrowth, float64(i)) * float64(time.Microsecond))
}
