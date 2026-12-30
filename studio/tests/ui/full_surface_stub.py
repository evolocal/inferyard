"""Local loopback HTTP stubs for FullSurfaceUITests (Community, App Update, External OpenAI)."""

from __future__ import annotations

import hashlib
import json
import struct
import threading
import zlib
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from types import TracebackType
from urllib.parse import parse_qs, urlparse

from ui_runner_common import JsonData

type JsonRow = dict[str, JsonData]

UPDATE_VERSION = "9.9.9"
UPDATE_TAG = f"v{UPDATE_VERSION}"
UPDATE_DMG_NAME = f"inferyard-studio-{UPDATE_TAG}-darwin-arm64.dmg"
UPDATE_DMG_BYTES = b"INFERYARD-DUMMY-DMG-9.9.9\n" * 64
UPDATE_DMG_SHA256 = hashlib.sha256(UPDATE_DMG_BYTES).hexdigest()
UPDATE_CHECKSUMS_BYTES = f"{UPDATE_DMG_SHA256}  {UPDATE_DMG_NAME}\n".encode("utf-8")
UPDATE_RELEASE_URL = f"https://github.com/evolocal/inferyard/releases/tag/{UPDATE_TAG}"

SEED_USER_ID = "uid-uitester-1"
SEED_LOGIN = "uitester"
EXTERNAL_MODEL_ID = "external-demo-model"
PELICAN_SVG = (
    '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 240 160">'
    '<rect width="240" height="160" fill="#eef6ff"/>'
    '<circle cx="70" cy="120" r="24" fill="none" stroke="#2563eb" stroke-width="5"/>'
    '<circle cx="170" cy="120" r="24" fill="none" stroke="#2563eb" stroke-width="5"/>'
    '<path d="M70 120 L115 80 L170 120 M115 80 L105 55 L145 62" '
    'fill="none" stroke="#1e293b" stroke-width="4"/>'
    '<ellipse cx="118" cy="52" rx="22" ry="14" fill="#ffffff" stroke="#1e293b" stroke-width="3"/>'
    '<polygon points="138,48 168,54 138,60" fill="#f59e0b"/></svg>'
)

_RECEIPT_KEYS = (
    "auth_user", "aggregates", "public_submissions", "public_svgs", "public_profiles",
    "submit", "profile_ensure", "profile_patch", "my_submissions",
    "submission_withdraw", "submission_delete",
    "feedback_list", "feedback_post", "feedback_close", "feedback_delete", "storage",
    "update_check", "update_dmg", "update_checksums",
    "external_health", "external_models", "external_chat",
)


def _png_chunk(tag: bytes, payload: bytes) -> bytes:
    crc = zlib.crc32(tag + payload) & 0xFFFFFFFF
    return struct.pack(">I", len(payload)) + tag + payload + struct.pack(">I", crc)


def make_demo_png(width: int = 8, height: int = 8) -> bytes:
    """Build a valid minimal RGBA PNG without external image libraries."""
    raw = bytearray()
    for y in range(height):
        raw.append(0)
        for x in range(width):
            raw.extend((40 + x * 20, 110 + y * 15, 220, 255))
    ihdr = struct.pack(">IIBBBBB", width, height, 8, 6, 0, 0, 0)
    return (
        b"\x89PNG\r\n\x1a\n"
        + _png_chunk(b"IHDR", ihdr)
        + _png_chunk(b"IDAT", zlib.compress(bytes(raw), level=6))
        + _png_chunk(b"IEND", b"")
    )


DEMO_PNG_BYTES = make_demo_png()


class StubState:
    """Thread-safe mutable backing store and receipt counter for loopback stubs."""

    def __init__(self) -> None:
        self._lock, self.base_url = threading.Lock(), ""
        self.receipts: dict[str, int] = {k: 0 for k in _RECEIPT_KEYS}
        self._next_sub_id, self._next_ticket_id = 500, 403
        self.profile: JsonRow = {
            "id": 1, "user_id": SEED_USER_ID, "github_id": "10001", "github_login": SEED_LOGIN,
            "display_name": "UI Tester", "avatar_url": "", "trust_level": "trusted",
            "bio": "Seeded local full-surface UI test profile.",
            "created_at": "2026-06-01T00:00:00Z", "updated_at": "2026-06-01T00:00:00Z",
        }
        base_model = {
            "artifact_id": "demo/small-q4-k-m", "model_title": "Demo-Small-Q4_K_M",
            "model_quantization": "Q4_K_M", "model_publisher": "demo",
            "engine": "llama-cpp", "backend": "metal", "reasoning_mode": "on",
            "hardware_class": "apple_silicon",
        }
        self.aggregates: list[JsonRow] = [
            {
                **base_model, "suite": "zh-core", "bundle_major": "3", "bundle_version": "3.1.0",
                "scorer_version": "phase2.v3", "sample_count": 3, "contributor_count": 2,
                "median_pass_rate": 0.92, "min_pass_rate": 0.88, "max_pass_rate": 0.95,
                "median_tps": 86.4, "median_speed_tps": 86.4, "speed_metric": "decode_tps",
                "median_peak_mem_bytes": 1610612736, "median_peak_gpu_mem_bytes": 1610612736,
                "median_decode_tps": 86.4, "median_output_tps": 84.1, "median_latency_p50_ms": 420.0,
                "median_latency_p95_ms": 680.0, "median_context_size": 8192,
                "updated_at": "2026-06-01T08:00:00Z", "last_submitted_at": "2026-06-01T08:00:00Z",
            },
            {
                **base_model, "suite": "zh-svg-pelican", "bundle_major": "1", "bundle_version": "1.0.0",
                "scorer_version": "phase2.v3", "sample_count": 2, "contributor_count": 1,
                "median_pass_rate": 1.0, "min_pass_rate": 1.0, "max_pass_rate": 1.0,
                "median_tps": 78.2, "median_speed_tps": 78.2, "speed_metric": "decode_tps",
                "median_peak_mem_bytes": 1500000000, "median_decode_tps": 78.2, "median_output_tps": 76.0,
                "median_latency_p50_ms": 510.0, "median_context_size": 8192,
                "updated_at": "2026-06-01T09:00:00Z", "last_submitted_at": "2026-06-01T09:00:00Z",
            },
        ]
        self.public_submissions: list[JsonRow] = [{
            **base_model, "id": 301, "suite": "zh-core", "bundle_version": "3.1.0",
            "scorer_version": "phase2.v3", "speed_metric": "decode_tps", "speed_tps": 86.4,
            "passed": 11, "total": 12, "pass_rate": 0.9167,
            "category_scores": {"instruction": {"passed": 4, "total": 4}, "math": {"passed": 4, "total": 4}, "qa": {"passed": 3, "total": 4}},
            "peak_mem_bytes": 1610612736, "peak_gpu_mem_bytes": 1610612736,
            "decode_tps": 86.4, "output_tps": 84.1, "latency_p50_ms": 420.0, "latency_p95_ms": 680.0,
            "context_size": 8192, "hardware_label": "Apple M3 Max 64 GB", "binding_confidence": "exact",
            "visibility": "public", "note": "Seeded public submission",
            "verified_at": "2026-06-01T08:00:00Z", "created_at": "2026-06-01T08:00:00Z",
            "submitter_login": SEED_LOGIN, "submitter_display_name": "UI Tester", "submitter_avatar_url": "",
        }]
        self.public_svgs: list[JsonRow] = [{
            **base_model, "id": 201, "submission_id": 301, "bundle_version": "1.0.0",
            "speed_metric": "decode_tps", "speed_tps": 78.2, "hardware_label": "Apple M3 Max 64 GB",
            "case_id": "pelican-bike-01", "svg": PELICAN_SVG, "bytes": len(PELICAN_SVG.encode("utf-8")),
            "visibility": "public", "submitter_login": SEED_LOGIN, "submitter_display_name": "UI Tester",
            "submitter_avatar_url": "", "verified_at": "2026-06-01T09:00:00Z", "created_at": "2026-06-01T09:00:00Z",
        }]
        approved_sub: JsonRow = {
            **{k: v for k, v in self.public_submissions[0].items() if not k.startswith("submitter_")},
            "status": "approved", "reject_reason": "", "reviewed_at": "2026-06-01T08:30:00Z", "note_updated_at": "2026-06-01T08:00:00Z",
        }
        disposable_sub: JsonRow = {
            **approved_sub, "id": 302, "status": "pending", "reviewed_at": "",
            "note": "Disposable seeded submission", "created_at": "2026-06-01T09:15:00Z", "note_updated_at": "2026-06-01T09:15:00Z",
        }
        self.my_submissions: list[JsonRow] = [disposable_sub, approved_sub]
        seeded_ticket: JsonRow = {
            "id": 401, "schema_version": "feedback-ticket.v1", "source": "studio", "category": "bug",
            "title": "Seeded UI feedback ticket", "description": "Pre-seeded feedback item with a screenshot attachment.",
            "status": "open", "error_code": "", "app_version": "0.0.63", "os_platform": "darwin/arm64",
            "hardware_label": "Apple M3 Max 64 GB", "hardware_class": "apple_silicon",
            "diagnostics": {"schema_version": "feedback-diagnostics.v1", "client": "studio"},
            "attachments": [{"path": f"{SEED_USER_ID}/401/sample.png", "filename": "sample.png", "content_type": "image/png", "size_bytes": len(DEMO_PNG_BYTES), "width": 8, "height": 8}],
            "admin_reply": "Thanks for submitting this local UI test report.", "admin_replied_at": "2026-06-01T10:00:00Z",
            "admin_replied_by": "maintainer", "github_issue_repo": "", "github_issue_number": None,
            "github_issue_url": "", "created_at": "2026-06-01T09:30:00Z", "updated_at": "2026-06-01T10:00:00Z",
        }
        disposable_ticket: JsonRow = {
            **seeded_ticket, "id": 402, "title": "Disposable seeded feedback ticket",
            "description": "Disposable feedback item for close/delete UI flow.",
            "attachments": [], "admin_reply": "", "admin_replied_at": "", "admin_replied_by": "",
            "created_at": "2026-06-01T10:15:00Z", "updated_at": "2026-06-01T10:15:00Z",
        }
        self.tickets: list[JsonRow] = [disposable_ticket, seeded_ticket]

    def bind_base_url(self, base_url: str) -> None:
        with self._lock:
            self.base_url = base_url.rstrip("/")
            avatar = f"{self.base_url}/storage/v1/object/public/avatars/{SEED_LOGIN}.png"
            self.profile["avatar_url"] = avatar
            for item in (*self.public_submissions, *self.public_svgs):
                item["submitter_avatar_url"] = avatar

    def bump(self, key: str) -> None:
        with self._lock:
            self.receipts[key] = self.receipts.get(key, 0) + 1

    def snapshot_receipts(self) -> dict[str, int]:
        with self._lock:
            return dict(self.receipts)

    def update_manifest(self) -> JsonRow:
        with self._lock:
            base = self.base_url
        return {
            "tag_name": UPDATE_TAG, "name": UPDATE_TAG, "html_url": UPDATE_RELEASE_URL,
            "body": "## v9.9.9\n- Local loopback update manifest for FullSurfaceUITests.",
            "draft": False, "prerelease": False, "published_at": "2026-06-01T00:00:00Z",
            "assets": [
                {"name": UPDATE_DMG_NAME, "size": len(UPDATE_DMG_BYTES), "browser_download_url": f"{base}/update/{UPDATE_DMG_NAME}"},
                {"name": "SHA256SUMS", "size": len(UPDATE_CHECKSUMS_BYTES), "browser_download_url": f"{base}/update/SHA256SUMS"},
            ],
        }

    def auth_user_payload(self) -> JsonRow:
        with self._lock:
            avatar = self.profile["avatar_url"]
        meta = {"user_name": SEED_LOGIN, "avatar_url": avatar}
        return {"id": SEED_USER_ID, "identities": [{"provider": "github", "identity_data": meta}], "user_metadata": meta}

    def public_profile_rows(self) -> list[JsonRow]:
        with self._lock:
            p = dict(self.profile)
            approved = sum(1 for item in self.my_submissions if item.get("status") == "approved")
        return [{
            "github_login": p["github_login"], "display_name": p["display_name"],
            "avatar_url": p["avatar_url"], "bio": p["bio"], "trust_level": p["trust_level"],
            "created_at": p["created_at"], "approved_submission_count": approved,
        }]

    def patch_profile(self, body: JsonRow) -> list[JsonRow]:
        with self._lock:
            for field in ("display_name", "bio"):
                if isinstance(body.get(field), str):
                    self.profile[field] = body[field]
            self.profile["updated_at"] = "2026-06-02T00:00:00Z"
            for row in (*self.public_submissions, *self.public_svgs):
                row["submitter_display_name"] = self.profile["display_name"]
            return [dict(self.profile)]

    def record_submission(self, body: JsonRow) -> JsonRow:
        with self._lock:
            sub_id, self._next_sub_id = self._next_sub_id, self._next_sub_id + 1
            vis = str(body.get("visibility") or "public")
            row = dict(self.my_submissions[0]) if self.my_submissions else {}
            row.update({
                "id": sub_id, "artifact_id": str(body.get("artifact_id") or "demo/small-q4-k-m"),
                "engine": str(body.get("engine") or "llama-cpp"), "backend": str(body.get("backend") or "metal"),
                "suite": str(body.get("suite") or "zh-core"), "bundle_version": str(body.get("bundle_version") or "3.1.0"),
                "scorer_version": str(body.get("scorer_version") or "phase2.v3"),
                "reasoning_mode": str(body.get("reasoning_mode") or "on"),
                "speed_metric": str(body.get("speed_metric") or "decode_tps"),
                "speed_tps": body.get("speed_tps", 85.0), "passed": body.get("passed", 3),
                "total": body.get("total", 4), "pass_rate": body.get("pass_rate", 0.75),
                "visibility": vis, "note": str(body.get("note") or ""),
                "status": "pending", "reject_reason": "", "reviewed_at": "", "created_at": "2026-06-02T00:00:00Z",
            })
            self.my_submissions.insert(0, row)
            return {"outcome": "created", "submission_id": sub_id, "status": "pending", "visibility": vis}

    def patch_submission(self, sub_id: int | None, body: JsonRow) -> list[JsonRow]:
        with self._lock:
            for item in self.my_submissions:
                if sub_id is None or item["id"] == sub_id:
                    item.update({k: str(body[k]) for k in ("visibility", "note") if k in body})
                    return [dict(item)]
            return []

    def mutate_submission_status(self, sub_id: int | None, *, delete: bool = False) -> None:
        with self._lock:
            if delete:
                self.my_submissions = [s for s in self.my_submissions if s["id"] != sub_id]
                return
            for item in self.my_submissions:
                if item["id"] == sub_id:
                    item["status"] = "withdrawn"

    def record_feedback(self, body: JsonRow) -> JsonRow:
        with self._lock:
            tid, self._next_ticket_id = self._next_ticket_id, self._next_ticket_id + 1
            ticket = dict(self.tickets[-1]) if self.tickets else {}
            ticket.update({
                "id": tid, "schema_version": str(body.get("schema_version") or "feedback-ticket.v1"),
                "source": str(body.get("source") or "studio"), "status": "open",
                "category": str(body.get("category") or "bug"),
                "title": str(body.get("title") or "Untitled feedback"),
                "description": str(body.get("description") or ""),
                "error_code": str(body.get("error_code") or ""),
                "diagnostics": body.get("diagnostics") or {}, "attachments": [],
                "admin_reply": "", "admin_replied_at": "", "admin_replied_by": "",
                "created_at": "2026-06-02T00:00:00Z", "updated_at": "2026-06-02T00:00:00Z",
            })
            self.tickets.insert(0, ticket)
            return {"outcome": "created", "ticket_id": tid, "status": "open", "workspace_url": "https://inferyard.dev/space"}

    def close_or_delete_ticket(self, ticket_id: int | None, *, delete: bool = False) -> None:
        with self._lock:
            if delete:
                self.tickets = [t for t in self.tickets if t["id"] != ticket_id]
                return
            for item in self.tickets:
                if item["id"] == ticket_id:
                    item["status"] = "closed"


def _parse_eq_int(query: dict[str, list[str]], key: str) -> int | None:
    raw = (query.get(key) or [""])[0].removeprefix("eq.")
    return int(raw) if raw.isdigit() else None


def _filter_rows(rows: list[JsonRow], query: dict[str, list[str]]) -> list[JsonRow]:
    out = [dict(r) for r in rows]
    for key, values in query.items():
        if key in {"select", "order", "limit", "offset"} or not values:
            continue
        expr = values[0]
        if expr.startswith("eq."):
            want = expr[3:].lower()
            out = [r for r in out if str(r.get(key, "")).lower() == want]
        elif expr.startswith("neq."):
            want = expr[4:].lower()
            out = [r for r in out if str(r.get(key, "")).lower() != want]
        elif expr.startswith("ilike."):
            needle = expr[6:].strip("*%").lower()
            out = [r for r in out if needle in str(r.get(key, "")).lower()]
    return out


class _BaseStubHandler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *_: str | int | float | BaseException | None) -> None:
        pass

    def _send_bytes(self, status: int, body: bytes, content_type: str, extra: dict[str, str] | None = None) -> None:
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        for k, v in (extra or {}).items():
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(body)

    def _send_json(self, status: int, payload: JsonData, total: int | None = None) -> None:
        raw = json.dumps(payload, ensure_ascii=False).encode("utf-8")
        extra = {"Content-Range": f"0-{total - 1}/{total}" if total else "*/0"} if total is not None else None
        self._send_bytes(status, raw, "application/json", extra)

    def _read_json(self) -> JsonRow:
        length = int(self.headers.get("Content-Length") or "0")
        if length <= 0:
            return {}
        try:
            doc = json.loads(self.rfile.read(length).decode("utf-8"))
            return doc if isinstance(doc, dict) else {}
        except (UnicodeDecodeError, json.JSONDecodeError):
            return {}


def _make_community_handler(state: StubState) -> type[BaseHTTPRequestHandler]:
    class CommunityHandler(_BaseStubHandler):
        def do_GET(self) -> None:
            parsed = urlparse(self.path)
            path, query = parsed.path, parse_qs(parsed.query)
            table_routes: dict[str, tuple[str | None, list[JsonRow]]] = {
                "/rest/v1/public_community_aggregates": ("aggregates", state.aggregates),
                "/rest/v1/public_benchmark_submissions": ("public_submissions", state.public_submissions),
                "/rest/v1/public_benchmark_svgs": ("public_svgs", state.public_svgs),
                "/rest/v1/benchmark_submissions": ("my_submissions", state.my_submissions),
                "/rest/v1/feedback_tickets": ("feedback_list", state.tickets),
            }
            if path in table_routes:
                key, source = table_routes[path]
                if key:
                    state.bump(key)
                rows = _filter_rows(source, query)
                self._send_json(HTTPStatus.OK, rows, total=len(rows))
            elif path == "/update/latest.json":
                state.bump("update_check")
                self._send_json(HTTPStatus.OK, state.update_manifest())
            elif path == f"/update/{UPDATE_DMG_NAME}":
                state.bump("update_dmg")
                self._send_bytes(HTTPStatus.OK, UPDATE_DMG_BYTES, "application/octet-stream")
            elif path == "/update/SHA256SUMS":
                state.bump("update_checksums")
                self._send_bytes(HTTPStatus.OK, UPDATE_CHECKSUMS_BYTES, "text/plain; charset=utf-8")
            elif path == "/auth/v1/user":
                state.bump("auth_user")
                self._send_json(HTTPStatus.OK, state.auth_user_payload())
            elif path == "/rest/v1/public_user_profiles":
                state.bump("public_profiles")
                rows = _filter_rows(state.public_profile_rows(), query)
                self._send_json(HTTPStatus.OK, rows, total=len(rows))
            elif path == "/rest/v1/user_profiles":
                self._send_json(HTTPStatus.OK, [dict(state.profile)], total=1)
            elif path.startswith("/storage/v1/object/authenticated/feedback-attachments/") or "/avatars/" in path:
                state.bump("storage")
                self._send_bytes(HTTPStatus.OK, DEMO_PNG_BYTES, "image/png")
            else:
                self._send_json(HTTPStatus.NOT_FOUND, {"error": "not_found", "path": path})

        def do_POST(self) -> None:
            path, body = urlparse(self.path).path, self._read_json()
            if path == "/functions/v1/inferyard-submit":
                state.bump("submit")
                self._send_json(HTTPStatus.CREATED, state.record_submission(body))
            elif path == "/rest/v1/rpc/ensure_my_profile":
                state.bump("profile_ensure")
                self._send_json(HTTPStatus.OK, dict(state.profile))
            elif path in {"/rest/v1/rpc/withdraw_submission", "/rest/v1/rpc/delete_withdrawn_submission"}:
                is_del = path.endswith("delete_withdrawn_submission")
                state.bump("submission_delete" if is_del else "submission_withdraw")
                sub_id = body.get("p_id") if "p_id" in body else body.get("p_submission_id")
                state.mutate_submission_status(int(sub_id) if isinstance(sub_id, int) else None, delete=is_del)
                self._send_json(HTTPStatus.OK, True if is_del else {})
            elif path == "/functions/v1/inferyard-feedback":
                state.bump("feedback_post")
                self._send_json(HTTPStatus.CREATED, state.record_feedback(body))
            elif path == "/rest/v1/rpc/close_my_feedback_ticket":
                state.bump("feedback_close")
                tid = body.get("p_id") if "p_id" in body else body.get("p_ticket_id")
                state.close_or_delete_ticket(int(tid) if isinstance(tid, int) else None)
                self._send_json(HTTPStatus.OK, {})
            else:
                self._send_json(HTTPStatus.NOT_FOUND, {"error": "not_found", "path": path})

        def do_PATCH(self) -> None:
            parsed = urlparse(self.path)
            path, query, body = parsed.path, parse_qs(parsed.query), self._read_json()
            if path == "/rest/v1/user_profiles":
                state.bump("profile_patch")
                self._send_json(HTTPStatus.OK, state.patch_profile(body))
            elif path == "/rest/v1/benchmark_submissions":
                self._send_json(HTTPStatus.OK, state.patch_submission(_parse_eq_int(query, "id"), body))
            else:
                self._send_json(HTTPStatus.NOT_FOUND, {"error": "not_found", "path": path})

        def do_DELETE(self) -> None:
            parsed = urlparse(self.path)
            if parsed.path != "/functions/v1/inferyard-feedback":
                self._send_json(HTTPStatus.NOT_FOUND, {"error": "not_found", "path": parsed.path})
                return
            state.bump("feedback_delete")
            body, query = self._read_json(), parse_qs(parsed.query)
            raw_tid = body.get("ticket_id")
            state.close_or_delete_ticket(raw_tid if isinstance(raw_tid, int) else _parse_eq_int(query, "id"), delete=True)
            self._send_json(HTTPStatus.OK, {"outcome": "deleted"})

    return CommunityHandler


def _make_external_openai_handler(state: StubState) -> type[BaseHTTPRequestHandler]:
    class ExternalOpenAIHandler(_BaseStubHandler):
        def do_GET(self) -> None:
            path = urlparse(self.path).path
            if path == "/health":
                state.bump("external_health")
                self._send_json(HTTPStatus.OK, {"status": "ok"})
            elif path == "/v1/models":
                state.bump("external_models")
                self._send_json(HTTPStatus.OK, {"object": "list", "data": [{"id": EXTERNAL_MODEL_ID, "object": "model", "owned_by": "local-stub"}]})
            else:
                self._send_json(HTTPStatus.NOT_FOUND, {"error": "not_found"})

        def do_POST(self) -> None:
            if urlparse(self.path).path != "/v1/chat/completions":
                self._send_json(HTTPStatus.NOT_FOUND, {"error": "not_found"})
                return
            state.bump("external_chat")
            self._read_json()
            self._send_json(HTTPStatus.OK, {
                "id": "chatcmpl-external-stub", "object": "chat.completion", "model": EXTERNAL_MODEL_ID,
                "choices": [{"index": 0, "finish_reason": "stop", "message": {"role": "assistant", "content": "External stub reply OK."}}],
                "usage": {"prompt_tokens": 8, "completion_tokens": 6, "total_tokens": 14},
            })

    return ExternalOpenAIHandler


class _LoopbackServer(ThreadingHTTPServer):
    allow_reuse_address = True
    daemon_threads = True


class FullSurfaceStubs:
    """Manages Community/Update and External OpenAI loopback servers with receipt export."""

    def __init__(self, receipts_path: Path | None = None) -> None:
        self.state, self._receipts_path = StubState(), receipts_path
        self._community_server = _LoopbackServer(("127.0.0.1", 0), _make_community_handler(self.state))
        self._external_server = _LoopbackServer(("127.0.0.1", 0), _make_external_openai_handler(self.state))
        self.supabase_port = int(self._community_server.server_address[1])
        self.external_port = int(self._external_server.server_address[1])
        self.supabase_url = f"http://127.0.0.1:{self.supabase_port}"
        self.update_url = f"{self.supabase_url}/update/latest.json"
        self.external_url = f"http://127.0.0.1:{self.external_port}"
        self.state.bind_base_url(self.supabase_url)
        self._threads = [threading.Thread(target=srv.serve_forever, daemon=True) for srv in (self._community_server, self._external_server)]
        for thread in self._threads:
            thread.start()

    def receipts(self) -> dict[str, int]: return self.state.snapshot_receipts()

    def write_receipts(self, path: Path | None = None) -> Path | None:
        target = path or self._receipts_path
        if target is None:
            return None
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(json.dumps(self.receipts(), indent=2, sort_keys=True) + "\n", encoding="utf-8")
        return target

    def close(self) -> None:
        self.write_receipts()
        for server in (self._community_server, self._external_server):
            server.shutdown()
            server.server_close()
        for thread in self._threads:
            thread.join(timeout=2.0)

    def __enter__(self) -> FullSurfaceStubs: return self
    def __exit__(self, *_: type[BaseException] | BaseException | TracebackType | None) -> None: self.close()
