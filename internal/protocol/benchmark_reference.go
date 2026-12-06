package protocol

// Estimated top-end benchmarks. CPU and memory were measured on an i5-14600K
// in WSL2 using benchmark format 2 and scaled to the reference platforms.
const (
	BenchmarkReferenceCPUSingle      = 3419.1165864706686 // workloads per second
	BenchmarkReferenceCPUMulti       = 184531.60933093034 // workloads per second
	BenchmarkReferenceMemoryGBPS     = 16.427631687429788
	BenchmarkReferenceSeqReadMBPS    = 14000
	BenchmarkReferenceSeqWriteMBPS   = 12000
	BenchmarkReferenceRandReadP90US  = 50
	BenchmarkReferenceRandWriteP90US = 20
)
