"""Offline unit tests for tiny E2E model fixture resolution and SHA256 verification."""

from __future__ import annotations

import hashlib
import http.client
import io
import os
import socket
import subprocess
import sys
import tempfile
import unittest
import urllib.error
import urllib.request
from collections.abc import Sequence
from pathlib import Path
from types import TracebackType
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))

from engine_gate import _util, engines
from engine_gate._util import DEFAULT_MANIFEST_PATH, ensure_cached_file
from engine_gate.engines import (
    GGUF_MMPROJ_FILENAME,
    GGUF_MMPROJ_SHA256,
    GGUF_MODEL_FILENAME,
    GGUF_MODEL_ID,
    GGUF_MODEL_SHA256,
    HF_MODEL_FILES,
    HF_MODEL_ID,
    HF_MODEL_WEIGHTS_SHA256,
    MLX_MODEL_FALLBACK_SOURCE,
    MLX_MODEL_ID,
    MLX_MODEL_SOURCE,
    NINFER_MODEL_FILENAME,
    NINFER_MODEL_ID,
    NINFER_MODEL_SHA256,
    POLYSTRATA_MODEL_FILENAME, POLYSTRATA_MODEL_ID, POLYSTRATA_MODEL_SHA256, POLYSTRATA_TOKENIZER_FILES,
    SPLASH_DRAFT_FILES, SPLASH_MODEL_FILENAME, SPLASH_MODEL_ID, SPLASH_MODEL_SHA256,
    STRATA_MODEL_FILENAME, STRATA_MODEL_ID, STRATA_MODEL_SHA256, STRATA_TOKENIZER_FILES,
    attested_model_id, build_launch_spec,
    is_multimodal_fixture,
    plan_track_runs,
    resolve_model_fixture,
)
from engine_gate.manifest import load_catalog
from engine_gate.models import HostCapabilities


class _FakeHTTPResponse(io.BytesIO):
    def __enter__(self) -> _FakeHTTPResponse:
        return self

    def __exit__(
        self,
        *_: type[BaseException] | BaseException | TracebackType | None,
    ) -> None:
        self.close()


def _host(
    os_name: str,
    arch: str,
    *,
    metal: bool = False,
    cuda: bool = False,
    gpu: str = "",
    vram: int = 0,
    rtx: str = "",
    macos_version: str = "",
    apple_silicon_gen: int = 0,
) -> HostCapabilities:
    return HostCapabilities(
        os_name, arch, f"{os_name}/{arch}", metal, cuda, gpu, vram, rtx, None, "test-runner",
        macos_version, apple_silicon_gen,
    )


class TestEnsureCachedFileSha256(unittest.TestCase):
    def test_download_verifies_sha256_reuses_valid_cache_and_repairs_corrupt_cache(self) -> None:
        payload = b"inferyard-tiny-model-bytes"
        good_sha = hashlib.sha256(payload).hexdigest()
        bad_sha = "0" * 64
        calls: list[str] = []

        def fake_urlopen(req: urllib.request.Request, **_: float) -> _FakeHTTPResponse:
            calls.append(req.full_url)
            return _FakeHTTPResponse(payload)

        with tempfile.TemporaryDirectory() as tmp:
            dest = Path(tmp) / "model.gguf"
            with patch.object(_util.urllib.request, "urlopen", side_effect=fake_urlopen):
                got = ensure_cached_file("https://example.invalid/model.gguf", dest, expected_sha256=good_sha)
                self.assertEqual(got, dest)
                self.assertEqual(dest.read_bytes(), payload)
                self.assertEqual(len(calls), 1)

                got2 = ensure_cached_file("https://example.invalid/model.gguf", dest, expected_sha256=good_sha)
                self.assertEqual(got2, dest)
                self.assertEqual(len(calls), 1)

                dest.write_bytes(b"corrupted")
                got3 = ensure_cached_file("https://example.invalid/model.gguf", dest, expected_sha256=good_sha)
                self.assertEqual(got3, dest)
                self.assertEqual(dest.read_bytes(), payload)
                self.assertEqual(len(calls), 2)

                bad_dest = Path(tmp) / "tampered.gguf"
                with self.assertRaisesRegex(ValueError, "SHA256 mismatch"):
                    ensure_cached_file("https://example.invalid/bad.gguf", bad_dest, expected_sha256=bad_sha)
                self.assertFalse(bad_dest.exists())
                self.assertEqual(list(Path(tmp).glob("*.part")), [])

    def test_download_prefers_primary_and_falls_back_on_network_error(self) -> None:
        payload = b"fallback-tiny-model-bytes"
        good_sha = hashlib.sha256(payload).hexdigest()
        seen: list[str] = []

        def fake_urlopen(req: urllib.request.Request, **_: float) -> _FakeHTTPResponse:
            seen.append(req.full_url)
            if "primary.invalid" in req.full_url:
                raise urllib.error.URLError("primary unreachable")
            return _FakeHTTPResponse(payload)

        with tempfile.TemporaryDirectory() as tmp:
            dest = Path(tmp) / "model.gguf"
            with patch.object(_util.urllib.request, "urlopen", side_effect=fake_urlopen), patch.object(_util.time, "sleep"):
                got = ensure_cached_file(
                    "https://primary.invalid/model.gguf",
                    dest,
                    expected_sha256=good_sha,
                    fallback_urls=("https://fallback.invalid/model.gguf",),
                )
            self.assertEqual(got, dest)
            self.assertEqual(dest.read_bytes(), payload)
            self.assertEqual(seen[:3], ["https://primary.invalid/model.gguf"] * 3)
            self.assertEqual(seen[-1], "https://fallback.invalid/model.gguf")

    def test_short_read_on_declared_content_length_retries_and_falls_back(self) -> None:
        full_body = b'{"version":"1.0","vocab":24576}'
        seen_hosts: list[str] = []

        def fake_urlopen(req: urllib.request.Request, **_: float) -> http.client.HTTPResponse:
            seen_hosts.append(req.host)
            body = full_body[:5] if req.host == "primary.invalid" else full_body
            raw = f"HTTP/1.1 200 OK\r\nContent-Length: {len(full_body)}\r\n\r\n".encode() + body
            client_sock, server_sock = socket.socketpair()
            self.addCleanup(client_sock.close)
            with server_sock:
                server_sock.sendall(raw)
            resp = http.client.HTTPResponse(client_sock)
            resp.begin()
            return resp

        with tempfile.TemporaryDirectory() as tmp:
            dest = Path(tmp) / "tokenizer.json"
            with patch.object(_util.urllib.request, "urlopen", side_effect=fake_urlopen), patch.object(_util.time, "sleep"):
                got = ensure_cached_file(
                    "https://primary.invalid/tokenizer.json",
                    dest,
                    fallback_urls=("https://fallback.invalid/tokenizer.json",),
                )
            self.assertEqual(got, dest)
            self.assertEqual(dest.read_bytes(), full_body)
            self.assertEqual(seen_hosts, ["primary.invalid"] * 3 + ["fallback.invalid"])


class TestTinyModelFixtureResolution(unittest.TestCase):
    def setUp(self) -> None:
        self.catalog = load_catalog(DEFAULT_MANIFEST_PATH)

    def test_plan_model_ids_cover_all_published_tiny_models_and_strict_local_engines(self) -> None:
        mac_host = _host("darwin", "arm64", metal=True, macos_version="26.4", apple_silicon_gen=4)
        mac_plans = {p.track: p for p in plan_track_runs(self.catalog, mac_host)[0]}
        self.assertEqual((mac_plans["llama-cpp-upstream"].model_id, mac_plans["llama-cpp-upstream"].model_kind), (GGUF_MODEL_ID, "gguf"))
        self.assertEqual((mac_plans["mlx-lm"].model_id, mac_plans["mlx-lm"].model_kind), (MLX_MODEL_ID, "mlx_dir"))
        self.assertEqual((mac_plans["omlx"].model_id, mac_plans["omlx"].model_kind), (MLX_MODEL_ID, "mlx_dir"))
        self.assertEqual((mac_plans["vllm"].model_id, mac_plans["vllm"].model_kind), (HF_MODEL_ID, "hf_dir"))
        self.assertEqual((mac_plans["polystrata"].model_id, mac_plans["polystrata"].model_kind), (POLYSTRATA_MODEL_ID, "polystrata"))
        self.assertEqual((mac_plans["strata"].model_id, mac_plans["strata"].model_kind), (STRATA_MODEL_ID, "strata"))
        self.assertEqual((mac_plans["splash"].model_id, mac_plans["splash"].model_kind), (SPLASH_MODEL_ID, "splash"))

        win_host = _host("windows", "amd64", cuda=True, gpu="NVIDIA GeForce RTX 4090", vram=24576, rtx="40")
        ninfer_plan = plan_track_runs(self.catalog, win_host, tracks=("ninfer",))[0][0]
        self.assertEqual((ninfer_plan.model_id, ninfer_plan.model_kind), (NINFER_MODEL_ID, "ninfer"))

    def test_polystrata_auto_downloads_gguf_and_sibling_tokenizer_and_respects_overrides(self) -> None:
        mac_host = _host("darwin", "arm64", metal=True, macos_version="26.4", apple_silicon_gen=4)
        poly_plan = plan_track_runs(self.catalog, mac_host, tracks=("polystrata",))[0][0]
        strata_plan = plan_track_runs(self.catalog, mac_host, tracks=("strata",))[0][0]
        splash_plan = plan_track_runs(self.catalog, mac_host, tracks=("splash",))[0][0]

        downloads: list[tuple[str, Path, str, tuple[str, ...]]] = []

        def fake_ensure(
            url: str,
            dest: Path,
            *,
            expected_sha256: str = "",
            fallback_urls: Sequence[str] = (),
            **_: float,
        ) -> Path:
            downloads.append((url, dest, expected_sha256, tuple(fallback_urls)))
            dest.parent.mkdir(parents=True, exist_ok=True)
            dest.write_bytes(b"DATA")
            return dest

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            cache = root / "cache"
            (cache / "gguf").mkdir(parents=True)
            (cache / "gguf" / GGUF_MODEL_FILENAME).write_bytes(b"GGUF")

            clean_env = {
                "INFERYARD_GATE_POLYSTRATA_MODEL": "",
                "INFERYARD_GATE_STRATA_MODEL": "",
                "INFERYARD_GATE_SPLASH_MODEL": "",
            }
            with patch.dict(os.environ, clean_env, clear=False), patch.object(engines, "ensure_cached_file", side_effect=fake_ensure):
                got = resolve_model_fixture(poly_plan, cache_dir=cache, inferyard_bin=Path("/bin/true"), env={})

            expected_gguf = cache / "polystrata" / "inferyard-tiny-gemma4-vl" / POLYSTRATA_MODEL_FILENAME
            self.assertEqual(got, expected_gguf)
            self.assertEqual(downloads[0][1], expected_gguf)
            self.assertEqual(downloads[0][2], POLYSTRATA_MODEL_SHA256)
            self.assertEqual(downloads[1][1], expected_gguf.parent / GGUF_MMPROJ_FILENAME)
            self.assertEqual(downloads[1][2], GGUF_MMPROJ_SHA256)
            self.assertEqual(downloads[2][1], expected_gguf.parent / "source.json")
            self.assertTrue(all(d[0].startswith("https://modelscope.cn/models/EvoLocal/") for d in downloads))
            self.assertTrue(all(d[3] and d[3][0].startswith("https://huggingface.co/evolocal/") for d in downloads))
            downloaded_rels = [str(d[1].relative_to(expected_gguf.parent)).replace("\\", "/") for d in downloads[3:]]
            self.assertEqual(tuple(downloaded_rels), POLYSTRATA_TOKENIZER_FILES)
            self.assertTrue((expected_gguf.parent / "tokenizer" / "vocab.json").is_file())
            self.assertTrue((expected_gguf.parent / GGUF_MMPROJ_FILENAME).is_file())

            downloads.clear()
            stale_old = cache / "polystrata" / "inferyard-tiny-gemma4" / "inferyard-tiny-gemma4-q8_0.gguf"
            stale_old.parent.mkdir(parents=True, exist_ok=True)
            stale_old.write_bytes(b"OLD")
            with patch.dict(os.environ, clean_env, clear=False), patch.object(engines, "ensure_cached_file", side_effect=fake_ensure):
                got_again = resolve_model_fixture(poly_plan, cache_dir=cache, inferyard_bin=Path("/bin/true"), env={})
            self.assertEqual(got_again, expected_gguf)
            self.assertTrue(is_multimodal_fixture(poly_plan, got_again, cache))
            self.assertEqual(downloads[0][2], POLYSTRATA_MODEL_SHA256)

            downloads.clear()
            with patch.dict(os.environ, clean_env, clear=False), patch.object(engines, "ensure_cached_file", side_effect=fake_ensure):
                strata_got = resolve_model_fixture(strata_plan, cache_dir=cache, inferyard_bin=Path("/bin/true"), env={})
                splash_got = resolve_model_fixture(splash_plan, cache_dir=cache, inferyard_bin=Path("/bin/true"), env={})
            self.assertEqual(strata_got, cache / "strata" / "inferyard-tiny-muse-glimmer" / STRATA_MODEL_FILENAME)
            self.assertEqual(splash_got, cache / "splash" / "inferyard-tiny-splash-flint" / SPLASH_MODEL_FILENAME)
            self.assertFalse(is_multimodal_fixture(strata_plan, strata_got, cache))
            self.assertFalse(is_multimodal_fixture(splash_plan, splash_got, cache))
            dl_shas = {d[1].name: d[2] for d in downloads}
            self.assertEqual(dl_shas[STRATA_MODEL_FILENAME], STRATA_MODEL_SHA256)
            self.assertEqual(dl_shas[SPLASH_MODEL_FILENAME], SPLASH_MODEL_SHA256)
            self.assertTrue((strata_got.parent / STRATA_TOKENIZER_FILES[0]).is_file())
            self.assertTrue((splash_got.parent / SPLASH_DRAFT_FILES[1][0]).is_file())

            override_gguf = root / "override.gguf"
            override_gguf.write_bytes(b"OVR")
            downloads.clear()
            with patch.dict(os.environ, {"INFERYARD_GATE_POLYSTRATA_MODEL": str(override_gguf)}, clear=False), patch.object(
                engines, "ensure_cached_file", side_effect=fake_ensure
            ):
                self.assertEqual(
                    resolve_model_fixture(poly_plan, cache_dir=cache, inferyard_bin=Path("/bin/true"), env={}),
                    override_gguf.resolve(),
                )
            self.assertEqual(downloads, [])

    def test_ninfer_gguf_and_hf_auto_downloads_forward_sha256_and_respect_prestaged(self) -> None:
        win_host = _host("windows", "amd64", cuda=True, gpu="NVIDIA GeForce RTX 4090", vram=24576, rtx="40")
        ninfer_plan = plan_track_runs(self.catalog, win_host, tracks=("ninfer",))[0][0]
        linux_host = _host("linux", "amd64", cuda=True, gpu="NVIDIA GeForce RTX 4090", vram=24576, rtx="40")
        gguf_plan = plan_track_runs(self.catalog, linux_host, tracks=("llama-cpp-upstream",))[0][0]
        vllm_plan = plan_track_runs(self.catalog, linux_host, tracks=("vllm",))[0][0]

        calls: list[tuple[str, Path, str, tuple[str, ...]]] = []

        def fake_ensure(
            url: str,
            dest: Path,
            *,
            expected_sha256: str = "",
            fallback_urls: Sequence[str] = (),
            **_: float,
        ) -> Path:
            calls.append((url, dest, expected_sha256, tuple(fallback_urls)))
            dest.parent.mkdir(parents=True, exist_ok=True)
            dest.write_bytes(b"BIN")
            return dest

        with tempfile.TemporaryDirectory() as tmp:
            cache = Path(tmp) / "cache"
            clean_env = {
                "INFERYARD_GATE_NINFER_MODEL": "",
                "INFERYARD_GATE_GGUF_MODEL": "",
                "INFERYARD_GATE_VLLM_MODEL": "",
            }
            with patch.dict(os.environ, clean_env, clear=False), patch.object(engines, "ensure_cached_file", side_effect=fake_ensure):
                nf_got = resolve_model_fixture(ninfer_plan, cache_dir=cache, inferyard_bin=Path("/bin/true"), env={})
                gg_got = resolve_model_fixture(gguf_plan, cache_dir=cache, inferyard_bin=Path("/bin/true"), env={})
                hf_got = resolve_model_fixture(vllm_plan, cache_dir=cache, inferyard_bin=Path("/bin/true"), env={})

            self.assertEqual(nf_got, cache / "ninfer" / NINFER_MODEL_FILENAME)
            self.assertEqual(gg_got, cache / "gguf" / GGUF_MODEL_FILENAME)
            self.assertEqual(hf_got, cache / "hf" / "inferyard-tiny-gemma4-vl-hd256")
            self.assertTrue(all(url.startswith("https://modelscope.cn/models/EvoLocal/") for url, _, _, _ in calls))
            self.assertTrue(all(fbs and fbs[0].startswith("https://huggingface.co/evolocal/") for _, _, _, fbs in calls))

            sha_by_name = {dest.name: sha for _, dest, sha, _ in calls}
            self.assertEqual(sha_by_name[NINFER_MODEL_FILENAME], NINFER_MODEL_SHA256)
            self.assertEqual(sha_by_name[GGUF_MODEL_FILENAME], GGUF_MODEL_SHA256)
            self.assertEqual(sha_by_name[GGUF_MMPROJ_FILENAME], GGUF_MMPROJ_SHA256)
            self.assertIn("source.json", sha_by_name)
            self.assertEqual(sha_by_name["model.safetensors"], HF_MODEL_WEIGHTS_SHA256)
            hf_names = tuple(dest.name for _, dest, _, _ in calls if dest.parent == hf_got)
            self.assertEqual(hf_names, HF_MODEL_FILES)

            stale_nf = cache / "ninfer" / "qwen3_5_4b_v3.ninfer"
            stale_nf.write_bytes(b"STALE")
            calls.clear()
            with patch.dict(os.environ, clean_env, clear=False), patch.object(engines, "ensure_cached_file", side_effect=fake_ensure):
                self.assertEqual(
                    resolve_model_fixture(ninfer_plan, cache_dir=cache, inferyard_bin=Path("/bin/true"), env={}),
                    cache / "ninfer" / NINFER_MODEL_FILENAME,
                )
            self.assertEqual([dest.name for _, dest, _, _ in calls], [NINFER_MODEL_FILENAME])

            override_nf = Path(tmp) / "custom-user.ninfer"
            override_nf.write_bytes(b"USER")
            calls.clear()
            with patch.dict(os.environ, {"INFERYARD_GATE_NINFER_MODEL": str(override_nf)}, clear=False), patch.object(
                engines, "ensure_cached_file", side_effect=fake_ensure
            ):
                self.assertEqual(
                    resolve_model_fixture(ninfer_plan, cache_dir=cache, inferyard_bin=Path("/bin/true"), env={}),
                    override_nf.resolve(),
                )
            self.assertEqual(calls, [])

    def test_mlx_acquire_uses_modelscope_primary_and_falls_back_to_hf(self) -> None:
        mac_host = _host("darwin", "arm64", metal=True, macos_version="26.4", apple_silicon_gen=4)
        mlx_plan = plan_track_runs(self.catalog, mac_host, tracks=("mlx-lm",))[0][0]
        seen_sources: list[str] = []

        def fake_run(cmd: list[str], **_: dict[str, str] | bool) -> subprocess.CompletedProcess[str]:
            src = cmd[cmd.index("--source") + 1]
            out = Path(cmd[cmd.index("--out") + 1])
            seen_sources.append(src)
            if src == MLX_MODEL_SOURCE:
                return subprocess.CompletedProcess(cmd, 1, "", "modelscope transient error")
            out.mkdir(parents=True, exist_ok=True)
            (out / "config.json").write_text("{}", encoding="utf-8")
            (out / "model.safetensors").write_bytes(b"W")
            return subprocess.CompletedProcess(cmd, 0, "ok", "")

        with tempfile.TemporaryDirectory() as tmp:
            cache = Path(tmp) / "cache"
            with patch.dict(os.environ, {"INFERYARD_GATE_MLX_MODEL": ""}, clear=False), patch.object(
                engines.subprocess, "run", side_effect=fake_run
            ):
                got = resolve_model_fixture(mlx_plan, cache_dir=cache, inferyard_bin=Path("/bin/inferyard"), env={})
            self.assertEqual(got, cache / "mlx" / "inferyard-tiny-gemma4-vl-mlx-4bit")
            self.assertEqual(seen_sources, [MLX_MODEL_SOURCE, MLX_MODEL_FALLBACK_SOURCE])
            self.assertTrue(MLX_MODEL_SOURCE.startswith("https://modelscope.cn/EvoLocal/"))

    def test_attested_model_id_distinguishes_auto_tiny_from_local_overrides(self) -> None:
        mac_host = _host("darwin", "arm64", metal=True, macos_version="26.4", apple_silicon_gen=4)
        win_host = _host("windows", "amd64", cuda=True, gpu="NVIDIA GeForce RTX 4090", vram=24576, rtx="40")
        poly_plan = plan_track_runs(self.catalog, mac_host, tracks=("polystrata",))[0][0]
        ninfer_plan = plan_track_runs(self.catalog, win_host, tracks=("ninfer",))[0][0]
        gguf_plan = plan_track_runs(self.catalog, mac_host, tracks=("llama-cpp-upstream",))[0][0]

        with tempfile.TemporaryDirectory() as tmp:
            cache = Path(tmp) / "cache"
            auto_poly = cache / "polystrata" / "inferyard-tiny-gemma4-vl" / POLYSTRATA_MODEL_FILENAME
            local_poly = cache / "polystrata" / "LFM2-8B-A1B.gguf"
            auto_nf = cache / "ninfer" / NINFER_MODEL_FILENAME
            local_nf = cache / "ninfer" / "custom.ninfer"
            auto_gguf = cache / "gguf" / GGUF_MODEL_FILENAME
            override_gguf = Path(tmp) / "my-private-model.gguf"

            self.assertEqual(attested_model_id(poly_plan, auto_poly, cache), POLYSTRATA_MODEL_ID)
            self.assertEqual(attested_model_id(poly_plan, local_poly, cache), "local-polystrata-fixture")
            self.assertEqual(attested_model_id(ninfer_plan, auto_nf, cache), NINFER_MODEL_ID)
            self.assertEqual(attested_model_id(ninfer_plan, local_nf, cache), "local-ninfer-fixture")
            self.assertEqual(attested_model_id(gguf_plan, auto_gguf, cache), GGUF_MODEL_ID)
            self.assertEqual(attested_model_id(gguf_plan, override_gguf, cache), "local-llama-cpp-fixture")
            self.assertTrue(is_multimodal_fixture(poly_plan, auto_poly, cache))
            self.assertFalse(is_multimodal_fixture(poly_plan, local_poly, cache))
            self.assertTrue(is_multimodal_fixture(gguf_plan, auto_gguf, cache))
            self.assertFalse(is_multimodal_fixture(gguf_plan, override_gguf, cache))

    def test_build_launch_spec_only_attaches_declared_mmproj_for_matching_model(self) -> None:
        mac_host = _host("darwin", "arm64", metal=True, macos_version="26.4", apple_silicon_gen=4)
        plans = {p.track: p for p in plan_track_runs(self.catalog, mac_host, tracks=("llama-cpp-upstream", "polystrata", "strata"))[0]}
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            models_dir = root / "models"
            models_dir.mkdir()
            vl_gguf = models_dir / GGUF_MODEL_FILENAME
            vl_gguf.write_bytes(b"GGUF")
            other_gguf = models_dir / "other-text.gguf"
            other_gguf.write_bytes(b"GGUF")
            mmproj = models_dir / GGUF_MMPROJ_FILENAME
            mmproj.write_bytes(b"MMPROJ")
            (models_dir / "source.json").write_text(
                f'{{"definition":"remote_model_source.v3","kind":"gguf","path":"{GGUF_MODEL_FILENAME}","companions":[{{"role":"mmproj","path":"{GGUF_MMPROJ_FILENAME}"}}]}}',
                encoding="utf-8",
            )
            eng_dir = root / "engine"
            eng_dir.mkdir()
            (eng_dir / "strata-vision").write_bytes(b"BIN")
            (eng_dir / "strata-vision.exe").write_bytes(b"BIN")

            vl_llama = build_launch_spec(plans["llama-cpp-upstream"], executable=eng_dir / "llama-server", engine_dir=eng_dir, model_path=vl_gguf, port=48857, work_dir=root / "w1")
            self.assertIn("--mmproj", vl_llama.argv)
            other_llama = build_launch_spec(plans["llama-cpp-upstream"], executable=eng_dir / "llama-server", engine_dir=eng_dir, model_path=other_gguf, port=48857, work_dir=root / "w2")
            self.assertNotIn("--mmproj", other_llama.argv)

            (root / "w3").mkdir()
            (root / "w4").mkdir()
            (root / "w5").mkdir()
            (eng_dir / "components").mkdir()
            vl_poly = build_launch_spec(plans["polystrata"], executable=eng_dir / "py", engine_dir=eng_dir, model_path=vl_gguf, port=48857, work_dir=root / "w3")
            self.assertIn('"vision"', (root / "w3" / "strata-gate-config.json").read_text(encoding="utf-8"))
            self.assertNotIn("STRATA_COMPONENTS_DIR", vl_poly.env)
            build_launch_spec(plans["polystrata"], executable=eng_dir / "py", engine_dir=eng_dir, model_path=other_gguf, port=48857, work_dir=root / "w4")
            self.assertNotIn('"vision"', (root / "w4" / "strata-gate-config.json").read_text(encoding="utf-8"))
            strata_launch = build_launch_spec(plans["strata"], executable=eng_dir / "py", engine_dir=eng_dir, model_path=other_gguf, port=48857, work_dir=root / "w5")
            self.assertEqual(strata_launch.env.get("STRATA_COMPONENTS_DIR"), str(eng_dir / "components"))

    def test_build_launch_spec_vllm_mm_budget_and_ninfer_vision_flag(self) -> None:
        cuda_host = _host("linux", "amd64", cuda=True, gpu="NVIDIA GeForce RTX 4090", vram=24576, rtx="40")
        vllm_plan = plan_track_runs(self.catalog, cuda_host, tracks=("vllm",))[0][0]
        vllm_launch = build_launch_spec(vllm_plan, executable=Path("/tmp/python"), engine_dir=Path("/tmp/eng"), model_path=Path("/tmp/hf"), port=19002, work_dir=Path("/tmp"), gpu_vram_mib=24576)
        low_vram_launch = build_launch_spec(vllm_plan, executable=Path("/tmp/python"), engine_dir=Path("/tmp/eng"), model_path=Path("/tmp/hf"), port=19002, work_dir=Path("/tmp"), gpu_vram_mib=2048)
        self.assertEqual((vllm_launch.argv[vllm_launch.argv.index("--max-model-len") + 1], vllm_launch.argv[vllm_launch.argv.index("--max-num-batched-tokens") + 1], vllm_launch.argv[vllm_launch.argv.index("--gpu-memory-utilization") + 1], low_vram_launch.argv[low_vram_launch.argv.index("--gpu-memory-utilization") + 1]), ("4096", "4096", "0.40", "0.80"))

        win_host = _host("windows", "amd64", cuda=True, gpu="NVIDIA GeForce RTX 4090", vram=24576, rtx="40")
        ninfer_plan = plan_track_runs(self.catalog, win_host, tracks=("ninfer",))[0][0]
        vl_launch = build_launch_spec(ninfer_plan, executable=Path("C:/eng/ninfer-serve.exe"), engine_dir=Path("C:/eng"), model_path=Path(f"C:/models/{NINFER_MODEL_FILENAME}"), port=19003, work_dir=Path("C:/tmp"))
        self.assertIn("--vision", vl_launch.argv)
        text_launch = build_launch_spec(ninfer_plan, executable=Path("C:/eng/ninfer-serve.exe"), engine_dir=Path("C:/eng"), model_path=Path("C:/models/qwen3.ninfer"), port=19004, work_dir=Path("C:/tmp"))
        self.assertNotIn("--vision", text_launch.argv)

    def test_prepare_benchmark_candidate_vllm_and_ninfer_startup_args(self) -> None:
        import json as _json
        import tomllib as _tomllib
        from engine_gate import contract_stages as cs
        from engine_gate.models import HostCapabilities, JsonData

        def run_case(family: str, host: HostCapabilities, model_name: str, want_ctx: str) -> None:
            plan = plan_track_runs(self.catalog, host, tracks=(family,))[0][0]
            with tempfile.TemporaryDirectory() as tmp:
                root, seen_ctx = Path(tmp), []
                inst, model_path = root / "installation.json", root / model_name
                inst.write_text('{"executable":"/bin/eng","working_directory":"/tmp"}\n', encoding="utf-8")
                model_path.write_bytes(b"M")

                def fake_run_cli(cmd: list[str], *, env: dict[str, str], timeout_s: float) -> tuple[int, dict[str, JsonData], str]:
                    self.assertIsInstance(env, dict)
                    self.assertGreater(timeout_s, 0)
                    if cmd[1:3] == ["config", "create"]:
                        ctx, out_dir = cmd[cmd.index("--context-size") + 1], Path(cmd[cmd.index("--out") + 1])
                        seen_ctx.append(ctx)
                        out_dir.mkdir(parents=True, exist_ok=True)
                        base = ["-m", "vllm.entrypoints.openai.api_server", "--max-model-len", ctx, "--gpu-memory-utilization", "0.40"] if family == "vllm" else [str(model_path), "--max-context", ctx]
                        (out_dir / "candidate.toml").write_text(f'[engine]\nbinary_path = "/bin/eng"\nworking_directory = "{root.as_posix()}"\nstartup_args = {_json.dumps(base)}\n', encoding="utf-8")
                    return 0, {}, ""

                with patch.object(cs, "run_cli", side_effect=fake_run_cli):
                    _, cand_toml, launch = cs.prepare_benchmark_candidate(
                        plan, inferyard_bin=Path("/bin/inferyard"), executable=Path("/bin/eng"), inst_path=inst,
                        engine_dir=root, model_path=model_path, port=19005, work_dir=root, iso_env={}, gpu_vram_mib=host.gpu_vram_mib,
                    )
                cand_args = _tomllib.loads(cand_toml.read_text(encoding="utf-8"))["engine"]["startup_args"]
                self.assertEqual((seen_ctx, list(launch.argv[1:])), ([want_ctx], cand_args))
                if family == "vllm":
                    want_util = "0.80" if 0 < host.gpu_vram_mib <= 4096 else "0.40"
                    self.assertEqual((cand_args.count("--gpu-memory-utilization"), cand_args[cand_args.index("--gpu-memory-utilization") + 1], cand_args[cand_args.index("--max-model-len") + 1], cand_args[cand_args.index("--max-num-batched-tokens") + 1]), (1, want_util, "4096", "4096"))
                else:
                    self.assertEqual("--vision" in cand_args, model_name == NINFER_MODEL_FILENAME)

        cuda_h, low_h = _host("linux", "amd64", cuda=True, gpu="NVIDIA GeForce RTX 4090", vram=24576, rtx="40"), _host("linux", "amd64", cuda=True, gpu="NVIDIA GeForce MX550", vram=2048)
        win_h = _host("windows", "amd64", cuda=True, gpu="NVIDIA GeForce RTX 4090", vram=24576, rtx="40")
        run_case("vllm", cuda_h, "hf", "4096")
        run_case("vllm", low_h, "hf", "4096")
        run_case("ninfer", win_h, NINFER_MODEL_FILENAME, "2048")
        run_case("ninfer", win_h, "qwen3.ninfer", "2048")


if __name__ == "__main__":
    unittest.main()
