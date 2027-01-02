package agentbench

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"strings"
	"unicode/utf8"
)

func buildV2InitialPrompt(corePrompt string, targetBytes int, seed int64) string {
	core := strings.TrimSpace(corePrompt) + "\n"
	if targetBytes <= len(core)+256 {
		return core
	}
	header := "\n---\n# Appendix: Historical Fleet & Platform Engineering Dossier (Context Calibration Background)\n\n" +
		"Note: The archived engineering records below (adjacent platform ADRs, service manifests, distributed traces, PR reviews, capacity benchmarks, incident postmortems, and profiler rollups) are provided strictly as background context for long-context evaluation. Focus all code edits strictly on the current repository files specified in the task above.\n\n"
	rem := targetBytes - len(core) - len(header)
	if rem <= 0 {
		return core
	}
	payload := generateV2DossierPayload(seed, rem)
	out := core + header + payload
	if len(out) > targetBytes {
		cut := targetBytes
		for cut > len(core)+len(header) && !utf8.RuneStart(out[cut]) {
			cut--
		}
		if nl := strings.LastIndexByte(out[:cut], '\n'); nl > len(core)+len(header) {
			out = out[:nl+1]
		} else {
			out = out[:cut]
		}
	}
	return out
}

func generateV2DossierPayload(seed int64, targetBytes int) string {
	rng := rand.New(rand.NewSource(seed))
	var b strings.Builder
	b.Grow(targetBytes + 4096)

	sectionIdx := 1
	for b.Len() < targetBytes {
		order := rng.Perm(8)
		for _, kind := range order {
			if b.Len() >= targetBytes {
				break
			}
			switch kind {
			case 0:
				writeV2ADRSection(&b, rng, sectionIdx)
			case 1:
				writeV2JSONConfigSection(&b, rng, sectionIdx)
			case 2:
				writeV2DistributedTraceSection(&b, rng, sectionIdx)
			case 3:
				writeV2PRReviewSection(&b, rng, sectionIdx)
			case 4:
				writeV2BenchmarkTableSection(&b, rng, sectionIdx)
			case 5:
				writeV2IncidentPostmortemSection(&b, rng, sectionIdx)
			case 6:
				writeV2ReleaseNotesSection(&b, rng)
			case 7:
				writeV2ProfilerRollupSection(&b, rng, sectionIdx)
			}
			b.WriteByte('\n')
			sectionIdx++
		}
	}
	return b.String()
}

var (
	v2DossierServices = []string{
		"artifact-mirror", "telemetry-ingestor", "edge-ingress-gw", "model-catalog-sync",
		"fleet-autoscaler", "canary-controller", "cert-rotator", "metrics-compactor",
		"billing-ledger", "audit-archiver", "build-farm-broker", "dns-health-mesh",
		"object-gateway", "config-distributor", "secret-broker", "search-indexer",
		"webhook-dispatcher", "deployment-reconciler", "quota-accountant", "log-router",
	}
	v2DossierRegions = []string{
		"us-west-2a", "us-east-1c", "eu-central-1b", "ap-northeast-1d",
		"ap-southeast-1a", "eu-west-2b", "us-central-1f", "ca-central-1a",
	}
	v2DossierOwners = []string{
		"sre-core", "platform-storage", "edge-networking", "observability-eng",
		"release-infra", "security-runtime", "data-pipelines", "fleet-capacity",
	}
	v2DossierAuthors = []string{
		"mchen", "akulkarni", "lrodriguez", "tnguyen", "jpatel", "skowalski",
		"hkim", "dokafor", "rbennett", "vpetrov", "cfischer", "ytseng",
	}
	v2DossierHardware = []string{
		"M5-Pro-64G", "M4-Max-128G", "EPYC-9654-384G", "Xeon-8480-512G",
		"Graviton4-r8g.8xlarge", "H200-SXM-141G", "L40S-PCIe-48G", "MI300X-192G",
	}
	v2DossierProtocols = []string{
		"gRPC/HTTP2", "HTTP/3-QUIC", "NATS-JetStream", "Kafka-v3.8",
		"S3-Multipart", "Raft-WAL", "OpenTelemetry-OTLP", "WireGuard-Mesh",
	}
	v2DossierLangFiles = []struct {
		lang string
		path string
		sym  string
	}{
		{"go", "pkg/ingest/wal_segment.go", "FlushBatchWithCRC"},
		{"go", "internal/mesh/peer_dialer.go", "RefreshEndpointPool"},
		{"rust", "crates/compact/src/manifest.rs", "apply_level_delta"},
		{"rust", "crates/ingress/src/rate_limit.rs", "acquire_token_bucket"},
		{"python", "services/catalog/reconcile.py", "diff_artifact_digests"},
		{"python", "services/autoscaler/planner.py", "compute_target_replicas"},
		{"ts", "apps/console/src/lib/stream_client.ts", "reconnectWithJitter"},
		{"go", "cmd/rotator/cert_watcher.go", "reloadBundleAtomic"},
		{"rust", "crates/store/src/chunk_index.rs", "verify_merkle_leaf"},
		{"go", "pkg/ledger/idempotency.go", "commitDoubleEntry"},
	}
)

func v2Pick[T any](rng *rand.Rand, items []T) T {
	return items[rng.Intn(len(items))]
}

func v2RandomDate(rng *rand.Rand) string {
	year := 2025 + rng.Intn(2)
	month := 1 + rng.Intn(12)
	day := 1 + rng.Intn(28)
	return fmt.Sprintf("%04d-%02d-%02d", year, month, day)
}

func writeV2ADRSection(b *strings.Builder, rng *rand.Rand, idx int) {
	svc := v2Pick(rng, v2DossierServices)
	owner := v2Pick(rng, v2DossierOwners)
	author := v2Pick(rng, v2DossierAuthors)
	proto := v2Pick(rng, v2DossierProtocols)
	region := v2Pick(rng, v2DossierRegions)
	problems := []string{
		"tail latency spikes above 480ms during cross-AZ snapshot replication",
		"metadata catalog drift when regional caches expire simultaneously after deploys",
		"unbounded write-ahead log growth under bursty client reconnection storms",
		"TLS handshake CPU saturation on edge PoPs during hourly rotation windows",
		"head-of-line blocking when large multipart uploads share control-plane streams",
		"cardinality blowup in Prometheus histograms after tenant tag expansion",
		"inconsistent backpressure propagation between stateless frontends and storage workers",
	}
	optionsA := []string{
		"Dedicated sharded control plane with bounded per-tenant ring buffers",
		"Content-addressed immutable bundle snapshots synced via delta manifests",
		"Two-tier hierarchical quorum using regional read-replicas with lease tokens",
		"Adaptive AIMD concurrency limiter coupled to p95 queue wait measurements",
		"Zero-copy mmap ring transport backed by fixed-size aligned arena slabs",
	}
	optionsB := []string{
		"Centralized PostgreSQL advisory locks with polling workers every 250ms",
		"Unbounded in-memory write-back cache flushed on SIGTERM or 60s ticker",
		"Static per-host connection caps tuned manually via Helm values per cluster",
		"Full state transfer on reconnect over synchronous unary RPCs",
	}
	consequences := []string{
		"reduces p99 coordination latency by 61% while capping RSS overhead under 180 MiB per pod",
		"eliminates thundering-herd retries during regional failover at the cost of 12ms extra lease validation",
		"simplifies rollback to a single pointer flip in the manifest registry with deterministic audit checksums",
		"adds an explicit schema migration gate in CI before minor releases can promote to canary",
	}

	fmt.Fprintf(b, "## ADR-%04d: %s — %s Migration (%s)\n", 1000+idx, svc, proto, v2RandomDate(rng))
	fmt.Fprintf(b, "- **Owner**: `%s` (@%s) | **Primary Region**: `%s` | **Status**: Accepted | **Commit**: `%08x`\n\n", owner, author, region, rng.Uint32())
	fmt.Fprintf(b, "**Context**: Production telemetry in `%s` revealed %s. Peak load reached %d req/s with median payload %d KiB and %d active shards across %d availability zones.\n\n",
		svc, v2Pick(rng, problems), 1200+rng.Intn(28000), 4+rng.Intn(256), 8+rng.Intn(120), 2+rng.Intn(4))
	fmt.Fprintf(b, "**Evaluated Alternatives**:\n1. *Selected*: %s.\n2. *Rejected*: %s (failed load-soak at 2.4x peak concurrency).\n\n",
		v2Pick(rng, optionsA), v2Pick(rng, optionsB))
	fmt.Fprintf(b, "**Decision & Consequences**: Adopt Alternative 1 across canary ring `%s-%02d` first. Measured soak %s. Rollout requires error budget burn < %.2f%% over 48h and zero schema validation warnings.\n",
		region, 1+rng.Intn(12), v2Pick(rng, consequences), 0.1+float64(rng.Intn(150))/100.0)
}

func writeV2JSONConfigSection(b *strings.Builder, rng *rand.Rand, idx int) {
	svc := v2Pick(rng, v2DossierServices)
	region := v2Pick(rng, v2DossierRegions)
	owner := v2Pick(rng, v2DossierOwners)
	cfg := map[string]any{
		"snapshot_id":  fmt.Sprintf("cfg-%04d-%06x", idx, rng.Intn(0xffffff)),
		"service":      svc,
		"region":       region,
		"owner_team":   owner,
		"revision":     fmt.Sprintf("v%d.%d.%d", 1+rng.Intn(4), rng.Intn(19), rng.Intn(45)),
		"generated_at": fmt.Sprintf("%sT%02d:%02d:%02dZ", v2RandomDate(rng), rng.Intn(24), rng.Intn(60), rng.Intn(60)),
		"transport": map[string]any{
			"protocol":             v2Pick(rng, v2DossierProtocols),
			"listen_cidr":          fmt.Sprintf("10.%d.%d.0/24", 10+rng.Intn(200), rng.Intn(255)),
			"tls_min_version":      "1.3",
			"keepalive_interval_s": 15 + rng.Intn(45),
			"max_frame_bytes":      65536 * (1 + rng.Intn(16)),
		},
		"resilience": map[string]any{
			"circuit_breaker_error_ratio": math.Round((0.05+rng.Float64()*0.35)*1000) / 1000,
			"half_open_probe_count":       2 + rng.Intn(8),
			"hedged_read_delay_ms":        25 + rng.Intn(180),
			"retry_budget_pct":            5 + rng.Intn(20),
			"timeout_ms":                  500 + rng.Intn(14500),
		},
		"storage": map[string]any{
			"wal_segment_mib":    32 * (1 + rng.Intn(8)),
			"compaction_threads": 2 + rng.Intn(6),
			"compression":        v2Pick(rng, []string{"zstd-3", "lz4-fast", "snappy", "zstd-6"}),
			"checksum":           v2Pick(rng, []string{"crc32c", "xxh3-64", "blake3-128"}),
			"retention_hours":    24 * (1 + rng.Intn(30)),
		},
		"canary": map[string]any{
			"weight_pct":      5 * (1 + rng.Intn(10)),
			"auto_rollback":   rng.Intn(2) == 0,
			"slo_p99_ms":      80 + rng.Intn(420),
			"min_sample_reqs": 5000 + rng.Intn(45000),
		},
	}
	raw, _ := json.MarshalIndent(cfg, "", "  ")
	fmt.Fprintf(b, "### Config Snapshot #%04d (`%s` / `%s`)\n```json\n%s\n```\n", idx, svc, region, string(raw))
}

func writeV2DistributedTraceSection(b *strings.Builder, rng *rand.Rand, idx int) {
	traceID := fmt.Sprintf("%016x%016x", rng.Uint64(), rng.Uint64())
	svc := v2Pick(rng, v2DossierServices)
	region := v2Pick(rng, v2DossierRegions)
	rootSpan := fmt.Sprintf("%016x", rng.Uint64())
	t0 := rng.Intn(50)
	authDur := 2 + rng.Intn(18)
	metaDur := 4 + rng.Intn(42)
	shardDur := 12 + rng.Intn(190)
	serDur := 1 + rng.Intn(22)
	totalDur := authDur + metaDur + shardDur + serDur + 3 + rng.Intn(15)
	status := v2Pick(rng, []string{"OK", "OK", "OK", "DEGRADED_RETRY", "PARTIAL_FALLBACK"})

	fmt.Fprintf(b, "### Distributed Trace Excerpt #%04d (`trace_id=%s`)\n", idx, traceID)
	fmt.Fprintf(b, "- Entrypoint: `%s` in `%s` | Outcome: `%s` | Wall: `%dms` | BytesIn: `%d` | BytesOut: `%d`\n",
		svc, region, status, totalDur, 512+rng.Intn(128000), 1024+rng.Intn(512000))
	fmt.Fprintf(b, "```text\n")
	fmt.Fprintf(b, "[+%03dms] span=%s parent=root             op=ingress.dispatch      dur=%dms shard=ring-%02d\n", t0, rootSpan, totalDur, rng.Intn(32))
	s1 := fmt.Sprintf("%016x", rng.Uint64())
	fmt.Fprintf(b, "[+%03dms]   span=%s parent=%s op=auth.mtls_verify    dur=%dms cert_serial=%08x\n", t0+1, s1, rootSpan, authDur, rng.Uint32())
	s2 := fmt.Sprintf("%016x", rng.Uint64())
	fmt.Fprintf(b, "[+%03dms]   span=%s parent=%s op=catalog.resolve     dur=%dms cache_hit=%v generation=%d\n", t0+1+authDur, s2, rootSpan, metaDur, rng.Intn(3) != 0, 100+rng.Intn(9000))
	s3 := fmt.Sprintf("%016x", rng.Uint64())
	fmt.Fprintf(b, "[+%03dms]   span=%s parent=%s op=storage.fetch_range dur=%dms attempts=%d bytes=%d\n", t0+2+authDur+metaDur, s3, rootSpan, shardDur, 1+rng.Intn(3), 4096+rng.Intn(262144))
	s4 := fmt.Sprintf("%016x", rng.Uint64())
	fmt.Fprintf(b, "[+%03dms]   span=%s parent=%s op=codec.encode_stream dur=%dms codec=%s ratio=%.2f\n", t0+2+authDur+metaDur+shardDur, s4, rootSpan, serDur, v2Pick(rng, []string{"zstd", "gzip", "protobuf", "msgpack"}), 1.4+rng.Float64()*3.2)
	fmt.Fprintf(b, "```\n")
}

func writeV2PRReviewSection(b *strings.Builder, rng *rand.Rand, idx int) {
	lf := v2Pick(rng, v2DossierLangFiles)
	author := v2Pick(rng, v2DossierAuthors)
	rev1 := v2Pick(rng, v2DossierAuthors)
	rev2 := v2Pick(rng, v2DossierAuthors)
	prNum := 4100 + idx*3 + rng.Intn(3)
	lineNo := 40 + rng.Intn(420)
	topics := []struct {
		title   string
		comment string
		reply   string
		verdict string
	}{
		{
			"Avoid holding RWMutex across outbound RPC refresh",
			"Taking `mu.Lock()` before `dialPeer` stalls all readers whenever a peer stalls at TCP handshake. Copy the stale descriptor, unlock, perform the handshake with a bounded 3s context, then CAS the table version.",
			"Good catch — split into lock-free snapshot + atomic epoch bump and added a race-detector test with an injected 500ms slow listener.",
			"LGTM after epoch check was added; verified `-race` clean under 64 concurrent goroutines.",
		},
		{
			"Prevent monotonic clock skew in exponential backoff calculation",
			"Using `time.Now().UnixMilli()` for next-attempt deadline breaks if NTP slews backward by a few seconds. Switch to `time.Since(start)` and add +/-15% decorrelated jitter.",
			"Switched to monotonic `time.Duration` offsets and seeded deterministic jitter in unit tests so flake rate stays 0%.",
			"Approved. Backoff ceiling also prevents int64 overflow at attempt >= 30.",
		},
		{
			"Eliminate partial-write corruption on short disk writes",
			"Writing directly over `manifest.json` leaves truncated bytes if the node loses power mid-flush. Write to a sibling temp file in the same mount, `fsync` the file descriptor, rename atomically, then `fsync` the parent dir.",
			"Updated helper to use atomic temp+fsync+rename and wired a fault-injection test simulating ENOSPC mid-write.",
			"Clean implementation; confirmed temp files are unlinked in defer on write error.",
		},
		{
			"Bound histogram label cardinality on ingress middleware",
			"Attaching raw client user-agent strings to Prometheus metric labels blew up TSDB memory to 9.4 GiB in staging. Map user agents into a fixed 6-bucket enum before observing.",
			"Normalized into `{cli, sdk_go, sdk_py, browser, probe, other}` and added a static cardinality guard test.",
			"Approved — series count drops from ~410k to 144 per replica.",
		},
		{
			"Fix off-by-one pagination cursor when boundary timestamp collides",
			"Using `created_at > cursor_ts` skips rows sharing the exact millisecond timestamp at page edge. Switch to keyset tuple `(created_at, id) > (cursor_ts, cursor_id)` with composite index.",
			"Migrated query to composite keyset pagination and added a property test with 50 duplicate-timestamp records.",
			"Confirmed EXPLAIN ANALYZE uses index-only scan with zero heap fetches.",
		},
	}
	t := v2Pick(rng, topics)
	fmt.Fprintf(b, "### PR #%d Review Thread — `%s` (%s)\n", prNum, t.title, v2RandomDate(rng))
	fmt.Fprintf(b, "- File: `%s:%d` (`%s`) | Author: `@%s` | Reviewers: `@%s`, `@%s`\n", lf.path, lineNo, lf.sym, author, rev1, rev2)
	fmt.Fprintf(b, "- **@%s**: %s\n", rev1, t.comment)
	fmt.Fprintf(b, "- **@%s**: %s\n", author, t.reply)
	fmt.Fprintf(b, "- **@%s**: %s\n", rev2, t.verdict)
}

func writeV2BenchmarkTableSection(b *strings.Builder, rng *rand.Rand, idx int) {
	svc := v2Pick(rng, v2DossierServices)
	fmt.Fprintf(b, "### Capacity Benchmark Table #%04d — `%s` (%s)\n\n", idx, svc, v2RandomDate(rng))
	fmt.Fprintf(b, "| Cluster Profile | Hardware SKU | Concurrency | Throughput (ops/s) | p50 (ms) | p95 (ms) | p99 (ms) | RSS (GiB) | Error %% |\n")
	fmt.Fprintf(b, "|---|---|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, c := range []int{8, 32, 64, 128} {
		hw := v2Pick(rng, v2DossierHardware)
		ops := float64(c)*(45.0+rng.Float64()*85.0) + rng.Float64()*120.0
		p50 := 3.5 + float64(c)*0.18 + rng.Float64()*9.0
		p95 := p50 * (1.8 + rng.Float64()*1.4)
		p99 := p95 * (1.25 + rng.Float64()*0.9)
		rss := 1.8 + float64(c)*0.09 + rng.Float64()*4.5
		errPct := 0.0
		if c >= 128 && rng.Intn(3) == 0 {
			errPct = 0.04 + rng.Float64()*0.45
		}
		fmt.Fprintf(b, "| `%s-c%d` | `%s` | %d | %.1f | %.1f | %.1f | %.1f | %.2f | %.3f%% |\n",
			v2Pick(rng, v2DossierRegions), c, hw, c, ops, p50, p95, p99, rss, errPct)
	}
	fmt.Fprintf(b, "\n*Takeaway*: Saturation knee occurs near concurrency %d on `%s`; memory growth remains linear (%.1f MiB per active worker stream) with zero swap activity.\n",
		64+rng.Intn(64), v2Pick(rng, v2DossierHardware), 14.0+rng.Float64()*28.0)
}

func writeV2IncidentPostmortemSection(b *strings.Builder, rng *rand.Rand, idx int) {
	svc := v2Pick(rng, v2DossierServices)
	region := v2Pick(rng, v2DossierRegions)
	owner := v2Pick(rng, v2DossierOwners)
	sev := v2Pick(rng, []string{"SEV-2", "SEV-3", "SEV-2"})
	causes := []string{
		"stale DNS negative-cache TTL (300s) prevented failover traffic from draining after primary zone maintenance",
		"simultaneous object-store multipart aborts exhausted NAT gateway ephemeral port pool on egress subnet",
		"gRPC keepalive ping interval (10s) violated upstream ALB minimum (30s), triggering HTTP/2 ENHANCE_YOUR_CALM resets",
		"unthrottled LSM compaction saturated NVMe write bandwidth during hourly checkpoint flush",
		"intermediate CA cross-signature expired 2h ahead of automated cert-rotator cron window in secondary cluster",
		"sudden burst of duplicate webhook deliveries created hot-partition lock contention on shard-07",
	}
	actions := []string{
		"add synthetic canary alert firing after 2 consecutive probe failures (SLO < 90s detection)",
		"enforce token-bucket compaction IO cap at 35% of device sustained write throughput",
		"move certificate expiry check from daily batch to continuous 5-minute scrape with 14-day warning threshold",
		"enable connection-pool graceful drain with randomized 10-30s jitter before rolling restarts",
	}
	durMin := 11 + rng.Intn(74)
	fmt.Fprintf(b, "### Postmortem INC-%05d [%s]: `%s` Degradation in `%s` (%s)\n", 20000+idx, sev, svc, region, v2RandomDate(rng))
	fmt.Fprintf(b, "- **Duration**: %d minutes | **Owner**: `%s` | **Impact**: %.2f%% elevated 5xx on non-idempotent writes\n",
		durMin, owner, 0.3+rng.Float64()*4.8)
	fmt.Fprintf(b, "- **Timeline**: `T+00m` alert triggered -> `T+%02dm` traffic shifted to secondary AZ -> `T+%02dm` backlog drained -> `T+%02dm` all-clear confirmed.\n",
		3+rng.Intn(8), 9+rng.Intn(18), durMin)
	fmt.Fprintf(b, "- **Root Cause**: %s.\n", v2Pick(rng, causes))
	fmt.Fprintf(b, "- **Follow-up Action**: %s (tracked under `ENG-%d`).\n", v2Pick(rng, actions), 5000+rng.Intn(4000))
}

func writeV2ReleaseNotesSection(b *strings.Builder, rng *rand.Rand) {
	svc := v2Pick(rng, v2DossierServices)
	maj, minV, pat := 2+rng.Intn(3), rng.Intn(18), rng.Intn(30)
	fmt.Fprintf(b, "### Release Notes `%s` `v%d.%d.%d` (%s, artifact `sha256:%016x`)\n", svc, maj, minV, pat, v2RandomDate(rng), rng.Uint64())
	fmt.Fprintf(b, "- **Added**: Support for `--drain-timeout=%ds` graceful shutdown and structured JSONL audit emission over Unix sockets.\n", 15+rng.Intn(60))
	fmt.Fprintf(b, "- **Changed**: Default HTTP/2 flow-control window bumped from 256 KiB to %d KiB; reduced idle keepalive memory footprint by %d%%.\n",
		512*(1+rng.Intn(4)), 12+rng.Intn(34))
	fmt.Fprintf(b, "- **Fixed**: Resolved spurious EOF on chunked trailer reads when upstream closes idle keepalive connections mid-header.\n")
	fmt.Fprintf(b, "- **Rollback Check**: Binary is wire-compatible with `v%d.%d.x`; revert deployment tag and verify `/readyz` reports `schema_rev=%d`.\n",
		maj, max(0, minV-1), 10+rng.Intn(30))
}

func writeV2ProfilerRollupSection(b *strings.Builder, rng *rand.Rand, idx int) {
	svc := v2Pick(rng, v2DossierServices)
	hw := v2Pick(rng, v2DossierHardware)
	fmt.Fprintf(b, "### Profiler Rollup #%04d — `%s` on `%s` (30s CPU + Heap Sample)\n", idx, svc, hw)
	fmt.Fprintf(b, "```text\n")
	fmt.Fprintf(b, "cpu_utilization=%.1f%%  gc_pause_p99=%.2fms  heap_inuse=%dMiB  goroutines=%d  open_fds=%d\n",
		28.0+rng.Float64()*58.0, 0.4+rng.Float64()*6.5, 240+rng.Intn(3200), 64+rng.Intn(1400), 120+rng.Intn(2800))
	fns := []string{
		"encoding/json.(*decodeState).object",
		"compress/zstd.(*Encoder).EncodeAll",
		"crypto/tls.(*Conn).Read",
		"runtime.mallocgc",
		"net/http.(*http2ClientConn).roundTrip",
		"google.golang.org/protobuf/proto.Marshal",
		"syscall.syscall6",
	}
	rem := 65.0
	for i := 0; i < 5; i++ {
		pct := math.Round((3.0+rng.Float64()*(rem/2.2))*10) / 10
		rem -= pct
		if rem < 5 {
			rem = 5
		}
		fmt.Fprintf(b, "  #%d  %5.1f%% flat  %6.1fMiB/s alloc  %s\n", i+1, pct, 8.0+rng.Float64()*140.0, fns[(idx+i)%len(fns)])
	}
	fmt.Fprintf(b, "```\n")
}
