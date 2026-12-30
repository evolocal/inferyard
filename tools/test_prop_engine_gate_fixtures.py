"""Property-based regression tests for engine_gate fixtures, cached downloads, and Splash GGUF draft discovery."""

from __future__ import annotations

import hashlib
import http.client
import io
import json
import os
import random
import socket
import struct
import sys
import tempfile
import unittest
import urllib.request
from pathlib import Path
from types import TracebackType
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))

_ALPHA = "abcdefghijklmnopqrstuvwxyz0123456789"


def _rand_token(rng: random.Random, lo: int = 4, hi: int = 10) -> str:
    return "".join(rng.choice(_ALPHA) for _ in range(rng.randint(lo, hi)))


def _enc_gguf_str(text: str) -> bytes:
    raw = text.encode("utf-8")
    return struct.pack("<Q", len(raw)) + raw


def _enc_gguf_kv(rng: random.Random, key: str, vtype: int | None = None) -> bytes:
    chosen = vtype if vtype is not None else rng.choice((0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12))
    out = _enc_gguf_str(key) + struct.pack("<I", chosen)
    if chosen in (0, 1, 7):
        return out + struct.pack("<B", rng.randint(0, 1))
    if chosen in (2, 3):
        return out + struct.pack("<H", rng.randint(0, 65535))
    if chosen in (4, 5):
        return out + struct.pack("<I", rng.randint(0, 100000))
    if chosen == 6:
        return out + struct.pack("<f", 1.5)
    if chosen == 8:
        return out + _enc_gguf_str("v-" + _rand_token(rng, 2, 12))
    if chosen == 9:
        if rng.random() < 0.5:
            count = rng.randint(0, 4)
            return out + struct.pack("<IQ", 4, count) + (b"\x01\x00\x00\x00" * count)
        count = rng.randint(0, 3)
        return out + struct.pack("<IQ", 8, count) + b"".join(_enc_gguf_str(_rand_token(rng)) for _ in range(count))
    if chosen in (10, 11):
        return out + struct.pack("<Q", rng.randint(0, 1000000))
    return out + struct.pack("<d", 2.25)


def _build_synthetic_gguf(
    rng: random.Random,
    *,
    arch: str,
    name: str,
    version: int = 3,
    extra_before: int = 3,
    extra_after: int = 2,
) -> bytes:
    kvs: list[bytes] = [_enc_gguf_kv(rng, f"meta.pre_{i}") for i in range(extra_before)]
    target_kvs = [
        _enc_gguf_str("general.architecture") + struct.pack("<I", 8) + _enc_gguf_str(arch),
        _enc_gguf_str("general.name") + struct.pack("<I", 8) + _enc_gguf_str(name),
    ]
    rng.shuffle(target_kvs)
    kvs.extend(target_kvs)
    kvs.extend(_enc_gguf_kv(rng, f"meta.post_{i}") for i in range(extra_after))
    return struct.pack("<4sIQQ", b"GGUF", version, 0, len(kvs)) + b"".join(kvs)


class _FakeBytesResp(io.BytesIO):
    def __init__(self, payload: bytes, headers: dict[str, str] | None = None) -> None:
        super().__init__(payload)
        self.headers = headers if headers is not None else {}

    def __enter__(self) -> _FakeBytesResp:
        return self

    def __exit__(self, *_: type[BaseException] | BaseException | TracebackType | None) -> None:
        self.close()


class TestPropEngineGateFixtures(unittest.TestCase):
    def test_prop_p04_resolve_declared_mmproj(self) -> None:
        from engine_gate import fixtures

        seed = 20260004
        rng = random.Random(seed)

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            outside = root / "outside-mmproj.gguf"
            outside.write_bytes(b"OUT")

            for trial in range(80):
                case_dir = root / f"case-{trial}"
                case_dir.mkdir()
                model_name = f"model-{_rand_token(rng, 4, 8)}.gguf"
                other_name = f"other-{_rand_token(rng, 4, 8)}.gguf"
                mmproj_name = f"mmproj-{_rand_token(rng, 3, 7)}.gguf"
                model_file = case_dir / model_name
                other_file = case_dir / other_name
                mmproj_file = case_dir / mmproj_name
                model_file.write_bytes(b"GGUF")
                other_file.write_bytes(b"GGUF")
                mmproj_file.write_bytes(b"MMPROJ")

                role_variant = rng.choice(("mmproj", "MMPROJ", "  MmPrOj  "))
                doc = {
                    "path": model_name,
                    "companions": [
                        {"role": "tokenizer", "path": "tok.json"},
                        {"role": role_variant, "path": mmproj_name},
                    ],
                }
                (case_dir / "source.json").write_text(json.dumps(doc), encoding="utf-8")
                ctx = f"seed={seed} trial={trial} model={model_name} mmproj={mmproj_name}"

                self.assertEqual(fixtures.resolve_declared_mmproj(model_file), mmproj_file, msg=ctx)
                self.assertIsNone(
                    fixtures.resolve_declared_mmproj(other_file),
                    msg=f"non-matching sibling must not get mmproj: {ctx}",
                )

                bad_rel = rng.choice((
                    f"../{outside.name}",
                    f"sub/{mmproj_name}",
                    f"sub\\{mmproj_name}",
                    "missing-mmproj.gguf",
                ))
                bad_doc = {"path": model_name, "companions": [{"role": "mmproj", "path": bad_rel}]}
                (case_dir / "source.json").write_text(json.dumps(bad_doc), encoding="utf-8")
                self.assertIsNone(fixtures.resolve_declared_mmproj(model_file), msg=f"bad_rel={bad_rel!r} {ctx}")

                esc_link = case_dir / f"escape-{trial}.gguf"
                esc_link.symlink_to(outside)
                esc_doc = {"path": model_name, "companions": [{"role": "mmproj", "path": esc_link.name}]}
                (case_dir / "source.json").write_text(json.dumps(esc_doc), encoding="utf-8")
                self.assertIsNone(fixtures.resolve_declared_mmproj(model_file), msg=f"escaped symlink accepted: {ctx}")

                if trial % 4 == 0:
                    (case_dir / "source.json").write_text("{corrupt", encoding="utf-8")
                    self.assertIsNone(fixtures.resolve_declared_mmproj(model_file), msg=f"corrupt json: {ctx}")

    def test_prop_p07_splash_qwen4_gguf_metadata_discovery(self) -> None:
        from engine_gate import engines
        from engine_gate.models import BuildSpec, ReleaseSpec, UpstreamSpec, VerificationSpec

        seed = 20260007
        rng = random.Random(seed)
        qwen4_archs = ("qwen4", "qwen4moe", "qwen4exp", "Qwen4", "QWEN4MOE", "Qwen4Exp")
        other_archs = ("qwen3", "llama", "gemma4", "mistral", "phi3")
        draft_repos = ("incoai/Qwen4-35B-A3B-DFlash2", "RadixArk/Qwen4-35B-A3B-Dflash2")

        dummy_build = BuildSpec("splash-mac", "darwin/arm64", "metal", "metal", "direct_download", True)
        dummy_rel = ReleaseSpec(
            "splash", "splash", "s1", "0.1", "0.1", "official", "stable",
            "https://example.invalid/s", "0.1.0", UpstreamSpec("pinned_manual"),
            VerificationSpec("verified", "2026-12-27T00:00:00Z", ("darwin/arm64",)),
            (dummy_build,),
        )
        splash_plan = engines.EnginePlan(
            track="splash", family="splash", version="0.1", target="darwin/arm64",
            build=dummy_build, release=dummy_rel, model_id="local-splash-fixture",
            model_kind="splash", model_env_var="INFERYARD_GATE_SPLASH_MODEL",
            health_paths=("/ready", "/health"),
        )

        try:
            from engine_gate import splash_draft
        except ImportError:
            splash_draft = None

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            eng_dir = root / "engine"
            eng_dir.mkdir()
            exe = eng_dir / "splash"
            exe.write_bytes(b"BIN")

            for trial in range(60):
                trial_dir = root / f"t-{trial}"
                trial_dir.mkdir()
                hf_hub = trial_dir / "hf-hub"
                repo = rng.choice(draft_repos)
                commit = "".join(rng.choice("0123456789abcdef") for _ in range(40))
                repo_dir = hf_hub / f"models--{repo.replace('/', '--')}"
                (repo_dir / "refs").mkdir(parents=True)
                (repo_dir / "refs" / "main").write_text(commit + "\n", encoding="utf-8")
                snap = repo_dir / "snapshots" / commit
                snap.mkdir(parents=True)
                (snap / "config.json").write_text("{}", encoding="utf-8")
                (snap / "model.safetensors").write_bytes(b"W")

                arch = rng.choice(qwen4_archs)
                ver = rng.choice((2, 3))
                neutral_name = f"blob-{_rand_token(rng, 5, 10)}.gguf"
                q4_file = trial_dir / neutral_name
                q4_file.write_bytes(
                    _build_synthetic_gguf(
                        rng, arch=arch, name=f"Model-{_rand_token(rng)}",
                        version=ver, extra_before=rng.randint(0, 6), extra_after=rng.randint(0, 4),
                    )
                )

                other_dir = trial_dir / "qwen4-eval"
                other_dir.mkdir()
                other_arch = rng.choice(other_archs)
                other_file = other_dir / f"plain-{_rand_token(rng, 4, 8)}.gguf"
                other_file.write_bytes(
                    _build_synthetic_gguf(
                        rng, arch=other_arch, name=f"Other-{_rand_token(rng)}",
                        version=ver, extra_before=rng.randint(0, 5), extra_after=rng.randint(0, 3),
                    )
                )

                env_clean = {
                    "INFERYARD_GATE_SPLASH_DRAFT_MODEL": "",
                    "HF_HUB_CACHE": str(hf_hub),
                    "HUGGINGFACE_HUB_CACHE": "",
                    "HF_HOME": "",
                    "XDG_CACHE_HOME": "",
                }
                ctx = f"seed={seed} trial={trial} arch={arch!r} ver={ver} repo={repo}"
                with patch.dict(os.environ, env_clean, clear=False):
                    q4_launch = engines.build_launch_spec(
                        splash_plan, executable=exe, engine_dir=eng_dir,
                        model_path=q4_file, port=48000 + trial, work_dir=trial_dir,
                    )
                    other_launch = engines.build_launch_spec(
                        splash_plan, executable=exe, engine_dir=eng_dir,
                        model_path=other_file, port=48100 + trial, work_dir=trial_dir,
                    )
                self.assertIn("--draft-model", q4_launch.argv, msg=f"qwen4 GGUF missed auto draft: {ctx}")
                idx = q4_launch.argv.index("--draft-model")
                self.assertEqual(q4_launch.argv[idx + 1], str(snap), msg=ctx)
                self.assertNotIn("--draft-model", other_launch.argv, msg=f"non-qwen4 got draft: {ctx}")

                if splash_draft is not None:
                    got_arch, got_name = splash_draft._read_gguf_identity(q4_file)
                    self.assertEqual(got_arch, arch, msg=ctx)
                    self.assertTrue(got_name.startswith("Model-"), msg=ctx)
                    self.assertTrue(splash_draft._is_splash_qwen4_model(q4_file), msg=ctx)
                    self.assertFalse(splash_draft._is_splash_qwen4_model(other_file), msg=ctx)

                    bad_file = trial_dir / f"bad-{trial}.gguf"
                    bad_kind = trial % 4
                    if bad_kind == 0:
                        bad_file.write_bytes(b"NOPE" + rng.randbytes(rng.randint(0, 40)))
                    elif bad_kind == 1:
                        bad_file.write_bytes(struct.pack("<4sIQQ", b"GGUF", rng.choice((0, 1, 4, 99)), 0, 1))
                    elif bad_kind == 2:
                        full = _build_synthetic_gguf(rng, arch=arch, name="Trunc", extra_before=3)
                        bad_file.write_bytes(full[: rng.randint(1, max(1, len(full) // 2))])
                    else:
                        bad_file.write_bytes(
                            struct.pack("<4sIQQ", b"GGUF", 3, 0, 1) + _enc_gguf_str("bad.key") + struct.pack("<I", 999)
                        )
                    b_arch, b_name = splash_draft._read_gguf_identity(bad_file)
                    self.assertIsInstance(b_arch, str, msg=ctx)
                    self.assertIsInstance(b_name, str, msg=ctx)
                    if bad_kind in (0, 1):
                        self.assertEqual((b_arch, b_name), ("", ""), msg=ctx)

    def test_prop_p10_resolve_model_fixture_ignores_stale_ninfer(self) -> None:
        from engine_gate import engines
        from engine_gate.models import BuildSpec, ReleaseSpec, UpstreamSpec, VerificationSpec

        seed = 20260010
        rng = random.Random(seed)
        nf_build = BuildSpec("nf-win", "windows/amd64", "cuda", "cuda", "direct_download", True)
        nf_rel = ReleaseSpec(
            "ninfer", "ninfer", "nf-1", "1.0", "1.0", "official", "stable",
            "https://example.invalid/nf", "0.1.0", UpstreamSpec("pinned_manual"),
            VerificationSpec("verified", "2026-12-25T00:00:00Z", ("windows/amd64:cuda",)),
            (nf_build,),
        )
        nf_plan = engines.EnginePlan(
            track="ninfer", family="ninfer", version="1.0", target="windows/amd64:cuda",
            build=nf_build, release=nf_rel, model_id=engines.NINFER_MODEL_ID,
            model_kind="ninfer", model_env_var="INFERYARD_GATE_NINFER_MODEL",
            health_paths=("/health",), cleanup_large_extract=True,
        )

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for trial in range(60):
                cache = root / f"cache-{trial}"
                for idx in range(rng.randint(1, 5)):
                    sub = rng.choice((cache, cache / "ninfer", cache / "ninfer" / _rand_token(rng), cache / _rand_token(rng)))
                    sub.mkdir(parents=True, exist_ok=True)
                    stale = sub / f"stale-{_rand_token(rng, 4, 9)}-{idx}.ninfer"
                    stale.write_bytes(b"STALE")

                seen: list[tuple[str, Path, str]] = []

                def fake_ensure(
                    url: str, dest: Path, *, expected_sha256: str = "", _seen: list[tuple[str, Path, str]] = seen, **_: str | int | float | bool | None
                ) -> Path:
                    _seen.append((url, dest, expected_sha256))
                    dest.parent.mkdir(parents=True, exist_ok=True)
                    dest.write_bytes(b"PINNED")
                    return dest

                ctx = f"seed={seed} trial={trial}"
                with patch.dict(os.environ, {"INFERYARD_GATE_NINFER_MODEL": ""}, clear=False), patch.object(
                    engines, "ensure_cached_file", side_effect=fake_ensure
                ):
                    got = engines.resolve_model_fixture(nf_plan, cache_dir=cache, inferyard_bin=Path("/bin/true"), env={})

                want = cache / "ninfer" / engines.NINFER_MODEL_FILENAME
                self.assertEqual(got, want, msg=f"stale ninfer picked instead of pinned: {ctx}")
                self.assertEqual(len(seen), 1, msg=ctx)
                self.assertEqual(seen[0], (engines.NINFER_MODEL_URL, want, engines.NINFER_MODEL_SHA256), msg=ctx)

                override_path = root / f"ovr-{trial}.ninfer"
                override_path.write_bytes(b"OVR")
                seen.clear()
                with patch.dict(os.environ, {"INFERYARD_GATE_NINFER_MODEL": str(override_path)}, clear=False), patch.object(
                    engines, "ensure_cached_file", side_effect=fake_ensure
                ):
                    got_ovr = engines.resolve_model_fixture(nf_plan, cache_dir=cache, inferyard_bin=Path("/bin/true"), env={})
                self.assertEqual(got_ovr, override_path.resolve(), msg=ctx)
                self.assertEqual(seen, [], msg=ctx)

    def test_prop_p13a_ensure_cached_file_short_read_and_sha_repair(self) -> None:
        from engine_gate import _util

        seed = 20260131
        rng = random.Random(seed)

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for trial in range(50):
                full_len = rng.randint(16, 4096)
                cut_len = rng.randint(1, full_len - 1)
                full_body = rng.randbytes(full_len)
                short_body = full_body[:cut_len]
                sockets_to_close: list[socket.socket] = []

                def make_short_resp(
                    req: urllib.request.Request,
                    *,
                    _full_len: int = full_len,
                    _short_body: bytes = short_body,
                    _socks: list[socket.socket] = sockets_to_close,
                    **_: float,
                ) -> http.client.HTTPResponse:
                    if not req.full_url:
                        raise ValueError("empty url")
                    raw = f"HTTP/1.1 200 OK\r\nContent-Length: {_full_len}\r\n\r\n".encode() + _short_body
                    c_sock, s_sock = socket.socketpair()
                    _socks.append(c_sock)
                    with s_sock:
                        s_sock.sendall(raw)
                    resp = http.client.HTTPResponse(c_sock)
                    resp.begin()
                    return resp

                dest = root / f"short-{trial}.bin"
                ctx = f"seed={seed} trial={trial} full_len={full_len} cut_len={cut_len}"
                try:
                    with patch.object(_util.urllib.request, "urlopen", side_effect=make_short_resp), patch.object(
                        _util.time, "sleep"
                    ):
                        with self.assertRaises(http.client.IncompleteRead, msg=ctx):
                            _util.ensure_cached_file("https://primary.invalid/file.bin", dest)
                finally:
                    for sock in sockets_to_close:
                        sock.close()
                self.assertFalse(dest.exists(), msg=f"truncated file must not be published: {ctx}")

            for trial in range(50):
                payload = rng.randbytes(rng.randint(32, 1024))
                good_sha = hashlib.sha256(payload).hexdigest()
                corrupt = bytearray(payload)
                pos = rng.randrange(len(corrupt))
                corrupt[pos] ^= 0xFF
                dest = root / f"sha-{trial}.bin"
                dest.write_bytes(bytes(corrupt))
                seen_urls: list[str] = []

                def fake_open(
                    req: urllib.request.Request,
                    *,
                    _seen_urls: list[str] = seen_urls,
                    _trial: int = trial,
                    _payload: bytes = payload,
                    **_: float,
                ) -> _FakeBytesResp:
                    _seen_urls.append(req.full_url)
                    if "primary.invalid" in req.full_url and _trial % 2 == 0:
                        return _FakeBytesResp(_payload[: len(_payload) // 2], {"Content-Length": str(len(_payload))})
                    return _FakeBytesResp(_payload, {"Content-Length": str(len(_payload))})

                ctx = f"seed={seed} sha_trial={trial}"
                with patch.object(_util.urllib.request, "urlopen", side_effect=fake_open), patch.object(_util.time, "sleep"):
                    got = _util.ensure_cached_file(
                        "https://primary.invalid/a.bin",
                        dest,
                        expected_sha256=good_sha,
                        fallback_urls=("https://fallback.invalid/a.bin",),
                    )
                self.assertEqual(got, dest, msg=ctx)
                self.assertEqual(dest.read_bytes(), payload, msg=ctx)
                self.assertGreaterEqual(len(seen_urls), 1, msg=ctx)

                seen_urls.clear()
                with patch.object(_util.urllib.request, "urlopen", side_effect=fake_open):
                    got_cached = _util.ensure_cached_file("https://primary.invalid/a.bin", dest, expected_sha256=good_sha)
                self.assertEqual(got_cached, dest, msg=ctx)
                self.assertEqual(seen_urls, [], msg=f"valid cached file should not re-download: {ctx}")

    def test_prop_p13b_attested_model_id_redacts_local_overrides(self) -> None:
        from engine_gate import engines
        from engine_gate.models import BuildSpec, ReleaseSpec, UpstreamSpec, VerificationSpec

        self.assertTrue(hasattr(engines, "attested_model_id"), msg="P-13b engines.attested_model_id missing")
        seed = 20260132
        rng = random.Random(seed)
        kinds = (
            ("llama-cpp", "gguf", engines.GGUF_MODEL_ID),
            ("mlx-lm", "mlx_dir", engines.MLX_MODEL_ID),
            ("vllm", "hf_dir", engines.HF_MODEL_ID),
            ("polystrata", "polystrata", engines.POLYSTRATA_MODEL_ID),
            ("ninfer", "ninfer", engines.NINFER_MODEL_ID),
        )
        dummy_build = BuildSpec("b1", "darwin/arm64", "metal", "metal", "direct_download", True)

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            cache = root / "cache"
            for trial in range(60):
                family, kind, model_id = rng.choice(kinds)
                rel = ReleaseSpec(
                    family, family, "r1", "1.0", "1.0", "official", "stable",
                    "https://example.invalid/r", "0.1.0", UpstreamSpec("pinned_manual"),
                    VerificationSpec("verified", "2026-12-24T00:00:00Z", ("darwin/arm64",)),
                    (dummy_build,),
                )
                plan = engines.EnginePlan(
                    track=family, family=family, version="1.0", target="darwin/arm64",
                    build=dummy_build, release=rel, model_id=model_id,
                    model_kind=kind, model_env_var="INFERYARD_GATE_TEST_MODEL", health_paths=("/health",),
                )
                default_path = engines._default_fixture_path(kind, cache)
                assert default_path is not None
                ctx = f"seed={seed} trial={trial} family={family} kind={kind}"
                self.assertEqual(engines.attested_model_id(plan, default_path, cache), model_id, msg=ctx)

                secret_seg = f"private-{_rand_token(rng, 5, 10)}"
                override_path = root / secret_seg / f"{_rand_token(rng, 4, 8)}.gguf"
                got = engines.attested_model_id(plan, override_path, cache)
                self.assertEqual(got, f"local-{family}-fixture", msg=ctx)
                self.assertNotIn(secret_seg, got, msg=ctx)


if __name__ == "__main__":
    unittest.main()
