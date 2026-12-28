# `type.assertion`

[Back to the checker index](../checkers.md)

Reports unchecked type assertions and casts.

**Severity**: error.

**Languages**: Python, Java, TypeScript, TSX and Rust; Go and JavaScript do not
register this diagnostic.

Each language exposes a different set of forms:

| Language | Forms |
| --- | --- |
| TypeScript | `as` assertions except `as const`, non-null assertions, and angle-bracket assertions written `<T>value`, such as `<number>value`. |
| TSX | `as` assertions except `as const`, and non-null assertions. The angle-bracket form is JSX syntax in TSX files, so it is not recognized there and produces no `type.assertion` finding. |
| Java | reference casts such as `(String) value`; primitive numeric and boolean casts are permitted. |

#### Python

calls to `typing.cast` and `typing_extensions.cast`, and calls to
`typing.no_type_check`. The decorator form is classified separately: a
`@no_type_check` or `@no_type_check_decorator` marker produces
`type.suppression` and no `type.assertion` finding, because it is not a call.
A `typing.no_type_check(...)` call reports both `type.assertion` for the call
and `type.suppression` for the marker reference.
Import aliases for `cast` and the call form of `no_type_check` resolve in the
scope visible at the call site. Class-body imports are visible to definition-site
expressions such as method signatures, defaults and decorators, but not to method
bodies or nested class bodies, and `global` / `nonlocal` redirection, conditional
execution and control-flow-sensitive import order are not tracked.

#### Rust

`as` casts whose target is a pointer type (`value as *const u8`,
`value as *mut T`), and call sites of `std::mem::transmute`,
`std::mem::transmute_copy` and their `core::mem` spellings, including turbofish
forms and explicit `use std::mem::transmute` bindings. Primitive `as` conversions
(`n as usize`, `n as f64`), a locally declared function that happens to be named
`transmute`, and referencing `transmute::<u32, f32>` without calling it are not
reported. Type checking does not descend into macro bodies, so casts or
`transmute` calls written inside a macro invocation (such as
`vec![v as *const u8]`) are not reported. Parenthesized `transmute` calls (`(std::mem::transmute)(x)`) are not matched by
the `transmute` callee check (which requires a direct identifier or path in the
callee slot without unwrapping parentheses), and value alias chains exceeding
the 64-step path-spelling budget (counting each syntax unwrap and each alias
hop) yield no resolved path spelling, so neither is reported.

## Configuration

**Options**: None beyond `enabled` (boolean, default `true`).

Correct:

```json
{
  "checkers": {
    "type.assertion": {"enabled": false}
  }
}
```

Incorrect — unknown option:

```json
{
  "checkers": {
    "type.assertion": {"allow_as_const": false}
  }
}
```

`as const` is always allowed and needs no configuration.
