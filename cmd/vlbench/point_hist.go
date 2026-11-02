package main

import (
	"math"
	"math/bits"
)

// 256 subdivisions per power-of-two interval; reported quantiles are bucket
// upper bounds with <= 0.390625% relative quantization error above 256ns.
type nsHistogram struct {
	Counts   [64 * 256]uint64
	Count    uint64
	Sum      float64
	Min, Max uint64
}
type histBin struct {
	Index int    `json:"index"`
	Count uint64 `json:"count"`
}
type histSummary struct {
	Count uint64    `json:"count"`
	Mean  float64   `json:"mean_ns"`
	Min   uint64    `json:"min_ns"`
	P50   uint64    `json:"p50_ns"`
	P95   uint64    `json:"p95_ns"`
	P99   uint64    `json:"p99_ns"`
	Max   uint64    `json:"max_ns"`
	Bins  []histBin `json:"bins"`
}

func histogramIndex(n uint64) int {
	if n < 256 {
		return int(n)
	}
	shift := bits.Len64(n) - 9
	return (shift+1)*256 + int(n>>shift) - 256
}
func histogramUpper(i int) uint64 {
	if i < 256 {
		return uint64(i)
	}
	shift := i/256 - 1
	upper := uint64(257+i%256) << shift
	if upper == 0 {
		return ^uint64(0)
	}
	return upper - 1
}
func (h *nsHistogram) add(n uint64) {
	h.Counts[histogramIndex(n)]++
	h.Count++
	h.Sum += float64(n)
	if h.Count == 1 || n < h.Min {
		h.Min = n
	}
	if n > h.Max {
		h.Max = n
	}
}
func (h *nsHistogram) summary() histSummary {
	s := histSummary{Count: h.Count, Min: h.Min, Max: h.Max}
	if h.Count == 0 {
		return s
	}
	s.Mean = h.Sum / float64(h.Count)
	targets := []uint64{uint64(math.Ceil(float64(h.Count) * .5)),
		uint64(math.Ceil(float64(h.Count) * .95)), uint64(math.Ceil(float64(h.Count) * .99))}
	values := []*uint64{&s.P50, &s.P95, &s.P99}
	var cumulative uint64
	cursor := 0
	for i, count := range h.Counts {
		if count == 0 {
			continue
		}
		s.Bins = append(s.Bins, histBin{i, count})
		cumulative += count
		for cursor < len(targets) && cumulative >= targets[cursor] {
			*values[cursor] = min(h.Max, histogramUpper(i))
			cursor++
		}
	}
	return s
}
