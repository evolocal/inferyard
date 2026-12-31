# Contributing

All contributions follow the Century Standard defined in [MAINTENANCE.md](MAINTENANCE.md) and shared repository rules in [AGENTS.md](AGENTS.md).

## Source of Truth

- Behavior, contracts, task entrypoints, and system topology live in code, JSON Schemas, [mise.toml](mise.toml), [topology/topology.json](topology/topology.json), and automated tests rather than duplicated prose.
- Studio desktop UX philosophy lives in [DESIGN.md](DESIGN.md); canonical bilingual domain terminology lives in [report/glossary.md](report/glossary.md).

## Copy, Localization, and Documentation

- Follow [report/glossary.md](report/glossary.md) across Studio localization catalogs, CLI output, documentation, and benchmark reports without inventing competing synonyms.
- Keep Studio user-facing copy in its bilingual localization catalogs with full English and Simplified Chinese key and placeholder parity—never hardcode user-facing strings in production code.
- Use Title Case for short UI labels (buttons, navigation items, tabs, headings, badges) and Sentence case for full sentences, descriptions, tooltips, errors, and notifications. Keep wording direct and free of defensive disclaimers.
- Update user-facing guides ([README.md](README.md), [README.zh-CN.md](README.zh-CN.md), [studio/README.md](studio/README.md)) only when user-visible behavior changes, keeping English and Chinese entrypoints synchronized and all relative Markdown links valid.

## AI-Assisted Contributions

- AI-assisted contributions are welcome when disclosed transparently. Keep the `AI Disclosure` section in [.github/PULL_REQUEST_TEMPLATE.md](.github/PULL_REQUEST_TEMPLATE.md), name the exact tool and model version, state what AI was used for, or write `None` when no AI was used.
- Before modifying code or docs, coding agents must read [AGENTS.md](AGENTS.md) and [MAINTENANCE.md](MAINTENANCE.md), follow all repository invariants, and never remove or dilute the PR disclosure template.
- A human contributor must read every changed line, run real local verification, and be able to explain and maintain the change. Unreviewed or unverified AI-generated pull requests may be closed without review.
- Report only commands, environments, and platforms actually tested; never fabricate test outcomes, benchmark numbers, or verification checkboxes.

## Verification and Review

- Develop on a dedicated branch and run the repository verification tasks defined in [mise.toml](mise.toml) before opening a pull request.
- Any pull request that changes Studio UI must attach screenshots showing the affected views and states in the pull request description.
- Complete the checklist in [.github/PULL_REQUEST_TEMPLATE.md](.github/PULL_REQUEST_TEMPLATE.md) before requesting review or merge.
