package blockio

import (
	"sort"
	"time"
	"unsafe"
)

const Alignment = 4096

func Aligned(size int) []byte {
	buf := make([]byte, size+Alignment-1)
	start := uintptr(unsafe.Pointer(&buf[0]))
	offset := int((-start) & (Alignment - 1))
	return buf[offset : offset+size]
}

func MedianMicroseconds(samples []time.Duration) float64 {
	if len(samples) == 0 {
		return 0
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	middle := (float64(samples[len(samples)/2]) + float64(samples[(len(samples)-1)/2])) / 2
	return max(middle/float64(time.Microsecond), 0.001)
}
