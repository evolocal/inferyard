"""Fail-closed promotion gate and PR manifest verifier for engines/verified.json."""

from __future__ import annotations

import argparse
import json
import subprocess
import sys
from collections.abc import Sequence
from dataclasses import dataclass, replace
from datetime import UTC, datetime, timedelta
from pathlib import Path

if __package__ in (None, ""):
    sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
    from engine_gate._util import DEFAULT_MANIFEST_PATH, REPO_ROOT
    from engine_gate.manifest import find_builds_for_target, load_catalog, parse_catalog
    from engine_gate.models import (
        REQUIRED_STAGES,
        STATUS_PASS,
        Attestation,
        EngineFamilySpec,
        JsonData,
        ReleaseSpec,
        VerificationSpec,
        VerifiedCatalog,
        parse_utc,
    )
else:
    from ._util import DEFAULT_MANIFEST_PATH, REPO_ROOT
    from .manifest import find_builds_for_target, load_catalog, parse_catalog
    from .models import (
        REQUIRED_STAGES,
        STATUS_PASS,
        Attestation,
        EngineFamilySpec,
        JsonData,
        ReleaseSpec,
        VerificationSpec,
        VerifiedCatalog,
        parse_utc,
    )

_MAX_FUTURE_SKEW = timedelta(minutes=10)


def _sanitize_public_runner(att: Attestation) -> Attestation:
    raw = att.runner.strip()
    if raw and (raw.isdigit() or raw.startswith(("gha-", "ci-", "local-", "test-", "github-"))):
        return att
    suffix = f"{att.os}-{att.arch}" if att.os and att.arch else att.target.replace("/", "-").replace(":", "-")
    return replace(att, runner=f"local-{suffix}" if suffix else "local")


@dataclass(frozen=True)
class PromotedTrack:
    track: str
    family: str
    old_version: str
    new_version: str
    attestations: tuple[Attestation, ...]


@dataclass(frozen=True)
class BlockedTrack:
    track: str
    family: str
    old_version: str
    candidate_version: str
    reasons: tuple[str, ...]


@dataclass(frozen=True)
class PromotionReport:
    merged_catalog: VerifiedCatalog
    promoted: tuple[PromotedTrack, ...]
    blocked: tuple[BlockedTrack, ...]
    unchanged: tuple[str, ...]


def _release_content_signature(catalog: VerifiedCatalog, rel: ReleaseSpec) -> dict[str, JsonData]:
    doc = rel.to_dict()
    doc.pop("verification", None)
    refs = sorted({ref for b in rel.builds for ref in b.runtime_refs})
    if refs:
        doc["_shared_runtimes"] = {
            ref: catalog.shared_runtimes[ref].to_dict()
            for ref in refs
            if ref in catalog.shared_runtimes
        }
    return doc


def track_changed(
    base_catalog: VerifiedCatalog, base_rel: ReleaseSpec | None, cand_catalog: VerifiedCatalog, cand_rel: ReleaseSpec
) -> bool:
    """Return True when release version, builds, artifacts, source, or referenced shared_runtimes differ."""
    if base_rel is None:
        return True
    return _release_content_signature(base_catalog, base_rel) != _release_content_signature(cand_catalog, cand_rel)


def _expected_digests_for_target(
    catalog: VerifiedCatalog, release: ReleaseSpec, target: str,
    *, base_catalog: VerifiedCatalog | None = None, base_release: ReleaseSpec | None = None,
) -> set[str]:
    cand_builds = find_builds_for_target(release, target)
    cand_digests = {
        b.id: digest
        for b in cand_builds
        if (digest := catalog.build_verification_digest(release, b))
    }
    if base_catalog is not None and base_release is not None and len(cand_builds) > 1:
        base_digests = {
            b.id: base_catalog.build_verification_digest(base_release, b)
            for b in find_builds_for_target(base_release, target)
        }
        changed = {d for bid, d in cand_digests.items() if base_digests.get(bid) != d}
        if changed:
            return changed
    return set(cand_digests.values())


def validate_target_attestation(
    catalog: VerifiedCatalog, release: ReleaseSpec, target: str, att: Attestation,
    *, now: datetime, max_age_days: int, require_version_match: bool,
    base_catalog: VerifiedCatalog | None = None, base_release: ReleaseSpec | None = None,
) -> list[str]:
    """Fail-closed validation of a single target attestation against a candidate release and all dependencies."""
    errors: list[str] = []
    if att.target != target:
        errors.append(f"{target}: attestation target mismatch ({att.target!r})")
    if att.status != STATUS_PASS:
        errors.append(f"{target}: status is {att.status!r} (expected PASS)")
    if require_version_match and att.version != release.version:
        errors.append(f"{target}: version mismatch ({att.version!r} != {release.version!r})")

    for stage in REQUIRED_STAGES:
        if (stage_status := att.stages.get(stage)) != STATUS_PASS:
            errors.append(f"{target}: required stage {stage!r} is {stage_status!r} (expected PASS)")

    expected_ids = _expected_digests_for_target(
        catalog, release, target, base_catalog=base_catalog, base_release=base_release,
    )
    if not expected_ids:
        errors.append(f"{target}: no build in release defines an expected artifact sha256 or pip pin")
    elif att.artifact_sha256.lower() not in {eid.lower() for eid in expected_ids}:
        errors.append(f"{target}: artifact_sha256 {att.artifact_sha256!r} does not match expected {sorted(expected_ids)}")

    try:
        tested_dt = parse_utc(att.tested_at)
    except ValueError as exc:
        errors.append(f"{target}: invalid tested_at timestamp {att.tested_at!r}: {exc}")
    else:
        if tested_dt < now - timedelta(days=max_age_days):
            errors.append(f"{target}: attestation expired ({att.tested_at} older than {max_age_days} days)")
        if tested_dt > now + _MAX_FUTURE_SKEW:
            errors.append(f"{target}: attestation timestamp is in the future ({att.tested_at})")
    return errors


def load_attestations(paths: Sequence[Path]) -> list[Attestation]:
    """Load standalone attestation JSON files from file or directory paths."""
    files: list[Path] = []
    for path in paths:
        if path.is_dir():
            files.extend(sorted(p for p in path.rglob("*.json") if p.is_file()))
        elif path.is_file():
            files.append(path)
    out: list[Attestation] = []
    for file_path in files:
        raw = json.loads(file_path.read_text(encoding="utf-8"))
        if isinstance(raw, list):
            out.extend(Attestation.from_dict(item) for item in raw if isinstance(item, dict))
        elif isinstance(raw, dict):
            if isinstance(raw.get("attestations"), list):
                out.extend(Attestation.from_dict(item) for item in raw["attestations"] if isinstance(item, dict))
            elif "target" in raw and "stages" in raw:
                out.append(Attestation.from_dict(raw))
    return out


def _pick_best_attestation(
    catalog: VerifiedCatalog, release: ReleaseSpec, target: str, pool: Sequence[Attestation],
    *, now: datetime, max_age_days: int,
    base_catalog: VerifiedCatalog | None = None, base_release: ReleaseSpec | None = None,
) -> tuple[Attestation | None, list[str]]:
    candidates = [a for a in pool if a.target == target and (not a.track or a.track == release.track)]
    if not candidates:
        return None, [f"{target}: missing attestation"]

    ordered = sorted(candidates, key=lambda a: (1 if a.version == release.version else 0, a.tested_at), reverse=True)
    last_errors: list[str] = []
    for att in ordered:
        errs = validate_target_attestation(
            catalog, release, target, att, now=now, max_age_days=max_age_days,
            require_version_match=True, base_catalog=base_catalog, base_release=base_release,
        )
        if not errs:
            return att, []
        if not last_errors:
            last_errors = errs
    return ordered[0], last_errors


def evaluate_promotion(
    base_catalog: VerifiedCatalog, candidate_catalog: VerifiedCatalog, attestations: Sequence[Attestation],
    *, max_age_days: int = 7, now: datetime | None = None,
) -> PromotionReport:
    """Evaluate candidate tracks fail-closed; promote only fully verified tracks and atomic shared_runtime cohorts."""
    now_dt = now.astimezone(UTC) if now is not None else datetime.now(UTC)
    now_iso = now_dt.strftime("%Y-%m-%dT%H:%M:%SZ")
    base_by_track = {r.track: r for r in base_catalog.all_releases()}
    cand_by_track = {r.track: r for r in candidate_catalog.all_releases()}
    track_order = [r.track for r in candidate_catalog.all_releases()]
    promoted_map: dict[str, PromotedTrack] = {}
    verified_rel_map: dict[str, ReleaseSpec] = {}
    blocked_map: dict[str, BlockedTrack] = {}
    unchanged: list[str] = []

    for cand_rel in candidate_catalog.all_releases():
        base_rel = base_by_track.get(cand_rel.track)
        if not track_changed(base_catalog, base_rel, candidate_catalog, cand_rel):
            assert base_rel is not None
            unchanged.append(cand_rel.track)
            continue

        accepted: list[Attestation] = []
        reasons: list[str] = []
        for req_target in cand_rel.verification.required_targets:
            att, errs = _pick_best_attestation(
                candidate_catalog, cand_rel, req_target, attestations,
                now=now_dt, max_age_days=max_age_days, base_catalog=base_catalog, base_release=base_rel,
            )
            if errs:
                reasons.extend(errs)
            elif att is not None:
                accepted.append(att)

        if not reasons:
            for opt_target in cand_rel.verification.optional_targets:
                opt_att, opt_errs = _pick_best_attestation(
                    candidate_catalog, cand_rel, opt_target, attestations,
                    now=now_dt, max_age_days=max_age_days, base_catalog=base_catalog, base_release=base_rel,
                )
                if not opt_errs and opt_att is not None:
                    accepted.append(opt_att)
            sorted_atts = tuple(sorted((_sanitize_public_runner(a) for a in accepted), key=lambda a: a.target))
            verified_rel_map[cand_rel.track] = replace(
                cand_rel,
                verification=VerificationSpec(
                    "verified", now_iso, cand_rel.verification.required_targets,
                    cand_rel.verification.optional_targets, sorted_atts,
                ),
            )
            promoted_map[cand_rel.track] = PromotedTrack(
                cand_rel.track, cand_rel.family, base_rel.version if base_rel else "<new>", cand_rel.version, sorted_atts,
            )
        else:
            blocked_map[cand_rel.track] = BlockedTrack(
                cand_rel.track, cand_rel.family, base_rel.version if base_rel else "<none>", cand_rel.version, tuple(reasons),
            )

    changed_rts = {
        ref for ref, rt in candidate_catalog.shared_runtimes.items()
        if ref not in base_catalog.shared_runtimes or base_catalog.shared_runtimes[ref].to_dict() != rt.to_dict()
    }
    rt_refs_by_track = {
        rel.track: {ref for b in rel.builds for ref in b.runtime_refs}
        for rel in candidate_catalog.all_releases()
    }
    while changed_rts:
        reverted_any = False
        for ref in sorted(changed_rts):
            peers = [t for t in track_order if ref in rt_refs_by_track[t]]
            blocking_peers = [t for t in peers if t not in promoted_map]
            if not blocking_peers:
                continue
            for t in peers:
                if t in promoted_map:
                    promoted_map.pop(t)
                    verified_rel_map.pop(t, None)
                    cand_rel = cand_by_track[t]
                    base_rel = base_by_track.get(t)
                    blocked_map[t] = BlockedTrack(
                        t, cand_rel.family, base_rel.version if base_rel else "<none>", cand_rel.version,
                        (f"shared_runtime {ref!r} held back because referencing track(s) {blocking_peers} were blocked",),
                    )
                    reverted_any = True
        if not reverted_any:
            break

    merged_engines: dict[str, EngineFamilySpec] = {}
    merged_runtimes = dict(base_catalog.shared_runtimes)
    for fam_id, cand_fam in candidate_catalog.engines.items():
        merged_releases: list[ReleaseSpec] = []
        for cand_rel in cand_fam.releases:
            if cand_rel.track in verified_rel_map:
                merged_releases.append(verified_rel_map[cand_rel.track])
                for b in cand_rel.builds:
                    for ref in b.runtime_refs:
                        if ref in candidate_catalog.shared_runtimes:
                            merged_runtimes[ref] = candidate_catalog.shared_runtimes[ref]
            elif (base_rel := base_by_track.get(cand_rel.track)) is not None:
                merged_releases.append(base_rel)
        merged_engines[fam_id] = replace(cand_fam, releases=tuple(merged_releases))

    promoted = [promoted_map[t] for t in track_order if t in promoted_map]
    blocked = [blocked_map[t] for t in track_order if t in blocked_map]
    merged = replace(
        base_catalog,
        generated_at=now_iso if promoted else base_catalog.generated_at,
        shared_runtimes=merged_runtimes,
        engines=merged_engines,
    )
    return PromotionReport(merged, tuple(promoted), tuple(blocked), tuple(unchanged))


def verify_manifest_upgrade(
    base_catalog: VerifiedCatalog, head_catalog: VerifiedCatalog, *, max_age_days: int = 7, now: datetime | None = None
) -> list[str]:
    """Verify every changed track (and shared_runtime change) in head_catalog carries valid fail-closed attestations."""
    now_dt = now.astimezone(UTC) if now is not None else datetime.now(UTC)
    base_by_track = {r.track: r for r in base_catalog.all_releases()}
    violations: list[str] = []
    verified_runtime_refs: set[str] = set()

    for head_rel in head_catalog.all_releases():
        base_rel = base_by_track.get(head_rel.track)
        if not track_changed(base_catalog, base_rel, head_catalog, head_rel):
            continue
        if head_rel.verification.status != "verified":
            violations.append(
                f"{head_rel.track}: release or runtime dependencies changed to {head_rel.version} but verification.status is {head_rel.verification.status!r} (must be 'verified')"
            )
            continue
        by_target: dict[str, list[Attestation]] = {}
        for att in head_rel.verification.attestations:
            by_target.setdefault(att.target, []).append(att)
        track_ok = True
        for req_target in head_rel.verification.required_targets:
            atts = by_target.get(req_target, [])
            if not atts:
                violations.append(f"{head_rel.track}: missing attestation for required target {req_target!r}")
                track_ok = False
                continue
            last_errs: list[str] = []
            valid_found = False
            for att in atts:
                errs = validate_target_attestation(
                    head_catalog, head_rel, req_target, att, now=now_dt, max_age_days=max_age_days,
                    require_version_match=False, base_catalog=base_catalog, base_release=base_rel,
                )
                if not errs:
                    valid_found = True
                    break
                last_errs = errs
            if not valid_found:
                violations.extend(f"{head_rel.track}: {e}" for e in last_errs)
                track_ok = False
        if track_ok:
            for b in head_rel.builds:
                verified_runtime_refs.update(b.runtime_refs)

    for ref, head_rt in sorted(head_catalog.shared_runtimes.items()):
        base_rt = base_catalog.shared_runtimes.get(ref)
        if base_rt is None or base_rt.to_dict() != head_rt.to_dict():
            if ref not in verified_runtime_refs:
                violations.append(f"shared_runtimes.{ref}: changed without verified attestation on any referencing track")
    return violations


def render_pr_body(report: PromotionReport, *, heal_notes: str = "") -> str:
    """Render concise English Markdown PR description summarizing promotions, fixes, and blocks."""
    lines = ["## Why", "", "Promote upstream engine releases verified by the InferYard integration gate.", ""]
    if heal_notes.strip():
        lines.extend(["## Compatibility Fixes (Auto-Healed)", "", heal_notes.strip(), ""])
    if report.promoted:
        lines.extend(["## What changed", "", "| Track | Family | Previous | Verified Candidate | Targets |", "| --- | --- | --- | --- | --- |"])
        for p in report.promoted:
            targets = ", ".join(a.target for a in p.attestations)
            lines.append(f"| `{p.track}` | `{p.family}` | `{p.old_version}` | `{p.new_version}` | {targets} |")
        lines.extend(["", "## Verification", "", "| Track | Target | Hardware | Model | tok/s | Elapsed (s) | Runner |", "| --- | --- | --- | --- | --- | --- | --- |"])
        for p in report.promoted:
            for a in p.attestations:
                tps = f"{a.tok_per_sec:.2f}" if a.tok_per_sec is not None else "n/a"
                lines.append(f"| `{p.track}` | `{a.target}` | {a.gpu or a.os} | `{a.model}` | {tps} | {a.elapsed_s:.1f} | `{a.runner}` |")
    if report.blocked:
        lines.extend(["", "## Blocked Candidates (Held Back)", ""])
        for b in report.blocked:
            lines.append(f"- `{b.track}` (`{b.old_version}` -> `{b.candidate_version}`): {'; '.join(b.reasons)}")
    return "\n".join(lines).strip() + "\n"


def _load_catalog_from_git_ref(git_ref: str, rel_path: str, repo_root: Path = REPO_ROOT) -> VerifiedCatalog | None:
    res = subprocess.run(["git", "show", f"{git_ref}:{rel_path}"], cwd=repo_root, capture_output=True, text=True, check=False)
    if res.returncode != 0:
        return None
    raw = json.loads(res.stdout)
    if not isinstance(raw, dict):
        raise TypeError(f"git {git_ref}:{rel_path} must contain a JSON object")
    return parse_catalog(raw, allow_candidate_status=False)


def _open_upgrade_pr(write_out: Path, pr_body_path: Path, *, repo_root: Path = REPO_ROOT) -> None:
    date_tag = datetime.now(UTC).strftime("%Y%m%d")
    branch, title = f"chore/engine-upgrade-{date_tag}", f"chore(engines): upgrade verified engines ({date_tag})"
    for cmd in (
        ["git", "checkout", "-B", branch],
        ["git", "add", str(write_out)],
        ["git", "commit", "-m", title],
        ["git", "push", "-u", "origin", branch],
        ["gh", "pr", "create", "--title", title, "--body-file", str(pr_body_path)],
    ):
        res = subprocess.run(cmd, cwd=repo_root, capture_output=True, text=True, check=False)
        if res.returncode != 0:
            raise RuntimeError(f"command {' '.join(cmd)} failed: {(res.stderr or res.stdout).strip()}")


def main(argv: Sequence[str] | None = None) -> int:
    p = argparse.ArgumentParser(description="Fail-closed engine promotion gate and PR manifest verifier.")
    p.add_argument("--base", type=Path, default=DEFAULT_MANIFEST_PATH, help="Base verified.json path")
    p.add_argument("--base-ref", default="", help="Git ref for base verified.json (used with --verify-manifest)")
    p.add_argument("--candidate", type=Path, default=None, help="Candidate manifest from discover.py")
    p.add_argument("--attestations", type=Path, nargs="*", default=[], help="Attestation JSON files or directories")
    p.add_argument("--write-out", type=Path, default=None, help="Write merged promoted verified.json")
    p.add_argument("--pr-body-out", type=Path, default=None, help="Write English Markdown PR description")
    p.add_argument("--heal-notes", type=Path, default=None, help="Optional Markdown notes describing auto-healed compatibility fixes")
    p.add_argument("--max-age-days", type=int, default=7, help="Maximum attestation age in days")
    p.add_argument("--open-pr", action="store_true", help="Create branch, commit, push, and open PR if promoted")
    p.add_argument("--verify-manifest", type=Path, default=None, help="Verify a PR engines/verified.json against base")
    args = p.parse_args(list(argv) if argv is not None else None)

    if args.verify_manifest is not None:
        head_path = args.verify_manifest.resolve()
        head_catalog = load_catalog(head_path, allow_candidate_status=False)
        if args.base_ref:
            rel_path = head_path.relative_to(REPO_ROOT).as_posix() if head_path.is_relative_to(REPO_ROOT) else "engines/verified.json"
            base_catalog = _load_catalog_from_git_ref(args.base_ref, rel_path, repo_root=REPO_ROOT)
            if base_catalog is None:
                print(f"note: {args.base_ref}:{rel_path} not present in base ref; validating catalog schema only.")
                return 0
        else:
            base_catalog = load_catalog(args.base.resolve(), allow_candidate_status=False)
        violations = verify_manifest_upgrade(base_catalog, head_catalog, max_age_days=int(args.max_age_days))
        if violations:
            for item in violations:
                print(f"ERROR: {item}", file=sys.stderr)
            return 1
        print(f"OK: verified manifest {head_path} ({len(head_catalog.all_releases())} tracks)")
        return 0

    if args.candidate is None:
        print("error: --candidate is required unless --verify-manifest is specified", file=sys.stderr)
        return 2

    report = evaluate_promotion(
        load_catalog(args.base.resolve(), allow_candidate_status=False),
        load_catalog(args.candidate.resolve(), allow_candidate_status=True),
        load_attestations(args.attestations),
        max_age_days=int(args.max_age_days),
    )
    if args.write_out is not None:
        out_path = args.write_out.resolve()
        out_path.parent.mkdir(parents=True, exist_ok=True)
        out_path.write_text(json.dumps(report.merged_catalog.to_dict(), indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    if args.pr_body_out is not None:
        args.pr_body_out.parent.mkdir(parents=True, exist_ok=True)
        notes_text = args.heal_notes.read_text(encoding="utf-8") if args.heal_notes is not None and args.heal_notes.is_file() else ""
        args.pr_body_out.write_text(render_pr_body(report, heal_notes=notes_text), encoding="utf-8")

    for p_track in report.promoted:
        print(f"[PROMOTED] {p_track.track}: {p_track.old_version} -> {p_track.new_version}")
    for b_track in report.blocked:
        print(f"[BLOCKED]  {b_track.track}: {'; '.join(b_track.reasons)}", file=sys.stderr)

    if args.open_pr:
        if not report.promoted:
            print("No tracks promoted; skipping --open-pr.")
        elif args.write_out is None or args.pr_body_out is None:
            print("error: --open-pr requires --write-out and --pr-body-out", file=sys.stderr)
            return 2
        else:
            _open_upgrade_pr(args.write_out.resolve(), args.pr_body_out.resolve())

    return 0 if (report.promoted or not report.blocked) else 1


if __name__ == "__main__":
    raise SystemExit(main())
