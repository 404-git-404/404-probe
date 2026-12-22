package agent

import (
	"context"
	"sync/atomic"
	"time"

	"404-probe/internal/protocol"
)

const (
	diskStatusUnknown int32 = iota
	diskStatusOK
	diskStatusError
)

type reportIO struct {
	benchInput   chan benchmarkInput
	benchmark    atomic.Pointer[protocol.BenchmarkResult]
	updateInput  chan systemUpdateInput
	systemUpdate atomic.Pointer[systemUpdateSample]
	diskStatus   atomic.Int32
	hardware     atomic.Pointer[hardwareSample]
	diskStalls   atomic.Pointer[diskStallSample]
}

type benchmarkInput struct {
	cpu, load float64
	response  protocol.ReportResponse
	at        time.Time
}

type systemUpdateInput struct {
	supported bool
	request   *protocol.SystemUpdateRequest
}

type systemUpdateSample struct {
	capability string
	result     *protocol.SystemUpdateResult
}

func (r *Runner) startReportIO(ctx context.Context) {
	state := &reportIO{benchInput: make(chan benchmarkInput, 1), updateInput: make(chan systemUpdateInput, 1)}
	r.reportIO = state
	go r.runBenchmarkIO(ctx, state)
	go r.runSystemUpdateIO(ctx, state)
	go r.runHardwareIO(ctx, state)
	go r.runPhysicalStallIO(ctx, state)
}

func (r *Runner) runBenchmarkIO(ctx context.Context, io *reportIO) {
	r.openBenchmarkState()
	io.benchmark.Store(r.benchmark.pending())
	for {
		select {
		case <-ctx.Done():
			return
		case next := <-io.benchInput:
			r.updateBenchmark(ctx, next.cpu, next.load, next.response, next.at)
			r.collectFinishedBenchmark()
			io.benchmark.Store(r.benchmark.pending())
		}
	}
}

func (r *Runner) runSystemUpdateIO(ctx context.Context, io *reportIO) {
	var state systemUpdateReports
	for {
		select {
		case <-ctx.Done():
			return
		case next := <-io.updateInput:
			state.supported = next.supported
			var sample protocol.Report
			switch io.diskStatus.Load() {
			case diskStatusError:
				sample.HostHealth = &protocol.HostHealth{Disk: protocol.DiskHealth{Status: protocol.DiskError}}
			case diskStatusOK:
				sample.HostHealth = &protocol.HostHealth{Disk: protocol.DiskHealth{Status: protocol.DiskOK}}
			}
			r.prepareSystemUpdateIO(&state, &sample)
			io.systemUpdate.Store(&systemUpdateSample{sample.SystemUpdate, sample.SystemUpdateResult})
			r.queueSystemUpdate(&state, sample.SystemUpdate, next.request)
		}
	}
}
