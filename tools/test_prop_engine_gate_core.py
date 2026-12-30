"""Property-based regression tests for engine_gate diagnostics, isolation, host, manifest, and chat metrics."""

from __future__ import annotations

import os
import random
import socket
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))

type _JsonVal = str | int | float | bool | None | list[_JsonVal] | dict[str, _JsonVal]

_ALPHA = "abcdefghijklmnopqrstuvwxyz0123456789"
_SAFE_WORDS = (
    "loading", "weights", "layer", "tensor", "kvcache", "warmup", "token",
    "worker", "server", "engine", "batch", "quant", "context", "device",
)


def _rand_token(rng: random.Random, lo: int = 4, hi: int = 10) -> str:
    return "".join(rng.choice(_ALPHA) for _ in range(rng.randint(lo, hi)))


def _rand_noise(rng: random.Random) -> str:
    words = [rng.choice(_SAFE_WORDS) + "-" + _rand_token(rng, 2, 5) for _ in range(rng.randint(2, 6))]
    return " ".join(words)


def _rand_case(rng: random.Random, text: str) -> str:
    mode = rng.randrange(3)
    if mode == 0:
        return text.lower()
    if mode == 1:
        return text.upper()
    return "".join(ch.upper() if rng.random() < 0.5 else ch.lower() for ch in text)


class TestPropEngineGateCore(unittest.TestCase):
    def test_prop_p09_model_incompatibility_and_suspect_paths(self) -> None:
        from engine_gate import diagnose
        from engine_gate._util import REPO_ROOT

        hints = (
            "unsupported a/b geometry",
            "gdn control: unsupported",
            "unknown model architecture",
            "unsupported model architecture",
            "unsupported model type",
            "unsupported tensor type",
            "unsupported gguf version",
            "unsupported container version",
        )
        stages = ("prepare", "start_health", "inference", "mini_benchmark", "auto_tune")
        seed = 20260909
        rng = random.Random(seed)

        for fam, rel_paths in diagnose._SUSPECT_FILES_BY_FAMILY.items():
            for rel in rel_paths:
                self.assertTrue(
                    (REPO_ROOT / rel).exists(),
                    msg=f"P-09 suspect path missing on disk: family={fam!r} path={rel!r}",
                )

        for trial in range(80):
            stage = rng.choice(stages)
            hint = _rand_case(rng, rng.choice(hints))
            if rng.random() < 0.5:
                reason = f"{_rand_noise(rng)}: {hint} ({_rand_noise(rng)})"
                tail = _rand_noise(rng)
            else:
                reason = f"stage {stage} failed: {_rand_noise(rng)}"
                tail = f"{_rand_noise(rng)}\n{hint}\n{_rand_noise(rng)}"
            fclass, action = diagnose.classify_failure(stage, reason, tail)
            ctx = f"seed={seed} trial={trial} stage={stage!r} hint={hint!r}"
            self.assertEqual(fclass, "model_architecture_or_geometry_unsupported", msg=ctx)
            self.assertEqual(action, diagnose.ACTION_BLOCK_AND_REPORT, msg=ctx)

    def test_prop_p18a_strata_feed_check_failed_transient(self) -> None:
        from engine_gate import diagnose

        stages = ("prepare", "start_health", "inference", "mini_benchmark", "auto_tune")
        seed = 20260181
        rng = random.Random(seed)

        for trial in range(80):
            stage = rng.choice(stages)
            marker = _rand_case(rng, "strata_feed_check_failed")
            if rng.random() < 0.5:
                reason = f"{_rand_noise(rng)} {marker} {_rand_noise(rng)}"
                tail = _rand_noise(rng)
            else:
                reason = _rand_noise(rng)
                tail = f"{_rand_noise(rng)}\n{marker}\n{_rand_noise(rng)}"
            fclass, action = diagnose.classify_failure(stage, reason, tail)
            ctx = f"seed={seed} trial={trial} stage={stage!r} marker={marker!r}"
            self.assertEqual(fclass, diagnose.CLASS_INFRA_TRANSIENT, msg=ctx)
            self.assertEqual(action, diagnose.ACTION_RETRY_TRANSIENT, msg=ctx)
            self.assertTrue(diagnose.is_retryable_failure(stage, reason, tail), msg=ctx)

    def test_prop_p17a_redact_text_windows_spaced_and_gate_tmp(self) -> None:
        from engine_gate import diagnose

        seed = 20260171
        rng = random.Random(seed)
        drives = "CDEFGHcdefgh"
        seps = ("\\", "\\\\", "/")
        slugs = ("cli", "strata", "polystrata", "llama-cpp", "ninfer_win")

        for trial in range(80):
            drive = rng.choice(drives)
            sep = rng.choice(seps)
            users_tok = _rand_case(rng, "Users")
            first = "Usr" + _rand_token(rng, 4, 8)
            last = "Own" + _rand_token(rng, 4, 8)
            username = f"{first} {last}" if trial % 3 != 0 else first
            tmp_suffix = _rand_token(rng, 7, 12)
            tmp_dir = f"inferyard-gate-{rng.choice(slugs)}-{tmp_suffix}"
            win_path = f"{drive}:{sep}{users_tok}{sep}{username}{sep}AppData{sep}Local{sep}Temp{sep}{tmp_dir}{sep}bin"
            raw = f"Command ['{win_path}'] failed at {win_path}"
            redacted = diagnose.redact_text(raw)
            ctx = f"seed={seed} trial={trial} raw={raw!r} redacted={redacted!r}"
            self.assertNotIn(first, redacted, msg=ctx)
            self.assertNotIn(username, redacted, msg=ctx)
            self.assertNotIn(tmp_suffix, redacted, msg=ctx)
            self.assertIn("inferyard-gate-<tmp>", redacted, msg=ctx)
            self.assertEqual(diagnose.redact_text(redacted), redacted, msg=f"not idempotent: {ctx}")

    def test_prop_p14a_isolated_path_mise_shims_and_mirror_env(self) -> None:
        from engine_gate import _util

        seed = 20260141
        rng = random.Random(seed)
        mirror_keys = (
            "UV_DEFAULT_INDEX", "UV_INDEX_URL", "UV_EXTRA_INDEX_URL",
            "PIP_INDEX_URL", "PIP_EXTRA_INDEX_URL",
            "MISE_DATA_DIR", "MISE_CACHE_DIR", "MISE_CONFIG_DIR", "MISE_TRUSTED_CONFIG_PATHS",
        )

        with tempfile.TemporaryDirectory() as tmp:
            work_root = Path(tmp)
            for trial in range(70):
                custom_mise = f"/opt/custom-{_rand_token(rng, 4, 7)}/mise-home"
                shim_variants = [
                    f"/home/runner/.local/share/{_rand_case(rng, 'mise')}/{_rand_case(rng, 'shims')}",
                    f"/opt/cache/{_rand_case(rng, 'mise-data')}/{_rand_case(rng, 'shims')}/",
                    f"{custom_mise}/shims",
                    f"{custom_mise}/SHIMS/",
                    f"C:\\Users\\runner\\AppData\\Local\\{_rand_case(rng, 'mise')}\\shims",
                ]
                prefix_real = [f"/opt/tool-{_rand_token(rng, 3, 6)}/bin", f"/usr/local/bin-{trial}"]
                base_tok = _rand_token(rng, 5, 8)
                valid_entries = [
                    f"/usr/bin/{base_tok}",
                    f"/usr/bin/{base_tok.upper()}",
                    f"/opt/extra-{trial}/bin",
                ]
                raw_parts = [
                    *rng.sample(shim_variants, k=rng.randint(2, len(shim_variants))),
                    valid_entries[0],
                    valid_entries[0] + "/",
                    valid_entries[1],
                    prefix_real[0],
                    valid_entries[2],
                    valid_entries[2],
                    "",
                ]
                rng.shuffle(raw_parts)
                raw_path = os.pathsep.join(raw_parts)

                env_patch: dict[str, str] = {"PATH": raw_path, "MISE_DATA_DIR": custom_mise}
                expected_preserved: dict[str, str] = {"MISE_DATA_DIR": custom_mise}
                for key in mirror_keys:
                    if key == "MISE_DATA_DIR":
                        continue
                    if rng.random() < 0.7:
                        val = f"https://mirror.invalid/{_rand_token(rng, 4, 8)}" if "INDEX" in key else f"/var/{_rand_token(rng, 4, 8)}"
                        env_patch[key] = val
                        expected_preserved[key] = val

                work_dir = work_root / f"w-{trial}"
                with patch.dict(os.environ, env_patch, clear=False), patch.object(
                    _util, "_resolve_real_tool_dirs", return_value=prefix_real
                ):
                    sanitized = _util._sanitize_isolated_path(raw_path)
                    iso = _util.isolated_env(work_dir)

                parts = [p for p in sanitized.split(os.pathsep) if p]
                ctx = f"seed={seed} trial={trial} raw={raw_path!r} sanitized={sanitized!r}"
                for p in parts:
                    low = p.replace("\\", "/").rstrip("/").lower()
                    self.assertFalse(low.endswith("/mise/shims") or low == "mise/shims", msg=ctx)
                    self.assertFalse(low.endswith("/mise-data/shims") or low == "mise-data/shims", msg=ctx)
                    self.assertNotEqual(low, f"{custom_mise.lower()}/shims", msg=ctx)
                norm_seen = [p.replace("\\", "/").rstrip("/").lower() if os.name == "nt" else p.replace("\\", "/").rstrip("/") for p in parts]
                self.assertEqual(len(norm_seen), len(set(norm_seen)), msg=f"duplicates remained: {ctx}")
                if os.name != "nt":
                    self.assertIn(valid_entries[0], norm_seen, msg=ctx)
                    self.assertIn(valid_entries[1], norm_seen, msg=ctx)
                for key, want in expected_preserved.items():
                    self.assertEqual(iso.get(key), want, msg=f"missing preserved key {key}: {ctx}")

    def test_prop_p14a_ninfer_default_health_timeout(self) -> None:
        from engine_gate import contract
        from engine_gate.engines import EnginePlan
        from engine_gate.models import BuildSpec, ReleaseSpec, UpstreamSpec, VerificationSpec

        self.assertTrue(
            hasattr(contract, "effective_health_timeout_s"),
            msg="P-14a contract.effective_health_timeout_s missing",
        )
        seed = 20260142
        rng = random.Random(seed)
        families = ("llama-cpp", "mlx-lm", "vllm", "omlx", "splash", "strata", "polystrata", "ninfer")
        dummy_build = BuildSpec("b1", "windows/amd64", "cuda", "cuda", "direct_download", True)
        dummy_rel = ReleaseSpec(
            "ninfer", "ninfer", "r1", "1.0", "1.0", "official", "stable",
            "https://example.invalid/r", "0.1.0", UpstreamSpec("pinned_manual"),
            VerificationSpec("verified", "2026-12-24T00:00:00Z", ("windows/amd64:cuda",)),
            (dummy_build,),
        )

        for trial in range(60):
            fam = "ninfer" if trial % 2 == 0 else rng.choice(families)
            timeout_val = 180.0 if trial % 3 == 0 else float(rng.choice((15, 30, 60, 120, 240, 420, 900)))
            plan = EnginePlan(
                track=fam, family=fam, version="1.0", target="windows/amd64:cuda",
                build=dummy_build, release=dummy_rel, model_id="m", model_kind="ninfer",
                model_env_var="INFERYARD_GATE_NINFER_MODEL", health_paths=("/health",),
            )
            opts = contract.ContractOptions(
                inferyard_bin=Path("/bin/true"), cache_dir=Path("/tmp"), health_timeout_s=timeout_val,
            )
            got = contract.effective_health_timeout_s(plan, opts)
            ctx = f"seed={seed} trial={trial} fam={fam!r} timeout={timeout_val}"
            if fam == "ninfer" and timeout_val == 180.0:
                self.assertGreaterEqual(got, 360.0, msg=ctx)
                self.assertEqual(got, contract.NINFER_HEALTH_TIMEOUT_S, msg=ctx)
            else:
                self.assertEqual(got, timeout_val, msg=ctx)

    def test_prop_p14b_isolated_env_windows_system_and_tmp(self) -> None:
        from engine_gate import _util

        seed = 20260143
        rng = random.Random(seed)
        win_keys = (
            "SYSTEMDRIVE", "PROGRAMFILES", "PROGRAMFILES(X86)", "PROGRAMDATA",
            "COMMONPROGRAMFILES", "ALLUSERSPROFILE", "OS",
            "PROCESSOR_ARCHITECTURE", "NUMBER_OF_PROCESSORS",
        )

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for trial in range(60):
                env_patch: dict[str, str] = {
                    "TMPDIR": f"/host/tmp/{_rand_token(rng)}",
                    "TEMP": f"/host/temp/{_rand_token(rng)}",
                    "TMP": f"/host/tmp2/{_rand_token(rng)}",
                    "PATH": "/usr/bin",
                }
                chosen: dict[str, str] = {}
                for k in win_keys:
                    if rng.random() < 0.75 or not chosen:
                        v = f"val-{_rand_token(rng, 3, 8)}"
                        env_patch[k] = v
                        chosen[k] = v

                work_dir = root / f"iso-{trial}"
                with patch.dict(os.environ, env_patch, clear=False), patch.object(
                    _util, "_resolve_real_tool_dirs", return_value=[]
                ):
                    iso = _util.isolated_env(work_dir)

                want_tmp = str(work_dir / "tmp")
                ctx = f"seed={seed} trial={trial} chosen={chosen!r}"
                self.assertTrue((work_dir / "tmp").is_dir(), msg=ctx)
                for tk in ("TMPDIR", "TEMP", "TMP"):
                    self.assertEqual(iso.get(tk), want_tmp, msg=f"key={tk} {ctx}")
                for wk, wv in chosen.items():
                    self.assertEqual(iso.get(wk), wv, msg=f"win key {wk} dropped: {ctx}")

    def test_prop_p16_strata_cuda_vram_gate_and_metal_pass(self) -> None:
        from engine_gate import manifest
        from engine_gate.models import (
            BuildSpec, DriverManifest, HostCapabilities, ReleaseSpec, UpstreamSpec, VerificationSpec,
        )

        seed = 20260160
        rng = random.Random(seed)
        builds = (
            BuildSpec("strata-mac", "darwin/arm64", "metal", "metal", "managed_setup", True),
            BuildSpec("strata-lin", "linux/amd64", "cuda", "cuda", "managed_setup", True),
            BuildSpec("strata-win", "windows/amd64", "cuda", "cuda", "managed_setup", True),
        )
        strata_rel = ReleaseSpec(
            family="strata", track="strata", id="strata-v1", version="v1.0", revision="v1.0",
            distribution="official", channel="stable", release_url="https://example.invalid/strata",
            min_inferyard_version="0.1.0", upstream=UpstreamSpec("pinned_manual"),
            verification=VerificationSpec(
                "verified", "2026-12-23T00:00:00Z", ("darwin/arm64",),
                ("linux/amd64:cuda", "windows/amd64:cuda"),
            ),
            builds=builds,
        )

        for trial in range(80):
            os_name = rng.choice(("linux", "windows"))
            vram = rng.choice((0, 2048, 4096, 8188, 12287, 12288, 16384, 24576)) if trial < 16 else rng.randint(512, 32768)
            cuda_host = HostCapabilities(
                os_name, "amd64", f"{os_name}/amd64", False, True,
                f"NVIDIA RTX {rng.choice((3060, 4060, 4080, 5090))}", vram, rng.choice(("", "30", "40", "50")),
                None, f"local-{os_name}-amd64",
            )
            matched = manifest.resolve_builds_for_host(strata_rel, cuda_host)
            ctx = f"seed={seed} trial={trial} os={os_name} vram={vram}"
            if vram < 12288:
                self.assertEqual(matched, [], msg=f"low-VRAM CUDA must skip strata: {ctx}")
            else:
                self.assertEqual([t for t, _ in matched], [f"{os_name}/amd64:cuda"], msg=ctx)

            mac_host = HostCapabilities(
                "darwin", "arm64", "darwin/arm64", True, False, "", 0, "", None, "local-darwin-arm64",
            )
            mac_matched = manifest.resolve_builds_for_host(strata_rel, mac_host)
            self.assertEqual([t for t, _ in mac_matched], ["darwin/arm64"], msg=f"Metal host must pass: {ctx}")

            threshold = rng.randint(4096, 24576)
            custom_drv = {"strata": DriverManifest(id="strata", display_name="Strata", min_vram_mib=threshold)}
            custom_mac = manifest.resolve_builds_for_host(strata_rel, mac_host, driver_manifest=custom_drv)
            self.assertEqual([t for t, _ in custom_mac], ["darwin/arm64"], msg=f"Metal must ignore min_vram_mib={threshold}")
            custom_cuda = manifest.resolve_builds_for_host(strata_rel, cuda_host, driver_manifest=custom_drv)
            self.assertEqual(bool(custom_cuda), vram >= threshold, msg=f"threshold={threshold} vram={vram}")

    def test_prop_p22b_public_runner_sanitization(self) -> None:
        from engine_gate import host as host_mod

        seed = 20260222
        rng = random.Random(seed)
        combos = (("darwin", "arm64"), ("linux", "amd64"), ("windows", "amd64"))
        tlds = ("local", "lan", "corp", "internal", "home")

        for trial in range(80):
            os_name, arch = rng.choice(combos)
            priv_host = f"{_rand_token(rng, 4, 8)}-{rng.randint(1, 99)}.{rng.choice(tlds)}"
            with patch.object(socket, "gethostname", return_value=priv_host), patch.dict(
                os.environ, {"GITHUB_RUN_ID": "", "INFERYARD_GATE_RUNNER": ""}, clear=False
            ):
                caps = host_mod.detect_host_capabilities(
                    os_override=os_name, arch_override=arch, check_lock=False,
                    gpu_probe=lambda: ("", 0, ""),
                )
            ctx = f"seed={seed} trial={trial} priv={priv_host!r} runner={caps.runner_name!r}"
            self.assertNotIn(priv_host, caps.runner_name, msg=ctx)
            self.assertEqual(caps.runner_name, f"local-{os_name}-{arch}", msg=ctx)

            bad_env = rng.choice((
                priv_host,
                f"gha-{_rand_token(rng, 3, 6)}-box",
                f"local-office-{_rand_token(rng, 3, 6)}",
                f"github-actions-{_rand_token(rng, 3, 6)}",
            ))
            with patch.dict(os.environ, {"INFERYARD_GATE_RUNNER": bad_env, "GITHUB_RUN_ID": ""}, clear=False):
                caps2 = host_mod.detect_host_capabilities(
                    os_override=os_name, arch_override=arch, check_lock=False,
                    gpu_probe=lambda: ("", 0, ""),
                )
            self.assertEqual(caps2.runner_name, f"local-{os_name}-{arch}", msg=f"env={bad_env!r} {ctx}")

            if hasattr(host_mod, "sanitize_public_runner_name"):
                digits = str(rng.randint(10000, 999999999))
                for allowed in (digits, f"gha-{digits}", f"github-actions-{digits}", f"local-{os_name}-{arch}", "local"):
                    self.assertEqual(
                        host_mod.sanitize_public_runner_name(f"  {allowed}  ", os_name=os_name, arch=arch),
                        allowed,
                        msg=f"allowed={allowed!r} {ctx}",
                    )
                self.assertEqual(
                    host_mod.sanitize_public_runner_name(bad_env, target=f"{os_name}/{arch}:cuda"),
                    f"local-{os_name}-{arch}",
                    msg=f"target fallback failed: {ctx}",
                )
                self.assertEqual(host_mod.sanitize_public_runner_name(bad_env), "local", msg=ctx)

    def test_prop_p22d_extract_chat_metrics_reasoning_fallback(self) -> None:
        from engine_gate import contract_stages

        seed = 20260224
        rng = random.Random(seed)
        blanks: tuple[str | None, ...] = ("", "   ", "\n\t  ", None)

        for trial in range(80):
            reasoning = f"step-{_rand_token(rng, 4, 12)} OK"
            padded_reasoning = (" " * rng.randint(0, 3)) + reasoning + ("\n" * rng.randint(0, 2))
            blank_content = rng.choice(blanks)
            elapsed = round(rng.uniform(0.05, 5.0), 4)
            msg: dict[str, _JsonVal] = {"role": "assistant", "content": blank_content, "reasoning_content": padded_reasoning}
            resp: dict[str, _JsonVal] = {"choices": [{"message": msg}]}

            mode = trial % 3
            expected_tps: float | None
            if mode == 0:
                pps = round(rng.uniform(1.0, 500.0), 3)
                resp["timings"] = {"predicted_per_second": pps}
                expected_tps = pps
            elif mode == 1:
                ct = rng.randint(1, 256)
                resp["usage"] = {"completion_tokens": ct}
                expected_tps = float(ct) / max(elapsed, 0.001)
            else:
                expected_tps = None

            text, tps = contract_stages.extract_chat_metrics(resp, elapsed)
            ctx = f"seed={seed} trial={trial} mode={mode}"
            self.assertEqual(text, reasoning, msg=ctx)
            if expected_tps is None:
                self.assertIsNone(tps, msg=ctx)
            else:
                assert tps is not None
                self.assertAlmostEqual(tps, expected_tps, places=6, msg=ctx)

            direct = f"ans-{_rand_token(rng, 3, 8)}"
            both_resp: dict[str, _JsonVal] = {
                "choices": [{"message": {"role": "assistant", "content": f" {direct} ", "reasoning_content": reasoning}}]
            }
            got_direct, _ = contract_stages.extract_chat_metrics(both_resp, elapsed)
            self.assertEqual(got_direct, direct, msg=f"content must win over reasoning: {ctx}")

            empty_resp: dict[str, _JsonVal] = {
                "choices": [{"message": {"role": "assistant", "content": rng.choice(blanks), "reasoning_content": rng.choice(blanks)}}]
            }
            with self.assertRaises(RuntimeError, msg=f"both blank must fail: {ctx}"):
                contract_stages.extract_chat_metrics(empty_resp, elapsed)


if __name__ == "__main__":
    unittest.main()
