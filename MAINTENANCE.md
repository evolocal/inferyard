# Maintenance Charter (Century Standard)

## 1. System Mandate

This repository delivers InferYard: a reproducible local AI inference benchmarking engine, CLI, native desktop Studio, headless remote-node daemon, and curated benchmark/model/engine evidence catalog integrated with the EvoLocal Lab community platform. Every measurement must remain transparent, tamper-evident, offline-verifiable, and faithful to real hardware behavior.

## 2. Century-Scale Maintenance Laws

This repository is engineered for a 100-year maintenance horizon. Every change must satisfy all five laws:

1. **Zero Doc-Code Intersection**: Source code, JSON Schemas, build/task manifests, and automated tests are the sole source of truth for *what* the system does and *how* it works. Prose documentation expresses only *why* the system exists, product requirements, desktop UX philosophy ([DESIGN.md](DESIGN.md)), domain terminology ([report/glossary.md](report/glossary.md)), and governance principles. Never mirror directory trees, task commands, schema counts, pixel/color tokens, ports, or implementation steps in prose.
2. **Zero Source Comments**: Code must explain itself through clear naming, explicit types, and small cohesive units. Human comments and lint-suppression comments are prohibited in source code. Only executable compiler or operating-system directives (such as Go build/embed directives and first-line script shebangs) are permitted.
3. **Tests as Law**: Every engineering convention, package dependency boundary, schema contract, localization parity rule, design token invariant, safety boundary, file-size budget, and CI scope rule must be enforced by automated tests. Rules that exist only in prose are treated as unenforced and invalid.
4. **Executable Topology**: Network topology, runtime boundaries, transport/authentication models, deployment pipelines, and cross-repository contracts live in machine-validated structured manifests ([topology/topology.json](topology/topology.json) validated by [topology/topology.schema.json](topology/topology.schema.json)) and are continuously cross-checked by tests against real code and workflow configurations.
5. **Anti-Entropy Durability**:
   - **Open durable formats**: Prefer plain UTF-8 text, standard JSON Schema, embedded standard catalogs, and self-contained statically compiled binaries without proprietary lock-in.
   - **Single owner, single mechanism**: Each state domain has one authoritative owner and one code path. During rapid evolution, prefer clean coordinated migrations over permanent compatibility layers.
   - **Explicit boundaries, honest evidence**: Validate external inputs and contracts at boundaries, preserve raw evidence immutably, represent missing measurements as absent rather than zero, protect credentials via environment indirection and redaction, route new coding agents and inference engines through the L7 Observability Proxy for non-intrusive wire measurement and protocol bridging rather than relying on client self-reported metrics, and never fabricate results or suppress failures silently.
   - **Bounded file complexity**: New source files must stay concise (at most 500 lines). Any legacy file above the cap is governed by a monotonically shrinking test ratchet and may never grow.
   - **Self-contained verification**: A clean checkout must be able to verify code correctness, architectural boundaries, schema contracts, localization, design invariants, zero-comment compliance, doc-code separation, and topology parity through the repository's standard automated test suite.

## 3. Human-Only Governance Boundaries

Irreversible or external actions require explicit human authorization before execution:

- Publishing releases, pushing tags, or mutating shared remote distribution storage.
- Force-pushing shared branches or deleting external records.
- Messaging external users or publishing announcements outside an explicitly authorized release flow.
- Merging pull requests without repository-owner authorization.

All routine changes are developed on dedicated branches and verified locally before review.
