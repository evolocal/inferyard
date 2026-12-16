"""Unit tests for tools/release_ci.py."""

from __future__ import annotations

import hashlib
import io
import json
import re
import sys
import tempfile
import unittest
import urllib.request
from pathlib import Path
from types import TracebackType

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_ci


class _FakeResp(io.BytesIO):
    def __enter__(self) -> _FakeResp:
        return self

    def __exit__(
        self,
        exc_type: type[BaseException] | None,
        exc: BaseException | None,
        tb: TracebackType | None,
    ) -> None:
        self.close()


class ReleaseCITests(unittest.TestCase):
    def _seed_version(self, root: Path, studio: str) -> None:
        (root / "studio").mkdir(parents=True, exist_ok=True)
        (root / "studio/VERSION").write_text(f"{studio}\n", encoding="utf-8")

    def test_validate_version_tag_push_and_dispatch(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            self._seed_version(root, "0.0.41")
            out = release_ci.validate_version(
                root,
                event_name="push",
                ref="refs/tags/v0.0.41",
                ref_type="tag",
                ref_name="v0.0.41",
            )
            self.assertEqual(
                out,
                {
                    "version": "0.0.41",
                    "tag": "v0.0.41",
                    "allow_release": "true",
                    "is_tag_push": "true",
                },
            )
            dispatch_main = release_ci.validate_version(
                root,
                event_name="workflow_dispatch",
                ref="refs/heads/main",
                ref_type="branch",
                ref_name="main",
            )
            self.assertEqual(dispatch_main["allow_release"], "true")
            self.assertEqual(dispatch_main["is_tag_push"], "false")

            dispatch_feature = release_ci.validate_version(
                root,
                event_name="workflow_dispatch",
                ref="refs/heads/feat/demo",
                ref_type="branch",
                ref_name="feat/demo",
            )
            self.assertEqual(dispatch_feature["allow_release"], "false")

    def test_validate_version_rejects_missing_invalid_and_mismatched_tag(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            with self.assertRaises(SystemExit):
                release_ci.validate_version(
                    root,
                    event_name="push",
                    ref="refs/tags/v0.0.41",
                    ref_type="tag",
                    ref_name="v0.0.41",
                )
            for bad_studio in ("", "v0.0.41", "0.0.41\n0.0.42", "0.0.40"):
                self._seed_version(root, bad_studio)
                with self.subTest(bad_studio=bad_studio), self.assertRaises(SystemExit):
                    release_ci.validate_version(
                        root,
                        event_name="push",
                        ref="refs/tags/v0.0.41",
                        ref_type="tag",
                        ref_name="v0.0.41",
                    )

    def test_select_darwin_runner_api_and_fallback(self) -> None:
        payload = json.dumps(
            {
                "runners": [
                    {
                        "status": "online",
                        "labels": [{"name": "self-hosted"}, {"name": "macOS"}, {"name": "ARM64"}],
                    }
                ]
            }
        ).encode("utf-8")
        out, _ = release_ci.select_darwin_runner(
            token="tok",
            repo="owner/repo",
            self_hosted_var="",
            opener=lambda _req, timeout=10: _FakeResp(payload),
        )
        self.assertEqual(out["is_self_hosted"], "true")
        self.assertEqual(json.loads(out["runner_json"]), ["self-hosted", "macOS", "ARM64"])

        preferred_payload = json.dumps(
            {
                "runners": [
                    {
                        "status": "online",
                        "labels": [{"name": "self-hosted"}, {"name": "macOS"}, {"name": "ARM64"}],
                    },
                    {
                        "status": "online",
                        "labels": [
                            {"name": "self-hosted"},
                            {"name": "macOS"},
                            {"name": "ARM64"},
                            {"name": "64g"},
                        ],
                    },
                ]
            }
        ).encode("utf-8")
        preferred_out, preferred_reason = release_ci.select_darwin_runner(
            token="tok",
            repo="owner/repo",
            self_hosted_var="",
            opener=lambda _req, timeout=10: _FakeResp(preferred_payload),
        )
        self.assertEqual(preferred_out["is_self_hosted"], "true")
        self.assertEqual(
            json.loads(preferred_out["runner_json"]),
            ["self-hosted", "macOS", "ARM64", "64g"],
        )
        self.assertIn("64g", preferred_reason)

        offline_payload = json.dumps(
            {
                "runners": [
                    {
                        "status": "offline",
                        "labels": [{"name": "self-hosted"}, {"name": "macOS"}, {"name": "ARM64"}],
                    }
                ]
            }
        ).encode("utf-8")
        offline_out, offline_reason = release_ci.select_darwin_runner(
            token="tok",
            repo="owner/repo",
            self_hosted_var="",
            opener=lambda _req, timeout=10: _FakeResp(offline_payload),
        )
        self.assertEqual(offline_out["is_self_hosted"], "false")
        self.assertEqual(json.loads(offline_out["runner_json"]), "macos-15")
        self.assertIn("offline", offline_reason)

        fallback, _ = release_ci.select_darwin_runner(token="", repo="owner/repo", self_hosted_var="")
        self.assertEqual(fallback["is_self_hosted"], "false")
        self.assertEqual(json.loads(fallback["runner_json"]), "macos-15")

        var_only, _ = release_ci.select_darwin_runner(token="", repo="owner/repo", self_hosted_var="true")
        self.assertEqual(var_only["is_self_hosted"], "true")

        def broken_opener(_req: urllib.request.Request, timeout: float = 10) -> _FakeResp:
            raise OSError("network down")

        err_fallback, reason = release_ci.select_darwin_runner(
            token="tok", repo="owner/repo", self_hosted_var="", opener=broken_opener
        )
        self.assertEqual(err_fallback["is_self_hosted"], "false")
        self.assertIn("runner API check failed", reason)

    def test_validate_version_rejects_non_tag_push_ref(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            self._seed_version(root, "0.0.41")
            with self.assertRaisesRegex(SystemExit, "unexpected push ref"):
                release_ci.validate_version(
                    root,
                    event_name="push",
                    ref="refs/heads/main",
                    ref_type="branch",
                    ref_name="main",
                )

    def test_verify_cli_smoke_and_dmg_reject_invalid_inputs(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            (root / "versions.json").write_text('{"tool_version": "0.0.40"}', encoding="utf-8")
            (root / "studio_report.schema.json").write_text('{"$id": "urn:test"}', encoding="utf-8")
            with self.assertRaisesRegex(SystemExit, "tool_version mismatch"):
                release_ci.verify_cli_smoke(root, "0.0.41")

            (root / "versions.json").write_text('{"tool_version": "0.0.41"}', encoding="utf-8")
            (root / "studio_report.schema.json").write_text("{}", encoding="utf-8")
            with self.assertRaisesRegex(SystemExit, r"schema missing \$id"):
                release_ci.verify_cli_smoke(root, "0.0.41")

            mnt = root / "bad_dmg"
            mnt.mkdir()
            (mnt / "InferYard Studio.app").mkdir()
            with self.assertRaisesRegex(SystemExit, "unexpected DMG entries"):
                release_ci.verify_dmg_entries(mnt)

    def _seed_release_assets(self, assets: Path, version: str = "0.0.45") -> dict[str, bytes]:
        assets.mkdir(parents=True, exist_ok=True)
        payloads = {
            f"inferyard-studio-v{version}-darwin-arm64.dmg": b"studio-darwin",
            f"inferyard-studio-v{version}-linux-amd64.tar.gz": b"studio-linux",
            f"inferyard-studio-v{version}-windows-amd64.exe": b"studio-windows",
            f"inferyardd-v{version}-darwin-arm64": b"inferyardd-darwin",
            f"inferyardd-v{version}-darwin-amd64": b"inferyardd-darwin-amd64",
            f"inferyardd-v{version}-linux-amd64": b"inferyardd-linux",
            f"inferyardd-v{version}-linux-arm64": b"inferyardd-linux-arm64",
            f"inferyardd-v{version}-windows-amd64.exe": b"inferyardd-windows",
            f"inferyard-v{version}-darwin-arm64": b"inferyard-darwin",
            f"inferyard-v{version}-darwin-amd64": b"inferyard-darwin-amd64",
            f"inferyard-v{version}-linux-amd64": b"inferyard-linux",
            f"inferyard-v{version}-linux-arm64": b"inferyard-linux-arm64",
            f"inferyard-v{version}-windows-amd64.exe": b"inferyard-windows",
        }
        for name, data in payloads.items():
            (assets / name).write_bytes(data)
        return payloads

    def test_verify_smoke_dmg_and_sha256sums(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            (root / "versions.json").write_text('{"tool_version": "0.0.41"}', encoding="utf-8")
            (root / "studio_report.schema.json").write_text('{"$id": "urn:test"}', encoding="utf-8")
            release_ci.verify_cli_smoke(root, "0.0.41")

            mnt = root / "dmg"
            mnt.mkdir()
            (mnt / "Applications").mkdir()
            (mnt / "InferYard Studio.app").mkdir()
            (mnt / ".DS_Store").write_text("", encoding="utf-8")
            release_ci.verify_dmg_entries(mnt)

            assets = root / "assets"
            payloads = self._seed_release_assets(assets, version="0.0.45")
            self.assertEqual(len(payloads), 13)
            sums = release_ci.generate_sha256sums(assets)
            expected_lines = [
                f"{hashlib.sha256(payloads[name]).hexdigest()}  {name}"
                for name in sorted(payloads)
            ]
            self.assertEqual(sums.read_text(encoding="utf-8").splitlines(), expected_lines)
            # Re-running ignores the generated SHA256SUMS file itself.
            self.assertEqual(
                release_ci.generate_sha256sums(assets).read_text(encoding="utf-8").splitlines(),
                expected_lines,
            )

    def test_generate_sha256sums_rejects_missing_or_invalid_go_binaries(self) -> None:
        targets = (
            "darwin-arm64",
            "darwin-amd64",
            "linux-amd64",
            "linux-arm64",
            "windows-amd64.exe",
        )
        for kind in ("inferyardd", "inferyard"):
            for target in targets:
                missing_name = f"{kind}-v0.0.45-{target}"
                with self.subTest(kind=kind, missing=missing_name), tempfile.TemporaryDirectory() as td:
                    assets = Path(td) / "assets"
                    self._seed_release_assets(assets, version="0.0.45")
                    (assets / missing_name).unlink()
                    with self.assertRaisesRegex(SystemExit, f"missing required {kind}"):
                        release_ci.generate_sha256sums(assets)

                    # Even with 13 files total, a wrongly named replacement must be rejected.
                    (assets / "unexpected-extra.bin").write_bytes(b"extra")
                    with self.assertRaisesRegex(SystemExit, f"missing required {kind}"):
                        release_ci.generate_sha256sums(assets)

            with self.subTest(kind=kind, case="duplicate"), tempfile.TemporaryDirectory() as td:
                assets = Path(td) / "assets"
                self._seed_release_assets(assets, version="0.0.45")
                (assets / f"{kind}-v0.0.44-linux-amd64").write_bytes(b"dup")
                with self.assertRaisesRegex(SystemExit, f"duplicate {kind} release assets"):
                    release_ci.generate_sha256sums(assets)

            with self.subTest(kind=kind, case="missing_exe"), tempfile.TemporaryDirectory() as td:
                assets = Path(td) / "assets"
                self._seed_release_assets(assets, version="0.0.45")
                (assets / f"{kind}-v0.0.45-windows-amd64.exe").rename(
                    assets / f"{kind}-v0.0.45-windows-amd64"
                )
                with self.assertRaisesRegex(SystemExit, rf"{kind}-v\*-windows-amd64\.exe"):
                    release_ci.generate_sha256sums(assets)

            with self.subTest(kind=kind, case="version_mismatch"), tempfile.TemporaryDirectory() as td:
                assets = Path(td) / "assets"
                self._seed_release_assets(assets, version="0.0.45")
                (assets / f"{kind}-v0.0.45-linux-amd64").rename(
                    assets / f"{kind}-v0.0.44-linux-amd64"
                )
                with self.assertRaisesRegex(SystemExit, f"mismatched {kind} release versions"):
                    release_ci.generate_sha256sums(assets)

        # Cross-mismatch: Studio + inferyardd at 0.0.45, inferyard at 0.0.44.
        with tempfile.TemporaryDirectory() as td:
            assets = Path(td) / "assets"
            self._seed_release_assets(assets, version="0.0.45")
            for target in targets:
                (assets / f"inferyard-v0.0.45-{target}").rename(
                    assets / f"inferyard-v0.0.44-{target}"
                )
            with self.assertRaisesRegex(
                SystemExit,
                r"mismatched release asset versions: studio=0\.0\.45 inferyardd=0\.0\.45 inferyard=0\.0\.44",
            ):
                release_ci.generate_sha256sums(assets)

    def test_generate_sha256sums_rejects_missing_studio_and_extra_assets(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            assets = Path(td) / "assets"
            self._seed_release_assets(assets, version="0.0.45")
            (assets / "inferyard-studio-v0.0.45-darwin-arm64.dmg").unlink()
            with self.assertRaisesRegex(SystemExit, "missing required studio release assets"):
                release_ci.generate_sha256sums(assets)

        with tempfile.TemporaryDirectory() as td:
            assets = Path(td) / "assets"
            self._seed_release_assets(assets, version="0.0.45")
            (assets / "extra.bin").write_bytes(b"extra")
            with self.assertRaisesRegex(SystemExit, "expected 13 release assets"):
                release_ci.generate_sha256sums(assets)

    def test_required_go_binary_patterns_match_supported_targets_and_workflow(self) -> None:
        root = Path(__file__).resolve().parents[1]
        artifact_src = (
            root / "studio/internal/remotenode/upgrade_artifact.go"
        ).read_text(encoding="utf-8")
        block_match = re.search(
            r"var\s+SupportedInferyarddTargets\s*=\s*\[\]\[2\]string\{(.*?)\n\}",
            artifact_src,
            re.DOTALL,
        )
        self.assertIsNotNone(block_match)
        assert block_match is not None
        supported = set(
            re.findall(r'\{\s*"([^"]+)"\s*,\s*"([^"]+)"\s*\}', block_match.group(1))
        )
        self.assertTrue(supported)
        for prefix, patterns in (
            ("inferyardd", release_ci._REQUIRED_INFERYARDD_PATTERNS),
            ("inferyard", release_ci._REQUIRED_INFERYARD_PATTERNS),
        ):
            expected_labels = {
                f"{prefix}-v*-{target_os}-{target_arch}{'.exe' if target_os == 'windows' else ''}"
                for target_os, target_arch in supported
            }
            actual_labels = {label for label, _ in patterns}
            self.assertEqual(actual_labels, expected_labels)

        workflow_text = (root / ".github/workflows/release.yml").read_text(encoding="utf-8")
        for target_os, target_arch in supported:
            self.assertIn(f"{target_os}-{target_arch}", workflow_text)
        for snippet in (
            "./cmd/inferyard",
            "./cmd/inferyardd",
            "-X inferyard/internal/embedded.VersionOverride=${VERSION}",
            "studio/dist/studio-${{ matrix.target }}/inferyard-studio-v${{ needs.metadata.outputs.version }}-${{ matrix.target }}.dmg",
            "studio/dist/studio-${{ matrix.target }}/inferyard-studio-v${{ needs.metadata.outputs.version }}-${{ matrix.target }}.exe",
            "studio/dist/studio-${{ matrix.target }}/inferyard-studio-v${{ needs.metadata.outputs.version }}-${{ matrix.target }}.tar.gz",
            "studio/dist/studio-${{ matrix.target }}/inferyard-v${{ needs.metadata.outputs.version }}-*",
            "studio/dist/studio-${{ matrix.target }}/inferyardd-v${{ needs.metadata.outputs.version }}-*",
            "--changelog CHANGELOG.md",
        ):
            self.assertIn(snippet, workflow_text)
        for retired in ("pypa/gh-action-pypi-publish", "cli-dist", "cli/CHANGELOG.md", "publish_pypi"):
            self.assertNotIn(retired, workflow_text)
        self.assertGreaterEqual(
            workflow_text.count("-X inferyard/internal/embedded.VersionOverride=${VERSION}"),
            3,
        )
        self.assertEqual(workflow_text.count("verify-cli-smoke"), 1)

    def test_nightly_macos_workflow_selects_self_hosted_with_hosted_fallback(self) -> None:
        root = Path(__file__).resolve().parents[1]
        nightly_text = (root / ".github/workflows/nightly.yml").read_text(encoding="utf-8")
        macos_text = (root / ".github/workflows/nightly-macos.yml").read_text(encoding="utf-8")

        for snippet in (
            "darwin_runner_json: ${{ steps.darwin_runner.outputs.runner_json }}",
            "darwin_is_self_hosted: ${{ steps.darwin_runner.outputs.is_self_hosted }}",
            "RUNNER_STATUS_TOKEN: ${{ secrets.RUNNER_STATUS_TOKEN }}",
            "MACOS_SELF_HOSTED_RUNNER: ${{ vars.MACOS_SELF_HOSTED_RUNNER }}",
            "python3 tools/release_ci.py select-darwin-runner",
            "uses: ./.github/workflows/nightly-macos.yml",
            'runner_json: ${{ needs.gate.outputs.darwin_runner_json || \'"macos-15"\' }}',
            "is_self_hosted: ${{ needs.gate.outputs.darwin_is_self_hosted == 'true' }}",
        ):
            self.assertIn(snippet, nightly_text)

        for snippet in (
            'default: \'"macos-15"\'',
            'runs-on: ${{ fromJSON(inputs.runner_json || \'"macos-15"\') }}',
            "if: ${{ !inputs.is_self_hosted }}",
            "key: engines-ui-cache-${{ inputs.is_self_hosted && 'self-hosted' || runner.os }}-",
            "key: ui-derived-${{ inputs.is_self_hosted && 'self-hosted' || runner.os }}-",
            "need_model_fallback: ${{ steps.host_lock.outputs.need_model_fallback }}",
            "need_ui_fallback: ${{ steps.ui_desktop.outputs.need_ui_fallback }}",
            "python3 tools/release_ci.py check-host-lock",
            "python tests/ui/ui_runner_common.py --check-desktop",
            'elif [ "$status" -eq 75 ]; then',
            "macos-ui-fallback:",
            "needs.macos-suite.outputs.need_ui_fallback == 'true' || needs.macos-suite.outputs.need_model_fallback == 'true'",
            "runs-on: macos-15",
        ):
            self.assertIn(snippet, macos_text)


if __name__ == "__main__":
    unittest.main()
