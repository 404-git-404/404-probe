package protocol

// Estimated top-end benchmarks. CPU and memory were measured on an i5-14600K
// in WSL2 using benchmark format 3 and scaled to the reference platforms.
const (
	BenchmarkReferenceCPUSingle      = 6749.0991822256965 // workloads per second
	BenchmarkReferenceCPUMulti       = 441112.9855707541  // workloads per second
	BenchmarkReferenceMemoryBytes    = 256 << 30
	BenchmarkReferenceMemoryGBPS     = 21.67630102953913
	BenchmarkReferenceSeqReadMBPS    = 14000
	BenchmarkReferenceSeqWriteMBPS   = 12000
	BenchmarkReferenceRandReadP90US  = 50
	BenchmarkReferenceRandWriteP90US = 20
)
