"""Property-based tests for R2 budget, engine sync, staging, release smoke, and model E2E."""

from __future__ import annotations

import contextlib, hashlib, inspect, io, json, random, subprocess, sys, tempfile, tomllib, unittest
from collections.abc import Callable
from pathlib import Path
from types import TracebackType
from typing import TYPE_CHECKING
from unittest import mock
from urllib import error as url_error, request as url_request

if TYPE_CHECKING:
    from engine_gate.models import VerifiedCatalog

type _JsonVal = str | int | float | bool | None | list[_JsonVal] | dict[str, _JsonVal]

TOOLS_DIR = Path(__file__).resolve().parent
REPO_ROOT = TOOLS_DIR.parent
for _p in (str(TOOLS_DIR), str(TOOLS_DIR / "model_e2e")):
    if _p not in sys.path:
        sys.path.insert(0, _p)

MIB, GB, HEX_CHARS = 1024 * 1024, 1_000_000_000, "0123456789abcdef"
R2_EP, MIRROR_BASE = "https://acct.r2.cloudflarestorage.com", "https://updates.evolocal.ai"


def _cp(rc: int, stdout: str = "", stderr: str = "") -> subprocess.CompletedProcess[str]:
    return subprocess.CompletedProcess(args=[], returncode=rc, stdout=stdout, stderr=stderr)
def _rhex(rng: random.Random, n: int) -> str:
    return "".join(rng.choice(HEX_CHARS) for _ in range(n))
def _rcase(rng: random.Random, text: str) -> str:
    return "".join(ch.upper() if rng.randrange(2) else ch.lower() for ch in text)


class _FakeHTTPResp:
    def __init__(self, status: int, body: bytes, headers: dict[str, str]) -> None:
        self.status, self._body, self.headers = status, body, headers
    def read(self, amt: int | None = None) -> bytes:
        return self._body if amt is None else self._body[:amt]
    def __enter__(self) -> _FakeHTTPResp:
        return self
    def __exit__(self, *_: type[BaseException] | BaseException | TracebackType | None) -> None:
        return None


def _make_staging_catalogs(artifacts: list[tuple[str, bytes, int]]) -> tuple[VerifiedCatalog, VerifiedCatalog]:
    from engine_gate.models import (
        ArtifactSpec, BuildSpec, EngineFamilySpec, ReleaseSpec, UpstreamSpec, VerificationSpec, VerifiedCatalog,
    )

    up, vf = UpstreamSpec(kind="github_release", repo="ggml-org/llama.cpp"), VerificationSpec("verified", "2026-12-25T00:00:00Z", ("windows/amd64",))
    base_rel = ReleaseSpec("llama-cpp", "llama-cpp-upstream", "llama-cpp-upstream-b1", "b1", "b1", "ggml-org", "snapshot", "https://github.com/ggml-org/llama.cpp/releases/tag/b1", "0.0.1", up, vf, ())
    builds = tuple(
        BuildSpec(f"build-{i}", "windows/amd64", f"v{i}", "cpu", "direct_download", True, artifacts=(
            ArtifactSpec(f"art-{i}", "llama-cpp", "llama-cpp-upstream-b2", "windows/amd64", "engine", fn,
                         f"https://github.com/ggml-org/llama.cpp/releases/download/b2/{fn}", hashlib.sha256(body).hexdigest(), sz, False),
        ))
        for i, (fn, body, sz) in enumerate(artifacts)
    )
    cand_rel = ReleaseSpec("llama-cpp", "llama-cpp-upstream", "llama-cpp-upstream-b2", "b2", "b2", "ggml-org", "snapshot", "https://github.com/ggml-org/llama.cpp/releases/tag/b2", "0.0.1", up, vf, builds)
    return tuple(
        VerifiedCatalog(1, "2026-12-25T00:00:00Z", MIRROR_BASE, {}, {
            "llama-cpp": EngineFamilySpec("llama-cpp", "llama.cpp", "gguf", "https://github.com/ggml-org/llama.cpp", "https://github.com/ggml-org/llama.cpp/releases", (rel,)),
        })
        for rel in (base_rel, cand_rel)
    )


def _smoke_asset(aid: str, fn: str, payload: bytes) -> tuple[dict[str, _JsonVal], str]:
    sha = hashlib.sha256(payload).hexdigest()
    rk = f"engines/blobs/{sha}/{fn}"
    return {
        "id": aid, "family": "llama-cpp", "release_id": "b1", "platform": "linux/amd64", "role": "engine",
        "filename": fn, "r2_key": rk, "r2_url": f"{MIRROR_BASE}/{rk}", "sha256": sha, "bytes": len(payload),
    }, f"/{rk}"


def _make_cf_fetcher(usage_map: dict[str, tuple[int, int]]) -> Callable[[str, str], dict[str, _JsonVal]]:
    def _fetch(url: str, _: str) -> dict[str, _JsonVal]:
        if url.endswith("/r2/buckets"):
            return {"success": True, "result": {"buckets": [{"name": b} for b in usage_map]}}
        for bn, (bp, bm) in usage_map.items():
            if url.endswith(f"/r2/buckets/{bn}/usage"):
                return {"success": True, "result": {"payloadSize": bp, "metadataSize": bm, "objectCount": 5}}
        raise AssertionError(f"unexpected cf url: {url}")
    return _fetch

def _make_sync_runner(live_objs: list[dict[str, _JsonVal]]) -> Callable[[list[str]], subprocess.CompletedProcess[str]]:
    def _run(cmd: list[str]) -> subprocess.CompletedProcess[str]:
        if cmd[:3] == ["aws", "s3api", "list-objects-v2"]:
            return _cp(0, json.dumps({"Contents": [] if "--prefix" in cmd else live_objs, "IsTruncated": False}))
        return _cp(1, stderr="404 NotFound")
    return _run


class R2AndModelE2EPropTests(unittest.TestCase):
    def test_prop_r2_staging_unaudited_cap_and_size_ordering(self) -> None:
        from engine_gate import r2_staging

        seed, rng = 20261301, random.Random(20261301)

        def fake_aws(cmd: list[str], *_: str) -> subprocess.CompletedProcess[str]:
            return _cp(1, stderr="NotFound") if cmd[:3] == ["aws", "s3api", "head-object"] else _cp(0)

        def run_stage(base: VerifiedCatalog, cand: VerifiedCatalog, out_mf: Path, mf_b: int, mt_b: int, bmap: dict[str, bytes], dl_sink: list[str]) -> list[dict[str, _JsonVal]]:
            def dl(url: str, dest: Path, *_: str) -> None:
                fn = url.rsplit("/", 1)[-1]
                dl_sink.append(fn)
                dest.write_bytes(bmap[fn])

            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                return r2_staging.stage_candidates_to_r2(
                    base, cand, platform_prefixes=("windows/",), changed_tracks=["llama-cpp-upstream"],
                    out_manifest=out_mf, bucket="inferyard-updates", endpoint_url=R2_EP,
                    max_file_bytes=mf_b, max_total_bytes=mt_b, workers=1, downloader=dl, aws_runner=fake_aws,
                )

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for trial in range(50):
                big_n, small_n = f"oversized-{trial}.zip", f"small-{trial}.zip"
                bmap = {big_n: f"big-{trial}-{rng.randint(1, 99999)}".encode(), small_n: f"small-{trial}-{rng.randint(1, 99999)}".encode()}
                big_sz, small_sz = rng.randint(270, 1400) * MIB, rng.randint(10, 120) * MIB
                base, cand = _make_staging_catalogs([(big_n, bmap[big_n], big_sz), (small_n, bmap[small_n], small_sz)])
                dl_names: list[str] = []
                staged = run_stage(base, cand, root / f"cap-{trial}.json", 1500 * MIB, 2400 * MIB, bmap, dl_names)
                ctx = f"seed={seed} trial={trial} big_sz={big_sz} small_sz={small_sz}"
                self.assertEqual([str(it["filename"]) for it in staged], [small_n], msg=ctx)
                self.assertNotIn(big_n, dl_names, msg=ctx)

                lg_sz, s1_sz, s2_sz = rng.randint(190, 250) * MIB, rng.randint(50, 85) * MIB, rng.randint(50, 85) * MIB
                cap = lg_sz + 10 * MIB
                n_lg, n_s1, n_s2 = f"a-lg-{trial}.zip", f"b-s1-{trial}.zip", f"c-s2-{trial}.zip"
                bmap2 = {n_lg: f"lg-{trial}".encode(), n_s1: f"s1-{trial}".encode(), n_s2: f"s2-{trial}".encode()}
                base2, cand2 = _make_staging_catalogs([(n_lg, bmap2[n_lg], lg_sz), (n_s1, bmap2[n_s1], s1_sz), (n_s2, bmap2[n_s2], s2_sz)])
                packed = run_stage(base2, cand2, root / f"ord-{trial}.json", 260 * MIB, cap, bmap2, [])
                self.assertEqual({str(it["filename"]) for it in packed}, {n_s1, n_s2}, msg=f"{ctx} lg={lg_sz} cap={cap}")

    def test_prop_r2_staging_budget_caps_and_key_validation(self) -> None:
        from engine_gate import r2_staging
        from engine_gate.cache import DEFAULT_PREFETCH_MAX_BYTES

        seed, rng, err_types = 20261302, random.Random(20261302), (RuntimeError, OSError, ValueError)

        def caps(acct: str | None, mf: int, mt: int, meas: r2_staging.BudgetMeasurer | None) -> tuple[int, int]:
            return r2_staging._resolve_staging_caps(
                bucket="b", endpoint_url=R2_EP, account_id=acct, soft_limit_gb=7.5, hard_limit_gb=9.0,
                max_file_bytes=mf, max_total_bytes=mt, budget_measurer=meas,
            )

        for trial in range(80):
            soft_b, used_b = rng.randint(1_000_000, 12 * GB), rng.randint(0, 14 * GB)
            mf, mt = rng.randint(1, 2 * GB), rng.randint(1, 3 * GB)
            ctx = f"seed={seed} trial={trial} used={used_b} soft={soft_b} mf={mf} mt={mt}"
            with contextlib.redirect_stderr(io.StringIO()):
                ef, et = caps("acct1", mf, mt, lambda *_, _u=used_b, _s=soft_b: (_u, _s))
            headroom = max(0, soft_b - used_b)
            self.assertEqual((ef, et), (mf, min(mt, headroom)), msg=ctx)
            self.assertTrue(0 <= et <= headroom, msg=ctx)
            want_cons = (min(mf, DEFAULT_PREFETCH_MAX_BYTES), min(mt, r2_staging.DEFAULT_STAGING_TOTAL_MAX_BYTES))
            self.assertEqual(caps(None, mf, mt, None), want_cons, msg=ctx)
            exc_cls = rng.choice(err_types)
            with contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(caps("acct1", mf, mt, lambda *_, _c=exc_cls: (_ for _ in ()).throw(_c("down"))), want_cons, msg=ctx)
            sha, fn, pad = _rhex(rng, 64), f"pkg-{trial}-{rng.randint(0, 999)}.tar.gz", " " * rng.randint(0, 2)
            self.assertTrue(r2_staging.is_valid_staging_key(f"{pad}engines/staging/{sha}/{fn}{pad}"), msg=ctx)
            for bad in (
                f"engines/staging/{sha}/.{fn}", f"engines/staging/{sha}/.", f"engines/staging/{sha}/..",
                f"engines/staging/{sha}/../{fn}", f"engines/staging/{sha}/sub/{fn}", f"engines/staging/{sha}/sub\\{fn}",
                f"engines/staging/{sha}/{fn}\x00", f"engines/staging/{sha.upper()}/{fn}", f"engines/staging/{sha[:-1]}/{fn}",
                f"engines/staging/{sha}a/{fn}", f"engines/staging/g{sha[1:]}/{fn}", f"engines/blobs/{sha}/{fn}", f"releases/v0.1.0/{fn}",
            ):
                self.assertFalse(r2_staging.is_valid_staging_key(bad), msg=f"{ctx} bad={bad!r}")

    def test_prop_r2_sync_reconciles_stale_cf_api_lag(self) -> None:
        import sync_r2_engines as sync_mod

        seed, rng, hard_b = 20261303, random.Random(20261303), int(round(9.0 * GB))
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for trial in range(50):
                target = f"updates-{trial}"
                peers = {f"peer-{trial}-{i}": (rng.randint(100_000, 900_000_000), rng.randint(0, 50_000)) for i in range(rng.randint(1, 3))}
                peer_total, target_meta, upload_b = sum(p + m for p, m in peers.values()), rng.randint(0, 50_000), rng.randint(50_000_000, 400_000_000)
                room = hard_b - (peer_total + target_meta + upload_b)
                stale_high = trial % 2 == 0
                hi_v, lo_v = room + rng.randint(50_000_000, 2 * GB), rng.randint(10_000_000, max(20_000_000, room - 50_000_000))
                cf_pay, live_pay = (hi_v, lo_v) if stale_high else (lo_v, hi_v)
                n_objs = rng.randint(1, 4)
                pts = [0, *sorted(rng.randint(0, live_pay) for _ in range(n_objs - 1)), live_pay]
                live_objs = [{"Key": f"releases/v0.1.{i}/a.bin", "Size": pts[i + 1] - pts[i]} for i in range(n_objs)]
                sha, mf_path, sum_path = _rhex(rng, 64), root / f"mf-{trial}.json", root / f"sum-{trial}.json"
                mf_path.write_text(json.dumps({
                    "schema_version": 1, "tier": "tier2", "mirror_base": MIRROR_BASE,
                    "assets": [{
                        "id": f"eng-{trial}", "family": "llama-cpp", "release_id": "b1", "platform": "linux/amd64",
                        "role": "engine", "filename": "e.tar.gz", "upstream_url": "https://github.com/ggml-org/llama.cpp/releases/download/b1/e.tar.gz",
                        "r2_key": f"engines/blobs/{sha}/e.tar.gz", "sha256": sha, "bytes": upload_b,
                    }],
                }), encoding="utf-8")
                with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                    rc = sync_mod.sync_r2_engines(
                        bucket=target, endpoint_url=R2_EP, manifest_json=mf_path, account_id="acct1", api_token="tok",
                        dry_run=True, summary_json=sum_path, runner=_make_sync_runner(live_objs), api_fetcher=_make_cf_fetcher({target: (cf_pay, target_meta), **peers}),
                    )
                live_proj = peer_total + target_meta + live_pay + upload_b
                summary = json.loads(sum_path.read_text(encoding="utf-8"))
                ctx = f"seed={seed} trial={trial} stale_high={stale_high} cf={cf_pay} live={live_pay}"
                self.assertEqual((rc, summary["budget"]["projected_bytes"]), (1 if live_proj > hard_b else 0, live_proj), msg=ctx)

    def test_prop_r2_budget_reconcile_bucket_usage_invariants(self) -> None:
        import r2_account_budget as budget

        seed, rng = 20261304, random.Random(20261304)
        for trial in range(80):
            names = sorted({f"bkt-{trial}-{rng.randint(0, 99)}" for _ in range(rng.randint(1, 5))})
            buckets = tuple(budget.BucketUsage(b, rng.randint(0, 3 * GB), rng.randint(0, 100_000), rng.randint(0, 500), rng.randint(0, 5)) for b in names)
            usage = budget.AccountUsage(buckets, sum(b.total_bytes for b in buckets), budget.SOURCE_CLOUDFLARE_API)
            present = bool(rng.randrange(2))
            target = rng.choice(names) if present else f"new-bkt-{trial}"
            live_sz = [rng.randint(0, 2 * GB) for _ in range(rng.randint(0, 10))]
            s3_doc = json.dumps({"Contents": [{"Key": f"k/{i}.bin", "Size": s} for i, s in enumerate(live_sz)], "IsTruncated": False})
            rec = budget.reconcile_bucket_usage(usage, target, R2_EP, runner=lambda _, _p=s3_doc: _cp(0, _p))
            ctx = f"seed={seed} trial={trial} target={target} present={present}"
            self.assertEqual((rec.source, rec.total_bytes), (budget.SOURCE_CLOUDFLARE_API_RECONCILED, sum(b.total_bytes for b in rec.buckets)), msg=ctx)
            self.assertEqual([b.name for b in rec.buckets], sorted(b.name for b in rec.buckets), msg=ctx)
            orig_m, rec_m = {b.name: b for b in buckets}, {b.name: b for b in rec.buckets}
            want_meta = (orig_m[target].metadata_bytes, orig_m[target].upload_count) if present else (0, 0)
            self.assertEqual((rec_m[target].payload_bytes, rec_m[target].object_count, rec_m[target].metadata_bytes, rec_m[target].upload_count), (sum(live_sz), len(live_sz), *want_meta), msg=ctx)
            for bn, ob in orig_m.items():
                if bn != target:
                    self.assertEqual(rec_m[bn], ob, msg=ctx)
            for src in (budget.SOURCE_S3_LIST_BUCKETS, budget.SOURCE_CLOUDFLARE_API_RECONCILED):
                non_cf = budget.AccountUsage(buckets, usage.total_bytes, src)
                self.assertIs(budget.reconcile_bucket_usage(non_cf, target, R2_EP, runner=lambda c: (_ for _ in ()).throw(AssertionError(c))), non_cf, msg=ctx)
            soft_gb = round(rng.uniform(2.0, 6.0), 2)
            hard_gb, delta = round(soft_gb + rng.uniform(0.5, 4.0), 2), rng.randint(-500_000_000, 1_500_000_000)
            verdict = budget.evaluate_budget(rec, net_delta_bytes=delta, soft_limit_gb=soft_gb, hard_limit_gb=hard_gb)
            proj = rec.total_bytes + delta
            want_st = budget.STATUS_BLOCKED if proj > budget.gb_to_bytes(hard_gb) else (budget.STATUS_WARN if proj > budget.gb_to_bytes(soft_gb) else budget.STATUS_OK)
            self.assertEqual((verdict.status, verdict.projected_bytes), (want_st, proj), msg=ctx)

    def test_prop_r2_default_keep_releases_retains_latest_only(self) -> None:
        import r2_account_budget as budget

        self.assertEqual(budget.DEFAULT_KEEP_RELEASES, 1)
        seed, rng = 20261305, random.Random(20261305)
        for trial in range(60):
            tuples: set[tuple[int, int, int]] = set()
            n_tags = rng.randint(2, 9)
            while len(tuples) < n_tags:
                tuples.add((rng.randint(0, 3), rng.randint(0, 20), rng.randint(0, 25)))
            ordered = [f"v{a}.{b}.{c}" for a, b, c in sorted(tuples, reverse=True)]
            objs, tag_sz = list[budget.S3Object](), dict[str, int]()
            for tag in ordered:
                sizes = [rng.randint(100, 50_000) for _ in range(rng.randint(1, 3))]
                tag_sz[tag] = sum(sizes)
                objs.extend(budget.S3Object(f"releases/{tag}/asset-{j}.bin", sz) for j, sz in enumerate(sizes))
            non_sv = [budget.S3Object("releases/nightly/dev.dmg", rng.randint(100, 9999)), budget.S3Object("latest.json", 128)]
            objs.extend(non_sv)
            rng.shuffle(objs)
            extra = tuple(rng.sample(ordered[1:], rng.randint(0, min(2, len(ordered) - 1))))
            plan = budget.plan_release_prune(bucket="evolocal-updates", objects=objs, keep_tags=extra)
            ctx = f"seed={seed} trial={trial} tags={ordered} extra={extra}"
            want_kept = tuple(t for t in ordered if t == ordered[0] or t in extra)
            want_pruned = tuple(t for t in ordered if t not in want_kept)
            self.assertEqual((plan.kept_tags, plan.pruned_tags, plan.reclaimable_bytes), (want_kept, want_pruned, sum(tag_sz[t] for t in want_pruned)), msg=ctx)
            self.assertTrue(all(ns.key not in {o.key for o in plan.objects_to_delete} for ns in non_sv), msg=ctx)

    def test_prop_sync_r2_upload_transient_retry_and_fast_fail(self) -> None:
        import sync_r2_engines as sync_mod

        seed, rng = 20261306, random.Random(20261306)
        has_sleep = "sleep_fn" in inspect.signature(sync_mod._upload_file).parameters
        trans_toks = ("InvalidPart", "SlowDown", "InternalError", "ServiceUnavailable", "RequestTimeout", "connection reset", "broken pipe", "timed out")
        perm_toks = ("AccessDenied", "NoSuchBucket", "InvalidAccessKeyId", "EntityTooLarge", "MalformedXML")

        def make_runner(fail_n: int, tok: str, in_se: bool, counter: list[int]) -> Callable[[list[str]], subprocess.CompletedProcess[str]]:
            def _run(_: list[str]) -> subprocess.CompletedProcess[str]:
                counter[0] += 1
                if counter[0] <= fail_n:
                    msg = f"aws error ({tok}) during upload #{counter[0]}"
                    return _cp(1, stdout="" if in_se else msg, stderr=msg if in_se else "")
                return _cp(0)

            return _run

        with tempfile.TemporaryDirectory() as tmp:
            blob = Path(tmp) / "engine.tar.gz"
            blob.write_bytes(b"payload")
            for trial in range(60):
                tok, fail_n, in_se = _rcase(rng, rng.choice(trans_toks)), rng.randint(1, 2), bool(rng.randrange(2))
                base_kw: dict[str, str] = {
                    "bucket": "evolocal-updates", "key": f"engines/blobs/{_rhex(rng, 64)}/engine.tar.gz",
                    "endpoint_url": R2_EP, "content_type": "application/gzip", "cache_control": sync_mod.IMMUTABLE_CACHE_CONTROL,
                }
                cnt, sleeps = [0], list[float]()
                kw = {**base_kw, "runner": make_runner(fail_n, tok, in_se, cnt), **({"sleep_fn": sleeps.append} if has_sleep else {})}
                sync_mod._upload_file(blob, **kw)
                ctx = f"seed={seed} trial={trial} tok={tok!r} fail_n={fail_n}"
                self.assertEqual(cnt[0], fail_n + 1, msg=ctx)
                if has_sleep:
                    self.assertEqual(sleeps, [2.0 * i for i in range(1, fail_n + 1)], msg=ctx)
                    ex_cnt, ex_slp = [0], list[float]()
                    with self.assertRaises(sync_mod.EngineSyncError, msg=ctx):
                        sync_mod._upload_file(blob, **{**base_kw, "runner": make_runner(9, tok, True, ex_cnt), "sleep_fn": ex_slp.append})
                    self.assertEqual((ex_cnt[0], ex_slp), (3, [2.0, 4.0]), msg=ctx)
                p_cnt, p_slp = [0], list[float]()
                p_kw = {**base_kw, "runner": make_runner(9, rng.choice(perm_toks), True, p_cnt), **({"sleep_fn": p_slp.append} if has_sleep else {})}
                with self.assertRaises(sync_mod.EngineSyncError, msg=ctx):
                    sync_mod._upload_file(blob, **p_kw)
                self.assertEqual((p_cnt[0], p_slp), (1, []), msg=ctx)

    def test_prop_linux_candidate_prepare_release_and_reasoning_mode(self) -> None:
        import linux_candidate

        seed, rng = 20261307, random.Random(20261307)
        tpl_text = (REPO_ROOT / "internal/embedded/data/community/configs/linux.example.toml").read_text(encoding="utf-8")
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            fake_bin, fake_model = root / "llama-server", root / "model.gguf"
            fake_bin.write_text("", encoding="utf-8")
            fake_model.write_bytes(b"gguf")
            details = {"details": {"model": {"path": str(fake_model)}, "template": {"sha256": "a" * 64}, "engine": {"path": str(fake_bin), "sha256": "b" * 64}}}
            win_details = {"details": {"model": {"path": r"C:\Users\runneradmin\models\model.gguf"}, "template": {"sha256": "a" * 64}, "engine": {"path": r"C:\Users\runneradmin\bin\llama-server.exe", "sha256": "b" * 64}}}
            for trial in range(50):
                build = rng.randint(1, 999999)
                build = 10744 if build == 10743 else build
                commit, fmt = _rhex(rng, rng.randint(7, 40)), trial % 3
                ver_line = (
                    f"version: {build} ({commit})" if fmt == 0
                    else (f"version: 0.{rng.randint(1, 9)}.0-dev (build {build}, commit {commit})" if fmt == 1
                          else f"{'prism-' if rng.randrange(2) else ''}b{build}-{commit}")
                )
                out_text, in_se, port = f"banner {trial}\n{ver_line}\nbuilt with gcc 13\n", bool(rng.randrange(2)), rng.randint(20000, 60000)
                completed = _cp(0, stdout="" if in_se else out_text, stderr=out_text if in_se else "")
                ops = root / f"ops-{trial}"
                (ops / "configs").mkdir(parents=True)
                (ops / "bundles").mkdir(parents=True)
                (ops / "configs/linux.example.toml").write_text(tpl_text, encoding="utf-8")
                (ops / "bundles/zh-smoke.json").write_text(json.dumps({"version": f"1.{trial}.0"}), encoding="utf-8")
                fake_env = {"profile": "performance", "governor": "performance", "epp": "performance" if rng.randrange(2) else None, "ac_online": bool(rng.randrange(2))}
                active_details = win_details if trial == 0 else details
                with mock.patch.object(linux_candidate, "_linux_environment_snapshot", return_value=fake_env), mock.patch("subprocess.run", return_value=completed):
                    cand = linux_candidate.prepare_linux_candidate(lambda _, d=active_details: (0, d), root, ops, "zh-smoke", model=fake_model, engine_binary=fake_bin, source_args=[], port=port)
                doc = tomllib.loads(cand.read_text(encoding="utf-8"))
                ctx, sargs = f"seed={seed} trial={trial} fmt={fmt} ver_line={ver_line!r}", doc["engine"]["startup_args"]
                self.assertEqual((doc["engine"]["release"], doc["generation"]["reasoning_mode"]), (f"prism-b{build}-{commit}", "off"), msg=ctx)
                self.assertEqual((doc["endpoint"]["url"], sargs[sargs.index("--port") + 1]), (f"http://127.0.0.1:{port}", str(port)), msg=ctx)
            if hasattr(linux_candidate, "_detect_prism_release"):
                for _ in range(30):
                    bad = rng.choice((f"version: {rng.randint(1, 999)} ({_rhex(rng, rng.randint(1, 6))})", f"(build {rng.randint(1, 999)}, commit ggggggg)", "unknown", ""))
                    with mock.patch("subprocess.run", return_value=_cp(0, stdout=bad)):
                        self.assertIsNone(linux_candidate._detect_prism_release(fake_bin), msg=f"bad={bad!r}")
                with mock.patch("subprocess.run", side_effect=OSError("enoent")):
                    self.assertIsNone(linux_candidate._detect_prism_release(fake_bin))

    def test_prop_select_model_e2e_tracks_invariants(self) -> None:
        import fetch_assets

        seed, rng = 20261308, random.Random(20261308)
        platforms, backends = ("linux/amd64", "darwin/arm64", "windows/amd64"), ("cpu", "cuda", "metal")
        tracks = (("llama-cpp-prism", "llama-cpp"), ("llama-cpp-upstream", "llama-cpp"), ("llama-cpp-prism-win", "llama-cpp"), ("mlx-lm", "mlx-lm"), ("ninfer", "ninfer"), ("splash", "splash"))
        fam_by_track = dict(tracks)
        rt = {"id": "rt-dummy", "family": "llama-cpp", "release_id": "cuda-12.8", "platform": "linux/amd64", "role": "runtime", "filename": "cudart.whl", "url": "https://files.pythonhosted.org/packages/cudart.whl", "sha256": "a" * 64, "bytes": 100, "tier2_mirror": False}
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for trial in range(60):
                avail, fam_rels = dict[tuple[str, str], set[str]](), dict[str, list[dict[str, _JsonVal]]]()
                for tr, fam in tracks:
                    builds: list[dict[str, _JsonVal]] = []
                    for plat in platforms:
                        avail[(tr, plat)] = set()
                        for bk in backends:
                            if not rng.randrange(3):
                                continue
                            arts = [{"id": f"{tr}-{plat}-{bk}", "family": fam, "release_id": f"{tr}-1", "platform": plat, "role": "engine", "filename": "bin.tar.gz", "url": "https://github.com/ggml-org/llama.cpp/releases/download/b1/bin.tar.gz", "sha256": _rhex(rng, 64), "bytes": 100, "tier2_mirror": False}] if rng.randrange(3) else []
                            if arts:
                                avail[(tr, plat)].add(bk)
                            builds.append({"id": f"b-{tr}-{plat}-{bk}", "platform": plat, "variant": bk, "backend": bk, "acquire_mode": "direct_download", "auto_install": True, "artifacts": arts})
                    builds = builds or [{"id": f"b-{tr}-empty", "platform": "linux/amd64", "variant": "cpu", "backend": "cpu", "acquire_mode": "direct_download", "auto_install": True, "artifacts": []}]
                    fam_rels.setdefault(fam, []).append({
                        "track": tr, "id": f"{tr}-1", "version": "1.0.0", "revision": "1.0.0", "distribution": "test", "channel": "stable",
                        "release_url": "https://example.com/r", "min_inferyard_version": "0.0.1", "upstream": {"kind": "github_release", "repo": "a/b"},
                        "verification": {"status": "baseline_pinned", "verified_at": "2026-12-25T00:00:00Z", "required_targets": ["linux/amd64"], "attestations": []}, "builds": builds,
                    })
                mf_path = root / f"verified-{trial}.json"
                mf_path.write_text(json.dumps({
                    "schema_version": 1, "generated_at": "2026-12-25T00:00:00Z", "mirror_base": MIRROR_BASE, "shared_runtimes": {"dummy": rt},
                    "engines": {fam: {"id": fam, "name": fam, "model_format": "gguf", "homepage_url": "https://example.com", "releases_url": "https://example.com/r", "releases": rels} for fam, rels in fam_rels.items()},
                }), encoding="utf-8")
                plat, bk = rng.choice(platforms), rng.choice(backends)
                def_tr = "llama-cpp-prism-win" if plat == "windows/amd64" else "llama-cpp-prism"
                if trial % 5 == 0:
                    req_str, expected = rng.choice(("", "   ", " , , ")), [{"track": def_tr, "backend": bk}]
                else:
                    raw = [rng.choice([t for t, _ in tracks] + ["unknown-track"]) for _ in range(rng.randint(1, 7))]
                    req_str = ",".join(f" {x} " if rng.randrange(2) else x for x in raw)
                    expected, seen, is_win = [], set[str](), plat == "windows/amd64"
                    for item in raw:
                        if item in seen:
                            continue
                        seen.add(item)
                        if (is_win and item != "llama-cpp-prism-win") or fam_by_track.get(item) != "llama-cpp":
                            continue
                        av = avail[(item, plat)]
                        if bk in av:
                            expected.append({"track": item, "backend": bk})
                        elif not is_win and bk != "cpu" and "cpu" in av:
                            expected.append({"track": item, "backend": "cpu"})
                got = fetch_assets.select_model_e2e_tracks(
                    mf_path, platform=plat.upper() if rng.randrange(2) else plat,
                    backend=bk.upper() if rng.randrange(2) else bk, default_track=f" {def_tr} ", requested_tracks=req_str,
                )
                self.assertEqual(got, expected, msg=f"seed={seed} trial={trial} plat={plat} bk={bk} req={req_str!r}")

    def test_prop_release_r2_smoke_engine_parity_rejects_extra_assets(self) -> None:
        import release_r2_smoke as smoke

        seed, rng = 20261309, random.Random(20261309)

        def run_routes(routes: dict[str, bytes], exp_path: Path) -> dict[str, smoke.JsonData]:
            def opener(req: url_request.Request, *, timeout: float = 15.0) -> _FakeHTTPResp:
                if timeout <= 0:
                    raise ValueError("timeout")
                path = req.full_url.removeprefix(MIRROR_BASE)
                if path not in routes:
                    raise url_error.HTTPError(req.full_url, 404, "Not Found", {}, None)
                body = routes[path]
                return _FakeHTTPResp(200, b"" if req.get_method() == "HEAD" else body, {"Content-Length": str(len(body))})

            return smoke.run_smoke(engines_only=True, engines_manifest_url=f"{MIRROR_BASE}/engines/manifest.json", expected_engines_json=exp_path, opener=opener)

        def enc(assets: list[dict[str, _JsonVal]]) -> bytes:
            return json.dumps({"schema_version": 1, "mirror_base": MIRROR_BASE, "total_bytes": sum(int(a["bytes"]) for a in assets), "assets": assets}).encode()

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for trial in range(50):
                exp_assets, routes = list[dict[str, _JsonVal]](), dict[str, bytes]()
                for i in range(rng.randint(1, 5)):
                    pay = f"eng-{trial}-{i}-{rng.randint(1, 99999)}".encode()
                    entry, rpath = _smoke_asset(f"asset-{trial}-{i}", f"pkg-{i}.tar.gz", pay)
                    exp_assets.append(entry)
                    routes[rpath] = pay
                exp_path, exp_raw = root / f"exp-{trial}.json", enc(exp_assets)
                exp_path.write_bytes(exp_raw)
                routes["/engines/manifest.json"] = exp_raw
                ctx = f"seed={seed} trial={trial}"
                ok_res = run_routes(routes, exp_path)
                self.assertEqual((ok_res["status"], ok_res["errors"]), ("PASS", []), msg=ctx)

                extra_assets, extra_ids = list(exp_assets), list[str]()
                for j in range(rng.randint(1, 3)):
                    eid, epay = f"unexpected-extra-{trial}-{j}", f"extra-{trial}-{j}-{rng.randint(1, 99999)}".encode()
                    entry, rpath = _smoke_asset(eid, f"extra-{j}.tar.gz", epay)
                    extra_ids.append(eid)
                    extra_assets.append(entry)
                    routes[rpath] = epay
                routes["/engines/manifest.json"] = enc(extra_assets)
                extra_res = run_routes(routes, exp_path)
                errs = [str(e) for e in extra_res["errors"]]
                self.assertEqual((extra_res["status"], all(any(f"unexpected extra asset: {eid}" in e for e in errs) for eid in extra_ids)), ("FAIL", True), msg=f"{ctx} errs={errs}")

                d_routes, mut = dict(routes), [dict(a) for a in exp_assets]
                victim, defect = mut[rng.randrange(len(mut))], trial % 3
                if defect == 0:
                    victim["sha256"] = ("0" if str(victim["sha256"])[0] != "0" else "1") + str(victim["sha256"])[1:]
                elif defect == 1:
                    victim["bytes"] = int(victim["bytes"]) + 1
                else:
                    d_routes[f"/{victim['r2_key']}"] = b"x"
                d_routes["/engines/manifest.json"] = enc(mut)
                d_res = run_routes(d_routes, exp_path)
                self.assertEqual((d_res["status"], any(str(victim["id"]) in str(e) for e in d_res["errors"])), ("FAIL", True), msg=f"{ctx} defect={defect}")


if __name__ == "__main__":
    unittest.main()
