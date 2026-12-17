package catalog

import (
	"strconv"
	"sync"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	"inferyard/internal/bundles"
	"inferyard/internal/contracts/schemas"
)

const modelEvidenceSchemaJSON = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "urn:inferyard:schema:model_evidence",
  "title": "InferYard model_evidence v1",
  "type": "object",
  "properties": {
    "schema_version": { "type": "integer", "const": 1 },
    "definition": { "type": "string", "const": "model-evidence.v1" },
    "artifact_id": { "type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$" },
    "entries": {
      "type": "array",
      "minItems": 0,
      "items": {
        "type": "object",
        "properties": {
          "engine": {
            "type": "string",
            "enum": ["llama-cpp", "mlx-lm", "vllm", "omlx", "ninfer", "strata", "strata-poly"]
          },
          "backends": {
            "type": "array",
            "minItems": 1,
            "items": { "type": "string", "enum": ["metal", "cuda", "hip", "cpu"] }
          },
          "suite": { "type": "string", "minLength": 1 },
          "reasoning_mode": { "type": "string", "enum": ["off", "on"] },
          "bundle_version": { "type": "string", "minLength": 1 },
          "scorer_version": { "type": "string", "minLength": 1 },
          "passed": { "anyOf": [{ "type": "integer", "minimum": 0 }, { "type": "null" }] },
          "total": { "anyOf": [{ "type": "integer", "minimum": 1 }, { "type": "null" }] },
          "coding_passed": { "type": "integer", "minimum": 0 },
          "coding_total": { "type": "integer", "minimum": 1 },
          "category_scores": {
            "type": "object",
            "minProperties": 1,
            "maxProperties": 16,
            "patternProperties": {
              "^[a-z][a-z0-9_]{0,31}$": {
                "type": "object",
                "properties": {
                  "passed": { "type": "integer", "minimum": 0, "maximum": 100000 },
                  "total": { "type": "integer", "minimum": 1, "maximum": 100000 },
                  "pass_rate": { "type": "number", "minimum": 0, "maximum": 1 }
                },
                "required": ["passed", "total", "pass_rate"],
                "additionalProperties": false
              }
            },
            "additionalProperties": false
          },
          "pass_rate": { "anyOf": [{ "type": "number", "minimum": 0, "maximum": 1 }, { "type": "null" }] },
          "speed_tps": { "anyOf": [{ "type": "number", "minimum": 0 }, { "type": "null" }] },
          "speed_metric": { "anyOf": [{ "type": "string", "enum": ["decode_tps", "output_tps"] }, { "type": "null" }] },
          "peak_mem_bytes": { "anyOf": [{ "type": "integer", "minimum": 0 }, { "type": "null" }] },
          "peak_gpu_mem_bytes": { "anyOf": [{ "type": "integer", "minimum": 0 }, { "type": "null" }] },
          "decode_tps": { "anyOf": [{ "type": "number", "exclusiveMinimum": 0 }, { "type": "null" }] },
          "output_tps": { "anyOf": [{ "type": "number", "exclusiveMinimum": 0 }, { "type": "null" }] },
          "latency_p50_ms": { "anyOf": [{ "type": "number", "minimum": 0 }, { "type": "null" }] },
          "latency_p95_ms": { "anyOf": [{ "type": "number", "minimum": 0 }, { "type": "null" }] },
          "context_size": { "anyOf": [{ "type": "integer", "minimum": 1 }, { "type": "null" }] },
          "hardware_label": { "type": "string" },
          "measured_at": { "type": "string", "minLength": 1 },
          "source_run_id": { "type": "string", "minLength": 1 }
        },
        "required": [
          "engine", "backends", "suite", "bundle_version", "scorer_version",
          "passed", "total", "pass_rate", "speed_tps", "speed_metric",
          "peak_mem_bytes", "hardware_label"
        ],
        "additionalProperties": false
      }
    }
  },
  "required": ["schema_version", "definition", "artifact_id", "entries"],
  "additionalProperties": false
}`

var (
	suiteMajorsOnce  sync.Once
	suiteMajorsCache map[string]string

	catalogSchemaOnce   sync.Once
	catalogSchemaCached *jsonschema.Schema
	catalogSchemaErr    error

	evidenceSchemaOnce   sync.Once
	evidenceSchemaCached *jsonschema.Schema
	evidenceSchemaErr    error
)

func loadSuiteMajors() (map[string]string, error) {
	suiteMajorsOnce.Do(func() {
		rawMajors := bundles.SuiteMajorVersions()
		majors := make(map[string]string, len(rawMajors))
		for k, v := range rawMajors {
			majors[k] = strconv.Itoa(v)
		}
		suiteMajorsCache = majors
	})
	return suiteMajorsCache, nil
}

// SupportedSuiteMajors returns the suite -> bundle major version mapping derived
// dynamically from internal/bundles (single source of truth).
func SupportedSuiteMajors() map[string]string {
	majors, _ := loadSuiteMajors()
	out := make(map[string]string, len(majors))
	for k, v := range majors {
		out[k] = v
	}
	return out
}

func compiledCatalogSchema() (*jsonschema.Schema, error) {
	catalogSchemaOnce.Do(func() {
		catalogSchemaCached, catalogSchemaErr = schemas.Compile("model_catalog")
	})
	return catalogSchemaCached, catalogSchemaErr
}

func compiledEvidenceSchema() (*jsonschema.Schema, error) {
	evidenceSchemaOnce.Do(func() {
		evidenceSchemaCached, evidenceSchemaErr = schemas.CompileBytes(
			"urn:inferyard:schema:model_evidence",
			[]byte(modelEvidenceSchemaJSON),
		)
	})
	return evidenceSchemaCached, evidenceSchemaErr
}
