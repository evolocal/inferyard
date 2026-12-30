package catalog

import "math"

const VRAMFraction = GPUMemoryFraction

func EstimateKVBytes(sizeBytes, contextSize int64, kvFactor float64, arch ModelKVArch) int64 {
	if sizeBytes <= 0 {
		return 0
	}
	_, kvGB := EstimateModelWeightsAndKVGBWithArch(float64(sizeBytes)/float64(GiB), contextSize, kvFactor, arch)
	if kvGB <= 0 {
		return 0
	}
	return int64(math.Round(kvGB * float64(GiB)))
}

func EstimateWeightsAndKVBytes(sizeBytes, contextSize int64, kvFactor float64, arch ModelKVArch) (weightsBytes, kvBytes, totalBytes int64) {
	if sizeBytes <= 0 {
		return 0, 0, 0
	}
	weightsBytes = EstimateMemoryBytes(sizeBytes)
	kvBytes = EstimateKVBytes(sizeBytes, contextSize, kvFactor, arch)
	return weightsBytes, kvBytes, weightsBytes + kvBytes
}
