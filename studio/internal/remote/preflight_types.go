package remote

type ServiceStartParams struct {
	Model               string   `json:"model"`
	ModelName           string   `json:"model_name"`
	Engine              string   `json:"engine"`
	EngineName          string   `json:"engine_name"`
	ContextSize         int64    `json:"context_size"`
	LANAccess           bool     `json:"lan_access"`
	EngineFamily        string   `json:"engine_family,omitempty"`
	Installation        string   `json:"installation,omitempty"`
	RuntimeReceipt      string   `json:"runtime_receipt,omitempty"`
	Port                int      `json:"port,omitempty"`
	GPULayers           *int     `json:"gpu_layers,omitempty"`
	Threads             *int     `json:"threads,omitempty"`
	ExtraArgs           []string `json:"extra_args,omitempty"`
	Formal              bool     `json:"formal,omitempty"`
	ForceMemoryOverride bool     `json:"force_memory_override,omitempty"`
}

type CandidateBenchmarkParams struct {
	Action              string   `json:"action"`
	ModelPath           string   `json:"model_path"`
	ModelName           string   `json:"model_name"`
	EnginePath          string   `json:"engine_path"`
	EngineName          string   `json:"engine_name"`
	Bundles             []string `json:"bundles"`
	ContextSize         int64    `json:"context_size,omitempty"`
	EngineFamily        string   `json:"engine_family,omitempty"`
	Backend             string   `json:"backend,omitempty"`
	Installation        string   `json:"installation,omitempty"`
	RuntimeReceipt      string   `json:"runtime_receipt,omitempty"`
	ReasoningMode       string   `json:"reasoning_mode,omitempty"`
	ReuseServiceID      string   `json:"reuse_service_id,omitempty"`
	InitialExclusivity  string   `json:"initial_exclusivity,omitempty"`
	ForceMemoryOverride bool     `json:"force_memory_override,omitempty"`
}
