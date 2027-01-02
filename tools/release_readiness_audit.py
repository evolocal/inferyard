#!/usr/bin/env python3
"""Shift-left static & cross-file readiness audit for InferYard releases and macOS UI acceptance."""

from __future__ import annotations

import argparse
import json
import re
import sys
from dataclasses import dataclass
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
MIN_UPGRADE_TIMEOUT_MARGIN = 1.5
MIN_REVEAL_SCROLL_STEPS = 20
MIN_REPORT_FILTER_TIMEOUT = 25.0
_FORBIDDEN_RELEASE_RUNNER_TOKENS = (
    "macos-gui",
    "release-offscreen",
    "[self-hosted, Linux, X64]",
    "[self-hosted, Windows, X64]",
)


@dataclass(frozen=True)
class AuditFinding:
    check: str
    message: str


def _extract_yaml_section(text: str, header: str, indent: int) -> str:
    prefix = " " * indent
    marker = f"\n{prefix}{header}:\n"
    idx = text.find(marker)
    if idx == -1 and text.startswith(f"{prefix}{header}:\n"):
        idx = 0
        body_start = len(f"{prefix}{header}:\n")
    elif idx == -1:
        return ""
    else:
        body_start = idx + len(marker)
    rest = text[body_start:]
    nxt = re.search(rf"\n{' ' * indent}[A-Za-z0-9_-]+:\n", rest)
    return rest if nxt is None else rest[: nxt.start()]


def _parse_dispatch_inputs(release_yml: str) -> set[str]:
    on_block = _extract_yaml_section(release_yml, "workflow_dispatch", 2)
    inputs_block = _extract_yaml_section(on_block, "inputs", 4)
    return set(re.findall(r"^      ([a-zA-Z0-9_-]+):\s*$", inputs_block, re.MULTILINE))


def check_engines_upgrade_timeout_budget(root: Path) -> list[AuditFinding]:
    findings: list[AuditFinding] = []
    verified = json.loads((root / "engines/verified.json").read_text(encoding="utf-8"))
    swift = (root / "studio/tests/ui/EnginesRealUITests.swift").read_text(encoding="utf-8")

    swift_timeouts: dict[str, float] = {}
    for m in re.finditer(
        r'\("([a-z0-9-]+)"\s*,\s*"[^"]*"\s*,\s*"[^"]*"\s*,\s*[^,]+,\s*(\d+(?:\.\d+)?)\s*,',
        swift,
    ):
        swift_timeouts[m.group(1)] = float(m.group(2))

    if not swift_timeouts:
        return [AuditFinding("engines-upgrade-timeout-budget", "could not parse upgradeTimeout table from studio/tests/ui/EnginesRealUITests.swift")]

    engines = verified.get("engines") or {}
    for family, timeout_s in sorted(swift_timeouts.items()):
        entry = engines.get(family)
        if not isinstance(entry, dict):
            continue
        max_elapsed = 0.0
        for rel in entry.get("releases") or []:
            if not isinstance(rel, dict):
                continue
            ver = rel.get("verification")
            if isinstance(ver, dict):
                for att in ver.get("attestations") or []:
                    if isinstance(att, dict) and att.get("target") == "darwin/arm64" and isinstance(att.get("elapsed_s"), (int, float)):
                        max_elapsed = max(max_elapsed, float(att["elapsed_s"]))
        if max_elapsed > 0:
            required = max(300.0, round(max_elapsed * MIN_UPGRADE_TIMEOUT_MARGIN, 1))
            if timeout_s < required:
                findings.append(
                    AuditFinding(
                        "engines-upgrade-timeout-budget",
                        f"{family}: EnginesRealUITests upgradeTimeout={timeout_s:.0f}s < required {required:.1f}s "
                        f"({MIN_UPGRADE_TIMEOUT_MARGIN}x darwin/arm64 verified.json elapsed_s={max_elapsed:.3f}s)",
                    )
                )
    return findings


def check_engines_uv_cache_and_path_forwarding(root: Path) -> list[AuditFinding]:
    findings: list[AuditFinding] = []
    run_engines = (root / "studio/tests/ui/run_engines.py").read_text(encoding="utf-8")
    swift = (root / "studio/tests/ui/EnginesRealUITests.swift").read_text(encoding="utf-8")

    if "TEST_RUNNER_UV_CACHE_DIR" not in run_engines:
        findings.append(
            AuditFinding(
                "engines-uv-cache-and-path-forwarding",
                "studio/tests/ui/run_engines.py does not pass TEST_RUNNER_UV_CACHE_DIR to xcodebuild; "
                "isolated HOME forces cold uv wheel downloads on every run",
            )
        )
    if "TEST_RUNNER_INFERYARD_ENGINES_UI_PATH" not in run_engines:
        findings.append(
            AuditFinding(
                "engines-uv-cache-and-path-forwarding",
                "studio/tests/ui/run_engines.py does not pass host PATH via TEST_RUNNER_INFERYARD_ENGINES_UI_PATH "
                "so Studio can locate host mise/uv binaries under isolated HOME",
            )
        )

    extra_m = re.search(r"extraEnvKeys:\s*\[([^\]]*)\]", swift, re.DOTALL)
    extra_keys = set(re.findall(r'"([^"]+)"', extra_m.group(1))) if extra_m else set()
    if "UV_CACHE_DIR" not in extra_keys:
        findings.append(
            AuditFinding(
                "engines-uv-cache-and-path-forwarding",
                'studio/tests/ui/EnginesRealUITests.swift extraEnvKeys missing "UV_CACHE_DIR"',
            )
        )
    if "INFERYARD_ENGINES_UI_PATH" not in swift:
        findings.append(
            AuditFinding(
                "engines-uv-cache-and-path-forwarding",
                'studio/tests/ui/EnginesRealUITests.swift does not forward "INFERYARD_ENGINES_UI_PATH" into app PATH',
            )
        )
    return findings


def check_full_surface_scroll_and_poll_budget(root: Path) -> list[AuditFinding]:
    findings: list[AuditFinding] = []
    base_swift = (root / "studio/tests/ui/StudioUITestCase.swift").read_text(encoding="utf-8")
    sec_swift = (root / "studio/tests/ui/FullSurfaceUITests+SecondaryFlows.swift").read_text(encoding="utf-8")

    reveal_m = re.search(r"func revealIfNeeded\b(.*?)\n    private func scrollContainerSafely", base_swift, re.DOTALL)
    if not reveal_m:
        findings.append(AuditFinding("full-surface-scroll-and-poll-budget", "could not locate revealIfNeeded in StudioUITestCase.swift"))
    else:
        loop_m = re.search(r"for\s+_\s+in\s+0\.\.<(\d+)", reveal_m.group(1))
        steps = int(loop_m.group(1)) if loop_m else 0
        if steps < MIN_REVEAL_SCROLL_STEPS:
            findings.append(
                AuditFinding(
                    "full-surface-scroll-and-poll-budget",
                    f"StudioUITestCase.revealIfNeeded scroll iteration cap is {steps} (< {MIN_REVEAL_SCROLL_STEPS}); "
                    "deep report pages drop back to outer scroll scan and burn timeout budget",
                )
            )

    wait_m = re.search(r"func waitForHittableStable\b(.*?)\n    func waitForElementFrameToSettle", base_swift, re.DOTALL)
    if not wait_m:
        findings.append(AuditFinding("full-surface-scroll-and-poll-budget", "could not locate waitForHittableStable in StudioUITestCase.swift"))
    else:
        wait_body = wait_m.group(1)
        if re.search(r"wait\([^\n]*\)\s*\{\s*\n\s*if\s+self\.dismissSystemLocalNetworkPromptIfPresent\(\)", wait_body):
            findings.append(
                AuditFinding(
                    "full-surface-scroll-and-poll-budget",
                    "StudioUITestCase.waitForHittableStable polls dismissSystemLocalNetworkPromptIfPresent() "
                    "unthrottled on every 50ms frame-stability iteration (~0.17s/poll IPC overhead)",
                )
            )

    seg_m = re.search(r'selectSegment\("通过"\s*,\s*reveal:\s*true\s*,\s*timeout:\s*(\d+(?:\.\d+)?)', sec_swift)
    if not seg_m:
        findings.append(AuditFinding("full-surface-scroll-and-poll-budget", 'could not locate selectSegment("通过", reveal: true, timeout: ...) in FullSurfaceUITests+SecondaryFlows.swift'))
    else:
        seg_timeout = float(seg_m.group(1))
        if seg_timeout < MIN_REPORT_FILTER_TIMEOUT:
            findings.append(
                AuditFinding(
                    "full-surface-scroll-and-poll-budget",
                    f'FullSurfaceUITests+SecondaryFlows.swift selectSegment("通过", reveal: true, timeout: {seg_timeout:g}) '
                    f"< required {MIN_REPORT_FILTER_TIMEOUT:g}s for deep report scrolling",
                )
            )
    return findings


def check_release_decoupled_from_self_hosted_acceptance(root: Path) -> list[AuditFinding]:
    findings: list[AuditFinding] = []
    release_yml = (root / ".github/workflows/release.yml").read_text(encoding="utf-8")
    inputs = _parse_dispatch_inputs(release_yml)

    if _extract_yaml_section(release_yml, "device-acceptance", 2):
        findings.append(
            AuditFinding(
                "release-decoupled-from-self-hosted-acceptance",
                ".github/workflows/release.yml must not define a device-acceptance job; "
                "physical device UI acceptance belongs solely in hardware-train.yml so offline nodes never stall releases",
            )
        )
    if "run_device_acceptance" in inputs:
        findings.append(
            AuditFinding(
                "release-decoupled-from-self-hosted-acceptance",
                ".github/workflows/release.yml must not expose run_device_acceptance input",
            )
        )
    for token in _FORBIDDEN_RELEASE_RUNNER_TOKENS:
        if token in release_yml:
            findings.append(
                AuditFinding(
                    "release-decoupled-from-self-hosted-acceptance",
                    f".github/workflows/release.yml hardcodes self-hosted acceptance runner token {token!r} without hosted fallback",
                )
            )

    rap_path = root / "tools/release_acceptance_platform.py"
    action_path = root / ".github/actions/macos-xcuitest/action.yml"
    if rap_path.is_file() and action_path.is_file():
        rap_py = rap_path.read_text(encoding="utf-8")
        action_yml = action_path.read_text(encoding="utf-8")
        if "--diagnostics-dir" not in rap_py:
            findings.append(
                AuditFinding(
                    "release-decoupled-from-self-hosted-acceptance",
                    "tools/release_acceptance_platform.py missing --diagnostics-dir to preserve Results.xcresult on failure",
                )
            )
        if ".cache/inferyard-ci" in action_yml:
            for expected in (".cache/inferyard-ci", "ui-derived-data", "engines-ui-cache"):
                if expected not in rap_py:
                    findings.append(
                        AuditFinding(
                            "release-decoupled-from-self-hosted-acceptance",
                            f"tools/release_acceptance_platform.py default macOS cache does not share {expected!r} with .github/actions/macos-xcuitest/action.yml",
                        )
                    )
    return findings


def check_release_promotion_draft_cleanup_and_cli_parity(root: Path) -> list[AuditFinding]:
    findings: list[AuditFinding] = []
    release_yml = (root / ".github/workflows/release.yml").read_text(encoding="utf-8")
    release_py = (root / "tools/release.py").read_text(encoding="utf-8")
    inputs = _parse_dispatch_inputs(release_yml)

    if "promote_from_run_id" not in inputs:
        findings.append(
            AuditFinding(
                "release-promotion-draft-cleanup-and-cli-parity",
                ".github/workflows/release.yml missing workflow_dispatch input promote_from_run_id for zero-rebuild promotion of verified draft runs",
            )
        )
    else:
        studio_block = _extract_yaml_section(release_yml, "studio", 2)
        publish_block = _extract_yaml_section(release_yml, "publish", 2)
        if "promote_from_run_id" not in studio_block:
            findings.append(
                AuditFinding(
                    "release-promotion-draft-cleanup-and-cli-parity",
                    ".github/workflows/release.yml studio job must skip rebuilds when promote_from_run_id is set",
                )
            )
        if "run-id:" not in publish_block or "verify-promoted-run" not in publish_block:
            findings.append(
                AuditFinding(
                    "release-promotion-draft-cleanup-and-cli-parity",
                    ".github/workflows/release.yml publish job must download artifacts by run-id and run verify-promoted-run when promoting",
                )
            )

    publish_block = _extract_yaml_section(release_yml, "publish", 2)
    if "cleanup-stale-draft" not in publish_block:
        findings.append(
            AuditFinding(
                "release-promotion-draft-cleanup-and-cli-parity",
                ".github/workflows/release.yml publish job must clean up stale same-tag draft releases before gh release create",
            )
        )

    dispatch_m = re.search(r"def _dispatch_workflow\b(.*?)\ndef run_release\b", release_py, re.DOTALL)
    dispatch_body = dispatch_m.group(1) if dispatch_m else ""
    cli_inputs = set(re.findall(r'f"([a-zA-Z0-9_-]+)=', dispatch_body))
    missing_cli = sorted(inputs - cli_inputs)
    extra_cli = sorted(cli_inputs - inputs)
    if missing_cli:
        findings.append(
            AuditFinding(
                "release-promotion-draft-cleanup-and-cli-parity",
                f"tools/release.py _dispatch_workflow missing release.yml workflow_dispatch inputs: {', '.join(missing_cli)}",
            )
        )
    if extra_cli:
        findings.append(
            AuditFinding(
                "release-promotion-draft-cleanup-and-cli-parity",
                f"tools/release.py _dispatch_workflow passes retired/unknown release.yml inputs: {', '.join(extra_cli)}",
            )
        )
    return findings


def check_ci_left_shift_wiring(root: Path) -> list[AuditFinding]:
    findings: list[AuditFinding] = []
    studio_check = (root / ".github/workflows/studio-check.yml").read_text(encoding="utf-8")
    fast_block = _extract_yaml_section(studio_check, "fast-path", 2)
    if not fast_block:
        return [
            AuditFinding(
                "ci-left-shift-wiring",
                ".github/workflows/studio-check.yml missing fast-path job",
            )
        ]
    steps = re.split(r"(?m)^      - name: ", fast_block)[1:]
    for fast_name in ("release_version_only", "engines_verified_only"):
        matched = [s for s in steps if f"fast_path == '{fast_name}'" in s and "tools/release_readiness_audit.py" in s]
        if not matched:
            findings.append(
                AuditFinding(
                    "ci-left-shift-wiring",
                    f".github/workflows/studio-check.yml fast-path '{fast_name}' step does not invoke tools/release_readiness_audit.py",
                )
            )
    return findings


ALL_CHECKS = (
    check_engines_upgrade_timeout_budget,
    check_engines_uv_cache_and_path_forwarding,
    check_full_surface_scroll_and_poll_budget,
    check_release_decoupled_from_self_hosted_acceptance,
    check_release_promotion_draft_cleanup_and_cli_parity,
    check_ci_left_shift_wiring,
)


def audit_repo(root: Path = ROOT) -> list[AuditFinding]:
    findings: list[AuditFinding] = []
    for fn in ALL_CHECKS:
        findings.extend(fn(root))
    return findings


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", type=Path, default=ROOT)
    parser.add_argument("--json", action="store_true", dest="as_json")
    args = parser.parse_args(argv)
    findings = audit_repo(args.root.resolve())
    if args.as_json:
        print(json.dumps({"ok": not findings, "findings": [f.__dict__ for f in findings]}, indent=2, ensure_ascii=False))
    elif findings:
        print(f"Release readiness audit FAILED ({len(findings)} finding(s)):", file=sys.stderr)
        for item in findings:
            print(f"  [{item.check}] {item.message}", file=sys.stderr)
    else:
        print(f"Release readiness audit OK ({len(ALL_CHECKS)} checks passed).")
    return 1 if findings else 0


if __name__ == "__main__":
    raise SystemExit(main())
