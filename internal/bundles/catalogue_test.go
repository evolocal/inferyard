package bundles

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"inferyard/internal/scoring"
)

func TestEmbeddedCataloguesValid(t *testing.T) {
	methodsDoc, err := CatalogueByKind("methods")
	if err != nil {
		t.Fatalf("CatalogueByKind(methods): %v", err)
	}
	methodItems, ok := methodsDoc["items"].([]any)
	if !ok || len(methodItems) == 0 {
		t.Fatalf("methods.json missing items: %#v", methodsDoc["items"])
	}
	seenMethods := map[string]struct{}{}
	for _, raw := range methodItems {
		item, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("methods item is not object: %#v", raw)
		}
		id, _ := item["method_id"].(string)
		if id == "" {
			t.Fatalf("methods item missing method_id: %#v", item)
		}
		if _, dup := seenMethods[id]; dup {
			t.Fatalf("duplicate method_id %q", id)
		}
		seenMethods[id] = struct{}{}
	}

	metricsDoc, err := CatalogueByKind("metrics")
	if err != nil {
		t.Fatalf("CatalogueByKind(metrics): %v", err)
	}
	metricItems, ok := metricsDoc["items"].([]any)
	if !ok || len(metricItems) == 0 {
		t.Fatalf("metrics.json missing items: %#v", metricsDoc["items"])
	}
	requiredMetricKeys := []string{
		"schema_version", "metric_id", "name", "definition_version", "unit", "layer",
		"source", "window", "applicability", "required_capabilities", "aggregation",
		"comparison_policy", "implementation_status", "scope", "evidence_refs",
	}
	validLayers := []string{"request", "process", "device", "engine", "host", "experiment"}
	validStatuses := []string{"planned", "implemented", "verified"}
	validScopes := []string{"core", "conditional"}
	for _, raw := range metricItems {
		item, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("metrics item is not object: %#v", raw)
		}
		if len(item) != len(requiredMetricKeys) {
			t.Fatalf("metric %v has %d keys, want %d", item["metric_id"], len(item), len(requiredMetricKeys))
		}
		for _, k := range requiredMetricKeys {
			if _, exists := item[k]; !exists {
				t.Fatalf("metric %v missing required key %q", item["metric_id"], k)
			}
		}
		if sv, ok := item["schema_version"].(json.Number); !ok || sv.String() != "3" {
			t.Fatalf("metric %v schema_version=%#v, want 3", item["metric_id"], item["schema_version"])
		}
		if layer, _ := item["layer"].(string); !slices.Contains(validLayers, layer) {
			t.Fatalf("metric %v invalid layer %q", item["metric_id"], layer)
		}
		if status, _ := item["implementation_status"].(string); !slices.Contains(validStatuses, status) {
			t.Fatalf("metric %v invalid implementation_status %q", item["metric_id"], status)
		}
		if scope, _ := item["scope"].(string); !slices.Contains(validScopes, scope) {
			t.Fatalf("metric %v invalid scope %q", item["metric_id"], scope)
		}
	}

	compDoc, err := CatalogueByKind("components")
	if err != nil {
		t.Fatalf("CatalogueByKind(components): %v", err)
	}
	if compDoc["schema_version"] != scoring.SchemaVersion {
		t.Fatalf("components schema_version=%v, want %d", compDoc["schema_version"], scoring.SchemaVersion)
	}
	if items, ok := compDoc["items"].([]map[string]any); !ok || len(items) == 0 {
		t.Fatalf("components missing items: %#v", compDoc["items"])
	}

	if _, err := CatalogueByKind("bogus"); err == nil {
		t.Fatal("expected error for unsupported catalogue kind")
	} else {
		var ce *ContractError
		if !errors.As(err, &ce) || ce.Field != "catalogue.kind" {
			t.Fatalf("unexpected error for unsupported kind: %v", err)
		}
	}
}
