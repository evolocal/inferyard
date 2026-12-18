package platforms

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

// ScannedModel is the typed representation of one local model discovered by ScanAssets.
type ScannedModel struct {
	Path               string  `json:"path" strict:"trim"`
	DeletePath         string  `json:"delete_path,omitempty" strict:"empty"`
	Name               string  `json:"name" strict:"opt,trim"`
	Format             string  `json:"format"`
	SizeBytes          *int64  `json:"size_bytes" strict:"opt"`
	Architecture       *string `json:"architecture" strict:"opt,empty"`
	ContextLength      *int64  `json:"context_length" strict:"opt,pos"`
	BlockCount         *int64  `json:"block_count,omitempty" strict:"opt,pos"`
	HeadCountKV        *int64  `json:"head_count_kv,omitempty" strict:"opt,pos"`
	HeadDim            *int64  `json:"head_dim,omitempty" strict:"opt,pos"`
	KVElementsPerToken *int64  `json:"kv_elements_per_token,omitempty" strict:"opt,pos"`
	FileType           *int64  `json:"file_type,omitempty" strict:"opt"`
	QuantFormat        string  `json:"quant_format,omitempty" strict:"empty"`
	Available          bool    `json:"available"`
	Reason             *string `json:"reason" strict:"opt,empty"`
	Deletable          *bool   `json:"deletable,omitempty" strict:"nonnull"`
}

// ScannedEngine is the typed representation of one local engine discovered by ScanAssets.
type ScannedEngine struct {
	Path         string            `json:"path" strict:"trim"`
	DeletePath   string            `json:"delete_path,omitempty" strict:"empty"`
	Receipt      *string           `json:"receipt" strict:"opt,trim"`
	ModifiedNs   int64             `json:"modified_ns"`
	Family       string            `json:"family,omitempty" strict:"empty"`
	Version      string            `json:"version,omitempty" strict:"empty"`
	Distribution string            `json:"distribution,omitempty" strict:"empty"`
	Backend      string            `json:"backend,omitempty" strict:"empty"`
	InstallMode  string            `json:"install_mode,omitempty" strict:"empty"`
	Python       string            `json:"python,omitempty" strict:"empty"`
	Packages     map[string]string `json:"packages,omitempty" strict:"nullable,empty"`
	Managed      *bool             `json:"managed,omitempty"`
	Deletable    *bool             `json:"deletable,omitempty"`
}

// ScannedRoot summarizes disk usage and free space for one scanned model/engine root.
type ScannedRoot struct {
	Path           string `json:"path" strict:"trim"`
	Kind           string `json:"kind"`
	DiskUsageBytes int64  `json:"disk_usage_bytes"`
	DiskFreeBytes  *int64 `json:"disk_free_bytes" strict:"opt"`
}

// AssetScan is the strongly typed representation of `assets scan` (`asset-scan.v1`).
type AssetScan struct {
	Definition        string          `json:"definition"`
	Models            []ScannedModel  `json:"models"`
	Engines           []ScannedEngine `json:"engines"`
	Roots             []ScannedRoot   `json:"roots,omitempty"`
	TotalModelBytes   *int64          `json:"total_model_bytes,omitempty" strict:"nonnull"`
	ModelRequestsSent int             `json:"model_requests_sent"`
}

var errInvalidAssetScan = errors.New("invalid asset scan result")

// Validate checks AssetScan semantic invariants.
func (a AssetScan) Validate() error {
	if a.Definition != AssetScanDefinition || a.ModelRequestsSent != 0 || a.Models == nil || a.Engines == nil {
		return errInvalidAssetScan
	}
	if a.TotalModelBytes != nil && *a.TotalModelBytes < 0 {
		return errInvalidAssetScan
	}
	for _, r := range a.Roots {
		if strings.TrimSpace(r.Path) == "" || (r.Kind != "models" && r.Kind != "engines") || r.DiskUsageBytes < 0 {
			return errInvalidAssetScan
		}
		if r.DiskFreeBytes != nil && *r.DiskFreeBytes < 0 {
			return errInvalidAssetScan
		}
	}
	for _, m := range a.Models {
		if strings.TrimSpace(m.Path) == "" || (m.Format != "gguf" && m.Format != "ninfer" && m.Format != "directory") {
			return errInvalidAssetScan
		}
		if m.Available && m.Reason != nil && *m.Reason != "" {
			return errInvalidAssetScan
		}
		if !m.Available && (m.Reason == nil || strings.TrimSpace(*m.Reason) == "") {
			return errInvalidAssetScan
		}
	}
	for _, e := range a.Engines {
		if strings.TrimSpace(e.Path) == "" || e.ModifiedNs < 0 {
			return errInvalidAssetScan
		}
	}
	return nil
}

// TypedResult returns the validated AssetScan directly in-process without JSON round-trips.
func (e *AssetScanExecution) TypedResult() (AssetScan, error) {
	if e == nil || e.ExitCode != 0 {
		return AssetScan{}, errInvalidAssetScan
	}
	if e.Result != nil {
		if err := e.Result.Validate(); err != nil {
			return AssetScan{}, err
		}
		return *e.Result, nil
	}
	return AssetScanFromMap(e.Details)
}

func assetInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case int32:
		return int64(x), true
	case uint64:
		return int64(x), true
	case json.Number:
		if strings.ContainsAny(string(x), ".eE") {
			return 0, false
		}
		n, err := strconv.ParseInt(string(x), 10, 64)
		return n, err == nil
	case float64:
		if float64(int64(x)) == x {
			return int64(x), true
		}
	}
	return 0, false
}

func assetOptInt64(v any, pos bool) (*int64, bool) {
	if v == nil {
		return nil, true
	}
	n, ok := assetInt64(v)
	if !ok || (pos && n < 1) || (!pos && n < 0) {
		return nil, false
	}
	return &n, true
}

func assetOptString(v any) (*string, bool) {
	if v == nil {
		return nil, true
	}
	s, ok := v.(string)
	if !ok {
		return nil, false
	}
	return &s, true
}

func assetOptBool(v any) (*bool, bool) {
	if v == nil {
		return nil, true
	}
	b, ok := v.(bool)
	if !ok {
		return nil, false
	}
	return &b, true
}

func assetMapSlice(raw any) ([]map[string]any, bool) {
	switch items := raw.(type) {
	case []map[string]any:
		if items == nil {
			return nil, false
		}
		return items, true
	case []any:
		if items == nil {
			return nil, false
		}
		out := make([]map[string]any, 0, len(items))
		for _, item := range items {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, false
			}
			out = append(out, m)
		}
		return out, true
	default:
		return nil, false
	}
}

// AssetScanFromMap converts a ScanAssets details map directly into a validated AssetScan struct.
func AssetScanFromMap(details map[string]any) (AssetScan, error) {
	if details == nil {
		return AssetScan{}, errInvalidAssetScan
	}
	def, _ := details["definition"].(string)
	rawModels, okM := assetMapSlice(details["models"])
	rawEngines, okE := assetMapSlice(details["engines"])
	if def != AssetScanDefinition || !okM || !okE {
		return AssetScan{}, errInvalidAssetScan
	}
	if reqs, exists := details["model_requests_sent"]; exists {
		if n, ok := assetInt64(reqs); !ok || n != 0 {
			return AssetScan{}, errInvalidAssetScan
		}
	}
	models := make([]ScannedModel, 0, len(rawModels))
	for _, rm := range rawModels {
		m, ok := scannedModelFromMap(rm)
		if !ok {
			return AssetScan{}, errInvalidAssetScan
		}
		models = append(models, m)
	}
	engines := make([]ScannedEngine, 0, len(rawEngines))
	for _, re := range rawEngines {
		eng, ok := scannedEngineFromMap(re)
		if !ok {
			return AssetScan{}, errInvalidAssetScan
		}
		engines = append(engines, eng)
	}
	out := AssetScan{
		Definition:        def,
		Models:            models,
		Engines:           engines,
		ModelRequestsSent: 0,
	}
	if rawRoots, exists := details["roots"]; exists && rawRoots != nil {
		rmRoots, okR := assetMapSlice(rawRoots)
		if !okR {
			return AssetScan{}, errInvalidAssetScan
		}
		roots := make([]ScannedRoot, 0, len(rmRoots))
		for _, rr := range rmRoots {
			r, ok := scannedRootFromMap(rr)
			if !ok {
				return AssetScan{}, errInvalidAssetScan
			}
			roots = append(roots, r)
		}
		out.Roots = roots
	}
	if rawTotal, exists := details["total_model_bytes"]; exists {
		if rawTotal == nil {
			return AssetScan{}, errInvalidAssetScan
		}
		tot, okT := assetOptInt64(rawTotal, false)
		if !okT {
			return AssetScan{}, errInvalidAssetScan
		}
		out.TotalModelBytes = tot
	}
	if err := out.Validate(); err != nil {
		return AssetScan{}, err
	}
	return out, nil
}

func scannedModelFromMap(m map[string]any) (ScannedModel, bool) {
	pathStr, okP := m["path"].(string)
	format, okF := m["format"].(string)
	avail, okA := m["available"].(bool)
	sizeBytes, okSz := assetOptInt64(m["size_bytes"], false)
	arch, okArch := assetOptString(m["architecture"])
	ctxLen, okCtx := assetOptInt64(m["context_length"], true)
	blk, okBlk := assetOptInt64(m["block_count"], true)
	hkv, okHKV := assetOptInt64(m["head_count_kv"], true)
	hdim, okHD := assetOptInt64(m["head_dim"], true)
	kve, okKVE := assetOptInt64(m["kv_elements_per_token"], true)
	ft, okFT := assetOptInt64(m["file_type"], false)
	reason, okR := assetOptString(m["reason"])
	if !okP || !okF || !okA || !okSz || !okArch || !okCtx || !okBlk || !okHKV || !okHD || !okKVE || !okFT || !okR {
		return ScannedModel{}, false
	}
	out := ScannedModel{
		Path: pathStr, Format: format, SizeBytes: sizeBytes, Architecture: arch,
		ContextLength: ctxLen, BlockCount: blk, HeadCountKV: hkv, HeadDim: hdim,
		KVElementsPerToken: kve, FileType: ft, Available: avail, Reason: reason,
	}
	if v, ok := m["delete_path"].(string); ok {
		out.DeletePath = v
	}
	if v, ok := m["name"].(string); ok {
		out.Name = v
	}
	if v, ok := m["quant_format"].(string); ok {
		out.QuantFormat = v
	}
	if rawDel, exists := m["deletable"]; exists {
		if rawDel == nil {
			return ScannedModel{}, false
		}
		del, okDel := assetOptBool(rawDel)
		if !okDel {
			return ScannedModel{}, false
		}
		out.Deletable = del
	}
	return out, true
}

func scannedEngineFromMap(m map[string]any) (ScannedEngine, bool) {
	pathStr, okP := m["path"].(string)
	receipt, okR := assetOptString(m["receipt"])
	modNs, okM := assetInt64(m["modified_ns"])
	if !okP || !okR || !okM || modNs < 0 {
		return ScannedEngine{}, false
	}
	if receipt != nil && strings.TrimSpace(*receipt) == "" {
		return ScannedEngine{}, false
	}
	out := ScannedEngine{Path: pathStr, Receipt: receipt, ModifiedNs: modNs}
	if v, ok := m["delete_path"].(string); ok {
		out.DeletePath = v
	}
	if v, ok := m["family"].(string); ok {
		out.Family = v
	}
	if v, ok := m["version"].(string); ok {
		out.Version = v
	}
	if v, ok := m["distribution"].(string); ok {
		out.Distribution = v
	}
	if v, ok := m["backend"].(string); ok {
		out.Backend = v
	}
	if v, ok := m["install_mode"].(string); ok {
		out.InstallMode = v
	}
	if v, ok := m["python"].(string); ok {
		out.Python = v
	}
	if rawPkgs, exists := m["packages"]; exists && rawPkgs != nil {
		switch pm := rawPkgs.(type) {
		case map[string]string:
			out.Packages = make(map[string]string, len(pm))
			for k, v := range pm {
				out.Packages[k] = v
			}
		case map[string]any:
			out.Packages = make(map[string]string, len(pm))
			for k, v := range pm {
				s, ok := v.(string)
				if !ok {
					return ScannedEngine{}, false
				}
				out.Packages[k] = s
			}
		default:
			return ScannedEngine{}, false
		}
	}
	if rawM, exists := m["managed"]; exists && rawM != nil {
		b, ok := assetOptBool(rawM)
		if !ok {
			return ScannedEngine{}, false
		}
		out.Managed = b
	}
	if rawD, exists := m["deletable"]; exists && rawD != nil {
		b, ok := assetOptBool(rawD)
		if !ok {
			return ScannedEngine{}, false
		}
		out.Deletable = b
	}
	return out, true
}

func scannedRootFromMap(m map[string]any) (ScannedRoot, bool) {
	pathStr, okP := m["path"].(string)
	kind, okK := m["kind"].(string)
	usage, okU := assetInt64(m["disk_usage_bytes"])
	free, okF := assetOptInt64(m["disk_free_bytes"], false)
	if !okP || !okK || !okU || usage < 0 || !okF {
		return ScannedRoot{}, false
	}
	return ScannedRoot{
		Path: pathStr, Kind: kind, DiskUsageBytes: usage, DiskFreeBytes: free,
	}, true
}
