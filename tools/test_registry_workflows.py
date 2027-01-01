"""Contract tests for decoupled R2 registry publishing workflows and direct-R2 finalize outputs."""

from __future__ import annotations

import json
import re
import shlex
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

TOOLS_DIR = Path(__file__).resolve().parent
REPO_ROOT = TOOLS_DIR.parent
sys.path.insert(0, str(TOOLS_DIR))

from engine_gate import pipeline
from engine_gate.manifest import load_catalog
from engine_gate.models import Attestation, utc_now_iso


class RegistryWorkflowDecouplingTests(unittest.TestCase):
    def test_workflows_enforce_immutable_snapshots_rollback_and_r2_direct_radar_default(self) -> None:
        wf_dir = REPO_ROOT / ".github" / "workflows"
        radar = (wf_dir / "engine-radar.yml").read_text(encoding="utf-8")
        pub_cat = (wf_dir / "publish-catalog.yml").read_text(encoding="utf-8")
        sync_eng = (wf_dir / "sync-r2-engines.yml").read_text(encoding="utf-8")
        release = (wf_dir / "release.yml").read_text(encoding="utf-8")

        for tok in (
            "sync_baseline_pr:",
            "default: false",
            "Resolve effective base verified manifest (R2 live or git baseline)",
            "/tmp/engine-gate-plan/base-verified.json",
            "/tmp/engine-gate-finalize/verified.json",
            'engine mirror-manifest --file "${VERIFIED_FILE}"',
            "--keep-snapshots 20",
            "/tmp/r2-live-verified.json",
        ):
            self.assertIn(tok, radar, msg=f"engine-radar.yml missing {tok!r}")

        for tok in (
            "tools/publish_r2_catalog.py",
            "rollback_sha256:",
            "--rollback-sha256",
            "--soft-gb 7.5",
            "--hard-gb 9.0",
            "--keep-snapshots",
        ):
            self.assertIn(tok, pub_cat, msg=f"publish-catalog.yml missing {tok!r}")

        for tok in (
            "rollback_sha256:",
            "engine mirror-manifest --file engines/verified.json",
            "--rollback-sha256",
            "--keep-snapshots",
        ):
            self.assertIn(tok, sync_eng, msg=f"sync-r2-engines.yml missing {tok!r}")

        self.assertIn("catalog build-bundle", release)
        self.assertIn("--catalog-bundle", release)
        self.assertIn('--public-probe-url "https://updates.evolocal.ai/engines/verified.json"', radar)
        self.assertIn('--public-probe-url "https://updates.evolocal.ai/catalog/v1/catalog-meta.json"', pub_cat)
        self.assertIn('--public-probe-url "https://updates.evolocal.ai/engines/verified.json"', sync_eng)
        release = (wf_dir / "promote-release.yml").read_text(encoding="utf-8")
        self.assertIn('--public-probe-url "https://updates.evolocal.ai/latest.json"', release)
        self.assertIn('--public-probe-url "https://updates.evolocal.ai/releases/${TAG}/SHA256SUMS"', release)

        hw = (wf_dir / "hardware-train.yml").read_text(encoding="utf-8")
        for wf_name, wf_text in (("engine-radar.yml", radar), ("hardware-train.yml", hw)):
            cleanup_block = wf_text.split("cleanup-source-staging:", 1)[1]
            self.assertIn(
                "tools/release_host_lock.py",
                cleanup_block,
                msg=f"{wf_name} cleanup-source-staging sparse-checkout missing tools/release_host_lock.py",
            )

    def test_finalize_without_open_pr_writes_temp_manifest_and_emits_promoted_outputs(self) -> None:
        base_doc = json.loads((REPO_ROOT / "engines" / "verified.json").read_text(encoding="utf-8"))
        cand_doc = json.loads(json.dumps(base_doc))
        splash_rel = cand_doc["engines"]["splash"]["releases"][0]
        splash_rel["version"] = "9.9.9"
        splash_rel["id"] = "9.9.9"
        splash_rel["verification"]["status"] = "pending"
        req_targets = list(splash_rel["verification"]["required_targets"])
        art_sha = splash_rel["builds"][0]["artifacts"][0]["sha256"]

        with tempfile.TemporaryDirectory() as tmp_str:
            tmp = Path(tmp_str)
            base_path = tmp / "base.json"
            cand_path = tmp / "candidate.json"
            out_dir = tmp / "out"
            written_manifest = out_dir / "verified.json"
            gh_out = tmp / "github_output.txt"
            att_dir = tmp / "attestations"
            att_dir.mkdir()
            base_path.write_text(json.dumps(base_doc), encoding="utf-8")
            cand_path.write_text(json.dumps(cand_doc), encoding="utf-8")
            cand_cat = load_catalog(cand_path, allow_candidate_status=True)
            rel = cand_cat.get_track("splash")
            now_iso = utc_now_iso()
            for idx, target in enumerate(req_targets):
                att = Attestation(
                    target=target,
                    status="PASS",
                    tested_at=now_iso,
                    runner="self-hosted",
                    stages={"prepare": "PASS", "start_health": "PASS", "inference": "PASS", "mini_benchmark": "PASS", "teardown": "PASS"},
                    os=target.split("/")[0],
                    arch=target.split("/")[1].split(":")[0],
                    artifact_sha256=art_sha,
                    track="splash",
                    family="splash",
                    version=rel.version,
                )
                (att_dir / f"att-{idx}.json").write_text(json.dumps(att.to_file_dict()), encoding="utf-8")

            with mock.patch.object(pipeline, "publish_promotion_pr") as pub_pr:
                rc = pipeline.main([
                    "finalize",
                    "--base", str(base_path),
                    "--candidate", str(cand_path),
                    "--attestations", str(att_dir),
                    "--out-dir", str(out_dir),
                    "--write-manifest", str(written_manifest),
                    "--github-output", str(gh_out),
                ])
            self.assertEqual(rc, 0)
            pub_pr.assert_not_called()
            self.assertTrue(written_manifest.is_file())
            promoted_doc = json.loads(written_manifest.read_text(encoding="utf-8"))
            self.assertEqual(promoted_doc["engines"]["splash"]["releases"][0]["version"], "9.9.9")
            outputs = dict(
                line.split("=", 1) for line in gh_out.read_text(encoding="utf-8").splitlines() if "=" in line
            )
            self.assertEqual(outputs["promoted_count"], "1")
            self.assertEqual(outputs["promoted_manifest_path"], str(written_manifest.resolve()))
            self.assertEqual(outputs["pr_merged"], "false")

    def test_all_r2_cors_workflow_invocations_require_https_public_probes(self) -> None:
        wf_dir = REPO_ROOT / ".github" / "workflows"
        invocations: list[tuple[str, list[str]]] = []
        for wf_path in sorted(wf_dir.glob("*.yml")):
            raw = wf_path.read_text(encoding="utf-8")
            unfolded = re.sub(r"\\\n[ \t]*", " ", raw)
            for line in unfolded.splitlines():
                stripped = line.strip()
                if "tools/ensure_r2_cors.py" not in stripped:
                    continue
                if stripped == "tools/ensure_r2_cors.py":
                    continue
                if stripped.startswith("run:"):
                    stripped = stripped[len("run:") :].strip()
                tokens = shlex.split(stripped)
                self.assertIn("tools/ensure_r2_cors.py", tokens, msg=f"{wf_path.name}: {stripped}")
                self.assertNotIn("--allow-access-denied", tokens, msg=f"{wf_path.name} weakened CORS gate")
                probes: list[str] = []
                for idx, tok in enumerate(tokens):
                    if tok == "--public-probe-url":
                        self.assertLess(idx + 1, len(tokens), msg=f"{wf_path.name} missing probe URL value")
                        probes.append(tokens[idx + 1])
                    elif tok.startswith("--public-probe-url="):
                        probes.append(tok.split("=", 1)[1])
                self.assertTrue(probes, msg=f"{wf_path.name} invokes ensure_r2_cors.py without --public-probe-url")
                for url in probes:
                    self.assertTrue(
                        url.startswith("https://updates.evolocal.ai/"),
                        msg=f"{wf_path.name} unexpected probe URL: {url!r}",
                    )
                invocations.append((wf_path.name, probes))

        by_workflow: dict[str, list[list[str]]] = {}
        for wf_name, probes in invocations:
            by_workflow.setdefault(wf_name, []).append(probes)
        self.assertGreaterEqual(len(invocations), 5)
        self.assertEqual(
            set(by_workflow),
            {"engine-radar.yml", "publish-catalog.yml", "promote-release.yml", "sync-r2-engines.yml"},
        )
        self.assertEqual(
            by_workflow["promote-release.yml"],
            [[
                "https://updates.evolocal.ai/latest.json",
                "https://updates.evolocal.ai/releases/${TAG}/SHA256SUMS",
            ]],
        )
        release_text = (wf_dir / "promote-release.yml").read_text(encoding="utf-8")
        post_verify_block = release_text.split("\n  post-release-verify:\n", 1)[1]
        self.assertIn("needs.github-release.result == 'success'", post_verify_block)


if __name__ == "__main__":
    unittest.main()
