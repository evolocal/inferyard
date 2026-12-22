"""Unit tests for persistent artifact caching, pipelined parallelism, delta skipping, and pipeline.py."""

from __future__ import annotations

import hashlib
import json
import subprocess
import sys
import tempfile
import threading
import time
import unittest
import urllib.error
from dataclasses import replace
from datetime import UTC, datetime
from email.message import Message
from pathlib import Path
from unittest import mock

TOOLS_DIR = Path(__file__).resolve().parent
if str(TOOLS_DIR) not in sys.path:
    sys.path.insert(0, str(TOOLS_DIR))

from engine_gate import cache, contract, discover, engines, pipeline, runner
from engine_gate._util import DEFAULT_MANIFEST_PATH, isolated_env
from engine_gate.host import detect_host_capabilities
from engine_gate.manifest import load_catalog
from engine_gate.models import (
    EXIT_PASS,
    STATUS_PASS,
    STATUS_SKIPPED_UNCHANGED,
    Attestation,
    EngineRunResult,
    HostCapabilities,
    JsonData,
    StageOutcome,
    VerifiedCatalog,
    utc_now_iso,
)


class TestArtifactCacheAndEnv(unittest.TestCase):
    def test_artifact_cache_prefers_mirror_falls_back_to_upstream_and_recovers_corruption(self) -> None:
        payload = b"fake-wheel-bytes-123456"
        sha = hashlib.sha256(payload).hexdigest()
        seen_urls: list[str] = []

        def fake_download(url: str, dest: Path, _headers: dict[str, str], _timeout: float) -> None:
            seen_urls.append(url)
            if "updates.evolocal.ai" in url:
                raise urllib.error.HTTPError(url, 404, "Not Found", Message(), None)
            dest.write_bytes(payload)

        with tempfile.TemporaryDirectory() as tmp:
            cdir = Path(tmp)
            p1 = cache.ensure_cached_artifact(
                "https://github.com/example/pkg.whl",
                sha256=sha, filename="pkg.whl", cache_dir=cdir,
                mirror_base="https://updates.evolocal.ai", tier2_mirror=True,
                downloader=fake_download,
            )
            self.assertEqual(len(seen_urls), 2)
            self.assertIn("updates.evolocal.ai/engines/blobs/", seen_urls[0])
            self.assertEqual(p1.read_bytes(), payload)

            # Second call hits verified marker with zero downloads.
            p2 = cache.ensure_cached_artifact(
                "https://github.com/example/pkg.whl",
                sha256=sha, filename="pkg.whl", cache_dir=cdir,
                mirror_base="https://updates.evolocal.ai", tier2_mirror=True,
                downloader=fake_download,
            )
            self.assertEqual(p1, p2)
            self.assertEqual(len(seen_urls), 2)

            # Corrupt file + stale marker triggers clean re-download.
            p1.write_bytes(b"corrupted")
            p3 = cache.ensure_cached_artifact(
                "https://github.com/example/pkg.whl",
                sha256=sha, filename="pkg.whl", cache_dir=cdir,
                mirror_base="https://updates.evolocal.ai", tier2_mirror=False,
                downloader=fake_download,
            )
            self.assertEqual(p3.read_bytes(), payload)
            self.assertEqual(len(seen_urls), 3)

    def test_artifact_cache_rejects_traversal_and_isolated_env_sets_fast_uv_link_mode(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            with self.assertRaises(ValueError):
                cache.ensure_cached_artifact(
                    "https://example.invalid/x.whl",
                    sha256="a" * 64, filename="..", cache_dir=root,
                )
            env = isolated_env(root / "work", cache_dir=root / "cache")
            self.assertIn(env["UV_LINK_MODE"], {"clone", "hardlink"})
            self.assertTrue(env["PIP_CACHE_DIR"].endswith("pip-cache"))
            self.assertTrue(env["HF_HUB_CACHE"].endswith("hf-cache"))
            self.assertTrue(env["INFERYARD_ENGINE_ARCHIVE_CACHE_DIR"].endswith("artifacts"))

    def test_build_prepare_command_uses_cached_paths_only_for_supported_families(self) -> None:
        cat = load_catalog(DEFAULT_MANIFEST_PATH)
        host = detect_host_capabilities(os_override="darwin", arch_override="arm64", check_lock=False)
        plans, _ = engines.plan_track_runs(cat, host, tracks=("llama-cpp-upstream", "omlx", "polystrata"))
        by_track = {p.track: p for p in plans}
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            omlx_url = by_track["omlx"].build.artifacts[0].url
            local_whl = root / "omlx.whl"
            cmd_omlx = engines.build_prepare_command(
                cat, by_track["omlx"], inferyard_bin=Path("/bin/iy"),
                engine_dir=root / "e", data_dir=root / "d",
                cached_artifacts={omlx_url: local_whl},
            )
            self.assertIn(str(local_whl), cmd_omlx)

            llama_url = by_track["llama-cpp-upstream"].build.artifacts[0].url
            cmd_llama = engines.build_prepare_command(
                cat, by_track["llama-cpp-upstream"], inferyard_bin=Path("/bin/iy"),
                engine_dir=root / "e", data_dir=root / "d",
                cached_artifacts={llama_url: root / "llama.tar.gz"},
            )
            self.assertIn(llama_url, cmd_llama)


class TestPipelinedParallelAndDeltaSkip(unittest.TestCase):
    def test_changed_only_skips_unchanged_tracks_and_keeps_modified_tracks(self) -> None:
        base = load_catalog(DEFAULT_MANIFEST_PATH)
        omlx_eng = base.engines["omlx"]
        cand_rel = replace(omlx_eng.releases[0], version="9.9.9", id="omlx-9.9.9")
        cand = replace(base, engines={**base.engines, "omlx": replace(omlx_eng, releases=(cand_rel,))})
        host = detect_host_capabilities(os_override="darwin", arch_override="arm64", check_lock=False)
        plans, _ = engines.plan_track_runs(cand, host, tracks=("omlx", "mlx-lm"))
        runnable, unchanged = runner.filter_unchanged_plans(base, cand, plans)
        self.assertEqual([p.track for p in runnable], ["omlx"])
        self.assertEqual([(u.track, u.status) for u in unchanged], [("mlx-lm", STATUS_SKIPPED_UNCHANGED)])

    def test_pipelined_execution_overlaps_prepare_and_serializes_gpu_lock(self) -> None:
        cat = load_catalog(DEFAULT_MANIFEST_PATH)
        host = detect_host_capabilities(os_override="darwin", arch_override="arm64", check_lock=False)
        plans, _ = engines.plan_track_runs(cat, host, tracks=("omlx", "mlx-lm", "llama-cpp-upstream"))

        prep_active = 0
        max_prep_parallel = 0
        gpu_active = 0
        max_gpu_parallel = 0
        state_lock = threading.Lock()
        barrier = threading.Barrier(len(plans), timeout=5.0)

        def fake_contract(
            _cat: VerifiedCatalog, plan: engines.EnginePlan, _host: HostCapabilities, opts: contract.ContractOptions
        ) -> EngineRunResult:
            nonlocal prep_active, max_prep_parallel, gpu_active, max_gpu_parallel
            with state_lock:
                prep_active += 1
                max_prep_parallel = max(max_prep_parallel, prep_active)
            barrier.wait()
            time.sleep(0.02)
            with state_lock:
                prep_active -= 1

            assert opts.gpu_lock is not None
            with opts.gpu_lock:
                with state_lock:
                    gpu_active += 1
                    max_gpu_parallel = max(max_gpu_parallel, gpu_active)
                time.sleep(0.02)
                with state_lock:
                    gpu_active -= 1
            att = Attestation(
                track=plan.track, family=plan.family, version=plan.version, target=plan.target,
                status=STATUS_PASS, os="darwin", arch="arm64", gpu="Metal", model="m",
                artifact_sha256="a" * 64, tok_per_sec=100.0, elapsed_s=0.1,
                tested_at=utc_now_iso(), runner="local-darwin-arm64",
                stages={"prepare": STATUS_PASS, "start_health": STATUS_PASS, "inference": STATUS_PASS, "mini_benchmark": STATUS_PASS, "teardown": STATUS_PASS},
            )
            return EngineRunResult(plan.track, plan.family, plan.version, plan.target, STATUS_PASS, EXIT_PASS, "", att, (StageOutcome("prepare", STATUS_PASS, 0.02),))

        with tempfile.TemporaryDirectory() as tmp, mock.patch.object(runner, "run_engine_contract", side_effect=fake_contract):
            opts = contract.ContractOptions(inferyard_bin=Path("/bin/true"), cache_dir=Path(tmp))
            results = runner.execute_plans_pipelined(cat, plans, host, opts, prepare_workers=3, keep_going=True, attestation_dir=Path(tmp) / "att")

        self.assertEqual(max_prep_parallel, len(plans))
        self.assertEqual(max_gpu_parallel, 1)
        self.assertEqual([r.track for r in results], [p.track for p in plans])


class TestPipelineOrchestrator(unittest.TestCase):
    def test_discover_plan_noop_delta_weekly_and_offline_runner_fallback(self) -> None:
        cat = load_catalog(DEFAULT_MANIFEST_PATH)
        tuesday = datetime(2026, 12, 22, 17, 0, tzinfo=UTC)  # isoweekday == 2
        saturday = datetime(2026, 12, 26, 17, 0, tzinfo=UTC)  # isoweekday == 6 (Sun 01:00 BJT)

        # 1) No changes on weekday => noop (0 runners).
        noop = pipeline.plan_daily_dispatch(cat, [], [], now=tuesday, env={})
        self.assertFalse(noop.should_run)
        self.assertEqual(noop.run_mode, "noop")
        self.assertFalse(noop.run_macos or noop.run_linux or noop.run_windows)

        # 2) Delta on omlx only (darwin/arm64) with macOS runner online => ONLY macOS runs.
        def fake_runners(_repo: str, _token: str) -> list[dict[str, JsonData]]:
            return [
                {"status": "online", "labels": [{"name": "self-hosted"}, {"name": "macOS"}, {"name": "ARM64"}]},
                {"status": "offline", "labels": [{"name": "self-hosted"}, {"name": "Linux"}, {"name": "X64"}]},
                {"status": "offline", "labels": [{"name": "self-hosted"}, {"name": "Windows"}, {"name": "X64"}]},
            ]

        delta_mac = pipeline.plan_daily_dispatch(
            cat, ["omlx"], ["darwin/arm64"], now=tuesday, repo="evolocal/inferyard",
            runner_token="tok", runners_fetcher=fake_runners,
        )
        self.assertTrue(delta_mac.should_run)
        self.assertEqual(delta_mac.run_mode, "delta")
        self.assertTrue(delta_mac.run_macos)
        self.assertFalse(delta_mac.run_linux)
        self.assertFalse(delta_mac.run_windows)

        # 3) Weekly sweep with Linux/Windows offline => macOS self-hosted + ubuntu-24.04 CPU fallback, Windows skipped.
        weekly = pipeline.plan_daily_dispatch(
            cat, [], [], now=saturday, repo="evolocal/inferyard",
            runner_token="tok", runners_fetcher=fake_runners,
        )
        self.assertTrue(weekly.should_run and weekly.is_weekly_sweep)
        self.assertEqual(weekly.run_mode, "full")
        self.assertTrue(weekly.run_macos)
        self.assertTrue(weekly.run_linux)
        self.assertEqual(weekly.linux_runner, "ubuntu-24.04")
        self.assertFalse(weekly.run_windows)

    def test_parallel_discover_preserves_order_and_collects_changed_targets(self) -> None:
        cat = load_catalog(DEFAULT_MANIFEST_PATH)
        cand, diffs = discover.discover_candidates(
            cat, tracks=("llama-cpp-prism-win",), workers=4,
            fetch_json=lambda _u, _h: [],
            hash_downloader=lambda _u, _h: ("0" * 64, 1),
        )
        self.assertEqual(len(diffs), 1)
        self.assertEqual(diffs[0].reason, "pinned_manual")
        self.assertEqual(discover.collect_changed_targets(cand, diffs), [])

    def test_upsert_promotion_pr_updates_existing_pr_instead_of_creating_duplicate(self) -> None:
        cmds: list[list[str]] = []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            cmds.append(cmd)
            if cmd[:3] == ["git", "diff", "--cached"]:
                return subprocess.CompletedProcess(cmd, 1, "", "")
            if cmd[:3] == ["gh", "pr", "list"]:
                return subprocess.CompletedProcess(cmd, 0, json.dumps([{"number": 888, "url": "https://github.com/evolocal/inferyard/pull/888"}]), "")
            return subprocess.CompletedProcess(cmd, 0, "ok\n", "")

        out = pipeline.upsert_promotion_pr(
            Path("engines/verified.json"), Path("/tmp/pr.md"),
            promoted_summary="omlx 0.8.9", repo="evolocal/inferyard", runner=fake_runner,
        )
        self.assertIn("updated PR #888", out)
        self.assertTrue(any(c[:3] == ["gh", "pr", "edit"] for c in cmds))
        self.assertFalse(any(c[:3] == ["gh", "pr", "create"] for c in cmds))

    def test_finalize_exit_code_0_for_clean_and_2_for_auto_heal(self) -> None:
        cat = load_catalog(DEFAULT_MANIFEST_PATH)
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            cand_path = root / "candidate.json"
            cand_path.write_text(json.dumps(cat.to_dict(), indent=2), encoding="utf-8")
            rc_clean = pipeline.main([
                "finalize", "--base", str(DEFAULT_MANIFEST_PATH), "--candidate", str(cand_path),
                "--out-dir", str(root / "out-clean"), "--dry-run",
            ])
            self.assertEqual(rc_clean, EXIT_PASS)

            # Inject an AUTO_HEAL diagnosis for a baseline regression on omlx -> must return exit 2.
            omlx_rel = cat.find_track("omlx")
            assert omlx_rel is not None
            diag_dir = root / "diag"
            diag_dir.mkdir()
            (diag_dir / "diagnosis.json").write_text(json.dumps({
                "track": "omlx", "family": "omlx", "version": omlx_rel.version,
                "target": "darwin/arm64", "failed_stage": "start_health",
                "failure_class": "ADAPTER_BREAKAGE", "recommended_action": "AUTO_HEAL",
                "reason": "start_health: unknown flag --headless", "captured_at": utc_now_iso(),
                "suspect_files": ["tools/engine_gate/engines.py"], "repro_command": "repro",
            }), encoding="utf-8")
            rc_heal = pipeline.main([
                "finalize", "--base", str(DEFAULT_MANIFEST_PATH), "--candidate", str(cand_path),
                "--diagnostics", str(diag_dir), "--out-dir", str(root / "out-heal"), "--dry-run",
            ])
            self.assertEqual(rc_heal, pipeline.EXIT_AUTO_HEAL)
            summary = json.loads((root / "out-heal" / "finalize-summary.json").read_text(encoding="utf-8"))
            self.assertEqual(summary["auto_heal_count"], 1)

    def test_public_downloads_and_child_env_strip_github_token_and_retry_pass_drops_stale_diag(self) -> None:
        from engine_gate.healer import build_heal_plan

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            with mock.patch.dict("os.environ", {"GITHUB_TOKEN": "secret-placeholder"}):
                self.assertNotIn("GITHUB_TOKEN", isolated_env(root / "work", cache_dir=root / "cache"))
            cleaned = cache._public_download_headers({"Authorization": "Bearer secret", "Accept": "*/*"})
            self.assertNotIn("Authorization", cleaned)
            self.assertEqual(cleaned["Accept"], "*/*")

            # Passing attestation for linux/amd64:cpu ignores stale diagnosis for that exact target,
            # while preserving a real failure on sibling target linux/amd64:cuda.
            cat = load_catalog(DEFAULT_MANIFEST_PATH)
            rel = cat.find_track("llama-cpp-upstream")
            assert rel is not None
            att_dir, diag_dir = root / "att", root / "diag"
            att_dir.mkdir()
            (att_dir / "cpu.json").write_text(json.dumps(Attestation(
                track=rel.track, family=rel.family, version=rel.version, target="linux/amd64:cpu",
                status=STATUS_PASS, os="linux", arch="amd64", gpu="CPU", model="m",
                artifact_sha256="a" * 64, tok_per_sec=100.0, elapsed_s=1.0, tested_at=utc_now_iso(),
                runner="gha", stages={"prepare": STATUS_PASS, "start_health": STATUS_PASS, "inference": STATUS_PASS, "mini_benchmark": STATUS_PASS, "teardown": STATUS_PASS},
            ).to_file_dict()), encoding="utf-8")
            for slug, tgt in (("cpu", "linux/amd64:cpu"), ("cuda", "linux/amd64:cuda")):
                p = diag_dir / slug / "diagnosis.json"
                p.parent.mkdir(parents=True)
                p.write_text(json.dumps({
                    "track": rel.track, "family": rel.family, "version": rel.version, "target": tgt,
                    "failed_stage": "inference", "failure_class": "upstream_engine_crash",
                    "recommended_action": "BLOCK_AND_REPORT", "reason": f"Segmentation fault on {tgt}",
                    "captured_at": utc_now_iso(), "suspect_files": [], "repro_command": "",
                }), encoding="utf-8")
            plan = build_heal_plan(cat, cat, attestation_paths=[att_dir], diagnostic_paths=[diag_dir])
            self.assertEqual(len(plan.block_and_report), 1)
            self.assertEqual([d.target for d in plan.block_and_report[0].diagnoses], ["linux/amd64:cuda"])

    def test_prefetch_platform_artifacts_bounds_size_skips_unchanged_and_tolerates_single_error(self) -> None:
        base = load_catalog(DEFAULT_MANIFEST_PATH)
        cand = load_catalog(DEFAULT_MANIFEST_PATH)
        # Mutate llama-cpp-upstream Windows build (small ~26MB) and ninfer (huge ~1.1GB) in candidate.
        win_payload = b"windows-llama-new-zip-bytes"
        win_sha = hashlib.sha256(win_payload).hexdigest()
        up_rel = cand.find_track("llama-cpp-upstream")
        assert up_rel is not None
        new_builds = []
        for b in up_rel.builds:
            if b.platform.startswith("windows/"):
                art0 = replace(b.artifacts[0], sha256=win_sha, filename="llama-new-win-x64.zip", bytes=len(win_payload))
                new_builds.append(replace(b, artifacts=(art0,)))
            else:
                new_builds.append(b)
        cand_releases = [
            replace(r, version="b99999", builds=tuple(new_builds)) if r.track == "llama-cpp-upstream" else r
            for r in cand.engines["llama-cpp"].releases
        ]
        cand = replace(cand, engines={**cand.engines, "llama-cpp": replace(cand.engines["llama-cpp"], releases=tuple(cand_releases))})

        seen_urls: list[str] = []

        def fake_download(url: str, dest: Path, _headers: dict[str, str], _timeout: float) -> None:
            seen_urls.append(url)
            if "updates.evolocal.ai" in url:
                raise urllib.error.HTTPError(url, 404, "Not Found", Message(), None)
            dest.write_bytes(win_payload)

        with tempfile.TemporaryDirectory() as tmp:
            out_dir = Path(tmp) / "prefetch"
            # Delta mode with llama-cpp-upstream + ninfer changed: only bounded llama-cpp-upstream Windows zip is fetched.
            fetched = cache.prefetch_platform_artifacts(
                base, cand, platform_prefix="windows/", out_dir=out_dir,
                changed_tracks=["llama-cpp-upstream", "ninfer"],
                max_bytes=260 * 1024 * 1024, downloader=fake_download,
            )
            self.assertEqual(len(fetched), 1)
            self.assertEqual(fetched[0].name, "llama-new-win-x64.zip")
            self.assertEqual(fetched[0].parent.name, win_sha)
            # No-change track skips download completely.
            empty = cache.prefetch_platform_artifacts(
                base, base, platform_prefix="windows/", out_dir=Path(tmp) / "empty",
                changed_tracks=["llama-cpp-upstream"], downloader=fake_download,
            )
            self.assertEqual(empty, [])

            # Single download error is logged and skipped without raising.
            def failing_download(_url: str, _dest: Path, _headers: dict[str, str], _timeout: float) -> None:
                raise urllib.error.URLError("simulated upstream outage")

            degraded = cache.prefetch_platform_artifacts(
                base, cand, platform_prefix="windows/", out_dir=Path(tmp) / "degraded",
                changed_tracks=["llama-cpp-upstream"], downloader=failing_download,
            )
            self.assertEqual(degraded, [])

    def test_import_prefetched_artifacts_verifies_sha_and_rejects_corruption_and_symlinks(self) -> None:
        good_bytes = b"verified-windows-engine-archive"
        good_sha = hashlib.sha256(good_bytes).hexdigest()
        bad_sha = "b" * 64
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            src_dir, cache_dir = root / "src", root / "cache"
            good_src = src_dir / "artifacts" / good_sha / "engine.zip"
            good_src.parent.mkdir(parents=True)
            good_src.write_bytes(good_bytes)
            bad_src = src_dir / "artifacts" / bad_sha / "corrupt.zip"
            bad_src.parent.mkdir(parents=True)
            bad_src.write_bytes(b"tampered-bytes")
            sym_target = root / "outside.txt"
            sym_target.write_bytes(good_bytes)
            sym_sha = "c" * 64
            sym_dir = src_dir / "artifacts" / sym_sha
            sym_dir.mkdir(parents=True)
            (sym_dir / "link.zip").symlink_to(sym_target)

            imported = cache.import_prefetched_artifacts(src_dir, cache_dir)
            self.assertEqual(imported, 1)
            dest = cache_dir / "artifacts" / good_sha / "engine.zip"
            self.assertTrue(dest.is_file())
            self.assertEqual(dest.read_bytes(), good_bytes)
            self.assertFalse((cache_dir / "artifacts" / bad_sha / "corrupt.zip").exists())
            self.assertFalse((cache_dir / "artifacts" / sym_sha / "link.zip").exists())
            # Second import hits verified marker cleanly.
            self.assertEqual(cache.import_prefetched_artifacts(src_dir, cache_dir), 1)

    def test_run_host_imports_prefetch_and_forwards_prepare_timeout(self) -> None:
        payload = b"prefetched-binary-zip"
        sha = hashlib.sha256(payload).hexdigest()
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            cand = root / "candidate.json"
            cand.write_text("{}", encoding="utf-8")
            prefetch_dir, cache_dir = root / "win-prefetch", root / "cache"
            art = prefetch_dir / "artifacts" / sha / "llama.zip"
            art.parent.mkdir(parents=True)
            art.write_bytes(payload)

            seen_argv: list[str] = []

            def fake_runner(argv: list[str]) -> int:
                seen_argv.extend(argv)
                return EXIT_PASS

            with mock.patch.object(pipeline, "runner_main", side_effect=fake_runner):
                rc = pipeline.main([
                    "run-host", "--base", str(DEFAULT_MANIFEST_PATH), "--candidate", str(cand),
                    "--out-dir", str(root / "out"), "--cache-dir", str(cache_dir),
                    "--prefetch-dir", str(prefetch_dir), "--prepare-timeout", "300",
                ])
            self.assertEqual(rc, EXIT_PASS)
            self.assertTrue((cache_dir / "artifacts" / sha / "llama.zip").is_file())
            self.assertIn("--prepare-timeout", seen_argv)
            self.assertEqual(seen_argv[seen_argv.index("--prepare-timeout") + 1], "300.0")

    def test_discover_writes_has_windows_prefetch_output_only_when_windows_runs(self) -> None:
        cat = load_catalog(DEFAULT_MANIFEST_PATH)
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            gh_out = root / "gh_out.txt"
            prefetch_dir = root / "win-prefetch"
            fake_plan = pipeline.DispatchPlan(
                True, "delta", False, ("llama-cpp-upstream",), ("darwin/arm64", "windows/amd64:cpu"),
                True, False, True, list(pipeline.MACOS_SELF_HOSTED_LABELS), "ubuntu-24.04",
                list(pipeline.WINDOWS_SELF_HOSTED_LABELS), ("test",),
            )
            fake_diff = discover.TrackCandidateDiff(
                track="llama-cpp-upstream", family="llama-cpp", changed=True,
                old_version="b1", new_version="b2", reason="updated",
            )
            with (
                mock.patch.object(pipeline, "discover_candidates", return_value=(cat, [fake_diff])),
                mock.patch.object(pipeline, "plan_daily_dispatch", return_value=fake_plan),
                mock.patch.object(pipeline, "prefetch_platform_artifacts", return_value=[prefetch_dir / "a.zip"]) as pf_mock,
            ):
                rc = pipeline.main([
                    "discover", "--base", str(DEFAULT_MANIFEST_PATH), "--out-dir", str(root / "plan"),
                    "--prefetch-windows-dir", str(prefetch_dir), "--github-output", str(gh_out),
                ])
            self.assertEqual(rc, EXIT_PASS)
            pf_mock.assert_called_once()
            self.assertIn("has_windows_prefetch=true", gh_out.read_text(encoding="utf-8"))

            gh_out_off = root / "gh_out_off.txt"
            off_plan = replace(fake_plan, run_windows=False)
            with (
                mock.patch.object(pipeline, "discover_candidates", return_value=(cat, [fake_diff])),
                mock.patch.object(pipeline, "plan_daily_dispatch", return_value=off_plan),
                mock.patch.object(pipeline, "prefetch_platform_artifacts") as pf_off,
            ):
                rc2 = pipeline.main([
                    "discover", "--base", str(DEFAULT_MANIFEST_PATH), "--out-dir", str(root / "plan2"),
                    "--prefetch-windows-dir", str(prefetch_dir), "--github-output", str(gh_out_off),
                ])
            self.assertEqual(rc2, EXIT_PASS)
            pf_off.assert_not_called()
            self.assertIn("has_windows_prefetch=false", gh_out_off.read_text(encoding="utf-8"))

    def test_artifact_cache_and_prefetch_enforce_shared_deadline_budget(self) -> None:
        clock = [1000.0]
        waits: list[float] = []

        def fake_dl(_url: str, _dest: Path, _headers: dict[str, str], timeout_s: float) -> None:
            waits.append(timeout_s)
            clock[0] += timeout_s
            raise TimeoutError("timed out")

        def advance(secs: float) -> None:
            clock[0] += secs

        with tempfile.TemporaryDirectory() as tmp, mock.patch.object(time, "monotonic", lambda: clock[0]), mock.patch.object(time, "sleep", advance):
            with self.assertRaises(RuntimeError):
                cache.ensure_cached_artifact(
                    "https://example.invalid/a.zip", sha256="a" * 64, filename="a.zip",
                    cache_dir=Path(tmp), timeout_s=300.0, deadline=clock[0] + 100.0, downloader=fake_dl,
                )
        self.assertEqual(waits, [100.0])
        self.assertLessEqual(clock[0] - 1000.0, 100.0)


if __name__ == "__main__":
    unittest.main()
