package main

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"
)

type blockedLogSink struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
	log     bytes.Buffer
}

func (sink *blockedLogSink) Write(line []byte) (int, error) {
	sink.once.Do(func() { close(sink.started) })
	<-sink.release
	sink.mu.Lock()
	defer sink.mu.Unlock()
	return sink.log.Write(line)
}

func TestAsyncLogDropsLinesWhileSinkBlocked(t *testing.T) {
	sink := &blockedLogSink{started: make(chan struct{}), release: make(chan struct{})}
	log := newAsyncLog(sink)
	defer close(log.lines)
	_, _ = log.Write([]byte("first\n"))
	<-sink.started
	done := make(chan struct{})
	go func() {
		for range 200 {
			_, _ = log.Write([]byte("queued\n"))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		close(sink.release)
		<-done
		t.Fatal("logging waited for a blocked sink")
	}
	if got := log.dropped.Load(); got != 72 {
		t.Errorf("dropped = %d, want 72", got)
	}
	close(sink.release)
	log.flush()
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if !strings.Contains(sink.log.String(), "期间丢弃 72 条日志") {
		t.Fatal("drop summary was not emitted after the sink recovered")
	}
}
