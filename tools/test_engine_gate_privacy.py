"""Regression tests for engine_gate build title updates and strict public runner sanitization."""

from __future__ import annotations

import os
import sys
import unittest
from dataclasses import replace
from datetime import UTC, datetime
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))

from engine_gate._util import DEFAULT_MANIFEST_PATH
from engine_gate.discover_sources import discover_github_release
from engine_gate.host import detect_host_capabilities, sanitize_public_runner_name
from engine_gate.manifest import load_catalog
from engine_gate.models import REQUIRED_STAGES, STATUS_PASS, Attestation, JsonData, VerificationSpec
from engine_gate.promote import evaluate_promotion, render_pr_body

_SHA_A = "a" * 64


class TestBuildTitleAndRunnerPrivacy(unittest.TestCase):
    def test_discover_github_release_updates_build_titles_to_new_version(self) -> None:
        cat = load_catalog(DEFAULT_MANIFEST_PATH)
        rel = cat.get_track("llama-cpp-upstream")
        new_tag = "b19999"

        def fake_fetch(_url: str, _headers: dict[str, str]) -> JsonData:
            return [{
                "tag_name": new_tag, "draft": False, "prerelease": False,
                "assets": [
                    {"name": f"llama-{new_tag}-bin-macos-arm64.tar.gz", "browser_download_url": "https://example.com/a.tar.gz", "size": 100, "digest": f"sha256:{_SHA_A}"},
                    {"name": f"llama-{new_tag}-bin-ubuntu-x64.tar.gz", "browser_download_url": "https://example.com/b.tar.gz", "size": 101, "digest": f"sha256:{_SHA_A}"},
                    {"name": f"llama-{new_tag}-bin-ubuntu-cuda-12.8-x64.tar.gz", "browser_download_url": "https://example.com/c.tar.gz", "size": 102, "digest": f"sha256:{_SHA_A}"},
                    {"name": f"llama-{new_tag}-bin-ubuntu-arm64.tar.gz", "browser_download_url": "https://example.com/d.tar.gz", "size": 103, "digest": f"sha256:{_SHA_A}"},
                    {"name": f"llama-{new_tag}-bin-win-cpu-x64.zip", "browser_download_url": "https://example.com/e.zip", "size": 104, "digest": f"sha256:{_SHA_A}"},
                ],
            }]

        updated, diff = discover_github_release(rel, fetch_json=fake_fetch, hash_downloader=lambda _u, _h: (_SHA_A, 100), no_download_hash=False)
        self.assertTrue(diff.changed)
        for build in updated.builds:
            self.assertNotIn(rel.version, build.title)
            self.assertIn(new_tag, build.title)

    def test_public_runner_sanitization_rejects_private_prefix_hostnames(self) -> None:
        self.assertEqual(sanitize_public_runner_name("gha-12345678", os_name="linux", arch="amd64"), "gha-12345678")
        self.assertEqual(sanitize_public_runner_name("987654321", os_name="linux", arch="amd64"), "987654321")
        self.assertEqual(sanitize_public_runner_name("local-darwin-arm64", os_name="darwin", arch="arm64"), "local-darwin-arm64")

        for leaked in ("ci-mac-01.local", "gha-private-box", "local-office-mac", "test-laptop.lan", "github-corp-node"):
            self.assertEqual(sanitize_public_runner_name(leaked, os_name="darwin", arch="arm64"), "local-darwin-arm64")

        with patch.dict(os.environ, {"INFERYARD_GATE_RUNNER": "ci-mac-01.local"}, clear=False):
            host = detect_host_capabilities(os_override="darwin", arch_override="arm64", check_lock=False)
            self.assertEqual(host.runner_name, "local-darwin-arm64")

        base_cat = load_catalog(DEFAULT_MANIFEST_PATH)
        now = datetime(2026, 12, 22, 15, 0, 0, tzinfo=UTC)
        now_iso = "2026-12-22T15:00:00Z"
        omlx_base = base_cat.get_track("omlx")
        omlx_cand = replace(
            omlx_base, id="omlx-0.9.9", version="0.9.9", revision="0.9.9",
            verification=VerificationSpec("pending", now_iso, ("darwin/arm64",), (), ()),
            builds=(replace(omlx_base.builds[0], artifacts=(replace(omlx_base.builds[0].artifacts[0], version="0.9.9", sha256=_SHA_A),)),),
        )
        cand_cat = replace(base_cat, engines={**base_cat.engines, "omlx": replace(base_cat.engines["omlx"], releases=(omlx_cand,))})
        att = Attestation(
            target="darwin/arm64", status=STATUS_PASS, tested_at=now_iso, runner="ci-mac-01.local",
            stages={s: STATUS_PASS for s in REQUIRED_STAGES}, track="omlx", family="omlx",
            version="0.9.9", os="darwin", arch="arm64", gpu="Metal", model="fixture", artifact_sha256=_SHA_A,
        )
        report = evaluate_promotion(base_cat, cand_cat, [att], now=now)
        self.assertEqual(report.promoted[0].attestations[0].runner, "local-darwin-arm64")
        self.assertNotIn("ci-mac-01.local", render_pr_body(report))

    def test_blocked_issue_body_includes_diagnosis_root_cause_and_dedups_private_tmp(self) -> None:
        import subprocess
        from engine_gate.diagnose import ACTION_BLOCK_AND_REPORT, CLASS_UPSTREAM_CRASH, FailureDiagnosis
        from engine_gate.healer import HealTask, report_blocked_issues

        captured: list[str] = []

        def fake_runner(cmd: list[str]) -> subprocess.CompletedProcess[str]:
            if cmd[:3] == ["gh", "issue", "list"]:
                return subprocess.CompletedProcess(cmd, 0, "[]", "")
            captured.append(cmd[cmd.index("--body") + 1])
            return subprocess.CompletedProcess(cmd, 0, "https://github.com/evolocal/inferyard/issues/999\n", "")

        diag = FailureDiagnosis(
            track="strata", family="strata", version="v0.2.37", target="linux/amd64:cuda",
            failed_stage="prepare", failure_class=CLASS_UPSTREAM_CRASH, recommended_action=ACTION_BLOCK_AND_REPORT,
            reason="prepare: Strata preparation failed: unsafe_archive_entry", captured_at="2026-12-22T15:00:00Z",
            suspect_files=("internal/provisioning/archive.go",),
            repro_command="mise exec -- python tools/engine_gate/runner.py --manifest /private/tmp/c.json --track strata",
        )
        task = HealTask(
            track="strata", family="strata", old_version="v0.2.26", candidate_version="v0.2.37",
            action=ACTION_BLOCK_AND_REPORT, reasons=("linux/amd64:cuda: required stage 'prepare' is 'FAIL'",),
            diagnoses=(diag,), suspect_files=(),
            repro_commands=(
                "mise exec -- python tools/engine_gate/runner.py --manifest /private/tmp/c.json --track strata",
                "mise exec -- python tools/engine_gate/runner.py --manifest /tmp/c.json --track strata",
            ),
            fingerprint="deadbeef1234",
        )
        report_blocked_issues([task], dry_run=False, runner=fake_runner)
        self.assertEqual(len(captured), 1)
        self.assertIn("### Diagnosis", captured[0])
        self.assertIn("unsafe_archive_entry", captured[0])
        self.assertEqual(captured[0].count("```bash"), 1)

    def test_extract_chat_metrics_falls_back_to_reasoning_content_and_discovers_family_cache_gguf(self) -> None:
        import tempfile
        from engine_gate import contract_stages, engines

        txt, tps = contract_stages.extract_chat_metrics(
            {
                "choices": [{"message": {"role": "assistant", "content": "", "reasoning_content": "OK"}}],
                "timings": {"predicted_per_second": 303.0},
            },
            0.1,
        )
        self.assertEqual((txt, tps), ("OK", 303.0))

        cat = load_catalog(DEFAULT_MANIFEST_PATH)
        host = detect_host_capabilities(os_override="darwin", arch_override="arm64", check_lock=False)
        plan = engines.plan_track_runs(cat, host, tracks=("polystrata",))[0][0]
        with tempfile.TemporaryDirectory() as tmp:
            cache = Path(tmp)
            strata_dir = cache / "strata"
            strata_dir.mkdir(parents=True)
            (strata_dir / "strata-qwen4.json").write_text("{}", encoding="utf-8")
            fetched: list[Path] = []

            def _fake_ensure(
                url: str,
                dest: Path,
                *,
                timeout_s: float = 300.0,
                expected_sha256: str = "",
                fallback_urls: tuple[str, ...] = (),
            ) -> Path:
                del url, timeout_s, expected_sha256, fallback_urls
                fetched.append(dest)
                dest.parent.mkdir(parents=True, exist_ok=True)
                dest.write_bytes(b"FAKE")
                return dest

            with patch.object(engines, "ensure_cached_file", side_effect=_fake_ensure):
                auto_got = engines.resolve_model_fixture(plan, cache_dir=cache, inferyard_bin=Path("/bin/true"), env={})
            self.assertEqual(auto_got.name, engines.POLYSTRATA_MODEL_FILENAME)
            self.assertNotEqual(auto_got.parent, strata_dir)
            self.assertTrue((auto_got.parent / "tokenizer" / "vocab.json").is_file())
            self.assertGreaterEqual(len(fetched), 2)
            shared = cache / "strata-shared.json"
            shared.write_text("{}", encoding="utf-8")
            self.assertEqual(engines.resolve_model_fixture(plan, cache_dir=cache, inferyard_bin=Path("/bin/true"), env={}), shared)
            poly_dir = cache / "polystrata"
            poly_dir.mkdir(parents=True, exist_ok=True)
            model = poly_dir / "LFM2-8B-A1B.gguf"
            model.write_bytes(b"GGUF")
            got = engines.resolve_model_fixture(plan, cache_dir=cache, inferyard_bin=Path("/bin/true"), env={})
            self.assertEqual(got, model)

    def test_discover_github_release_updates_source_label(self) -> None:
        from engine_gate.discover_sources import discover_github_release

        cat = load_catalog(DEFAULT_MANIFEST_PATH)
        rel = next(r for r in cat.engines["polystrata"].releases if r.track == "polystrata")
        new_tag = "v0.2.20-poly.99"
        sha = "a" * 64
        assets = [
            {"name": "strata-poly-macos-arm64-deadbeef.tar.gz", "browser_download_url": "https://example.invalid/m.tar.gz", "digest": f"sha256:{sha}", "size": 100},
            {"name": "strata-poly-linux-x64-cuda13-deadbeef.tar.gz", "browser_download_url": "https://example.invalid/l.tar.gz", "digest": f"sha256:{sha}", "size": 200},
            {"name": "strata-poly-windows-x64-deadbeef.zip", "browser_download_url": "https://example.invalid/w.zip", "digest": f"sha256:{sha}", "size": 300},
        ]
        updated, diff = discover_github_release(
            rel,
            fetch_json=lambda _u, _h: [{"tag_name": new_tag, "draft": False, "prerelease": False, "assets": assets}],
            hash_downloader=lambda _u, _h: (sha, 400),
            no_download_hash=False,
        )
        self.assertTrue(diff.changed)
        self.assertIsNotNone(updated.source)
        assert updated.source is not None
        self.assertEqual(updated.source.label, f"PolyStrata {new_tag}")

    def test_timeout_expired_redacts_double_backslash_windows_username_and_run_cli_strips_temp_paths(self) -> None:
        import subprocess
        from engine_gate import contract_stages
        from engine_gate.diagnose import ACTION_RETRY_TRANSIENT, CLASS_INFRA_TRANSIENT, classify_failure, redact_text

        raw_timeout = str(subprocess.TimeoutExpired(
            [r"C:\Users\ExampleReviewer\AppData\Local\Temp\inferyard-gate-cli-pprvf4_d\bin\inferyard.exe", "engine", "prepare-strata"],
            300,
        ))
        redacted_once = redact_text(raw_timeout)
        redacted_twice = redact_text(redacted_once)
        self.assertNotIn("ExampleReviewer", redacted_once)
        self.assertNotIn("ExampleReviewer", redacted_twice)
        self.assertNotIn("pprvf4_d", redacted_once)
        self.assertEqual(redacted_once, redacted_twice)

        cmd = [
            r"C:\Users\SecretOwner\AppData\Local\Temp\inferyard-gate-cli-abc12345\bin\inferyard.exe",
            "engine", "prepare-strata", "--out", r"C:\Users\SecretOwner\AppData\Local\Temp\inferyard-gate-strata-xyz98765\engine",
        ]
        with patch.object(
            contract_stages.subprocess, "run",
            side_effect=subprocess.TimeoutExpired(cmd, 300.0),
        ):
            with self.assertRaises(TimeoutError) as ctx:
                contract_stages.run_cli(cmd, env={}, timeout_s=300.0)
        msg = str(ctx.exception)
        self.assertNotIn("SecretOwner", msg)
        self.assertNotIn("abc12345", msg)
        self.assertIn("inferyard.exe engine prepare-strata", msg)
        self.assertEqual(classify_failure("prepare", msg), (CLASS_INFRA_TRANSIENT, ACTION_RETRY_TRANSIENT))

        spaced = r"C:\Users\First Last\AppData\Local\Temp\inferyard-gate-cli-abc12345\bin\inferyard.exe"
        for variant in (spaced, repr(spaced), spaced.replace("\\", "/")):
            cleaned = redact_text(variant)
            self.assertNotIn("First Last", cleaned)
            self.assertEqual(redact_text(cleaned), cleaned)


if __name__ == "__main__":
    unittest.main()
