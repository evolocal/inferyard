"""Unit and local HTTP tests for tools/release_candidate.py."""

from __future__ import annotations

import contextlib
import hashlib
import io
import json
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from collections.abc import Sequence
from pathlib import Path
from urllib import error as url_error, request as url_request

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_candidate as rc
import release_candidate_server as rcs

_TEST_COMMIT = "1234567890abcdef1234567890abcdef12345678"


def _seed_fake_repo(root: Path, version: str = "0.0.68") -> None:
    (root / "studio/tests/ui").mkdir(parents=True, exist_ok=True)
    (root / "studio/VERSION").write_text(f"{version}\n", encoding="utf-8")
    for rel in rc.SMOKE_SCRIPT_RELPATHS:
        target = root / rel
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(f"# {target.name}\n", encoding="utf-8")


class ReleaseCandidateTests(unittest.TestCase):
    def test_select_preferred_lan_ipv4_skips_fake_ip_tun_and_loopback(self) -> None:
        self.assertEqual(
            rcs.select_preferred_lan_ipv4([
                ("lo0", "127.0.0.1"),
                ("utun1", "198.18.0.1"),
                ("utun3", "100.64.0.2"),
                ("docker0", "172.17.0.1"),
                ("en0", "192.168.1.105"),
                ("en1", "192.168.1.111"),
            ]),
            "192.168.1.105",
        )
        self.assertIsNone(rcs.select_preferred_lan_ipv4([("utun1", "198.18.0.1"), ("lo0", "127.0.0.1")]))
        self.assertEqual(
            rcs._parse_ifconfig_ipv4("utun1: flags=8051\n\tinet 198.18.0.1 --> 198.18.0.1\nen0: flags=8863\n\tinet 192.168.1.105 netmask 0xffffff00\n"),
            [("utun1", "198.18.0.1"), ("en0", "192.168.1.105")],
        )
        self.assertEqual(
            rcs._parse_ip_addr_ipv4("1: lo    inet 127.0.0.1/8 scope host lo\n2: wlp0s20f3    inet 192.168.6.103/24 brd 192.168.6.255\n"),
            [("lo", "127.0.0.1"), ("wlp0s20f3", "192.168.6.103")],
        )
    def test_build_candidate_writes_manifest_sha256sums_and_guards_dirty(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td) / "repo"
            out = Path(td) / "candidate"
            _seed_fake_repo(root, "0.0.68")
            calls: list[tuple[list[str], dict[str, str]]] = []
            dirty_status = " M studio/main.go\n"

            def fake_runner(
                args: Sequence[str],
                *,
                env: dict[str, str] | None = None,
                **_: Path | bool,
            ) -> subprocess.CompletedProcess[str]:
                argv = list(args)
                calls.append((argv, dict(env or {})))
                if argv[:2] == ["git", "rev-parse"]:
                    return subprocess.CompletedProcess(argv, 0, f"{_TEST_COMMIT}\n", "")
                if argv[:2] == ["git", "status"]:
                    return subprocess.CompletedProcess(argv, 0, dirty_status, "")
                if argv[:2] == ["go", "build"]:
                    out_path = Path(argv[argv.index("-o") + 1])
                    out_path.parent.mkdir(parents=True, exist_ok=True)
                    out_path.write_bytes(f"bin:{out_path.name}:{env.get('GOOS') if env else ''}".encode())
                    return subprocess.CompletedProcess(argv, 0, "", "")
                return subprocess.CompletedProcess(argv, 1, "", f"unexpected: {argv}")

            with self.assertRaisesRegex(rc.CandidateError, "uncommitted changes"):
                rc.build_candidate(root, out, targets=("windows-amd64",), runner=fake_runner)

            dirty_status = ""
            manifest = rc.build_candidate(
                root, out, targets=("darwin-arm64", "windows-amd64"), runner=fake_runner
            )
            self.assertEqual(manifest["version"], "0.0.68")
            self.assertEqual(manifest["source_commit"], _TEST_COMMIT)
            self.assertEqual(manifest["mode"], "local-cross-build")
            self.assertEqual(manifest["dirty"], False)

            go_calls = [(argv, env) for argv, env in calls if argv[:2] == ["go", "build"]]
            self.assertEqual(len(go_calls), 6)
            studio_calls = [argv for argv, _ in go_calls if "release,mygo_noinspector" in argv]
            self.assertEqual(len(studio_calls), 2)
            for argv in studio_calls:
                self.assertIn(f"GitCommit={_TEST_COMMIT}", argv[argv.index("-ldflags") + 1])
            for _, env in go_calls:
                self.assertEqual(env.get("CGO_ENABLED"), "0")

            verified = rc.verify_candidate_dir(out, expect_commit=_TEST_COMMIT[:10])
            self.assertEqual(verified["verified_count"], 6 + len(rc.SMOKE_SCRIPT_RELPATHS))
            self.assertEqual(verified["source_commit"], _TEST_COMMIT)

    def test_verify_candidate_partial_tamper_and_commit_mismatch(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            cand = Path(td) / "cand"
            (cand / "windows-amd64").mkdir(parents=True)
            win_bin = cand / "windows-amd64/inferyard.exe"
            win_bin.write_bytes(b"win-bin")
            win_sha = hashlib.sha256(b"win-bin").hexdigest()
            linux_sha = hashlib.sha256(b"linux-bin").hexdigest()
            (cand / "SHA256SUMS").write_text(
                f"{win_sha}  windows-amd64/inferyard.exe\n{linux_sha}  linux-amd64/inferyard\n",
                encoding="utf-8",
            )
            (cand / "candidate-manifest.json").write_text(
                json.dumps({"version": "0.0.68", "source_commit": _TEST_COMMIT, "mode": "local-cross-build"}),
                encoding="utf-8",
            )

            with self.assertRaisesRegex(rc.CandidateError, "missing files"):
                rc.verify_candidate_dir(cand, partial=False)

            partial_ok = rc.verify_candidate_dir(cand, expect_commit=_TEST_COMMIT, partial=True)
            self.assertEqual((partial_ok["verified_count"], partial_ok["missing_count"]), (1, 1))

            with self.assertRaisesRegex(rc.CandidateError, "source_commit mismatch"):
                rc.verify_candidate_dir(cand, expect_commit="deadbeef", partial=True)

            win_bin.write_bytes(b"tampered")
            with self.assertRaisesRegex(rc.CandidateError, "SHA256 mismatch"):
                rc.verify_candidate_dir(cand, partial=True)

            with self.assertRaisesRegex(rc.CandidateError, "unsafe relative path"):
                rc.parse_sha256sums(f"{win_sha}  ../escape.bin\n")

    def test_fetch_ci_candidate_run_and_tag_modes(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td) / "repo"
            out = Path(td) / "ci-out"
            _seed_fake_repo(root, "0.0.68")
            seen_cmds: list[list[str]] = []

            def fake_gh(
                args: Sequence[str],
                **_: Path | dict[str, str] | bool | None,
            ) -> subprocess.CompletedProcess[str]:
                argv = list(args)
                seen_cmds.append(argv)
                if argv[:3] == ["gh", "run", "download"]:
                    dest = Path(argv[argv.index("-D") + 1])
                    if "-n" in argv and argv[argv.index("-n") + 1] == "release-source":
                        dest.mkdir(parents=True, exist_ok=True)
                        (dest / "release-source.json").write_text(
                            json.dumps({"version": "0.0.68", "tag": "v0.0.68", "source_commit": _TEST_COMMIT}),
                            encoding="utf-8",
                        )
                        return subprocess.CompletedProcess(argv, 0, "", "")
                    sub = dest / "studio-dist-linux-amd64"
                    sub.mkdir(parents=True, exist_ok=True)
                    (sub / "inferyard-studio-v0.0.68-linux-amd64.tar.gz").write_bytes(b"linux-tarball")
                    return subprocess.CompletedProcess(argv, 0, "", "")
                if argv[:3] == ["gh", "release", "download"]:
                    dest = Path(argv[argv.index("-D") + 1])
                    dest.mkdir(parents=True, exist_ok=True)
                    asset = dest / "inferyard-studio-v0.0.68-linux-amd64.tar.gz"
                    asset.write_bytes(b"linux-tarball")
                    digest = hashlib.sha256(b"linux-tarball").hexdigest()
                    (dest / "SHA256SUMS").write_text(f"{digest}  {asset.name}\n", encoding="utf-8")
                    return subprocess.CompletedProcess(argv, 0, "", "")
                if argv[:3] == ["gh", "release", "view"]:
                    return subprocess.CompletedProcess(argv, 0, json.dumps({"targetCommitish": _TEST_COMMIT, "tagName": "v0.0.68"}), "")
                return subprocess.CompletedProcess(argv, 1, "", f"unexpected: {argv}")

            summary = rc.fetch_ci_candidate(
                root, out, repo="evolocal/inferyard", run_id="999", expect_commit=_TEST_COMMIT, runner=fake_gh
            )
            self.assertEqual(summary["verified_count"], 1)
            self.assertEqual(summary["version"], "0.0.68")
            self.assertEqual(summary["source_commit"], _TEST_COMMIT)
            self.assertEqual(len(summary["staged_scripts"]), len(rc.SMOKE_SCRIPT_RELPATHS))
            self.assertIn("scripts/release_gate_peer.py", summary["staged_scripts"])
            self.assertTrue((out / "inferyard-studio-v0.0.68-linux-amd64.tar.gz").is_file())
            self.assertTrue((out / "SHA256SUMS").is_file())
            self.assertTrue((out / "candidate-manifest.json").is_file())
            self.assertTrue((out / "scripts/SHA256SUMS").is_file())
            self.assertIn("studio-dist-*", seen_cmds[0])
            self.assertIn("release-source", seen_cmds[1])

            with self.assertRaisesRegex(rc.CandidateError, "source_commit mismatch"):
                rc.fetch_ci_candidate(root, Path(td) / "wrong-sha", repo="evolocal/inferyard", run_id="999", expect_commit="f" * 40, include_scripts=False, runner=fake_gh)

            out_cli = Path(td) / "cli-out"
            with contextlib.redirect_stdout(io.StringIO()):
                code = rc.main(["fetch-ci", "--out", str(out_cli), "--run-id", "999", "--expect-commit", _TEST_COMMIT[:8], "--no-scripts"], root=root, runner=fake_gh)
            self.assertEqual(code, 0)

            out2 = Path(td) / "draft-out"
            summary2 = rc.fetch_ci_candidate(
                root, out2, repo="evolocal/inferyard", tag="v0.0.68", expect_commit=_TEST_COMMIT, include_scripts=False, runner=fake_gh
            )
            self.assertEqual(summary2["source_commit"], _TEST_COMMIT)
            self.assertTrue(any(c[:3] == ["gh", "release", "download"] for c in seen_cmds))

            with self.assertRaisesRegex(rc.CandidateError, "exactly one"):
                rc.fetch_ci_candidate(root, out, repo="evolocal/inferyard", runner=fake_gh)

    def test_serve_candidate_dir_readonly_http_and_ttl_shutdown(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            cand = Path(td) / "cand"
            cand.mkdir()
            payload = b"hello-windows-candidate"
            (cand / "windows-amd64").mkdir()
            (cand / "windows-amd64/inferyard.exe").write_bytes(payload)
            digest = hashlib.sha256(payload).hexdigest()
            (cand / "SHA256SUMS").write_text(f"{digest}  windows-amd64/inferyard.exe\n", encoding="utf-8")
            (cand / "candidate-manifest.json").write_text(
                json.dumps({"version": "0.0.68", "source_commit": _TEST_COMMIT, "mode": "local-cross-build"}),
                encoding="utf-8",
            )
            outside = Path(td) / "secret.txt"
            outside.write_text("secret", encoding="utf-8")
            (cand / "leak.txt").symlink_to(outside)

            ready = Path(td) / "ready.json"
            result_box: list[rc.ServeInfo] = []

            def run_server() -> None:
                with contextlib.redirect_stdout(io.StringIO()):
                    info = rc.serve_candidate_dir(
                        cand, bind="127.0.0.1", port=0, ttl_seconds=3, ready_file=ready
                    )
                    result_box.append(info)

            thread = threading.Thread(target=run_server, daemon=True)
            thread.start()
            deadline = time.monotonic() + 5.0
            while not ready.is_file() and time.monotonic() < deadline:
                time.sleep(0.05)
            self.assertTrue(ready.is_file())
            info = json.loads(ready.read_text(encoding="utf-8"))
            base = str(info["url"])

            with url_request.urlopen(f"{base}/windows-amd64/inferyard.exe", timeout=5) as resp:
                self.assertEqual(resp.read(), payload)
            with url_request.urlopen(f"{base}/candidate-manifest.json", timeout=5) as resp:
                self.assertEqual(json.loads(resp.read().decode("utf-8"))["source_commit"], _TEST_COMMIT)
            for forbidden in ("/leak.txt", "/../secret.txt", "/"):
                with self.assertRaises(url_error.HTTPError) as ctx:
                    url_request.urlopen(f"{base}{forbidden}", timeout=5)
                self.assertEqual(ctx.exception.code, 404)
                ctx.exception.close()

            thread.join(timeout=8.0)
            self.assertFalse(thread.is_alive())
            self.assertEqual(len(result_box), 1)


if __name__ == "__main__":
    unittest.main()
