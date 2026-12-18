# `architecture.dispatch`

[Back to the checker index](../checkers.md)

Reports identity dispatch: comparisons of the configured selector names with
literal identities or uppercase member constants, and `match`/`switch`
statements on those selectors. The default selectors are `language` and
`rule_id`.

**Severity**: error.

**Languages**: every analyzer, using each language's own comparison and switch
syntax. Per-language differences:

| Language | Difference |
| --- | --- |
| Java | additionally recognizes `switch` expressions and `equals` comparisons on those selectors, with enum constants. |
| Rust | additionally recognizes `match` expressions whose scrutinee is a configured selector (default `language`/`rule_id`, including `self.language`), and treats enum-variant members spelled `Lang::RUST` as identities alongside string literals. |

Except in Rust, a compared operand or a match/switch subject is identified by
the text after its last `.`, compared exactly and case-sensitively with each
configured selector, and a parenthesized operand is unwrapped with the same
rule: `source.language` matches the selector `language`, while `source.Language`
and `source.language_name` do not. Rust matches the text after its last `::` or
`.`, and a parenthesized operand stays as written.

Comparing two runtime identities for compatibility is allowed. The check cannot
detect every alias or indirect dispatch, so cohesion and interface conformance
remain review obligations.

## Configuration

**Options**: `enabled` (boolean, default `true`); `selectors` (list of
identifiers, default `["language", "rule_id"]`).

An explicit `selectors` list replaces the default list; entries are not appended
to it. Configure `["language", "rule_id", "provider"]` to keep the defaults and
add `provider`, and configure `["provider"]` to report only `provider`
comparisons. The list must contain at least one entry, and every entry must be a
non-empty identifier matching `^[A-Za-z_$][A-Za-z0-9_$]*$`; empty lists, empty
strings, dotted paths such as `source.language` and wildcards such as `lang*`
are rejected when the policy loads.

Correct — keep the defaults and add a project selector:

```json
{
  "checkers": {
    "architecture.dispatch": {"selectors": ["language", "rule_id", "provider"]}
  }
}
```

Correct — report only the project selector; `language` and `rule_id` comparisons
are no longer findings:

```json
{
  "checkers": {
    "architecture.dispatch": {"selectors": ["provider"]}
  }
}
```

Incorrect — a selector is a bare identity, not an operand path:

```json
{
  "checkers": {
    "architecture.dispatch": {"selectors": ["source.language"]}
  }
}
```
