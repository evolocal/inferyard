# `unused.function`

[Back to the checker index](../checkers.md)

Reports non-exported functions and methods without resolved references.

**Severity**: error.

**Languages**: every analyzer.

Declarations that keep an external-use contract are not reported as dead:

| Language | External-use contract |
| --- | --- |
| Python | public module APIs; undecorated methods whose name starts with `test` directly on a class whose directly listed base is `TestCase` imported explicitly from `unittest` (`import unittest` with `unittest.TestCase`, `import unittest as ut` with `ut.TestCase`, or `from unittest import TestCase`/`as X` with that local name); recognized runtime entry points; and declaration-only signatures. Only direct imports at module top level count; nested imports inside `if`, `try`, `TYPE_CHECKING` or functions do not establish entry evidence. Indirect TestCase subclasses, `test_*` methods on ordinary classes and non-`test`-prefixed helper methods on TestCase subclasses remain reportable. |
| Go, JavaScript, TypeScript and TSX | exported functions, plus recognized runtime entry points and declaration-only signatures. |
| Java | declarations that carry no modifier block, carry an annotation, are overloaded (more than one method with the same name in the enclosing type) or are not `private`, constructors included. Only a private, unannotated, unoverloaded declaration with no resolved reference is a candidate. |

Callers, closures and literal imports resolve through the selected snapshot view.
An unresolved member read or protocol dispatch defers same-named member candidates
instead of asserting they are unused. Absence of a local reference does not prove
a repository-wide unused declaration; review candidates before changing code.

#### Java

Java method references count as resolved references, and project evidence resolves
explicit class imports, same-directory package peers and `extends`/`implements`
contracts.

#### Rust

Items carrying a visibility modifier (`pub`, `pub(crate)`, `pub(super)`), any
preceding attribute (such as `#[test]`, `#[no_mangle]` or `#[tokio::main]`),
trait declarations, trait-default methods and every method of an `impl Trait for
Type` block keep external-use contracts, as does a root-level `fn main` outside
`lib.rs` (that exemption applies only to `unused.function`; `fn main` remains a
candidate under `architecture.object_model`, as in Go). Functions, methods and
named closures starting with `_` follow rustc's convention and are never
candidates. Only an unannotated, non-`pub` free function, inherent `impl` method
or single-`let` named closure without a resolved reference is a candidate.
Inherent `impl` blocks attach only their directly declared methods; associated
paths (`Self::new()`, `Point::new()`), method calls, turbofish calls
(`decode::<User>(input)`), and bare or reference `Self` annotations (`Self`,
`&Self`, `&mut Self`, `&'a Self`; wrapped forms such as `Option<&Self>` keep
their outer type) resolve through their declaring target.

Within a single file, `crate::`, `self::` and `super::` paths whose intermediate
segments descend through inline `mod` declarations—plus keyword-rooted `use`
aliases—resolve by target declaration identity directly into call resolution,
and non-keyword external crate imports never link to a sibling local `.rs` file.
When a keyword-rooted path cannot be confirmed through this file's inline `mod`
declarations (such as through `use` re-exports, globs or `super::` past the file
root), its final segment stays reachable across the file without emitting
`unused.return`. Explicitly absolute `::`-prefixed paths (for example
`::api::work()` under `extern crate self as api;`) do not receive that
exemption and can still report `unused.function`. Bare calls imported through a
glob resolve lexically innermost-scope-first rather than entering unresolved
names: when an enclosing module declares a same-named private function nearer
than the glob's source, the call binds to the nearer item (reporting the
actually called function in the glob's source as a false positive while leaving
the unused nearer function unreported; an explicit `use` import resolves
correctly, and when two inline modules declare `pub fn hidden` with only one
glob-imported, the unused sibling is not reported).

Value bindings and `use` aliases compete innermost scope first and stop at the
innermost `mod` boundary (non-alias bare calls still resolve across `mod`
through the shared index): visible `let` bindings outrank same-scope hoisted
items (`fn`, `const`, `static`, tuple/unit `struct` constructors) and `use`
aliases regardless of source order; `extern crate`, braced `struct`, `type`,
`enum`, `trait`, `union`, `mod`, and type-only `use` aliases (including
`use path::{self}` and `use path::{self as k}`) stay out of value resolution;
and associated items inside `impl`/`trait` bodies are reachable only via
`Self::`/`Type::`. Guarded conditions (`if let`, `while let`, `let` chains) and
`match` arms with `let` guards scope bindings in evaluation order (visible to
later guard operands and the guarded branch/arm, not `else` branches or plain
blocks inside a guard). Unresolved member reads inside macro invocation
arguments or on unknown receivers defer same-named Rust methods only and never
affect other languages. For single-file/external-submodule (`mod child;`),
`#[cfg]`, `macro_rules!`, macro-name namespace, raw-identifier and changed-mode
limits, see [Shared Rust analysis limits](../checkers.md#shared-rust-analysis-limits).

## Configuration

**Options**: None beyond `enabled` (boolean, default `true`).

Correct:

```json
{
  "checkers": {
    "unused.function": {"enabled": false}
  }
}
```

Incorrect — unknown option:

```json
{
  "checkers": {
    "unused.function": {"include_private": true}
  }
}
```
