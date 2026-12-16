"""Offline halves of a delegated-agent benchmark run (e.g. one isolated agent session per model).

    export  write a prompts-only file (no rules, no reference answers) and print the session prompt
    score   score answers harvested from a session transcript with the real Go scorer

Run directly from the repository root:

    python3 tools/bench_offline.py export --out artifacts/zh-core-prompts.json
    python3 tools/bench_offline.py score --answers <file> --label <model>
"""

from __future__ import annotations

import argparse
import json
import os
import shutil
import subprocess
import sys
from collections import defaultdict
from pathlib import Path
from typing import Any

Json = Any
Obj = dict[str, Any]

REPO_ROOT = Path(__file__).resolve().parent.parent
BENCHMARKS_DIR = REPO_ROOT / "benchmarks"

SESSION_PROMPT = """\
你正在参加一次盲测。附件 {name} 是 JSON 数组，每项含 case_id 与 prompt（共 {count} 题）。

规则：
1. 逐题只依据 prompt 本身作答，答案必须严格遵守该题要求的输出格式，不要添加题目未要求的解释、标题或 Markdown 代码块。
2. 不要运行代码、不要调用任何计算或搜索工具、不要读取或搜索本机其它文件；全部靠你自己推理。
3. 最终只输出一个 JSON 对象（不要用代码块包裹），键为 case_id，值为你对该题的完整答案字符串（多行答案用 \\n 表示换行）。
4. 题目要求输出 JSON 的，值仍是字符串（即 JSON 字符串里再包一层 JSON 文本）。
5. 必须覆盖全部 {count} 个 case_id，不要遗漏。
"""


def catalog_entries() -> list[Obj]:
    doc = json.loads((BENCHMARKS_DIR / "catalog.json").read_text(encoding="utf-8"))
    return [entry for entry in doc.get("bundles", []) if isinstance(entry, dict)]


def catalog_entry(name_or_id: str) -> Obj | None:
    entries = catalog_entries()
    for entry in entries:
        if entry.get("name") == name_or_id:
            return entry
    for entry in entries:
        rel = entry.get("file")
        if not isinstance(rel, str):
            continue
        bundle_path = BENCHMARKS_DIR / rel
        if not bundle_path.is_file():
            continue
        doc = json.loads(bundle_path.read_text(encoding="utf-8"))
        if isinstance(doc, dict) and doc.get("bundle_id") == name_or_id:
            return entry
    return None


def load(name: str) -> Obj:
    path = Path(name)
    if path.suffix == ".json" and path.exists():
        raw = path.read_bytes()
    else:
        entry = catalog_entry(name)
        if entry is None:
            raise FileNotFoundError(f"unknown bundle: {name}")
        raw = (BENCHMARKS_DIR / str(entry["file"])).read_bytes()
    bundle: Obj = json.loads(raw.decode("utf-8"))
    return bundle


def _bundle_arg(bundle_spec: str) -> str:
    path = Path(bundle_spec)
    if path.suffix == ".json" and path.exists():
        return str(path.resolve())
    return bundle_spec


def _scorer_command(bundle_spec: str) -> tuple[list[str], Path | None, dict[str, str] | None]:
    tail = ["_internal", "score-jsonl", "--bundle", _bundle_arg(bundle_spec)]
    override = os.environ.get("INFERYARD_BIN", "").strip()
    if override:
        return [override, *tail], None, None
    if (REPO_ROOT / "go.mod").is_file():
        env = {**os.environ, "CGO_ENABLED": "0"}
        if shutil.which("go"):
            return ["go", "run", "./cmd/inferyard", *tail], REPO_ROOT, env
        if shutil.which("mise"):
            return ["mise", "exec", "--", "go", "run", "./cmd/inferyard", *tail], REPO_ROOT, env
    if found := shutil.which("inferyard"):
        return [found, *tail], None, None
    raise RuntimeError("cannot find Go toolchain or inferyard binary; set INFERYARD_BIN")


def score_batch(bundle_spec: str, items: list[Obj]) -> list[Obj]:
    if not items:
        return []
    cmd, cwd, env = _scorer_command(bundle_spec)
    payload = "".join(json.dumps(item, ensure_ascii=False) + "\n" for item in items)
    proc = subprocess.run(
        cmd,
        input=payload,
        text=True,
        encoding="utf-8",
        capture_output=True,
        cwd=cwd,
        env=env,
        check=False,
    )
    if proc.returncode != 0:
        detail = (proc.stderr or proc.stdout).strip()
        raise RuntimeError(f"scorer failed (exit {proc.returncode}): {detail}")
    lines = [line for line in proc.stdout.splitlines() if line.strip()]
    if len(lines) != len(items):
        raise RuntimeError(f"scorer returned {len(lines)} lines for {len(items)} items")
    return [json.loads(line) for line in lines]


def cmd_export(args: argparse.Namespace) -> int:
    bundle = load(args.bundle)
    cases = [c for c in bundle["cases"] if isinstance(c, dict)]
    rows = [{"case_id": c["case_id"], "prompt": c["prompt"]} for c in cases]
    out = Path(args.out)
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(rows, ensure_ascii=False, indent=1) + "\n", encoding="utf-8")
    print(SESSION_PROMPT.format(name=out.name, count=len(rows)))
    print(f"wrote {out} ({len(rows)} prompts, no rules or reference answers)", file=sys.stderr)
    return 0


def strings_in(node: Json) -> list[str]:
    if isinstance(node, str):
        return [node]
    if isinstance(node, list):
        return [s for item in node for s in strings_in(item)]
    if isinstance(node, dict):
        return [s for item in node.values() for s in strings_in(item)]
    return []


def best_answers(text: str, case_ids: set[str]) -> dict[str, str]:
    """Find the embedded JSON object that covers the most case ids."""
    decoder = json.JSONDecoder()
    best: dict[str, str] = {}
    for start in (i for i, ch in enumerate(text) if ch == "{"):
        try:
            value, _ = decoder.raw_decode(text, start)
        except json.JSONDecodeError:
            continue
        if not isinstance(value, dict):
            continue
        hits = {k: v for k, v in value.items() if k in case_ids and isinstance(v, str)}
        if len(hits) > len(best):
            best = hits
    return best


def harvest(path: Path, case_ids: set[str]) -> dict[str, str]:
    text = path.read_text(encoding="utf-8")
    try:
        candidates = strings_in(json.loads(text)) + [text]
    except json.JSONDecodeError:
        candidates = [text]
    best: dict[str, str] = {}
    for candidate in candidates:
        found = best_answers(candidate, case_ids)
        if len(found) > len(best):
            best = found
    return best


def cmd_score(args: argparse.Namespace) -> int:
    bundle = load(args.bundle)
    cases = [c for c in bundle["cases"] if isinstance(c, dict)]
    answers = harvest(Path(args.answers), {str(c["case_id"]) for c in cases})
    to_score: list[Obj] = [
        {"case_id": str(c["case_id"]), "answer": answers[str(c["case_id"])], "finish_reason": None}
        for c in cases
        if str(c["case_id"]) in answers
    ]
    scored_by_id = {str(res["case_id"]): res for res in score_batch(args.bundle, to_score)}
    by_cat: dict[str, list[bool]] = defaultdict(list)
    fails: list[str] = []
    rows: list[Obj] = []
    for case in cases:
        cid = str(case["case_id"])
        answer = answers.get(cid)
        passed = False
        if answer is not None:
            score = scored_by_id[cid]
            passed = score["quality_state"] == "pass"
            if not passed:
                failed_rules = ",".join(
                    str(r["rule"]) for r in score["rule_results"] if not r["passed"]
                )
                fails.append(f"  FAIL {cid}: " + failed_rules[:80])
        else:
            fails.append(f"  MISSING {cid}")
        by_cat[str(case["category"])].append(passed)
        rows.append({"case_id": cid, "category": case["category"], "answer": answer, "pass": passed})
    print(f"== {args.label} ({len(answers)}/{len(cases)} answers found)")
    total = 0
    for cat in sorted(by_cat):
        total += sum(by_cat[cat])
        print(f"{cat:<16}{sum(by_cat[cat]):>3} / {len(by_cat[cat])}")
    pct = (total / len(cases)) if cases else 0.0
    print(f"{'TOTAL':<16}{total:>3} / {len(cases)}  ({pct:.1%})")
    print("\n".join(fails))
    if args.out:
        Path(args.out).write_text(
            "\n".join(json.dumps(r, ensure_ascii=False) for r in rows) + "\n",
            encoding="utf-8",
        )
    return 0


def main(argv: list[str]) -> int:
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = p.add_subparsers(dest="cmd", required=True)
    e = sub.add_parser("export")
    e.add_argument("--bundle", default="zh-core")
    e.add_argument("--out", required=True)
    s = sub.add_parser("score")
    s.add_argument("--bundle", default="zh-core")
    s.add_argument("--answers", required=True, help="file holding the transcript or the JSON answer object")
    s.add_argument("--label", default="model")
    s.add_argument("--out", default=None, help="write per-case results as JSONL")
    args = p.parse_args(argv)
    return cmd_export(args) if args.cmd == "export" else cmd_score(args)


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
