#!/usr/bin/env python3
"""Fail-closed final workflow outcome gate for release and R2 recovery workflows."""

from __future__ import annotations

import argparse
import os
import sys
from collections.abc import Sequence

_VALID_RESULTS = frozenset({"success", "failure", "cancelled", "skipped"})


def _parse_bool(raw: str) -> bool:
    return raw.strip().lower() == "true"


def _norm_result(raw: str, name: str) -> str:
    val = raw.strip().lower()
    if val not in _VALID_RESULTS:
        raise ValueError(f"missing or invalid {name} job result: {raw!r}")
    return val


def evaluate_release_gate(
    *,
    is_draft: bool,
    candidate_only: bool,
    allow_release: bool,
    metadata_result: str,
    studio_result: str,
    candidate_result: str,
    release_result: str,
    verify_result: str,
) -> list[str]:
    errors: list[str] = []
    meta = _norm_result(metadata_result, "metadata")
    studio = _norm_result(studio_result, "studio")
    cand = _norm_result(candidate_result, "candidate-bundle")
    rel = _norm_result(release_result, "github-release")
    ver = _norm_result(verify_result, "post-release-verify")

    if meta != "success":
        errors.append(f"metadata job did not succeed (result={meta})")
        return errors

    if rel == "success" and not is_draft and ver != "success":
        errors.append(
            f"published non-draft release requires post-release-verify=success (got {ver})"
        )

    if candidate_only or not allow_release:
        if studio != "success":
            errors.append(f"non-publishing run requires studio=success (got {studio})")
        if cand != "success":
            errors.append(f"non-publishing run requires candidate-bundle=success (got {cand})")
        if rel != "skipped":
            errors.append(
                f"non-publishing run (candidate_only={candidate_only}, allow_release={allow_release}) "
                f"must skip github-release (got {rel})"
            )
        if ver != "skipped":
            errors.append(
                f"non-publishing run must skip post-release-verify (got {ver})"
            )
        return errors

    if studio not in ("success", "skipped"):
        errors.append(f"studio job failed or cancelled (result={studio})")
    if cand not in ("success", "skipped"):
        errors.append(f"candidate-bundle job failed or cancelled (result={cand})")
    if rel != "success":
        errors.append(f"release run requires github-release=success (got {rel})")

    if is_draft:
        if ver != "skipped":
            errors.append(f"draft release must skip post-release-verify (got {ver})")
    elif ver != "success":
        msg = f"formal release requires post-release-verify=success (got {ver})"
        if msg not in errors and not any("requires post-release-verify=success" in e for e in errors):
            errors.append(msg)
    return errors


def evaluate_recovery_gate(
    *,
    apply: bool,
    already_complete_raw: str,
    validate_result: str,
    recover_result: str,
    verify_result: str,
) -> list[str]:
    errors: list[str] = []
    val = _norm_result(validate_result, "validate")
    rec = _norm_result(recover_result, "recover")
    ver = _norm_result(verify_result, "post-release-verify")

    if val != "success":
        errors.append(f"validate job did not succeed (result={val})")
        return errors
    if rec != "success":
        errors.append(f"recover job did not succeed (result={rec})")
        return errors

    cleaned_complete = already_complete_raw.strip().lower()
    if cleaned_complete not in ("true", "false"):
        errors.append(
            f"recover job missing valid already_complete output (got {already_complete_raw!r})"
        )
        return errors
    already_complete = cleaned_complete == "true"

    must_verify = apply or already_complete
    if must_verify:
        if ver != "success":
            reason = "apply=true" if apply else "already_complete=true (zero-write re-verification)"
            errors.append(
                f"recovery run ({reason}) requires post-release-verify=success (got {ver})"
            )
    elif ver != "skipped":
        errors.append(
            f"preview-only recovery run (apply=false, already_complete=false) must skip post-release-verify (got {ver})"
        )
    return errors


def main(argv: Sequence[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument("--mode", choices=("release", "recover"), required=True)
    args = parser.parse_args(list(argv) if argv is not None else None)
    try:
        if args.mode == "release":
            errors = evaluate_release_gate(
                is_draft=_parse_bool(os.environ.get("IS_DRAFT", "")),
                candidate_only=_parse_bool(os.environ.get("CANDIDATE_ONLY", "")),
                allow_release=_parse_bool(os.environ.get("ALLOW_RELEASE", "")),
                metadata_result=os.environ.get("METADATA_RESULT", ""),
                studio_result=os.environ.get("STUDIO_RESULT", ""),
                candidate_result=os.environ.get("CANDIDATE_RESULT", ""),
                release_result=os.environ.get("RELEASE_RESULT", ""),
                verify_result=os.environ.get("VERIFY_RESULT", ""),
            )
        else:
            errors = evaluate_recovery_gate(
                apply=_parse_bool(os.environ.get("APPLY", "")),
                already_complete_raw=os.environ.get("ALREADY_COMPLETE", ""),
                validate_result=os.environ.get("VALIDATE_RESULT", ""),
                recover_result=os.environ.get("RECOVER_RESULT", ""),
                verify_result=os.environ.get("VERIFY_RESULT", ""),
            )
    except ValueError as exc:
        print(f"FAIL: workflow verification gate error: {exc}", file=sys.stderr)
        return 1

    if errors:
        print(
            f"FAIL: {args.mode} workflow verification gate ({len(errors)} error(s)):\n"
            + "\n".join(f"  - {err}" for err in errors),
            file=sys.stderr,
        )
        return 1

    print(f"PASS: {args.mode} workflow verification gate satisfied")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
