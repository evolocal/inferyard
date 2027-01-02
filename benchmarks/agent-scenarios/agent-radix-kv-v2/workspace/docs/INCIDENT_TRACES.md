# Production Cluster Incident Traces

Cluster: `inferyard-kv-prod-us-west` | Runtime: `radix-kv-scheduler`

The four incident summaries below capture real assertion failures and telemetry anomalies recorded prior to rollback. Each trace includes only observed symptoms and violated invariant IDs from `docs/INVARIANTS.md`.

---

## INC-401: Silent Cross-Tenant Output Divergence on Shared System Prompts

- **Severity**: P0 (Data Integrity)
- **Violated Invariants**: `INV-P4`, `INV-R1`, `INV-R3`, `INV-S2`
- **Observed Symptoms**:
  - Two tenants (`tenant-alpha`, `tenant-beta`) submitted requests sharing an 8-token system prompt (`pageSize = 4`) whose length was an exact multiple of `pageSize`.
  - Both requests completed with `status: "completed"`, but `tenant-alpha`'s `outputTokens` diverged from the deterministic single-tenant baseline starting at decode index 1.
  - Post-incident page dump showed cached page `#0` holding 5+ tokens (exceeding `pageSize = 4`) with tokens from both tenants interleaved inside the same physical page array.
  - In a secondary trace where two concurrent branches converged onto an identical 4-token block, `cachedPageCount()` reported duplicate overwrite behavior: the earlier node's physical page disappeared from the trie while `allocatedPages` remained elevated and the active sibling's `pinCount` vanished.

```text
[tick=004] SUBMIT req=alpha tenant=tenant-alpha promptLen=8 maxNew=4
[tick=004] SUBMIT req=beta  tenant=tenant-beta  promptLen=8 maxNew=4
[tick=005] WARN   kv.audit: pageId=1 len=6 exceeds pageSize=4 (pinned=1)
[tick=008] ERROR  oracle.parity: req=alpha output=[14921,38201,10442,29911] != expected=[14921,22108,45019,17830]
[tick=008] ERROR  pool.leak: idle allocatedPages=5 cachedPages=2 freePages=3 totalPages=8
```

---

## INC-402: Mid-Decode Page-Boundary OOM Crash & Collateral Preemption

- **Severity**: P0 (Availability)
- **Violated Invariants**: `INV-S1`, `INV-S4`, `INV-S5`
- **Observed Symptoms**:
  - On a 4-page pool (`pageSize = 4`), two active requests (`req-hi` priority 10, `req-lo` priority 1) occupied all 4 physical pages. When `req-hi` crossed a `pageSize` boundary on step 2 with `freePages === 0`, the scheduler threw an unhandled OOM error instead of reclaiming pages from `req-lo`.
  - In a second run where `req-lo` crossed a `pageSize` boundary while `req-hi` was still mid-page, `req-lo` deadlocked instead of preempting itself to unblock `req-hi`.
  - Separately, an oversized request requiring 7 peak pages on a 4-page pool was accepted into `"waiting"`, stalled the queue, or evicted/preempted active traffic instead of failing immediately on `submit()` with `reason: "oom_exceeds_pool"`.

```text
[tick=002] STEP   running=[req-hi(p=10), req-lo(p=1)] freePages=0 cachedPages=2
[tick=002] FATAL  decode.oom: req=req-hi failed to allocate tail page (freePages=0)
---
[tick=009] SUBMIT req=oversized promptLen=16 maxNew=12 peakPages=7 totalPages=4
[tick=009] ERROR  submit.accepted: expected reason="oom_exceeds_pool", got accepted=true
```

---

## INC-403: Cascading Page Leaks, Zombie Pins & Active Ancestor Eviction

- **Severity**: P1 (Resource Exhaustion / Corruption)
- **Violated Invariants**: `INV-P1`, `INV-P2`, `INV-P3`, `INV-R2`, `INV-R4`, `INV-S6`
- **Observed Symptoms**:
  - After a single short request completed (`promptLen = 2, maxNew = 1, pageSize = 4`), `allocatedPages` remained `1` with `cachedPages = 0`, permanently leaking the partial tail page.
  - Under 3-level shared prefix traffic (`A -> B -> C`), an active request pinned only leaf `C`. Memory pressure triggered eviction, which selected ancestor `A` or evicted in insertion order rather than global LRU `(lastAccessTick, pageId)`, and failed to cascade up to newly childless unpinned parents when multiple pages were needed.
  - Client disconnect (`abort(reqId)`) on a running request left its private tail page allocated and its radix path pinned (`pinnedPages > 0` after idle). Repeating `abort(reqId)` on the same request incremented `abortedCount` multiple times.
  - Re-allocating a previously released page occasionally returned stale tokens from the prior request.

```text
[tick=012] COMPLETE req=short-1 status=completed
[tick=012] ERROR    pool.quiescent: running=0 allocatedPages=1 cachedPages=0 pinnedPages=0
---
[tick=024] EVICT    needed=3 evicted=1 freePages=1 (2 unpinned parent nodes stranded in trie)
[tick=025] ERROR    trie.ancestor: child pageId=4 pinCount=1 but parent pageId=2 pinCount=0
---
[tick=031] ABORT    req=stream-7 (running) -> abortedCount=1 pinnedPages=2 (leaked!)
[tick=032] ABORT    req=stream-7 (repeat)  -> abortedCount=2 (non-idempotent!)
```

---

## INC-404: Low-Priority Starvation & Preempt/Resume Progress Loss

- **Severity**: P1 (Fairness / Correctness)
- **Violated Invariants**: `INV-S3`, `INV-S4`, `INV-S5`
- **Observed Symptoms**:
  - Under steady VIP arrivals (`priority = 10` every 2 ticks, `starvationTicks = 5`), a background request (`priority = 0`, enqueued at tick 0) waited over 20 ticks without ever being promoted or admitted.
  - When a lower-priority running request was preempted after generating 3 tokens, resuming it either restarted from `generatedCount = 0` (losing partial work or duplicating tokens), dropped its previously generated tokens from `savedTokens`, or re-admitted and immediately re-preempted it on the same tick.

```text
[tick=000] SUBMIT  req=bg-0 priority=0 promptLen=6 maxNew=4
[tick=016] WARN    scheduler.starve: req=bg-0 status=waiting waitTicks=16 >= starvationTicks=5
---
[tick=003] PREEMPT req=job-2 generatedCount=3 savedTokensLen=undefined
[tick=007] ERROR   oracle.parity: req=job-2 outputLen=7 != maxNewTokens=5
```
