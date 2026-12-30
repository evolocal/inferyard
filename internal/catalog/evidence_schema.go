package catalog

const modelEvidenceSchemaJSON = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "urn:inferyard:schema:model_evidence",
  "title": "InferYard model_evidence v1",
  "type": "object",
  "additionalProperties": false,
  "required": ["schema_version", "definition", "artifact_id", "entries"],
  "properties": {
    "schema_version": {"type": "integer", "const": 1},
    "definition": {"type": "string", "const": "model-evidence.v1"},
    "artifact_id": {"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$"},
    "entries": {
      "type": "array",
      "minItems": 0,
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": [
          "engine",
          "backends",
          "suite",
          "bundle_version",
          "scorer_version",
          "passed",
          "total",
          "pass_rate",
          "speed_tps",
          "speed_metric",
          "peak_mem_bytes",
          "hardware_label"
        ],
        "properties": {
          "engine": {"type": "string", "enum": ["llama-cpp", "mlx-lm", "vllm", "omlx", "ninfer", "strata", "strata-poly", "polystrata", "splash"]},
          "backends": {"type": "array", "minItems": 1, "items": {"type": "string", "enum": ["metal", "cuda", "hip", "vulkan", "sycl", "cpu"]}},
          "suite": {"type": "string", "minLength": 1},
          "reasoning_mode": {"type": "string", "enum": ["off", "on"]},
          "bundle_version": {"type": "string", "minLength": 1},
          "scorer_version": {"type": "string", "minLength": 1},
          "passed": {"anyOf": [{"type": "integer", "minimum": 0}, {"type": "null"}]},
          "total": {"anyOf": [{"type": "integer", "minimum": 1}, {"type": "null"}]},
          "coding_passed": {"type": "integer", "minimum": 0},
          "coding_total": {"type": "integer", "minimum": 1},
          "category_scores": {
            "type": "object",
            "minProperties": 1,
            "maxProperties": 16,
            "additionalProperties": false,
            "patternProperties": {
              "^[a-z][a-z0-9_]{0,31}$": {
                "type": "object",
                "additionalProperties": false,
                "required": ["passed", "total", "pass_rate"],
                "properties": {
                  "passed": {"type": "integer", "minimum": 0, "maximum": 100000},
                  "total": {"type": "integer", "minimum": 1, "maximum": 100000},
                  "pass_rate": {"type": "number", "minimum": 0, "maximum": 1}
                }
              }
            }
          },
          "pass_rate": {"anyOf": [{"type": "number", "minimum": 0, "maximum": 1}, {"type": "null"}]},
          "speed_tps": {"anyOf": [{"type": "number", "minimum": 0}, {"type": "null"}]},
          "speed_metric": {"anyOf": [{"type": "string", "enum": ["decode_tps", "output_tps"]}, {"type": "null"}]},
          "peak_mem_bytes": {"anyOf": [{"type": "integer", "minimum": 0}, {"type": "null"}]},
          "peak_gpu_mem_bytes": {"anyOf": [{"type": "integer", "minimum": 0}, {"type": "null"}]},
          "decode_tps": {"anyOf": [{"type": "number", "exclusiveMinimum": 0}, {"type": "null"}]},
          "output_tps": {"anyOf": [{"type": "number", "exclusiveMinimum": 0}, {"type": "null"}]},
          "latency_p50_ms": {"anyOf": [{"type": "number", "minimum": 0}, {"type": "null"}]},
          "latency_p95_ms": {"anyOf": [{"type": "number", "minimum": 0}, {"type": "null"}]},
          "context_size": {"anyOf": [{"type": "integer", "minimum": 1}, {"type": "null"}]},
          "hardware_label": {"type": "string"},
          "measured_at": {"type": "string", "minLength": 1},
          "source_run_id": {"type": "string", "minLength": 1},
          "agent_id": {"anyOf": [{"type": "string", "pattern": "^[a-z0-9][a-z0-9._-]{0,31}$"}, {"type": "null"}]},
          "agent_metrics": {
            "anyOf": [
              {
                "type": "object",
                "additionalProperties": false,
                "required": [
                  "agent_id",
                  "agent_version",
                  "protocol_mode",
                  "scenario_id",
                  "context_tier",
                  "sweet_spot_reached",
                  "primary_turns",
                  "total_tool_calls",
                  "protocol_errors",
                  "compaction_count",
                  "completion_status"
                ],
                "properties": {
                  "agent_id": {"type": "string", "pattern": "^[a-z0-9][a-z0-9._-]{0,31}$"},
                  "agent_version": {"type": "string", "minLength": 1, "maxLength": 64},
                  "protocol_mode": {"type": "string", "enum": ["native_chat", "native_responses", "responses_to_chat_bridge"]},
                  "scenario_id": {"type": "string", "minLength": 1, "maxLength": 128},
                  "context_tier": {"type": "integer", "minimum": 1, "maximum": 10000000},
                  "actual_context_min_tokens": {"anyOf": [{"type": "integer", "minimum": 0, "maximum": 10000000}, {"type": "null"}]},
                  "actual_context_median_tokens": {"anyOf": [{"type": "integer", "minimum": 0, "maximum": 10000000}, {"type": "null"}]},
                  "actual_context_max_tokens": {"anyOf": [{"type": "integer", "minimum": 0, "maximum": 10000000}, {"type": "null"}]},
                  "sweet_spot_reached": {"type": "boolean"},
                  "cold_prefill_tps": {"anyOf": [{"type": "number", "exclusiveMinimum": 0, "maximum": 10000000}, {"type": "null"}]},
                  "cold_ttft_s": {"anyOf": [{"type": "number", "minimum": 0, "maximum": 604800}, {"type": "null"}]},
                  "prefill_source": {"anyOf": [{"type": "string", "enum": ["engine", "client_ttft"]}, {"type": "null"}]},
                  "warm_ttft_p50_ms": {"anyOf": [{"type": "number", "minimum": 0, "maximum": 86400000}, {"type": "null"}]},
                  "warm_ttft_p95_ms": {"anyOf": [{"type": "number", "minimum": 0, "maximum": 86400000}, {"type": "null"}]},
                  "incremental_prefill_tps": {"anyOf": [{"type": "number", "exclusiveMinimum": 0, "maximum": 10000000}, {"type": "null"}]},
                  "cache_hit_rate": {"anyOf": [{"type": "number", "minimum": 0, "maximum": 1}, {"type": "null"}]},
                  "agent_prefix_stability": {"anyOf": [{"type": "number", "minimum": 0, "maximum": 1}, {"type": "null"}]},
                  "decode_tps_median": {"anyOf": [{"type": "number", "exclusiveMinimum": 0, "maximum": 100000}, {"type": "null"}]},
                  "decode_curve": {
                    "anyOf": [
                      {
                        "type": "array",
                        "maxItems": 12,
                        "items": {
                          "type": "object",
                          "additionalProperties": false,
                          "required": ["bucket", "min_tokens", "max_tokens", "turns", "decode_tps_median", "warm_ttft_median_ms"],
                          "properties": {
                            "bucket": {"type": "string", "minLength": 1, "maxLength": 32},
                            "min_tokens": {"type": "integer", "minimum": 0, "maximum": 10000000},
                            "max_tokens": {"type": "integer", "minimum": 0, "maximum": 10000000},
                            "turns": {"type": "integer", "minimum": 1, "maximum": 100000},
                            "decode_tps_median": {"anyOf": [{"type": "number", "exclusiveMinimum": 0, "maximum": 100000}, {"type": "null"}]},
                            "warm_ttft_median_ms": {"anyOf": [{"type": "number", "minimum": 0, "maximum": 86400000}, {"type": "null"}]}
                          }
                        }
                      },
                      {"type": "null"}
                    ]
                  },
                  "primary_turns": {"type": "integer", "minimum": 0, "maximum": 100000},
                  "total_tool_calls": {"type": "integer", "minimum": 0, "maximum": 1000000},
                  "valid_tool_call_rate": {"anyOf": [{"type": "number", "minimum": 0, "maximum": 1}, {"type": "null"}]},
                  "protocol_errors": {"type": "integer", "minimum": 0, "maximum": 1000000},
                  "compaction_count": {"type": "integer", "minimum": 0, "maximum": 100000},
                  "completion_status": {"type": "string", "enum": ["completed", "task_failed", "tool_protocol_error", "context_overflow", "timeout", "cancelled", "engine_error"]},
                  "wall_time_s": {"anyOf": [{"type": "number", "minimum": 0, "maximum": 604800}, {"type": "null"}]},
                  "model_time_s": {"anyOf": [{"type": "number", "minimum": 0, "maximum": 604800}, {"type": "null"}]},
                  "agent_overhead_s": {"anyOf": [{"type": "number", "minimum": 0, "maximum": 604800}, {"type": "null"}]}
                }
              },
              {"type": "null"}
            ]
          },
          "hardware_spec": {
            "anyOf": [
              {
                "type": "object",
                "additionalProperties": false,
                "required": ["vendor", "accelerator"],
                "properties": {
                  "vendor": {"type": "string", "enum": ["apple", "nvidia", "amd", "intel", "other"]},
                  "accelerator": {"type": "string", "enum": ["unified", "gpu", "cpu"]},
                  "chip_family": {"anyOf": [{"type": "string", "minLength": 1, "maxLength": 64}, {"type": "null"}]},
                  "ram_gb": {"anyOf": [{"type": "number", "exclusiveMinimum": 0, "maximum": 65536}, {"type": "null"}]},
                  "vram_gb": {"anyOf": [{"type": "number", "exclusiveMinimum": 0, "maximum": 65536}, {"type": "null"}]}
                }
              },
              {"type": "null"}
            ]
          },
          "launch_config": {
            "anyOf": [
              {
                "type": "object",
                "additionalProperties": false,
                "properties": {
                  "command": {"type": "array", "minItems": 1, "maxItems": 48, "items": {"type": "string", "minLength": 1, "maxLength": 256}},
                  "startup_args": {"type": "array", "minItems": 1, "maxItems": 32, "items": {"type": "string", "minLength": 1, "maxLength": 256}},
                  "context_size": {"type": "integer", "minimum": 1, "maximum": 10000000},
                  "gpu_layers": {"type": "integer", "minimum": -1, "maximum": 9999},
                  "threads": {"type": "integer", "minimum": 1, "maximum": 4096},
                  "formal": {"type": "boolean"},
                  "memory_override": {"type": "boolean"},
                  "env": {
                    "type": "object",
                    "minProperties": 1,
                    "maxProperties": 8,
                    "additionalProperties": false,
                    "patternProperties": {
                      "^[A-Z][A-Z0-9_]{1,63}$": {"type": "string", "minLength": 1, "maxLength": 128}
                    }
                  },
                  "request_params": {
                    "type": "object",
                    "minProperties": 1,
                    "maxProperties": 8,
                    "additionalProperties": false,
                    "patternProperties": {
                      "^[a-z][a-z0-9_]{0,31}$": {"anyOf": [{"type": "string", "minLength": 1, "maxLength": 64}, {"type": "number"}, {"type": "boolean"}]}
                    }
                  },
                  "tuning": {
                    "type": "object",
                    "additionalProperties": false,
                    "required": ["source"],
                    "properties": {
                      "source": {"type": "string", "enum": ["strata_auto", "splash_auto", "llama_cpp_auto", "mlx_lm_auto", "vllm_auto", "inferyard_sweep", "manual"]},
                      "answer_class": {"type": "string", "enum": ["exact", "placement", "nonrepeatable", "quality"]},
                      "mode": {"type": "string", "enum": ["quick", "thorough"]},
                      "gain_pct": {"type": "number", "minimum": -100, "maximum": 10000},
                      "base_tps": {"type": "number", "exclusiveMinimum": 0, "maximum": 100000},
                      "tuned_tps": {"type": "number", "exclusiveMinimum": 0, "maximum": 100000},
                      "changed_args": {"type": "array", "minItems": 1, "maxItems": 16, "uniqueItems": true, "items": {"type": "string", "pattern": "^--?[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$"}},
                      "changed_env": {"type": "array", "minItems": 1, "maxItems": 8, "uniqueItems": true, "items": {"type": "string", "pattern": "^[A-Z][A-Z0-9_]{1,63}$"}},
                      "changed_request_params": {"type": "array", "minItems": 1, "maxItems": 8, "uniqueItems": true, "items": {"type": "string", "pattern": "^[a-z][a-z0-9_]{0,31}$"}}
                    }
                  }
                }
              },
              {"type": "null"}
            ]
          }
        }
      }
    }
  }
}
`
