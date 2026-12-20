"""Unit tests for tools/publish_r2_release.py and release.yml R2 wiring."""

from __future__ import annotations

import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import publish_r2_release
import r2_account_budget


def _cp(rc: int, stdout: str = "", stderr: str = "") -> subprocess.CompletedProcess[str]:
    return subprocess.CompletedProcess(args=[], returncode=rc, stdout=stdout, stderr=stderr)


def _flag_value(cmd: list[str], flag: str) -> str:
    idx = cmd.index(flag)
    return cmd[idx + 1]


class PublishR2ReleaseTests(unittest.TestCase):
    def _seed_release_tree(self, root: Path, version: str = "0.0.45") -> tuple[Path, Path, Path, Path]:
        assets = root / "release-assets"
        assets.mkdir(parents=True)
        asset_names = [
            f"inferyard-studio-v{version}-darwin-arm64.dmg",
            f"inferyard-studio-v{version}-linux-amd64.tar.gz",
            f"inferyard-studio-v{version}-windows-amd64.exe",
            f"inferyard-v{version}-darwin-arm64",
            f"inferyard-v{version}-darwin-amd64",
            f"inferyard-v{version}-linux-amd64",
            f"inferyard-v{version}-linux-arm64",
            f"inferyard-v{version}-windows-amd64.exe",
            f"inferyardd-v{version}-darwin-arm64",
            f"inferyardd-v{version}-darwin-amd64",
            f"inferyardd-v{version}-linux-amd64",
            f"inferyardd-v{version}-linux-arm64",
            f"inferyardd-v{version}-windows-amd64.exe",
        ]
        for name in asset_names:
            (assets / name).write_bytes(b"payload")
        (assets / "SHA256SUMS").write_text("abc  inferyard-v0.0.45-linux-amd64\n", encoding="utf-8")

        manifest = root / "latest.json"
        manifest.write_text('{"tag_name": "v0.0.45"}\n', encoding="utf-8")
        scripts = root / "scripts"
        scripts.mkdir()
        install_sh = scripts / "install.sh"
        install_sh.write_text("#!/bin/sh\n", encoding="utf-8")
        install_ps1 = scripts / "install.ps1"
        install_ps1.write_text("# pwsh\n", encoding="utf-8")
        return assets, manifest, install_sh, install_ps1

    def test_content_type_for_asset_maps_all_release_asset_types(self) -> None:
        self.assertEqual(
            publish_r2_release.content_type_for_asset("SHA256SUMS"),
            "text/plain; charset=utf-8",
        )
        self.assertEqual(
            publish_r2_release.content_type_for_asset("inferyard-studio-v0.10.0-linux-amd64.tar.gz"),
            "application/gzip",
        )
        for name in (
            "inferyard-studio-v0.10.0-darwin-arm64.dmg",
            "inferyard-studio-v0.10.0-windows-amd64.exe",
            "inferyard-v0.10.0-darwin-arm64",
            "inferyardd-v0.10.0-linux-arm64",
            "inferyard-v0.10.0-windows-amd64.exe",
        ):
            with self.subTest(name=name):
                self.assertEqual(
                    publish_r2_release.content_type_for_asset(name),
                    "application/octet-stream",
                )

    def test_publish_uploads_all_assets_and_checksums_before_latest_json_and_scripts(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            assets, manifest, install_sh, install_ps1 = self._seed_release_tree(Path(tmp))
            calls: list[list[str]] = []

            def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                calls.append(cmd)
                return _cp(0)

            rc = publish_r2_release.publish_r2_release(
                tag="v0.0.45",
                bucket="evolocal-updates",
                endpoint_url="https://acct.r2.cloudflarestorage.com",
                assets_dir=assets,
                manifest_path=manifest,
                install_sh=install_sh,
                install_ps1=install_ps1,
                runner=fake_runner,
            )
            self.assertEqual(rc, 0)
            # 13 binaries/installers + SHA256SUMS + latest.json + install.sh + install.ps1
            self.assertEqual(len(calls), 17)

            targets = [cmd[4] for cmd in calls]
            latest_idx = targets.index("s3://evolocal-updates/latest.json")
            checksums_idx = targets.index("s3://evolocal-updates/releases/v0.0.45/SHA256SUMS")
            install_sh_idx = targets.index("s3://evolocal-updates/install.sh")
            install_ps1_idx = targets.index("s3://evolocal-updates/install.ps1")

            self.assertEqual(checksums_idx, 13)
            self.assertEqual(install_sh_idx, 14)
            self.assertEqual(install_ps1_idx, 15)
            self.assertEqual(latest_idx, 16)

            for cmd in calls[:14]:
                self.assertEqual(cmd[:3], ["aws", "s3", "cp"])
                self.assertTrue(cmd[4].startswith("s3://evolocal-updates/releases/v0.0.45/"))
                self.assertEqual(
                    _flag_value(cmd, "--endpoint-url"),
                    "https://acct.r2.cloudflarestorage.com",
                )
                self.assertEqual(
                    _flag_value(cmd, "--cache-control"),
                    "public, max-age=31536000, immutable",
                )

            by_target = {cmd[4]: cmd for cmd in calls}
            self.assertEqual(
                _flag_value(
                    by_target["s3://evolocal-updates/releases/v0.0.45/SHA256SUMS"],
                    "--content-type",
                ),
                "text/plain; charset=utf-8",
            )
            self.assertEqual(
                _flag_value(
                    by_target["s3://evolocal-updates/releases/v0.0.45/inferyard-studio-v0.0.45-linux-amd64.tar.gz"],
                    "--content-type",
                ),
                "application/gzip",
            )
            self.assertEqual(
                _flag_value(
                    by_target["s3://evolocal-updates/releases/v0.0.45/inferyard-studio-v0.0.45-darwin-arm64.dmg"],
                    "--content-type",
                ),
                "application/octet-stream",
            )
            self.assertEqual(
                _flag_value(by_target["s3://evolocal-updates/latest.json"], "--content-type"),
                "application/json; charset=utf-8",
            )
            self.assertEqual(
                _flag_value(by_target["s3://evolocal-updates/latest.json"], "--cache-control"),
                "public, max-age=300",
            )
            for script_target in (
                "s3://evolocal-updates/install.sh",
                "s3://evolocal-updates/install.ps1",
            ):
                self.assertEqual(
                    _flag_value(by_target[script_target], "--content-type"),
                    "text/plain; charset=utf-8",
                )
                self.assertEqual(
                    _flag_value(by_target[script_target], "--cache-control"),
                    "public, max-age=300",
                )

    def _assert_aborts_before_latest_json(self, failing_suffix: str) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            assets, manifest, install_sh, install_ps1 = self._seed_release_tree(Path(tmp))
            calls: list[list[str]] = []

            def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                calls.append(cmd)
                if cmd[4].endswith(failing_suffix):
                    return _cp(1, stderr="upload failed")
                return _cp(0)

            rc = publish_r2_release.publish_r2_release(
                tag="v0.0.45",
                bucket="evolocal-updates",
                endpoint_url="https://acct.r2.cloudflarestorage.com",
                assets_dir=assets,
                manifest_path=manifest,
                install_sh=install_sh,
                install_ps1=install_ps1,
                runner=fake_runner,
            )
            self.assertEqual(rc, 1)
            targets = [cmd[4] for cmd in calls]
            self.assertNotIn("s3://evolocal-updates/latest.json", targets)
            if "/releases/" in failing_suffix:
                self.assertNotIn("s3://evolocal-updates/install.sh", targets)
                self.assertNotIn("s3://evolocal-updates/install.ps1", targets)

    def test_publish_aborts_before_latest_json_when_asset_or_checksum_upload_fails(self) -> None:
        for failing_suffix in (
            "/releases/v0.0.45/inferyard-studio-v0.0.45-darwin-arm64.dmg",
            "/releases/v0.0.45/SHA256SUMS",
            "/install.sh",
            "/install.ps1",
        ):
            with self.subTest(failing_suffix=failing_suffix):
                self._assert_aborts_before_latest_json(failing_suffix)

    def test_publish_validates_inputs_before_running_any_uploads(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            assets, manifest, install_sh, install_ps1 = self._seed_release_tree(Path(tmp))
            calls: list[list[str]] = []

            def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                calls.append(cmd)
                return _cp(0)

            for bad_tag in ("v0.0.45/extra", "v0.0.45 beta", " v0.0.45", "v0.0.45?x=1", "v0.0.45#frag", "v0.0..45"):
                with self.subTest(tag=bad_tag), self.assertRaisesRegex(ValueError, "invalid release tag"):
                    publish_r2_release.publish_r2_release(
                        tag=bad_tag,
                        bucket="evolocal-updates",
                        endpoint_url="https://acct.r2.cloudflarestorage.com",
                        assets_dir=assets,
                        manifest_path=manifest,
                        install_sh=install_sh,
                        install_ps1=install_ps1,
                        runner=fake_runner,
                    )

            for bad_ep in ("http://acct.r2.cloudflarestorage.com", "ftp://acct.r2.cloudflarestorage.com", "http://127.0.0.1@evil.com"):
                with self.subTest(endpoint=bad_ep), self.assertRaisesRegex(ValueError, "https://"):
                    publish_r2_release.publish_r2_release(
                        tag="v0.0.45",
                        bucket="evolocal-updates",
                        endpoint_url=bad_ep,
                        assets_dir=assets,
                        manifest_path=manifest,
                        install_sh=install_sh,
                        install_ps1=install_ps1,
                        runner=fake_runner,
                    )

            # Loopback http:// test endpoint is allowed.
            self.assertEqual(
                publish_r2_release.publish_r2_release(
                    tag="v0.0.45",
                    bucket="evolocal-updates",
                    endpoint_url="http://127.0.0.1:9000",
                    assets_dir=assets,
                    manifest_path=manifest,
                    install_sh=install_sh,
                    install_ps1=install_ps1,
                    dry_run=True,
                    runner=fake_runner,
                ),
                0,
            )

            (assets / "SHA256SUMS").unlink()
            with self.assertRaisesRegex(ValueError, "SHA256SUMS"):
                publish_r2_release.publish_r2_release(
                    tag="v0.0.45",
                    bucket="evolocal-updates",
                    endpoint_url="https://acct.r2.cloudflarestorage.com",
                    assets_dir=assets,
                    manifest_path=manifest,
                    install_sh=install_sh,
                    install_ps1=install_ps1,
                    runner=fake_runner,
                )

            self.assertEqual(calls, [])

    def test_dry_run_skips_runner_execution(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            assets, manifest, install_sh, install_ps1 = self._seed_release_tree(Path(tmp))
            calls: list[list[str]] = []

            rc = publish_r2_release.publish_r2_release(
                tag="v0.0.45",
                bucket="evolocal-updates",
                endpoint_url="https://acct.r2.cloudflarestorage.com",
                assets_dir=assets,
                manifest_path=manifest,
                install_sh=install_sh,
                install_ps1=install_ps1,
                dry_run=True,
                runner=lambda cmd: (calls.append(cmd), _cp(0))[1],
            )
            self.assertEqual(rc, 0)
            self.assertEqual(calls, [])

    def test_release_workflow_wires_r2_asset_upload_and_cors(self) -> None:
        repo = Path(__file__).resolve().parents[1]
        workflow = (repo / ".github/workflows/release.yml").read_text(encoding="utf-8")

        for snippet in (
            "tools/ensure_r2_cors.py",
            "tools/publish_r2_release.py",
            "tools/release_manifest.py",
            "scripts/install.sh",
            "scripts/install.ps1",
            "if: ${{ !(github.event_name == 'workflow_dispatch' && inputs.draft == true) }}",
        ):
            self.assertIn(snippet, workflow)

        manifest_idx = workflow.index("python3 tools/release_manifest.py")
        publish_idx = workflow.index("python3 tools/publish_r2_release.py")
        cors_idx = workflow.index("python3 tools/ensure_r2_cors.py")
        self.assertLess(manifest_idx, publish_idx)
        self.assertLess(publish_idx, cors_idx)

    def test_enforce_account_budget_blocks_over_hard_limit_before_any_upload(self) -> None:
        gb = r2_account_budget.BYTES_PER_GB
        with tempfile.TemporaryDirectory() as tmp:
            assets, manifest, install_sh, install_ps1 = self._seed_release_tree(Path(tmp))
            uploads: list[list[str]] = []

            def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                    return _cp(0, json.dumps({"Buckets": [{"Name": "evolocal-updates"}, {"Name": "other"}]}))
                if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                    bname = _flag_value(cmd, "--bucket")
                    size = int(4.6 * gb) if bname == "evolocal-updates" else int(4.5 * gb)
                    return _cp(0, json.dumps({"Contents": [{"Key": "blob.bin", "Size": size}], "IsTruncated": False}))
                if cmd[:3] == ["aws", "s3", "cp"]:
                    uploads.append(cmd)
                    return _cp(0)
                raise AssertionError(f"unexpected cmd: {cmd}")

            with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
                rc = publish_r2_release.publish_r2_release(
                    tag="v0.0.45",
                    bucket="evolocal-updates",
                    endpoint_url="https://acct.r2.cloudflarestorage.com",
                    assets_dir=assets,
                    manifest_path=manifest,
                    install_sh=install_sh,
                    install_ps1=install_ps1,
                    enforce_account_budget=True,
                    runner=fake_runner,
                )
            self.assertEqual(rc, 1)
            self.assertEqual(uploads, [])

    def test_enforce_account_budget_fails_closed_when_list_buckets_denied(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            assets, manifest, install_sh, install_ps1 = self._seed_release_tree(Path(tmp))
            uploads: list[list[str]] = []

            def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                    return _cp(254, stderr="AccessDenied")
                uploads.append(cmd)
                return _cp(0)

            with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
                rc = publish_r2_release.publish_r2_release(
                    tag="v0.0.45",
                    bucket="evolocal-updates",
                    endpoint_url="https://acct.r2.cloudflarestorage.com",
                    assets_dir=assets,
                    manifest_path=manifest,
                    install_sh=install_sh,
                    install_ps1=install_ps1,
                    enforce_account_budget=True,
                    runner=fake_runner,
                )
            self.assertEqual(rc, 1)
            self.assertEqual(uploads, [])

    def test_enforce_account_budget_prunes_old_releases_first_to_fit_under_limit(self) -> None:
        gb = r2_account_budget.BYTES_PER_GB
        with tempfile.TemporaryDirectory() as tmp:
            assets, manifest, install_sh, install_ps1 = self._seed_release_tree(Path(tmp))
            bucket_objs: dict[str, int] = {
                "releases/v0.0.40/old.dmg": int(1.0 * gb),
                "releases/v0.0.43/prev.dmg": int(0.5 * gb),
                "releases/v0.0.44/cur.dmg": int(0.5 * gb),
            }
            events: list[str] = []

            def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                    return _cp(0, json.dumps({"Buckets": [{"Name": "evolocal-updates"}, {"Name": "other"}]}))
                if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                    bname = _flag_value(cmd, "--bucket")
                    if bname == "other":
                        return _cp(0, json.dumps({"Contents": [{"Key": "x", "Size": int(7.5 * gb)}], "IsTruncated": False}))
                    prefix = _flag_value(cmd, "--prefix") if "--prefix" in cmd else ""
                    items = [{"Key": k, "Size": s} for k, s in bucket_objs.items() if k.startswith(prefix)]
                    return _cp(0, json.dumps({"Contents": items, "IsTruncated": False}))
                if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                    return _cp(0, json.dumps({"tag_name": "v0.0.44"}))
                if cmd[:3] == ["aws", "s3", "rm"]:
                    key = cmd[3].removeprefix("s3://evolocal-updates/")
                    events.append(f"rm:{key}")
                    bucket_objs.pop(key, None)
                    return _cp(0)
                if cmd[:3] == ["aws", "s3", "cp"]:
                    key = cmd[4].removeprefix("s3://evolocal-updates/")
                    events.append(f"cp:{key}")
                    return _cp(0)
                raise AssertionError(f"unexpected cmd: {cmd}")

            with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
                rc = publish_r2_release.publish_r2_release(
                    tag="v0.0.45",
                    bucket="evolocal-updates",
                    endpoint_url="https://acct.r2.cloudflarestorage.com",
                    assets_dir=assets,
                    manifest_path=manifest,
                    install_sh=install_sh,
                    install_ps1=install_ps1,
                    enforce_account_budget=True,
                    keep_releases=2,
                    runner=fake_runner,
                )
            self.assertEqual(rc, 0)
            self.assertEqual(events[0], "rm:releases/v0.0.40/old.dmg")
            self.assertEqual(events[-1], "cp:latest.json")
            self.assertEqual(sum(1 for e in events if e.startswith("cp:")), 17)

    def test_keep_releases_prunes_old_releases_after_upload_when_under_budget(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            assets, manifest, install_sh, install_ps1 = self._seed_release_tree(Path(tmp))
            events: list[str] = []

            def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                    return _cp(0, json.dumps({"tag_name": "v0.0.45"}))
                if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                    return _cp(
                        0,
                        json.dumps({
                            "Contents": [
                                {"Key": "releases/v0.0.42/a.dmg", "Size": 100},
                                {"Key": "releases/v0.0.44/a.dmg", "Size": 100},
                                {"Key": "releases/v0.0.45/a.dmg", "Size": 100},
                            ],
                            "IsTruncated": False,
                        }),
                    )
                if cmd[:3] == ["aws", "s3", "rm"]:
                    events.append(f"rm:{cmd[3].removeprefix('s3://evolocal-updates/')}")
                    return _cp(0)
                if cmd[:3] == ["aws", "s3", "cp"]:
                    events.append(f"cp:{cmd[4].removeprefix('s3://evolocal-updates/')}")
                    return _cp(0)
                raise AssertionError(f"unexpected cmd: {cmd}")

            rc = publish_r2_release.publish_r2_release(
                tag="v0.0.45",
                bucket="evolocal-updates",
                endpoint_url="https://acct.r2.cloudflarestorage.com",
                assets_dir=assets,
                manifest_path=manifest,
                install_sh=install_sh,
                install_ps1=install_ps1,
                keep_releases=2,
                runner=fake_runner,
            )
            self.assertEqual(rc, 0)
            self.assertEqual(events[-2:], ["cp:latest.json", "rm:releases/v0.0.42/a.dmg"])


if __name__ == "__main__":
    unittest.main()
