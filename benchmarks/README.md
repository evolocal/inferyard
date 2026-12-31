# InferYard Task Sets (`benchmarks/`)

This directory is the single source of truth for all benchmark task sets shipped with InferYard (CLI commands and JSON Schema fields retain `bundle`).
The CLI (`cmd/inferyard`) and Studio (`studio/`) load task set metadata and execution hints dynamically
from this catalog rather than hardcoding IDs in source code.

## Scope and Workload Contract

- **`zh-core` is a proxy for Chinese instruction reliability**, not a catch-all measure of "model quality". It predicts reliability on Chinese instruction execution, structured field extraction, grounded Q&A, and schema-bound JSON pipelines.
- **Every new task set must declare `predicts_workload`**: state which real-world workload the suite predicts (or explicitly state its boundary if it is a smoke check or qualitative visual preview). Do not describe a task set vaguely as general "model quality".
  - Built-in task sets in `catalog.json` and agent scenarios in `agent-scenarios/catalog.json` require bilingual (`en` and `zh-Hans`) `predicts_workload` entries.
  - Standalone JSON task sets verified with `inferyard bundles verify <path>` require non-empty `metadata.predicts_workload`.
  - External eval extensions (`extensions/evals/*/extension.json`) require non-empty `predicts_workload`.

## Layout

- `catalog.json`: Declares built-in task set names, file paths, default `init` selection,
  display metadata (`display_name`, `description`, `predicts_workload`), and default `execution_hints`.
- `bundles/*.json`: Individual task set documents conforming to
  [schemas/bundle.schema.json](../schemas/bundle.schema.json).
- `bundles/assets/<suite>/*`: Embedded image assets referenced by multimodal task sets (such as `zh-vision`) via relative `path` and verified by `sha256`.
- `agent-scenarios/`: Catalog and definitions for long-context `agent-interaction` scenarios, each declaring bilingual `predicts_workload`.

## Testing a New Task Set Locally

Before adding a task set to `benchmarks/bundles/`, declare `metadata.predicts_workload` inside the JSON file, then validate and test it:

```bash
inferyard bundles verify /path/to/my-task-set.json
inferyard init --out ./ws-test --bundle /path/to/my-task-set.json
```

Standalone task sets declare `metadata` (`display_name`, `description`, required `predicts_workload`, `tags`) and optional `execution_hints` directly inside the JSON document.

## Adding or Updating a Built-in Task Set

1. Add or edit `benchmarks/bundles/<name>.json`.
2. Register (or update) its entry in `benchmarks/catalog.json`, including bilingual `display_name`, `description`, and `predicts_workload` stating the real-world workload it predicts.
3. Run `go run ./cmd/pack-embedded` and `mise run check:benchmarks` (or `inferyard bundles verify`) to verify schema, workload metadata, semantics, and catalog consistency.

During Go compilation, embedded archive packaging bundles this directory into
`inferyard`, `inferyardd`, and `InferYard Studio` so every shipped binary remains
self-contained and offline-ready.
