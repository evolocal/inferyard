from __future__ import annotations

import json
import platform
from collections.abc import Sequence
from pathlib import Path

type JsonData = str | int | float | bool | None | list[JsonData] | dict[str, JsonData]

RUN_FILES = (
    "environment.jsonl.gz",
    "events.jsonl.gz",
    "inputs.json",
    "manifest.json",
    "memory.jsonl.gz",
    "observations.jsonl.gz",
    "request-bodies.jsonl.gz",
    "schedule.jsonl.gz",
)
RESOURCE_FILES = ("external-cpu.jsonl.gz", "request-environment.jsonl.gz")
REPORT_FILES = ("studio.json",)


REPO_ROOT = Path(__file__).resolve().parents[2]
_FALLBACK_SMOKE_PREDICTS_WORKLOAD: dict[str, str] = {
    "zh-Hans": "本地模型服务部署与调优前的链路可用性快筛（仅预测基础请求、模板与评分链路是否通畅，不能外推为生产工作负载表现）",
    "en": "Pre-benchmark smoke screening for serving, chat-template, and scorer plumbing (predicts basic runtime health only, not production workload capability)",
}


def _resolve_predicts_workload(bundle_name: str) -> JsonData:
    catalog_path = REPO_ROOT / "benchmarks" / "catalog.json"
    if catalog_path.is_file():
        catalog = json.loads(catalog_path.read_text(encoding="utf-8"))
        for entry in catalog.get("bundles", ()):
            if not isinstance(entry, dict):
                continue
            entry_file = str(entry.get("file", ""))
            if entry.get("name") == bundle_name or Path(entry_file).stem == bundle_name:
                val = entry.get("predicts_workload")
                if val:
                    return val
    return dict(_FALLBACK_SMOKE_PREDICTS_WORKLOAD)


def slice_smoke_bundle(bundle_path: Path, count: int) -> int:
    """Trim a copied zh-smoke bundle to a balanced representative subset across all categories."""
    doc = json.loads(bundle_path.read_text(encoding="utf-8"))
    cases = doc["cases"]
    if count >= len(cases):
        return len(cases)
    if count < 2:
        raise SystemExit(f"--smoke-cases must be >= 2, got {count}")
    by_cat: dict[str, list[dict[str, JsonData]]] = {}
    for item in cases:
        by_cat.setdefault(item["category"], []).append(item)
    categories = sorted(by_cat)
    selected: list[dict[str, JsonData]] = []
    idx = 0
    while len(selected) < count:
        progressed = False
        for cat in categories:
            if idx < len(by_cat[cat]) and len(selected) < count:
                selected.append(by_cat[cat][idx])
                progressed = True
        if not progressed:
            break
        idx += 1
    doc["cases"] = selected
    doc["review_records"] = []
    meta = doc.get("metadata")
    metadata: dict[str, JsonData] = dict(meta) if isinstance(meta, dict) else {}
    if not metadata.get("predicts_workload"):
        metadata["predicts_workload"] = _resolve_predicts_workload(bundle_path.stem)
    doc["metadata"] = metadata
    bundle_path.write_text(json.dumps(doc, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    return len(selected)


def assert_workspace(
    bench_work: Path, run_dirs: Sequence[Path], *, include_safety_checks: bool = False
) -> int:
    resource_files = {
        "Darwin": RESOURCE_FILES,
        "Linux": RESOURCE_FILES,
        "Windows": (),
    }[platform.system()]
    safety_files = ("safety-checks.jsonl.gz",) if include_safety_checks else ()
    run_files = RUN_FILES + resource_files + safety_files
    files = sorted(
        path.relative_to(bench_work).as_posix() for path in bench_work.rglob("*") if path.is_file()
    )
    expected = sorted(
        [f"results/{run_dir.name}/{name}" for run_dir in run_dirs for name in run_files]
        + [f"report/{name}" for name in REPORT_FILES]
    )
    if files != expected:
        raise SystemExit(
            f"workspace layout mismatch\nexpected {len(expected)} files: {expected}\nfound: {files}"
        )
    return len(expected)
