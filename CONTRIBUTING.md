# Contributing

Follow the guide for the area you are changing:

- Go core & CLI (`cmd/`, `internal/`): pure Go (`CGO_ENABLED=0`, root module `inferyard`); see [AGENTS.md](AGENTS.md) and [tools/README.md](tools/README.md).
- Studio (`studio/`): [README and checks](studio/README.md), [UI design guidelines](DESIGN.md).
- Task sets (`benchmarks/`): [Task sets guide](benchmarks/README.md).

Shared repository rules are in [AGENTS.md](AGENTS.md).

## Copy (i18n) & Documentation Update Workflow

Every PR must check whether user-facing copy or documentation needs to be updated before opening or merging. Use the checklist in [.github/PULL_REQUEST_TEMPLATE.md](.github/PULL_REQUEST_TEMPLATE.md) together with the trigger map below.

### 1. Studio Copy (i18n) & Terminology Rules

- Follow the repository-wide bilingual terminology standard in [report/glossary.md](report/glossary.md) across Studio locales, CLI output, documentation, and benchmark reports. Do not invent competing synonyms or use colloquial hardware/LLM slang.
- Never hardcode user-facing Chinese or English strings in `studio/` production Go files (`studio/*.go`, `studio/internal/{core,design,desktop,evidence,inferyard,mcp,pages,remote}/*.go`).
- Add or update keys in the matching domain pair under `studio/internal/l10n/locales/<domain>/{en,zh-Hans}.json` (`common`, `core`, `core_catalog`, `core_update`, `dashboard`, `device`, `downloads`, `engines`, `errors`, `errors_engines`, `models`, `nodes`, `notifications`, `preview`, `reports`, `services`, `services_recent`, `settings`, `share_card`, `speed`, `sweep`).
- Follow Studio's copy conventions:
  - **Title Case** for short UI labels (buttons, nav items, tabs, card headings, table headers, badges); **Sentence case** for full sentences, descriptions, tooltips, errors, and notifications.
  - Keep copy concise and direct—do not add defensive disclaimers to the UI.
  - Keep `en.json` and `zh-Hans.json` in 100% key and `{placeholder}` parity, and resolve strings dynamically via `tr(c, ...)` / `trf(c, ...)` (in UI frames) or `l10n.TR(...)` / `l10n.TRf(...)` (outside UI frames) so live language switching works without restarting.
- Run `mise run test:studio:all`. Automated tests in `studio/internal/l10n/l10n_test.go` enforce key/placeholder parity, valid ICU MessageFormat, zero CJK/fullwidth characters in `en.json`, and zero hardcoded CJK strings in `studio/` production Go files.

### 2. Documentation Trigger Map

Check and update the corresponding docs whenever a PR changes user-visible behavior:

| Change Area | Docs to Check & Update |
| --- | --- |
| New/changed headline features, supported platforms, or user quick-start flow | `README.md` and `README.zh-CN.md` (keep EN & ZH-CN in sync) |
| Studio pages, UI/navigation conventions, settings, i18n, themes, tray, updates, downloads, or `mise` Studio tasks | `studio/README.md`, `DESIGN.md` (when UI/navigation conventions change), and `README.md` / `README.zh-CN.md` if user-facing |
| Studio native macOS UI E2E workflows or launch flags | `studio/tests/ui/README.md` |
| CLI commands, flags, install scripts, or task set presets | `README.md`, `README.zh-CN.md`, `scripts/install.sh`, `scripts/install.ps1`, and `benchmarks/README.md` |
| External JSON schemas (`schemas/*.schema.json`: `bundle`, `config_input`, `context_speed_result`, `engine_check`, `manifest`, `matrix_plan`, `matrix_summary`, `model_catalog`, `serve_plan`, `studio_report`) | Edit `schemas/*.schema.json` directly, run `mise run schemas` (`go run ./cmd/export-schemas --check`), and check affected docs |
| Tooling, `mise.toml` tasks, or release process | `tools/README.md`, `CONTRIBUTING.md`, `AGENTS.md` |

### 3. Pre-PR Verification Steps

1. Run the L0 targeted gate while iterating (`mise run test:changed`), or the L1 PR-equivalent gate before opening a PR (`mise run regress:fast`, covering `check:fast` plus `test:tools`). Use `mise run test:integration` (L2) for full non-`-short` Go tests, `mise run test:e2e` (L3) for Studio real-CLI E2E plus Go `-race`, or `mise run regress:local` for cross-stack verification. Heavy real-hardware suites live under `mise run regress:hardware -- --list` (L4), and PRs needing full `-race`/cross-compile/Windows matrix coverage can add the `ci:full` label (full matrices also run on pushes to `main`, daily in [nightly.yml](.github/workflows/nightly.yml), and on releases in [release.yml](.github/workflows/release.yml)).
2. Verify that any updated Studio UI labels match the exact text in `en.json` (for English docs) and `zh-Hans.json` (for Chinese docs).
3. Verify that all relative links and anchors in edited Markdown files resolve to existing files.
4. Complete the **Copy (i18n) & Documentation Checklist** in the PR description before requesting review or merging.
