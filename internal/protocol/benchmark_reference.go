package protocol

// Estimated top-end CPU scores, scaled from format 3 WSL2 measurements.
const (
	BenchmarkReferenceCPUSingle     = 6749.0991822256965 // workloads per second
	BenchmarkReferenceCPUMulti      = 441112.9855707541  // workloads per second
	BenchmarkReferenceMemoryGBPS    = 550
	BenchmarkReferenceRandReadMBPS  = 1500
	BenchmarkReferenceRandWriteMBPS = 1200
	BenchmarkReferenceSeqReadMBPS   = 14000
	BenchmarkReferenceSeqWriteMBPS  = 12000
)
