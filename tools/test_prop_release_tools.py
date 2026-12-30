"""Property-based tests for release, avatar sync, installer, peer, and LAN tools (P-06, P-08b/c, P-23, P-24)."""

from __future__ import annotations

import errno
import importlib.util
import ipaddress
import json
import os
import random
import stat
import string
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from types import ModuleType
from unittest import mock

REPO_ROOT = Path(__file__).resolve().parents[1]
TOOLS_DIR = Path(__file__).resolve().parent
STUDIO_SCRIPTS_DIR = REPO_ROOT / "studio" / "scripts"

sys.path.insert(0, str(TOOLS_DIR))
import release_candidate_server as rcs
import release_ci
import release_gate_peer as peer
import sync_org_avatars as avatars

type _JsonVal = str | int | float | bool | None | list[_JsonVal] | dict[str, _JsonVal]

_ALNUM = string.ascii_letters + string.digits
_VIRTUAL_PREFIXES = (
    "lo", "utun", "tun", "tap", "wg", "tailscale", "docker", "veth", "br-", "virbr",
    "vmnet", "awdl", "llw", "anpi", "bridge", "gif", "stf", "vethernet",
)
_PHYSICAL_NAMES = ("en0", "en1", "eth0", "eth1", "wlan0", "wlp2s0", "eno1", "ens33", "nic0")
_RFC1918_NETS = (
    ipaddress.ip_network("192.168.0.0/16"),
    ipaddress.ip_network("10.0.0.0/8"),
    ipaddress.ip_network("172.16.0.0/12"),
)


def _load_windows_installer() -> ModuleType:
    scripts_str = str(STUDIO_SCRIPTS_DIR)
    if scripts_str not in sys.path:
        sys.path.insert(0, scripts_str)
    path = STUDIO_SCRIPTS_DIR / "windows_installer.py"
    if not path.is_file():
        raise AssertionError(f"missing windows_installer.py at {path}")
    spec = importlib.util.spec_from_file_location("inferyard_prop_windows_installer", path)
    if spec is None or spec.loader is None:
        raise AssertionError(f"cannot load spec for {path}")
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def _rand_ident(rng: random.Random, min_len: int = 3, max_len: int = 12) -> str:
    return "".join(rng.choice(_ALNUM) for _ in range(rng.randint(min_len, max_len)))


def _rand_ip_in(rng: random.Random, net: ipaddress.IPv4Network) -> str:
    start = int(net.network_address)
    end = int(net.broadcast_address)
    return str(ipaddress.IPv4Address(rng.randint(start, end)))


class TestPropReleaseTools(unittest.TestCase):
    def test_prop_p06_check_host_lock_unreadable_and_symlink(self) -> None:
        if release_ci._FCNTL is None:
            self.skipTest("Unix fcntl required")
        seed = 20260906
        rng = random.Random(seed)

        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            for trial in range(60):
                err_no = errno.EACCES if trial % 2 == 0 else errno.EPERM
                lock_dir = root / f"dir_{trial}_{_rand_ident(rng, 2, 6)}"
                lock_dir.mkdir(parents=True, exist_ok=True)
                msg = f"denied-{_rand_ident(rng)}"

                def fake_open(*_: str | int | Path, _e: int = err_no, _m: str = msg) -> int:
                    raise PermissionError(_e, _m)

                with mock.patch("os.open", side_effect=fake_open):
                    reason = release_ci.check_host_lock(lock_dir)
                ctx = f"seed={seed} trial={trial} errno={err_no} reason={reason!r}"
                self.assertIsNotNone(reason, msg=ctx)
                assert reason is not None
                self.assertIn("host lock unreadable", reason, msg=ctx)

            if hasattr(os, "geteuid") and os.geteuid() != 0:
                real_dir = root / "real_chmod"
                real_dir.mkdir()
                lock_file = real_dir / "inferyard-host.lock"
                lock_file.write_text("", encoding="utf-8")
                lock_file.chmod(0)
                try:
                    reason = release_ci.check_host_lock(real_dir)
                    self.assertIsNotNone(reason)
                    assert reason is not None
                    self.assertIn("host lock unreadable", reason)
                finally:
                    lock_file.chmod(stat.S_IRUSR | stat.S_IWUSR)

            for trial in range(40):
                sym_dir = root / f"sym_{trial}"
                sym_dir.mkdir()
                target = root / f"target_{trial}_{_rand_ident(rng)}"
                if trial % 2 == 0:
                    target.write_text("x", encoding="utf-8")
                (sym_dir / "inferyard-host.lock").symlink_to(target)
                reason = release_ci.check_host_lock(sym_dir)
                ctx = f"seed={seed} sym_trial={trial} reason={reason!r}"
                self.assertIsNotNone(reason, msg=ctx)
                assert reason is not None
                self.assertIn("unsafe host lock symlink", reason, msg=ctx)

            for trial in range(25):
                err_no = rng.choice([errno.EIO, errno.EMFILE, errno.ENFILE])
                err_dir = root / f"oserr_{trial}"
                err_dir.mkdir()
                with mock.patch("os.open", side_effect=OSError(err_no, "io")):
                    with self.assertRaises(OSError, msg=f"seed={seed} oserr_trial={trial} errno={err_no}"):
                        release_ci.check_host_lock(err_dir)

    def test_prop_p08b_sync_org_avatars_modelscope_key(self) -> None:
        seed = 20260852
        rng = random.Random(seed)
        for trial in range(80):
            builtins = {f"builtin-{_rand_ident(rng, 3, 6).lower()}" for _ in range(rng.randint(1, 4))}
            models: list[avatars.CatalogModelSpec] = []
            expected_ms: dict[str, set[str]] = {}
            expected_hf: dict[str, set[str]] = {}

            for idx in range(rng.randint(1, 5)):
                pub_name = f"Org{_rand_ident(rng, 4, 8)}{idx}"
                ms_owners = [f"msOwner{_rand_ident(rng, 3, 7)}" for _ in range(rng.randint(1, 3))]
                hf_owners = [f"hfOwner{_rand_ident(rng, 3, 7)}" for _ in range(rng.randint(0, 2))]
                arts: list[avatars.CatalogArtifactSpec] = []
                for ms_o in ms_owners:
                    sources: dict[str, dict[str, str]] = {
                        "modelscope": {"repo": f"{ms_o}/Model-{_rand_ident(rng, 3, 6)}"},
                        "ms": {"repo": f"staleLegacy{_rand_ident(rng, 3, 5)}/Ignored"},
                    }
                    if hf_owners and rng.random() < 0.7:
                        sources["hf"] = {"repo": f"{rng.choice(hf_owners)}/Model-{_rand_ident(rng, 3, 6)}"}
                    arts.append({"publisher": pub_name, "sources": sources})
                for hf_o in hf_owners:
                    arts.append({"publisher": pub_name, "sources": {"hf": {"repo": f"{hf_o}/M"}}})
                models.append({"publisher": "Community", "artifacts": arts})
                expected_ms[pub_name] = set(ms_owners)
                expected_hf[pub_name] = set(hf_owners)

            b_alias = next(iter(builtins))
            models.append({
                "publisher": b_alias.upper(),
                "artifacts": [{"publisher": b_alias.title(), "sources": {"modelscope": {"repo": "ignored/m"}}}],
            })
            owner_builtin_pub = f"OwnerBuiltin{_rand_ident(rng, 3, 6)}"
            models.append({
                "publisher": owner_builtin_pub,
                "artifacts": [{"publisher": owner_builtin_pub, "sources": {"modelscope": {"repo": f"{b_alias}/m"}}}],
            })

            got = avatars.collect_catalog_publishers({"models": models}, builtins)
            ctx = f"seed={seed} trial={trial} got={got!r}"
            self.assertNotIn("Community", got, msg=ctx)
            self.assertNotIn(owner_builtin_pub, got, msg=ctx)
            for key in got:
                self.assertNotIn(key.lower(), builtins, msg=ctx)
            for pub_name, want_ms in expected_ms.items():
                self.assertIn(pub_name, got, msg=ctx)
                self.assertEqual(got[pub_name]["ms"], sorted(want_ms, key=str.lower), msg=ctx)
                self.assertEqual(got[pub_name]["hf"], sorted(expected_hf[pub_name], key=str.lower), msg=ctx)

    def test_prop_p08c_windows_installer_inno_compiler_override(self) -> None:
        win_mod = _load_windows_installer()
        seed = 20260853
        rng = random.Random(seed)
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            dist = root / "dist"
            dist.mkdir()
            archive = root / "out" / "inferyard-studio-v1.2.3-windows-amd64.exe"
            archive.parent.mkdir()

            invoked: list[list[str]] = []

            def fake_run(args: list[str], *, check: bool = False) -> subprocess.CompletedProcess[str]:
                self.assertTrue(check)
                invoked.append(list(args))
                return subprocess.CompletedProcess(args, 0, "", "")

            for trial in range(60):
                custom_path = (
                    f"C:\\Tools\\Inno_{trial}_{_rand_ident(rng, 2, 6)}\\ISCC.exe"
                    if trial % 2 == 0
                    else f"/opt/inno/{trial}/{_rand_ident(rng, 2, 6)}/ISCC.exe"
                )
                padded = (" " * rng.randint(0, 3)) + custom_path + ("\t" * rng.randint(0, 2))
                invoked.clear()

                with mock.patch.dict(os.environ, {"INNO_SETUP_COMPILER": padded}, clear=False):
                    win_mod.compile_windows_installer(archive, dist, f"0.{trial}.1", run=fake_run)
                ctx = f"seed={seed} compile_trial={trial} custom={custom_path!r} invoked={invoked!r}"
                self.assertEqual(len(invoked), 1, msg=ctx)
                self.assertEqual(invoked[0][0], custom_path, msg=ctx)
                self.assertEqual(invoked[0][1], "/Qp", msg=ctx)

            script_text = win_mod.render_windows_installer_script(archive, dist, "1.2.3")
            self.assertIn("AppPublisher=EvoLocal Lab", script_text)
            self.assertIn("VersionInfoCompany=EvoLocal Lab", script_text)

            self.assertTrue(hasattr(win_mod, "resolve_inno_compiler"))
            for trial in range(60):
                mode = trial % 3
                which_val = f"C:\\PATH\\Inno_{trial}\\ISCC.exe" if mode == 1 else None
                env_val = f"  C:\\Env\\Inno_{trial}\\ISCC.exe  " if mode == 0 else rng.choice(["", "   ", "\t"])
                with (
                    mock.patch.dict(os.environ, {"INNO_SETUP_COMPILER": env_val}, clear=False),
                    mock.patch("shutil.which", return_value=which_val),
                ):
                    got = win_mod.resolve_inno_compiler()
                ctx = f"seed={seed} resolve_trial={trial} mode={mode} got={got!r}"
                if mode == 0:
                    self.assertEqual(got, env_val.strip(), msg=ctx)
                elif mode == 1:
                    self.assertEqual(got, which_val, msg=ctx)
                else:
                    self.assertEqual(got, win_mod.DEFAULT_INNO_COMPILER, msg=ctx)

    def test_prop_p23_release_gate_peer_bom_patch_and_redact(self) -> None:
        seed = 20260719
        rng = random.Random(seed)
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            for trial in range(80):
                cfg_path = root / f"agent_{trial}.json"
                existing_raw: list[int] = [rng.randint(1, 65535) for _ in range(rng.randint(0, 4))]
                if existing_raw and rng.random() < 0.4:
                    existing_raw.append(existing_raw[0])
                extra_key = f"k_{_rand_ident(rng, 2, 8)}"
                extra_val = f"val-{_rand_ident(rng, 2, 10)}-中文"
                doc: dict[str, _JsonVal] = {"node_id": f"n-{trial}", extra_key: extra_val}
                if rng.random() < 0.8:
                    doc["allowed_tunnel_ports"] = existing_raw
                raw_json = json.dumps(doc, ensure_ascii=False).encode("utf-8")
                with_bom = trial % 2 == 0
                cfg_path.write_bytes((b"\xef\xbb\xbf" if with_bom else b"") + raw_json)

                new_port = rng.randint(1, 65535)
                ports = peer.patch_allowed_tunnel_ports(cfg_path, new_port)
                written = cfg_path.read_bytes()
                ctx = f"seed={seed} trial={trial} with_bom={with_bom} new_port={new_port} ports={ports!r}"
                self.assertFalse(written.startswith(b"\xef\xbb\xbf"), msg=ctx)
                parsed = json.loads(written.decode("utf-8"))
                self.assertEqual(parsed[extra_key], extra_val, msg=ctx)
                self.assertEqual(parsed["allowed_tunnel_ports"], ports, msg=ctx)
                self.assertIn(new_port, ports, msg=ctx)
                self.assertEqual(len(ports), len(set(ports)), msg=ctx)
                self.assertEqual(peer.patch_allowed_tunnel_ports(cfg_path, new_port), ports, msg=ctx)

            for bad_port in (0, -1, -999, 65536, 100000):
                cfg_path = root / "bad_port.json"
                cfg_path.write_text("{}", encoding="utf-8")
                with self.assertRaises(peer.PeerRunError):
                    peer.patch_allowed_tunnel_ports(cfg_path, bad_port)
            for bad_root in ("[]", '"hello"', "123", "null"):
                cfg_path = root / "bad_root.json"
                cfg_path.write_text(bad_root, encoding="utf-8")
                with self.assertRaises(peer.PeerRunError):
                    peer.patch_allowed_tunnel_ports(cfg_path, 8080)

        meta_chars = _ALNUM + ".*+?[]()\\$-_/"
        for trial in range(80):
            secret = "".join(rng.choice(meta_chars) for _ in range(rng.randint(6, 18)))
            reps = rng.randint(0, 5)
            chunks = [f"log-{_rand_ident(rng, 2, 10)}" for _ in range(reps + 1)]
            joined = secret.join(chunks)
            redacted = peer.redact_secret(joined, secret)
            ctx = f"seed={seed} redact_trial={trial} reps={reps} secret={secret!r}"
            self.assertNotIn(secret, redacted, msg=ctx)
            self.assertEqual(redacted.count("<REDACTED>"), reps, msg=ctx)
            self.assertEqual(peer.redact_secret(joined, ""), joined, msg=ctx)

    def test_prop_p24_select_preferred_lan_ipv4_invariants(self) -> None:
        seed = 20260709
        rng = random.Random(seed)
        fake_net = ipaddress.ip_network("198.18.0.0/15")
        cgnat_net = ipaddress.ip_network("100.64.0.0/10")
        loopback_net = ipaddress.ip_network("127.0.0.0/8")
        link_local_net = ipaddress.ip_network("169.254.0.0/16")
        multicast_net = ipaddress.ip_network("224.0.0.0/4")
        public_nets = (
            ipaddress.ip_network("8.8.8.0/24"),
            ipaddress.ip_network("192.0.2.0/24"),
            ipaddress.ip_network("203.0.113.0/24"),
            ipaddress.ip_network("172.32.0.0/16"),
        )

        for trial in range(100):
            bad_ip = rng.choice([
                _rand_ip_in(rng, fake_net),
                _rand_ip_in(rng, cgnat_net),
                _rand_ip_in(rng, loopback_net),
                _rand_ip_in(rng, link_local_net),
                _rand_ip_in(rng, multicast_net),
                _rand_ip_in(rng, rng.choice(public_nets)),
                "0.0.0.0",
                "::1",
                f"invalid-{_rand_ident(rng)}",
            ])
            self.assertFalse(rcs._is_usable_lan_ipv4(bad_ip), msg=f"seed={seed} trial={trial} bad_ip={bad_ip!r}")
            good_ip = _rand_ip_in(rng, rng.choice(_RFC1918_NETS))
            self.assertTrue(
                rcs._is_usable_lan_ipv4(f" {good_ip} "),
                msg=f"seed={seed} trial={trial} good_ip={good_ip!r}",
            )

        for trial in range(100):
            candidates: list[tuple[str, str]] = []
            phys_usable: list[tuple[int, str]] = []
            virt_usable: list[tuple[int, str]] = []

            for _ in range(rng.randint(1, 5)):
                iface = rng.choice(_VIRTUAL_PREFIXES) + str(rng.randint(0, 9))
                bad = rng.choice([
                    _rand_ip_in(rng, fake_net),
                    _rand_ip_in(rng, cgnat_net),
                    _rand_ip_in(rng, loopback_net),
                    _rand_ip_in(rng, link_local_net),
                    _rand_ip_in(rng, rng.choice(public_nets)),
                ])
                candidates.append((iface, bad))
                candidates.append((rng.choice(_PHYSICAL_NAMES), bad))

            if trial % 4 != 0:
                for _ in range(rng.randint(1, 3)):
                    prefix = rng.choice(_VIRTUAL_PREFIXES)
                    v_iface = (prefix.upper() if rng.random() < 0.4 else prefix) + str(rng.randint(0, 9)) + (":" if rng.random() < 0.3 else "")
                    self.assertTrue(rcs._is_virtual_interface(v_iface))
                    rank = rng.randint(0, 2)
                    ip = _rand_ip_in(rng, _RFC1918_NETS[rank])
                    candidates.append((v_iface, ip))
                    virt_usable.append((rank, ip))

            if trial % 4 in (1, 2):
                for _ in range(rng.randint(1, 3)):
                    p_iface = rng.choice(_PHYSICAL_NAMES)
                    self.assertFalse(rcs._is_virtual_interface(p_iface))
                    rank = rng.randint(0, 2)
                    ip = _rand_ip_in(rng, _RFC1918_NETS[rank])
                    candidates.append((p_iface, ip))
                    phys_usable.append((rank, ip))

            rng.shuffle(candidates)
            chosen = rcs.select_preferred_lan_ipv4(candidates)
            ctx = f"seed={seed} trial={trial} chosen={chosen!r} candidates={candidates!r}"

            if not phys_usable and not virt_usable:
                self.assertIsNone(chosen, msg=ctx)
            elif phys_usable:
                self.assertIsNotNone(chosen, msg=ctx)
                assert chosen is not None
                best_rank = min(r for r, _ in phys_usable)
                valid_best = {ip for r, ip in phys_usable if r == best_rank}
                self.assertIn(chosen, valid_best, msg=ctx)
                addr = ipaddress.IPv4Address(chosen)
                self.assertNotIn(addr, fake_net, msg=ctx)
                self.assertNotIn(addr, cgnat_net, msg=ctx)
            else:
                self.assertIsNotNone(chosen, msg=ctx)
                assert chosen is not None
                best_rank = min(r for r, _ in virt_usable)
                valid_best = {ip for r, ip in virt_usable if r == best_rank}
                self.assertIn(chosen, valid_best, msg=ctx)


if __name__ == "__main__":
    unittest.main()
