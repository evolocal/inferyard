"""Unit tests for tools/r2_account_budget.py."""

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
import r2_account_budget as budget

GB = budget.BYTES_PER_GB


def _cp(rc: int, stdout: str = "", stderr: str = "") -> subprocess.CompletedProcess[str]:
    return subprocess.CompletedProcess(args=[], returncode=rc, stdout=stdout, stderr=stderr)


class R2AccountBudgetTests(unittest.TestCase):
    def test_cloudflare_api_multi_bucket_pagination_and_blocked_verdict(self) -> None:
        seen_urls: list[str] = []

        def fake_fetcher(url: str, token: str) -> dict[str, budget.JsonData]:
            self.assertEqual(token, "cf-token")
            seen_urls.append(url)
            if url.endswith("/r2/buckets"):
                return {
                    "success": True,
                    "result": {"buckets": [{"name": "evolocal-updates"}]},
                    "result_info": {"cursor": "page2"},
                }
            if url.endswith("/r2/buckets?cursor=page2"):
                return {
                    "success": True,
                    "result": {"buckets": [{"name": "other-prod-bucket"}]},
                    "result_info": {"cursor": ""},
                }
            if url.endswith("/r2/buckets/evolocal-updates/usage"):
                return {
                    "success": True,
                    "result": {
                        "payloadSize": str(int(4.2 * GB)),
                        "metadataSize": str(int(0.1 * GB)),
                        "objectCount": "42",
                        "uploadCount": "0",
                    },
                }
            if url.endswith("/r2/buckets/other-prod-bucket/usage"):
                return {
                    "success": True,
                    "result": {
                        "payloadSize": int(4.5 * GB),
                        "metadataSize": int(0.05 * GB),
                        "objectCount": 18,
                        "uploadCount": 1,
                    },
                }
            raise AssertionError(f"unexpected URL: {url}")

        usage = budget.measure_account_usage(
            account_id="acct_123",
            endpoint_url="https://acct_123.r2.cloudflarestorage.com",
            api_token="cf-token",
            api_fetcher=fake_fetcher,
        )
        self.assertEqual(usage.source, budget.SOURCE_CLOUDFLARE_API)
        self.assertEqual(len(usage.buckets), 2)
        self.assertEqual(usage.total_bytes, int(8.85 * GB))
        self.assertEqual(len(seen_urls), 4)

        verdict = budget.evaluate_budget(usage, net_delta_bytes=int(0.25 * GB))
        self.assertEqual(verdict.status, budget.STATUS_BLOCKED)
        self.assertEqual(verdict.projected_bytes, int(9.10 * GB))
        report = budget.format_budget_report(verdict)
        self.assertIn("BLOCKED", report)
        self.assertIn("evolocal-updates", report)
        self.assertIn("other-prod-bucket", report)

    def test_budget_thresholds_ok_warn_blocked_boundaries(self) -> None:
        usage = budget.AccountUsage(
            buckets=(budget.BucketUsage("b1", int(7.5 * GB), 0, 10, 0),),
            total_bytes=int(7.5 * GB),
            source=budget.SOURCE_S3_LIST_BUCKETS,
        )
        self.assertEqual(budget.evaluate_budget(usage, net_delta_bytes=0).status, budget.STATUS_OK)
        self.assertEqual(budget.evaluate_budget(usage, net_delta_bytes=1).status, budget.STATUS_WARN)
        self.assertEqual(
            budget.evaluate_budget(usage, net_delta_bytes=int(1.5 * GB)).status, budget.STATUS_WARN
        )
        self.assertEqual(
            budget.evaluate_budget(usage, net_delta_bytes=int(1.5 * GB) + 1).status,
            budget.STATUS_BLOCKED,
        )

    def test_s3_fallback_paginates_all_buckets_and_sums_account_total(self) -> None:
        calls: list[list[str]] = []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            calls.append(cmd)
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(0, json.dumps({"Buckets": [{"Name": "evolocal-updates"}, {"Name": "extra"}]}))
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                bname = cmd[cmd.index("--bucket") + 1]
                if bname == "evolocal-updates" and "--continuation-token" not in cmd:
                    return _cp(
                        0,
                        json.dumps({
                            "Contents": [{"Key": "a.bin", "Size": int(3.0 * GB)}],
                            "IsTruncated": True,
                            "NextContinuationToken": "tok-2",
                        }),
                    )
                if bname == "evolocal-updates":
                    self.assertEqual(cmd[cmd.index("--continuation-token") + 1], "tok-2")
                    return _cp(
                        0,
                        json.dumps({
                            "Contents": [{"Key": "b.bin", "Size": int(2.5 * GB)}],
                            "IsTruncated": False,
                        }),
                    )
                if bname == "extra":
                    return _cp(
                        0,
                        json.dumps({
                            "Contents": [{"Key": "archive.tar", "Size": int(3.8 * GB)}],
                            "IsTruncated": False,
                        }),
                    )
            raise AssertionError(f"unexpected cmd: {cmd}")

        with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
            usage = budget.measure_account_usage(
                endpoint_url="https://acct.r2.cloudflarestorage.com",
                runner=fake_runner,
            )
        self.assertEqual(usage.source, budget.SOURCE_S3_LIST_BUCKETS)
        self.assertEqual([b.name for b in usage.buckets], ["evolocal-updates", "extra"])
        self.assertEqual(usage.total_bytes, int(9.3 * GB))
        self.assertEqual(budget.evaluate_budget(usage).status, budget.STATUS_BLOCKED)
        self.assertEqual(len(calls), 4)

    def test_fail_closed_when_no_api_token_and_s3_list_buckets_denied(self) -> None:
        calls: list[list[str]] = []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            calls.append(cmd)
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(254, stderr="An error occurred (AccessDenied) when calling ListBuckets")
            raise AssertionError(f"must never fall back to single-bucket call: {cmd}")

        with mock.patch.dict(os.environ, {"CLOUDFLARE_API_TOKEN": ""}, clear=False):
            with self.assertRaisesRegex(budget.AccountBudgetError, "Fail-closed"):
                budget.measure_account_usage(
                    endpoint_url="https://acct.r2.cloudflarestorage.com",
                    runner=fake_runner,
                )
        self.assertEqual(len(calls), 1)
        self.assertEqual(calls[0][:3], ["aws", "s3api", "list-buckets"])

    def test_cf_api_failure_falls_back_to_account_wide_s3_and_fails_closed_if_both_fail(self) -> None:
        def bad_cf(*_: str) -> dict[str, budget.JsonData]:
            return {"success": False, "errors": [{"code": 10000, "message": "auth error"}]}

        def good_s3(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "list-buckets"]:
                return _cp(0, json.dumps({"Buckets": [{"Name": "only"}]}))
            return _cp(0, json.dumps({"Contents": [{"Key": "x", "Size": 100}], "IsTruncated": False}))

        usage = budget.measure_account_usage(
            account_id="acct1",
            endpoint_url="https://acct1.r2.cloudflarestorage.com",
            api_token="bad-token",
            api_fetcher=bad_cf,
            runner=good_s3,
        )
        self.assertEqual(usage.source, budget.SOURCE_S3_LIST_BUCKETS)
        self.assertEqual(usage.total_bytes, 100)

        with self.assertRaisesRegex(budget.AccountBudgetError, "cloudflare_api.*s3_list_buckets"):
            budget.measure_account_usage(
                account_id="acct1",
                endpoint_url="https://acct1.r2.cloudflarestorage.com",
                api_token="bad-token",
                api_fetcher=bad_cf,
                runner=lambda _: _cp(1, stderr="AccessDenied"),
            )

    def test_plan_release_prune_sorts_semver_numerically_and_protects_active_tags(self) -> None:
        tags = ["v0.1.0", "v0.1.2", "v0.1.10", "v0.2.0", "v0.9.0", "v0.10.0", "v0.11.0"]
        objs = [
            budget.S3Object(f"releases/{t}/studio.dmg", 1000) for t in tags
        ] + [
            budget.S3Object("releases/nightly/test.dmg", 9999),
            budget.S3Object("latest.json", 500),
        ]
        plan = budget.plan_release_prune(
            bucket="evolocal-updates",
            objects=objs,
            keep_releases=3,
            keep_tags=("v0.1.0",),
        )
        self.assertEqual(plan.kept_tags, ("v0.11.0", "v0.10.0", "v0.9.0", "v0.1.0"))
        self.assertEqual(plan.pruned_tags, ("v0.2.0", "v0.1.10", "v0.1.2"))
        self.assertEqual(plan.reclaimable_bytes, 3000)
        self.assertNotIn("releases/nightly/test.dmg", [o.key for o in plan.objects_to_delete])

    def test_prune_old_releases_preserves_latest_json_tag_and_deletes_older(self) -> None:
        deleted: list[str] = []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3", "cp"] and cmd[3].endswith("/latest.json"):
                return _cp(0, json.dumps({"tag_name": "v0.1.0"}))
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                return _cp(
                    0,
                    json.dumps({
                        "Contents": [
                            {"Key": "releases/v0.1.0/a.bin", "Size": 100},
                            {"Key": "releases/v0.2.0/a.bin", "Size": 200},
                            {"Key": "releases/v0.3.0/a.bin", "Size": 300},
                            {"Key": "releases/v0.4.0/a.bin", "Size": 400},
                        ],
                        "IsTruncated": False,
                    }),
                )
            if cmd[:3] == ["aws", "s3", "rm"]:
                deleted.append(cmd[3])
                return _cp(0)
            raise AssertionError(f"unexpected cmd: {cmd}")

        plan, freed = budget.prune_old_releases(
            "evolocal-updates",
            "https://acct.r2.cloudflarestorage.com",
            keep_releases=2,
            runner=fake_runner,
        )
        self.assertEqual(plan.kept_tags, ("v0.4.0", "v0.3.0", "v0.1.0"))
        self.assertEqual(plan.pruned_tags, ("v0.2.0",))
        self.assertEqual(freed, 200)
        self.assertEqual(deleted, ["s3://evolocal-updates/releases/v0.2.0/a.bin"])

    def test_delete_s3_keys_dry_run_and_unsafe_key_rejection(self) -> None:
        calls: list[list[str]] = []
        freed = budget.delete_s3_keys(
            "evolocal-updates",
            "https://acct.r2.cloudflarestorage.com",
            [budget.S3Object("releases/v0.0.1/a.bin", 500)],
            dry_run=True,
            runner=lambda cmd: (calls.append(cmd), _cp(0))[1],
        )
        self.assertEqual(freed, 0)
        self.assertEqual(calls, [])

        for bad_key in ("", "/leading/slash", "releases/../escape"):
            with self.subTest(bad_key=bad_key), self.assertRaises(ValueError):
                budget.delete_s3_keys(
                    "evolocal-updates",
                    "https://acct.r2.cloudflarestorage.com",
                    [budget.S3Object(bad_key, 10)],
                )

    def test_cli_main_exits_0_on_ok_warn_and_1_on_blocked_with_summary_json(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            summary_path = Path(tmp) / "budget.json"
            ok_usage = budget.AccountUsage((budget.BucketUsage("b", int(8.0 * GB), 0, 1),), int(8.0 * GB), budget.SOURCE_S3_LIST_BUCKETS)
            with mock.patch.object(budget, "measure_account_usage", return_value=ok_usage):
                rc_warn = budget.main(["--endpoint-url", "https://acct.r2.cloudflarestorage.com", "--summary-json", str(summary_path)])
                self.assertEqual(rc_warn, 0)
                doc = json.loads(summary_path.read_text(encoding="utf-8"))
                self.assertEqual(doc["status"], budget.STATUS_WARN)

                rc_blocked = budget.main([
                    "--endpoint-url", "https://acct.r2.cloudflarestorage.com",
                    "--delta-bytes", str(int(1.5 * GB)),
                    "--summary-json", str(summary_path),
                ])
                self.assertEqual(rc_blocked, 1)
                doc2 = json.loads(summary_path.read_text(encoding="utf-8"))
                self.assertEqual(doc2["status"], budget.STATUS_BLOCKED)

            with mock.patch.object(budget, "measure_account_usage", side_effect=budget.AccountBudgetError("denied")):
                self.assertEqual(budget.main(["--endpoint-url", "https://acct.r2.cloudflarestorage.com"]), 1)

    def test_reconcile_bucket_usage_replaces_only_target_and_fails_closed(self) -> None:
        stale = budget.AccountUsage(
            buckets=(
                budget.BucketUsage("evolocal-updates", int(10.0 * GB), 16_000, 188, 0),
                budget.BucketUsage("other-bucket", int(0.5 * GB), 4_000, 10, 0),
            ),
            total_bytes=int(10.5 * GB) + 20_000,
            source=budget.SOURCE_CLOUDFLARE_API,
        )
        reconciled = budget.reconcile_bucket_usage(
            stale,
            "evolocal-updates",
            "https://acct.r2.cloudflarestorage.com",
            runner=lambda _: _cp(
                0,
                json.dumps({
                    "Contents": [
                        {"Key": "engines/blobs/a/file1.tar.gz", "Size": int(2.5 * GB)},
                        {"Key": "releases/v0.0.72/app.dmg", "Size": int(3.5 * GB)},
                    ],
                    "IsTruncated": False,
                }),
            ),
        )
        self.assertEqual(reconciled.source, budget.SOURCE_CLOUDFLARE_API_RECONCILED)
        self.assertEqual(reconciled.total_bytes, int(6.5 * GB) + 20_000)
        by_name = {b.name: b for b in reconciled.buckets}
        self.assertEqual((by_name["evolocal-updates"].payload_bytes, by_name["evolocal-updates"].object_count), (int(6.0 * GB), 2))
        self.assertEqual(by_name["evolocal-updates"].metadata_bytes, 16_000)
        self.assertEqual(by_name["other-bucket"].total_bytes, int(0.5 * GB) + 4_000)

        s3_usage = budget.AccountUsage(stale.buckets, stale.total_bytes, budget.SOURCE_S3_LIST_BUCKETS)
        self.assertIs(
            budget.reconcile_bucket_usage(
                s3_usage, "evolocal-updates", "https://acct.r2.cloudflarestorage.com",
                runner=lambda cmd: (_ for _ in ()).throw(AssertionError(f"unexpected call: {cmd}")),
            ),
            s3_usage,
        )

        grown = budget.reconcile_bucket_usage(
            stale,
            "evolocal-updates",
            "https://acct.r2.cloudflarestorage.com",
            runner=lambda _: _cp(0, json.dumps({"Contents": [{"Key": "big.bin", "Size": int(11.0 * GB)}], "IsTruncated": False})),
        )
        self.assertEqual(budget.evaluate_budget(grown).status, budget.STATUS_BLOCKED)
        self.assertEqual(grown.total_bytes, int(11.5 * GB) + 20_000)

        with self.assertRaises(budget.AccountBudgetError):
            budget.reconcile_bucket_usage(
                stale, "evolocal-updates", "https://acct.r2.cloudflarestorage.com",
                runner=lambda _: _cp(1, stderr="AccessDenied"),
            )

    def test_measure_and_evaluate_budget_reconciles_stale_low_warn_to_blocked(self) -> None:
        def stale_low_cf(url: str, _: str) -> dict[str, budget.JsonData]:
            if url.endswith("/r2/buckets"):
                return {"success": True, "result": {"buckets": [{"name": "evolocal-updates"}, {"name": "other"}]}}
            if url.endswith("/r2/buckets/evolocal-updates/usage"):
                return {"success": True, "result": {"payloadSize": 8_200_000_000, "metadataSize": 0, "objectCount": 10}}
            if url.endswith("/r2/buckets/other/usage"):
                return {"success": True, "result": {"payloadSize": 500_000_000, "metadataSize": 0, "objectCount": 5}}
            raise AssertionError(f"unexpected url: {url}")

        usage, verdict = budget.measure_and_evaluate_budget(
            bucket="evolocal-updates",
            endpoint_url="https://acct.r2.cloudflarestorage.com",
            net_delta_bytes=100_000_000,
            account_id="acct1",
            api_token="tok",
            api_fetcher=stale_low_cf,
            runner=lambda _: _cp(0, json.dumps({"Contents": [{"Key": "a.bin", "Size": 8_450_000_000}], "IsTruncated": False})),
        )
        self.assertEqual(usage.source, budget.SOURCE_CLOUDFLARE_API_RECONCILED)
        self.assertEqual(verdict.status, budget.STATUS_BLOCKED)
        self.assertEqual(verdict.projected_bytes, 9_050_000_000)

    def test_parse_utc_timestamp_accepts_iso8601_and_rfc2822(self) -> None:
        from datetime import datetime, timezone

        want = datetime(2027, 1, 1, 11, 55, 0, tzinfo=timezone.utc)
        self.assertEqual(budget.parse_utc_timestamp("2027-01-01T11:55:00Z"), want)
        self.assertEqual(budget.parse_utc_timestamp("Fri, 01 Jan 2027 11:55:00 GMT"), want)
        self.assertIsNone(budget.parse_utc_timestamp("not-a-date"))

    def test_latest_only_release_retention_mechanism_enforced_across_workflows(self) -> None:
        self.assertEqual(budget.DEFAULT_KEEP_RELEASES, 1)
        repo_root = Path(__file__).resolve().parent.parent
        release_yml = (repo_root / ".github/workflows/release.yml").read_text(encoding="utf-8")
        radar_yml = (repo_root / ".github/workflows/engine-radar.yml").read_text(encoding="utf-8")
        sync_yml = (repo_root / ".github/workflows/sync-r2-engines.yml").read_text(encoding="utf-8")

        prune_step = release_yml.split("- name: Prune aged superseded Studio release directories on R2\n", 1)[1].split("\n      - name: ", 1)[0]
        preflight_step = release_yml.split("- name: Preflight Cloudflare R2 capacity and anti-downgrade check\n", 1)[1].split("\n      - name: ", 1)[0]
        publish_step = release_yml.split("- name: Publish release assets and latest.json to Cloudflare R2\n", 1)[1].split("\n  post-release-verify:\n", 1)[0]

        self.assertIn("tools/publish_r2_release.py prune-old", prune_step)
        self.assertIn("--keep-releases 1", prune_step)
        self.assertIn("--safety-window-seconds 600", prune_step)

        for tok in ("tools/publish_r2_release.py publish", "--enforce-account-budget", "--check-downgrade", "--incremental", "--check-only"):
            self.assertIn(tok, preflight_step)
        self.assertNotIn("--prune-stale", preflight_step)
        self.assertNotIn("--keep-releases", preflight_step)

        for tok in ("tools/publish_r2_release.py publish", "--incremental"):
            self.assertIn(tok, publish_step)
        for dup in ("--enforce-account-budget", "--check-downgrade", "--check-only", "--keep-releases"):
            self.assertNotIn(dup, publish_step)

        self.assertIn("CLOUDFLARE_API_TOKEN", release_yml)
        self.assertNotIn("--keep-releases 2", radar_yml)
        self.assertIn("tools/publish_r2_release.py prune-old", radar_yml)
        self.assertIn("--release-reserve-gb 1.2", radar_yml)
        self.assertIn("--release-reserve-gb 1.2", sync_yml)
        self.assertLess(sync_yml.index("tools/publish_r2_release.py prune-old"), sync_yml.index("tools/sync_r2_engines.py"))
        train_yml = (repo_root / ".github/workflows/hardware-train.yml").read_text(encoding="utf-8")
        for wf_name, wf_text in (("engine-radar.yml", radar_yml), ("hardware-train.yml", train_yml)):
            stage_step = wf_text.split("id: source_stage\n", 1)[1].split("\n      - name: ", 1)[0]
            self.assertIn("CLOUDFLARE_API_TOKEN", stage_step, wf_name)
            self.assertIn("tools/r2_account_budget.py", stage_step, wf_name)
            self.assertIn("--soft-gb 7.5", stage_step, wf_name)
            self.assertIn("--hard-gb 7.5", stage_step, wf_name)
        for name, text in (("release.yml", release_yml), ("engine-radar.yml", radar_yml), ("sync-r2-engines.yml", sync_yml)):
            self.assertIn("group: r2-updates-publish", text, msg=f"{name} must serialize R2 updates")
            self.assertIn("cancel-in-progress: false", text, msg=f"{name} must not cancel running R2 updates")


if __name__ == "__main__":
    unittest.main()
