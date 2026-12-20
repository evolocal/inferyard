package bundles

import (
	"fmt"
	"io/fs"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	embeddeddata "inferyard/internal/embedded/data"
	"inferyard/internal/scoring"
)

type staticComponent struct {
	id    string
	kind  string
	scope string
}

var (
	catalogueScoringCategories = []string{
		"instruction",
		"extraction",
		"qa",
		"math",
		"classification",
		"structured",
		"performance",
		"svg",
		"os_windows",
		"os_linux",
		"os_macos",
	}

	staticComponents = []staticComponent{
		{"prism_llama_server_v1", "adapter", "Linux/Windows/macOS CPU, Windows CUDA and macOS Metal; Prism b10743-adfffbe41, one slot"},
		{"llama_cpp_b11146_v1", "adapter", "Linux CPU, upstream b11146-7fe450e19, one slot; cache disabled"},
		{"linux-resource.v2", "collector", "Linux memory, bound-process CPU, host swap, thermal zones and CPUFreq policies"},
		{"windows-resource.v1", "collector", "Windows Prism batch available memory and bound-process RSS; CPU, swap, temperature, frequency, GPU and energy not collected"},
		{"macos-resource.v1", "collector", "macOS available memory, bound-process RSS/CPU and host swap; read-only AppleSMC temperature; frequency and GPU/energy unavailable"},
		{"closed_concurrency.v1", "extension_protocol", "closed load 1/2/4; separate contract from serial trials"},
		{"native_tools.v1", "extension_protocol", "deterministic mock functions; ordinary and tool SSE"},
		{"total_observer_control.v1", "extension_protocol", "full observer ABBA with independent common guardian"},
		{"same_base_quantization.v1", "extension_protocol", "receipt and actual artifact verification; performance gate separate"},
		{"conditional_events.v1", "extension_protocol", "true token/queue/startup event imports; no inferred events"},
		{"linux-memory.v1", "collector", "MemAvailable and process RSS; expanded CPU metrics pending"},
		{"windows-memory.v1", "collector", "Windows available physical memory and bound-process working set; single execution"},
		{"macos-memory.v1", "collector", "macOS available memory estimate and bound-process RSS; single execution"},
	}
)

// CatalogueByKind returns the embedded catalogue for kind ("methods", "metrics", or "components").
func CatalogueByKind(kind string) (map[string]any, error) {
	switch kind {
	case "methods":
		return CatalogueMethods()
	case "metrics":
		return CatalogueMetrics()
	case "components":
		return CatalogueComponents(), nil
	default:
		return nil, &ContractError{Field: "catalogue.kind", Reason: "unsupported catalogue"}
	}
}

// CatalogueMethods loads the embedded methods.json catalogue.
func CatalogueMethods() (map[string]any, error) {
	return loadEmbeddedDataJSON("methods.json")
}

// CatalogueMetrics loads the embedded metrics.json catalogue.
func CatalogueMetrics() (map[string]any, error) {
	return loadEmbeddedDataJSON("metrics.json")
}

// CatalogueComponents returns the static implemented component registry.
func CatalogueComponents() map[string]any {
	identity := scoring.ScorerHash(scoring.ScorerVersion)
	items := make([]map[string]any, 0, 2+len(staticComponents)+len(catalogueScoringCategories))
	for _, lab := range [][2]string{{"kvmem", "GGUF"}, {"ninfer", "native container"}} {
		items = append(items, map[string]any{
			"component_id":               lab[0],
			"kind":                       "adapter",
			"status":                     "implemented",
			"scope":                      fmt.Sprintf("Windows serial text; %s; lab_observation.v1 patch required", lab[1]),
			"collector":                  "windows-memory.v1",
			"live_verification_required": true,
		})
	}
	for _, c := range staticComponents {
		items = append(items, map[string]any{
			"component_id":               c.id,
			"kind":                       c.kind,
			"status":                     "implemented",
			"scope":                      c.scope,
			"live_verification_required": true,
		})
	}
	for _, cat := range catalogueScoringCategories {
		items = append(items, map[string]any{
			"component_id":               cat + "." + scoring.ScorerVersion,
			"kind":                       "scorer",
			"status":                     "implemented",
			"category":                   cat,
			"sha256":                     identity,
			"live_verification_required": false,
		})
	}
	return map[string]any{
		"schema_version": scoring.SchemaVersion,
		"items":          items,
	}
}

func loadEmbeddedDataJSON(filename string) (map[string]any, error) {
	raw, err := fs.ReadFile(embeddeddata.FS(), filename)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(raw) {
		return nil, &ContractError{Field: "document", Reason: "invalid JSON syntax or nesting"}
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, &ContractError{Field: "document", Reason: fmt.Sprintf("invalid JSON: %v", err)}
	}
	doc, ok := parsed.(map[string]any)
	if !ok {
		return nil, &ContractError{Field: "catalogue", Reason: "invalid type or non-finite number"}
	}
	return doc, nil
}
