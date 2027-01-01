"""Offline observations from synthetic packages, never release authorizations."""

from __future__ import annotations

import json
import plistlib
import subprocess
import sys
import tarfile
import tempfile
import unittest
from dataclasses import dataclass, replace
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_acceptance as acceptance
import release_acceptance_assets as packages
import release_acceptance_platform as checks
from release_acceptance_assets import common
from release_acceptance_platform import smoke_common as smoke


@dataclass(frozen=True)
class Fixture:
    version: str = "1.2.3"
    source_commit: str = "c" * 40
    source_tree: str = "e" * 40


PRODUCT = Fixture()
HUB_IDENTITY = PRODUCT.source_commit, PRODUCT.source_tree
TEAM = "AB12CD34EF"
MAC, WIN, LINUX = "darwin-arm64", "windows-amd64", "linux-amd64"


def _receipt(target: str, sums: dict[str, str], archive: bytes = b"fixture",
             binaries: tuple[bytes, bytes, bytes] = (b"studio", b"cli", b"daemon")) -> dict[str, common.JsonData]:
    name = common.archive_name(PRODUCT.version, target)
    prefix = common.distribution_name(PRODUCT.version, target) + "/"
    studio = ("InferYard Studio.app/Contents/MacOS/" if target == MAC else "") + common.executable_name(target)
    sums[name] = common.sha(archive)
    for index, filename in enumerate(packages.standalone_names(PRODUCT.version, target)):
        sums[filename] = common.sha(binaries[1 + index % 2])
    goos, arch = target.split("-")
    return {
        "kind": common.PACKAGE_KIND, "target": target, "source_dirty": False, "version": PRODUCT.version,
        "source_commit": PRODUCT.source_commit, "archive": common.file_record(name, archive),
        "binary": common.file_record(prefix + studio, binaries[0]),
        "cli_binary": common.file_record(prefix + common.packaged_cli_relpath(target), binaries[1]),
        "daemon_binary": common.file_record(prefix + common.packaged_daemon_relpath(target), binaries[2]),
        "build_info": {"go_version": "go", "goos": goos, "goarch": arch, "vcs_time": "now",
                       "vcs_revision": PRODUCT.source_commit, "vcs_modified": False, "tags": ["release", "mygo_noinspector"]},
    }


def _report(binary: Path, target: str) -> smoke.SmokeRunReport:
    suite, system, mode, _ = checks.SMOKES[target]
    plan = smoke.smoke_navigation_plan()
    pages = [smoke.PageSnapshot(plan.landing_page_id, 5, plan.required_landing_controls)]
    pages.extend(smoke.PageSnapshot(step.page_id, 5, step.expected_markers) for step in plan.steps)
    session = smoke.evaluate_smoke_session(smoke.DEFAULT_WINDOW_TITLE, pages)
    return smoke.SmokeRunReport(suite, system, "passed", 0, str(binary), smoke.DEFAULT_LOCALE, 1.5,
                                smoke.DEFAULT_WINDOW_TITLE, session.node_count, pages_visited=session.pages_visited,
                                page_results=session.page_results, accessibility_mode=mode)


class ReleaseAcceptanceTests(unittest.TestCase):
    def setUp(self) -> None:
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        self.sums: dict[str, str] = {}
        self.receipts = {target: _receipt(target, self.sums) for target in common.TARGETS}

    def bind_fixture(self) -> None:
        self.checksums = "".join(f"{v}  {k}\n" for k, v in sorted(self.sums.items())).encode()
        self.ref = SimpleNamespace(build=SimpleNamespace(source=PRODUCT), artifact_id=10, checksums_sha256=common.sha(self.checksums))

    def test_actual_smoke_receipt_and_failed_or_incomplete_runs(self) -> None:
        for target in (LINUX, WIN):
            binary = self.root / common.executable_name(target)
            report = _report(binary, target)
            path = smoke.write_run_report(self.root, report)
            self.assertEqual(checks._smoke_report(path, binary, target), (report.suite, packages.sha256_file(path)))
            for bad in (
                replace(report, status="dry_run"), replace(report, status="skipped_busy"), replace(report, exit_code=75),
                replace(report, binary=str(self.root / "bin" / binary.name)), replace(report, leftover_pids=(42,)),
                replace(report, host_inferyard_unchanged=False), replace(report, accessibility_mode="degraded_no_atspi"),
                replace(report, pages_visited=report.pages_visited[:-1]), replace(report, page_results=report.page_results[1:]),
                replace(report, page_results=(*report.page_results[:-1], replace(report.page_results[-1], ok=False))),
            ):
                smoke.write_run_report(self.root, bad)
                with self.subTest(target=target, status=bad.status), self.assertRaises(ValueError):
                    checks._smoke_report(path, binary, target)

    @unittest.skipIf(sys.platform == "win32", "POSIX executable fixture")
    def test_linux_archive_executes_its_own_programs_and_rejects_replacement(self) -> None:
        prefix = common.distribution_name(PRODUCT.version, LINUX)
        folder = self.root / prefix
        folder.mkdir()
        shebang = f"#!{sys.executable}\nimport sys\narg = sys.argv[1]\n"
        scripts = (
            "print('help')\nsys.exit(2 if arg == '--debug-ui' else 0)",
            "print('inferyard 1.2.3' if arg == '--version' else '{\"tool_version\":\"1.2.3\",\"os\":\"linux\",\"arch\":\"amd64\"}')",
            "print('inferyardd 1.2.3' if arg == '--version' else '--tsnet pairing requires --hub')\nsys.exit(2 if arg == 'node' else 0)",
        )
        studio, cli, daemon = ((shebang + script).encode() for script in scripts)
        for name, data in zip(("inferyard-studio", "inferyard", "inferyardd"), (studio, cli, daemon), strict=True):
            (folder / name).write_bytes(data)
            (folder / name).chmod(0o700)
        for name, data in zip(packages.standalone_names(PRODUCT.version, LINUX), (cli, daemon), strict=True):
            (self.root / name).write_bytes(data)
        archive = self.root / (prefix + ".tar.gz")
        with tarfile.open(archive, "w:gz") as bundle:
            bundle.add(folder, arcname=prefix)
        receipt = _receipt(LINUX, self.sums, archive.read_bytes(), (studio, cli, daemon))
        report = _report(Path("dummy"), LINUX).to_json_dict()
        self.bind_fixture()
        self.ref.build.packages = (SimpleNamespace(target=LINUX, archive_sha256=common.sha(archive.read_bytes()),
                                                   studio_sha256=common.sha(studio), cli_sha256=common.sha(cli),
                                                   daemon_sha256=common.sha(daemon), app_sha256=None),)
        driver = self.root / "smoke_linux_atspi.py"
        driver.write_text(
            "import sys, json\nfrom pathlib import Path\n"
            "binary = Path(sys.argv[2])\nassert binary.is_file() and binary.parent.parent.name == 'extracted'\n"
            f"doc = {report!r}\ndoc['binary'] = str(binary)\nout = Path(sys.argv[4])\nout.mkdir()\n"
            "(out / 'run.json').write_text(json.dumps(doc))\n", encoding="utf-8")
        with (patch.object(checks, "native_target", return_value=LINUX), patch.object(packages, "native_target", return_value=LINUX),
              patch.object(checks, "host_snapshot", return_value={}), patch.object(checks, "UI", self.root),
              patch.object(checks, "_require_clean_processes")):
            result = checks.measure_platform(self.ref, self.root, self.checksums, receipt)
            self.assertEqual(result.package.studio, common.sha(studio))
            self.assertEqual(len(result.commands), 11)
            driver.write_text("raise SystemExit(0)", encoding="utf-8")
            with self.assertRaisesRegex(ValueError, "invalid suite"):
                checks.measure_platform(self.ref, self.root, self.checksums, receipt)
            with self.assertRaisesRegex(ValueError, "differs from sealed candidate"):
                checks.measure_platform(self.ref, self.root, self.checksums, {**receipt, "binary": common.file_record(prefix + "/inferyard-studio", b"different")})
            with patch.object(self.ref.build.packages[0], "studio_sha256", "8" * 64), self.assertRaisesRegex(ValueError, "checksum mismatch: inferyard-studio$"):
                checks.measure_platform(self.ref, self.root, self.checksums)
            archive.write_bytes(b"other package")
            with self.assertRaisesRegex(ValueError, "checksum mismatch"):
                checks.measure_platform(self.ref, self.root, self.checksums, receipt)

    def test_process_inventory_rejects_a_daemon_outside_the_ui_subdirectory(self) -> None:
        for stdout in ("", f"{self.root}/extracted/inferyardd node serve"):
            with patch.object(subprocess, "run", return_value=subprocess.CompletedProcess([], 0, stdout=stdout)):
                with self.assertRaisesRegex(ValueError, "processes remain"):
                    checks._require_clean_processes(self.root)

    def test_mac_requires_mounted_signature_and_successful_detach(self) -> None:
        expected = packages.expected_package(PRODUCT, MAC, self.sums, self.receipts[MAC], TEAM)
        mount = self.root / "mounted"
        app = mount / "InferYard Studio.app"
        programs = app / "Contents/MacOS"
        programs.mkdir(parents=True)
        metadata = app / "Contents/Info.plist"
        metadata.write_bytes(plistlib.dumps({"CFBundleExecutable": "inferyard-studio", "CFBundleShortVersionString": PRODUCT.version}))
        (programs / "inferyard-studio").write_bytes(b"studio")
        (programs / "inferyard").write_bytes(b"cli")
        (programs / "inferyardd").write_bytes(b"daemon")
        from release_workflow import app_digest

        expected = replace(expected, app_sha256=app_digest(app))
        dmg = self.root / common.archive_name(PRODUCT.version, MAC)
        dmg.write_bytes(b"fixture")
        for name, _ in expected.standalone:
            (self.root / name).write_bytes(b"daemon" if name.startswith("inferyardd-") else b"cli")
        with (patch.object(packages, "native_target", return_value=MAC), patch.object(packages.subprocess, "run") as run,
              patch.object(packages, "verify_signed_artifacts", side_effect=SystemExit("unsigned")) as verify):
            with self.assertRaisesRegex(SystemExit, "unsigned"), packages.open_package(self.root, self.root, PRODUCT, expected):
                self.fail("unsigned DMG reached execution")
            self.assertEqual(verify.call_args.kwargs["app_path"], app)
            self.assertEqual(verify.call_args.kwargs["dmg_path"], dmg)
            self.assertEqual(len(verify.call_args.kwargs["cli_paths"]), 6)
            self.assertEqual(run.call_args.args[0], ["hdiutil", "detach", str(mount)])
            verify.side_effect = None
            changed = replace(expected, app_sha256="3" * 64)
            with self.assertRaisesRegex(ValueError, "app digest"), packages.open_package(self.root, self.root, PRODUCT, changed):
                self.fail("different app reached execution")
            run.side_effect = [None, subprocess.CalledProcessError(1, "detach")]
            with self.assertRaises(subprocess.CalledProcessError), packages.open_package(self.root, self.root, PRODUCT, expected) as paths:
                self.assertEqual(paths.studio, programs / "inferyard-studio")

    def test_xctest_requires_original_app_and_actual_test_marker(self) -> None:
        app = self.root / "mounted/InferYard Studio.app"
        (self.root / "Results.xcresult").mkdir()
        report = self.root / "run.json"
        report.write_text(json.dumps({"suite": "release", "app": str(app), "exit_code": 0}), encoding="utf-8")
        log = self.root / "xcodebuild.log"
        log.write_text("TEST SUCCEEDED", encoding="utf-8")
        with self.assertRaisesRegex(ValueError, "missing XCTest"):
            checks._xctest_report(self.root, "release", app)
        log.write_text(checks.run_release.PASS_MARKER, encoding="utf-8")
        with self.assertRaisesRegex(ValueError, "invalid release"):
            checks._xctest_report(self.root, "release", self.root / app.name)
        self.assertEqual(checks._xctest_report(self.root, "release", app)[1], packages.sha256_file(report))

    def test_windows_installs_from_archive_and_requires_uninstall_and_clean_state(self) -> None:
        install = self.root / "installed"
        installer = self.root / "candidate.exe"
        uninstaller = install / "unins000.exe"

        def inno(cmd: list[str], *, check: bool) -> None:
            self.assertTrue(check)
            if cmd[0] == str(installer):
                self.assertIn("/NOICONS", cmd)
                self.assertIn("/TASKS=!addtopath", cmd)
                self.assertIn(f"/DIR={install}", cmd)
                install.mkdir()
                uninstaller.touch()
            else:
                self.assertEqual(cmd[0], str(uninstaller))
                uninstaller.unlink()
                install.rmdir()

        with (patch.object(packages.subprocess, "run", side_effect=inno),
              patch.object(packages, "_windows_state", side_effect=["old", "old", "changed"])):
            with self.assertRaisesRegex(ValueError, "uninstaller changed PATH"), packages._windows(installer, install) as path:
                self.assertEqual(path, install)
        self.assertFalse(install.exists())
        with (patch.object(packages.subprocess, "run", side_effect=inno), patch.object(packages, "_windows_state", return_value="old")):
            with self.assertRaisesRegex(ValueError, "UI failure"), packages._windows(installer, install):
                raise ValueError("UI failure")
        self.assertFalse(install.exists())

    def test_hub_requires_executed_go_tests_rpc_route_and_http_response(self) -> None:
        path = self.root / "observations.json"
        self.bind_fixture()
        events = json.dumps({"Test": "TestRemoteNodeTSNetReal", "Action": "pass"})
        doc: dict[str, common.JsonData] = {
            "node_id": "node", "platform": "linux/amd64", "source_hint": "Tailscale", "route_kind": "tailscale",
            "device_rpc_ok": True, "snapshot_bytes": 123, "tunnel_checked": True, "tunnel_status": 200,
            "tunnel_body": "probe", "tunnel_port": 23456,
        }
        path.write_text(json.dumps(doc), encoding="utf-8")
        hub = acceptance._hub_report(self.ref, "tsnet", LINUX, events, path, 23456, "probe", HUB_IDENTITY)
        self.assertEqual((hub.node_id, hub.snapshot_bytes), ("node", 123))
        for output in ("", events.replace("pass", "skip"), events.replace("pass", "fail")):
            with self.subTest(events=output), self.assertRaises(ValueError):
                acceptance._hub_report(self.ref, "tsnet", LINUX, output, path, 23456, "probe", HUB_IDENTITY)
        for key, bad in (("route_kind", "lan"), ("source_hint", "LAN"), ("device_rpc_ok", False), ("snapshot_bytes", 0),
                         ("platform", "windows/amd64"), ("tunnel_status", 500), ("tunnel_checked", False),
                         ("node_id", ""), ("tunnel_body", "wrong"), ("tunnel_port", 0)):
            path.write_text(json.dumps({**doc, key: bad}), encoding="utf-8")
            with self.subTest(key=key), self.assertRaises(ValueError):
                acceptance._hub_report(self.ref, "tsnet", LINUX, events, path, 23456, "probe", HUB_IDENTITY)
        path.write_text(json.dumps({**doc, "platform": "windows/amd64", "route_kind": "lan", "source_hint": "LAN"}), encoding="utf-8")
        events = "\n".join(json.dumps({"Test": test, "Action": "pass"}) for test in acceptance.HUB_TESTS["lan"])
        self.assertEqual(acceptance._hub_report(self.ref, "lan", WIN, events, path, 23456, "", HUB_IDENTITY).node_id, "node")

    def test_peer_requires_actual_candidate_daemon_and_probe_hits(self) -> None:
        name = packages.standalone_names(PRODUCT.version, LINUX)[1]
        daemon = self.root / name
        daemon.write_bytes(b"daemon")
        self.bind_fixture()
        summary = {"mode": "tsnet-join", "status": "passed", "node_id": "node", "tunnel_port": 23456,
                   "allowed_tunnel_ports": [23456], "tunnel_hits": 0}
        with (patch.object(acceptance, "native_target", return_value=LINUX), patch.object(acceptance, "host_snapshot", return_value={}),
              patch.object(acceptance.peer, "run_tsnet_join", return_value=summary) as run):
            def measure() -> acceptance.PeerEvidence:
                return acceptance.measure_peer(self.ref, self.root, self.checksums, mode="tsnet", code="fixture", port=23456,
                                               hub="fixture", ca_sha256="a" * 64, body="probe")

            with self.assertRaisesRegex(ValueError, "tunnel hit"):
                measure()
            summary["tunnel_hits"] = 1
            self.assertEqual(measure().daemon, self.sums[name])
            self.assertEqual(run.call_args.kwargs["daemon"], daemon)
            daemon.write_bytes(b"rebuilt")
            with self.assertRaisesRegex(ValueError, "checksum mismatch"):
                measure()
            self.assertEqual(run.call_count, 2)

    def test_receipt_must_describe_clean_matching_build_and_final_package(self) -> None:
        original = self.receipts[MAC]
        for changes in ({"version": "1.2.4"}, {"source_dirty": True}, {"source_commit": "b" * 40},
                        {"target": WIN}, {"build_info": None}, {"binary": None},
                        {"archive": common.file_record(common.archive_name(PRODUCT.version, MAC), b"before staple")}):
            with self.subTest(fields=list(changes)), self.assertRaises(ValueError):
                packages.expected_package(PRODUCT, MAC, self.sums, {**original, **changes}, TEAM)
        with self.assertRaisesRegex(ValueError, "Apple team"):
            packages.expected_package(PRODUCT, MAC, self.sums, original, "")
        for target in (WIN, LINUX):
            name = packages.standalone_names(PRODUCT.version, target)[0]
            with self.assertRaisesRegex(ValueError, "embedded tool mismatch"):
                packages.expected_package(PRODUCT, target, {**self.sums, name: "0" * 64}, self.receipts[target], "")

    def test_hub_process_failure_invalidates_even_a_written_receipt(self) -> None:
        self.bind_fixture()
        ready = self.root / "ready.json"

        def fail(cmd: list[str], *, cwd: Path, env: dict[str, str], text: bool, capture_output: bool, check: bool) -> None:
            self.assertTrue(cwd.is_dir() and text and capture_output and check)
            self.assertIn("-count=1", cmd)
            self.assertEqual(env["INFERYARD_LAN_SKIP_AGENT"], "0")
            ready.write_text("{}", encoding="utf-8")
            Path(env["INFERYARD_LAN_EVIDENCE_FILE"]).write_text('{"device_rpc_ok": true}', encoding="utf-8")
            raise subprocess.CalledProcessError(1, cmd)

        def prepare(control: Path, product: Path, source: Fixture, env: dict[str, str]) -> str:
            self.assertTrue(control.is_dir() and source == PRODUCT and env["GOWORK"] == "off")
            (product / "studio").mkdir(parents=True)
            return "f" * 40

        with (patch.object(acceptance, "native_target", return_value=MAC), patch.object(subprocess, "run", side_effect=fail),
              patch.object(acceptance, "prepare_hub", side_effect=prepare), patch.object(acceptance, "inspect_hub", return_value=HUB_IDENTITY)):
            with self.assertRaises(subprocess.CalledProcessError):
                acceptance.measure_hub(self.ref, "lan", WIN, ready, port=23456)
            self.assertFalse(ready.exists())
            ready.write_text("previous", encoding="utf-8")
            with self.assertRaisesRegex(ValueError, "invalid Hub setup"):
                acceptance.measure_hub(self.ref, "lan", WIN, ready, port=23456)
            self.assertEqual(ready.read_text(encoding="utf-8"), "previous")

    def test_exact_coverage_on_authenticated_inputs_only(self) -> None:
        self.bind_fixture()
        platforms: list[checks.PlatformEvidence] = []
        for target in (MAC, WIN, LINUX):
            package = packages.expected_package(PRODUCT, target, self.sums, self.receipts[target], TEAM)
            if target == MAC:
                package = replace(package, app_sha256="4" * 64)
            commands = tuple((name, plan[1]) for name, plan in checks.cli_plan().items())
            names = ("engines-real-lightweight", "release", "full-surface", "remote-node-loopback", "engines-r2-smoke") if target == MAC else (checks.SMOKES[target][0],)
            platforms.append(checks.PlatformEvidence(self.ref, package, commands, tuple((name, "f" * 64) for name in names)))
        peers: list[acceptance.PeerEvidence] = []
        hubs: list[acceptance.HubEvidence] = []
        for mode, target in (("lan", WIN), ("tsnet", WIN), ("tsnet", LINUX)):
            node = f"{mode}-{target}"
            daemon = self.sums[packages.standalone_names(PRODUCT.version, target)[1]]
            port, body = (23456, node) if mode == "tsnet" else (0, "")
            hubs.append(acceptance.HubEvidence(self.ref, mode, target, node, 1024, port, body, *HUB_IDENTITY))
            peers.append(acceptance.PeerEvidence(self.ref, mode, target, node, daemon, port, 1, body))

        def verify() -> None:
            acceptance.check_coverage(self.ref, self.checksums, TEAM, platforms, hubs, peers)

        sealed = tuple(SimpleNamespace(target=p.package.target, archive_sha256=p.package.archive,
                                       studio_sha256=p.package.studio, cli_sha256=p.package.cli,
                                       daemon_sha256=p.package.daemon, app_sha256=p.package.app_sha256) for p in platforms)
        self.ref.build.packages = sealed
        verify()
        with patch.object(sealed[0], "studio_sha256", "1" * 64), self.assertRaisesRegex(ValueError, "package mismatch"):
            verify()
        with self.assertRaisesRegex(ValueError, "SHA256SUMS"):
            acceptance.check_coverage(self.ref, self.checksums + b"\n", TEAM, platforms, hubs, peers)
        for group in (platforms, peers, hubs):
            for idx in range(len(group)):
                prev = group.pop(idx)
                with self.assertRaises(ValueError):
                    verify()
                group.insert(idx, replace(prev, candidate=SimpleNamespace(**{**vars(self.ref), "artifact_id": 11})))
                with self.assertRaisesRegex(ValueError, "candidate"):
                    verify()
                group[idx] = prev
        mac = platforms[0]
        for bad in (replace(mac, reports=mac.reports[:-1]), replace(mac, commands=mac.commands[:-1]),
                    replace(mac, package=replace(mac.package, signing_team="")),
                    replace(mac, package=replace(mac.package, studio="a" * 64)),
                    replace(mac, package=replace(mac.package, archive="a" * 64)), platforms[1]):
            platforms[0] = bad
            with self.assertRaises(ValueError):
                verify()
        platforms[0] = mac
        tsnet = peers[-1]
        for bad_peer in (replace(tsnet, tunnel_hits=0), replace(tsnet, tunnel_hits=True), replace(tsnet, body="other"),
                         replace(tsnet, daemon="d" * 64), replace(tsnet, node_id="other"), replace(tsnet, tunnel_port=1)):
            peers[-1] = bad_peer
            with self.assertRaises(ValueError):
                verify()
        peers[-1] = tsnet
        hubs[0] = replace(hubs[0], node_id="other")
        with self.assertRaisesRegex(ValueError, "pairing"):
            verify()
        with self.assertRaisesRegex(ValueError, "evidence type"):
            acceptance.check_coverage(self.ref, self.checksums, TEAM, json.loads('[{"passed":true}]'), [], [])


if __name__ == "__main__":
    unittest.main()
