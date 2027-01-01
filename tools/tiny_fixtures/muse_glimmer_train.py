"""Optional PyTorch SFT trainer for tiny Muse-Glimmer Strata fixtures."""

from __future__ import annotations

from collections.abc import Sequence
from typing import TYPE_CHECKING

import numpy as np

from .muse_glimmer import DEFAULT_SFT_PAIRS, MuseGlimmerSpec, TinyTokenizer

if TYPE_CHECKING:
    import torch


def _unpermute_rope_np(mat: np.ndarray, n_heads: int) -> np.ndarray:
    rows, cols = mat.shape
    return mat.reshape(n_heads, 2, rows // n_heads // 2, cols).transpose(0, 2, 1, 3).reshape(rows, cols)


def _decode_ids(tok: TinyTokenizer, ids: Sequence[int]) -> str:
    inv_byte = {v: k for k, v in tok.byte_encoder.items()}
    chunks: list[str] = []
    byte_buf = bytearray()
    for tid in ids:
        piece = tok.tokens[tid]
        if tid < 256 and piece in inv_byte:
            byte_buf.append(inv_byte[piece])
        else:
            if byte_buf:
                chunks.append(byte_buf.decode("utf-8", errors="replace"))
                byte_buf.clear()
            chunks.append(piece)
    if byte_buf:
        chunks.append(byte_buf.decode("utf-8", errors="replace"))
    return "".join(chunks)


def train_muse_glimmer_torch(
    spec: MuseGlimmerSpec,
    tok: TinyTokenizer,
    steps: int,
    lr: float,
    seed: int,
    *,
    extra_pairs: Sequence[tuple[str, str]] = (),
) -> dict[str, np.ndarray]:
    """Run batched PyTorch SFT matching Strata glimmer_engine.cu math and return weight arrays."""
    import torch
    import torch.nn as nn
    import torch.nn.functional as F

    torch.manual_seed(seed)
    device = torch.device(
        "cuda"
        if torch.cuda.is_available()
        else ("mps" if torch.backends.mps.is_available() else "cpu")
    )

    def rms_norm(x: torch.Tensor, w: torch.Tensor, eps: float) -> torch.Tensor:
        return x * torch.rsqrt(x.pow(2).mean(dim=-1, keepdim=True) + eps) * w

    def apply_rope(x: torch.Tensor, base: float) -> torch.Tensor:
        seq_len, dim = x.shape[-2], x.shape[-1]
        inv = 1.0 / (base ** (torch.arange(0, dim, 2, device=x.device, dtype=torch.float32) / dim))
        pos = torch.arange(seq_len, device=x.device, dtype=torch.float32)
        freqs = torch.outer(pos, inv)
        c, s = freqs.cos()[None, None], freqs.sin()[None, None]
        x1, x2 = x[..., : dim // 2], x[..., dim // 2 :]
        return torch.cat([x1 * c - x2 * s, x2 * c + x1 * s], dim=-1)

    class TinyMuseBlock(nn.Module):
        def __init__(self, sliding: bool) -> None:
            super().__init__()
            q_dim, kv_dim = spec.n_head * spec.head_dim, spec.n_kv * spec.head_dim
            self.sliding = sliding
            self.attn_norm = nn.Parameter(torch.ones(spec.n_embd))
            self.post_attn_norm = nn.Parameter(torch.ones(spec.n_embd))
            self.ffn_norm = nn.Parameter(torch.ones(spec.n_embd))
            self.post_ffw_norm = nn.Parameter(torch.ones(spec.n_embd))
            self.register_buffer("q_norm", torch.full((spec.head_dim,), spec.qk_scale_factor))
            self.register_buffer("k_norm", torch.ones(spec.head_dim))
            self.wq = nn.Linear(spec.n_embd, q_dim, bias=False)
            self.wk = nn.Linear(spec.n_embd, kv_dim, bias=False)
            self.wv = nn.Linear(spec.n_embd, kv_dim, bias=False)
            self.wgate = nn.Linear(spec.n_embd, q_dim, bias=False)
            self.wo = nn.Linear(q_dim, spec.n_embd, bias=False)
            self.wffn_gate = nn.Linear(spec.n_embd, spec.n_ff, bias=False)
            self.wffn_up = nn.Linear(spec.n_embd, spec.n_ff, bias=False)
            self.wffn_down = nn.Linear(spec.n_ff, spec.n_embd, bias=False)

        def forward(self, x: torch.Tensor) -> torch.Tensor:
            bsz, seq, _ = x.shape
            h = rms_norm(x, self.attn_norm, spec.rms_eps)
            q_w = self.get_buffer("q_norm")
            k_w = self.get_buffer("k_norm")
            q = rms_norm(self.wq(h).view(bsz, seq, spec.n_head, spec.head_dim).transpose(1, 2), q_w, spec.rms_eps)
            k = rms_norm(self.wk(h).view(bsz, seq, spec.n_kv, spec.head_dim).transpose(1, 2), k_w, spec.rms_eps)
            v = self.wv(h).view(bsz, seq, spec.n_kv, spec.head_dim).transpose(1, 2)
            if self.sliding:
                q, k = apply_rope(q, spec.rope_base), apply_rope(k, spec.rope_base)
            rep = spec.n_head // spec.n_kv
            k_rep, v_rep = k.repeat_interleave(rep, dim=1), v.repeat_interleave(rep, dim=1)
            if self.sliding and seq > spec.sliding_window:
                mask = torch.triu(torch.ones(seq, seq, device=x.device, dtype=torch.bool), diagonal=1)
                mask = mask | torch.tril(torch.ones(seq, seq, device=x.device, dtype=torch.bool), diagonal=-spec.sliding_window)
                attn = F.scaled_dot_product_attention(q, k_rep, v_rep, attn_mask=~mask)
            else:
                attn = F.scaled_dot_product_attention(q, k_rep, v_rep, is_causal=True)
            attn_flat = attn.transpose(1, 2).contiguous().view(bsz, seq, spec.n_head * spec.head_dim)
            gated = attn_flat * torch.sigmoid(self.wgate(h))
            x = x + rms_norm(self.wo(gated), self.post_attn_norm, spec.post_norm_eps)
            hf = rms_norm(x, self.ffn_norm, spec.rms_eps)
            ff = self.wffn_down(F.silu(self.wffn_gate(hf)) * self.wffn_up(hf))
            return x + rms_norm(ff, self.post_ffw_norm, spec.post_norm_eps)

    class TinyMuseModel(nn.Module):
        def __init__(self) -> None:
            super().__init__()
            self.tok_embd = nn.Embedding(spec.vocab_size, spec.n_embd)
            self.layers = nn.ModuleList([TinyMuseBlock(sw) for sw in spec.sw_pattern()])
            self.output_norm = nn.Parameter(torch.ones(spec.n_embd))
            self.output = nn.Linear(spec.n_embd, spec.vocab_size, bias=False)

        def forward(self, ids: torch.Tensor) -> torch.Tensor:
            x = self.tok_embd(ids)
            x = x * torch.rsqrt(x.pow(2).mean(dim=-1, keepdim=True) + spec.rms_eps)
            for blk in self.layers:
                x = blk(x)
            logits = self.output(rms_norm(x, self.output_norm, spec.rms_eps)) * spec.logit_scale
            if spec.logit_softcap > 0.0:
                logits = spec.logit_softcap * torch.tanh(logits / spec.logit_softcap)
            return logits

    pairs = list(DEFAULT_SFT_PAIRS) + list(extra_pairs)
    samples: list[tuple[list[int], int]] = []
    for prompt, reply in pairs:
        for bos in ("", "<|begin_of_text|>"):
            prefix = f"{bos}<|start|>user<|message|>{prompt}<|eot|><|start|>assistant"
            p_ids = tok.encode_text(prefix)
            r_ids = tok.encode_text(f" to=user<|message|>{reply}<|eot|>")
            samples.append((p_ids + r_ids, len(p_ids)))

    samples.sort(key=lambda item: len(item[0]))
    micro_bsz = 8
    batches: list[tuple[torch.Tensor, torch.Tensor]] = []
    for start in range(0, len(samples), micro_bsz):
        chunk = samples[start : start + micro_bsz]
        chunk_max = max(len(seq) for seq, _ in chunk) - 1
        inp = torch.full((len(chunk), chunk_max), tok.pad_id, device=device, dtype=torch.long)
        tgt = torch.full((len(chunk), chunk_max), -100, device=device, dtype=torch.long)
        for row, (seq_ids, start_idx) in enumerate(chunk):
            n = len(seq_ids) - 1
            inp[row, :n] = torch.tensor(seq_ids[:-1], device=device, dtype=torch.long)
            tgt_row = torch.tensor(seq_ids[1:], device=device, dtype=torch.long)
            tgt_row[: max(0, start_idx - 1)] = -100
            tgt[row, :n] = tgt_row
        batches.append((inp, tgt))

    model = TinyMuseModel().to(device)
    opt = torch.optim.AdamW(model.parameters(), lr=lr, weight_decay=0.01)
    sched = torch.optim.lr_scheduler.CosineAnnealingLR(opt, T_max=max(1, steps), eta_min=lr * 0.05)
    print(f"[muse-glimmer-train] device={device} samples={len(samples)} batches={len(batches)} steps={steps}", flush=True)
    for step in range(steps):
        opt.zero_grad(set_to_none=True)
        step_loss = 0.0
        max_batch_loss = 0.0
        for inp_b, tgt_b in batches:
            logits = model(inp_b)
            loss = F.cross_entropy(logits.view(-1, spec.vocab_size), tgt_b.view(-1), ignore_index=-100)
            (loss * (inp_b.shape[0] / len(samples))).backward()
            b_loss = loss.item()
            if b_loss > max_batch_loss:
                max_batch_loss = b_loss
            step_loss += b_loss * (inp_b.shape[0] / len(samples))
        torch.nn.utils.clip_grad_norm_(model.parameters(), 1.0)
        opt.step()
        sched.step()
        if step == 0 or step == steps - 1 or (step + 1) % max(1, steps // 10) == 0:
            print(
                f"[muse-glimmer-train] step={step + 1}/{steps} loss={step_loss:.5f} max_batch={max_batch_loss:.5f}",
                flush=True,
            )
        if step + 1 >= 80 and max_batch_loss < 0.0003:
            print(
                f"[muse-glimmer-train] early_stop step={step + 1}/{steps} loss={step_loss:.5f} max_batch={max_batch_loss:.5f}",
                flush=True,
            )
            break

    model.eval()
    checked = 0
    passed = 0
    with torch.no_grad():
        for prompt, want in pairs[: min(len(pairs), 12)]:
            want_full = f" to=user<|message|>{want}<|eot|>"
            want_ids = tok.encode_text(want_full)
            if len(want_ids) > 48:
                continue
            checked += 1
            p_ids = tok.encode_text(f"<|start|>user<|message|>{prompt}<|eot|><|start|>assistant")
            cur = list(p_ids)
            for _ in range(len(want_ids) + 4):
                nxt = int(model(torch.tensor([cur], device=device, dtype=torch.long))[0, -1].argmax().item())
                cur.append(nxt)
                if nxt == tok.eot_id:
                    break
            got = _decode_ids(tok, cur[len(p_ids) :])
            if got == want_full:
                passed += 1
        print(f"[muse-glimmer-train] greedy_self_check={passed}/{checked}", flush=True)

    weights: dict[str, np.ndarray] = {
        "token_embd.weight": model.tok_embd.weight.detach().cpu().float().numpy(),
        "output_norm.weight": model.output_norm.detach().cpu().float().numpy(),
        "output.weight": model.output.weight.detach().cpu().float().numpy(),
    }
    for idx, blk in enumerate(model.layers):
        p = f"blk.{idx}."
        wq_np = _unpermute_rope_np(blk.wq.weight.detach().cpu().float().numpy(), spec.n_head)
        wk_np = _unpermute_rope_np(blk.wk.weight.detach().cpu().float().numpy(), spec.n_kv)
        weights[p + "attn_norm.weight"] = blk.attn_norm.detach().cpu().float().numpy()
        weights[p + "post_attention_norm.weight"] = blk.post_attn_norm.detach().cpu().float().numpy()
        weights[p + "ffn_norm.weight"] = blk.ffn_norm.detach().cpu().float().numpy()
        weights[p + "post_ffw_norm.weight"] = blk.post_ffw_norm.detach().cpu().float().numpy()
        weights[p + "attn_q_norm.weight"] = blk.get_buffer("q_norm").detach().cpu().float().numpy()
        weights[p + "attn_k_norm.weight"] = blk.get_buffer("k_norm").detach().cpu().float().numpy()
        weights[p + "attn_q.weight"] = wq_np
        weights[p + "attn_k.weight"] = wk_np
        weights[p + "attn_v.weight"] = blk.wv.weight.detach().cpu().float().numpy()
        weights[p + "attn_gate.weight"] = blk.wgate.weight.detach().cpu().float().numpy()
        weights[p + "attn_output.weight"] = blk.wo.weight.detach().cpu().float().numpy()
        weights[p + "ffn_gate.weight"] = blk.wffn_gate.weight.detach().cpu().float().numpy()
        weights[p + "ffn_up.weight"] = blk.wffn_up.weight.detach().cpu().float().numpy()
        weights[p + "ffn_down.weight"] = blk.wffn_down.weight.detach().cpu().float().numpy()
    return weights
