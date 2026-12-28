#!/usr/bin/env python3
"""Shift-left ModelGuard false-positive scanner and benign template corpus helper.

Uses the real Go `inferyard model audit` command (never re-implements heuristics in Python)
to audit local models for unexpected heuristic blocks and to export vetted benign templates
into `internal/modelguard/testdata/benign_templates/`.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
from pathlib import Path
import struct
import subprocess
import sys
import tempfile
from typing import BinaryIO, Protocol, Sequence, TypedDict

DEFAULT_CORPUS_DIR = "internal/modelguard/testdata/benign_templates"
GGUF_SCALAR_SIZES = {0: 1, 1: 1, 2: 2, 3: 2, 4: 4, 5: 4, 6: 4, 7: 1, 10: 8, 11: 8, 12: 8}


class FindingSummary(TypedDict, total=False):
    code: str
    severity: str
    subject: str
    title: str
    message: str
    line: int
    snippet: str


class AuditResult(TypedDict):
    target: str
    exit_code: int
    verdict: str
    template_sha256: str
    can_override: bool
    findings: list[FindingSummary]


class CorpusEntry(TypedDict):
    file: str
    model_id: str
    family: str
    origin: str
    bytes: int
    sha256: str
    note: str


class CorpusManifest(TypedDict):
    schema_version: int
    description: str
    templates: list[CorpusEntry]


class AuditRunner(Protocol):
    def __call__(self, target: Path, *, repo_root: Path, inferyard_bin: str = "") -> AuditResult: ...


def _read_gguf_str(f: BinaryIO) -> str:
    length = struct.unpack("<Q", f.read(8))[0]
    return f.read(length).decode("utf-8", errors="replace")


def _skip_gguf_val(f: BinaryIO, vtype: int) -> None:
    if vtype in GGUF_SCALAR_SIZES:
        f.seek(GGUF_SCALAR_SIZES[vtype], 1)
    elif vtype == 8:
        length = struct.unpack("<Q", f.read(8))[0]
        f.seek(length, 1)
    elif vtype == 9:
        elem_type, count = struct.unpack("<IQ", f.read(12))
        if elem_type in GGUF_SCALAR_SIZES:
            f.seek(GGUF_SCALAR_SIZES[elem_type] * count, 1)
        else:
            for _ in range(count):
                _skip_gguf_val(f, elem_type)
    else:
        raise ValueError(f"unsupported GGUF value type: {vtype}")


def extract_gguf_chat_template(path: Path) -> tuple[str, str]:
    """Return (chat_template, architecture) from a GGUF file."""
    with path.open("rb") as f:
        if f.read(4) != b"GGUF":
            raise ValueError(f"{path} is not a GGUF file")
        _ver, _n_tensors, n_kv = struct.unpack("<IQQ", f.read(20))
        tpl = ""
        fallback = ""
        arch = ""
        for _ in range(n_kv):
            key = _read_gguf_str(f)
            vtype = struct.unpack("<I", f.read(4))[0]
            if vtype == 8 and key in ("tokenizer.chat_template", "tokenizer.chat_template.default", "general.architecture"):
                val = _read_gguf_str(f)
                if key == "tokenizer.chat_template":
                    tpl = val
                elif key == "tokenizer.chat_template.default":
                    fallback = val
                elif key == "general.architecture":
                    arch = val
            else:
                _skip_gguf_val(f, vtype)
    return (tpl or fallback), arch


def extract_chat_template(target: Path) -> tuple[str, str]:
    """Extract chat_template text and detected architecture/family hint from a GGUF, directory, or JSON/Jinja file."""
    if target.is_dir():
        jinja_path = target / "chat_template.jinja"
        if jinja_path.is_file():
            return jinja_path.read_text(encoding="utf-8"), ""
        tok_path = target / "tokenizer_config.json"
        if tok_path.is_file():
            return extract_chat_template(tok_path)
        ggufs = sorted(target.glob("*.gguf"))
        if ggufs:
            return extract_gguf_chat_template(ggufs[0])
        raise ValueError(f"no chat template source found in directory: {target}")

    low = target.name.lower()
    if low.endswith(".gguf"):
        return extract_gguf_chat_template(target)
    if low.endswith(".jinja"):
        return target.read_text(encoding="utf-8"), ""
    if low == "tokenizer_config.json":
        doc = json.loads(target.read_text(encoding="utf-8"))
        val = doc.get("chat_template")
        if isinstance(val, str) and val.strip():
            return val, ""
        if isinstance(val, list):
            for item in val:
                if isinstance(item, dict) and isinstance(item.get("template"), str) and item["template"].strip():
                    return item["template"], ""
        raise ValueError(f"no chat_template string found in {target}")
    raise ValueError(f"unsupported model/template target: {target}")


def discover_model_targets(models_dir: Path) -> list[Path]:
    """Discover auditable GGUF files and model directories under models_dir."""
    targets: list[Path] = []
    seen: set[Path] = set()
    for root, _dirs, files in os.walk(models_dir):
        root_path = Path(root)
        file_set = set(files)
        ggufs = sorted(f for f in files if f.lower().endswith(".gguf"))
        for g in ggufs:
            p = (root_path / g).resolve()
            if p not in seen:
                seen.add(p)
                targets.append(p)
        if "tokenizer_config.json" in file_set or "chat_template.jinja" in file_set:
            p = root_path.resolve()
            if p not in seen:
                seen.add(p)
                targets.append(p)
    return sorted(targets)


def _coerce_findings(raw_items: list[dict[str, str | int | float | bool | None]]) -> list[FindingSummary]:
    out: list[FindingSummary] = []
    for item in raw_items:
        if not isinstance(item, dict):
            continue
        finding: FindingSummary = {}
        for key in ("code", "severity", "subject", "title", "message", "snippet"):
            val = item.get(key)
            if isinstance(val, str):
                finding[key] = val
        line_val = item.get("line")
        if isinstance(line_val, int):
            finding["line"] = line_val
        elif isinstance(line_val, float):
            finding["line"] = int(line_val)
        out.append(finding)
    return out


def run_inferyard_audit(target: Path, *, repo_root: Path, inferyard_bin: str = "") -> AuditResult:
    """Invoke the real Go `inferyard model audit --path <target> --json` command."""
    if inferyard_bin:
        cmd = [inferyard_bin, "model", "audit", "--path", str(target), "--json"]
    else:
        cmd = ["go", "run", "./cmd/inferyard", "model", "audit", "--path", str(target), "--json"]
    proc = subprocess.run(cmd, cwd=str(repo_root), capture_output=True, text=True, check=False)
    raw = (proc.stdout or "").strip()
    if not raw:
        raise RuntimeError(f"inferyard model audit produced no JSON output (rc={proc.returncode}): {proc.stderr.strip()}")
    doc = json.loads(raw)
    if not isinstance(doc, dict):
        raise RuntimeError(f"unexpected JSON output from inferyard model audit: {raw[:200]}")
    payload = doc.get("data") if isinstance(doc.get("data"), dict) else doc.get("details")
    if not isinstance(payload, dict):
        payload = doc
    raw_findings = payload.get("findings")
    findings = _coerce_findings(raw_findings) if isinstance(raw_findings, list) else []
    return {
        "target": str(target),
        "exit_code": proc.returncode,
        "verdict": str(payload.get("verdict") or ("block" if proc.returncode != 0 else "pass")),
        "template_sha256": str(payload.get("template_sha256") or ""),
        "can_override": bool(payload.get("can_override", True)),
        "findings": findings,
    }


def export_benign_template(
    source: Path,
    *,
    corpus_dir: Path,
    slug: str,
    model_id: str,
    family: str = "",
    origin: str = "",
    note: str = "",
) -> CorpusEntry:
    """Extract a vetted template and register it in benign_templates/manifest.json."""
    tpl, detected_arch = extract_chat_template(source)
    if not tpl.strip():
        raise ValueError(f"extracted chat_template is empty for {source}")

    corpus_dir.mkdir(parents=True, exist_ok=True)
    filename = slug if slug.endswith(".jinja") else f"{slug}.jinja"
    data = tpl.encode("utf-8")
    (corpus_dir / filename).write_bytes(data)

    manifest_path = corpus_dir / "manifest.json"
    if manifest_path.is_file():
        loaded = json.loads(manifest_path.read_text(encoding="utf-8"))
        existing_templates = loaded.get("templates", []) if isinstance(loaded, dict) else []
        description = str(loaded.get("description") or "") if isinstance(loaded, dict) else ""
    else:
        existing_templates = []
        description = "Real-world vetted benign chat templates audited against heuristic rules without allowlist bypass."

    entry: CorpusEntry = {
        "file": filename,
        "model_id": model_id or slug,
        "family": family or detected_arch or "unknown",
        "origin": origin or source.name,
        "bytes": len(data),
        "sha256": hashlib.sha256(data).hexdigest(),
        "note": note or f"Exported from {source.name}",
    }
    templates: list[CorpusEntry] = [
        item for item in existing_templates if isinstance(item, dict) and item.get("file") != filename
    ]
    templates.append(entry)
    templates.sort(key=lambda item: str(item.get("file", "")))
    manifest: CorpusManifest = {
        "schema_version": 1,
        "description": description or "Real-world vetted benign chat templates audited against heuristic rules without allowlist bypass.",
        "templates": templates,
    }
    manifest_path.write_text(json.dumps(manifest, indent=2) + "\n", encoding="utf-8")
    return entry


def audit_models_dir(
    models_dir: Path,
    *,
    repo_root: Path,
    inferyard_bin: str = "",
    runner: AuditRunner = run_inferyard_audit,
) -> list[AuditResult]:
    targets = discover_model_targets(models_dir)
    if not targets:
        return []
    if runner is run_inferyard_audit and not inferyard_bin and len(targets) > 1:
        with tempfile.TemporaryDirectory(prefix="modelguard-audit-") as tmpdir:
            built_bin = str(Path(tmpdir) / "inferyard")
            build = subprocess.run(
                ["go", "build", "-o", built_bin, "./cmd/inferyard"],
                cwd=str(repo_root),
                capture_output=True,
                text=True,
                check=False,
            )
            if build.returncode != 0:
                raise RuntimeError(f"failed to build inferyard binary: {build.stderr.strip()}")
            return [runner(t, repo_root=repo_root, inferyard_bin=built_bin) for t in targets]
    return [runner(t, repo_root=repo_root, inferyard_bin=inferyard_bin) for t in targets]


def parse_args(argv: Sequence[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description="Audit local models with ModelGuard or export benign chat templates.")
    parser.add_argument("--models-dir", default="", help="Directory containing local GGUF/directory models to audit")
    parser.add_argument("--export-model", default="", help="Export chat_template from a vetted model path into corpus")
    parser.add_argument("--name", default="", help="Target filename slug when using --export-model")
    parser.add_argument("--model-id", default="", help="Catalog model ID metadata for manifest.json")
    parser.add_argument("--family", default="", help="Model family hint metadata for manifest.json")
    parser.add_argument("--origin", default="", help="Human-readable origin string for manifest.json")
    parser.add_argument("--note", default="", help="Description note for manifest.json")
    parser.add_argument("--corpus-dir", default=DEFAULT_CORPUS_DIR, help="Path to benign template corpus directory")
    parser.add_argument("--inferyard-bin", default="", help="Optional prebuilt inferyard binary path")
    parser.add_argument("--fail-on-block", action="store_true", help="Exit non-zero if any audited model is blocked")
    return parser.parse_args(argv)


def main(argv: Sequence[str] | None = None) -> int:
    args = parse_args(argv)
    repo_root = Path(__file__).resolve().parent.parent

    if args.export_model:
        source = Path(args.export_model).expanduser().resolve()
        slug = args.name.strip() or source.stem.lower().replace(" ", "-")
        corpus_dir = Path(args.corpus_dir)
        if not corpus_dir.is_absolute():
            corpus_dir = repo_root / corpus_dir
        entry = export_benign_template(
            source,
            corpus_dir=corpus_dir,
            slug=slug,
            model_id=args.model_id,
            family=args.family,
            origin=args.origin,
            note=args.note,
        )
        print(json.dumps(entry, indent=2))
        return 0

    if not args.models_dir:
        print("Specify --models-dir <dir> to audit or --export-model <path> to add to benign corpus.", file=sys.stderr)
        return 2

    models_dir = Path(args.models_dir).expanduser().resolve()
    results = audit_models_dir(models_dir, repo_root=repo_root, inferyard_bin=args.inferyard_bin)
    blocked = [r for r in results if r["verdict"] == "block"]
    summary = {
        "models_dir": str(models_dir),
        "audited_count": len(results),
        "blocked_count": len(blocked),
        "results": results,
    }
    print(json.dumps(summary, indent=2))
    return 1 if args.fail_on_block and blocked else 0


if __name__ == "__main__":
    raise SystemExit(main())
