package benchmark

import (
	"compress/flate"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"404-probe/internal/protocol"
	"github.com/shirou/gopsutil/v4/mem"
	"golang.org/x/sys/unix"
)

const (
	mebibyte         = 1 << 20
	flateChunkSize   = 64 << 10
	sortChunkSize    = 1_048_576
	cpuPhaseDuration = 3 * time.Second
	matrixSide       = 64
	memoryCopySize   = 4 * mebibyte
)

var errBenchmarkPriority = errors.New("benchmark priority could not be set")

func Supported() bool { return true }

// Workers exit with the thread locked so the runtime discards threads whose
// priority was lowered. The Agent's normal work keeps its original priority.
func lowerThreadPriority() bool {
	runtime.LockOSThread()
	niceErr := unix.Setpriority(unix.PRIO_PROCESS, 0, 19)
	const idleIOClass = 3 << 13
	_, _, ioErr := unix.Syscall(unix.SYS_IOPRIO_SET, 1, 0, idleIOClass)
	return niceErr == nil && ioErr == 0
}

func measure(ctx context.Context, stateDir string, result protocol.BenchmarkResult) protocol.BenchmarkResult {
	if !lowerThreadPriority() {
		addSkip(&result, "priority_unavailable")
		return result
	}
	var priorityFailed atomic.Bool
	cores := VisibleCores()
	result.CPUSingle = cpuScore(ctx, 1, availableMemory(), &priorityFailed)
	result.CPUThreads = min(cores, 256)
	result.CPUMulti = cpuScore(ctx, result.CPUThreads, availableMemory(), &priorityFailed)
	if priorityFailed.Load() {
		addSkip(&result, "priority_unavailable")
	}
	if ctx.Err() == nil && result.CPUSingle == nil {
		addSkip(&result, "cpu_single_no_samples")
	}
	if ctx.Err() == nil && result.CPUMulti == nil {
		addSkip(&result, "cpu_multi_no_samples")
	}
	measureMemory(ctx, availableMemory(), cores, &result, memorySpeed)
	if ctx.Err() == nil {
		measureDisk(ctx, stateDir, &result)
	} else {
		result.Skipped = append(result.Skipped, "timeout")
	}
	return result
}

func measureMemory(ctx context.Context, available uint64, workers int, result *protocol.BenchmarkResult, measure func(context.Context, int, int, *atomic.Bool) *float64) {
	size := min(256*mebibyte, available/4) &^ 1
	if size < 32*mebibyte {
		addSkip(result, "mem_low")
	} else if ctx.Err() == nil {
		// Source and destination share the reported allocation.
		result.MemBufferBytes = size
		result.MemThreads = workers
		var priorityFailed atomic.Bool
		result.MemGBPS = measure(ctx, int(size/2), workers, &priorityFailed)
		if priorityFailed.Load() {
			addSkip(result, "priority_unavailable")
		}
	}
}

func randomData() *rand.Rand { return rand.New(rand.NewPCG(404, 170)) }

func sortElements(workers int, available uint64) int {
	const intBytes = strconv.IntSize / 8
	return int(min(sortChunkSize, available/4/(uint64(workers)*intBytes)))
}

func cpuScore(ctx context.Context, workers int, available uint64, priorityFailed *atomic.Bool) *float64 {
	elements := sortElements(workers, available)
	if elements < 2 {
		return nil
	}
	workloads := [...]func() func(){
		flateWork, func() func() { return sortWork(elements) }, matrixWork, aesGCMWork, sha256Work,
	}
	// Start timing after worker setup so phase timing excludes scratch allocation.
	var logTotal float64
	for _, newWork := range workloads {
		if ctx.Err() != nil {
			return nil
		}
		var ready, done sync.WaitGroup
		ready.Add(workers)
		done.Add(workers)
		start := make(chan struct{})
		var until time.Time
		var count atomic.Uint64
		for range workers {
			go func() {
				defer done.Done()
				if !lowerThreadPriority() {
					priorityFailed.Store(true)
					ready.Done()
					return
				}
				work := newWork()
				ready.Done()
				<-start
				var iterations uint64
				for ctx.Err() == nil && time.Now().Before(until) {
					work()
					if !time.Now().After(until) {
						iterations++
					}
				}
				count.Add(iterations)
			}()
		}
		ready.Wait()
		until = time.Now().Add(cpuPhaseDuration)
		close(start)
		done.Wait()
		if count.Load() == 0 || ctx.Err() != nil {
			return nil
		}
		logTotal += math.Log(float64(count.Load()) / cpuPhaseDuration.Seconds())
	}
	score := math.Exp(logTotal / float64(len(workloads)))
	return &score
}

func flateWork() func() {
	const alphabet = " aaaabbccdddeeeeeffgghhhiiiijkllmmnnnnoooopqrrrrsssstttttuuuvvwwxyyz\n"
	text := make([]byte, flateChunkSize)
	rng := randomData()
	for i := range text {
		text[i] = alphabet[rng.IntN(len(alphabet))]
	}
	writer, _ := flate.NewWriter(io.Discard, flate.BestSpeed)
	return func() {
		writer.Reset(io.Discard)
		_, _ = writer.Write(text)
		_ = writer.Close()
	}
}

func sortWork(elements int) func() {
	values := make([]int, elements)
	return func() {
		rng := randomData()
		for i := range values {
			values[i] = int(rng.Uint32() & math.MaxInt32)
		}
		sort.Ints(values)
	}
}

func matrixWork() func() {
	var a, b, product [matrixSide][matrixSide]float64
	rng := randomData()
	for i := range a {
		for j := range a[i] {
			a[i][j], b[i][j] = rng.Float64(), rng.Float64()
		}
	}
	return func() {
		for i := range product {
			clear(product[i][:])
			for k, value := range a[i] {
				for j, other := range b[k] {
					product[i][j] += value * other
				}
			}
		}
		runtime.KeepAlive(product)
	}
}

func cryptoBlock() []byte {
	block := make([]byte, 64<<10)
	for offset := range block {
		block[offset] = byte(offset)
	}
	return block
}

func aesGCMWork() func() {
	block, _ := aes.NewCipher(make([]byte, 32))
	gcm, _ := cipher.NewGCM(block)
	plain := cryptoBlock()
	sealed := make([]byte, 0, len(plain)+gcm.Overhead())
	var nonce [12]byte
	var sequence uint64
	return func() {
		binary.LittleEndian.PutUint64(nonce[:], sequence)
		sequence++
		sealed = gcm.Seal(sealed[:0], nonce[:], plain, nil)
		runtime.KeepAlive(sealed)
	}
}

func sha256Work() func() {
	block := cryptoBlock()
	return func() {
		sum := sha256.Sum256(block)
		runtime.KeepAlive(sum)
	}
}

func memoryBuffers(size int) (src, dst []byte) {
	src, dst = make([]byte, size), make([]byte, size)
	pageSize := os.Getpagesize()
	for i := 0; i < size; i += pageSize {
		src[i], dst[i] = 1, 1
	}
	return src, dst
}

func memorySpeed(ctx context.Context, size, workers int, priorityFailed *atomic.Bool) *float64 {
	var ready, done sync.WaitGroup
	ready.Add(workers)
	done.Add(workers)
	start := make(chan struct{})
	var until time.Time
	counts := make([]uint64, workers)
	for worker := range workers {
		go func() {
			defer done.Done()
			if !lowerThreadPriority() {
				priorityFailed.Store(true)
				ready.Done()
				return
			}
			chunkSize := size / workers
			if worker < size%workers {
				chunkSize++
			}
			src, dst := memoryBuffers(chunkSize)
			ready.Done()
			<-start
			if !priorityFailed.Load() {
				counts[worker] = memoryCopyWindow(ctx, src, dst, until)
			}
			runtime.KeepAlive(dst)
		}()
	}
	ready.Wait()
	started := time.Now()
	until = started.Add(time.Second)
	close(start)
	done.Wait()
	elapsed := time.Since(started)

	var bytes uint64
	for _, count := range counts {
		bytes += count
	}
	if bytes == 0 {
		return nil
	}
	speed := float64(bytes) / elapsed.Seconds() / 1e9
	return &speed
}

func memoryCopyWindow(ctx context.Context, src, dst []byte, until time.Time) uint64 {
	var bytes uint64
	var offset int
	for ctx.Err() == nil && time.Now().Before(until) {
		end := min(offset+memoryCopySize, len(src))
		bytes += uint64(copy(dst[offset:end], src[offset:end]))
		offset = end
		if offset == len(src) {
			offset = 0
		}
	}
	return bytes
}

func readValue(path string) string {
	data, _ := os.ReadFile(path)
	return strings.TrimSpace(string(data))
}

func readNumber(path string) uint64 {
	value, _ := strconv.ParseUint(readValue(path), 10, 64)
	return value
}

func cgroupDirs(controller string) []string {
	const root = "/sys/fs/cgroup"
	for line := range strings.SplitSeq(readValue("/proc/self/cgroup"), "\n") {
		fields := strings.SplitN(line, ":", 3)
		if len(fields) != 3 {
			continue
		}
		base := root
		if fields[1] != "" {
			if !strings.Contains(","+fields[1]+",", ","+controller+",") {
				continue
			}
			base = filepath.Join(root, controller)
			if _, err := os.Stat(base); err != nil && controller == "cpu" {
				base = filepath.Join(root, "cpu,cpuacct")
			}
		}
		path := filepath.Join(base, filepath.Clean("/"+fields[2]))
		var dirs []string
		for path != base {
			dirs = append(dirs, path)
			path = filepath.Dir(path)
		}
		return append(dirs, base)
	}
	return nil
}

func VisibleCores() int {
	cores := min(runtime.NumCPU(), runtime.GOMAXPROCS(0))
	for _, dir := range cgroupDirs("cpu") {
		var quota, period uint64
		if fields := strings.Fields(readValue(filepath.Join(dir, "cpu.max"))); len(fields) == 2 {
			quota, _ = strconv.ParseUint(fields[0], 10, 64)
			period, _ = strconv.ParseUint(fields[1], 10, 64)
		} else {
			quota = readNumber(filepath.Join(dir, "cpu.cfs_quota_us"))
			period = readNumber(filepath.Join(dir, "cpu.cfs_period_us"))
		}
		if quota > 0 && period > 0 {
			cores = min(cores, int((quota+period-1)/period))
		}
	}
	return max(1, cores)
}

func availableMemory() uint64 {
	var available uint64
	if info, err := mem.VirtualMemory(); err == nil {
		available = info.Available
	}
	for _, dir := range cgroupDirs("memory") {
		limit, used := readNumber(filepath.Join(dir, "memory.max")), readNumber(filepath.Join(dir, "memory.current"))
		if limit == 0 {
			limit, used = readNumber(filepath.Join(dir, "memory.limit_in_bytes")), readNumber(filepath.Join(dir, "memory.usage_in_bytes"))
		}
		if limit > 0 {
			available = min(available, limit-min(used, limit))
		}
	}
	return available
}
