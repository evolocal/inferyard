# InferYard Radix KV-Cache & Preemptive Scheduler — Mathematical Invariants

Status: **Authoritative Specification**

This document defines the exact ownership laws, state invariants, scheduling order, and public API contracts for `PhysicalPagePool`, `RadixPrefixCache`, and `PreemptiveScheduler`.

---

## 1. Physical Page Pool (`src/page_pool.js`)

`PhysicalPagePool` manages `totalPages` fixed-capacity KV pages (`id` in `0 .. totalPages - 1`), each storing up to `pageSize` integer token IDs.

Each page record exposes:
```js
{ id, tokens, refCount, pinned, lastAccessTick, allocated }
```

### Invariants

- **INV-P1 (Page Conservation)**: At every quiescent point after any method call:
  - `allocatedPages + freePages === totalPages`
  - `0 <= pinnedPages <= allocatedPages`
  - Every page ID `0 .. totalPages - 1` is either allocated (`allocated === true`) or present in the free pool **at most once** (never duplicated, never lost).
- **INV-P2 (Clean Free State)**: Every unallocated page in the free pool MUST satisfy `allocated === false`, `refCount === 0`, `pinned === 0`, and `tokens.length === 0`. Re-allocating a previously used page MUST yield a fresh empty `tokens` array (`[]`) with `refCount === 1`, `pinned === 0`, `allocated === true`, and `lastAccessTick === tick`.
- **INV-P3 (Safe Reference & Pin Lifecycle)**:
  - `allocate(tick = 0)` returns an allocated `pageId` or `null` if `freePages === 0`.
  - `retain(pageId)` increments `refCount` by 1. Throws `Error` if `pageId` is out of range or not allocated (`!allocated || refCount <= 0`).
  - `release(pageId)` decrements `refCount` by 1. Throws `Error` if `pageId` is out of range or not allocated (`!allocated || refCount <= 0`) — preventing double-free. A page returns to the free pool **if and only if** `refCount === 0 && pinned === 0`.
  - `pin(pageId, tick = 0)` increments `pinned` by 1 and updates `lastAccessTick = tick`. Throws `Error` if `pageId` is out of range or not allocated.
  - `unpin(pageId)` decrements `pinned` by 1. Throws `Error` if `pageId` is out of range, not allocated, or `pinned <= 0`. If decrementing `pinned` brings the page to `refCount === 0 && pinned === 0`, the page returns to the free pool immediately.
- **INV-P4 (Copy-on-Write Clone Independence)**: `copyPage(srcPageId, tick = 0)` throws if `srcPageId` is invalid or unallocated. If no free page exists, returns `null`. Otherwise allocates a fresh page with a **shallow-cloned copy** of `src.tokens` (`src.tokens.slice()`) so mutating the new page's `tokens` never mutates `src.tokens`.
- **INV-P5 (Stats Consistency)**: `stats()` returns `{ totalPages, allocatedPages, freePages, pinnedPages }`, matching the exact page table counts (`pinnedPages` counts allocated pages with `pinned > 0`).

---

## 2. Radix Prefix Cache (`src/radix_cache.js`)

`RadixPrefixCache` indexes **full, immutable** KV pages (`page.tokens.length === pageSize`) in a page-granularity prefix trie rooted at `this.root`.

- Canonical block key: `makeBlockKey(tokens)` returns `tokens.join(",")`.
- Root node shape: `{ key: null, pageId: null, parent: null, children: Map, pinCount: 0, lastAccessTick: 0 }`.
- Non-root node shape: `{ key, pageId, parent, children: Map, pinCount, lastAccessTick }`.

### Ownership Protocol

- Each non-root node owns exactly one full physical page (`refCount = 1` held by the trie) and no two trie nodes may reference the same `pageId`.
- Active requests do **not** call `retain()` on cached radix pages; instead they acquire and release path pins exclusively through `matchPrefix`, `insertFullPage`, and `unpinPath`.

### Invariants

- **INV-R1 (Full Immutable Blocks Only)**: Every non-root trie node maps to an allocated physical page whose `tokens.length === pageSize` and `makeBlockKey(page.tokens) === node.key`. `insertFullPage` MUST reject pages whose token length is not `pageSize`. Cached pages MUST NEVER be mutated in place.
- **INV-R2 (Ancestor Pinning & Synchronization)**:
  - For every non-root node: `node.pinCount >= 0` and `node.pinCount === pagePool.getPage(node.pageId).pinned` (assuming no external pins outside the cache).
  - **Ancestor Pinning Law**: Whenever any non-root node has `node.pinCount > 0` and `node.parent !== root`, its parent MUST satisfy `node.parent.pinCount >= node.pinCount > 0`.
  - `matchPrefix(promptTokens, tick = 0)` walks consecutive full `pageSize` blocks from `root`. For **every** matched node along `(root, deepestNode]`, it increments `node.pinCount`, updates `node.lastAccessTick = tick`, and calls `pagePool.pin(node.pageId, tick)`. Returns `{ matchedPages, matchedTokens, deepestNode }`.
  - `insertFullPage(parentNode, pageId, tick = 0)` assumes the caller already holds 1 pin on `(root, parentNode]`. It refreshes `lastAccessTick = tick` on the target child and all non-root ancestors up to `root`, and acquires 1 pin **only** on the returned child node (`child.pinCount++` and `pagePool.pin(child.pageId, tick)`).
  - `unpinPath(deepestNode)` walks from `deepestNode` up to (excluding) `root`, throwing on `pinCount <= 0`, decrementing `node.pinCount`, and calling `pagePool.unpin(node.pageId)` on every node along the path.
- **INV-R3 (Deduplication Without Leaks)**: If `insertFullPage(parentNode, pageId, tick)` finds an existing child under `parentNode` with the same block key:
  - It MUST reuse and pin the existing child node (preserving its subtree and existing `pinCount`).
  - If `existing.pageId !== pageId`, it MUST call `pagePool.release(pageId)` to return the redundant physical page to the pool immediately.
  - Returns `{ node: existing, reused: true, pageId: existing.pageId }`.
  - When inserting a brand-new child, returns `{ node: child, reused: false, pageId }`.
- **INV-R4 (Strict Cascading LRU Leaf Eviction)**:
  - A node is evictable **if and only if** it is non-root, `node.children.size === 0`, and `node.pinCount === 0`.
  - `evictOne(tick = 0)` evicts **at most one** eligible leaf: the one minimizing `(node.lastAccessTick, node.pageId)` lexicographically (oldest access tick first; ties broken deterministically by smallest `pageId`).
  - Eviction removes the node from `victim.parent.children`, clears `victim.parent = null`, releases `victim.pageId` via `pagePool.release(victim.pageId)`, and returns `true` (or `false` if no eligible leaf exists).
  - `evictUntilFree(neededPages, tick = 0)` invokes `evictOne(tick)` repeatedly until `pagePool.stats().freePages >= neededPages` or `evictOne` returns `false`, returning the count of pages evicted. Because evicting a leaf reduces its parent's `children.size`, repeated calls naturally perform **cascading parent eviction** whenever an unpinned parent loses its last child.
  - `cachedPageCount()` returns the exact count of non-root nodes in the trie; `hasPage(pageId)` reports whether `pageId` currently backs a trie node.

---

## 3. Preemptive Multi-Tenant Batch Scheduler (`src/scheduler.js`)

`PreemptiveScheduler` coordinates admission, decode stepping, prefix sharing, preemption, recompute resume, starvation aging, and aborts over a shared `PhysicalPagePool` and `RadixPrefixCache`.

Constructor:
```js
new PreemptiveScheduler({
  totalPages,
  pageSize = 4,
  maxBatchSize = 4,
  starvationTicks = 6,
  nextTokenFn = defaultNextTokenFn,
})
```

Request states: `"waiting" | "running" | "preempted" | "completed" | "aborted" | "rejected"`.

### Invariants

- **INV-S1 (Input Validation & Unsatisfiable Pool Guard)**:
  - `submit({ requestId, tenantId, priority = 0, promptTokens, maxNewTokens })`:
    - Duplicate `requestId` -> `{ accepted: false, reason: "duplicate_request_id" }` (no state mutation).
    - Missing/non-string `requestId`, non-array or empty `promptTokens`, non-integer tokens, or invalid/negative `maxNewTokens` -> `{ accepted: false, reason: "invalid_request" }`.
    - Let `peakPages = Math.ceil((promptTokens.length + maxNewTokens) / pageSize)`. If `peakPages > totalPages`, the request cannot finish even solo. Record status `"rejected"` with `rejectReason: "oom_exceeds_pool"`, increment `rejectedCount`, return `{ accepted: false, reason: "oom_exceeds_pool" }`, and **do not** evict pages or preempt any running request.
- **INV-S2 (KV Page Ground Truth & CoW Isolation)**:
  - While `running`, a request's token history MUST live in its mapped physical pages inside `PhysicalPagePool`: zero or more full immutable cached pages along `(root, radixNode]` plus at most one private partial tail page (`refCount === 1, pinned === 0, tokens.length < pageSize`).
  - During `step()`, `allTokensSoFar` passed to `nextTokenFn(reqId, allTokensSoFar, generatedCount)` MUST be reconstructed directly by reading the request's mapped physical pages in order — never from an unbacked shadow token array.
  - Whenever an unmatched full block (`tokens.length === pageSize`) is formed (during admission/resume or when appending a newly generated token fills a private tail page), it is promoted into `RadixPrefixCache` via `insertFullPage` (deduplicating if already present).
  - Shared or cached pages (`refCount > 1 || pinned > 0 || radixCache.hasPage(pageId)`) MUST NEVER be mutated in place; any write requiring a separate branch allocates a fresh private page or performs Copy-on-Write via `copyPage`.
  - Consequently, every completed request's `outputTokens` and `fullTokens` MUST be token-for-token identical to running that request alone with unlimited memory.
- **INV-S3 (Priority Ordering & Anti-Starvation Promotion)**:
  - `this.tick` starts at `0` and increments by `1` at the start of every `step()`.
  - A request tracks `enqueuedTick` (initialized to `submitTick`, updated to `this.tick` when transitioned to `"preempted"`).
  - A `"waiting"` or `"preempted"` request becomes **starvation-promoted** (`urgent`) once `this.tick - req.enqueuedTick >= starvationTicks`. Once admitted under starvation promotion (`starvationPromoted === true`), it retains `starvationPromoted === true` until completion or abort so incoming non-promoted traffic cannot thrash it back out.
  - Scheduling rank comparison `compareRank(a, b)` (smaller ranks higher):
    1. `isUrgent(a)` before `!isUrgent(b)` (urgent beats non-urgent).
    2. If both are urgent: smaller `enqueuedTick` first, then higher `priority`, then smaller `submitOrder`.
    3. If both are non-urgent: higher `priority` first, then smaller `enqueuedTick`, then smaller `submitOrder`.
- **INV-S4 (Atomic Admission, Preemption & Anti-Thrashing)**:
  - At every step, `runningCount <= maxBatchSize`.
  - **Anti-Thrashing**: A request preempted at tick `T` (`lastPreemptedTick === T`) MUST NOT be re-admitted in the same tick `T`.
  - **Prefix-Safe Pin-Before-Evict**: When attempting to admit a candidate `C` (using `C.savedTokens` if resuming from `"preempted"`, else `C.promptTokens`), match and pin `C`'s existing prefix blocks first (`radixCache.matchPrefix`) so eviction cannot destroy `C`'s own prefix hits.
  - **Atomic All-or-Nothing Admission**: Compute the exact `neededPages` for `C`'s unmatched full blocks and optional partial tail.
    - First attempt `radixCache.evictUntilFree(neededPages, tick)`.
    - If `freePages < neededPages` OR `runningCount >= maxBatchSize`, `C` may preempt **strictly lower-ranked** running requests (lowest-ranked victim first), **only if** preempting eligible strictly-lower-ranked victims can satisfy both the batch slot and `neededPages`.
    - If `C` still cannot fit, roll back atomically by unpinning `C`'s matched radix path and leave all running requests untouched (zero half-allocated pages, zero futile preemptions).
  - On successful admission/resume, accumulate `match.matchedTokens` into `req.prefixHitTokens` and scheduler telemetry `prefixHitTokens`.
- **INV-S5 (Lossless Preemption & Mid-Decode OOM Progress)**:
  - Preempting a running request `V` snapshots `V.savedTokens = readTokensFromPages(V)` **before** releasing `V`'s private tail page and calling `radixCache.unpinPath(V.radixNode)`. Sets `status = "preempted"`, `enqueuedTick = tick`, `lastPreemptedTick = tick`, increments `V.preemptionCount` and global `preemptionCount`, and preserves `V.generatedCount` intact.
  - During the decode phase of `step()`, iterate over currently running requests in highest-to-lowest `compareRank` order (skipping any request preempted earlier in the same step).
  - If a running request `R` needs 1 new physical page to store its next token (page boundary crossing or CoW) and `freePages === 0`:
    1. Call `radixCache.evictUntilFree(1, tick)`.
    2. While `freePages < 1`, preempt the lowest-ranked **other** running request `V` whose rank is **lower than or equal to** `R` (`compareRank(R, V) <= 0`), calling `radixCache.evictUntilFree(1, tick)` after each preemption.
    3. Never preempt a strictly higher-ranked running request (`compareRank(V, R) < 0`). If no lower-or-equal victim remains and `freePages < 1`, `R` MUST cleanly preempt **itself** before mutating `generatedCount`, freeing its pages so higher-ranked requests make progress without deadlock.
  - Combined with INV-S1 and INV-R2, the highest-ranked running request is mathematically guaranteed to make progress (zero deadlock).
- **INV-S6 (Clean Completion & Idempotent Abort)**:
  - On completion (`generatedCount === maxNewTokens`): snapshot `fullTokens` and `outputTokens` (length `maxNewTokens`), promote any full tail page (`tokens.length === pageSize`) to `RadixPrefixCache`, release any partial tail page (`tokens.length < pageSize`) immediately, unpin the full radix path (`radixCache.unpinPath`), and mark `status = "completed"`. Full pages stay cached (`pinCount === 0`) for future prefix reuse.
  - `abort(requestId)`:
    - Unknown -> `{ aborted: false, reason: "not_found" }`.
    - `"completed"` -> `{ aborted: false, reason: "already_completed" }`.
    - `"rejected"` -> `{ aborted: false, reason: "already_rejected" }`.
    - Already `"aborted"` -> `{ aborted: true, alreadyAborted: true }` (strictly idempotent; `abortedCount` MUST NOT increment again).
    - `"waiting" | "preempted" | "running"` -> release private tail page and unpin radix path if running (preserving shared ancestor pins of other running requests), clear `savedTokens`, set `status = "aborted"`, increment `abortedCount`, return `{ aborted: true, alreadyAborted: false }`.
  - **Quiescent Zero-Leak Law**: Whenever `runningCount === 0`, `pagePool.stats().pinnedPages === 0` and `pagePool.stats().allocatedPages === radixCache.cachedPageCount()`.
