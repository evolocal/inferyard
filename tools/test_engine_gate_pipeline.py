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


if __name__ == "__main__":
    unittest.main()
