<!--
For agents: read AGENTS.md, MAINTENANCE.md, and CONTRIBUTING.md first, fill in
every section, and keep each one short. Never remove the AI disclosure: name
your tool and your exact model. Attach Studio UI screenshots whenever Studio UI
changes.
-->

## Summary

<!-- Briefly describe what changed and why. -->

## Review Risk Tier

- [ ] **T0 (Fast Path)**: Docs, config, or release version/metadata changes only — fast-path CI and lightweight verification.
- [ ] **T1 (Standard)**: Routine feature, bug fix, or refactor — parallel L1 CI + R1 review before merge queue.
- [ ] **T2 (High Risk)**: Security, architecture boundaries, host-lock/concurrency, or release/CI pipeline changes — adversarial R1 → R2 review before merge queue.

## Verification

<!-- List the commands you ran (e.g. `mise run test:changed`, `mise run regress:fast`, `mise run test:studio:short`) and note what remains unverified. -->

- [ ] Relevant automated checks pass locally

Tested on:
- [ ] macOS
- [ ] Windows
- [ ] Linux
- [ ] Other: (specify here)

## Studio UI Screenshots

<!-- Required whenever this PR changes Studio UI (layouts, components, themes, copy, or visual states). Include before/after screenshots where helpful, or write "N/A" when Studio UI is unchanged. -->

- [ ] Attached screenshots of all changed Studio UI views/states (or write `N/A` when Studio UI is unchanged)

## Copy (i18n) & Documentation Checklist

> Required for every PR — check each item that applies, or confirm no user-facing copy or docs are affected.

- [ ] **Studio i18n copy**: Every new or changed user-facing string in `studio/` uses `studio/internal/l10n` with matching keys and placeholders in both `en.json` and `zh-Hans.json` (no hardcoded Chinese/English UI literals), and `mise run test:studio` passes.
- [ ] **Copy & terminology**: Checked capitalization (Title Case for short labels/buttons, Sentence case for sentences), canonical terminology in `report/glossary.md`, and concise wording without defensive UI disclaimers.
- [ ] **Documentation**: Checked whether user-facing docs need updates and updated all affected files (or confirmed N/A):
  - [ ] `README.md` & `README.zh-CN.md` — **do not edit in routine internal feature or refactor PRs** (prevents merge conflicts under high PR throughput); update only when user-facing entrypoints, install flows, or platform promises change, or in batched doc sync PRs
  - [ ] `studio/README.md`, `DESIGN.md` & `studio/tests/ui/README.md` (Studio pages, UI/navigation guidelines, settings, i18n, UI workflows)
  - [ ] CLI install scripts & docs (`scripts/install.sh`, `scripts/install.ps1`, `benchmarks/README.md`, `AGENTS.md`, `CONTRIBUTING.md`)
  - [ ] No user-facing copy or documentation changes required for this PR

## AI Disclosure

<!-- Required. Write "None" when no AI was used. -->

- Tool and model: <!-- exact name and version, such as Claude Code with Claude Opus 4.6 (claude-opus-4-6) or Codex CLI with GPT-5.4 -->
- Used for: <!-- such as the code, the tests, the review, this description -->
- [ ] A human read every line of this change and can explain it.
