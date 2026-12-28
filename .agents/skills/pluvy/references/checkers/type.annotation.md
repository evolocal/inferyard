# `type.annotation`

[Back to the checker index](../checkers.md)

Reports broad or bare Python annotations and invalid forward annotations.

**Severity**: error.

**Languages**: Python only.

Broad markers are `Any`, `object`, `JsonValue` and `BaseModel`. Bare built-in and
typing generics are reported, including `list`, `dict`, `set`, `tuple`,
`frozenset`, `List`, `Dict`, `Set`, `Tuple`, `Mapping`, `MutableMapping`,
`Sequence`, `Iterable`, `Iterator` and `Callable` without parameters. `Callable`
with an ellipsis parameter list is reported as well. `Literal[...]` contents are
not flagged, and `Annotated[T, ...]` checks only its payload type `T`.
Standard-library `ast` node class names (`ast.List`, `from ast import List`
and their aliases) are not reported as bare generics. A forward
annotation given as a string is reported when it does not parse as a single valid
annotation expression. A `typing.Any` reference also reports `type.broad`, so one
annotation can produce a finding from each checker.
Import aliases resolve in the module or enclosing function scope visible at the
reference site, and function signatures resolve in the outer scope where the
function is defined; nested markers anchor their own nodes and forward-string
contents anchor the source string expression. Class-body imports are visible to
definition-site expressions such as method signatures, defaults and decorators,
but not to method bodies or nested class bodies, and `global` / `nonlocal`
redirection, conditional execution and control-flow-sensitive import order are
not tracked.

**Options**: None beyond `enabled` (boolean, default `true`).

Correct — the checker keeps its defaults and no option is needed:

```json
{
  "checkers": {}
}
```

Incorrect — `type.annotation` has no additional options:

```json
{
  "checkers": {
    "type.annotation": {"strict": true}
  }
}
```
