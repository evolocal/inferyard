# `type.broad`

[Back to the checker index](../checkers.md)

Reports recognized broad type markers and JSON serialization of internal values
outside a proven output or a permitted library input.

**Severity**: error.

**Languages**: every analyzer, with different markers:

| Language | Markers |
| --- | --- |
| Python | `typing.Any`, `typing_extensions.Any` and `pydantic.JsonValue` references, plus internal `json.dumps`, `dump_json` and `model_dump_json` results |
| Go | `any` and empty interfaces, plus imported `encoding/json` `Marshal`/`MarshalIndent` results |
| Java | `java.lang.Object`, unbounded wildcards and recognized raw collections, plus recognized Gson/Jackson results |
| JavaScript and JSX | `JSON.stringify` results only; JavaScript has no type annotations to check |
| TypeScript and TSX | `any`, `unknown`, `object` and empty object types, plus `JSON.stringify` results; a generic type argument such as the second `unknown` in `Record<string, unknown>` is matched at its own node |

Python marker references use the same scope-aware import identities as
`type.annotation`, and each reference keeps its own location. Class-body imports
are visible to definition-site expressions such as method signatures, defaults
and decorators, but not to method bodies or nested class bodies, and `global` /
`nonlocal` redirection, conditional execution and control-flow-sensitive import
order are not tracked.

An encoding is permitted when it flows exclusively to a proven output or to a
configured library input. Unshadowed `print`, standard streams, `pathlib`
`write_text` and writes to an enclosing writable text `open` context count as
outputs. Comments or line continuations between `open` arguments do not affect
text-mode recognition, and a binary mode is never treated as a text output.
Text-mode recognition requires a literal string mode, so interpolated or
computed mode expressions are never treated as text outputs.
A local binding is permitted only when it has one assignment and every
resolved read reaches permitted output; internal consumers, reassigned carriers
and `json.loads(json.dumps(payload))` round trips remain findings. Merely listing
the encoder's module in `third_party_modules` does not exempt its output.
Computed members, destructured aliases, runtime monkey-patching,
control-flow-sensitive reassignment and cross-function value flow are not proved.

#### Java

Java markers separate standard-library erasure from project names: recognized raw
standard collections need explicit import or qualified-name evidence, and locally
declared or explicitly imported custom `Object` and collection names are not
mistaken for standard-library erasure. Bounded wildcards retain their bound, and
parameterized containers are still checked for nested broad types. Raw collection
recognition is deliberately finite and does not infer arbitrary user-defined
generic declarations.

#### Rust

Broad markers are `dyn Any` (`std::any::Any`, `core::any::Any`, `alloc::any::Any`,
including bounded forms such as `dyn Any + Send`) and `serde_json::Value` paths
(including leading `::`, variant paths such as `serde_json::Value::Null`,
explicit `use` imports and `as`/`self as` aliases); a bare `Value` requires an
explicit `use serde_json::Value` (or `as` alias), so a local `Value` type or
`use serde_json::*;` wildcard is not mistaken for it. Recognized encoders are
`serde_json::to_string`, `to_string_pretty`, `to_vec` and `to_value` (spelled
via explicit `use` bindings, aliases, leading `::` or crate-qualified paths,
even alongside `use serde_json::value::*;`), and recognized decoders are
`from_str`, `from_slice`, `from_value` and `from_reader`. A local
`mod serde_json` shadows the external crate only in the directly enclosing
module, whereas leading `::serde_json::...` always targets the external crate
across expanded `use` items; `to_writer` and `impl Serialize::serialize` are not
classified.

Encoded results are tracked directly through `?`, `.await`, zero-argument
`.unwrap()`, single-argument `.expect(...)` (calls with other arities such as
`.unwrap(1)`, `.expect()` or `.expect(a, b)` are not transparent, including
inside macro arguments), borrows (`&`/`&mut`), parentheses, `as` conversions and
single-assignment `let` bindings, and are exempt only when the encoded value
itself reaches a permitted output or third-party input. `.map_err(...)`,
struct/tuple/array literals (including single-element tuples `(p,)` and arrays
`[p]` inside macro arguments), range expressions (`p..`), slices/indexing
(`&payload[..1]`, `payload[0]`) and derived values (`payload.len()`,
`body.as_bytes()`) do not forward or exempt the carrier—use `serde_json::to_vec`
with `stdout().write_all(&bytes)` rather than `to_string` with
`write_all(body.as_bytes())`.

Permitted outputs are `println!`, `print!`, `eprintln!` and `eprint!` arguments
(including inline format captures `{name}`/`{name:?}`/`{name:spec}` and explicit
positional or named arguments when the first argument is a literal format
string—non-literal first arguments such as `concat!(...)` do not parse captures),
`std::io::stdout()`/`stderr()` (optionally `.lock()`, borrowed/parenthesized or
held in a single-assignment local) `write_all`/`write` payload `0`,
`std::io::Write::write_all`/`write` when argument `0` is a proven
`stdout()`/`stderr()` receiver (optionally `.lock()`), `std::fs::write` payload
`1`, and `std::fs::File::create(...)` (after unwrapping `Result` via `?`,
zero-argument `.unwrap()` or single-argument `.expect(...)`, including
single-assignment local handles) `write_all`/`write` payload `0`. Format
captures resolve in the value namespace to the binding visible at the capture
site (respecting block shadowing, rebinding order, `if let`/`while let` chains
and `for` iterables, and requiring single assignment with all reads reaching
permitted outputs); an explicit named argument in a standard format macro
(`println!`, `print!`, `eprintln!`, `eprint!`, `format!`, `format_args!`,
comparing raw labels `r#name` as `name`) overrides a same-named inline
placeholder, and a named argument referenced by `{}` / `{N}` (with `{}` and
`.*` precision advancing the implicit position counter, while `{name}` does not)
is also accepted. On the serialization side, named width/precision parameters
(`{v:width$}`, `{v:.decimals$}`) are not treated as captures and `}`-fill
skipping is not enabled (so format modifiers after a `}` fill are not parsed,
while the value before `:` in `{v:}>5}` is still captured). Local `mod std`
shadowing applies per enclosing module while `::std::io::stdout()` always
targets the external standard library.

No Rust `instance_outputs` are recognized; use explicit `outputs` entries, which
also match macro invocations by path with zero-based top-level comma-separated
arguments (ignoring commas inside nested or commented turbofish generics),
skipping a leading string literal when it is a format string (always for
built-in print macros, and for other configured macros only when that leading
string contains `{`), provided the configured slot receives the encoded value
directly rather than a derived expression. Known limits: arbitrary `Write`
calls without receiver proof, memory buffers (`&mut Vec::new()`),
`OpenOptions::new()...open(...)`, `tokio::fs::*`, `write!`, `dbg!` and `format!`
are not recognized outputs; type checking does not descend into macro
invocation token trees; a block-local `struct`/`enum`/`trait`/`union`/`mod`
still shadows an outer encoded binding for format captures; inline format
captures inside a closure are not attributed to an outer encoded binding; and
shared Rust limits (conditional compilation, macro-name shadowing, raw
identifiers and the 64-step alias budget) apply as documented in
[Shared Rust analysis limits](../checkers.md#shared-rust-analysis-limits).

## Configuration

**Options**: `enabled` (boolean, default `true`); `encoding` (object, default all
four lists empty):

- `encoders`: exact qualified API identities whose result is serialized data, or
  the restricted receiver-agnostic member form `*.member`. A bare method name
  remains an exact qualified identity.
- `decoders`: exact qualified reconstruction functions. Passing an encoding into
  one remains a finding, including through callable aliases or forwarded locals.
- `outputs`: declared output calls, each `{"call": ..., "arguments": [...],
  "keywords": [...]}`, where `arguments` holds zero-based nonnegative positional
  indexes and `keywords` holds Python keyword names. At least one selector is
  required; an empty selector list does not mean all arguments.
- `instance_outputs`: approved class-owned output members, each `{"path": ...,
  "class_name": ..., "member": ..., "arguments": [...]}`. The path is an exact,
  case-sensitive, normalized repository-relative POSIX path; class and member
  names are ASCII JavaScript identifiers; `arguments` is a non-empty list of
  zero-based nonnegative indexes.

API identities are non-empty strings without whitespace or the characters `*`,
`?`, `[` and `]`; the sole exception is the `*.member` encoder form, which uses
a `*.` prefix followed by one ASCII identifier. Names are exact and case-sensitive
and use resolved import
identities rather than local spellings, so `from orjson import dumps as pack`
matches `orjson.dumps`. A `*.member` entry matches explicit-receiver member calls
by member name; bare calls and Java implicit-receiver calls do not match.
Member-level recognition (built-in pydantic entry points and `*.member` entries)
matches only the explicit member name at the call site and does not follow
aliases or parenthesized callees; `dump = ADAPTER.dump_json; dump(item)` and
`(item.model_dump_json)()` are not recognized. Boolean,
string and fractional indexes are rejected.
These lists extend built-in recognition; they never remove built-in encoders,
decoders or output checks, and they never exempt `Any`, casts or incoming library
results.

Correct:

```json
{
  "checkers": {
    "type.broad": {
      "encoding": {
        "encoders": ["orjson.dumps"],
        "decoders": ["orjson.loads"],
        "outputs": [
          {"call": "transport.publish", "arguments": [1], "keywords": ["body"]}
        ]
      }
    }
  }
}
```

Incorrect — an output without a payload selector, an unrestricted wildcard
encoder identity (`orjson.*`; only the `*.member` form is accepted), and the
superseded `type.erasure` key are all rejected:

```json
{
  "checkers": {
    "type.broad": {
      "encoding": {
        "encoders": ["orjson.*"],
        "outputs": [{"call": "transport.publish"}]
      }
    },
    "type.erasure": {"enabled": false}
  }
}
```
