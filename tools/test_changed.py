#!/usr/bin/env python3
"""Compute Go reverse-dependency test scope and run fast L0 targeted checks."""

from __future__ import annotations

import argparse
from collections import deque
from dataclasses import dataclass
import fnmatch
import json
import os
from pathlib import Path
import re
import subprocess
import sys
from typing import Literal

REPO_ROOT = Path(__file__).resolve().parents[1]
RUFF_CMD = ["uvx", "ruff==0.17.3", "check", "--target-version", "py315", "--line-length", "100", "--select", "E9,F403,F63,F7,F811,F82,B006,B012,B023,PLE"]
FastPath = Literal["none", "release_version_only", "engines_verified_only", "docs_only"]
ScopeValue = bool | str | list[str]
type JsonData = str | int | float | bool | None | list[JsonData] | dict[str, JsonData]
GOVERNANCE_DOCS = frozenset({"MAINTENANCE.md", "AGENTS.md", "DESIGN.md", "CONTRIBUTING.md", "README.md", "README.zh-CN.md", "studio/README.md", "tools/README.md", "benchmarks/README.md", "report/glossary.md"})
_DOCS_ONLY_EXCLUDED_PREFIXES = ("internal/", "cmd/", "schemas/", "engines/", "studio/internal/", "studio/tests/")
FULL_CI_FILES = frozenset({"go.mod", "go.sum", "assets_embed.go", ".github/workflows/studio-check.yml", "mise.toml"})
CORE_L2_DIRS = frozenset({"matrix", "analysis", "runtime", "platforms", "progress", "store", "evidence", "provisioning", "preparation", "reporting", "cleanup"})
STUDIO_L2_DIRS = frozenset({"core", "remote", "mcp", "remotenode"})
RACE_TRIGGER_PREFIXES = ("internal/hostlock/", "internal/localnode/", "internal/store/", "internal/runtime/", "studio/internal/remotenode/", "studio/internal/remote/", "studio/cmd/inferyardd/")
RACE_CORE_PREFIXES = ("./internal/evidence", "./internal/hostlock", "./internal/localnode", "./internal/logging", "./internal/runtime", "./internal/store")
RACE_STUDIO_PREFIXES = ("./cmd/inferyardd", "./internal/core", "./internal/mcp", "./internal/remote", "./internal/remotenode")
FULL_RACE_STUDIO_PKGS = (".", "./cmd/inferyardd", "./internal/core/...", "./internal/design/...", "./internal/desktop", "./internal/dots", "./internal/inferyard", "./internal/l10n", "./internal/mcp", "./internal/pages", "./internal/pages/widgets", "./internal/remote", "./internal/remotenode")
WIN_CORE_PREFIXES = ("./cmd/inferyard", "./internal/catalog", "./internal/community", "./internal/config", "./internal/dimahome", "./internal/evidence", "./internal/fileio", "./internal/hostlock", "./internal/localnode", "./internal/logging", "./internal/platforms", "./internal/preparation", "./internal/provisioning", "./internal/runtime", "./internal/store", "./internal/supervisor")
WIN_STUDIO_PREFIXES = ("./cmd/inferyardd", "./internal/core", "./internal/design", "./internal/dots", "./internal/icons", "./internal/l10n", "./internal/pages", "./internal/remotenode")
ALL_PYTHON_TEST_DIRS = ("scripts", "studio/scripts", "studio/tests/ui", "tools")
ALL_ENGINE_TRACKS = ("llama-cpp-prism", "llama-cpp-prism-win", "llama-cpp-upstream", "mlx-lm", "ninfer", "omlx", "polystrata", "splash", "strata", "vllm")
_ENGINE_DOMAINS = ("internal/engine/", "internal/adapters/", "internal/engines/", "internal/provisioning/", "tools/engine_gate/")
_ENGINE_NAME_RULES: tuple[tuple[tuple[str, ...], tuple[str, ...]], ...] = (
    (("splash",), ("splash",)), (("mlxlm", "mlx_vlm"), ("mlx-lm",)), (("omlx",), ("omlx",)),
    (("vllm",), ("vllm",)), (("polystrata",), ("polystrata",)), (("strata",), ("strata", "polystrata")),
    (("ninfer",), ("ninfer",)), (("llamacpp", "prism", "llama_compat"), ("llama-cpp-upstream", "llama-cpp-prism", "llama-cpp-prism-win")),
)
_PROVISIONING_SHARED = frozenset({"engine_catalog.go", "engine_prepare.go", "managed_runtime.go", "python_venv.go"})
_CROSS_PREFIXES = ("studio/cmd/", "studio/internal/desktop/", "internal/platforms/", "internal/supervisor/", "internal/osenv/")
_PY_DIR_PREFIXES = (("scripts/", "scripts"), ("studio/scripts/", "studio/scripts"), ("studio/tests/ui/", "studio/tests/ui"), ("tools/", "tools"))
_DATA_ONLY_PREFIXES = ("models/", "benchmarks/", "internal/embedded/models/", "internal/embedded/benchmarks/")
_MODEL_DATA_CORE_PKGS = ("./internal/catalog", "./internal/community", "./internal/embedded", "./internal/governance", "./internal/platforms", "./internal/scoring")
_BENCH_DATA_CORE_PKGS = ("./internal/agentbench", "./internal/bundles", "./internal/contracts/canonicaljson", "./internal/embedded", "./internal/governance", "./internal/osenv", "./internal/reporting", "./internal/runtime", "./internal/scoring")
_CONTRACT_SEED_RULES = (("schemas/", False, ("internal/contracts/schemas", "internal/embedded")), ("benchmarks/", True, ("internal/bundles", "internal/embedded")), ("models/", True, ("internal/catalog", "internal/embedded")))
_GO_SKIP_PARTS = frozenset({".git", "build", "dist", "testdata", "node_modules", "__pycache__"})
_MOD_PATH_RE = re.compile(r"^module\s+(\S+)", re.MULTILINE)
_IMPORT_BLOCK_RE = re.compile(r"\bimport\s*\((.*?)\)", re.DOTALL)
_IMPORT_SINGLE_RE = re.compile(r'^\s*import\s+(?:[A-Za-z0-9_.]+\s+)?"([^"]+)"', re.MULTILINE)
_QUOTED_STR_RE = re.compile(r'"([^"]+)"')
_EMBED_LINE_RE = re.compile(r"^//go:embed\s+(.+)$", re.MULTILINE)
_EMBED_TOKEN_RE = re.compile(r'"([^"]+)"|`([^`]+)`|(\S+)')
_ZERO_SHA = "0" * 40


@dataclass(frozen=True)
class GoPackageNode:
    import_path: str
    scope: Literal["core", "studio"]
    rel_pkg: str
    rel_dir: str
    imports: tuple[str, ...]
    embed_files: tuple[str, ...]
    embed_patterns: tuple[str, ...]


@dataclass(frozen=True)
class GoDependencyGraph:
    nodes: dict[str, GoPackageNode]
    reverse_deps: dict[str, tuple[str, ...]]
    dir_to_import: dict[str, str]


@dataclass(frozen=True)
class ScopePlan:
    full_ci: bool = False
    fast_path: FastPath = "none"
    run_pluvy: bool = False
    run_core: bool = False
    core_pkgs: tuple[str, ...] = ()
    core_l2_pkgs: tuple[str, ...] = ()
    run_studio: bool = False
    studio_pkgs: tuple[str, ...] = ()
    studio_l2_pkgs: tuple[str, ...] = ()
    run_studio_e2e: bool = False
    run_python: bool = False
    python_test_dirs: tuple[str, ...] = ()
    run_contracts: bool = False
    run_governance: bool = False
    run_version: bool = False
    run_race: bool = False
    race_core_pkgs: tuple[str, ...] = ()
    race_studio_pkgs: tuple[str, ...] = ()
    run_cross: bool = False
    run_windows: bool = False
    win_core_pkgs: tuple[str, ...] = ()
    win_studio_pkgs: tuple[str, ...] = ()
    win_install: bool = False
    engine_tracks: tuple[str, ...] = ()

    def to_dict(self) -> dict[str, ScopeValue]:
        return {
            "full_ci": self.full_ci, "fast_path": self.fast_path, "run_pluvy": self.run_pluvy,
            "run_core": self.run_core, "core_pkgs": list(self.core_pkgs), "core_l2_pkgs": list(self.core_l2_pkgs),
            "run_studio": self.run_studio, "studio_pkgs": list(self.studio_pkgs), "studio_l2_pkgs": list(self.studio_l2_pkgs), "run_studio_e2e": self.run_studio_e2e,
            "run_python": self.run_python, "python_test_dirs": list(self.python_test_dirs),
            "run_contracts": self.run_contracts, "run_governance": self.run_governance, "run_version": self.run_version,
            "run_race": self.run_race, "race_core_pkgs": list(self.race_core_pkgs), "race_studio_pkgs": list(self.race_studio_pkgs),
            "run_cross": self.run_cross, "run_windows": self.run_windows, "win_core_pkgs": list(self.win_core_pkgs),
            "win_studio_pkgs": list(self.win_studio_pkgs), "win_install": self.win_install, "engine_tracks": list(self.engine_tracks),
        }


def _scope_and_rel_pkg(rel_dir: str) -> tuple[Literal["core", "studio"], str]:
    if rel_dir == "studio" or rel_dir.startswith("studio/"):
        sub = "." if rel_dir == "studio" else rel_dir[len("studio/") :]
        return "studio", "." if sub == "." else f"./{sub}"
    return "core", "." if rel_dir == "." else f"./{rel_dir}"


def _str_list(raw: dict[str, str | list[str]], key: str) -> list[str]:
    val = raw.get(key)
    return [item for item in val if isinstance(item, str)] if isinstance(val, list) else []


def _parse_go_list_nodes(repo_root: Path, raw: str) -> list[GoPackageNode]:
    root, decoder, nodes, idx, end = repo_root.resolve(), json.JSONDecoder(), [], 0, len(raw)
    while idx < end:
        while idx < end and raw[idx].isspace():
            idx += 1
        if idx >= end:
            break
        obj, idx = decoder.raw_decode(raw, idx)
        if not isinstance(obj, dict) or not isinstance(obj.get("ImportPath"), str) or not isinstance(obj.get("Dir"), str):
            continue
        try:
            rel_dir = Path(obj["Dir"]).resolve().relative_to(root).as_posix()
        except ValueError:
            continue
        imports = {d for f in ("Imports", "TestImports", "XTestImports") for d in _str_list(obj, f)}
        nodes.append(GoPackageNode(obj["ImportPath"], *_scope_and_rel_pkg(rel_dir), rel_dir, tuple(sorted(imports)), tuple(sorted(_str_list(obj, "EmbedFiles"))), tuple(sorted(_str_list(obj, "EmbedPatterns")))))
    return nodes


def _build_graph_from_nodes(nodes: list[GoPackageNode]) -> GoDependencyGraph:
    by_import = {n.import_path: n for n in nodes}
    rev: dict[str, set[str]] = {imp: set() for imp in by_import}
    for imp, node in by_import.items():
        for dep in node.imports:
            if dep in rev and dep != imp:
                rev[dep].add(imp)
    return GoDependencyGraph(by_import, {k: tuple(sorted(v)) for k, v in rev.items()}, {n.rel_dir: imp for imp, n in by_import.items()})


def _build_go_reverse_graph_python(repo_root: Path) -> GoDependencyGraph:
    go_mod = repo_root / "go.mod"
    mod_match = _MOD_PATH_RE.search(go_mod.read_text(encoding="utf-8", errors="ignore")) if go_mod.is_file() else None
    if mod_match is None:
        return GoDependencyGraph({}, {}, {})
    mod_path = mod_match.group(1)
    pkg_imports, pkg_embeds, pkg_rel_dirs = dict[str, set[str]](), dict[str, set[str]](), dict[str, str]()
    for go_file in list(repo_root.glob("*.go")) + [p for d in ("internal", "cmd", "studio") if (repo_root / d).is_dir() for p in (repo_root / d).rglob("*.go")]:
        rel_file = go_file.relative_to(repo_root).as_posix()
        if rel_file.startswith("studio/tests/") or any(p in _GO_SKIP_PARTS for p in rel_file.split("/")):
            continue
        rel_dir = go_file.parent.relative_to(repo_root).as_posix()
        imp_path = mod_path if rel_dir == "." else f"{mod_path}/{rel_dir}"
        pkg_rel_dirs[imp_path] = rel_dir
        imps, embeds = pkg_imports.setdefault(imp_path, set()), pkg_embeds.setdefault(imp_path, set())
        text = go_file.read_text(encoding="utf-8", errors="ignore")
        raw_imps = [e for blk in _IMPORT_BLOCK_RE.findall(text) for e in _QUOTED_STR_RE.findall(blk)] + _IMPORT_SINGLE_RE.findall(text)
        imps.update(e for e in raw_imps if e == mod_path or e.startswith(f"{mod_path}/"))
        for line in _EMBED_LINE_RE.findall(text):
            embeds.update(t[0] or t[1] or t[2] for t in _EMBED_TOKEN_RE.findall(line) if t[0] or t[1] or t[2])
    return _build_graph_from_nodes([GoPackageNode(imp, *_scope_and_rel_pkg(rd), rd, tuple(sorted(pkg_imports[imp])), (), tuple(sorted(pkg_embeds[imp]))) for imp, rd in sorted(pkg_rel_dirs.items())])


def build_go_reverse_graph(repo_root: Path, *, use_go_list: bool = True) -> GoDependencyGraph:
    if not use_go_list:
        return _build_go_reverse_graph_python(repo_root)
    commands = [
        (["go", "list", "-json", *pats] if prefix is None else ["go", "-C", prefix, "list", "-json", *pats])
        for prefix, base in ((None, repo_root), ("studio", repo_root / "studio")) if base.is_dir()
        for pats in ([p for ok, p in ((any(base.glob("*.go")), "."), ((base / "internal").is_dir(), "./internal/..."), ((base / "cmd").is_dir(), "./cmd/...")) if ok],) if pats
    ]
    if not commands:
        return _build_go_reverse_graph_python(repo_root)
    all_nodes: list[GoPackageNode] = []
    for cmd in commands:
        try:
            proc = subprocess.run(cmd, cwd=repo_root, capture_output=True, text=True, check=False)
        except OSError:
            return _build_go_reverse_graph_python(repo_root)
        if proc.returncode != 0:
            return _build_go_reverse_graph_python(repo_root)
        all_nodes.extend(_parse_go_list_nodes(repo_root, proc.stdout))
    return _build_graph_from_nodes(all_nodes)


def _node_matches_embed(node: GoPackageNode, rel: str) -> bool:
    if node.rel_dir == ".":
        rel_in_pkg = rel
    elif rel.startswith(f"{node.rel_dir}/"):
        rel_in_pkg = rel[len(node.rel_dir) + 1 :]
    else:
        return False
    return rel_in_pkg in node.embed_files or any(
        fnmatch.fnmatch(rel_in_pkg, pat) or rel_in_pkg == norm or rel_in_pkg.startswith(f"{norm}/")
        for raw_pat in node.embed_patterns for pat in (raw_pat[4:] if raw_pat.startswith("all:") else raw_pat,) for norm in (pat.rstrip("/"),)
    )


def resolve_affected_packages(graph: GoDependencyGraph, seeds: set[str]) -> tuple[list[str], list[str]]:
    visited = {s for s in seeds if s in graph.nodes}
    queue: deque[str] = deque(sorted(visited))
    while queue:
        for dep in graph.reverse_deps.get(queue.popleft(), ()):
            if dep not in visited:
                visited.add(dep)
                queue.append(dep)
    return sorted({graph.nodes[i].rel_pkg for i in visited if graph.nodes[i].scope == "core" and graph.nodes[i].rel_pkg != "."}), sorted({graph.nodes[i].rel_pkg for i in visited if graph.nodes[i].scope == "studio"})


def _matches_pkg_group(pkg: str, prefixes: tuple[str, ...]) -> bool:
    return any(pkg == prefix or pkg.startswith(f"{prefix}/") for prefix in prefixes)


def detect_changed_files(repo_root: Path, base: str | None) -> list[str]:
    files: set[str] = set()
    if base:
        proc = subprocess.run(["git", "diff", "--no-renames", "--name-only", base, "HEAD"], cwd=repo_root, capture_output=True, text=True, check=False)
        if proc.returncode != 0:
            raise RuntimeError(proc.stderr.strip() or f"git diff {base} failed")
        files.update(line.strip() for line in proc.stdout.splitlines() if line.strip())
    else:
        for cmd in (["git", "diff", "--no-renames", "--name-only", "HEAD"], ["git", "ls-files", "--others", "--exclude-standard"]):
            proc = subprocess.run(cmd, cwd=repo_root, capture_output=True, text=True, check=False)
            if proc.returncode == 0:
                files.update(line.strip() for line in proc.stdout.splitlines() if line.strip())
    return sorted(files)


def _extract_manifest_tracks(raw: str) -> tuple[dict[str, JsonData], dict[str, set[str]], dict[str, JsonData], str] | None:
    try:
        doc: JsonData = json.loads(raw)
    except ValueError:
        return None
    if not isinstance(doc, dict):
        return None
    tracks, rt_refs = dict[str, JsonData](), dict[str, set[str]]()
    rel_groups = [fam["releases"] for fam in doc["engines"].values() if isinstance(fam, dict) and isinstance(fam.get("releases"), list)] if isinstance(doc.get("engines"), dict) else ([doc["releases"]] if isinstance(doc.get("releases"), list) else [])
    for rels in rel_groups:
        for rel in rels:
            if isinstance(rel, dict) and isinstance(t := rel.get("track"), str) and t.strip():
                tid = t.strip()
                tracks[tid] = rel
                rt_refs[tid] = {r for b in (rel.get("builds") if isinstance(rel.get("builds"), list) else []) if isinstance(b, dict) for r in (b.get("runtime_refs") if isinstance(b.get("runtime_refs"), list) else []) if isinstance(r, str)}
    shared = doc.get("shared_runtimes")
    return tracks, rt_refs, shared if isinstance(shared, dict) else {}, str(doc.get("mirror_base") or "")


def _diff_verified_engine_tracks(repo_root: Path, base_ref: str | None) -> set[str]:
    manifest = repo_root / "engines/verified.json"
    if not manifest.is_file() or (cur := _extract_manifest_tracks(manifest.read_text(encoding="utf-8", errors="ignore"))) is None or not cur[0]:
        return set(ALL_ENGINE_TRACKS)
    cur_tracks, cur_refs, cur_shared, cur_mirror = cur
    ref = (base_ref or "").strip()
    if not ref or ref == _ZERO_SHA:
        return set(cur_tracks)
    try:
        proc = subprocess.run(["git", "show", f"{ref}:engines/verified.json"], cwd=repo_root, capture_output=True, text=True, check=False)
    except OSError:
        return set(cur_tracks)
    if proc.returncode != 0 or (base := _extract_manifest_tracks(proc.stdout)) is None or cur_mirror != base[3]:
        return set(cur_tracks)
    base_tracks, base_refs, base_shared, _ = base
    changed = {t for t in set(cur_tracks) | set(base_tracks) if cur_tracks.get(t) != base_tracks.get(t)}
    if changed_rts := {k for k in set(cur_shared) | set(base_shared) if cur_shared.get(k) != base_shared.get(k)}:
        changed.update(t for m in (cur_refs, base_refs) for t, refs in m.items() if refs & changed_rts)
    return changed


def detect_engine_tracks(changed: list[str], *, repo_root: Path | None = None, base_ref: str | None = None) -> list[str]:
    tracks: set[str] = set()
    for rel in changed:
        name = Path(rel).name.lower()
        if rel == "engines/verified.json" and repo_root is not None:
            tracks.update(_diff_verified_engine_tracks(repo_root, base_ref))
        elif rel.startswith(_ENGINE_DOMAINS):
            hit = next((mapped for needles, mapped in _ENGINE_NAME_RULES if any(n in name for n in needles)), None)
            if hit is not None:
                tracks.update(hit)
            elif rel.startswith("internal/provisioning/"):
                if name in _PROVISIONING_SHARED:
                    tracks.update(ALL_ENGINE_TRACKS)
            elif not (rel.startswith("internal/adapters/") and name.startswith("lab")):
                tracks.update(ALL_ENGINE_TRACKS)
        elif rel.startswith("internal/embedded/data/local_engine/") and "mlx" in name:
            tracks.add("mlx-lm")
        elif rel.startswith("internal/enginecatalog/"):
            tracks.update(ALL_ENGINE_TRACKS)
    return sorted(tracks)


def _full_scope_plan(engine_tracks: tuple[str, ...]) -> ScopePlan:
    return ScopePlan(True, "none", True, True, ("./internal/...", "./cmd/..."), (), True, (".", "./internal/...", "./cmd/inferyardd"), (), True, True, ALL_PYTHON_TEST_DIRS, True, True, True, True, RACE_CORE_PREFIXES, FULL_RACE_STUDIO_PKGS, True, True, WIN_CORE_PREFIXES, WIN_STUDIO_PREFIXES, True, engine_tracks)


def _needs_go_graph(changed: list[str]) -> bool:
    return any((rel.endswith(".go") and not rel.startswith("studio/tests/")) or rel.startswith(("internal/", "cmd/", "schemas/", "benchmarks/", "models/", "engines/")) or (rel.startswith("studio/") and not rel.startswith(("studio/scripts/", "studio/tests/", "studio/README.md"))) for rel in changed)


def compute_scope_plan(repo_root: Path, changed: list[str] | None, *, force_full: bool = False, scope_only: bool = False, graph: GoDependencyGraph | None = None, base_ref: str | None = None) -> ScopePlan:
    if force_full or changed is None:
        return _full_scope_plan(ALL_ENGINE_TRACKS)
    if not changed:
        return ScopePlan()
    changed_set = set(changed)
    if any(rel in FULL_CI_FILES or rel.startswith(".pluvy/") for rel in changed_set):
        return _full_scope_plan(ALL_ENGINE_TRACKS if ({"go.mod", "go.sum"} & changed_set) else tuple(detect_engine_tracks(changed, repo_root=repo_root, base_ref=base_ref)))
    if "studio/VERSION" in changed_set and changed_set.issubset({"studio/VERSION", "CHANGELOG.md"}):
        return ScopePlan(fast_path="release_version_only", run_version=True)
    if changed_set == {"engines/verified.json"}:
        return ScopePlan(fast_path="engines_verified_only", run_contracts=True, engine_tracks=tuple(sorted(_diff_verified_engine_tracks(repo_root, base_ref))))
    if all(rel.endswith(".md") and not rel.startswith(_DOCS_ONLY_EXCLUDED_PREFIXES) for rel in changed_set):
        return ScopePlan(fast_path="docs_only", run_core=bool(changed_set & GOVERNANCE_DOCS), core_pkgs=("./internal/governance",) if (changed_set & GOVERNANCE_DOCS) else (), run_governance=True)
    if all(rel.startswith(_DATA_ONLY_PREFIXES) and not rel.endswith((".go", ".py", ".sh", ".ps1")) for rel in changed_set):
        has_m = any(rel.startswith(("models/", "internal/embedded/models/")) for rel in changed_set)
        has_b = any(rel.startswith(("benchmarks/", "internal/embedded/benchmarks/")) for rel in changed_set)
        pkgs = sorted({*(_MODEL_DATA_CORE_PKGS if has_m else ()), *(_BENCH_DATA_CORE_PKGS if has_b else ())})
        return ScopePlan(run_core=True, core_pkgs=tuple(pkgs), run_studio=has_m, studio_pkgs=("./internal/core", "./internal/pages") if has_m else (), run_contracts=True, run_governance=True)

    resolved_graph = graph if graph is not None else (build_go_reverse_graph(repo_root, use_go_list=not scope_only) if _needs_go_graph(changed) else None)
    seeds, extra_core, extra_studio, extra_win_core, extra_win_studio = set[str](), set[str](), set[str](), set[str](), set[str]()
    core_l2, studio_l2, py_dirs, run_contracts = set[str](), set[str](), set[str](), False

    def seed_dir(rel_dir: str) -> None:
        if resolved_graph is not None and rel_dir in resolved_graph.dir_to_import:
            seeds.add(resolved_graph.dir_to_import[rel_dir])
        else:
            scope, rel_pkg = _scope_and_rel_pkg(rel_dir)
            if scope == "studio":
                extra_studio.add(rel_pkg)
            elif rel_pkg != ".":
                extra_core.add(rel_pkg)

    for rel in changed:
        parts = rel.split("/")
        if rel in GOVERNANCE_DOCS or rel.startswith(("topology/", ".github/workflows/")):
            extra_core.add("./internal/governance")
        if rel.startswith("internal/embedded/data/"):
            seed_dir("internal/embedded")
        for prefix, skip_md, dirs in _CONTRACT_SEED_RULES:
            if rel.startswith(prefix) and not (skip_md and rel.endswith(".md")):
                run_contracts = True
                for target in dirs:
                    seed_dir(target)
        if rel.startswith(("engines/", "studio/internal/l10n/")):
            run_contracts = True
        if py_hit := [target for prefix, target in _PY_DIR_PREFIXES if rel.startswith(prefix)]:
            py_dirs.update(py_hit)
        if rel.endswith((".py", ".sh", ".ps1")) or rel.startswith((".github/workflows/", ".github/actions/")):
            py_dirs.add("tools")
        if rel.startswith("cmd/inferyard/"):
            core_l2.add("./cmd/inferyard")
        elif len(parts) >= 3 and parts[0] == "internal" and parts[1] in CORE_L2_DIRS:
            core_l2.add(f"./internal/{parts[1]}")
        elif len(parts) >= 4 and parts[0] == "studio" and parts[1] == "internal" and parts[2] in STUDIO_L2_DIRS:
            studio_l2.add(f"./internal/{parts[2]}")
        if rel.startswith("studio/resources/"):
            seed_dir("studio")
        if rel.endswith(".go") and not rel.startswith("studio/tests/"):
            parent_dir = Path(rel).parent.as_posix()
            if (resolved_graph is not None and parent_dir in resolved_graph.dir_to_import) or (repo_root / rel).exists():
                seed_dir(parent_dir)
            if rel.endswith("_windows.go"):
                scope, rel_pkg = _scope_and_rel_pkg(parent_dir)
                (extra_win_studio if scope == "studio" else extra_win_core).add(rel_pkg)
            if rel.startswith("studio/") and len(parts) == 2:
                extra_win_studio.add(".")
        if resolved_graph is not None:
            seeds.update(imp for imp, node in resolved_graph.nodes.items() if _node_matches_embed(node, rel))

    core_bfs, studio_bfs = resolve_affected_packages(resolved_graph, seeds) if resolved_graph is not None else ([], [])
    core_pkgs, studio_pkgs = sorted(set(core_bfs) | extra_core), sorted(set(studio_bfs) | extra_studio)
    run_pluvy = any(r.endswith((".go", ".py")) for r in changed)
    run_race = any(r.startswith(RACE_TRIGGER_PREFIXES) for r in changed)
    run_cross = any(r.startswith(_CROSS_PREFIXES) or (r.startswith("studio/") and r.count("/") == 1 and r.endswith(".go")) or r.endswith(("_darwin.go", "_linux.go", "_windows.go")) for r in changed)
    win_install = any(r == "scripts/install.ps1" or (r.startswith("scripts/test_") and r.endswith(".py")) or r.startswith(("studio/scripts/", "studio/tests/ui/")) for r in changed)
    race_core = [p for p in core_pkgs if _matches_pkg_group(p, RACE_CORE_PREFIXES)] if run_race else []
    race_studio = [p for p in studio_pkgs if _matches_pkg_group(p, RACE_STUDIO_PREFIXES)] if run_race else []
    win_core = sorted({p for p in core_pkgs if _matches_pkg_group(p, WIN_CORE_PREFIXES)} | {p for p in extra_win_core if p != "."})
    win_studio = sorted({p for p in studio_pkgs if _matches_pkg_group(p, WIN_STUDIO_PREFIXES)} | extra_win_studio)
    run_studio_e2e = any(r.startswith("studio/tests/e2e/") and not r.endswith(".md") for r in changed)
    run_gov = run_pluvy or ("./internal/governance" in core_pkgs) or any(r.endswith((".sh", ".ps1", ".swift")) for r in changed)
    if not (run_pluvy or core_pkgs or studio_pkgs or run_studio_e2e or py_dirs or run_contracts or run_gov or ("studio/VERSION" in changed_set)):
        core_pkgs, run_gov = ["./internal/governance"], True
    return ScopePlan(
        False, "none", run_pluvy, bool(core_pkgs), tuple(core_pkgs), tuple(sorted(core_l2)),
        bool(studio_pkgs), tuple(studio_pkgs), tuple(sorted(studio_l2)), run_studio_e2e, bool(py_dirs), tuple(sorted(py_dirs)),
        run_contracts, run_gov, "studio/VERSION" in changed_set, run_race, tuple(race_core), tuple(race_studio),
        run_cross, bool(win_core or win_studio or win_install), tuple(win_core), tuple(win_studio),
        win_install, tuple(detect_engine_tracks(changed, repo_root=repo_root, base_ref=base_ref)),
    )


def format_github_output(plan: ScopePlan) -> str:
    return "".join(
        f"{k}={'true' if v else 'false'}\n" if isinstance(v, bool)
        else (f"{k}={' '.join(v)}\n" if isinstance(v, list) else f"{k}={v}\n")
        for k, v in plan.to_dict().items()
    )


def collect_plan(
    repo_root: Path, changed: list[str], full: bool, *, force_full: bool = False, base_ref: str | None = None
) -> tuple[list[tuple[str, list[str], Path]], list[str]]:
    if not changed and not force_full:
        return [], ["No changed files detected."]
    plan = compute_scope_plan(repo_root, changed, force_full=force_full, scope_only=False, base_ref=base_ref)
    py_files = [rel for rel in changed if rel.endswith(".py") and (repo_root / rel).exists()]
    commands: list[tuple[str, list[str], Path]] = []
    short_flag = [] if full else ["-short"]
    for label, enabled, cmd in (
        ("schemas", any(r.startswith("schemas/") for r in changed) or plan.full_ci, ["go", "run", "./cmd/export-schemas", "--check"]),
        ("bundles", any(r.startswith("benchmarks/") and not r.endswith(".md") for r in changed), ["go", "run", "./cmd/inferyard", "bundles", "verify"]),
        ("catalog", any(r.startswith("models/") and not r.endswith(".md") for r in changed), ["go", "run", "./cmd/inferyard", "catalog", "verify"]),
        ("engines", any(r.startswith("engines/") for r in changed), ["go", "run", "./cmd/inferyard", "engine", "verify-catalog", "--file", "engines/verified.json"]),
    ):
        if enabled:
            commands.append((label, cmd, repo_root))
    if plan.core_pkgs:
        commands.append(("go-core", ["go", "test", *short_flag, *plan.core_pkgs], repo_root))
    if plan.studio_pkgs:
        commands.append(("go-studio", ["go", "test", *short_flag, *plan.studio_pkgs], repo_root / "studio"))
    if plan.run_studio_e2e and (not plan.full_ci or full):
        commands.append(("go-studio-e2e", ["go", "test", "-count=1", "-timeout", "10m", "./tests/e2e"], repo_root / "studio"))
    elif (plan.run_studio_e2e or plan.run_studio or any(p != "./internal/governance" for p in plan.core_pkgs)) and (repo_root / "studio/tests/e2e").is_dir():
        commands.append(("go-studio-e2e-compile", ["go", "test", "-c", "-o", os.devnull, "./tests/e2e"], repo_root / "studio"))
    if py_files:
        commands.append(("ruff", [*RUFF_CMD, *py_files], repo_root))
    commands.extend(
        (f"py:{d}", [sys.executable, "-m", "unittest", "discover", "-s", d, "-p", "test_*.py"], repo_root)
        for d in plan.python_test_dirs
    )
    return commands, (["No runnable checks matched changed files (docs/config-only change)."] if not commands and changed else [])


def _write_text_ensure(path: Path, text: str, *, append: bool = False) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("a" if append else "w", encoding="utf-8") as handle:
        handle.write(text)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    for flag, kw in (
        ("--base", {"default": None, "help": "Git base revision"}), ("--full", {"action": "store_true", "help": "Omit -short for L2 tests"}),
        ("--dry-run", {"action": "store_true", "help": "Print commands without running"}), ("--emit-json", {"default": None, "help": "Write ScopePlan JSON (or '-' for stdout)"}),
        ("--scope-only", {"action": "store_true", "help": "Pure-Python ScopePlan without go list"}), ("--force-full", {"action": "store_true", "help": "Fail-closed full CI ScopePlan"}),
        ("--github-output", {"default": None, "help": "Append key=value ScopePlan outputs"}),
    ):
        parser.add_argument(flag, **kw)
    args = parser.parse_args(argv)
    if args.emit_json or args.scope_only or args.github_output:
        changed: list[str] | None = None
        if not args.force_full:
            if args.base is None:
                changed = detect_changed_files(REPO_ROOT, None)
            elif (base_ref := args.base.strip()) and base_ref != _ZERO_SHA:
                try:
                    changed = detect_changed_files(REPO_ROOT, base_ref)
                except RuntimeError as exc:
                    print(f"Unable to resolve base {base_ref}: {exc}; defaulting to full CI scope.", file=sys.stderr)
        plan = compute_scope_plan(REPO_ROOT, changed, force_full=args.force_full, scope_only=args.scope_only, base_ref=args.base)
        if args.github_output:
            _write_text_ensure(Path(args.github_output), format_github_output(plan), append=True)
        payload = json.dumps(plan.to_dict(), indent=2) + "\n"
        if args.emit_json == "-" or (not args.emit_json and not args.github_output):
            sys.stdout.write(payload)
        elif args.emit_json:
            _write_text_ensure(Path(args.emit_json), payload)
        return 0
    changed_list = [] if args.force_full else detect_changed_files(REPO_ROOT, args.base)
    commands, notes = collect_plan(REPO_ROOT, changed_list, args.full, force_full=args.force_full, base_ref=args.base)
    for note in notes:
        print(note)
    for label, cmd, cwd in commands:
        rel_cwd = cwd.relative_to(REPO_ROOT).as_posix() if cwd != REPO_ROOT else "."
        print(f"[{label}] (cwd={rel_cwd}) {' '.join(cmd)}")
        if not args.dry_run and (rc := subprocess.run(cmd, cwd=cwd, check=False).returncode) != 0:
            return rc
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
