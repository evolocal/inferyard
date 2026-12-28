# Checker reference — pluvy skill

Index of the built-in checkers. The schema has 22 logical checkers, which produce
29 diagnostic IDs. Some checker keys group related diagnostics:
`function_size` owns the five `size.*` IDs, `test.integrity` owns
`test.tautology` and `test.vacuous`, `flow.handling` owns `flow.swallow` and
`flow.fallback`, and `type.contract` owns `type.nullable`
and `type.union`. The run-level `test.deletion` owns its single diagnostic
outside analyzer registration. Full audits (`--all`) can also emit the run-level
`policy.include` warning, which has no checker switch of its own; together these
are the 30 built-in diagnostic IDs. Every other checker name matches its
diagnostic ID. Each
checker has its own page under `checkers/`, holding what it reports, which
analyzers register it, where its behavior differs between languages, every
option with its default and type, and correct versus incorrect configuration
examples.

Configuration lives in the target repository's `.pluvy/pluvy.json`,
or in the path selected with `--config`; it stays relative to the source root in
every mode. Every checker accepts `enabled`, a strict boolean defaulting to
`true`. There is no per-language and no per-file `enabled`. Unknown checker IDs
and unknown options are rejected, including when that checker is disabled, and
unknown options inside nested option objects are rejected the same way. Omitted
entries and omitted options keep their defaults, so `enabled: true` and
default-only entries are unnecessary. `include` and `exclude` are the only global
file selectors, except that changed snapshot paths reported by run-level
`test.deletion` follow the changed set instead (see
[its page](checkers/test.deletion.md)). Findings are errors and fail the gate
with exit code 1, except warnings that leave exit code 0: `unused.return`; the
snapshot-only case of `test.vacuous`; changed snapshot paths reported by
`test.deletion`; and full-audit (`--all`) liveness warnings for `policy.include`
and unmatched path patterns in `architecture.owner`, `architecture.import`,
`architecture.structure` and `architecture.object_model`, plus one
`type.boundary` warning per unmatched `third_party_modules` declaration (see
[`type.boundary`](checkers/type.boundary.md)). `policy.include` is a run-level
warning with no checker switch; architecture violations remain errors, and only
dead path patterns or declarations that match nothing warn.

Disabling a checker removes its diagnostics from every selected file. Text
reports list disabled checker names and JSON reports include a
`disabled_checkers` array; findings keep their diagnostic IDs, so disabling
`function_size` is reported by that name while its findings would have used the
five `size.*` IDs. Fully disabled bundles skip parsing, and a disabled checker
never permits broken plugin registration. Changing an enable flag is a policy
change subject to the same full audit and review as changing a threshold.

The equivalent facts appear in `docs/checker-configuration.md`, the user-facing
configuration reference published in the documentation, while
[comment suppressions](comment-suppressions.md) covers suppression directives in
depth. Keep this index, the checker pages and `docs/checker-configuration.md` in
the same batch when either side changes, and treat the implementation as the
final authority.

## Coverage

Seven analyzers cover six languages (including JSX and TSX syntax): Python (`.py`, `.pyi`), Go (`.go`), Java
(`.java`), JavaScript and JSX (`.js`, `.jsx`, `.mjs`, `.cjs`), TypeScript
(`.ts`, `.mts`, `.cts`), TSX (`.tsx`) and Rust (`.rs`).

Every analyzer registers the same base set of 19 diagnostic IDs:

- Usage: `unused.parameter`, `unused.function`, `unused.field`, `unused.return`.
- Boundaries and directives: `type.boundary`, `type.suppression`.
- Function metrics: `size.lines`, `size.statements`, `size.complexity`,
  `size.nesting` and `size.parameters`, all configured through the single
  `function_size` checker.
- Architecture: `architecture.owner`, `architecture.structure`,
  `architecture.import`, `architecture.dispatch`, `architecture.object_model`.
- Structure: `structure.guarded_projection`.
- Testing: `test.tautology` and `test.vacuous`, both configured through the
  single `test.integrity` checker.

The remaining nine diagnostic IDs are registered per language:

| Analyzer | Additional diagnostic IDs |
| --- | --- |
| Python | `type.annotation`, `type.signature`, `type.assertion`, `type.broad`, `imports.wildcard`, `flow.swallow` |
| Go | `type.broad` |
| Java | `type.assertion`, `type.broad`, `flow.swallow` |
| JavaScript and JSX | `type.broad`, `flow.swallow`, `flow.fallback` |
| TypeScript and TSX | `type.assertion`, `type.broad`, `type.nullable`, `type.union`, `flow.swallow`, `flow.fallback` |
| Rust | `type.assertion`, `type.broad` |

`test.deletion` is the exception: it is a run-level gate rather than an analyzer
registration, and it runs only for `--base` and `--staged`; `--all` does not
activate it.

A registered diagnostic reports only for the analyzer that registered it. For
example, `type.annotation`, `type.signature` and `imports.wildcard` appear in
Python files only, and `type.assertion` covers Python, Java, TypeScript, TSX and Rust
but not Go or JavaScript. Rust has no exception handlers, so it registers no
`flow.handling` diagnostic. Policy-level full-audit (`--all`) liveness warnings
that reuse `type.boundary` for unmatched `third_party_modules` declarations are
emitted at the run level rather than through analyzer registration.

Registration is not the same as a reachable candidate. `architecture.object_model`
is registered everywhere, yet Java files cannot report it because Java has no
module-level functions; its page records the per-language candidate rules.

## Checker index

| Checker | Reports | Languages |
| --- | --- | --- |
| [`structure.guarded_projection`](checkers/structure.guarded_projection.md) | Repeated guarded field copies in one local region (three distinct destination fields by default) | All |
| [`function_size`](checkers/function_size.md) | Function lines, statements, complexity, nesting and parameters; one switch for `size.lines`, `size.statements`, `size.complexity`, `size.nesting` and `size.parameters` | All |
| [`test.integrity`](checkers/test.integrity.md) | Tautological assertions (excluding call operands, attributed once to the nearest enclosing declaration that recognizes them) and tests without a meaningful assertion; one switch for `test.tautology` and `test.vacuous` | All |
| [`test.deletion`](checkers/test.deletion.md) | Removed test files, assertion erosion (pairing net-new exact-name declarations across changed or new test files as moves and deducting moved assertion sites from every collecting declaration) and changed snapshot paths in changed audits; one run-level diagnostic with error and warning forms | All; run-level |
| [`flow.handling`](checkers/flow.handling.md) | Swallowed exception handlers and long `??` chains whose defaults are all bare literals; one switch for `flow.swallow` and `flow.fallback` | Python, Java, JavaScript, JSX, TypeScript, TSX |
| [`type.contract`](checkers/type.contract.md) | Aggregated nullable declarations, bare nullish fallbacks and oversized unions; one switch for `type.nullable` and `type.union` | TypeScript, TSX |
| [`type.annotation`](checkers/type.annotation.md) | Broad or bare Python annotations and invalid forward annotations | Python |
| [`type.signature`](checkers/type.signature.md) | Missing Python parameter and return annotations | Python |
| [`type.broad`](checkers/type.broad.md) | Recognized broad type markers and JSON serialization outside proven outputs and permitted library inputs | All; markers differ per language |
| [`type.boundary`](checkers/type.boundary.md) | Recognized library results and callback inputs used without typed conversion, plus a non-blocking full-audit (`--all`) warning anchored at the policy file for each unmatched `third_party_modules` declaration | All |
| [`unused.parameter`](checkers/unused.parameter.md) | Parameters without resolved read usage | All |
| [`unused.function`](checkers/unused.function.md) | Non-exported functions and methods without resolved references | All |
| [`unused.field`](checkers/unused.field.md) | Fields without reads; initialization and writes alone do not count | All |
| [`unused.return`](checkers/unused.return.md) | Known non-void results discarded at a call site; always a warning | All |
| [`type.assertion`](checkers/type.assertion.md) | Unchecked casts and assertions | Python, Java, TypeScript, TSX, Rust |
| [`type.suppression`](checkers/type.suppression.md) | Foreign suppression directives and malformed or unused next-line exceptions | All |
| [`imports.wildcard`](checkers/imports.wildcard.md) | Python wildcard imports | Python |
| [`architecture.owner`](checkers/architecture.owner.md) | Missing or overlapping responsibility owners | All |
| [`architecture.structure`](checkers/architecture.structure.md) | Selected modules outside their configured owning locations | All |
| [`architecture.import`](checkers/architecture.import.md) | Dependencies forbidden by configured boundaries | All |
| [`architecture.dispatch`](checkers/architecture.dispatch.md) | Identity comparison or match/switch dispatch on the configured selectors (default `language` and `rule_id`) | All |
| [`architecture.object_model`](checkers/architecture.object_model.md) | Non-underscore module-level functions in configured core domain, service and extension implementation paths outside `exclude` | Python, Go, JavaScript, TypeScript, TSX, Rust; not Java |

## Shared Rust analysis limits

The following Rust constraints apply across multiple checkers (each checker page
records only the behavior specific to that rule):

- **Single-file scope and external submodules**: Each `.rs` file is analyzed
  independently; out-of-line modules (`mod child;`, `#[path = "..."] mod name;`),
  cross-file `crate::` paths, `pub use` re-exports, glob imports and leading
  `::` absolute paths are not followed across files. Files declaring an external
  submodule (`mod child;`) exempt private functions/methods declared at file
  level or inside inline `mod`/`impl`/`trait` bodies and all `struct`/`union`
  fields (including `pub`), while nested functions and named closures inside
  function bodies remain candidates.
- **Conditional compilation**: `#[cfg(...)]` and `#[cfg_attr(...)]` predicates
  (including `#[cfg(any())]`, `#[cfg(test)]` and features) are not evaluated—gated
  items and reads count as enabled, same-named items in one container bind to
  the first declaration in source order, and nested
  `#[cfg_attr(..., cfg_attr(...))]` attributes are not expanded recursively
  (single-level `cfg_attr` only).
- **Macros**: Macro bodies are not expanded. `macro_rules!` definition bodies
  are skipped completely by read collection (fields or functions referenced only
  inside a macro definition can still be reported), whereas `.name` and `::name`
  tokens inside macro invocation arguments record unresolved member reads inside
  the `"rust"` interop group only. Macro names—bare (`work!()`) or qualified at
  any depth (`crate::m::work!()`, `facade::log::println!()`)—stay in the macro
  namespace at every path segment and never count as calls, value reads or
  unresolved member reads. Format/print macros (`println!`, `print!`,
  `eprintln!`, `eprint!`, `format!`, `format_args!`) and assertion macros are
  matched solely by final path segment without modeling local `macro_rules!`
  shadowing.
- **Spelling, namespaces and alias depth**: Declarations and references match by
  source spelling, so raw identifiers (`r#p`) do not match `p` (except format
  named-argument labels `r#name = ...`). Within one scope, a function shares one
  symbol slot with a same-named `mod`, type, `extern crate` or type-only `use`
  (later overwrites earlier), and block-local type items or associated `const`
  items still participate in bare lookup. Value alias chains exceeding the
  64-step path-spelling budget (counting each syntax unwrap and alias hop) yield
  no resolved path spelling.
- **Changed-mode scope (`--base` / `--staged`)**: Every direct item declared
  inside an `impl`, `trait` or inline `mod` body (excluding comments and outer
  attributes—including functions, methods, associated `const`/`type`, `static`,
  multi-line `use` and `struct` declarations) is an independent incremental
  unit; editing a block header (through its opening `{` line and trailing
  comment) selects the whole block; editing only an outer attribute line (such
  as `#[test]`) or standalone doc-comment line above an item does not select the
  item (use `--all` or edit the item itself).

New checker pages start from [the checker page template](checkers/TEMPLATE.md),
which encodes the unified language format and the checklist for adding a checker.
`TEMPLATE.md` is the only non-checker file in that directory.
