# Policy sample — domain-oriented starting point

A repository commits its policy at `.pluvy/pluvy.json`, and the gate never
changes it. The policy keeps global file selection separate from checker
options. The sample below covers the settings a new repository decides first —
which files are selected, which objects own which responsibilities, which
dependency directions are forbidden, where behavior must belong to objects,
which modules have a fixed owning location, and which readability limits apply —
organized around business domains rather than technical layers. The
layer-oriented `examples/.pluvy/pluvy.json` in the Pluvy repository is a shorter
minimal syntax illustration whose technical-layer owners are not the recommended
responsibility split, and it is not kept identical to this sample.

```json
{
  "version": 2,
  "include": ["src/*", "tests/*"],
  "exclude": [],
  "checkers": {
    "type.broad": {
      "encoding": {
        "encoders": ["orjson.dumps"],
        "decoders": ["orjson.loads"],
        "outputs": [
          {"call": "transport.publish", "arguments": [1], "keywords": ["body"]}
        ]
      }
    },
    "function_size": {
      "lines": 40,
      "statements": 40,
      "complexity": 8,
      "nesting": 2,
      "parameters": 4
    },
    "architecture.owner": {
      "owners": [
        {
          "name": "order aggregate",
          "paths": ["src/ordering/order.py", "src/ordering/order_state.py"]
        },
        {"name": "order pricing policy", "paths": ["src/ordering/pricing/*"]},
        {
          "name": "invoice settlement",
          "paths": ["src/billing/invoice.py", "src/billing/settlement.py"]
        },
        {"name": "payment provider adapters", "paths": ["src/billing/providers/*"]},
        {"name": "checkout application service", "paths": ["src/checkout/checkout.py"]},
        {"name": "checkout composition root", "paths": ["src/checkout/main.py"]},
        {"name": "verification", "paths": ["tests/*"]}
      ]
    },
    "architecture.import": {
      "boundaries": [
        {
          "name": "ordering does not depend on billing or checkout",
          "sources": ["src/ordering/*"],
          "forbidden_imports": [
            "billing",
            "billing.*",
            "src.billing",
            "src.billing.*",
            "src/billing/*",
            "checkout",
            "checkout.*",
            "src.checkout",
            "src.checkout.*",
            "src/checkout/*"
          ]
        },
        {
          "name": "domain and application code do not import provider adapters",
          "sources": [
            "src/ordering/*",
            "src/checkout/checkout.py",
            "src/billing/invoice.py",
            "src/billing/settlement.py"
          ],
          "forbidden_imports": [
            "billing.providers",
            "billing.providers.*",
            "providers",
            "providers.*",
            "src.billing.providers",
            "src.billing.providers.*",
            "src/billing/providers/*"
          ]
        },
        {
          "name": "billing core does not depend on checkout",
          "sources": ["src/billing/invoice.py", "src/billing/settlement.py"],
          "forbidden_imports": [
            "checkout",
            "checkout.*",
            "src.checkout",
            "src.checkout.*",
            "src/checkout/*"
          ]
        }
      ]
    },
    "architecture.object_model": {
      "paths": ["src/ordering/*", "src/billing/*", "src/checkout/*"],
      "exclude": ["src/checkout/main.py"]
    },
    "architecture.structure": {
      "placements": [
        {
          "name": "domain rule modules must live in one of the ordering or billing domain packages",
          "paths": ["src/*_rules.py", "src/*/rules.py"],
          "allowed_paths": ["src/ordering/*", "src/billing/*"]
        },
        {
          "name": "payment modules stay in the provider package",
          "paths": ["src/*_payment*.py"],
          "allowed_paths": ["src/billing/providers/*"]
        }
      ]
    }
  }
}
```

Every entry below is a policy decision that a threshold, exclude, owner,
boundary, placement or object-model path change reopens for a separate full
audit and review:

- `include` and `exclude` are repository-relative glob patterns over the audited
  tree. An empty `exclude` list is valid; a pattern silently removed here changes
  what the gate reads.
- `checkers["architecture.owner"].owners` gives each name a set of paths, and a
  selected file must match exactly one owner. Split owners by business domain and
  core object — here the order aggregate, its pricing policy, invoice settlement,
  the provider adapters, the checkout application service, the checkout
  composition root and the test suite — instead of one owner per top-level
  technical directory. A `src/*` owner for production code, or one owner for all
  of `src/`, hides the responsibility boundaries this check exists to expose.
  Tests may stay one `verification` owner. Add entries as the repository's own
  modules appear, so no selected file is left unmatched.
- `checkers["architecture.import"].boundaries` names one forbidden dependency
  direction: `sources` match the importing files and `forbidden_imports` lists
  both module prefixes and path forms of the dependency. Domain objects must not
  import application services or adapter implementations; the composition
  boundary owns the one allowed direction, so `src/checkout/main.py` may import
  the provider adapters while the billing core must not import checkout.
  Ownership does not grant a dependency permission, and all matching boundaries
  apply. See [`architecture.import`](checkers/architecture.import.md) for the
  selector forms each language accepts.
- `checkers["architecture.object_model"]` checks files matching `paths` that do
  not match `exclude`. `paths` lists the core domain, service and extension
  implementation paths where behavior must belong to an object, and `exclude`
  narrows the same check; both are repository-root-relative and reuse the global
  path matching. An empty `paths` list provides no facts to enforce, so leaving
  it unset silently passes the check, while an empty `exclude` list narrows
  nothing. `exclude` affects only this checker. Here the checkout composition
  root stays procedural. See
  [`architecture.object_model`](checkers/architecture.object_model.md).
- `checkers["architecture.structure"].placements` states where a matched module
  type must live: a file matching `paths` must also match one of its
  `allowed_paths`. The check confirms the location only and cannot infer which
  domain a module belongs to, so this placement says domain rule modules must live
  in one of the ordering or billing domain packages; each placement is enforced
  independently and the gate never moves files. See
  [`architecture.structure`](checkers/architecture.structure.md).
- `checkers["function_size"]` holds the five readability thresholds — physical
  lines, statements, complexity, control nesting and parameters — whose defaults
  are 50, 50, 10, 3 and 5. The values above are a deliberately stricter budget,
  not a requirement.
- `checkers["type.broad"].encoding` extends built-in recognition with exact
  encoder and decoder API identities plus declared output calls. The declared
  output here is an external transport identity outside the object-model paths,
  so the example never asks for a public procedural function inside a domain
  package. It never exempts broad annotations or incoming library results. See
  [`type.broad`](checkers/type.broad.md).

Name directories after the business domain or capability they hold, and modules
after the concept, contract or core object they own. A reader should be able to
tell from the directory tree where behavior belongs. Avoid technical catch-all
buckets and vague role names such as `utils`, `helpers`, `common`, `misc`,
`manager`, `handler`, `processor`, `service`, `base`, `core`, `types` and
`models`, and keep task, group, phase and version identifiers out of lasting
directory and file names. Test modules follow the module or behavior they
verify.
