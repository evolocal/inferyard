# `flow.handling`

[Back to the checker index](../checkers.md)

Reports wide exception captures that swallow failures (`flow.swallow`) and
coalescing chains that hide missing data behind literal defaults
(`flow.fallback`). Only the current syntax tree is inspected: the checker does
not execute handlers, follow data flow or judge whether a default value is
semantically appropriate.

**Severity**: error.

**Languages**: Python, Java, JavaScript, JSX, TypeScript and TSX (Go and Rust do
not register this checker); the recognized wide captures differ:

| Language | Wide captures |
| --- | --- |
| Python | A bare `except:` or a declared `Exception`/`BaseException` alternative, including a tuple alternative. |
| Java | A `catch` whose single or `\|`-separated `catch_type` includes `Exception` or `Throwable`. |
| JavaScript, JSX, TypeScript, TSX | Any `catch` clause, or a `.catch(...)` call with an inline function callback. |

A wide capture is reported only when its handler contains no language-recognized
failure propagation. Across all supported languages, a re-throw anywhere in the
handler subtree—including inside a nested function—suppresses the finding even
when that nested function never runs. Java, JavaScript, JSX, TypeScript and TSX
recognize re-throw only; the diagnostic message wording is shared across all
languages. A handler that only logs, prints or returns a substitute value
remains a finding. A finding is anchored at the captured handler clause
(`except` or `catch`) or at the start of the swallowing call expression; a
multi-line chained call reports the line where the whole call begins, not the
`.catch` token line.

#### Python

In addition to `raise` anywhere in the handler subtree, Python recognizes three
failure-propagation forms within the current handler scope (descending into
ordinary control flow such as `if`, loops and nested `try` blocks, but not into
nested `def`, `lambda` or `class` bodies):

- **Nonzero integer return**: a `return` statement whose direct value is a
  nonzero integer literal, optionally prefixed with unary `+` or `-` (such as
  `return 2`, `return -1` or `return +1`). Bare `return`, `return None`,
  `return 0`, `return -0` and substitute returns such as `return ""` or
  `return {}` remain findings.
- **Nonzero `sys.exit`**: a call spelled exactly `sys.exit(...)` with a single
  positional argument (not a keyword argument) that is either a string literal
  or an optionally signed nonzero integer literal (such as `sys.exit(1)`,
  `sys.exit(-1)` or `sys.exit("fatal")`). `sys.exit()`, `sys.exit(None)` and
  `sys.exit(0)` remain findings.
- **Observed failure flag**: an assignment to a bare identifier whose value is
  the literal `True` (including type-annotated assignments such as
  `failed: bool = True` and chained assignments ending in `True` such as
  `failed = other = True`), when that bare name appears in a value-read
  position within the same `try` statement's `finally` block(s) or in later
  direct statements of the nearest enclosing block or module (excluding `else`,
  sibling `except` handlers, outer enclosing blocks and nested
  functions/lambdas/classes). Assignments of substitute values (`config = {}`,
  `users = []`, `total = 0`) or `False` (`ok = False`) remain findings even if
  read later.

Because `raise` still searches the full handler subtree while the three
additional Python forms stay within the current handler scope, a `raise` inside
a nested function suppresses `flow.swallow` whereas a nonzero `return`,
`sys.exit` or `= True` flag inside a nested function, lambda or class does not.
Transparent parentheses around a capture type or a tuple element do not affect
recognition (`except (Exception):` and `except ((ValueError, Exception)):` are
recognized as their unwrapped forms), and the diagnostic message spells the
unwrapped capture type, while a single-element tuple such as
`except (Exception,):` remains reported as a tuple alternative.

#### JavaScript, JSX, TypeScript and TSX

For `.catch(...)`, only the first argument is the rejection handler. When that
argument is not an inline function, such as an identifier naming a handler or
`null`, the call is not reported because the checker cannot inspect its body;
later arguments are ignored. A `.catch(() => constant)` reports `flow.swallow`
and never `flow.fallback`.

A coalescing chain is the maximal set of `??` expressions connected through
parenthesized expressions, assertions, member access on the object side, and
call receivers and arguments. Optional chains participate through the same
member access. Any other operator, including logical, arithmetic, assignment,
ternary and spread forms, breaks the chain, and an arrow or function body starts
an independent chain for the `??` expressions inside it. The default of one
`??` is its direct right operand. A default is a bare literal only when it is a
number, string, template string, object, array or boolean literal; a
parenthesized, asserted or called default is not a literal, and `null` or
`undefined` belongs to `type.nullable` instead. A chain is reported only when
its operator count exceeds `max_chain` and every default is a bare literal, so a
mixed chain stays silent. The finding is anchored at the deepest `??` (the chain
head), with the earliest source position breaking a tie. The `||` operator is
not a coalescing chain and is never reported.

## Configuration

**Options**: `enabled` (boolean, default `true`); `max_chain` (integer, at least
1, default 3) limits the number of `??` operators in one chain. The threshold is
strict: a chain with exactly `max_chain` operators passes.

Correct — require a longer chain before reporting:

```json
{
  "checkers": {
    "flow.handling": {"max_chain": 4}
  }
}
```

Incorrect — the limit must be positive and `flow.fallback` is not a checker key:

```json
{
  "checkers": {
    "flow.handling": {"max_chain": 0},
    "flow.fallback": {"enabled": false}
  }
}
```

Known limits are deliberate. The checker does not prove that a captured error
should terminate the program, that a fallback changes business meaning, or that
a literal is the wrong default; review the owning contract and its consumers.
A fully qualified catch type such as `java.lang.Exception` or a Python dotted
capture type such as `module.Exception` is not recognized because the spelling
is compared literally, and a computed member reference such
as `promise["catch"]` is not recognized while the optional call
`promise.catch?.(...)` is; both are conservative misses. In Python, the
additional failure-propagation checks are path-insensitive (a recognized
return, `sys.exit` or flag inside a conditional branch in the handler suppresses
the finding without proving every exception path propagates) and purely
syntactic without import, alias or shadow resolution. Conditional returns
(`return 1 if failed else 0`), named constants (`return EXIT_FAILURE`),
parenthesized integer literals, keyword `sys.exit(code=1)`, bare `exit(1)`,
`os._exit(1)` and inverted flags (`ok = False`) are conservative misses.
Failure-flag detection recognizes only literal `True` assignments and performs
no reaching-definitions or cross-thread dataflow analysis (re-assigning the flag
after the `try` before reading it still counts as a read, while reads outside
the nearest enclosing block or inside nested functions, lambdas or classes do
not). Value-read filtering excludes write targets (assignment, augmented
assignment, `for`/comprehension, `with ... as`, `except ... as`, unpacking,
walrus `:=` and `del` targets) and non-value names (attribute names, keyword
argument names, imports, `global`/`nonlocal`, type annotations and `match` case
pattern positions outside guards and case bodies); as a result, `match` value
patterns with attribute navigation such as `case failed.attr:` are not counted
as reads and may conservatively report. Existing `raise SystemExit(0)` and
`raise SystemExit` statements continue to count as re-throws and are not
reported, and the nested-function scope asymmetry between `raise` and the
additional Python propagation forms is retained. Go has no exception
handler and is not covered: an `err` value discarded or logged without
propagation is a different failure shape. Rust likewise has no exception handlers
and models recoverable failures with `Result`, so `Result` handling such as
`unwrap_or`, `ok()` or `let _ = fallible()?` is not classified as swallowing. An
approved next-line directive can
name `flow.swallow` or `flow.fallback` independently; disabling `flow.handling`
disables both diagnostics.
