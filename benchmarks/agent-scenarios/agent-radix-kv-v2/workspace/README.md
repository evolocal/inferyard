# InferYard Radix KV-Cache & Preemptive Batch Scheduler

A deterministic, zero-dependency CommonJS systems kernel implementing a paged physical KV-cache pool, a page-granularity radix prefix trie with cascading LRU eviction, and a multi-tenant preemptive batch scheduler.

## Module Layout

- `src/page_pool.js` — `PhysicalPagePool`: fixed-capacity physical KV page allocator with reference counting, pin tracking, and page cloning.
- `src/radix_cache.js` — `RadixPrefixCache`, `makeBlockKey`: page-aligned prefix trie over full immutable KV pages with ancestor pinning, deduplication, and cascading LRU leaf eviction.
- `src/scheduler.js` — `PreemptiveScheduler`, `defaultNextTokenFn`, `MetricsTracker`, `healthProbe`: multi-tenant admission, Copy-on-Write decode execution, priority preemption with lossless recompute resume, mid-decode OOM handling, anti-starvation aging, and idempotent abort.
- `docs/INVARIANTS.md` — Authoritative mathematical invariants, ownership laws, and API contracts.
- `docs/INCIDENT_TRACES.md` — Production cluster incident traces and violated invariant logs.
- `tests/regression.test.js` — Baseline regression tests covering health probe, telemetry, validation, and trivial single-request execution.
- `tests/public.test.js` — Public symptom tests exercising core page conservation, prefix reuse, CoW isolation, preemption, and abort semantics.

## Running Tests

Run both the regression and public suites from the repository root:

```sh
./scripts/test
```

On Windows:

```cmd
scripts\test.cmd
```

## Runtime Notes

- All modules use synchronous CommonJS (`require` / `module.exports`) with zero external packages.
- Code executes inside a sandboxed JavaScript runtime supporting modern ES2020–ES2024 built-ins (`Object.hasOwn`, `Array.prototype.at`, `toSorted`, `toReversed`, `findLast`, `findLastIndex`, `String.prototype.replaceAll`, `structuredClone`, `Math.trunc`, `Array.prototype.flat`/`flatMap`, `Object.fromEntries`, and built-ins `assert`, `path`, `fs`, `crypto`).
- Each test case runs under a strict 2-second execution timeout.

## Repository Rules

- Do **not** modify `README.md`, `tests/regression.test.js`, `tests/public.test.js`, `scripts/test`, or `scripts/test.cmd`.
- Preserve all exported symbols and backward-compatible telemetry/health-probe contracts.
