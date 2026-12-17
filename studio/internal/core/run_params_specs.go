package core

import "strings"

const (
	RunParamsTierBalanced   = "balanced"
	RunParamsTierMemory     = "memory"
	RunParamsTierThroughput = "throughput"
	RunParamsTierCustom     = "custom"
)

type RunParams struct {
	ContextSize         int64    `json:"context_size"`
	GPULayers           *int     `json:"gpu_layers,omitempty"`
	Threads             *int     `json:"threads,omitempty"`
	FlashAttn           string   `json:"flash_attn,omitempty"`
	KVCacheType         string   `json:"kv_cache_type,omitempty"`
	ParallelSlots       string   `json:"parallel_slots,omitempty"`
	BatchSize           string   `json:"batch_size,omitempty"`
	UBatchSize          string   `json:"ubatch_size,omitempty"`
	SpecDraftMax        string   `json:"spec_draft_n_max,omitempty"`
	GPUMemoryUtil       string   `json:"gpu_memory_utilization,omitempty"`
	TensorParallel      string   `json:"tensor_parallel_size,omitempty"`
	KVCacheDtype        string   `json:"kv_cache_dtype,omitempty"`
	MaxNumSeqs          string   `json:"max_num_seqs,omitempty"`
	MaxTokens           string   `json:"max_tokens,omitempty"`
	MLXKVBits           string   `json:"mlx_kv_bits,omitempty"`
	MLXKVGroupSize      string   `json:"mlx_kv_group_size,omitempty"`
	MLXQuantizedKVStart string   `json:"mlx_quantized_kv_start,omitempty"`
	MLXPrefillStepSize  string   `json:"mlx_prefill_step_size,omitempty"`
	MLXMaxKVSize        string   `json:"mlx_max_kv_size,omitempty"`
	OMLXMaxConc         string   `json:"omlx_max_concurrent_requests,omitempty"`
	OMLXMemGuard        string   `json:"omlx_memory_guard,omitempty"`
	OMLXHotCache        string   `json:"omlx_hot_cache_max_size,omitempty"`
	OMLXSSDCache        string   `json:"omlx_paged_ssd_cache_max_size,omitempty"`
	OMLXNoCache         string   `json:"omlx_no_cache,omitempty"`
	ExtraArgs           []string `json:"extra_args,omitempty"`
}

type RunParamField string

const (
	RunParamGPULayers           RunParamField = "gpu_layers"
	RunParamThreads             RunParamField = "threads"
	RunParamFlashAttn           RunParamField = "flash_attn"
	RunParamKVCacheType         RunParamField = "kv_cache_type"
	RunParamParallelSlots       RunParamField = "parallel_slots"
	RunParamBatchSize           RunParamField = "batch_size"
	RunParamUBatchSize          RunParamField = "ubatch_size"
	RunParamSpecDraftMax        RunParamField = "spec_draft_n_max"
	RunParamGPUMemoryUtil       RunParamField = "gpu_memory_utilization"
	RunParamTensorParallel      RunParamField = "tensor_parallel_size"
	RunParamKVCacheDtype        RunParamField = "kv_cache_dtype"
	RunParamMaxNumSeqs          RunParamField = "max_num_seqs"
	RunParamMaxTokens           RunParamField = "max_tokens"
	RunParamMLXKVBits           RunParamField = "mlx_kv_bits"
	RunParamMLXKVGroupSize      RunParamField = "mlx_kv_group_size"
	RunParamMLXQuantizedKVStart RunParamField = "mlx_quantized_kv_start"
	RunParamMLXPrefillStepSize  RunParamField = "mlx_prefill_step_size"
	RunParamMLXMaxKVSize        RunParamField = "mlx_max_kv_size"
	RunParamOMLXMaxConc         RunParamField = "omlx_max_concurrent_requests"
	RunParamOMLXMemGuard        RunParamField = "omlx_memory_guard"
	RunParamOMLXHotCache        RunParamField = "omlx_hot_cache_max_size"
	RunParamOMLXSSDCache        RunParamField = "omlx_paged_ssd_cache_max_size"
	RunParamOMLXNoCache         RunParamField = "omlx_no_cache"
)

type runParamSpec struct {
	key      string
	names    []string
	boolean  bool
	flagOnly bool
	field    func(*RunParams) *string
}

var (
	gpuLayerFlagNames = []string{"--n-gpu-layers", "-ngl", "--gpu-layers"}
	threadFlagNames   = []string{"--threads", "-t"}
	flashAttnSpec     = runParamSpec{"-fa", []string{"-fa", "--flash-attn"}, true, false, func(p *RunParams) *string { return &p.FlashAttn }}
	parallelSpec      = runParamSpec{"-np", []string{"-np", "--parallel"}, false, false, func(p *RunParams) *string { return &p.ParallelSlots }}
	batchSizeSpec     = runParamSpec{"-b", []string{"-b", "--batch-size"}, false, false, func(p *RunParams) *string { return &p.BatchSize }}
	ubatchSizeSpec    = runParamSpec{"-ub", []string{"-ub", "--ubatch-size"}, false, false, func(p *RunParams) *string { return &p.UBatchSize }}
	specDraftMaxSpec  = runParamSpec{"--spec-draft-n-max", []string{"--spec-draft-n-max", "--draft-max", "--draft-n", "--draft"}, false, false, func(p *RunParams) *string { return &p.SpecDraftMax }}
	cacheKSpec        = runParamSpec{"-ctk", []string{"-ctk", "--cache-type-k"}, false, false, nil}
	cacheVSpec        = runParamSpec{"-ctv", []string{"-ctv", "--cache-type-v"}, false, false, nil}
	gpuLayerSpec      = runParamSpec{"-ngl", gpuLayerFlagNames, false, false, nil}
	threadSpec        = runParamSpec{"-t", threadFlagNames, false, false, nil}
	vllmSpecs         = []runParamSpec{
		{"--gpu-memory-utilization", []string{"--gpu-memory-utilization", "--device-memory-utilization"}, false, false, func(p *RunParams) *string { return &p.GPUMemoryUtil }},
		{"--tensor-parallel-size", []string{"--tensor-parallel-size", "-tp"}, false, false, func(p *RunParams) *string { return &p.TensorParallel }},
		{"--kv-cache-dtype", []string{"--kv-cache-dtype"}, false, false, func(p *RunParams) *string { return &p.KVCacheDtype }},
		{"--max-num-seqs", []string{"--max-num-seqs"}, false, false, func(p *RunParams) *string { return &p.MaxNumSeqs }},
	}
	mlxMaxTokensSpec        = runParamSpec{"--max-tokens", []string{"--max-tokens"}, false, false, func(p *RunParams) *string { return &p.MaxTokens }}
	mlxKVBitsSpec           = runParamSpec{"--kv-bits", []string{"--kv-bits"}, false, false, func(p *RunParams) *string { return &p.MLXKVBits }}
	mlxKVGroupSizeSpec      = runParamSpec{"--kv-group-size", []string{"--kv-group-size"}, false, false, func(p *RunParams) *string { return &p.MLXKVGroupSize }}
	mlxQuantizedKVStartSpec = runParamSpec{"--quantized-kv-start", []string{"--quantized-kv-start"}, false, false, func(p *RunParams) *string { return &p.MLXQuantizedKVStart }}
	mlxPrefillStepSizeSpec  = runParamSpec{"--prefill-step-size", []string{"--prefill-step-size"}, false, false, func(p *RunParams) *string { return &p.MLXPrefillStepSize }}
	mlxMaxKVSizeSpec        = runParamSpec{"--max-kv-size", []string{"--max-kv-size"}, false, false, func(p *RunParams) *string { return &p.MLXMaxKVSize }}
	mlxSpecs                = []runParamSpec{
		mlxMaxTokensSpec,
		mlxKVBitsSpec,
		mlxKVGroupSizeSpec,
		mlxQuantizedKVStartSpec,
		mlxPrefillStepSizeSpec,
		mlxMaxKVSizeSpec,
	}
	omlxSpecs = []runParamSpec{
		{"--max-concurrent-requests", []string{"--max-concurrent-requests"}, false, false, func(p *RunParams) *string { return &p.OMLXMaxConc }},
		{"--memory-guard", []string{"--memory-guard"}, false, false, func(p *RunParams) *string { return &p.OMLXMemGuard }},
		{"--hot-cache-max-size", []string{"--hot-cache-max-size"}, false, false, func(p *RunParams) *string { return &p.OMLXHotCache }},
		{"--paged-ssd-cache-max-size", []string{"--paged-ssd-cache-max-size"}, false, false, func(p *RunParams) *string { return &p.OMLXSSDCache }},
		{"--no-cache", []string{"--no-cache"}, false, true, func(p *RunParams) *string { return &p.OMLXNoCache }},
	}
	drawerRunParamValues = map[string][]string{
		"-np": {"2", "4"}, "--gpu-memory-utilization": {"0.85", "0.90", "0.95"}, "--tensor-parallel-size": {"2", "4"},
		"--kv-cache-dtype": {"fp8"}, "--max-num-seqs": {"16", "64", "256"}, "--max-tokens": {"4096", "8192", "16384"},
		"-ctk": {"f16", "q8_0", "q4_0"}, "-fa": {"on"},
		"--max-concurrent-requests": {"1", "4", "8", "16"},
		"--memory-guard":            {"safe", "balanced", "aggressive"},
		"--hot-cache-max-size":      {"2GB", "4GB", "8GB", "16GB"},
		"--paged-ssd-cache-max-size": {"0", "10GB", "20GB", "50GB"},
		"--no-cache":                {"on"},
	}
	llamaRunParamFieldSpecs = map[RunParamField][]runParamSpec{
		RunParamGPULayers:     {gpuLayerSpec},
		RunParamThreads:       {threadSpec},
		RunParamFlashAttn:     {flashAttnSpec},
		RunParamKVCacheType:   {cacheKSpec, cacheVSpec},
		RunParamParallelSlots: {parallelSpec},
		RunParamBatchSize:     {batchSizeSpec},
		RunParamUBatchSize:    {ubatchSizeSpec},
		RunParamSpecDraftMax:  {specDraftMaxSpec},
	}
)

func isLlamaFamily(family string) bool { return family == "" || family == "llama-cpp" }

func runParamSpecsForFamily(family string) []runParamSpec {
	switch {
	case isLlamaFamily(family):
		return []runParamSpec{flashAttnSpec, cacheKSpec, cacheVSpec, parallelSpec, batchSizeSpec, ubatchSizeSpec, specDraftMaxSpec, gpuLayerSpec, threadSpec}
	case family == "vllm":
		return vllmSpecs
	case family == "mlx-lm":
		return mlxSpecs
	case family == "omlx":
		return omlxSpecs
	}
	return nil
}

func findSpecByKey(specs []runParamSpec, key string) []runParamSpec {
	for _, spec := range specs {
		if spec.key == key {
			return []runParamSpec{spec}
		}
	}
	return nil
}

func runParamFieldSpecs(family string, field RunParamField) []runParamSpec {
	switch {
	case isLlamaFamily(family):
		return llamaRunParamFieldSpecs[field]
	case family == "vllm":
		return findSpecByKey(vllmSpecs, "--"+strings.ReplaceAll(string(field), "_", "-"))
	case family == "mlx-lm":
		return findSpecByKey(mlxSpecs, "--"+strings.ReplaceAll(strings.TrimPrefix(string(field), "mlx_"), "_", "-"))
	case family == "omlx":
		return findSpecByKey(omlxSpecs, "--"+strings.ReplaceAll(strings.TrimPrefix(string(field), "omlx_"), "_", "-"))
	}
	return nil
}
