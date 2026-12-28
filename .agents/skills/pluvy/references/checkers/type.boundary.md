# `type.boundary`

[Back to the checker index](../checkers.md)

Reports recognized third-party results and callback inputs that reach
application code without conversion into a declared typed object.

**Severity**: error for boundary violations; warning during full audits for a
`third_party_modules` declaration that matches no selected source import.

**Languages**: every analyzer.

Library inputs may use an erased dictionary: a dictionary, or a directly forwarded
dictionary parameter, is permitted when every read supplies an argument to a
configured library. Python `**kwargs`, Go maps and TypeScript `Record` annotations
are recognized. A callback registered as a library argument may return that
dictionary contract, but its incoming dictionary parameters must be converted at
callback ingress. Objects passed to a configured library have all their declared
fields treated as consumed. Type assertions and suppression directives remain
errors, and mechanical recognition of a conversion does not prove the validator
is honest. These are bounded semantic checks, not compiler or whole-program
proofs. Dynamic imports, arbitrary aliases, reflection, dynamic attributes,
complex generic flow, framework registration and external consumers may require
review.

#### Java

Java does not currently provide the dictionary-carrier exceptions implemented for
Python and JavaScript/TypeScript. Java imports are configured by exact class or
static-member identity: `import vendor.Api` matches
`"third_party_modules": ["vendor.Api"]`, and a static import of `vendor.Api.fetch`
uses that full member name. Architecture patterns such as `vendor.*` match both.
Import wildcards are dependency evidence and are not expanded into semantic
bindings.

#### Rust

A `serde_json::Value` path (qualified or explicitly imported, including `as`
aliases and leading `::`) receives the dictionary-carrier exception when every
read supplies an argument to a configured library, whereas a `Value` returned
from a configured library still requires typed ingress conversion and reports
both `type.boundary` and `type.broad` if unconverted. For a callback parameter,
a plain `use serde_json::Value;` bare annotation (`|value: Value|`, not
`&Value`) reports both `type.boundary` and `type.broad` if unconverted, whereas
qualified paths (`serde_json::Value`, `sj::Value`) and `use … as` renames carry
no parameter type evidence under Rust's unconfirmed-annotation guard and report
only `type.broad`. A local `mod serde_json` shadows the external crate in the
directly enclosing module (making local `serde_json::Value` a concrete local
type), whereas `::serde_json::Value` always targets the external crate.

In `third_party_modules`, configuring an external crate root (`"vendor_api"`)
classifies direct crate-qualified paths anywhere in the file
(`vendor_api::Client::fetch()`, `::vendor_api::Client::fetch()`), crate-root
aliases and explicit sub-item imports from that crate (single, grouped, nested
or aliased; multiple crate roots do not interfere). Relative local `mod`
imports, keyword roots (`crate`, `self`, `super`, including whole-root aliases
such as `use crate as api;`), sibling crates (`vendor_api_ext`) and wildcard
imports (`use vendor_api::*;`) are not classified; Python, Go, Java and the
JavaScript family retain exact import matching. Configuring a full item path
(`"vendor_api::Client"`) classifies only explicitly `use`-imported names, not
direct paths or siblings. Listing an encoder crate itself (such as
`"serde_json"`) in `third_party_modules` causes a consumed unemitted encoding
result (returned, read later, or passed through `.unwrap()` even if discarded)
to report both `type.boundary` and `type.broad`, whereas directly discarding the
raw call result (`let _ = serde_json::to_string(&1);`, statement-position call
or unread local, including behind `?`) reports only `type.broad` (unknown
external calls do not emit `unused.return`; see
[`unused.return`](unused.return.md)). Local `mod` shadowing applies per
directly enclosing module while leading `::` paths always target external
crates; as a known limit, a leading `::` crate-root binding shares
statement-region visibility, so inside one block under a local `mod vendor_api`,
a relative `vendor_api::...` path in the same sequential statement region as
`::vendor_api::...` is conservatively classified as external (reporting both),
whereas an earlier sequential region (such as a preceding `let` initializer) or
another function stays exact.

Typed ingress is recognized along single-assignment dataflow for turbofish
`generic_function` calls (`decode::<User>(&input)`, `input.parse::<User>()`,
including parenthesized receivers) and local calls returning a concrete
non-`dyn Any`/`Value` type; built-in converters include `to_string`,
`to_owned`, `into`, `try_into`, `parse`, `String::from`, `String::from_utf8`,
`str::from_utf8` and primitive `::from` conversions. An unconverted raw
third-party result bound by `let` reports `type.boundary` at the `let`
declaration rather than at later uses.

## Configuration

**Options**: None beyond `enabled` (boolean, default `true`). Classification comes
from the top-level `third_party_modules` list of exact import specifiers
(adapters may extend a configured crate root to sub-items imported from that
external crate in Rust, while keyword roots stay internal); import aliases
retain that identity. An empty list is
the default. This setting grants a
directional boundary exception, not a file or checker exemption, and disabling
`type.boundary` does not change the third-party classification that other type
and field checks use. During `--all`, each unmatched declaration warns once at
the policy file without changing the exit status; the empty list and changed
modes stay silent, and the warning follows the `type.boundary` enable flag.

Correct:

```json
{
  "version": 2,
  "third_party_modules": ["vendor.client", "@vendor/sdk", "example.com/vendor/sdk"],
  "checkers": {}
}
```

Incorrect — `third_party_modules` is global, not a checker option:

```json
{
  "version": 2,
  "checkers": {
    "type.boundary": {"third_party_modules": ["vendor.client"]}
  }
}
```
