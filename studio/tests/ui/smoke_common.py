"""Shared pure-Python helpers for cross-OS native Studio release window smoke runners."""

from __future__ import annotations

import argparse
import json
import os
import re
import subprocess
import sys
import time
from collections.abc import Mapping, Sequence
from dataclasses import dataclass
from pathlib import Path
from typing import Protocol, TypedDict

from ui_runner_common import snapshot_dir_state

EXIT_PASS, EXIT_FAIL, EXIT_SKIPPED_BUSY, EXIT_SKIPPED_OFFLINE = 0, 1, 75, 76

UI_DIR = Path(__file__).resolve().parent
STUDIO_DIR = UI_DIR.parents[1]
REPO_ROOT = UI_DIR.parents[2]

DEFAULT_WINDOW_TITLE = "InferYard Studio"
DEFAULT_LOCALE = "zh-Hans"
DEFAULT_TIMEOUT_SECONDS = 30.0
MAX_ACCESSIBILITY_NODES = 2048
LANDING_PAGE_ID = "overview"
DISABLE_UPDATE_URL = "http://127.0.0.1:1/disabled"

I18N_KEY_PREFIXES: frozenset[str] = frozenset({
    "agent_bench", "app", "benchmarks", "browse", "chart", "chat", "client",
    "common", "community", "core", "dashboard", "desktop", "detail", "dev",
    "device", "downloads", "engine", "engines", "env", "err", "feedback",
    "library", "models", "nav", "nodes", "notif", "onboarding", "overview",
    "reports", "services", "settings", "share_card", "shell", "sidebar",
    "sweep", "tray", "update", "workspace",
})

NON_KEY_TWO_SEGMENT_SUFFIXES: frozenset[str] = frozenset({
    "json", "jsonl", "yaml", "yml", "toml", "txt", "log", "md", "exe", "dmg",
    "pkg", "deb", "rpm", "zip", "gz", "tar", "png", "ico", "icns", "go", "py",
    "sh", "ps1", "bat", "dll", "so", "dylib", "cpp", "hpp", "com", "org", "io",
    "net", "cn", "ai",
})

_URL_RE = re.compile(r"(?:https?|file|inferyard)://\S+", re.IGNORECASE)
_I18N_TOKEN_RE = re.compile(
    r"(?<![A-Za-z0-9_./\\@-])([a-z][a-z0-9_]*(?:\.[a-z][a-z0-9_]*)+)(?![A-Za-z0-9_./\\@-])"
)


class SubprocessRunner(Protocol):
    def __call__(
        self, command: Sequence[str], /, *, capture_output: bool = False, text: bool = False,
        timeout: float | None = None, env: Mapping[str, str] | None = None,
        cwd: Path | None = None, check: bool = False,
    ) -> subprocess.CompletedProcess[str]: ...


class DriverNavStepDict(TypedDict):
    page_id: str
    trigger_label: str
    expected_markers: list[str]
    is_tab: bool


class DriverNavPlanDict(TypedDict):
    locale: str
    landing_page_id: str
    required_landing_controls: list[str]
    steps: list[DriverNavStepDict]


class PageReportDict(TypedDict):
    page: str
    ok: bool
    control_count: int
    missing_markers: list[str]
    leaked_i18n_keys: list[str]
    errors: list[str]


class SmokeRunReportDict(TypedDict):
    suite: str
    platform: str
    status: str
    exit_code: int
    binary: str
    locale: str
    elapsed_seconds: float
    window_title: str
    accessible_node_count: int
    sample_nodes: list[str]
    leaked_i18n_keys: list[str]
    pages_visited: list[str]
    pages: list[PageReportDict]
    host_inferyard_unchanged: bool
    leftover_pids: list[int]
    accessibility_mode: str
    reason: str


@dataclass(frozen=True)
class ReleaseBinaryCheck:
    ok: bool
    help_returncode: int
    debug_ui_returncode: int
    error: str = ""


@dataclass(frozen=True)
class IsolatedSmokeEnv:
    run_dir: Path
    home: Path
    workspace: Path
    host_lock_dir: Path
    node_state_dir: Path
    settings_path: Path
    env: dict[str, str]


@dataclass(frozen=True)
class HostInferyardSnapshot:
    path: Path
    existed: bool
    entries: dict[str, str]


@dataclass(frozen=True)
class SmokeNavStep:
    page_id: str
    trigger_label: str
    expected_markers: tuple[str, ...]
    is_tab: bool = False


@dataclass(frozen=True)
class SmokeNavigationPlan:
    locale: str
    landing_page_id: str
    required_landing_controls: tuple[str, ...]
    steps: tuple[SmokeNavStep, ...]

    def to_driver_dict(self) -> DriverNavPlanDict:
        return {
            "locale": self.locale, "landing_page_id": self.landing_page_id,
            "required_landing_controls": list(self.required_landing_controls),
            "steps": [{"page_id": s.page_id, "trigger_label": s.trigger_label, "expected_markers": list(s.expected_markers), "is_tab": s.is_tab} for s in self.steps],
        }


@dataclass(frozen=True)
class PageSnapshot:
    page: str
    control_count: int
    unique_texts: tuple[str, ...]
    invoked: bool = True
    error: str = ""


@dataclass(frozen=True)
class PageEvaluation:
    page: str
    ok: bool
    control_count: int
    missing_markers: tuple[str, ...]
    leaked_i18n_keys: tuple[str, ...]
    errors: tuple[str, ...]

    def to_json_dict(self) -> PageReportDict:
        return {"page": self.page, "ok": self.ok, "control_count": self.control_count, "missing_markers": list(self.missing_markers), "leaked_i18n_keys": list(self.leaked_i18n_keys), "errors": list(self.errors)}


@dataclass(frozen=True)
class SessionEvaluation:
    ok: bool
    window_title_matched: bool
    node_count: int
    pages_visited: tuple[str, ...]
    page_results: tuple[PageEvaluation, ...]
    leaked_i18n_keys: tuple[str, ...]
    errors: tuple[str, ...]


@dataclass(frozen=True)
class TreeEvaluation:
    ok: bool
    window_title_matched: bool
    node_count: int
    leaked_i18n_keys: tuple[str, ...]
    errors: tuple[str, ...]


@dataclass(frozen=True)
class SmokeRunReport:
    suite: str
    platform: str
    status: str
    exit_code: int
    binary: str
    locale: str
    elapsed_seconds: float
    window_title: str = ""
    accessible_node_count: int = 0
    sample_nodes: tuple[str, ...] = ()
    leaked_i18n_keys: tuple[str, ...] = ()
    pages_visited: tuple[str, ...] = ()
    page_results: tuple[PageEvaluation, ...] = ()
    host_inferyard_unchanged: bool = True
    leftover_pids: tuple[int, ...] = ()
    accessibility_mode: str = ""
    reason: str = ""

    def to_json_dict(self) -> SmokeRunReportDict:
        return {
            "suite": self.suite, "platform": self.platform, "status": self.status, "exit_code": self.exit_code,
            "binary": self.binary, "locale": self.locale, "elapsed_seconds": round(self.elapsed_seconds, 3),
            "window_title": self.window_title, "accessible_node_count": self.accessible_node_count,
            "sample_nodes": list(self.sample_nodes), "leaked_i18n_keys": list(self.leaked_i18n_keys),
            "pages_visited": list(self.pages_visited), "pages": [r.to_json_dict() for r in self.page_results],
            "host_inferyard_unchanged": self.host_inferyard_unchanged, "leftover_pids": list(self.leftover_pids),
            "accessibility_mode": self.accessibility_mode, "reason": self.reason,
        }


def default_binary_name(target_platform: str | None = None) -> str:
    plat = sys.platform if target_platform is None else target_platform
    return "inferyard-studio.exe" if plat == "win32" else "inferyard-studio"


def default_daemon_name(target_platform: str | None = None) -> str:
    plat = sys.platform if target_platform is None else target_platform
    return "inferyardd.exe" if plat == "win32" else "inferyardd"


def resolve_sibling_daemon_binary(binary: Path, *, target_platform: str | None = None) -> Path | None:
    plat = sys.platform if target_platform is None else target_platform
    parent = binary.expanduser().resolve().parent
    candidates = (parent / "bin" / "inferyardd.exe", parent / "inferyardd.exe") if plat == "win32" else (parent / "inferyardd",)
    return next((cand for cand in candidates if cand.is_file()), None)


def shutdown_isolated_daemon(
    binary: Path, isolated: IsolatedSmokeEnv, *, target_platform: str | None = None,
    runner: SubprocessRunner = subprocess.run, timeout: float = 5.0,
) -> None:
    daemon = resolve_sibling_daemon_binary(binary, target_platform=target_platform)
    if daemon is None:
        return
    base = [str(daemon)]
    try:
        res = runner([*base, "node", "shutdown", "--state-dir", str(isolated.node_state_dir), "--reason", "smoke_cleanup"], capture_output=True, text=True, env=isolated.env, timeout=10.0, check=False)
    except (OSError, subprocess.SubprocessError):
        return
    if res.returncode != 0:
        return
    deadline = time.monotonic() + max(timeout, 0.2)
    while time.monotonic() < deadline:
        try:
            st = runner([*base, "status", "--state-dir", str(isolated.node_state_dir)], capture_output=True, text=True, env=isolated.env, timeout=5.0, check=False)
        except (OSError, subprocess.SubprocessError):
            break
        if st.returncode != 0:
            break
        time.sleep(0.15)
    time.sleep(0.15)


def go_build_env(base_env: Mapping[str, str] | None = None) -> dict[str, str]:
    env = dict(os.environ if base_env is None else base_env)
    env["CGO_ENABLED"] = "0"
    env.setdefault("GOPROXY", "https://goproxy.cn,direct")
    return env


def build_release_studio_binary(
    output_dir: Path, *, studio_dir: Path = STUDIO_DIR, target_platform: str | None = None,
    runner: SubprocessRunner = subprocess.run,
) -> Path:
    binary = (output_dir.resolve() / "bin" / default_binary_name(target_platform)).resolve()
    binary.parent.mkdir(parents=True, exist_ok=True)
    daemon = binary.parent / default_daemon_name(target_platform)
    env = go_build_env()
    for label, cmd in (
        ("release studio", ["go", "build", "-tags", "release,mygo_noinspector", "-o", str(binary), "."]),
        ("inferyardd", ["go", "build", "-o", str(daemon), "./cmd/inferyardd"]),
    ):
        res = runner(cmd, capture_output=True, text=True, cwd=studio_dir, env=env, check=False)
        if res.returncode != 0:
            raise RuntimeError(f"{label} build failed (exit {res.returncode}): {(res.stderr or res.stdout or '').strip()}")
    return binary


def resolve_release_binary(
    explicit: Path | None, output_dir: Path, *, studio_dir: Path = STUDIO_DIR,
    target_platform: str | None = None, runner: SubprocessRunner = subprocess.run,
) -> Path:
    if explicit is not None:
        resolved = explicit.expanduser().resolve()
        if not resolved.is_file():
            raise FileNotFoundError(f"Studio binary not found: {resolved}")
        return resolved
    return build_release_studio_binary(
        output_dir, studio_dir=studio_dir, target_platform=target_platform, runner=runner
    )


def verify_release_binary(
    binary: Path, *, timeout: float = 15.0, runner: SubprocessRunner = subprocess.run,
) -> ReleaseBinaryCheck:
    resolved = binary.expanduser().resolve()
    if not resolved.is_file():
        return ReleaseBinaryCheck(False, -1, -1, f"Studio binary not found: {resolved}")
    try:
        help_proc = runner([str(resolved), "--help"], capture_output=True, text=True, timeout=timeout, check=False)
    except (OSError, subprocess.SubprocessError) as exc:
        return ReleaseBinaryCheck(False, -1, -1, f"--help invocation failed: {exc}")
    help_rc = int(help_proc.returncode)
    if help_rc != 0:
        return ReleaseBinaryCheck(False, help_rc, -1, f"Expected '--help' exit 0, got {help_rc}")
    if "--debug-ui" in f"{help_proc.stdout}\n{help_proc.stderr}":
        return ReleaseBinaryCheck(False, help_rc, -1, "Release binary '--help' unexpectedly exposes '--debug-ui'")
    try:
        debug_proc = runner([str(resolved), "--debug-ui"], capture_output=True, text=True, timeout=timeout, check=False)
    except (OSError, subprocess.SubprocessError) as exc:
        return ReleaseBinaryCheck(False, help_rc, -1, f"--debug-ui invocation failed: {exc}")
    debug_rc = int(debug_proc.returncode)
    if debug_rc != 2:
        return ReleaseBinaryCheck(
            False, help_rc, debug_rc,
            f"Expected release binary '--debug-ui' to exit 2, got {debug_rc}; "
            "rebuild with -tags release,mygo_noinspector",
        )
    return ReleaseBinaryCheck(True, help_rc, debug_rc)


def build_isolated_env(
    run_dir: Path, *, locale: str = DEFAULT_LOCALE, target_platform: str | None = None,
    base_env: Mapping[str, str] | None = None, extra_env: Mapping[str, str] | None = None,
) -> IsolatedSmokeEnv:
    plat = sys.platform if target_platform is None else target_platform
    root = run_dir.resolve()
    iso = root / "isolated"
    home, workspace = iso / "home", iso / "workspace"
    host_lock_dir, node_state_dir = iso / "host-lock", iso / "node-state"
    local_app, roaming_app = home / "AppData" / "Local", home / "AppData" / "Roaming"
    xdg_cfg, xdg_data = home / ".config", home / ".local" / "share"
    xdg_cache, xdg_state = home / ".cache", home / ".local" / "state"
    for directory in (
        home, workspace, host_lock_dir, node_state_dir,
        local_app, roaming_app, xdg_cfg, xdg_data, xdg_cache, xdg_state,
    ):
        directory.mkdir(parents=True, exist_ok=True)
    cfg_base = roaming_app if plat == "win32" else (
        home / "Library" / "Application Support" if plat == "darwin" else xdg_cfg
    )
    settings_path = cfg_base / "InferYard Studio" / "settings.json"
    settings_path.parent.mkdir(parents=True, exist_ok=True)
    settings_path.write_text(
        json.dumps({"workspace_root": str(workspace), "keep_services_on_quit": False}, indent=2) + "\n",
        encoding="utf-8",
    )
    env = dict(os.environ if base_env is None else base_env)
    for key in ("INFERYARD_NODE_SOCKET", "INFERYARD_DAEMON_BINARY"):
        env.pop(key, None)
    env.update({
        "HOME": str(home), "USERPROFILE": str(home),
        "APPDATA": str(roaming_app), "LOCALAPPDATA": str(local_app),
        "XDG_CONFIG_HOME": str(xdg_cfg), "XDG_DATA_HOME": str(xdg_data),
        "XDG_CACHE_HOME": str(xdg_cache), "XDG_STATE_HOME": str(xdg_state),
        "INFERYARD_HOST_LOCK_DIR": str(host_lock_dir),
        "INFERYARD_NODE_STATE_DIR": str(node_state_dir),
        "INFERYARD_SUPABASE_URL": "off", "INFERYARD_CATALOG_URL": "off",
        "INFERYARD_APP_UPDATE_URL": DISABLE_UPDATE_URL,
        "INFERYARD_NO_SYSTEM_PROXY": "1", "MYGO_LOCALE": locale,
    })
    if extra_env is not None:
        env.update(extra_env)
    return IsolatedSmokeEnv(root, home, workspace, host_lock_dir, node_state_dir, settings_path, env)


def dedupe_nonempty_texts(texts: Sequence[str]) -> tuple[str, ...]:
    seen: set[str] = set()
    ordered: list[str] = []
    for raw in texts:
        text = raw.strip()
        if text and text not in seen:
            seen.add(text)
            ordered.append(text)
    return tuple(ordered)


def find_leaked_i18n_keys(texts: Sequence[str]) -> tuple[str, ...]:
    seen: set[str] = set()
    leaked: list[str] = []
    for raw in texts:
        cleaned = _URL_RE.sub(" ", raw)
        for match in _I18N_TOKEN_RE.finditer(cleaned):
            candidate = match.group(1)
            parts = candidate.split(".")
            if parts[0] not in I18N_KEY_PREFIXES:
                continue
            if len(parts) == 2 and parts[1] in NON_KEY_TWO_SEGMENT_SUFFIXES:
                continue
            if candidate not in seen:
                seen.add(candidate)
                leaked.append(candidate)
    return tuple(leaked)


def smoke_navigation_plan(locale: str = DEFAULT_LOCALE) -> SmokeNavigationPlan:
    if locale.strip().lower().startswith("en"):
        return SmokeNavigationPlan(
            "en", LANDING_PAGE_ID, ("Overview", "Services & Apps", "Models", "Engines", "Settings"), (
                SmokeNavStep("services", "Services & Apps", ("Managed Service", "Model Services", "Apps"), False),
                SmokeNavStep("models", "Models", ("Recommended", "Installed", "Downloadable"), False),
                SmokeNavStep("settings", "Settings", ("General", "Downloads & Network", "Desktop & Background", "Workspace", "About"), False),
                SmokeNavStep("settings:general", "General", ("Interface Language",), True),
                SmokeNavStep("settings:network", "Downloads & Network", ("Default Model Download Source",), True),
                SmokeNavStep("settings:desktop", "Desktop & Background", ("Software Update",), True),
                SmokeNavStep("settings:workspace", "Workspace", ("Workspace Directory",), True),
                SmokeNavStep("settings:about", "About", ("About InferYard Studio",), True),
            ),
        )
    return SmokeNavigationPlan(
        "zh-Hans", LANDING_PAGE_ID, ("总览", "服务与应用", "模型", "引擎", "设置"), (
            SmokeNavStep("services", "服务与应用", ("受管服务", "模型服务", "应用接入"), False),
            SmokeNavStep("models", "模型", ("推荐", "已安装", "可下载"), False),
            SmokeNavStep("settings", "设置", ("通用", "下载与网络", "桌面与后台", "工作区", "关于"), False),
            SmokeNavStep("settings:general", "通用", ("界面语言",), True),
            SmokeNavStep("settings:network", "下载与网络", ("模型默认下载源",), True),
            SmokeNavStep("settings:desktop", "桌面与后台", ("软件更新",), True),
            SmokeNavStep("settings:workspace", "工作区", ("工作区目录",), True),
            SmokeNavStep("settings:about", "关于", ("关于 InferYard Studio",), True),
        ),
    )


def control_label_matches(text: str, expected: str) -> bool:
    stripped = text.strip()
    if stripped == expected:
        return True
    counted_prefix = f"{expected} · "
    if stripped.startswith(counted_prefix):
        remainder = stripped[len(counted_prefix):]
        return bool(remainder and remainder[0].isdigit())
    if stripped.startswith(f"{expected} (") or stripped.startswith(f"{expected}("):
        return bool(re.fullmatch(rf"{re.escape(expected)} ?\(\d+\)", stripped))
    return False


def has_matching_control(texts: Sequence[str], expected: str) -> bool:
    return any(control_label_matches(text, expected) for text in texts)


def evaluate_accessibility_tree(
    window_title: str, texts: Sequence[str], *, control_count: int | None = None,
    expected_title: str = DEFAULT_WINDOW_TITLE,
) -> TreeEvaluation:
    unique_texts = dedupe_nonempty_texts(texts)
    effective_count = len(unique_texts) if control_count is None else max(control_count, 0)
    title_matched = expected_title.lower() in window_title.strip().lower()
    leaked = find_leaked_i18n_keys((window_title, *unique_texts))
    errors: list[str] = []
    if not title_matched:
        errors.append(f"Window title {window_title!r} did not contain expected {expected_title!r}")
    if effective_count == 0 or len(unique_texts) == 0:
        errors.append("Accessibility tree contained no named controls")
    if leaked:
        errors.append(f"Detected leaked i18n keys: {', '.join(leaked)}")
    return TreeEvaluation(not errors, title_matched, effective_count, leaked, tuple(errors))


def _evaluate_page_snapshot(
    page_id: str, snap: PageSnapshot | None, expected_markers: Sequence[str], *,
    missing_label: str, trigger_label: str = "",
) -> PageEvaluation:
    if snap is None:
        err = f"Missing visited page snapshot {page_id!r}"
        return PageEvaluation(page_id, False, 0, tuple(expected_markers), (), (err,))
    unique_texts = dedupe_nonempty_texts(snap.unique_texts)
    eff_count = max(snap.control_count, 0)
    leaked = find_leaked_i18n_keys(unique_texts)
    missing = tuple(m for m in expected_markers if not has_matching_control(unique_texts, m))
    page_errors: list[str] = []
    if snap.error:
        page_errors.append(f"Page {page_id!r}: {snap.error}")
    if not snap.invoked:
        action_desc = f"{trigger_label!r} for page {page_id!r}" if trigger_label else f"page {page_id!r}"
        if not snap.error:
            page_errors.append(f"Failed to invoke {action_desc}")
    if eff_count == 0 or not unique_texts:
        page_errors.append(f"Page {page_id!r} accessibility tree contained no named controls")
    elif missing:
        page_errors.append(f"Page {page_id!r} missing expected {missing_label}: {', '.join(missing)}")
    if leaked:
        page_errors.append(f"Page {page_id!r} leaked i18n keys: {', '.join(leaked)}")
    return PageEvaluation(page_id, not page_errors, eff_count, missing, leaked, tuple(page_errors))


def evaluate_smoke_session(
    window_title: str,
    pages_data: Sequence[PageSnapshot],
    locale: str = DEFAULT_LOCALE,
    *,
    expected_title: str = DEFAULT_WINDOW_TITLE,
) -> SessionEvaluation:
    plan = smoke_navigation_plan(locale)
    by_page: dict[str, PageSnapshot] = {snap.page: snap for snap in pages_data}
    title_matched = expected_title.lower() in window_title.strip().lower()
    errors: list[str] = []
    if not title_matched:
        errors.append(f"Window title {window_title!r} did not contain expected {expected_title!r}")
    all_leaked: list[str] = []
    seen_leaked: set[str] = set()

    def record_leaked(keys: Sequence[str]) -> None:
        for key in keys:
            if key not in seen_leaked:
                seen_leaked.add(key)
                all_leaked.append(key)

    title_leaked = find_leaked_i18n_keys((window_title,))
    if title_leaked:
        record_leaked(title_leaked)
        errors.append(f"Window title leaked i18n keys: {', '.join(title_leaked)}")

    page_results: list[PageEvaluation] = []
    landing_eval = _evaluate_page_snapshot(
        plan.landing_page_id, by_page.get(plan.landing_page_id),
        plan.required_landing_controls, missing_label="navigation controls",
    )
    page_results.append(landing_eval)
    record_leaked(landing_eval.leaked_i18n_keys)
    errors.extend(landing_eval.errors)

    expected_ids = {plan.landing_page_id}
    for step in plan.steps:
        expected_ids.add(step.page_id)
        step_eval = _evaluate_page_snapshot(
            step.page_id, by_page.get(step.page_id), step.expected_markers,
            missing_label="markers", trigger_label=step.trigger_label,
        )
        page_results.append(step_eval)
        record_leaked(step_eval.leaked_i18n_keys)
        errors.extend(step_eval.errors)

    for snap in pages_data:
        if snap.page not in expected_ids:
            extra_leaked = find_leaked_i18n_keys(snap.unique_texts)
            if extra_leaked:
                record_leaked(extra_leaked)
                errors.append(f"Page {snap.page!r} leaked i18n keys: {', '.join(extra_leaked)}")

    node_count = max((max(snap.control_count, 0) for snap in pages_data), default=0)
    pages_visited = tuple(snap.page for snap in pages_data if snap.invoked and snap.unique_texts)
    return SessionEvaluation(
        ok=not errors,
        window_title_matched=title_matched,
        node_count=node_count,
        pages_visited=pages_visited,
        page_results=tuple(page_results),
        leaked_i18n_keys=tuple(all_leaked),
        errors=tuple(errors),
    )


def capture_host_inferyard_snapshot(host_home: Path | None = None) -> HostInferyardSnapshot:
    base = Path.home() if host_home is None else host_home.expanduser().resolve()
    target = base / ".inferyard"
    if not target.exists():
        return HostInferyardSnapshot(target, False, {})
    if not target.is_dir():
        st = target.lstat()
        return HostInferyardSnapshot(target, True, {".": f"file:{st.st_size}:{st.st_mtime_ns}"})
    return HostInferyardSnapshot(target, True, snapshot_dir_state(target))


def verify_host_inferyard_unchanged(snapshot: HostInferyardSnapshot) -> tuple[bool, str]:
    target = snapshot.path
    if not snapshot.existed:
        return (False, f"Host ~/.inferyard was unexpectedly created: {target}") if target.exists() else (True, "")
    if not target.exists():
        return False, f"Host ~/.inferyard was removed during smoke run: {target}"
    current = snapshot_dir_state(target) if target.is_dir() else {
        ".": f"file:{(st := target.lstat()).st_size}:{st.st_mtime_ns}"
    }
    if current != snapshot.entries:
        return False, f"Host ~/.inferyard was mutated during smoke run: {target}"
    return True, ""


def wait_for_graceful_exit(proc: subprocess.Popen[bytes], grace: float, action_label: str) -> list[str]:
    try:
        rc = proc.wait(timeout=grace)
        return [] if rc == 0 else [f"Studio exited with non-zero status {rc} after {action_label}"]
    except subprocess.TimeoutExpired:
        proc.terminate()
        try:
            proc.wait(timeout=5.0)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait(timeout=5.0)
        return [f"Studio did not exit within grace period after {action_label}"]


def write_run_report(out_dir: Path, report: SmokeRunReport) -> Path:
    resolved_dir = out_dir.resolve()
    resolved_dir.mkdir(parents=True, exist_ok=True)
    report_path = resolved_dir / "run.json"
    report_path.write_text(
        json.dumps(report.to_json_dict(), indent=2, ensure_ascii=False) + "\n", encoding="utf-8"
    )
    return report_path


def _write_status_report(
    suite: str, plat: str, out_dir: Path, *, status: str, exit_code: int, binary: str,
    locale: str, started: float, accessibility_mode: str, reason: str,
    host_inferyard_unchanged: bool = True, leftover_pids: tuple[int, ...] = (),
) -> int:
    write_run_report(out_dir, SmokeRunReport(
        suite=suite, platform=plat, status=status, exit_code=exit_code, binary=binary,
        locale=locale, elapsed_seconds=time.perf_counter() - started,
        host_inferyard_unchanged=host_inferyard_unchanged, leftover_pids=leftover_pids,
        accessibility_mode=accessibility_mode, reason=reason,
    ))
    if exit_code != EXIT_PASS:
        print(reason, file=sys.stderr)
    return exit_code


def write_skip_report(
    suite: str, plat: str, out_dir: Path, *, binary: Path | None, locale: str, started: float,
    exit_code: int, accessibility_mode: str, reason: str,
) -> int:
    status = "skipped_busy" if exit_code == EXIT_SKIPPED_BUSY else "skipped_offline"
    return _write_status_report(
        suite, plat, out_dir, status=status, exit_code=exit_code, binary=str(binary or ""),
        locale=locale, started=started, accessibility_mode=accessibility_mode, reason=reason,
    )


def prepare_binary_or_dry_run(
    suite: str, plat: str, args: argparse.Namespace, out_dir: Path, started: float, *,
    accessibility_mode: str, dry_run_detail: str, target_platform: str,
) -> tuple[Path | None, int | None]:
    explicit: Path | None = args.binary
    if args.dry_run:
        binary_str = str(explicit.expanduser().resolve()) if explicit else "<build -tags release,mygo_noinspector>"
        if explicit is not None and not (chk := verify_release_binary(explicit)).ok:
            return None, _write_status_report(
                suite, plat, out_dir, status="failed", exit_code=EXIT_FAIL, binary=binary_str,
                locale=args.locale, started=started, accessibility_mode=accessibility_mode, reason=chk.error,
            )
        _write_status_report(
            suite, plat, out_dir, status="dry_run", exit_code=EXIT_PASS, binary=binary_str,
            locale=args.locale, started=started, accessibility_mode=accessibility_mode, reason=dry_run_detail,
        )
        print(f"Dry-run OK: binary={binary_str} out_dir={out_dir} ({dry_run_detail})", flush=True)
        return None, EXIT_PASS
    try:
        binary = resolve_release_binary(explicit, out_dir, target_platform=target_platform)
    except (FileNotFoundError, RuntimeError) as exc:
        return None, _write_status_report(
            suite, plat, out_dir, status="failed", exit_code=EXIT_FAIL, binary=str(explicit or ""),
            locale=args.locale, started=started, accessibility_mode=accessibility_mode, reason=str(exc),
        )
    if not (chk := verify_release_binary(binary)).ok:
        return None, _write_status_report(
            suite, plat, out_dir, status="failed", exit_code=EXIT_FAIL, binary=str(binary),
            locale=args.locale, started=started, accessibility_mode=accessibility_mode, reason=chk.error,
        )
    return binary, None


def _emit_report(out_dir: Path, report: SmokeRunReport, errors: Sequence[str]) -> int:
    write_run_report(out_dir, report)
    print(f"{report.suite} {'passed' if report.exit_code == EXIT_PASS else 'failed'}: {out_dir / 'run.json'}", flush=True)
    if errors:
        print("\n".join(errors), file=sys.stderr)
    return report.exit_code


def finalize_tree_report(
    suite: str, plat: str, out_dir: Path, *, binary: Path, locale: str, started: float,
    window_title: str, texts: Sequence[str], control_count: int, tree_found: bool,
    host_snapshot: HostInferyardSnapshot, leftovers: tuple[int, ...],
    accessibility_mode: str, errors: list[str], degraded_reason: str = "",
) -> int:
    host_ok, host_err = verify_host_inferyard_unchanged(host_snapshot)
    if not host_ok:
        errors.append(host_err)
    if degraded_reason:
        return _write_status_report(
            suite, plat, out_dir, status="failed" if errors else "skipped_offline",
            exit_code=EXIT_FAIL if errors else EXIT_SKIPPED_OFFLINE, binary=str(binary), locale=locale, started=started,
            accessibility_mode=accessibility_mode, reason="; ".join(errors) if errors else degraded_reason,
            host_inferyard_unchanged=host_ok, leftover_pids=leftovers,
        )
    tree_eval = evaluate_accessibility_tree(window_title, texts, control_count=control_count, expected_title=DEFAULT_WINDOW_TITLE)
    if tree_found:
        errors.extend(tree_eval.errors)
    exit_code = EXIT_PASS if not errors else EXIT_FAIL
    return _emit_report(out_dir, SmokeRunReport(
        suite=suite, platform=plat, status="passed" if not errors else "failed", exit_code=exit_code,
        binary=str(binary), locale=locale, elapsed_seconds=time.perf_counter() - started,
        window_title=window_title, accessible_node_count=tree_eval.node_count,
        sample_nodes=tuple(texts[:20]), leaked_i18n_keys=tree_eval.leaked_i18n_keys,
        host_inferyard_unchanged=host_ok, leftover_pids=leftovers,
        accessibility_mode=accessibility_mode, reason="; ".join(errors),
    ), errors)


def finalize_session_report(
    suite: str, plat: str, out_dir: Path, *, binary: Path, locale: str, started: float,
    window_title: str, pages: Sequence[PageSnapshot], tree_found: bool,
    host_snapshot: HostInferyardSnapshot, leftovers: tuple[int, ...],
    accessibility_mode: str, errors: list[str], degraded_reason: str = "",
) -> int:
    host_ok, host_err = verify_host_inferyard_unchanged(host_snapshot)
    if not host_ok:
        errors.append(host_err)
    if degraded_reason:
        return _write_status_report(
            suite, plat, out_dir, status="failed" if errors else "skipped_offline",
            exit_code=EXIT_FAIL if errors else EXIT_SKIPPED_OFFLINE, binary=str(binary), locale=locale, started=started,
            accessibility_mode=accessibility_mode, reason="; ".join(errors) if errors else degraded_reason,
            host_inferyard_unchanged=host_ok, leftover_pids=leftovers,
        )
    session_eval = evaluate_smoke_session(window_title, pages, locale, expected_title=DEFAULT_WINDOW_TITLE)
    if tree_found:
        errors.extend(session_eval.errors)
    sample_texts = dedupe_nonempty_texts([text for snap in pages for text in snap.unique_texts])[:20]
    exit_code = EXIT_PASS if not errors else EXIT_FAIL
    return _emit_report(out_dir, SmokeRunReport(
        suite=suite, platform=plat, status="passed" if not errors else "failed", exit_code=exit_code,
        binary=str(binary), locale=locale, elapsed_seconds=time.perf_counter() - started,
        window_title=window_title, accessible_node_count=session_eval.node_count,
        sample_nodes=sample_texts, leaked_i18n_keys=session_eval.leaked_i18n_keys,
        pages_visited=session_eval.pages_visited, page_results=session_eval.page_results,
        host_inferyard_unchanged=host_ok, leftover_pids=leftovers,
        accessibility_mode=accessibility_mode, reason="; ".join(errors),
    ), errors)


def build_smoke_arg_parser(description: str, default_out_dir: Path) -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=description)
    parser.add_argument("--binary", type=Path, default=None, help="Path to release inferyard-studio binary.")
    parser.add_argument("--out-dir", type=Path, default=default_out_dir, help="Output directory for run.json.")
    parser.add_argument("--locale", type=str, default=DEFAULT_LOCALE, help=f"MYGO_LOCALE (default: {DEFAULT_LOCALE}).")
    parser.add_argument("--timeout", type=float, default=DEFAULT_TIMEOUT_SECONDS, help="Window timeout seconds.")
    parser.add_argument("--dry-run", action="store_true", help="Validate env/binary without launching GUI.")
    parser.add_argument("--check-desktop", action="store_true", help="Check desktop readiness (exit 0/75/76).")
    return parser
