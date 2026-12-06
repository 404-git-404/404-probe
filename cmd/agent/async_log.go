package main

import (
	"fmt"
	"io"
	"sync/atomic"
	"time"
)

// A single writer owns the sink, which may block indefinitely in journald.
type asyncLog struct {
	lines   chan []byte
	dropped atomic.Uint64
	pending atomic.Int64
}

func newAsyncLog(sink io.Writer) *asyncLog {
	log := &asyncLog{lines: make(chan []byte, 128)}
	go func() {
		for line := range log.lines {
			if _, err := sink.Write(line); err != nil {
				log.dropped.Add(1)
			} else if count := log.dropped.Swap(0); count != 0 {
				if _, err := fmt.Fprintf(sink, "%s WARN 期间丢弃 %d 条日志\n", time.Now().Format(time.RFC3339), count); err != nil {
					log.dropped.Add(count)
				}
			}
			log.pending.Add(-1)
		}
	}()
	return log
}

func (log *asyncLog) Write(line []byte) (int, error) {
	// slog retains its buffer, so enqueue an owned copy.
	if len(log.lines) == cap(log.lines) {
		log.dropped.Add(1)
		return len(line), nil
	}
	log.pending.Add(1)
	select {
	case log.lines <- append([]byte(nil), line...):
	default:
		log.dropped.Add(1)
		log.pending.Add(-1)
	}
	return len(line), nil
}

// The Agent can exit even if the sink is still blocked. Its workers may
// still be finishing, so leave the input channel available to them.
func (log *asyncLog) flush() {
	deadline := time.NewTimer(250 * time.Millisecond)
	defer deadline.Stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for log.pending.Load() > 0 {
		select {
		case <-deadline.C:
			return
		case <-ticker.C:
		}
	}
}
