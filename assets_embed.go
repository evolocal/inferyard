package inferyard

import "embed"

//go:embed benchmarks/catalog.json benchmarks/bundles/*.json
var BenchmarksFS embed.FS

//go:embed models/catalog.json models/evidence/*.json
var ModelsFS embed.FS

//go:embed schemas/*.schema.json
var SchemasFS embed.FS

//go:embed internal/embedded/data/engine_fit/mlx_backend.py
//go:embed internal/embedded/data/engine_fit/mlx_server.py
//go:embed internal/embedded/data/local_engine/mlx_server.py
//go:embed internal/embedded/data/methods.json
//go:embed internal/embedded/data/metrics.json
//go:embed internal/embedded/data/community/README.md
//go:embed internal/embedded/data/community/configs/*.example.toml
//go:embed internal/embedded/data/community/profile/*.json
var DataFS embed.FS

//go:embed studio/VERSION
var StudioVersionRaw string
