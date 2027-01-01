"""Unit tests for tools/publish_r2_release.py."""

from __future__ import annotations

import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from typing import IO
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import publish_r2_release
import r2_account_budget

_EP = "https://acct.r2.cloudflarestorage.com"
_BUCKET = "evolocal-updates"


def _cp(rc: int, stdout: str = "", stderr: str = "") -> subprocess.CompletedProcess[str]:
    return subprocess.CompletedProcess(args=[], returncode=rc, stdout=stdout, stderr=stderr)


def _flag_value(cmd: list[str], flag: str) -> str:
    return cmd[cmd.index(flag) + 1]


class PublishR2ReleaseTests(unittest.TestCase):
    def _seed(self, root: Path, version: str = "0.0.45") -> tuple[Path, Path, Path, Path]:
        assets = root / "release-assets"
        assets.mkdir(parents=True)
        targets = ("darwin-arm64", "darwin-amd64", "linux-amd64", "linux-arm64", "windows-amd64.exe")
        names = [
            f"inferyard-studio-v{version}-darwin-arm64.dmg",
            f"inferyard-studio-v{version}-linux-amd64.tar.gz",
            f"inferyard-studio-v{version}-windows-amd64.exe",
            *(f"{kind}-v{version}-{t}" for kind in ("inferyard", "inferyardd") for t in targets),
        ]
        for n in names:
            (assets / n).write_bytes(b"payload")
        (assets / "SHA256SUMS").write_text("abc  inferyard-v0.0.45-linux-amd64\n", encoding="utf-8")
        manifest = root / "latest.json"
        manifest.write_text('{"tag_name": "v0.0.45"}\n', encoding="utf-8")
        scripts = root / "scripts"
        scripts.mkdir()
        sh, ps1 = scripts / "install.sh", scripts / "install.ps1"
        sh.write_text("#!/bin/sh\n", encoding="utf-8")
        ps1.write_text("# pwsh\n", encoding="utf-8")
        return assets, manifest, sh, ps1

    def test_content_types_and_publish_ordering_with_cache_headers(self) -> None:
        self.assertEqual(publish_r2_release.content_type_for_asset("SHA256SUMS"), "text/plain; charset=utf-8")
        self.assertEqual(publish_r2_release.content_type_for_asset("inferyard-studio-v0.10.0-linux-amd64.tar.gz"), "application/gzip")
        for n in ("inferyard-studio-v0.10.0-darwin-arm64.dmg", "inferyard-studio-v0.10.0-windows-amd64.exe", "inferyard-v0.10.0-darwin-arm64"):
            self.assertEqual(publish_r2_release.content_type_for_asset(n), "application/octet-stream")

        with tempfile.TemporaryDirectory() as tmp:
            assets, manifest, sh, ps1 = self._seed(Path(tmp))
            calls: list[list[str]] = []
            rc = publish_r2_release.publish_r2_release(
                tag="v0.0.45", bucket=_BUCKET, endpoint_url=_EP,
                assets_dir=assets, manifest_path=manifest, install_sh=sh, install_ps1=ps1,
                runner=lambda cmd: (calls.append(cmd), _cp(0))[1],
            )
            self.assertEqual((rc, len(calls)), (0, 17))
            targets = [c[4] for c in calls]
            self.assertEqual(targets[13:], [f"s3://{_BUCKET}/releases/v0.0.45/SHA256SUMS", f"s3://{_BUCKET}/install.sh", f"s3://{_BUCKET}/install.ps1", f"s3://{_BUCKET}/latest.json"])
            for c in calls[:14]:
                self.assertEqual((_flag_value(c, "--endpoint-url"), _flag_value(c, "--cache-control")), (_EP, "public, max-age=31536000, immutable"))
            by_t = {c[4]: c for c in calls}
            self.assertEqual(_flag_value(by_t[f"s3://{_BUCKET}/releases/v0.0.45/SHA256SUMS"], "--content-type"), "text/plain; charset=utf-8")
            self.assertEqual(_flag_value(by_t[f"s3://{_BUCKET}/releases/v0.0.45/inferyard-studio-v0.0.45-linux-amd64.tar.gz"], "--content-type"), "application/gzip")
            self.assertEqual((_flag_value(by_t[f"s3://{_BUCKET}/latest.json"], "--content-type"), _flag_value(by_t[f"s3://{_BUCKET}/latest.json"], "--cache-control")), ("application/json; charset=utf-8", "public, max-age=300"))
            for st in (f"s3://{_BUCKET}/install.sh", f"s3://{_BUCKET}/install.ps1"):
                self.assertEqual((_flag_value(by_t[st], "--content-type"), _flag_value(by_t[st], "--cache-control")), ("text/plain; charset=utf-8", "public, max-age=300"))

    def test_publish_aborts_before_latest_json_on_any_failure(self) -> None:
        for suffix in ("/releases/v0.0.45/inferyard-studio-v0.0.45-darwin-arm64.dmg", "/releases/v0.0.45/SHA256SUMS", "/install.sh", "/install.ps1"):
            with self.subTest(suffix=suffix), tempfile.TemporaryDirectory() as tmp:
                assets, manifest, sh, ps1 = self._seed(Path(tmp))
                calls: list[list[str]] = []

                def fake_run(cmd: list[str], fail_on: str = suffix, log: list[list[str]] = calls) -> subprocess.CompletedProcess[str]:
                    log.append(cmd)
                    return _cp(1, stderr="fail") if cmd[4].endswith(fail_on) else _cp(0)

                rc = publish_r2_release.publish_r2_release(
                    tag="v0.0.45", bucket=_BUCKET, endpoint_url=_EP,
                    assets_dir=assets, manifest_path=manifest, install_sh=sh, install_ps1=ps1, runner=fake_run,
                )
                self.assertEqual(rc, 1)
                targets = [c[4] for c in calls]
                self.assertNotIn(f"s3://{_BUCKET}/latest.json", targets)
                if "/releases/" in suffix:
                    self.assertNotIn(f"s3://{_BUCKET}/install.sh", targets)

    def test_publish_validation_and_dry_run(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            assets, manifest, sh, ps1 = self._seed(Path(tmp))
            calls: list[list[str]] = []
            runner = lambda cmd: (calls.append(cmd), _cp(0))[1]
            for bad_tag in ("", "v0.0.45/extra", "v0.0.45 beta", " v0.0.45", "v0.0.45?x=1", "v0.0.45#f", "v0.0..45", ".v0.1.0", "-v0.1.0"):
                with self.subTest(tag=bad_tag), self.assertRaisesRegex(ValueError, "invalid release tag"):
                    publish_r2_release.publish_r2_release(tag=bad_tag, bucket=_BUCKET, endpoint_url=_EP, assets_dir=assets, manifest_path=manifest, install_sh=sh, install_ps1=ps1, runner=runner)
            for bad_ep in ("http://acct.r2.cloudflarestorage.com", "ftp://acct.r2.cloudflarestorage.com", "http://127.0.0.1@evil.com", "http://localhost.evil.com", "https://acct.r2.cloudflarestorage.com/\nbad"):
                with self.subTest(ep=bad_ep), self.assertRaises(ValueError):
                    publish_r2_release.publish_r2_release(tag="v0.0.45", bucket=_BUCKET, endpoint_url=bad_ep, assets_dir=assets, manifest_path=manifest, install_sh=sh, install_ps1=ps1, runner=runner)
            for ok_ep in (_EP, "http://127.0.0.1:9000", "http://localhost:9000", "http://[::1]:9000"):
                self.assertEqual(publish_r2_release.publish_r2_release(tag="v0.0.45", bucket=_BUCKET, endpoint_url=ok_ep, assets_dir=assets, manifest_path=manifest, install_sh=sh, install_ps1=ps1, dry_run=True, runner=runner), 0)
            (assets / "SHA256SUMS").unlink()
            with self.assertRaisesRegex(ValueError, "SHA256SUMS"):
                publish_r2_release.publish_r2_release(tag="v0.0.45", bucket=_BUCKET, endpoint_url=_EP, assets_dir=assets, manifest_path=manifest, install_sh=sh, install_ps1=ps1, runner=runner)
            self.assertEqual(calls, [])

    def test_account_budget_blocks_fail_closed_and_prunes(self) -> None:
        gb = r2_account_budget.BYTES_PER_GB
        with tempfile.TemporaryDirectory() as tmp, mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
            assets, manifest, sh, ps1 = self._seed(Path(tmp))
            uploads: list[list[str]] = []

            def over_limit(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                    return _cp(0, json.dumps({"Buckets": [{"Name": _BUCKET}, {"Name": "other"}]}))
                if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                    sz = int(4.6 * gb) if _flag_value(cmd, "--bucket") == _BUCKET else int(4.5 * gb)
                    return _cp(0, json.dumps({"Contents": [{"Key": "blob.bin", "Size": sz}], "IsTruncated": False}))
                uploads.append(cmd)
                return _cp(0)

            rc = publish_r2_release.publish_r2_release(tag="v0.0.45", bucket=_BUCKET, endpoint_url=_EP, assets_dir=assets, manifest_path=manifest, install_sh=sh, install_ps1=ps1, enforce_account_budget=True, runner=over_limit)
            self.assertEqual((rc, uploads), (1, []))

            rc_denied = publish_r2_release.publish_r2_release(tag="v0.0.45", bucket=_BUCKET, endpoint_url=_EP, assets_dir=assets, manifest_path=manifest, install_sh=sh, install_ps1=ps1, enforce_account_budget=True, runner=lambda c: _cp(254, stderr="AccessDenied") if c[:3] == ["aws", "s3api", "list-buckets"] else (uploads.append(c), _cp(0))[1])
            self.assertEqual((rc_denied, uploads), (1, []))

            bucket_objs = {"releases/v0.0.40/old.dmg": int(1.0 * gb), "releases/v0.0.43/prev.dmg": int(0.5 * gb), "releases/v0.0.44/cur.dmg": int(0.5 * gb)}
            events: list[str] = []

            def pre_prune(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                    return _cp(0, json.dumps({"Buckets": [{"Name": _BUCKET}, {"Name": "other"}]}))
                if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                    if _flag_value(cmd, "--bucket") == "other":
                        return _cp(0, json.dumps({"Contents": [{"Key": "x", "Size": int(7.5 * gb)}], "IsTruncated": False}))
                    pfx = _flag_value(cmd, "--prefix") if "--prefix" in cmd else ""
                    return _cp(0, json.dumps({"Contents": [{"Key": k, "Size": s} for k, s in bucket_objs.items() if k.startswith(pfx)], "IsTruncated": False}))
                if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                    return _cp(0, json.dumps({"tag_name": "v0.0.44"}))
                if cmd[:3] == ["aws", "s3", "rm"]:
                    k = cmd[3].removeprefix(f"s3://{_BUCKET}/")
                    events.append(f"rm:{k}")
                    bucket_objs.pop(k, None)
                    return _cp(0)
                events.append(f"cp:{cmd[4].removeprefix(f's3://{_BUCKET}/')}")
                return _cp(0)

            rc_pre = publish_r2_release.publish_r2_release(tag="v0.0.45", bucket=_BUCKET, endpoint_url=_EP, assets_dir=assets, manifest_path=manifest, install_sh=sh, install_ps1=ps1, enforce_account_budget=True, keep_releases=2, runner=pre_prune)
            self.assertEqual((rc_pre, events[0], events[-1]), (0, "rm:releases/v0.0.40/old.dmg", "cp:latest.json"))

            post_ev: list[str] = []

            def post_prune(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                    return _cp(0, json.dumps({"tag_name": "v0.0.45"}))
                if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                    return _cp(0, json.dumps({"Contents": [{"Key": f"releases/v0.0.{v}/a.dmg", "Size": 100} for v in (42, 44, 45)], "IsTruncated": False}))
                if cmd[:3] == ["aws", "s3", "rm"]:
                    post_ev.append(f"rm:{cmd[3].removeprefix(f's3://{_BUCKET}/')}")
                    return _cp(0)
                post_ev.append(f"cp:{cmd[4].removeprefix(f's3://{_BUCKET}/')}")
                return _cp(0)

            rc_post = publish_r2_release.publish_r2_release(tag="v0.0.45", bucket=_BUCKET, endpoint_url=_EP, assets_dir=assets, manifest_path=manifest, install_sh=sh, install_ps1=ps1, keep_releases=2, runner=post_prune)
            self.assertEqual((rc_post, post_ev[-2:]), (0, ["cp:latest.json", "rm:releases/v0.0.42/a.dmg"]))

            stale_objs: dict[str, int] = {
                "releases/v0.0.40/old.dmg": int(3.0 * gb),
                "releases/v0.0.43/a.dmg": int(1.0 * gb),
                "releases/v0.0.44/a.dmg": int(1.0 * gb),
            }
            stale_ev: list[str] = []

            def stale_cf(url: str, _: str) -> dict[str, r2_account_budget.JsonData]:
                if url.endswith("/r2/buckets"):
                    return {"success": True, "result": {"buckets": [{"name": _BUCKET}, {"name": "other"}]}}
                if url.endswith(f"/r2/buckets/{_BUCKET}/usage"):
                    return {"success": True, "result": {"payloadSize": int(5.0 * gb), "metadataSize": 0, "objectCount": 3}}
                if url.endswith("/r2/buckets/other/usage"):
                    return {"success": True, "result": {"payloadSize": int(4.5 * gb), "metadataSize": 0, "objectCount": 5}}
                raise AssertionError(f"unexpected cf url: {url}")

            def stale_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                    pfx = _flag_value(cmd, "--prefix") if "--prefix" in cmd else ""
                    return _cp(0, json.dumps({"Contents": [{"Key": k, "Size": s} for k, s in stale_objs.items() if k.startswith(pfx)], "IsTruncated": False}))
                if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                    return _cp(0, json.dumps({"tag_name": "v0.0.44"}))
                if cmd[:3] == ["aws", "s3", "rm"]:
                    k = cmd[3].removeprefix(f"s3://{_BUCKET}/")
                    stale_ev.append(f"rm:{k}")
                    stale_objs.pop(k, None)
                    return _cp(0)
                stale_ev.append(f"cp:{cmd[4].removeprefix(f's3://{_BUCKET}/')}")
                return _cp(0)

            rc_stale = publish_r2_release.publish_r2_release(
                tag="v0.0.45", bucket=_BUCKET, endpoint_url=_EP, assets_dir=assets, manifest_path=manifest,
                install_sh=sh, install_ps1=ps1, account_id="acct1", api_token="tok",
                enforce_account_budget=True, keep_releases=2, runner=stale_runner, api_fetcher=stale_cf,
            )
            self.assertEqual((rc_stale, stale_ev[0], stale_ev[-1]), (0, "rm:releases/v0.0.40/old.dmg", "cp:latest.json"))

            latest_objs: dict[str, int] = {
                "releases/v0.0.40/old.dmg": int(2.0 * gb),
                "releases/v0.0.44/cur.dmg": int(1.0 * gb),
            }
            live_latest = {"tag_name": "v0.0.44"}
            latest_ev: list[str] = []

            def latest_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                    return _cp(0, json.dumps({"Buckets": [{"Name": _BUCKET}, {"Name": "other"}]}))
                if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                    if _flag_value(cmd, "--bucket") == "other":
                        return _cp(0, json.dumps({"Contents": [{"Key": "x", "Size": int(7.5 * gb)}], "IsTruncated": False}))
                    pfx = _flag_value(cmd, "--prefix") if "--prefix" in cmd else ""
                    return _cp(0, json.dumps({"Contents": [{"Key": k, "Size": s} for k, s in latest_objs.items() if k.startswith(pfx)], "IsTruncated": False}))
                if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                    return _cp(0, json.dumps(live_latest))
                if cmd[:3] == ["aws", "s3", "rm"]:
                    k = cmd[3].removeprefix(f"s3://{_BUCKET}/")
                    latest_ev.append(f"rm:{k}")
                    latest_objs.pop(k, None)
                    return _cp(0)
                k = cmd[4].removeprefix(f"s3://{_BUCKET}/")
                latest_ev.append(f"cp:{k}")
                if k == "latest.json":
                    live_latest["tag_name"] = "v0.0.45"
                elif k.startswith("releases/"):
                    latest_objs[k] = 100
                return _cp(0)

            rc_latest = publish_r2_release.publish_r2_release(
                tag="v0.0.45", bucket=_BUCKET, endpoint_url=_EP, assets_dir=assets, manifest_path=manifest,
                install_sh=sh, install_ps1=ps1, enforce_account_budget=True, keep_releases=1, runner=latest_runner,
            )
            self.assertEqual(rc_latest, 0)
            self.assertEqual(latest_ev[0], "rm:releases/v0.0.40/old.dmg")
            self.assertEqual(latest_ev[-2:], ["cp:latest.json", "rm:releases/v0.0.44/cur.dmg"])
            self.assertTrue(all(k.startswith("releases/v0.0.45/") for k in latest_objs))

            with mock.patch.object(publish_r2_release, "publish_r2_release", return_value=0) as mock_pub:
                rc_cli = publish_r2_release.main([
                    "--tag", "v0.0.45", "--bucket", _BUCKET, "--endpoint-url", _EP,
                    "--assets-dir", str(assets), "--manifest", str(manifest),
                    "--install-sh", str(sh), "--install-ps1", str(ps1),
                ])
            self.assertEqual(rc_cli, 0)
            self.assertEqual(mock_pub.call_args.kwargs["keep_releases"], 1)

            with mock.patch.object(subprocess, "run", side_effect=AssertionError("dry-run must not invoke aws")):
                rc_dry = publish_r2_release.main([
                    "--tag", "v0.0.45", "--bucket", _BUCKET, "--endpoint-url", _EP,
                    "--assets-dir", str(assets), "--manifest", str(manifest),
                    "--install-sh", str(sh), "--install-ps1", str(ps1), "--dry-run",
                ])
            self.assertEqual(rc_dry, 0)

    def test_unified_incremental_skip_downgrade_guard_async_prune_and_installer_repair(self) -> None:
        from datetime import datetime, timezone
        import hashlib

        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            assets, manifest, sh, ps1 = self._seed(root, "0.0.45")
            dmg = assets / "inferyard-studio-v0.0.45-darwin-arm64.dmg"
            dmg_md5 = hashlib.md5(dmg.read_bytes()).hexdigest()

            def list_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                    return _cp(0, json.dumps({
                        "Contents": [
                            {"Key": f"releases/v0.0.45/{dmg.name}", "Size": dmg.stat().st_size, "ETag": f'"{dmg_md5}"'},
                        ],
                        "IsTruncated": False,
                    }))
                return _cp(0)

            plan = publish_r2_release.build_upload_plan(
                tag="v0.0.45", assets_dir=assets, manifest_path=manifest, install_sh=sh, install_ps1=ps1
            )
            pending = publish_r2_release.filter_pending_uploads(_BUCKET, _EP, "v0.0.45", plan, runner=list_runner)
            self.assertNotIn(f"releases/v0.0.45/{dmg.name}", [s.key for s in pending])
            self.assertEqual(pending[-1].key, "latest.json")

            rc_down = publish_r2_release.publish_r2_release(
                tag="v0.0.44", bucket=_BUCKET, endpoint_url=_EP, assets_dir=assets, manifest_path=manifest,
                install_sh=sh, install_ps1=ps1, check_downgrade=True,
                runner=lambda cmd: _cp(0, json.dumps({"tag_name": "v0.0.45"})) if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-" else _cp(0),
            )
            self.assertEqual(rc_down, 1)

            deleted: list[str] = []

            def make_prune_runner(last_modified: str) -> publish_r2_release.Runner:
                def _run(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                    if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                        return _cp(0, json.dumps({"tag_name": "v0.0.45"}))
                    if cmd[:3] == ["aws", "s3api", "head-object"]:
                        return _cp(0, json.dumps({"LastModified": last_modified, "ContentLength": 120}))
                    if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                        return _cp(0, json.dumps({
                            "Contents": [
                                {"Key": "releases/v0.0.45/a.dmg", "Size": 100},
                                {"Key": "releases/v0.0.44/a.dmg", "Size": 100},
                                {"Key": "releases/v0.0.43/a.dmg", "Size": 100},
                            ],
                            "IsTruncated": False,
                        }))
                    if cmd[:3] == ["aws", "s3", "rm"]:
                        deleted.append(cmd[3])
                        return _cp(0)
                    return _cp(0)
                return _run

            now = datetime(2027, 1, 1, 12, 10, 0, tzinfo=timezone.utc)
            plan_fresh, _ = publish_r2_release.prune_stale_releases(
                _BUCKET, _EP, keep_releases=1, safety_window_seconds=600, now=now,
                runner=make_prune_runner("2027-01-01T12:08:00Z"),
            )
            self.assertEqual(plan_fresh.kept_tags, ("v0.0.45", "v0.0.44"))
            self.assertEqual(plan_fresh.pruned_tags, ("v0.0.43",))
            self.assertEqual(deleted, [f"s3://{_BUCKET}/releases/v0.0.43/a.dmg"])

            deleted.clear()
            plan_aged, _ = publish_r2_release.prune_stale_releases(
                _BUCKET, _EP, keep_releases=1, safety_window_seconds=600, now=now,
                runner=make_prune_runner("Fri, 01 Jan 2027 11:55:00 GMT"),
            )
            self.assertEqual(plan_aged.kept_tags, ("v0.0.45",))
            self.assertEqual(plan_aged.pruned_tags, ("v0.0.44", "v0.0.43"))
            self.assertEqual(sorted(deleted), [f"s3://{_BUCKET}/releases/v0.0.43/a.dmg", f"s3://{_BUCKET}/releases/v0.0.44/a.dmg"])

            with self.assertRaisesRegex(RuntimeError, "head-object failed"):
                publish_r2_release._head_s3_object(_BUCKET, _EP, "latest.json", runner=lambda _: _cp(254, stderr="AccessDenied 403"))

            with self.assertRaisesRegex(ValueError, "non-semver"):
                publish_r2_release.check_no_downgrade(
                    _BUCKET, _EP, "v0.0.45",
                    runner=lambda cmd: _cp(0, json.dumps({"tag_name": "broken-tag"})) if cmd[:3] == ["aws", "s3", "cp"] else _cp(0),
                )

            gb = r2_account_budget.BYTES_PER_GB
            check_only_rm: list[str] = []

            def blocked_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                    return _cp(0, json.dumps({"Buckets": [{"Name": _BUCKET}]}))
                if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                    return _cp(0, json.dumps({"Contents": [{"Key": "releases/v0.0.40/a.dmg", "Size": int(9.2 * gb)}], "IsTruncated": False}))
                if cmd[:3] == ["aws", "s3", "rm"]:
                    check_only_rm.append(cmd[3])
                    return _cp(0)
                return _cp(0)

            with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
                rc_co = publish_r2_release.publish_r2_release(
                    tag="v0.0.45", bucket=_BUCKET, endpoint_url=_EP, assets_dir=assets, manifest_path=manifest,
                    install_sh=sh, install_ps1=ps1, enforce_account_budget=True, prune_stale=True,
                    keep_releases=1, check_only=True, runner=blocked_runner,
                )
            self.assertEqual((rc_co, check_only_rm), (1, []))

            with mock.patch.object(publish_r2_release, "prune_stale_releases", return_value=(r2_account_budget.ReleasePrunePlan(_BUCKET, ("v0.0.45",), ("v0.0.44",), (), 0), 0)) as m_prune:
                rc_p = publish_r2_release.main(["prune-old", "--bucket", _BUCKET, "--endpoint-url", _EP, "--keep-releases", "1", "--safety-window-seconds", "600", "--dry-run"])
            self.assertEqual(rc_p, 0)
            self.assertTrue(m_prune.call_args.kwargs["dry_run"])

            with mock.patch.object(publish_r2_release, "_read_s3_raw_bytes", return_value=b"main-newer"):
                self.assertFalse(publish_r2_release._should_upload_recovered_installer(
                    bucket=_BUCKET, endpoint_url=_EP, key="install.sh",
                    staged_bytes=b"tag-ver", main_bytes=b"main-newer", force_installers=False,
                ))
            with mock.patch.object(publish_r2_release, "_read_s3_raw_bytes", return_value=b"corrupted-tampered"):
                self.assertTrue(publish_r2_release._should_upload_recovered_installer(
                    bucket=_BUCKET, endpoint_url=_EP, key="install.sh",
                    staged_bytes=b"tag-ver", main_bytes=b"main-newer", force_installers=False,
                ))

    def test_recover_r2_release_validates_checksums_crlf_and_already_complete(self) -> None:
        import hashlib

        with self.assertRaisesRegex(ValueError, "no entries"):
            publish_r2_release._parse_checksums_text("\n  \n")
        with self.assertRaisesRegex(ValueError, "unsafe filename"):
            publish_r2_release._parse_checksums_text(f"{'a' * 64}  ../escape.bin\n")

        ver = "0.0.82"
        tag = f"v{ver}"
        targets = ("darwin-arm64", "darwin-amd64", "linux-amd64", "linux-arm64", "windows-amd64.exe")
        asset_bytes = {
            f"inferyard-studio-v{ver}-darwin-arm64.dmg": b"dmg",
            f"inferyard-studio-v{ver}-linux-amd64.tar.gz": b"tar",
            f"inferyard-studio-v{ver}-windows-amd64.exe": b"exe",
            **{f"{k}-v{ver}-{t}": f"{k}-{t}".encode() for k in ("inferyard", "inferyardd") for t in targets},
        }
        sums_bytes = "".join(f"{hashlib.sha256(asset_bytes[n]).hexdigest()}  {n}\n" for n in sorted(asset_bytes)).encode("utf-8")
        all_blobs = {**asset_bytes, "SHA256SUMS": sums_bytes}
        release_json = {
            "tag_name": tag, "draft": False, "prerelease": False, "body": "Notes", "published_at": "2027-01-01T00:00:00Z", "target_commitish": "a" * 40,
            "assets": [{"id": i, "name": n, "size": len(b), "digest": f"sha256:{hashlib.sha256(b).hexdigest()}"} for i, (n, b) in enumerate(all_blobs.items(), 1)],
        }
        by_id = {str(i): b for i, b in enumerate(all_blobs.values(), 1)}
        uploaded_ps1: list[bytes] = []
        uploaded_keys: list[str] = []

        def fake_subproc(cmd: list[str], **kwargs: bool | IO[bytes] | None) -> subprocess.CompletedProcess[str] | subprocess.CompletedProcess[bytes]:
            if cmd[:2] == ["gh", "api"] and cmd[2].endswith(f"/releases/tags/{tag}"):
                return _cp(0, json.dumps(release_json))
            if cmd[:2] == ["gh", "api"] and "/releases/assets/" in cmd[2]:
                aid = cmd[2].rsplit("/", 1)[-1]
                out = kwargs.get("stdout")
                assert not isinstance(out, bool) and out is not None
                out.write(by_id[aid])
                return _cp(0)
            if cmd[:3] == ["git", "rev-parse", "--verify"]:
                return _cp(0, "a" * 40 + "\n")
            if cmd[:2] == ["git", "show"]:
                data = b"#!/bin/sh\necho hi\n" if cmd[2].endswith("install.sh") else b"Write-Host ok\nSecond-Line\n"
                return subprocess.CompletedProcess(cmd, 0, data, b"")
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                return subprocess.CompletedProcess(cmd, 1, b"", b"404 Not Found")
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                return _cp(0, json.dumps({"Contents": [], "IsTruncated": False}))
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(0, json.dumps({"Buckets": [{"Name": _BUCKET}]}))
            if cmd[:3] == ["aws", "s3api", "head-object"]:
                return _cp(1, stderr="404 Not Found")
            if cmd[:3] == ["aws", "s3", "cp"]:
                key = cmd[4].removeprefix(f"s3://{_BUCKET}/")
                uploaded_keys.append(key)
                if key == "install.ps1":
                    uploaded_ps1.append(Path(cmd[3]).read_bytes())
                return _cp(0)
            raise AssertionError(f"unexpected cmd: {cmd}")

        with tempfile.TemporaryDirectory() as td, mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
            gh_out = Path(td) / "out.txt"
            with mock.patch("publish_r2_release.subprocess.run", side_effect=fake_subproc), mock.patch("r2_account_budget.subprocess.run", side_effect=fake_subproc):
                rc = publish_r2_release.recover_r2_release(
                    tag=tag, repo="evolocal/inferyard", bucket=_BUCKET, endpoint_url=_EP,
                    apply=True, github_output=gh_out,
                )
            self.assertEqual(rc, 0)
            self.assertEqual(uploaded_ps1, [b"Write-Host ok\r\nSecond-Line\r\n"])
            self.assertIn("latest.json", uploaded_keys)
            out_txt = gh_out.read_text(encoding="utf-8")
            self.assertIn(f"checksums_sha256={hashlib.sha256(sums_bytes).hexdigest()}", out_txt)
            self.assertIn("already_complete=false", out_txt)

            desired_assets = [
                {"name": n, "size": len(b), "browser_download_url": f"https://updates.evolocal.ai/releases/{tag}/{n}"}
                for n, b in sorted(all_blobs.items())
            ]
            complete_manifest = {"tag_name": tag, "draft": False, "prerelease": False, "body": "Notes", "assets": desired_assets}
            r2_contents = [{"Key": f"releases/{tag}/{n}", "Size": len(b), "ETag": f'"{hashlib.md5(b).hexdigest()}"'} for n, b in all_blobs.items()]
            uploaded_keys.clear()

            def complete_subproc(cmd: list[str], **kwargs: bool | IO[bytes] | None) -> subprocess.CompletedProcess[str] | subprocess.CompletedProcess[bytes]:
                if cmd[:3] == ["aws", "s3", "cp"] and cmd[4] == "-":
                    if cmd[3].endswith("/latest.json"):
                        return _cp(0, json.dumps(complete_manifest))
                    if cmd[3].endswith("/install.sh"):
                        return subprocess.CompletedProcess(cmd, 0, b"#!/bin/sh\necho hi\n", b"")
                    if cmd[3].endswith("/install.ps1"):
                        return subprocess.CompletedProcess(cmd, 0, b"Write-Host ok\r\nSecond-Line\r\n", b"")
                if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                    return _cp(0, json.dumps({"Contents": r2_contents, "IsTruncated": False}))
                return fake_subproc(cmd, **kwargs)

            gh_out2 = Path(td) / "out2.txt"
            with mock.patch("publish_r2_release.subprocess.run", side_effect=complete_subproc), mock.patch("r2_account_budget.subprocess.run", side_effect=complete_subproc):
                rc2 = publish_r2_release.recover_r2_release(
                    tag=tag, repo="evolocal/inferyard", bucket=_BUCKET, endpoint_url=_EP,
                    apply=False, github_output=gh_out2,
                )
            self.assertEqual((rc2, uploaded_keys), (0, []))
            self.assertIn("already_complete=true", gh_out2.read_text(encoding="utf-8"))


if __name__ == "__main__":
    unittest.main()
