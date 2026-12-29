# InferYard Task Sets (`benchmarks/`)

This directory is the single source of truth for all benchmark task sets shipped with InferYard (CLI commands and JSON Schema fields retain `bundle`).
The CLI (`cmd/inferyard`) and Studio (`studio/`) load task set metadata and execution hints dynamically
from this catalog rather than hardcoding IDs in source code.

## Layout

- `catalog.json`: Declares built-in task set names, file paths, default `init` selection,
  display metadata, and default `execution_hints`.
- `bundles/*.json`: Individual task set documents conforming to
  [schemas/bundle.schema.json](../schemas/bundle.schema.json).
- `bundles/assets/<suite>/*`: Embedded image assets referenced by multimodal task sets (such as `zh-vision`) via relative `path` and verified by `sha256`.

## Testing a New Task Set Locally

Before adding a task set to `benchmarks/bundles/`, you can validate and test any standalone JSON file:

```bash
inferyard bundles verify /path/to/my-task-set.json
inferyard init --out ./ws-test --bundle /path/to/my-task-set.json
```

Standalone task sets can also declare optional `metadata` and `execution_hints` fields directly
inside the JSON document.

## Adding or Updating a Built-in Task Set

1. Add or edit `benchmarks/bundles/<name>.json`.
2. Register (or update) its entry in `benchmarks/catalog.json`.
3. Run `mise run check:benchmarks` (or `inferyard bundles verify`) to verify schema, semantics,
   and catalog consistency.

During Go compilation, [assets_embed.go](../assets_embed.go) embeds this directory directly into
`inferyard`, `inferyardd`, and `InferYard Studio` via `//go:embed` so every shipped binary remains
self-contained and offline-ready.
