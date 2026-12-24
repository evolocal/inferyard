"""Unit tests for ephemeral Cloudflare R2 candidate staging (stage, warm, cleanup)."""

from __future__ import annotations

import hashlib
import json
import subprocess
import sys
import tempfile
import unittest
from dataclasses import replace
from datetime import UTC, datetime
from pathlib import Path

TOOLS_DIR = Path(__file__).resolve().parent
if str(TOOLS_DIR) not in sys.path:
    sys.path.insert(0, str(TOOLS_DIR))

from engine_gate import r2_staging
from engine_gate._util import DEFAULT_MANIFEST_PATH
from engine_gate.manifest import load_catalog
from engine_gate.models import JsonData, ReleaseSpec


class TestR2EphemeralStaging(unittest.TestCase):
    def test_select_staging_platforms_skips_github_hosted_ubuntu(self) -> None:
        self.assertEqual(
            r2_staging.select_staging_platforms({"run_windows": True, "run_linux": True, "linux_runner": ["self-hosted", "Linux", "X64"]}),
            ("windows/", "linux/"),
        )
        self.assertEqual(
            r2_staging.select_staging_platforms({"run_windows": True, "run_linux": True, "linux_runner": "ubuntu-24.04"}),
            ("windows/",),
        )
        self.assertEqual(
            r2_staging.select_staging_platforms({"run_windows": False, "run_linux": False, "linux_runner": "ubuntu-24.04"}),
            (),
        )

    def test_stage_and_warm_verify_sha_enforces_catalog_allowlist_and_total_cap(self) -> None:
        base = load_catalog(DEFAULT_MANIFEST_PATH)
        cand = load_catalog(DEFAULT_MANIFEST_PATH)
        win_bytes = b"fresh-windows-llama-zip"
        win_sha = hashlib.sha256(win_bytes).hexdigest()
        up_rel = cand.find_track("llama-cpp-upstream")
        assert up_rel is not None
        new_builds = []
        for b in up_rel.builds:
            if b.platform.startswith("windows/"):
                art0 = replace(b.artifacts[0], sha256=win_sha, filename="llama-b99999-win-cpu-x64.zip", bytes=len(win_bytes))
                new_builds.append(replace(b, artifacts=(art0,)))
            else:
                new_builds.append(b)
        cand = replace(
            cand,
            engines={
                **cand.engines,
                "llama-cpp": replace(
                    cand.engines["llama-cpp"],
                    releases=tuple(
                        replace(r, version="b99999", builds=tuple(new_builds)) if r.track == "llama-cpp-upstream" else r
                        for r in cand.engines["llama-cpp"].releases
                    ),
                ),
            },
        )

        uploaded_cmds: list[list[str]] = []

        def fake_aws(cmd: list[str], env: dict[str, str], _timeout: float) -> subprocess.CompletedProcess[str]:
            self.assertEqual(env["AWS_REQUEST_CHECKSUM_CALCULATION"], "when_required")
            self.assertEqual(env["AWS_RESPONSE_CHECKSUM_VALIDATION"], "when_required")
            if cmd[:3] == ["aws", "s3api", "head-object"]:
                return subprocess.CompletedProcess(cmd, 1, "", "NotFound")
            uploaded_cmds.append(cmd)
            return subprocess.CompletedProcess(cmd, 0, "", "")

        def fake_dl(_url: str, dest: Path, _headers: dict[str, str], _timeout: float) -> None:
            dest.write_bytes(win_bytes)

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            manifest_out = root / "r2-staged-keys.json"
            items = r2_staging.stage_candidates_to_r2(
                base, cand,
                platform_prefixes=("windows/",),
                changed_tracks=["llama-cpp-upstream"],
                out_manifest=manifest_out,
                bucket="inferyard-updates",
                endpoint_url="https://acct.r2.cloudflarestorage.com",
                downloader=fake_dl,
                aws_runner=fake_aws,
            )
            self.assertEqual(len(items), 1)
            self.assertEqual(items[0]["key"], f"engines/staging/{win_sha}/llama-b99999-win-cpu-x64.zip")
            self.assertEqual(len(uploaded_cmds), 1)

            # Inject an untrusted extra item not present in candidate.json; warm must ignore it.
            doc = json.loads(manifest_out.read_text(encoding="utf-8"))
            doc["items"].append({
                "sha256": "f" * 64, "filename": "rogue.zip", "os": "windows",
                "key": f"engines/staging/{'f' * 64}/rogue.zip", "bytes": 10,
            })
            manifest_out.write_text(json.dumps(doc), encoding="utf-8")

            warm_urls: list[str] = []

            def fake_warm_dl(url: str, dest: Path, headers: dict[str, str], _timeout: float) -> None:
                self.assertNotIn("Authorization", headers)
                warm_urls.append(url)
                dest.write_bytes(win_bytes)

            cache_dir = root / "cache"
            warmed = r2_staging.warm_host_from_r2_staging(
                cand, manifest_out, cache_dir, host_os="windows", downloader=fake_warm_dl,
            )
            self.assertEqual(warmed, 1)
            self.assertEqual(warm_urls, [f"https://updates.evolocal.ai/engines/staging/{win_sha}/llama-b99999-win-cpu-x64.zip"])
            self.assertEqual((cache_dir / "artifacts" / win_sha / "llama-b99999-win-cpu-x64.zip").read_bytes(), win_bytes)
            self.assertFalse((cache_dir / "artifacts" / ("f" * 64) / "rogue.zip").exists())

            # Untrusted staging_base host must be rejected.
            doc["staging_base"] = "https://evil.example/engines/staging"
            manifest_out.write_text(json.dumps(doc), encoding="utf-8")
            with self.assertRaises(ValueError):
                r2_staging.warm_host_from_r2_staging(cand, manifest_out, cache_dir, host_os="windows", downloader=fake_warm_dl)

    def test_cleanup_deletes_only_strict_staging_keys_and_expired_orphans(self) -> None:
        good_key = f"engines/staging/{'a' * 64}/win.zip"
        old_key = f"engines/staging/{'b' * 64}/old.zip"
        fresh_key = f"engines/staging/{'c' * 64}/fresh.zip"
        prod_key = f"engines/blobs/{'d' * 64}/prod.zip"
        deleted_keys: list[str] = []

        def fake_aws(cmd: list[str], _env: dict[str, str], _timeout: float) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                return subprocess.CompletedProcess(
                    cmd, 0,
                    json.dumps({
                        "Contents": [
                            {"Key": old_key, "LastModified": "2026-12-20T00:00:00Z"},
                            {"Key": fresh_key, "LastModified": "2026-12-22T11:30:00Z"},
                            {"Key": prod_key, "LastModified": "2026-01-01T00:00:00Z"},
                        ]
                    }),
                    "",
                )
            if cmd[:3] == ["aws", "s3api", "delete-object"]:
                deleted_keys.append(cmd[cmd.index("--key") + 1])
                return subprocess.CompletedProcess(cmd, 0, "", "")
            raise AssertionError(f"unexpected cmd: {cmd}")

        with tempfile.TemporaryDirectory() as tmp:
            mf = Path(tmp) / "r2-staged-keys.json"
            mf.write_text(json.dumps({
                "items": [
                    {"key": good_key},
                    {"key": prod_key},
                    {"key": "engines/staging/../verified.json"},
                ]
            }), encoding="utf-8")
            count = r2_staging.cleanup_r2_staging(
                mf, bucket="inferyard-updates", endpoint_url="https://acct.r2.cloudflarestorage.com",
                max_age_hours=24, now=datetime(2026, 12, 22, 12, 0, tzinfo=UTC), aws_runner=fake_aws,
            )
            self.assertEqual(count, 2)
            self.assertEqual(sorted(deleted_keys), sorted([good_key, old_key]))
            self.assertNotIn(prod_key, deleted_keys)
            self.assertNotIn(fresh_key, deleted_keys)

    def test_stage_enforces_total_cap_before_download_and_deduplicates_shared_source(self) -> None:
        base = load_catalog(DEFAULT_MANIFEST_PATH)
        cand = load_catalog(DEFAULT_MANIFEST_PATH)
        downloaded: list[str] = []

        def fake_dl(url: str, dest: Path, _headers: dict[str, str], _timeout: float) -> None:
            downloaded.append(url)
            dest.write_bytes(b"x")

        def fake_aws(cmd: list[str], _env: dict[str, str], _timeout: float) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "head-object"]:
                return subprocess.CompletedProcess(cmd, 1, "", "NotFound")
            return subprocess.CompletedProcess(cmd, 0, "", "")

        # Set max_total_bytes below the combined size of windows + linux full sweep artifacts:
        # stage must skip oversized items BEFORE invoking downloader.
        with tempfile.TemporaryDirectory() as tmp:
            mf = Path(tmp) / "staged.json"
            r2_staging.stage_candidates_to_r2(
                base, cand,
                platform_prefixes=("windows/", "linux/"),
                changed_tracks=[],
                out_manifest=mf,
                bucket="inferyard-updates",
                endpoint_url="https://acct.r2.cloudflarestorage.com",
                tracks=("llama-cpp-upstream",),
                force_all=True,
                max_total_bytes=40 * 1024 * 1024,
                downloader=fake_dl,
                aws_runner=fake_aws,
            )
        # llama-cpp-upstream windows build is ~26.5 MB (fits), linux cuda is ~248 MB (exceeds 40 MB cap -> not downloaded).
        self.assertTrue(any("win" in u for u in downloaded))
        self.assertFalse(any("cuda" in u for u in downloaded))

    def test_stage_budget_guard_admits_large_ninfer_with_headroom_and_skips_when_tight(self) -> None:
        base = load_catalog(DEFAULT_MANIFEST_PATH)
        cand = load_catalog(DEFAULT_MANIFEST_PATH)
        small_bytes, big_bytes = b"small-llama-win", b"big-ninfer-7z"
        small_sha = hashlib.sha256(small_bytes).hexdigest()
        big_sha = hashlib.sha256(big_bytes).hexdigest()

        def _patch_rel(rel: ReleaseSpec) -> ReleaseSpec:
            if rel.track == "llama-cpp-upstream":
                builds = tuple(
                    replace(b, artifacts=(replace(b.artifacts[0], sha256=small_sha, filename="llama-new-win.zip", bytes=28 * 1024 * 1024),))
                    if b.platform.startswith("windows/") else b
                    for b in rel.builds
                )
                return replace(rel, version="b99999", builds=builds)
            if rel.track == "ninfer":
                builds = tuple(
                    replace(b, artifacts=(replace(b.artifacts[0], sha256=big_sha, filename="ninfer-new-rtx40.7z.001", bytes=1133 * 1024 * 1024),))
                    if b.id == "engine-ninfer-win-cuda-rtx40-x64" else b
                    for b in rel.builds
                )
                return replace(rel, version="2026-12-25.1", builds=builds)
            return rel

        cand = replace(
            cand,
            engines={
                fam: replace(fobj, releases=tuple(_patch_rel(r) for r in fobj.releases))
                for fam, fobj in cand.engines.items()
            },
        )

        def fake_aws(cmd: list[str], _env: dict[str, str], _timeout: float) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "head-object"]:
                return subprocess.CompletedProcess(cmd, 1, "", "NotFound")
            return subprocess.CompletedProcess(cmd, 0, "", "")

        def run_with_measurer(
            measurer: r2_staging.BudgetMeasurer,
        ) -> tuple[list[dict[str, JsonData]], list[str]]:
            downloaded: list[str] = []

            def fake_dl(url: str, dest: Path, _headers: dict[str, str], _timeout: float) -> None:
                del url
                downloaded.append(dest.name)
                dest.write_bytes(big_bytes if "ninfer" in dest.name else small_bytes)

            with tempfile.TemporaryDirectory() as tmp:
                items = r2_staging.stage_candidates_to_r2(
                    base, cand,
                    platform_prefixes=("windows/",),
                    changed_tracks=["llama-cpp-upstream", "ninfer"],
                    out_manifest=Path(tmp) / "staged.json",
                    bucket="inferyard-updates",
                    endpoint_url="https://acct.r2.cloudflarestorage.com",
                    max_file_bytes=r2_staging.DEFAULT_BUDGETED_FILE_MAX_BYTES,
                    max_total_bytes=r2_staging.DEFAULT_BUDGETED_TOTAL_MAX_BYTES,
                    account_id="acct123",
                    soft_limit_gb=7.5,
                    hard_limit_gb=9.0,
                    downloader=fake_dl,
                    aws_runner=fake_aws,
                    budget_measurer=measurer,
                )
            return items, downloaded

        # Plenty of headroom (3.4 GB / 7.5 GB): both small llama-cpp and 1.13 GB ninfer are staged (smaller first).
        items_ok, dl_ok = run_with_measurer(lambda *_a: (3_400_000_000, 7_500_000_000))
        self.assertEqual([it["filename"] for it in items_ok], ["llama-new-win.zip", "ninfer-new-rtx40.7z.001"])
        self.assertEqual(len(dl_ok), 2)

        # Tight headroom (7.0 GB / 7.5 GB): small llama-cpp fits, 1.13 GB ninfer skipped before downloading.
        items_tight, dl_tight = run_with_measurer(lambda *_a: (7_000_000_000, 7_500_000_000))
        self.assertEqual([it["filename"] for it in items_tight], ["llama-new-win.zip"])
        self.assertFalse(any("ninfer" in name for name in dl_tight))

        # Budget audit failure: fail-safe downgrade to legacy 260 MiB/file cap keeps small artifacts, skips 1.13 GB ninfer.
        def fail_measurer(
            _bucket: str, _ep: str, _acct: str | None, _soft: float, _hard: float
        ) -> tuple[int, int]:
            raise RuntimeError("API unavailable")

        items_fallback, dl_fallback = run_with_measurer(fail_measurer)
        self.assertEqual([it["filename"] for it in items_fallback], ["llama-new-win.zip"])
        self.assertFalse(any("ninfer" in name for name in dl_fallback))

        # Unaudited caller (no account_id and no budget_measurer) cannot bypass conservative 260 MiB / 512 MiB caps.
        unaudited_dl: list[str] = []

        def fake_unaudited_dl(url: str, dest: Path, _headers: dict[str, str], _timeout: float) -> None:
            del url
            unaudited_dl.append(dest.name)
            dest.write_bytes(big_bytes if "ninfer" in dest.name else small_bytes)

        with tempfile.TemporaryDirectory() as tmp:
            items_unaudited = r2_staging.stage_candidates_to_r2(
                base, cand,
                platform_prefixes=("windows/",),
                changed_tracks=["llama-cpp-upstream", "ninfer"],
                out_manifest=Path(tmp) / "staged.json",
                bucket="inferyard-updates",
                endpoint_url="https://acct.r2.cloudflarestorage.com",
                max_file_bytes=r2_staging.DEFAULT_BUDGETED_FILE_MAX_BYTES,
                max_total_bytes=r2_staging.DEFAULT_BUDGETED_TOTAL_MAX_BYTES,
                account_id=None,
                downloader=fake_unaudited_dl,
                aws_runner=fake_aws,
            )
        self.assertEqual([it["filename"] for it in items_unaudited], ["llama-new-win.zip"])
        self.assertFalse(any("ninfer" in name for name in unaudited_dl))

    def test_cleanup_extra_keys_deletes_valid_source_archive_only(self) -> None:
        src_key = f"engines/staging/{'e' * 64}/repo-source.tar.gz"
        deleted_keys: list[str] = []

        def fake_aws(cmd: list[str], _env: dict[str, str], _timeout: float) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
                return subprocess.CompletedProcess(cmd, 0, json.dumps({"Contents": []}), "")
            if cmd[:3] == ["aws", "s3api", "delete-object"]:
                deleted_keys.append(cmd[cmd.index("--key") + 1])
                return subprocess.CompletedProcess(cmd, 0, "", "")
            raise AssertionError(f"unexpected cmd: {cmd}")

        count = r2_staging.cleanup_r2_staging(
            None,
            bucket="inferyard-updates",
            endpoint_url="https://acct.r2.cloudflarestorage.com",
            extra_keys=[src_key, f"engines/blobs/{'f' * 64}/prod.zip", "engines/staging/../escape.tar.gz"],
            aws_runner=fake_aws,
        )
        self.assertEqual(count, 1)
        self.assertEqual(deleted_keys, [src_key])

    def test_default_download_enforces_wall_clock_deadline_on_trickle_stream(self) -> None:
        import http.server
        import threading
        import time
        from engine_gate import cache

        class TrickleHandler(http.server.BaseHTTPRequestHandler):
            def do_GET(self) -> None:
                if self.path == "/fast.bin":
                    payload = b"verified-fixed-length-body" * 100
                    self.send_response(200)
                    self.send_header("Content-Length", str(len(payload)))
                    self.end_headers()
                    self.wfile.write(payload)
                    return
                self.send_response(200)
                self.send_header("Content-Length", "10000")
                self.end_headers()
                for _ in range(50):
                    try:
                        self.wfile.write(b"a" * 200)
                        self.wfile.flush()
                    except OSError:
                        return
                    time.sleep(0.1)

            def log_message(self, _fmt: str, *_args: str | int) -> None:
                return

        srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), TrickleHandler)
        t = threading.Thread(target=srv.serve_forever, daemon=True)
        t.start()
        try:
            with tempfile.TemporaryDirectory() as tmp:
                fast_out = Path(tmp) / "fast.bin"
                cache._default_download(f"http://127.0.0.1:{srv.server_port}/fast.bin", fast_out, {}, 5.0)
                self.assertEqual(fast_out.read_bytes(), b"verified-fixed-length-body" * 100)
                started = time.monotonic()
                with self.assertRaises(TimeoutError):
                    cache._default_download(f"http://127.0.0.1:{srv.server_port}/slow.bin", Path(tmp) / "out.bin", {}, 0.4)
                elapsed = time.monotonic() - started
                self.assertLess(elapsed, 1.5)
        finally:
            srv.shutdown()
            srv.server_close()


if __name__ == "__main__":
    unittest.main()
