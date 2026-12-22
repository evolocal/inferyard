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


if __name__ == "__main__":
    unittest.main()
