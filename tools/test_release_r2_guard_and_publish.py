"""Fault-injection tests for R2 capacity drift, partial upload, concurrency, deferred GC, and staging/engine reserves."""

from __future__ import annotations

import hashlib
import json
import os
import subprocess
import sys
import tempfile
import unittest
import urllib.request
from datetime import datetime, timedelta, timezone
from pathlib import Path
from types import TracebackType
from unittest import mock

TOOLS_DIR = Path(__file__).resolve().parent
REPO_ROOT = TOOLS_DIR.parent
if str(TOOLS_DIR) not in sys.path:
    sys.path.insert(0, str(TOOLS_DIR))

import publish_r2_release as publisher
import r2_account_budget as budget
import release_r2_guard as guard
import release_r2_smoke as smoke
import sync_r2_engines as sync_engines

GB = budget.BYTES_PER_GB
_EP = "https://acct1.r2.cloudflarestorage.com"
_BUCKET = "evolocal-updates"
_GO_TARGETS = ("darwin-arm64", "darwin-amd64", "linux-amd64", "linux-arm64", "windows-amd64.exe")


def _cp(rc: int, stdout: str = "", stderr: str = "") -> subprocess.CompletedProcess[str]:
    return subprocess.CompletedProcess(args=[], returncode=rc, stdout=stdout, stderr=stderr)


class _FakeHttpResp:
    def __init__(self, status: int, body: bytes) -> None:
        self.status = status
        self._body = body
        self.headers: dict[str, str] = {}

    def read(self, amt: int | None = None) -> bytes:
        return self._body if amt is None else self._body[:amt]

    def __enter__(self) -> _FakeHttpResp:
        return self

    def __exit__(self, *_: type[BaseException] | BaseException | TracebackType | None) -> None:
        return None


class ReleaseR2GuardAndPublishTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)

    def _seed_release(self, version: str = "0.0.81", size: int = 128) -> tuple[Path, Path, Path, Path]:
        assets = self.root / f"assets-{version}"
        assets.mkdir(parents=True, exist_ok=True)
        names = [
            f"inferyard-studio-v{version}-darwin-arm64.dmg", f"inferyard-studio-v{version}-linux-amd64.tar.gz", f"inferyard-studio-v{version}-windows-amd64.exe",
            *(f"{kind}-v{version}-{t}" for kind in ("inferyard", "inferyardd") for t in _GO_TARGETS),
        ]
        sha_lines: list[str] = []
        for idx, name in enumerate(sorted(names)):
            data = bytes([(idx + 3) % 251]) * size
            (assets / name).write_bytes(data)
            sha_lines.append(f"{hashlib.sha256(data).hexdigest()}  {name}\n")
        (assets / "SHA256SUMS").write_text("".join(sha_lines), encoding="utf-8")
        manifest = self.root / f"latest-{version}.json"
        manifest.write_text(json.dumps({"tag_name": f"v{version}", "published_at": "2027-01-01T00:00:00Z"}) + "\n", encoding="utf-8")
        sh, ps1 = self.root / "install.sh", self.root / "install.ps1"
        sh.write_text("#!/bin/sh\necho ok\n", encoding="utf-8")
        ps1.write_text("Write-Host ok\n", encoding="utf-8")
        return assets, manifest, sh, ps1

    def test_post_preflight_capacity_growth_and_mid_upload_growth_abort_before_latest_json(self) -> None:
        assets, manifest, sh, ps1 = self._seed_release("0.0.81", size=128)
        stored: dict[str, bytes | int] = {"releases/v0.0.80/prev.dmg": int(8.6 * GB)}
        uploaded: list[str] = []
        deleted: list[str] = []

        def list_reply(store: dict[str, bytes | int], cmd: list[str]) -> subprocess.CompletedProcess[str]:
            pfx = cmd[cmd.index("--prefix") + 1] if "--prefix" in cmd else ""
            contents = [{"Key": k, "Size": len(v) if isinstance(v, bytes) else v} for k, v in store.items() if k.startswith(pfx)]
            return _cp(0, json.dumps({"Contents": contents, "IsTruncated": False}))

        def grow_before_upload_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3", "rm"]:
                deleted.append(cmd[3])
                return _cp(0)
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(0, json.dumps({"Buckets": [{"Name": _BUCKET}]}))
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                return list_reply(stored, cmd)
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[4].startswith("s3://"):
                uploaded.append(cmd[4].removeprefix(f"s3://{_BUCKET}/"))
                return _cp(0)
            raise AssertionError(f"unexpected cmd: {cmd}")

        with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
            stored["engines/staging/" + "a" * 64 + "/burst.bin"] = int(0.5 * GB)
            rc_pre_drift = publisher.publish_r2_release(
                tag="v0.0.81", bucket=_BUCKET, endpoint_url=_EP, assets_dir=assets, manifest_path=manifest,
                install_sh=sh, install_ps1=ps1, incremental=True, enforce_account_budget=True,
                recheck_budget_before_manifest=True, keep_releases=0, runner=grow_before_upload_runner,
            )
        self.assertEqual((rc_pre_drift, uploaded, deleted), (1, [], []))

        mid_store: dict[str, bytes | int] = {"releases/v0.0.80/prev.dmg": int(8.2 * GB)}
        mid_uploaded: list[str] = []

        def grow_mid_upload_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(0, json.dumps({"Buckets": [{"Name": _BUCKET}]}))
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                return list_reply(mid_store, cmd)
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[4].startswith("s3://"):
                key = cmd[4].removeprefix(f"s3://{_BUCKET}/")
                mid_uploaded.append(key)
                mid_store[key] = Path(cmd[3]).read_bytes()
                if len(mid_uploaded) == 2:
                    mid_store["engines/staging/" + "b" * 64 + "/concurrent.bin"] = int(0.85 * GB)
                return _cp(0)
            raise AssertionError(f"unexpected cmd: {cmd}")

        with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
            rc_mid_drift = publisher.publish_r2_release(
                tag="v0.0.81", bucket=_BUCKET, endpoint_url=_EP, assets_dir=assets, manifest_path=manifest,
                install_sh=sh, install_ps1=ps1, incremental=True, enforce_account_budget=True,
                recheck_budget_before_manifest=True, keep_releases=0, runner=grow_mid_upload_runner,
            )
        self.assertEqual(rc_mid_drift, 1)
        self.assertNotIn("latest.json", mid_uploaded)
        self.assertNotIn("latest.json", mid_store)

    def test_write_permission_denied_and_partial_upload_resume_without_double_charge(self) -> None:
        assets, manifest, sh, ps1 = self._seed_release("0.0.81", size=200)
        bucket_store: dict[str, bytes | int] = {"releases/v0.0.80/prev.dmg": int(5.0 * GB)}
        fail_after = {"count": 2}
        uploaded_pass1: list[str] = []
        uploaded_pass2: list[str] = []
        active_log = uploaded_pass1

        def stateful_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(0, json.dumps({"Buckets": [{"Name": _BUCKET}]}))
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                pfx = cmd[cmd.index("--prefix") + 1] if "--prefix" in cmd else ""
                contents = [{"Key": k, "Size": len(v) if isinstance(v, bytes) else v} for k, v in sorted(bucket_store.items()) if k.startswith(pfx)]
                return _cp(0, json.dumps({"Contents": contents, "IsTruncated": False}))
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[3].startswith(f"s3://{_BUCKET}/"):
                key = cmd[3].removeprefix(f"s3://{_BUCKET}/")
                raw = bucket_store[key]
                Path(cmd[4]).write_bytes(raw if isinstance(raw, bytes) else b"")
                return _cp(0)
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[4].startswith("s3://"):
                key = cmd[4].removeprefix(f"s3://{_BUCKET}/")
                if fail_after["count"] == 0:
                    return _cp(1, stderr="An error occurred (AccessDenied) when calling PutObject")
                if fail_after["count"] > 0:
                    fail_after["count"] -= 1
                active_log.append(key)
                bucket_store[key] = Path(cmd[3]).read_bytes()
                return _cp(0)
            raise AssertionError(f"unexpected cmd: {cmd}")

        with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
            rc1 = publisher.publish_r2_release(
                tag="v0.0.81", bucket=_BUCKET, endpoint_url=_EP, assets_dir=assets, manifest_path=manifest,
                install_sh=sh, install_ps1=ps1, incremental=True, enforce_account_budget=True, keep_releases=0, runner=stateful_runner,
            )
            self.assertEqual((rc1, len(uploaded_pass1)), (1, 2))
            self.assertNotIn("latest.json", uploaded_pass1)
            self.assertNotIn("install.sh", uploaded_pass1)
            fail_after["count"] = -1
            active_log = uploaded_pass2
            rc2 = publisher.publish_r2_release(
                tag="v0.0.81", bucket=_BUCKET, endpoint_url=_EP, assets_dir=assets, manifest_path=manifest,
                install_sh=sh, install_ps1=ps1, incremental=True, enforce_account_budget=True,
                recheck_budget_before_manifest=True, keep_releases=0, runner=stateful_runner,
            )
            self.assertEqual((rc2, len(uploaded_pass2), uploaded_pass2[-1]), (0, 15, "latest.json"))
            self.assertTrue(all(k not in uploaded_pass2 for k in uploaded_pass1))

    def test_cache_safety_window_and_public_cdn_convergence_protect_deferred_prune(self) -> None:
        now = datetime(2027, 1, 1, 12, 0, 0, tzinfo=timezone.utc)
        old_published_at = (now - timedelta(hours=5)).strftime("%Y-%m-%dT%H:%M:%SZ")
        fresh_verified = now - timedelta(seconds=120)
        aged_verified = now - timedelta(seconds=361)
        checksums_body = b"abc  inferyard.bin\n"
        checksums_sha = hashlib.sha256(checksums_body).hexdigest()
        rel_objs = [
            {"Key": "releases/v0.0.79/old.dmg", "Size": 100},
            {"Key": "releases/v0.0.80/prev.dmg", "Size": 200},
            {"Key": "releases/v0.0.81/cur.dmg", "Size": 300},
        ]

        def run_prune(
            *, origin_tag: str = "v0.0.81", pub_tag: str = "v0.0.81", expected_tag: str | None = "v0.0.81",
            verified_at: datetime | str | None = aged_verified, want_sha: str | None = checksums_sha,
            live_sha_body: bytes = checksums_body,
        ) -> tuple[budget.ReleasePrunePlan, list[str]]:
            deleted: list[str] = []

            def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                if cmd[:3] == ["aws", "s3", "cp"] and cmd[3].endswith("/latest.json"):
                    return _cp(0, json.dumps({"tag_name": origin_tag, "published_at": old_published_at}))
                if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                    return _cp(0, json.dumps({"Contents": rel_objs, "IsTruncated": False}))
                if cmd[:3] == ["aws", "s3", "rm"]:
                    deleted.append(cmd[3].removeprefix(f"s3://{_BUCKET}/"))
                    return _cp(0)
                raise AssertionError(cmd)

            plan, _ = budget.prune_old_releases(
                _BUCKET, _EP, keep_releases=1, runner=fake_runner, safety_window_seconds=360,
                expected_tag=expected_tag, verified_at=verified_at, expected_checksums_sha256=want_sha,
                require_public_latest=True, now=now,
                public_fetcher=lambda _: {"tag_name": pub_tag, "published_at": old_published_at},
                checksums_fetcher=lambda _: live_sha_body,
            )
            return plan, deleted

        with self.assertRaisesRegex(budget.AccountBudgetError, "cache safety window"):
            run_prune(verified_at=fresh_verified)
        with self.assertRaisesRegex(budget.AccountBudgetError, "cache safety window"):
            run_prune(verified_at=None)
        with self.assertRaisesRegex(budget.AccountBudgetError, "does not match verified target"):
            run_prune(origin_tag="v0.0.82", pub_tag="v0.0.82", expected_tag="v0.0.81")
        with self.assertRaisesRegex(budget.AccountBudgetError, "public CDN converges"):
            run_prune(origin_tag="v0.0.81", pub_tag="v0.0.80", expected_tag="v0.0.81")
        with self.assertRaisesRegex(budget.AccountBudgetError, "SHA256SUMS digest mismatch"):
            run_prune(live_sha_body=b"tampered")

        plan_no_v, del_no_v = run_prune(expected_tag=None, verified_at=None, want_sha=None)
        self.assertEqual((plan_no_v.kept_tags, del_no_v), (("v0.0.81", "v0.0.80"), ["releases/v0.0.79/old.dmg"]))

        plan_aged, del_aged = run_prune(verified_at=aged_verified)
        self.assertEqual((plan_aged.kept_tags, del_aged), (("v0.0.81",), ["releases/v0.0.79/old.dmg", "releases/v0.0.80/prev.dmg"]))

        slept: list[float] = []
        live_tag = {"tag": "v0.0.81"}

        def pub_opener(req: urllib.request.Request, *, timeout: float = 15.0) -> _FakeHttpResp:
            _ = timeout
            if req.full_url.endswith("/SHA256SUMS"):
                return _FakeHttpResp(200, checksums_body)
            return _FakeHttpResp(200, json.dumps({"tag_name": live_tag["tag"], "published_at": old_published_at}).encode("utf-8"))

        for label, expected_wait, v_at in (("full", 360.0, None), ("partial", 240.0, fresh_verified), ("elapsed", 0.0, aged_verified)):
            slept.clear()
            res = guard.wait_cache_safety_window(
                tag="v0.0.81", safety_window_seconds=360, verified_at=v_at,
                expected_checksums_sha256=checksums_sha, opener=pub_opener, sleep_fn=slept.append, now_fn=lambda: now,
            )
            self.assertEqual((res["waited_seconds"], slept), (expected_wait, [expected_wait] if expected_wait else []), msg=label)

        def advance_during_sleep(_: float) -> None:
            live_tag["tag"] = "v0.0.82"

        with self.assertRaisesRegex(budget.AccountBudgetError, "does not match verified target"):
            guard.wait_cache_safety_window(
                tag="v0.0.81", safety_window_seconds=360, verified_at=fresh_verified,
                opener=pub_opener, sleep_fn=advance_during_sleep, now_fn=lambda: now,
            )

    def test_stage_source_and_engine_sync_enforce_release_reserve_and_safety_window(self) -> None:
        src = self.root / "repo-source.tar.gz"
        src.write_bytes(b"s" * 1000)
        key = f"engines/staging/{'c' * 64}/repo-source.tar.gz"

        with self.assertRaisesRegex(ValueError, "unsafe staging key"):
            guard.stage_source_archive(source_path=src, bucket=_BUCKET, key="engines/staging/../evil.tar.gz", endpoint_url=_EP)

        with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
            reused = guard.stage_source_archive(
                source_path=src, bucket=_BUCKET, key=key, endpoint_url=_EP,
                runner=lambda c: _cp(0, json.dumps({"ContentLength": 1000})) if c[:3] == ["aws", "s3api", "head-object"] else (_ for _ in ()).throw(AssertionError(c)),
            )
            self.assertEqual(reused["action"], "reused")

            uploads: list[list[str]] = []

            def tight_stage_runner(used_bytes: int) -> budget.Runner:
                def run(cmd: list[str]) -> subprocess.CompletedProcess[str]:
                    if cmd[:3] == ["aws", "s3api", "head-object"]:
                        return _cp(1, stderr="NotFound")
                    if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                        return _cp(0, json.dumps({"Buckets": [{"Name": _BUCKET}]}))
                    if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                        return _cp(0, json.dumps({"Contents": [{"Key": "a.bin", "Size": used_bytes}], "IsTruncated": False}))
                    uploads.append(cmd)
                    return _cp(0)
                return run

            for soft_gb, used_gb in ((8.5, 7.8), (7.5, 7.5)):
                with self.assertRaisesRegex(budget.AccountBudgetError, "staging blocked"):
                    guard.stage_source_archive(
                        source_path=src, bucket=_BUCKET, key=key, endpoint_url=_EP,
                        soft_limit_gb=soft_gb, hard_limit_gb=9.0, release_reserve_gb=1.2,
                        runner=tight_stage_runner(int(used_gb * GB)),
                    )
            self.assertEqual(uploads, [])
            ok_stage = guard.stage_source_archive(
                source_path=src, bucket=_BUCKET, key=key, endpoint_url=_EP,
                soft_limit_gb=7.5, hard_limit_gb=9.0, release_reserve_gb=1.2,
                runner=tight_stage_runner(int(5.0 * GB)),
            )
            self.assertEqual((ok_stage["action"], len(uploads)), ("uploaded", 1))

        eng_payload = b"engine-archive"
        eng_sha = hashlib.sha256(eng_payload).hexdigest()
        eng_manifest = self.root / "eng-manifest.json"
        eng_manifest.write_text(json.dumps({
            "schema_version": 1, "tier": "tier2", "mirror_base": "https://updates.evolocal.ai", "total_bytes": int(0.9 * GB),
            "assets": [{
                "id": "e1", "family": "llama-cpp", "release_id": "b1", "platform": "linux/amd64", "role": "binary",
                "filename": "e1.tar.gz", "upstream_url": "https://example.com/e1.tar.gz",
                "r2_key": f"engines/blobs/{eng_sha}/e1.tar.gz",
                "r2_url": f"https://updates.evolocal.ai/engines/blobs/{eng_sha}/e1.tar.gz",
                "sha256": eng_sha, "bytes": int(0.9 * GB),
            }],
            "retired": [],
        }), encoding="utf-8")

        now = datetime(2027, 1, 1, 12, 0, 0, tzinfo=timezone.utc)
        fresh_ts = (now - timedelta(seconds=60)).strftime("%Y-%m-%dT%H:%M:%SZ")
        deleted_sync: list[str] = []

        def eng_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(0, json.dumps({"Buckets": [{"Name": _BUCKET}]}))
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                pfx = cmd[cmd.index("--prefix") + 1] if "--prefix" in cmd else ""
                objs = [
                    {"Key": "releases/v0.0.80/prev.dmg", "Size": int(0.8 * GB)},
                    {"Key": "releases/v0.0.81/cur.dmg", "Size": int(6.2 * GB)},
                ]
                return _cp(0, json.dumps({"Contents": [o for o in objs if o["Key"].startswith(pfx)], "IsTruncated": False}))
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[3].endswith("/engines/manifest.json"):
                return _cp(1, stderr="404 Not Found")
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[3].endswith("/latest.json"):
                return _cp(0, json.dumps({"tag_name": "v0.0.81", "published_at": fresh_ts}))
            if cmd[:3] == ["aws", "s3", "rm"]:
                deleted_sync.append(cmd[3])
                return _cp(0)
            raise AssertionError(cmd)

        def _no_dl(url: str, dest: Path) -> tuple[str, int]:
            _ = dest
            raise AssertionError(url)

        with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
            rc_eng = sync_engines.sync_r2_engines(
                bucket=_BUCKET, endpoint_url=_EP, manifest_json=eng_manifest,
                soft_limit_gb=7.5, hard_limit_gb=9.0, release_reserve_gb=1.2,
                safety_window_seconds=360, prune=True, keep_releases=1, now=now,
                runner=eng_runner, downloader=_no_dl,
            )
        self.assertEqual((rc_eng, deleted_sync), (1, []))

    def test_workflows_enforce_preflight_before_github_release_and_deferred_cleanup(self) -> None:
        wf_dir = REPO_ROOT / ".github/workflows"
        release_yml = (wf_dir / "release.yml").read_text(encoding="utf-8")
        sync_yml = (wf_dir / "sync-r2-engines.yml").read_text(encoding="utf-8")
        radar_yml = (wf_dir / "engine-radar.yml").read_text(encoding="utf-8")
        train_yml = (wf_dir / "hardware-train.yml").read_text(encoding="utf-8")

        for job_hdr in ("r2-preflight-estimate:", "candidate-r2-preflight:"):
            self.assertIn(f"\n  {job_hdr}\n", release_yml)
        est_job = release_yml.split("\n  r2-preflight-estimate:\n", 1)[1].split("\n  studio:\n", 1)[0]
        self.assertIn("if: github.event_name != 'workflow_dispatch'", est_job)
        self.assertNotIn("secrets.", est_job)
        self.assertNotIn("inputs.draft", release_yml)
        self.assertNotIn("inputs.candidate_only", release_yml)
        cand_job = release_yml.split("\n  candidate-r2-preflight:\n", 1)[1].split("\n  github-release:\n", 1)[0]
        self.assertIn("--public-only", cand_job)
        self.assertNotIn("environment: github-release", cand_job)
        self.assertNotIn("secrets.", cand_job)

        release_yml = (wf_dir / "promote-release.yml").read_text(encoding="utf-8")
        self.assertIn("  r2-preflight-estimate:", release_yml)
        gh_rel = release_yml.split("\n  github-release:\n", 1)[1].split("\n  post-release-verify:\n", 1)[0]
        self.assertIn("group: r2-updates-publish", gh_rel)
        self.assertLess(gh_rel.index("python3 tools/release_r2_preflight.py"), gh_rel.index("- name: Publish GitHub Release"))
        self.assertLess(gh_rel.index("- name: Publish GitHub Release"), gh_rel.index("python3 tools/publish_r2_release.py"))
        for flag in ("--mode release", "--keep-releases 0", "--incremental", "--recheck-budget-before-manifest", "--staging-reserve-gb 0.25", "--engine-reserve-gb 0.25"):
            self.assertIn(flag, gh_rel)

        wait_job = release_yml.split("\n  cache-safety-window:\n", 1)[1].split("\n  post-release-cleanup:\n", 1)[0]
        for tok in ("needs.post-release-verify.result == 'success'", "tools/release_r2_guard.py wait-cache-window", "--verified-at", "--expected-checksums-sha256"):
            self.assertIn(tok, wait_job)
        self.assertNotIn("r2-updates-publish", wait_job)

        clean_job = release_yml.split("\n  post-release-cleanup:\n", 1)[1]
        for tok in ("needs.post-release-verify.result == 'success'", "needs.cache-safety-window.result == 'success'", "group: r2-updates-publish", "--keep-releases 1", "--expected-tag", "--verified-at", "--expected-checksums-sha256", "--safety-window-seconds 360", "--require-public-latest"):
            self.assertIn(tok, clean_job)

        for name, text in (("sync-r2-engines.yml", sync_yml), ("engine-radar.yml", radar_yml)):
            self.assertIn("--release-reserve-gb 1.2", text, msg=name)
            self.assertNotIn("--keep-releases", text, msg=name)
        for name, text, extra_guard in (
            ("hardware-train.yml", train_yml, "if: github.ref == 'refs/heads/main' &&"),
            ("engine-radar.yml", radar_yml, "if: github.ref == 'refs/heads/main' && inputs.dry_run != true &&"),
        ):
            self.assertIn("id: source_pack", text, msg=name)
            self.assertIn(extra_guard, text.split("id: source_stage", 1)[1].split("env:", 1)[0], msg=name)
            self.assertIn("tools/release_r2_guard.py stage-source", text, msg=name)
            self.assertNotIn('aws s3 cp /tmp/daily-source/repo-source.tar.gz', text, msg=name)

    def test_serialized_concurrency_state_drift_and_cli_entrypoints(self) -> None:
        import release_r2_preflight as preflight

        assets, manifest, sh, ps1 = self._seed_release("0.0.82", size=64)
        v82_doc: dict[str, budget.JsonData] = {
            "tag_name": "v0.0.82", "name": "v0.0.82", "body": "Notes\n",
            "html_url": "https://github.com/evolocal/inferyard/releases/tag/v0.0.82",
            "draft": False, "prerelease": False, "published_at": "2027-01-01T00:00:00Z",
            "assets": [
                {
                    "name": p.name, "size": p.stat().st_size,
                    "browser_download_url": f"https://updates.evolocal.ai/releases/v0.0.82/{p.name}",
                    "fallback_download_url": f"https://github.com/evolocal/inferyard/releases/download/v0.0.82/{p.name}",
                }
                for p in sorted(assets.iterdir())
            ],
        }
        manifest.write_text(json.dumps(v82_doc) + "\n", encoding="utf-8")
        shared_state: dict[str, dict[str, budget.JsonData]] = {"latest": v82_doc}
        bucket_store: dict[str, bytes] = {f"releases/v0.0.82/{p.name}": p.read_bytes() for p in assets.iterdir()}
        bucket_store["install.sh"] = sh.read_bytes()
        bucket_store["install.ps1"] = ps1.read_bytes()

        def live_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[3].endswith("/latest.json") and cmd[4] == "-":
                return _cp(0, json.dumps(shared_state["latest"]))
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[3].startswith(f"s3://{_BUCKET}/"):
                Path(cmd[4]).write_bytes(bucket_store[cmd[3].removeprefix(f"s3://{_BUCKET}/")])
                return _cp(0)
            if cmd[:3] == ["aws", "s3api", "get-bucket-cors"]:
                return _cp(254, stderr="AccessDenied")
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(0, json.dumps({"Buckets": [{"Name": _BUCKET}]}))
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                pfx = cmd[cmd.index("--prefix") + 1] if "--prefix" in cmd else ""
                contents = [{"Key": k, "Size": len(v)} for k, v in sorted(bucket_store.items()) if k.startswith(pfx)]
                return _cp(0, json.dumps({"Contents": contents, "IsTruncated": False}))
            raise AssertionError(cmd)

        def ok_cors(method: str, url: str, hdrs: dict[str, str]) -> tuple[int, dict[str, str]]:
            _ = (url, hdrs)
            if method == "OPTIONS":
                return 204, {"Access-Control-Allow-Origin": "*", "Access-Control-Allow-Methods": "GET, HEAD", "Access-Control-Allow-Headers": "Accept, Cache-Control, If-None-Match"}
            return 200, {"Access-Control-Allow-Origin": "*", "Access-Control-Expose-Headers": "ETag, Last-Modified, Content-Length"}

        def pub_opener(req: urllib.request.Request, *, timeout: float = 15.0) -> _FakeHttpResp:
            _ = timeout
            if req.full_url.endswith("/latest.json"):
                return _FakeHttpResp(200, json.dumps(shared_state["latest"]).encode("utf-8"))
            return _FakeHttpResp(200, b"echo ok\n")

        summary_older = self.root / "older.json"
        summary_same = self.root / "same.json"
        env_patch = {"AWS_ACCESS_KEY_ID": "ak", "AWS_SECRET_ACCESS_KEY": "sk", "CLOUDFLARE_API_TOKEN": ""}
        with mock.patch.dict(os.environ, env_patch, clear=False):
            rc_older = preflight.main(
                ["--mode", "estimate", "--tag", "v0.0.81", "--bucket", _BUCKET, "--endpoint-url", _EP, "--account-id", "acct1", "--skip-engines", "--summary-json", str(summary_older)],
                runner=live_runner, opener=pub_opener, http_probe=ok_cors,
            )
            rc_same = preflight.main(
                ["--mode", "release", "--tag", "v0.0.82", "--bucket", _BUCKET, "--endpoint-url", _EP, "--account-id", "acct1", "--assets-dir", str(assets), "--manifest", str(manifest), "--install-sh", str(sh), "--install-ps1", str(ps1), "--skip-engines", "--summary-json", str(summary_same)],
                runner=live_runner, opener=pub_opener, http_probe=ok_cors,
            )
        self.assertEqual(rc_older, 1)
        self.assertIn("refusing to downgrade", " ".join(json.loads(summary_older.read_text(encoding="utf-8"))["errors"]))
        self.assertEqual(rc_same, 0)
        same_doc = json.loads(summary_same.read_text(encoding="utf-8"))
        self.assertTrue(same_doc["upload_plan"]["already_complete"])
        self.assertEqual(same_doc["upload_plan"]["peak_upload_bytes"], 0)
        self.assertEqual(guard.main(["wait-cache-window", "--tag", "v0.0.83"], opener=pub_opener, sleep_fn=lambda _: None), 1)
        self.assertEqual(guard.main(["wait-cache-window", "--tag", "v0.0.82", "--safety-window-seconds", "0"], opener=pub_opener, sleep_fn=lambda _: None), 0)


if __name__ == "__main__":
    unittest.main()
