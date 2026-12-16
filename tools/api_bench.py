"""Score a hosted OpenAI-compatible chat model on a benchmark bundle with the real Go scorer.

Quick cross-model comparison only: answers are NOT sealed evidence. Run directly from repo root:

    export MY_KEY=...   # the key is read from this env var, never from argv
    python3 tools/api_bench.py \
        --base-url https://api.example.com/v1 --model some-model --api-key-env MY_KEY
"""

from __future__ import annotations

import argparse
import json
import os
import re
import shutil
import subprocess
import sys
import time
import urllib.error
import urllib.request
from collections import defaultdict
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from typing import Any

Json = Any
Obj = dict[str, Any]

REPO_ROOT = Path(__file__).resolve().parent.parent
BENCHMARKS_DIR = REPO_ROOT / "benchmarks"

RETRY_STATUS = {408, 409, 425, 429, 500, 502, 503, 504}
THINK_BLOCK = re.compile(r"<think>.*?</think>", re.DOTALL)


def parse_args(argv: list[str]) -> argparse.Namespace:
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("--base-url", required=True, help="API root, e.g. https://host/v1 (POSTs to /chat/completions)")
    p.add_argument("--model", required=True)
    p.add_argument("--api-key-env", required=True, help="name of the env var holding the API key")
    p.add_argument("--bundle", default="zh-core", help="registered bundle name or local bundle JSON path")
    p.add_argument("--reasoning", action="store_true", help="use the bundle's larger reasoning token budget")
    p.add_argument("--max-tokens", type=int, default=None, help="override completion token budget")
    p.add_argument("--temperature", type=float, default=0.0)
    p.add_argument("--extra-body", default="{}", help='JSON merged into the request, e.g. \'{"enable_thinking":false}\'')
    p.add_argument("--concurrency", type=int, default=4)
    p.add_argument("--timeout", type=float, default=300.0)
    p.add_argument("--retries", type=int, default=4)
    p.add_argument("--limit", type=int, default=None, help="only run the first N cases (smoke check)")
    p.add_argument("--out", type=Path, default=None, help="write per-case answers and scores as JSONL")
    return p.parse_args(argv)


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


def load_bundle(name: str) -> Obj:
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


def token_budget(args: argparse.Namespace) -> int:
    """Budget precedence: --max-tokens, then the catalog's execution_hints, then 1024."""
    if args.max_tokens is not None:
        return int(args.max_tokens)
    entry = catalog_entry(args.bundle) or {}
    hints = entry.get("execution_hints")
    hints = hints if isinstance(hints, dict) else {}
    key = "reasoning_max_tokens" if args.reasoning else "default_max_tokens"
    value = hints.get(key)
    return int(value) if isinstance(value, int) and not isinstance(value, bool) else 1024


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


def request_once(args: argparse.Namespace, key: str, prompt: str, budget: int) -> tuple[str, str | None]:
    body: Obj = {
        "model": args.model,
        "messages": [{"role": "user", "content": prompt}],
        "temperature": args.temperature,
        "max_tokens": budget,
        "stream": False,
    }
    body.update(json.loads(args.extra_body))
    req = urllib.request.Request(
        args.base_url.rstrip("/") + "/chat/completions",
        data=json.dumps(body).encode("utf-8"),
        headers={"Content-Type": "application/json", "Authorization": f"Bearer {key}"},
        method="POST",
    )
    with urllib.request.urlopen(req, timeout=args.timeout) as resp:
        payload = json.loads(resp.read().decode("utf-8"))
    choice = payload["choices"][0]
    content = choice.get("message", {}).get("content") or ""
    return THINK_BLOCK.sub("", content).strip(), choice.get("finish_reason")


def ask(args: argparse.Namespace, key: str, prompt: str, budget: int) -> tuple[str, str | None, str | None]:
    """Return (answer, finish_reason, error). Retries transient HTTP and network failures."""
    error = "unknown"
    for attempt in range(args.retries + 1):
        try:
            answer, finish = request_once(args, key, prompt, budget)
            return answer, finish, None
        except urllib.error.HTTPError as exc:
            error = f"http_{exc.code}"
            if exc.code not in RETRY_STATUS:
                return "", None, error
        except (urllib.error.URLError, TimeoutError, KeyError, IndexError, json.JSONDecodeError) as exc:
            error = type(exc).__name__
        time.sleep(min(2.0**attempt, 30.0))
    return "", None, error


def fetch_case(
    args: argparse.Namespace, key: str, case: Obj, budget: int
) -> tuple[Obj, str, str | None, str | None]:
    answer, finish, error = ask(args, key, str(case["prompt"]), budget)
    return case, answer, finish, error


def score_responses(
    bundle_spec: str, fetched: list[tuple[Obj, str, str | None, str | None]]
) -> list[Obj]:
    to_score: list[Obj] = [
        {"case_id": str(case["case_id"]), "answer": answer, "finish_reason": finish}
        for case, answer, finish, error in fetched
        if error is None
    ]
    scored_iter = iter(score_batch(bundle_spec, to_score))
    rows: list[Obj] = []
    for case, answer, finish, error in fetched:
        if error is not None:
            rows.append(
                {
                    "case_id": case["case_id"],
                    "category": case["category"],
                    "answer": "",
                    "error": error,
                    "state": "error",
                }
            )
            continue
        score = next(scored_iter)
        failed = [r["rule"] for r in score["rule_results"] if not r["passed"]]
        rows.append(
            {
                "case_id": case["case_id"],
                "category": case["category"],
                "answer": answer,
                "finish_reason": finish,
                "state": score["quality_state"],
                "failed_rules": failed,
            }
        )
    return rows


def summarize(rows: list[Obj]) -> None:
    by_cat: dict[str, list[Obj]] = defaultdict(list)
    for row in rows:
        by_cat[str(row["category"])].append(row)
    total = 0
    for cat in sorted(by_cat):
        passed = sum(1 for r in by_cat[cat] if r["state"] == "pass")
        total += passed
        print(f"{cat:<16}{passed:>3} / {len(by_cat[cat])}")
    errors = sum(1 for r in rows if r["state"] == "error")
    pct = (total / len(rows)) if rows else 0.0
    print(f"{'TOTAL':<16}{total:>3} / {len(rows)}  ({pct:.1%}); request errors: {errors}")
    for row in rows:
        if row["state"] != "pass":
            detail = row.get("error") or ",".join(map(str, row.get("failed_rules") or []))[:80]
            print(f"  FAIL {row['case_id']}: {detail}")


def main(argv: list[str]) -> int:
    args = parse_args(argv)
    key = os.environ.get(args.api_key_env, "")
    if not key:
        print(f"env var {args.api_key_env} is empty or unset", file=sys.stderr)
        return 2
    bundle = load_bundle(args.bundle)
    cases: list[Obj] = [c for c in bundle["cases"] if isinstance(c, dict)]
    cases = cases[: args.limit] if args.limit else cases
    budget = token_budget(args)
    print(f"model={args.model} bundle={bundle.get('bundle_id')} cases={len(cases)} max_tokens={budget}", file=sys.stderr)
    with ThreadPoolExecutor(max_workers=max(1, args.concurrency)) as pool:
        fetched = list(pool.map(lambda c: fetch_case(args, key, c, budget), cases))
    rows = score_responses(args.bundle, fetched)
    summarize(rows)
    if args.out:
        args.out.write_text("\n".join(json.dumps(r, ensure_ascii=False) for r in rows) + "\n", encoding="utf-8")
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
