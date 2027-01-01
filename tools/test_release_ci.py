"""Unit tests for tools/release_ci.py."""

from __future__ import annotations

import errno
import hashlib
import io
import json
import os
import re
import subprocess
import sys
import tempfile
import unittest
import urllib.request
from collections.abc import Callable
from pathlib import Path
from types import TracebackType
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_ci

_GO_TARGETS = ("darwin-arm64", "darwin-amd64", "linux-amd64", "linux-arm64", "windows-amd64.exe")


class _FakeResp(io.BytesIO):
    def __enter__(self) -> _FakeResp:
        return self

    def __exit__(self, *_: type[BaseException] | BaseException | TracebackType | None) -> None:
        self.close()


def _runner_opener(body: bytes) -> Callable[[urllib.request.Request], _FakeResp]:
    def opener(req: urllib.request.Request, **_: float) -> _FakeResp:
        assert req.full_url.endswith("/actions/runners?per_page=100")
        return _FakeResp(body)
    return opener


class ReleaseCITests(unittest.TestCase):
    def _seed_release_assets(self, assets: Path, version: str = "0.0.45") -> dict[str, bytes]:
        assets.mkdir(parents=True, exist_ok=True)
        payloads = {
            f"inferyard-studio-v{version}-darwin-arm64.dmg": b"studio-darwin",
            f"inferyard-studio-v{version}-linux-amd64.tar.gz": b"studio-linux",
            f"inferyard-studio-v{version}-windows-amd64.exe": b"studio-windows",
            **{f"{kind}-v{version}-{t}": f"{kind}-{t}".encode() for kind in ("inferyardd", "inferyard") for t in _GO_TARGETS},
        }
        for name, data in payloads.items():
            (assets / name).write_bytes(data)
        return payloads

    def test_validate_version_tag_push_dispatch_and_rejections(self) -> None:
        for retired in ("validate-version", "write-candidate-manifest"):
            with self.subTest(command=retired), mock.patch("sys.stderr", io.StringIO()), self.assertRaises(SystemExit) as error:
                release_ci.main([retired])
            self.assertEqual(error.exception.code, 2)


    def test_select_darwin_runner_api_and_fallback(self) -> None:
        build_labels = [{"name": "self-hosted"}, {"name": "macOS"}, {"name": "ARM64"}, {"name": "macos-build"}]
        gui_only_labels = [{"name": "self-hosted"}, {"name": "macOS"}, {"name": "ARM64"}, {"name": "macos-gui"}]
        online = json.dumps({"runners": [{"status": "online", "labels": build_labels}]}).encode()
        out, _ = release_ci.select_darwin_runner(token="tok", repo="o/r", self_hosted_var="", opener=_runner_opener(online))
        self.assertEqual((out["is_self_hosted"], json.loads(out["runner_json"])), ("true", ["self-hosted", "macOS", "ARM64", "macos-build"]))

        extra = json.dumps({"runners": [{"status": "online", "labels": build_labels}, {"status": "online", "labels": [*build_labels, {"name": "64g"}]}]}).encode()
        e_out, e_reason = release_ci.select_darwin_runner(token="tok", repo="o/r", self_hosted_var="", opener=_runner_opener(extra))
        self.assertEqual((e_out["is_self_hosted"], json.loads(e_out["runner_json"])), ("true", ["self-hosted", "macOS", "ARM64", "macos-build"]))
        self.assertNotIn("64g", e_reason)

        wrong_label = json.dumps({"runners": [{"status": "online", "busy": False, "labels": gui_only_labels}]}).encode()
        wl_out, wl_reason = release_ci.select_darwin_runner(token="tok", repo="o/r", self_hosted_var="", opener=_runner_opener(wrong_label))
        self.assertEqual((wl_out["is_self_hosted"], json.loads(wl_out["runner_json"])), ("false", "macos-15"))
        self.assertIn("offline", wl_reason)

        offline = json.dumps({"runners": [{"status": "offline", "labels": build_labels}]}).encode()
        off_out, off_reason = release_ci.select_darwin_runner(token="tok", repo="o/r", self_hosted_var="", opener=_runner_opener(offline))
        self.assertEqual((off_out["is_self_hosted"], json.loads(off_out["runner_json"])), ("false", "macos-15"))
        self.assertIn("offline", off_reason)

        with self.assertRaisesRegex(RuntimeError, "allow_hosted_fallback=false"):
            release_ci.select_darwin_runner(
                token="tok", repo="o/r", self_hosted_var="", allow_hosted_fallback=False, opener=_runner_opener(offline)
            )
        busy = json.dumps({"runners": [{"status": "online", "busy": True, "labels": build_labels}]}).encode()
        with self.assertRaisesRegex(RuntimeError, "busy.*allow_hosted_fallback=false"):
            release_ci.select_darwin_runner(
                token="tok", repo="o/r", self_hosted_var="", allow_hosted_fallback=False, opener=_runner_opener(busy)
            )
        with self.assertRaisesRegex(RuntimeError, "allow_hosted_fallback=false"):
            release_ci.select_darwin_runner(token="", repo="o/r", self_hosted_var="", allow_hosted_fallback=False)
        ok_strict, _ = release_ci.select_darwin_runner(
            token="tok", repo="o/r", self_hosted_var="", allow_hosted_fallback=False, opener=_runner_opener(online)
        )
        self.assertEqual((ok_strict["is_self_hosted"], json.loads(ok_strict["runner_json"])), ("true", ["self-hosted", "macOS", "ARM64", "macos-build"]))

        self.assertEqual(release_ci.select_darwin_runner(token="", repo="o/r", self_hosted_var="")[0]["is_self_hosted"], "false")
        self.assertEqual(release_ci.select_darwin_runner(token="", repo="o/r", self_hosted_var="true")[0]["is_self_hosted"], "true")

        def broken(req: urllib.request.Request, **_: float) -> _FakeResp:
            raise OSError(f"network down: {req.full_url}")

        err_out, err_reason = release_ci.select_darwin_runner(token="tok", repo="o/r", self_hosted_var="", opener=broken)
        self.assertEqual(err_out["is_self_hosted"], "false")
        self.assertIn("runner API check failed", err_reason)

    def test_probe_all_runners_single_api_call_and_fallbacks(self) -> None:
        calls: list[str] = []
        payload = json.dumps({
            "runners": [
                {"status": "online", "busy": False, "labels": [{"name": "self-hosted"}, {"name": "macOS"}, {"name": "ARM64"}, {"name": "macos-gui"}]},
                {"status": "online", "busy": True, "labels": [{"name": "self-hosted"}, {"name": "Linux"}, {"name": "X64"}]},
                {"status": "offline", "busy": False, "labels": [{"name": "self-hosted"}, {"name": "Windows"}, {"name": "X64"}]},
            ]
        }).encode("utf-8")

        def fake_open(req: urllib.request.Request, **_: float) -> _FakeResp:
            calls.append(req.full_url)
            return _FakeResp(payload)

        out, reason = release_ci.probe_all_runners("tok", "evolocal/inferyard", {}, fake_open)
        self.assertEqual(len(calls), 1)
        self.assertIn("/repos/evolocal/inferyard/actions/runners?per_page=100", calls[0])
        self.assertEqual(out["darwin_is_self_hosted"], "true")
        self.assertEqual(json.loads(out["darwin_runner_json"]), ["self-hosted", "macOS", "ARM64", "macos-gui"])
        self.assertEqual(out["linux_is_self_hosted"], "true")
        self.assertEqual(json.loads(out["linux_runner_json"]), ["self-hosted", "Linux", "X64"])
        self.assertEqual(out["windows_is_self_hosted"], "false")
        self.assertEqual(json.loads(out["windows_runner_json"]), "windows-2025")
        self.assertIn("API probe", reason)

        build_only_mac = json.dumps({
            "runners": [
                {"status": "online", "busy": False, "labels": [{"name": "self-hosted"}, {"name": "macOS"}, {"name": "ARM64"}, {"name": "macos-build"}]},
            ]
        }).encode("utf-8")
        out_bo, _ = release_ci.probe_all_runners("tok", "o/r", {}, _runner_opener(build_only_mac))
        self.assertEqual((out_bo["darwin_is_self_hosted"], json.loads(out_bo["darwin_runner_json"])), ("false", "macos-15"))

        busy_mac = json.dumps({
            "runners": [
                {"status": "online", "busy": True, "labels": [{"name": "self-hosted"}, {"name": "macOS"}, {"name": "ARM64"}, {"name": "macos-gui"}]},
                {"status": "online", "busy": False, "labels": [{"name": "self-hosted"}, {"name": "Windows"}, {"name": "X64"}]},
            ]
        }).encode("utf-8")
        out_busy, reason_busy = release_ci.probe_all_runners(
            "tok", "o/r", {}, _runner_opener(busy_mac)
        )
        self.assertEqual((out_busy["darwin_is_self_hosted"], json.loads(out_busy["darwin_runner_json"])), ("false", "macos-15"))
        self.assertEqual((out_busy["linux_is_self_hosted"], json.loads(out_busy["linux_runner_json"])), ("false", "ubuntu-24.04"))
        self.assertEqual((out_busy["windows_is_self_hosted"], json.loads(out_busy["windows_runner_json"])), ("true", ["self-hosted", "Windows", "X64"]))
        self.assertIn("busy->macos-15", reason_busy)

        env_out, env_reason = release_ci.probe_all_runners(
            "", "o/r", {"MACOS_SELF_HOSTED_RUNNER": "true", "ENGINE_GATE_LINUX_RUNNER": "1", "ENGINE_GATE_WINDOWS_RUNNER": "false"}
        )
        self.assertEqual((env_out["darwin_is_self_hosted"], env_out["linux_is_self_hosted"], env_out["windows_is_self_hosted"]), ("true", "true", "false"))
        self.assertIn("env var fallback", env_reason)

        def broken(req: urllib.request.Request, **_: float) -> _FakeResp:
            raise OSError(f"network down: {req.full_url}")

        err_out, err_reason = release_ci.probe_all_runners("tok", "o/r", {"ENGINE_GATE_WINDOWS_RUNNER": "true"}, broken)
        self.assertEqual((err_out["darwin_is_self_hosted"], err_out["linux_is_self_hosted"], err_out["windows_is_self_hosted"]), ("false", "false", "true"))
        self.assertIn("runner API check failed", err_reason)

    def test_verify_cli_smoke_dmg_and_sha256sums(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            (root / "versions.json").write_text('{"tool_version": "0.0.40"}', encoding="utf-8")
            (root / "studio_report.schema.json").write_text('{"$id": "urn:test"}', encoding="utf-8")
            with self.assertRaisesRegex(SystemExit, "tool_version mismatch"):
                release_ci.verify_cli_smoke(root, "0.0.41")
            (root / "versions.json").write_text('{"tool_version": "0.0.41"}', encoding="utf-8")
            (root / "studio_report.schema.json").write_text("{}", encoding="utf-8")
            with self.assertRaisesRegex(SystemExit, r"schema missing \$id"):
                release_ci.verify_cli_smoke(root, "0.0.41")
            (root / "studio_report.schema.json").write_text('{"$id": "urn:test"}', encoding="utf-8")
            release_ci.verify_cli_smoke(root, "0.0.41")

            mnt = root / "dmg"
            (mnt / "InferYard Studio.app").mkdir(parents=True)
            with self.assertRaisesRegex(SystemExit, "unexpected DMG entries"):
                release_ci.verify_dmg_entries(mnt)
            (mnt / "Applications").mkdir()
            (mnt / ".DS_Store").write_text("", encoding="utf-8")
            release_ci.verify_dmg_entries(mnt)

            assets = root / "assets"
            payloads = self._seed_release_assets(assets)
            expected = [f"{hashlib.sha256(payloads[n]).hexdigest()}  {n}" for n in sorted(payloads)]
            self.assertEqual(release_ci.generate_sha256sums(assets).read_text(encoding="utf-8").splitlines(), expected)
            self.assertEqual(release_ci.generate_sha256sums(assets).read_text(encoding="utf-8").splitlines(), expected)

            self.assertEqual(release_ci.verify_sha256sums(assets, expected_version="0.0.45"), assets / "SHA256SUMS")
            with self.assertRaisesRegex(SystemExit, "version mismatch"):
                release_ci.verify_sha256sums(assets, expected_version="0.0.46")

    def test_candidate_checksums_reject_stale_extra_and_ambiguous_entries(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            directory = Path(td)
            self._seed_release_assets(directory)
            with self.assertRaisesRegex(SystemExit, "SHA256SUMS missing"):
                release_ci.verify_sha256sums(directory)
            sums = release_ci.generate_sha256sums(directory)
            original = sums.read_bytes()
            first, *rest = original.splitlines(keepends=True)
            for content, reason in ((first + original, "duplicate"), (b"bad  unknown\n", "malformed"),
                                    (b"".join(rest), "file set mismatch")):
                sums.write_bytes(content)
                with self.subTest(reason=reason), self.assertRaisesRegex(SystemExit, reason):
                    release_ci.verify_sha256sums(directory)
                self.assertEqual(sums.read_bytes(), content)
            sums.write_bytes(original)
            self.assertEqual(release_ci.verify_sha256sums(directory), sums)
            self.assertEqual(sums.read_bytes(), original)
            manifest = directory / "candidate-manifest.json"
            manifest.write_bytes(b"{}")
            self.assertEqual(release_ci.verify_sha256sums(directory), sums)
            self.assertEqual(manifest.read_bytes(), b"{}")
            (directory / "candidate-ref.json").write_bytes(b"{}")
            with self.assertRaisesRegex(SystemExit, "expected 13 release assets"):
                release_ci.verify_sha256sums(directory)
            self.assertEqual(sums.read_bytes(), original)

    def test_generate_sha256sums_rejects_invalid_asset_sets(self) -> None:
        for kind in ("inferyardd", "inferyard"):
            for target in _GO_TARGETS:
                with self.subTest(kind=kind, missing=target), tempfile.TemporaryDirectory() as td:
                    assets = Path(td) / "assets"
                    self._seed_release_assets(assets)
                    (assets / f"{kind}-v0.0.45-{target}").unlink()
                    with self.assertRaisesRegex(SystemExit, f"missing required {kind}"):
                        release_ci.generate_sha256sums(assets)
                    (assets / "unexpected.bin").write_bytes(b"x")
                    with self.assertRaisesRegex(SystemExit, f"missing required {kind}"):
                        release_ci.generate_sha256sums(assets)

            with self.subTest(kind=kind, case="dup_exe_ver"), tempfile.TemporaryDirectory() as td:
                for label, mutate, regex in (
                    ("dup", lambda a, k=kind: (a / f"{k}-v0.0.44-linux-amd64").write_bytes(b"d"), f"duplicate {kind} release assets"),
                    ("no_exe", lambda a, k=kind: (a / f"{k}-v0.0.45-windows-amd64.exe").rename(a / f"{k}-v0.0.45-windows-amd64"), rf"{kind}-v\*-windows-amd64\.exe"),
                    ("ver", lambda a, k=kind: (a / f"{k}-v0.0.45-linux-amd64").rename(a / f"{k}-v0.0.44-linux-amd64"), f"mismatched {kind} release versions"),
                ):
                    assets = Path(td) / f"a-{label}"
                    self._seed_release_assets(assets)
                    mutate(assets)
                    with self.assertRaisesRegex(SystemExit, regex):
                        release_ci.generate_sha256sums(assets)

        with tempfile.TemporaryDirectory() as td:
            a1 = Path(td) / "cross"
            self._seed_release_assets(a1)
            for target in _GO_TARGETS:
                (a1 / f"inferyard-v0.0.45-{target}").rename(a1 / f"inferyard-v0.0.44-{target}")
            with self.assertRaisesRegex(SystemExit, r"studio=0\.0\.45 inferyardd=0\.0\.45 inferyard=0\.0\.44"):
                release_ci.generate_sha256sums(a1)

            a2 = Path(td) / "no_studio"
            self._seed_release_assets(a2)
            (a2 / "inferyard-studio-v0.0.45-darwin-arm64.dmg").unlink()
            with self.assertRaisesRegex(SystemExit, "missing required studio release assets"):
                release_ci.generate_sha256sums(a2)

            a3 = Path(td) / "extra"
            self._seed_release_assets(a3)
            (a3 / "extra.bin").write_bytes(b"x")
            with self.assertRaisesRegex(SystemExit, "expected 13 release assets"):
                release_ci.generate_sha256sums(a3)

    def test_required_go_binary_patterns_match_supported_targets(self) -> None:
        root = Path(__file__).resolve().parents[1]
        src = (root / "studio/internal/remotenode/lifecycle.go").read_text(encoding="utf-8")
        m = re.search(r"var\s+SupportedInferyarddTargets\s*=\s*\[\]\[2\]string\{(.*?)\n\}", src, re.DOTALL)
        assert m is not None
        supported = set(re.findall(r'\{\s*"([^"]+)"\s*,\s*"([^"]+)"\s*\}', m.group(1)))
        self.assertTrue(supported)
        for prefix, patterns in (("inferyardd", release_ci._REQUIRED_INFERYARDD_PATTERNS), ("inferyard", release_ci._REQUIRED_INFERYARD_PATTERNS)):
            expected = {f"{prefix}-v*-{os_n}-{arch}{'.exe' if os_n == 'windows' else ''}" for os_n, arch in supported}
            self.assertEqual({label for label, _ in patterns}, expected)

    def test_self_hosted_workflow_unit_steps_isolate_host_lock_dir(self) -> None:
        root = Path(__file__).resolve().parents[1]
        release_yml = (root / ".github/workflows/release.yml").read_text(encoding="utf-8")
        studio_block = release_yml.split("\n  studio:\n", 1)[1].split("\n  device-acceptance:\n", 1)[0]
        studio_header, studio_steps = studio_block.split("\n    steps:\n", 1)
        self.assertNotIn("runner.", studio_header)
        self.assertIn("HOST_LOCK_DIR: ${{ runner.temp }}/inferyard-host-lock", studio_steps)
        self.assertIn('mkdir -p "$HOST_LOCK_DIR"', studio_steps)
        self.assertIn('echo "INFERYARD_HOST_LOCK_DIR=$HOST_LOCK_DIR" >> "$GITHUB_ENV"', studio_steps)
        self.assertIn("allow_hosted_macos_fallback:", release_yml)
        self.assertIn("ALLOW_HOSTED_MACOS_FALLBACK:", release_yml)
        self.assertNotIn("Check Studio unit tests", studio_steps)
        self.assertNotIn("run_go_test_parallel.py", studio_steps)
        self.assertIn("-tags release,mygo_noinspector", studio_steps)
        self.assertIn("Verify release binary rejects --debug-ui", studio_steps)

        train_yml = (root / ".github/workflows/hardware-train.yml").read_text(encoding="utf-8")
        macos_block = train_yml.split("\n  macos-hardware:\n", 1)[1].split("\n      - name: Check macOS host lock for model E2E\n", 1)[0]
        job_header, steps_block = macos_block.split("\n    steps:\n", 1)
        self.assertNotIn("INFERYARD_HOST_LOCK_DIR", job_header)
        self.assertNotIn("runner.", job_header)
        for step_name in (
            "Run Go core and CLI test suite",
            "Build and smoke-test standalone Go inferyard & inferyardd binaries",
            "Run macOS Studio headless UI tests (CoreText)",
            "Run macOS core Go race-detector tests",
            "Unsigned macOS DMG packaging smoke",
        ):
            idx = steps_block.index(f"- name: {step_name}\n")
            next_idx = steps_block.find("\n      - name: ", idx + 1)
            step_block = steps_block[idx:] if next_idx == -1 else steps_block[idx:next_idx]
            self.assertIn("INFERYARD_HOST_LOCK_DIR: ${{ runner.temp }}/inferyard-host-lock", step_block, step_name)
            self.assertIn('mkdir -p "$INFERYARD_HOST_LOCK_DIR"', step_block, step_name)

    def test_check_host_lock_handles_permission_denied_and_symlink(self) -> None:
        if release_ci._FCNTL is None:
            self.skipTest("Unix flock host lock test requires fcntl")
        with tempfile.TemporaryDirectory() as td:
            lock_dir = Path(td)
            self.assertIsNone(release_ci.check_host_lock(lock_dir))
            for err_no, expected in (
                (errno.EACCES, "host lock unreadable"),
                (errno.EPERM, "host lock unreadable"),
                (errno.ELOOP, "unsafe host lock symlink"),
            ):
                with self.subTest(errno=err_no), mock.patch.object(
                    os, "open", side_effect=OSError(err_no, "denied")
                ):
                    reason = release_ci.check_host_lock(lock_dir)
                    self.assertIsNotNone(reason)
                    assert reason is not None
                    self.assertIn(expected, reason)

    def test_self_hosted_macos_workflows_support_aquarun_offscreen_isolation(self) -> None:
        root = Path(__file__).resolve().parents[1]
        for rel_path, job_marker in (
            (".github/workflows/release.yml", "\n  studio:\n"),
            (".github/workflows/hardware-train.yml", "\n  macos-hardware:\n"),
            (".github/workflows/engine-radar.yml", "\n  engine-gate-macos:\n"),
        ):
            text = (root / rel_path).read_text(encoding="utf-8")
            job_block = text.split(job_marker, 1)[1]
            idx = job_block.index("- name: Install mise tools (self-hosted macOS)\n")
            nxt = job_block.find("\n      - name: ", idx + 1)
            step_block = job_block[idx:] if nxt == -1 else job_block[idx:nxt]
            for token in (
                "timeout-minutes: 5",
                "GITHUB_TOKEN: ${{ secrets.GITHUB_TOKEN }}",
                'missing="$(mise ls --current --missing --json)"',
            ):
                self.assertIn(token, step_block, msg=f"{rel_path} missing {token}")

        train_text = (root / ".github/workflows/hardware-train.yml").read_text(encoding="utf-8")
        lock_step = train_text.split("- name: Check macOS host lock for model E2E\n", 1)[1].split("\n      - name: ", 1)[0]
        self.assertIn('if [ -n "${INFERYARD_HOST_LOCK_DIR:-}" ]; then', lock_step)
        self.assertIn('mkdir -p "$INFERYARD_HOST_LOCK_DIR"', lock_step)

        radar_text = (root / ".github/workflows/engine-radar.yml").read_text(encoding="utf-8")
        radar_step = radar_text.split("- name: Run pipelined macOS integration gate\n", 1)[1].split("\n      - name: ", 1)[0]
        self.assertIn('if [ -n "${INFERYARD_HOST_LOCK_DIR:-}" ]; then', radar_step)
        self.assertIn('mkdir -p "${INFERYARD_HOST_LOCK_DIR}"', radar_step)

        release_swift = (root / "studio/tests/ui/ReleaseUITests.swift").read_text(encoding="utf-8")
        self.assertIn('hostLockDirEnvKey: "INFERYARD_RELEASE_HOST_LOCK_DIR"', release_swift)

    def test_verify_sha256sums_and_release_r2_sync_backfill_contract(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            assets = Path(td)
            ver = "0.0.81"
            for name in (
                f"inferyard-studio-v{ver}-darwin-arm64.dmg",
                f"inferyard-studio-v{ver}-linux-amd64.tar.gz",
                f"inferyard-studio-v{ver}-windows-amd64.exe",
                f"inferyardd-v{ver}-darwin-arm64",
                f"inferyardd-v{ver}-darwin-amd64",
                f"inferyardd-v{ver}-linux-amd64",
                f"inferyardd-v{ver}-linux-arm64",
                f"inferyardd-v{ver}-windows-amd64.exe",
                f"inferyard-v{ver}-darwin-arm64",
                f"inferyard-v{ver}-darwin-amd64",
                f"inferyard-v{ver}-linux-amd64",
                f"inferyard-v{ver}-linux-arm64",
                f"inferyard-v{ver}-windows-amd64.exe",
            ):
                (assets / name).write_bytes(f"payload-{name}".encode("utf-8"))
            sha_path = release_ci.generate_sha256sums(assets)
            self.assertEqual(release_ci.verify_sha256sums(assets, expected_version=f"v{ver}"), sha_path)
            with self.assertRaisesRegex(SystemExit, "version mismatch"):
                release_ci.verify_sha256sums(assets, expected_version="0.0.80")
            (assets / f"inferyard-v{ver}-linux-amd64").write_bytes(b"tampered")
            with self.assertRaisesRegex(SystemExit, "SHA256 mismatch"):
                release_ci.verify_sha256sums(assets, expected_version=ver)

        root = Path(__file__).resolve().parents[1]
        release_yml = (root / ".github/workflows/release.yml").read_text(encoding="utf-8")
        for retired in ("r2_sync_tag:", "r2_sync_only:", "existing_release"):
            self.assertNotIn(retired, release_yml, msg=f"release.yml must retire parallel backfill {retired!r}")
        for token in (
            "checksums_sha256:",
            "tools/release_post_verify.py",
            "--expected-checksums-sha256",
            "!failure()",
            "!cancelled()",
            "needs.metadata.result == 'success'",
            "needs.publish.result == 'success'",
        ):
            self.assertIn(token, release_yml, msg=f"release.yml missing {token!r}")

    def test_validate_release_source_checks_version_changelog_and_ancestry(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            repo = Path(td)
            subprocess.run(["git", "init", "-b", "main", "-q"], cwd=repo, check=True)
            subprocess.run(["git", "config", "user.name", "Test"], cwd=repo, check=True)
            subprocess.run(["git", "config", "user.email", "t@example.invalid"], cwd=repo, check=True)
            (repo / "studio").mkdir()
            (repo / "studio/VERSION").write_text("0.0.82\n", encoding="utf-8")
            (repo / "CHANGELOG.md").write_text("# Changelog\n\n## 0.0.82 (2027-01-02)\n\n- Fast release\n", encoding="utf-8")
            subprocess.run(["git", "add", "."], cwd=repo, check=True)
            subprocess.run(["git", "commit", "-m", "chore: v0.0.82", "-q"], cwd=repo, check=True)
            head = subprocess.run(["git", "rev-parse", "HEAD"], cwd=repo, check=True, text=True, capture_output=True).stdout.strip()

            out = release_ci.validate_release_source(root=repo, version="0.0.82", source_commit=head, check_remote_tag=False)
            self.assertEqual(out, {"version": "0.0.82", "tag": "v0.0.82", "source_commit": head})

            subprocess.run(["git", "tag", "v0.0.82"], cwd=repo, check=True)
            with self.assertRaisesRegex(SystemExit, "already exists locally"):
                release_ci.validate_release_source(root=repo, version="0.0.82", source_commit=head, check_remote_tag=False)
            self.assertEqual(release_ci.validate_release_source(root=repo, version="0.0.82", source_commit=head, allow_existing_tag=True, check_remote_tag=False)["tag"], "v0.0.82")
            subprocess.run(["git", "tag", "-d", "v0.0.82"], cwd=repo, check=True, capture_output=True)

            real_run = subprocess.run
            for rc, out_s, err_s, regex in ((0, f"{head}\trefs/tags/v0.0.82\n", "", "already exists on origin"), (128, "", "net err", "git ls-remote failed")):
                def _ls_remote(cmd: list[str], r: int = rc, o: str = out_s, e: str = err_s, **kw: Path | bool) -> subprocess.CompletedProcess[str]:
                    return subprocess.CompletedProcess(cmd, r, o, e) if cmd[:2] == ["git", "ls-remote"] else real_run(cmd, **kw)
                with mock.patch("release_ci.subprocess.run", side_effect=_ls_remote), self.assertRaisesRegex(SystemExit, regex):
                    release_ci.validate_release_source(root=repo, version="0.0.82", source_commit=head, check_remote_tag=True)

            with self.assertRaisesRegex(SystemExit, "does not match requested version"):
                release_ci.validate_release_source(root=repo, version="0.0.83", source_commit=head, check_remote_tag=False)

            for cl_body, regex in (("# Changelog\n\n## 0.0.82\n\n\n## 0.0.81\n\n- Old\n", "empty|missing"), ("# Changelog\n\n## 0.0.82.1\n\n- Collision\n", "missing")):
                (repo / "CHANGELOG.md").write_text(cl_body, encoding="utf-8")
                subprocess.run(["git", "add", "CHANGELOG.md"], cwd=repo, check=True)
                subprocess.run(["git", "commit", "-m", "update changelog", "-q"], cwd=repo, check=True)
                with self.assertRaisesRegex(SystemExit, regex):
                    release_ci.validate_release_source(root=repo, version="0.0.82", check_remote_tag=False)

            (repo / "CHANGELOG.md").write_text("# Changelog\n\n## v0.0.82\n\n- Prefixed\n", encoding="utf-8")
            subprocess.run(["git", "add", "CHANGELOG.md"], cwd=repo, check=True)
            subprocess.run(["git", "commit", "-m", "v prefixed section", "-q"], cwd=repo, check=True)
            self.assertEqual(release_ci.validate_release_source(root=repo, version="0.0.82", check_remote_tag=False)["version"], "0.0.82")

    def test_verify_binary_vcs_and_generate_sha256sums_expected_version(self) -> None:
        commit = "A" * 40
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            fake_bin = root / "inferyard"
            fake_bin.write_bytes(b"bin")
            def _meta(rev: str, mod: str | None) -> subprocess.CompletedProcess[str]:
                settings = [{"Key": "vcs.revision", "Value": rev}, {"Key": "GOOS", "Value": "linux"}, {"Key": "GOARCH", "Value": "amd64"}, *([{"Key": "vcs.modified", "Value": mod}] if mod is not None else [])]
                return subprocess.CompletedProcess([], 0, json.dumps({"Settings": settings}), "")
            with mock.patch("release_ci.subprocess.run", return_value=_meta(commit.lower(), "false")):
                release_ci.verify_binary_vcs(fake_bin, expected_commit=commit, target="linux-amd64")
            for rev, mod, regex in (("b" * 40, "false", "vcs.revision="), (commit.lower(), "true", "vcs.modified"), (commit.lower(), None, "vcs.modified")):
                with mock.patch("release_ci.subprocess.run", return_value=_meta(rev, mod)), self.assertRaisesRegex(SystemExit, regex):
                    release_ci.verify_binary_vcs(fake_bin, expected_commit=commit, target="linux-amd64")
            assets = root / "assets"
            self._seed_release_assets(assets, version="0.0.82")
            self.assertEqual(release_ci.generate_sha256sums(assets, expected_version="0.0.82"), assets / "SHA256SUMS")
            with self.assertRaisesRegex(SystemExit, "version mismatch"):
                release_ci.generate_sha256sums(assets, expected_version="0.0.83")


if __name__ == "__main__":
    unittest.main()
