"""Pure-Python unit tests for cross-OS native Studio release smoke runners."""

from __future__ import annotations

import contextlib
import io
import json
import re
import signal
import subprocess
import tempfile
import unittest
from collections.abc import Callable, Mapping, Sequence
from dataclasses import dataclass, field
from pathlib import Path
from typing import BinaryIO
from unittest.mock import patch

import smoke_common
import smoke_linux_atspi
import smoke_windows_uia


@dataclass
class _AtspiNode:
    name: str | None = ""
    description: str | None = ""
    role_name: str | None = "panel"
    pid: int = 0
    children: list[_AtspiNode] = field(default_factory=list)
    on_action: Callable[[], None] | None = None
    on_select_child: Callable[[int], bool] | None = None

    def get_name(self) -> str | None: return self.name
    def get_description(self) -> str | None: return self.description
    def get_child_count(self) -> int: return len(self.children)
    def get_child_at_index(self, i: int) -> _AtspiNode | None: return self.children[i] if 0 <= i < len(self.children) else None
    def get_process_id(self) -> int: return self.pid
    def get_role_name(self) -> str | None: return self.role_name
    def get_n_actions(self) -> int: return 1 if self.on_action is not None else 0

    def do_action(self, index: int) -> bool:
        if index != 0 or self.on_action is None:
            return False
        self.on_action()
        return True

    def select_child(self, child_index: int) -> bool:
        if self.on_select_child is None:
            return False
        return self.on_select_child(child_index)


class _InteractiveStudioDesktop:
    """Mock AT-SPI desktop tree simulating Studio multi-page and 5-tab Settings navigation."""

    def __init__(
        self, pid: int, locale: str = "zh-Hans", *,
        inject_leaks: Mapping[str, Sequence[str]] | None = None,
        drop_markers: Mapping[str, Sequence[str]] | None = None,
        use_selection_for_tabs: bool = False,
    ) -> None:
        self.pid = pid
        self.plan = smoke_common.smoke_navigation_plan(locale)
        self.current_page = self.plan.landing_page_id
        self.inject_leaks = dict(inject_leaks or {})
        self.drop_markers = {k: set(v) for k, v in (drop_markers or {}).items()}
        self.use_selection_for_tabs = use_selection_for_tabs
        self.invoked_pages: list[str] = []
        self._page_markers: dict[str, tuple[str, ...]] = {
            self.plan.landing_page_id: self.plan.required_landing_controls,
            **{step.page_id: step.expected_markers for step in self.plan.steps},
        }
        self._settings_tabs = [step for step in self.plan.steps if step.is_tab]

    def _activate(self, page_id: str) -> None:
        self.invoked_pages.append(page_id)
        self.current_page = page_id

    def _filtered(self, page_id: str, items: Sequence[str]) -> list[str]:
        dropped = self.drop_markers.get(page_id, set())
        out = [item for item in items if item not in dropped]
        out.extend(self.inject_leaks.get(page_id, ()))
        return out

    def _build_window(self) -> _AtspiNode:
        nav_nodes: list[_AtspiNode] = []
        step_by_trigger = {step.trigger_label: step.page_id for step in self.plan.steps if not step.is_tab}
        for label in self.plan.required_landing_controls:
            target = step_by_trigger.get(label, self.plan.landing_page_id)
            shown = f"{label} · 2" if target == "models" else label
            nav_nodes.append(_AtspiNode(
                name=shown, role_name="push button",
                on_action=lambda p=target: self._activate(p),
            ))
        footer_status = "Engine · Stopped" if self.plan.locale == "en" else "引擎 · 已停止"
        nav_nodes.append(_AtspiNode(name=footer_status, role_name="push button"))

        body_children: list[_AtspiNode] = []
        if self.current_page == "settings" or self.current_page.startswith("settings:"):
            tab_nodes: list[_AtspiNode] = []
            for tab_step in self._settings_tabs:
                tab_nodes.append(_AtspiNode(
                    name=tab_step.trigger_label,
                    role_name="page tab",
                    on_action=None if self.use_selection_for_tabs else (lambda p=tab_step.page_id: self._activate(p)),
                ))
            def select_tab(idx: int) -> bool:
                if 0 <= idx < len(self._settings_tabs):
                    self._activate(self._settings_tabs[idx].page_id)
                    return True
                return False
            body_children.append(_AtspiNode(
                name="Settings Tabs", role_name="page tab list", children=tab_nodes,
                on_select_child=select_tab if self.use_selection_for_tabs else None,
            ))
            active_tab = "settings:general" if self.current_page == "settings" else self.current_page
            for marker in self._filtered(active_tab, self._page_markers.get(active_tab, ())):
                body_children.append(_AtspiNode(name=marker, role_name="label"))
        else:
            for marker in self._filtered(self.current_page, self._page_markers.get(self.current_page, ())):
                shown = f"{marker} (1)" if marker in ("应用接入", "Apps") else marker
                body_children.append(_AtspiNode(name=shown, role_name="label"))

        return _AtspiNode(
            "InferYard Studio", "Main", "frame",
            children=[
                _AtspiNode("Sidebar", "", "panel", children=nav_nodes),
                _AtspiNode("Content", "", "panel", children=body_children),
            ],
        )

    def _app_node(self) -> _AtspiNode:
        return _AtspiNode("inferyard-studio", "", "application", pid=self.pid, children=[self._build_window()])

    def get_name(self) -> str | None: return "desktop"
    def get_description(self) -> str | None: return ""
    def get_child_count(self) -> int: return 1
    def get_child_at_index(self, i: int) -> _AtspiNode | None: return self._app_node() if i == 0 else None
    def get_process_id(self) -> int: return 0
    def get_role_name(self) -> str | None: return "desktop frame"


class _FakePopen:
    def __init__(self, cmd: Sequence[str], *, env: Mapping[str, str] | None = None, pid: int = 4242, on_launch: Callable[[], None] | None = None) -> None:
        self.command, self.env, self.pid, self.returncode, self.signals = list(cmd), dict(env or {}), pid, None, list[int]()
        if on_launch:
            on_launch()

    def poll(self) -> int | None: return self.returncode
    def send_signal(self, sig: int) -> None: self.signals.append(sig); self.returncode = 0
    def terminate(self) -> None: self.returncode = 0
    def kill(self) -> None: self.returncode = -9
    def wait(self, **_: float | None) -> int: self.returncode = 0 if self.returncode is None else self.returncode; return self.returncode


def _extract_swift_string_array(swift_text: str, identifier: str) -> list[str]:
    match = re.search(rf"static\s+let\s+{re.escape(identifier)}\s*:\s*(?:\[String\]|Set<String>)\s*=\s*\[(.*?)\]", swift_text, re.DOTALL)
    if match is None:
        raise AssertionError(f"Could not locate Swift constant {identifier!r}")
    return re.findall(r'"([^"]+)"', match.group(1))


def _build_windows_full_payload(
    locale: str = "zh-Hans", *,
    drop_pages: Sequence[str] = (),
    inject_leaks: Mapping[str, Sequence[str]] | None = None,
    drop_markers: Mapping[str, Sequence[str]] | None = None,
) -> smoke_windows_uia.UiaProbePayloadDict:
    plan = smoke_common.smoke_navigation_plan(locale)
    leaks = dict(inject_leaks or {})
    dropped = {k: set(v) for k, v in (drop_markers or {}).items()}
    skip = set(drop_pages)
    landing_texts = ["InferYard Studio", *plan.required_landing_controls]
    pages: list[smoke_windows_uia.UiaPagePayloadDict] = []
    if plan.landing_page_id not in skip:
        texts = [t for t in landing_texts if t not in dropped.get(plan.landing_page_id, set())]
        texts.extend(leaks.get(plan.landing_page_id, ()))
        pages.append({"page": plan.landing_page_id, "control_count": len(texts) + 4, "unique_texts": texts, "invoked": True, "error": ""})
    for step in plan.steps:
        if step.page_id in skip:
            continue
        texts = [
            f"{m} (1)" if m in ("应用接入", "Apps") else m
            for m in step.expected_markers
            if m not in dropped.get(step.page_id, set())
        ]
        texts.extend(leaks.get(step.page_id, ()))
        pages.append({"page": step.page_id, "control_count": len(texts) + 4, "unique_texts": texts, "invoked": True, "error": ""})
    return {
        "found": True,
        "window_title": "InferYard Studio",
        "nodes": landing_texts,
        "control_count": len(landing_texts) + 4,
        "pages": pages,
        "closed": True,
        "error": "",
    }


class TestSmokeCrossOS(unittest.TestCase):
    def test_i18n_prefix_parity_swift_python_and_locales(self) -> None:
        locale_prefixes = {
            key.split(".", 1)[0]
            for path in (smoke_common.STUDIO_DIR / "internal" / "l10n" / "locales").glob("*/*.json")
            for key in json.loads(path.read_text(encoding="utf-8"))
        }
        self.assertEqual(smoke_common.I18N_KEY_PREFIXES, frozenset(locale_prefixes))

        swift_source = (smoke_common.UI_DIR / "StudioUITestCase.swift").read_text(encoding="utf-8")
        swift_prefixes = _extract_swift_string_array(swift_source, "i18nKeyPrefixes")
        self.assertEqual(len(swift_prefixes), len(set(swift_prefixes)), "Swift i18nKeyPrefixes must not contain duplicates")
        self.assertEqual(frozenset(swift_prefixes), smoke_common.I18N_KEY_PREFIXES)
        self.assertEqual(frozenset(swift_prefixes), frozenset(locale_prefixes))

        swift_suffixes = _extract_swift_string_array(swift_source, "nonKeyTwoSegmentSuffixes")
        self.assertEqual(frozenset(swift_suffixes), smoke_common.NON_KEY_TWO_SEGMENT_SUFFIXES)

        for locale in ("zh-Hans", "en"):
            locale_values: set[str] = set()
            for path in (smoke_common.STUDIO_DIR / "internal" / "l10n" / "locales").glob(f"*/{locale}.json"):
                locale_values.update(json.loads(path.read_text(encoding="utf-8")).values())
            plan = smoke_common.smoke_navigation_plan(locale)
            for label in plan.required_landing_controls:
                self.assertIn(label, locale_values, f"Landing control {label!r} missing from {locale} locales")
            for step in plan.steps:
                self.assertIn(step.trigger_label, locale_values, f"Step trigger {step.trigger_label!r} missing from {locale} locales")
                for marker in step.expected_markers:
                    self.assertIn(marker, locale_values, f"Step marker {marker!r} missing from {locale} locales")

    def test_smoke_common_binary_env_i18n_and_host_snapshot(self) -> None:
        self.assertEqual(smoke_common.MAX_ACCESSIBILITY_NODES, 2048)
        self.assertEqual(smoke_windows_uia.MAX_UIA_NODES, 2048)
        self.assertEqual(smoke_linux_atspi.MAX_ATSPI_NODES, 2048)

        self.assertTrue(smoke_common.control_label_matches("模型 · 2", "模型"))
        self.assertTrue(smoke_common.control_label_matches("引擎 · 3 · 1 个引擎可更新", "引擎"))
        self.assertFalse(smoke_common.control_label_matches("引擎 · 已停止", "引擎"))
        self.assertTrue(smoke_common.control_label_matches("应用接入 (1)", "应用接入"))
        self.assertTrue(smoke_common.control_label_matches("Apps (2)", "Apps"))
        self.assertFalse(smoke_common.control_label_matches("模型服务", "模型"))

        dummy_eval = smoke_common.evaluate_smoke_session(
            "InferYard Studio",
            [smoke_common.PageSnapshot("overview", 2, ("InferYard Studio", "总览"))],
            locale="zh-Hans",
        )
        self.assertFalse(dummy_eval.ok)
        self.assertTrue(any("navigation controls" in err for err in dummy_eval.errors))

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self.assertFalse(smoke_common.verify_release_binary(root / "missing").ok)
            binary = root / "inferyard-studio"
            binary.write_bytes(b"bin")

            def make_runner(help_out: str = "Usage\n", debug_rc: int = 2) -> smoke_common.SubprocessRunner:
                def _run(cmd: Sequence[str], /, **_: str | int | float | bool | None) -> subprocess.CompletedProcess[str]:
                    return subprocess.CompletedProcess(list(cmd), 0 if "--help" in cmd else debug_rc, stdout=help_out if "--help" in cmd else "", stderr="")
                return _run

            self.assertTrue(smoke_common.verify_release_binary(binary, runner=make_runner()).ok)
            self.assertFalse(smoke_common.verify_release_binary(binary, runner=make_runner(debug_rc=0)).ok)
            self.assertFalse(smoke_common.verify_release_binary(binary, runner=make_runner(help_out="--debug-ui")).ok)

            win = smoke_common.build_isolated_env(root / "win", locale="en", target_platform="win32", base_env={})
            self.assertEqual((win.env["INFERYARD_SUPABASE_URL"], win.env["MYGO_LOCALE"]), ("off", "en"))
            self.assertEqual(win.settings_path, win.home / "AppData/Roaming/InferYard Studio/settings.json")
            lin = smoke_common.build_isolated_env(root / "lin", target_platform="linux", base_env={}, extra_env={"GTK_A11Y": "atspi"})
            self.assertEqual((lin.env["MYGO_LOCALE"], lin.env["GTK_A11Y"]), ("zh-Hans", "atspi"))

            self.assertEqual(smoke_common.find_leaked_i18n_keys(["InferYard Studio", "总览", "settings.json", "https://a/nav.benchmarks", "model.gguf"]), ())
            self.assertEqual(
                smoke_common.find_leaked_i18n_keys(["nav.benchmarks", "common.state.done", "app.title.dev", "client.action.launch"]),
                ("nav.benchmarks", "common.state.done", "app.title.dev", "client.action.launch"),
            )

            hh = root / "hh"
            hh.mkdir()
            snap_abs = smoke_common.capture_host_inferyard_snapshot(hh)
            self.assertTrue(smoke_common.verify_host_inferyard_unchanged(snap_abs)[0])
            (hh / ".inferyard").mkdir()
            self.assertFalse(smoke_common.verify_host_inferyard_unchanged(snap_abs)[0])
            sentinel = hh / ".inferyard/s.json"
            sentinel.write_text("1", encoding="utf-8")
            snap_pres = smoke_common.capture_host_inferyard_snapshot(hh)
            sentinel.write_text("22", encoding="utf-8")
            self.assertFalse(smoke_common.verify_host_inferyard_unchanged(snap_pres)[0])
            rp = smoke_common.write_run_report(root / "out", smoke_common.SmokeRunReport(suite="u", platform="linux", status="passed", exit_code=0, binary="/b", locale="zh-Hans", elapsed_seconds=1.2345))
            self.assertEqual(json.loads(rp.read_text(encoding="utf-8"))["elapsed_seconds"], 1.234)

    def test_cleanup_requires_a_successful_process_inventory(self) -> None:
        for status, payload in ((1, ''), (0, ''), (0, '{}'), (0, '{"pids": [false]}')):
            result = subprocess.CompletedProcess([], status, stdout=payload)
            with self.subTest(status=status, payload=payload), patch.object(subprocess, 'run', return_value=result):
                with self.assertRaises(RuntimeError):
                    smoke_windows_uia._query_leftovers('powershell', 123, Path.cwd())
                with self.assertRaises(RuntimeError):
                    smoke_linux_atspi._query_leftovers(123, Path.cwd())

    def test_windows_uia_guards_and_scenarios(self) -> None:
        with contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(smoke_windows_uia.main(["--check-desktop"], platform_name="darwin"), smoke_common.EXIT_SKIPPED_OFFLINE)
        locked = smoke_windows_uia.parse_desktop_check_output(json.dumps({"interactive": True, "desktop_unlocked": False, "uia_available": False, "reason": "locked"}), "", 0)
        self.assertFalse(locked.available)
        self.assertEqual(smoke_windows_uia.parse_leftover_pids('{"pids": [9, 3, 9]}'), (3, 9))

        scenarios: tuple[tuple[str, str, smoke_windows_uia.UiaProbePayloadDict, bool, int, list[str]], ...] = (
            ("pass_zh", "zh-Hans", _build_windows_full_payload("zh-Hans"), False, smoke_common.EXIT_PASS, []),
            ("pass_en", "en", _build_windows_full_payload("en"), False, smoke_common.EXIT_PASS, []),
            (
                "dummy_blank_window",
                "zh-Hans",
                {"found": True, "window_title": "InferYard Studio", "nodes": ["InferYard Studio", "总览"], "control_count": 2, "closed": True, "error": ""},
                False,
                smoke_common.EXIT_FAIL,
                [],
            ),
            (
                "missing_settings_about",
                "zh-Hans",
                _build_windows_full_payload("zh-Hans", drop_pages=("settings:about",)),
                False,
                smoke_common.EXIT_FAIL,
                [],
            ),
            (
                "missing_models_marker",
                "en",
                _build_windows_full_payload("en", drop_markers={"models": ("Downloadable",)}),
                False,
                smoke_common.EXIT_FAIL,
                [],
            ),
            (
                "leaked_on_settings_tab",
                "zh-Hans",
                _build_windows_full_payload("zh-Hans", inject_leaks={"settings:network": ("settings.proxy.url_label",)}),
                False,
                smoke_common.EXIT_FAIL,
                ["settings.proxy.url_label"],
            ),
            ("mutated_host", "zh-Hans", _build_windows_full_payload("zh-Hans"), True, smoke_common.EXIT_FAIL, []),
        )

        for label, locale, payload, mutate, want_rc, want_leaked in scenarios:
            with self.subTest(case=label), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                b, out, hh = root / "s.exe", root / "out", root / "hh"
                b.write_bytes(b"x"); (hh / ".inferyard").mkdir(parents=True)
                sent = hh / ".inferyard/c.json"
                sent.write_text("{}", encoding="utf-8")

                def fpopen(cmd: Sequence[str], *, env: Mapping[str, str] | None = None, m: bool = mutate, s: Path = sent, **_: BinaryIO | int | None) -> _FakePopen:
                    return _FakePopen(cmd, env=env, pid=5150, on_launch=(lambda: s.write_text("{1}", encoding="utf-8")) if m else None)

                def frun(cmd: Sequence[str], *, p: smoke_windows_uia.UiaProbePayloadDict = payload, **_: str | int | float | bool | None) -> subprocess.CompletedProcess[str]:
                    return subprocess.CompletedProcess(list(cmd), 0, stdout='{"pids": []}' if "Win32_Process" in " ".join(map(str, cmd)) else json.dumps(p), stderr="")

                with (
                    patch.object(smoke_windows_uia, "resolve_powershell", return_value="powershell.exe"),
                    patch.object(smoke_windows_uia, "check_windows_desktop", return_value=smoke_windows_uia.WindowsDesktopCheck(True)),
                    patch.object(smoke_common, "verify_release_binary", return_value=smoke_common.ReleaseBinaryCheck(True, 0, 2)),
                    patch.object(smoke_windows_uia.subprocess, "Popen", side_effect=fpopen),
                    patch.object(smoke_windows_uia.subprocess, "run", side_effect=frun),
                    contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()),
                ):
                    rc = smoke_windows_uia.main(["--binary", str(b), "--out-dir", str(out), "--locale", locale, "--timeout", "10"], platform_name="win32", host_home=hh)
                doc = json.loads((out / "run.json").read_text(encoding="utf-8"))
                self.assertEqual((rc, doc["leaked_i18n_keys"], doc["host_inferyard_unchanged"]), (want_rc, want_leaked, not mutate))
                plan_doc = json.loads((out / "uia-plan.json").read_text(encoding="utf-8"))
                self.assertEqual(len(plan_doc["steps"]), 8)
                if want_rc == smoke_common.EXIT_PASS:
                    self.assertEqual(len(doc["pages_visited"]), 9)
                    self.assertIn("settings:about", doc["pages_visited"])

    def test_linux_atspi_guards_extraction_and_scenarios(self) -> None:
        with contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(smoke_linux_atspi.main(["--check-desktop"], platform_name="darwin"), smoke_common.EXIT_SKIPPED_OFFLINE)
            self.assertEqual(smoke_linux_atspi.main(["--check-desktop"], platform_name="linux", env_override={}), smoke_common.EXIT_SKIPPED_BUSY)

        def mk_static_desktop(pid: int, items: Sequence[str]) -> _AtspiNode:
            win = _AtspiNode("InferYard Studio", "Main", "frame", children=[_AtspiNode(name=i, role_name="push button") for i in items])
            return _AtspiNode("desktop", "", "desktop frame", children=[_AtspiNode("inferyard-studio", "", "application", pid=pid, children=[win])])

        tree = smoke_linux_atspi.extract_atspi_tree(mk_static_desktop(31337, ["总览", "测评"]), 31337)
        self.assertTrue(tree.found and "测评" in tree.texts)
        with tempfile.TemporaryDirectory() as tmp:
            rd = Path(tmp).resolve()
            ps_out = (
                f"   50     1 bash -c 'python3 smoke_linux_atspi.py --out-dir {rd}'\n"
                f"  100    50 python3 smoke_linux_atspi.py --out-dir {rd}\n"
                f"31337   100 /opt/studio\n"
                f"31338 31337 {rd}/d\n"
            )
            self.assertEqual(
                smoke_linux_atspi.parse_ps_leftovers(ps_out, 31337, rd, self_pid=100),
                (31337, 31338),
            )

        scenarios: tuple[tuple[str, str, Callable[[int], smoke_linux_atspi.AtspiNode | None], int, str, list[str]], ...] = (
            ("pass_zh_action", "zh-Hans", lambda pid: _InteractiveStudioDesktop(pid, "zh-Hans"), smoke_common.EXIT_PASS, "atspi", []),
            ("pass_en_selection_tabs", "en", lambda pid: _InteractiveStudioDesktop(pid, "en", use_selection_for_tabs=True), smoke_common.EXIT_PASS, "atspi", []),
            ("dummy_blank_window", "zh-Hans", lambda pid: mk_static_desktop(pid, ["总览"]), smoke_common.EXIT_FAIL, "atspi", []),
            (
                "missing_models_marker",
                "zh-Hans",
                lambda pid: _InteractiveStudioDesktop(pid, "zh-Hans", drop_markers={"models": ("可下载",)}),
                smoke_common.EXIT_FAIL,
                "atspi",
                [],
            ),
            (
                "leaked_on_settings_desktop",
                "zh-Hans",
                lambda pid: _InteractiveStudioDesktop(pid, "zh-Hans", inject_leaks={"settings:desktop": ("update.action.check",)}),
                smoke_common.EXIT_FAIL,
                "atspi",
                ["update.action.check"],
            ),
            ("no_atspi", "zh-Hans", lambda _: None, smoke_common.EXIT_SKIPPED_OFFLINE, "degraded_no_atspi", []),
        )

        for label, locale, desktop_factory, want_rc, want_mode, want_leaked in scenarios:
            with self.subTest(case=label), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                b, out, hh = root / "inferyard-studio", root / "out", root / "hh"
                b.write_bytes(b"x"); hh.mkdir()
                launched: list[_FakePopen] = []

                def fpopen(cmd: Sequence[str], *, env: Mapping[str, str] | None = None, log: list[_FakePopen] = launched, **_: BinaryIO | int | None) -> _FakePopen:
                    p = _FakePopen(cmd, env=env, pid=6262)
                    log.append(p)
                    return p

                desk = desktop_factory(6262)
                has_atspi = desk is not None
                with (
                    patch.object(smoke_common, "verify_release_binary", return_value=smoke_common.ReleaseBinaryCheck(True, 0, 2)),
                    patch.object(smoke_linux_atspi.subprocess, "Popen", side_effect=fpopen),
                    patch.object(smoke_linux_atspi, "_query_leftovers", return_value=()),
                    contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()),
                ):
                    rc = smoke_linux_atspi.main(
                        ["--binary", str(b), "--out-dir", str(out), "--locale", locale, "--timeout", "0.4"],
                        platform_name="linux", host_home=hh, env_override={"WAYLAND_DISPLAY": "wayland-0"},
                        desktop_loader=lambda d=desk, ok=has_atspi: (d, "") if ok else (None, "no gi"),
                    )
                doc = json.loads((out / "run.json").read_text(encoding="utf-8"))
                self.assertEqual((rc, doc["accessibility_mode"], doc["leaked_i18n_keys"]), (want_rc, want_mode, want_leaked))
                self.assertIn(signal.SIGTERM, launched[0].signals)
                if want_rc == smoke_common.EXIT_PASS:
                    self.assertEqual(len(doc["pages_visited"]), 9)
                    self.assertIn("settings:about", doc["pages_visited"])
                    assert isinstance(desk, _InteractiveStudioDesktop)
                    self.assertEqual(len(desk.invoked_pages), 8)

    def test_windows_uia_probe_prefers_invokable_targets_and_retries_missing_pattern(self) -> None:
        script = smoke_windows_uia.UIA_PROBE_PS
        self.assertIn("function Test-UiaInvokable($el, [bool]$isTab)", script)
        self.assertIn("if (Test-UiaInvokable $cur $isTab) { $score += 10 }", script)
        self.assertIn("if (Test-UiaInvokable $target ([bool]$step.is_tab)) { break }", script)
        self.assertNotIn('supports neither InvokePattern nor SelectionItemPattern"\n            break', script)

    def test_build_release_binary_and_shutdown_isolated_daemon(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            built_cmds: list[list[str]] = []

            def fake_build(cmd: Sequence[str], **_: bool | float | Path | Mapping[str, str] | None) -> subprocess.CompletedProcess[str]:
                built_cmds.append(list(cmd))
                Path(cmd[cmd.index("-o") + 1]).write_text("bin", encoding="utf-8")
                return subprocess.CompletedProcess(list(cmd), 0, "", "")

            studio_bin = smoke_common.build_release_studio_binary(root / "out-lin", target_platform="linux", runner=fake_build)
            self.assertEqual([c[-1] for c in built_cmds], [".", "./cmd/inferyardd"])
            self.assertEqual(smoke_common.resolve_sibling_daemon_binary(studio_bin, target_platform="linux"), studio_bin.parent / "inferyardd")
            iso = smoke_common.build_isolated_env(
                root / "run-lin", target_platform="linux",
                base_env={"INFERYARD_NODE_SOCKET": str(root / "external.sock"), "INFERYARD_DAEMON_BINARY": "/opt/old/inferyardd"},
            )
            self.assertNotIn("INFERYARD_NODE_SOCKET", iso.env)
            self.assertNotIn("INFERYARD_DAEMON_BINARY", iso.env)
            calls: list[list[str]] = []

            def fake_daemon(cmd: Sequence[str], **_: bool | float | Path | Mapping[str, str] | None) -> subprocess.CompletedProcess[str]:
                calls.append(list(cmd))
                return subprocess.CompletedProcess(list(cmd), 0 if "shutdown" in cmd else 1, "", "")

            smoke_common.shutdown_isolated_daemon(studio_bin, iso, target_platform="linux", runner=fake_daemon, timeout=0.5)
            self.assertEqual(calls[0][1:5], ["node", "shutdown", "--state-dir", str(iso.node_state_dir)])
            self.assertEqual(calls[1][1:3], ["status", "--state-dir"])
            no_daemon_bin = root / "alone" / "inferyard-studio.exe"
            no_daemon_bin.parent.mkdir()
            no_daemon_bin.write_text("bin", encoding="utf-8")
            self.assertIsNone(smoke_common.resolve_sibling_daemon_binary(no_daemon_bin, target_platform="win32"))


if __name__ == "__main__":
    unittest.main()
