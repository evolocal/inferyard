package inferyard

import (
	"errors"
	"strings"
)

const AssetScanDefinition = "asset-scan.v1"

type ScannedModel struct {
	Path          string  `json:"path" strict:"trim"`
	DeletePath    string  `json:"delete_path,omitempty" strict:"empty"`
	Name          string  `json:"name" strict:"opt,trim"`
	Format        string  `json:"format"`
	SizeBytes     *int64  `json:"size_bytes" strict:"opt"`
	Architecture  *string `json:"architecture" strict:"opt,empty"`
	ContextLength *int64  `json:"context_length" strict:"opt,pos"`
	BlockCount         *int64  `json:"block_count,omitempty" strict:"opt,pos"`
	HeadCountKV        *int64  `json:"head_count_kv,omitempty" strict:"opt,pos"`
	HeadDim            *int64  `json:"head_dim,omitempty" strict:"opt,pos"`
	KVElementsPerToken *int64  `json:"kv_elements_per_token,omitempty" strict:"opt,pos"`
	FileType      *int64  `json:"file_type,omitempty" strict:"opt"`
	QuantFormat   string  `json:"quant_format,omitempty" strict:"empty"`
	Available     bool    `json:"available"`
	Reason        *string `json:"reason" strict:"opt,empty"`
	Deletable     *bool   `json:"deletable,omitempty" strict:"nonnull"`
}

type ScannedEngine struct {
	Path         string  `json:"path" strict:"trim"`
	DeletePath   string  `json:"delete_path,omitempty" strict:"empty"`
	Receipt      *string `json:"receipt" strict:"opt,trim"`
	ModifiedNs   int64   `json:"modified_ns"`
	Family       string  `json:"family,omitempty" strict:"empty"`
	Version      string  `json:"version,omitempty" strict:"empty"`
	Distribution string  `json:"distribution,omitempty" strict:"empty"`
	Backend      string  `json:"backend,omitempty" strict:"empty"`
	InstallMode  string  `json:"install_mode,omitempty" strict:"empty"`
	Python       string            `json:"python,omitempty" strict:"empty"`
	Packages     map[string]string `json:"packages,omitempty" strict:"nullable,empty"`
	Managed      *bool             `json:"managed,omitempty"`
	Deletable    *bool             `json:"deletable,omitempty"`
}

type ScannedRoot struct {
	Path           string `json:"path" strict:"trim"`
	Kind           string `json:"kind"`
	DiskUsageBytes int64  `json:"disk_usage_bytes"`
	DiskFreeBytes  *int64 `json:"disk_free_bytes" strict:"opt"`
}

type AssetScan struct {
	Definition        string          `json:"definition"`
	Models            []ScannedModel  `json:"models"`
	Engines           []ScannedEngine `json:"engines"`
	Roots             []ScannedRoot   `json:"roots,omitempty"`
	TotalModelBytes   *int64          `json:"total_model_bytes,omitempty" strict:"nonnull"`
	ModelRequestsSent int             `json:"model_requests_sent"`
}

func ParseAssetScan(raw []byte) (AssetScan, error) {
	invalid := errors.New("invalid asset scan result")
	data, err := unwrapStrictCommandDetails(raw, "assets scan", "scanned", false)
	if err != nil {
		return AssetScan{}, invalid
	}
	var out AssetScan
	if err := decodeStrictShape(data, &out); err != nil ||
		out.Definition != AssetScanDefinition || out.ModelRequestsSent != 0 {
		return AssetScan{}, invalid
	}
	for _, r := range out.Roots {
		if r.Kind != "models" && r.Kind != "engines" {
			return AssetScan{}, invalid
		}
	}
	for _, m := range out.Models {
		if m.Format != "gguf" && m.Format != "ninfer" && m.Format != "directory" {
			return AssetScan{}, invalid
		}
		if m.Available && m.Reason != nil && *m.Reason != "" {
			return AssetScan{}, invalid
		}
		if !m.Available && (m.Reason == nil || strings.TrimSpace(*m.Reason) == "") {
			return AssetScan{}, invalid
		}
	}
	return out, nil
}
