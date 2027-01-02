"use strict";

const assert = require("assert");
const { PhysicalPagePool } = require("./src/page_pool");
const { RadixPrefixCache } = require("./src/radix_cache");

const pool = new PhysicalPagePool({ totalPages: 8, pageSize: 4 });
const cache = new RadixPrefixCache({ pagePool: pool, pageSize: 4 });

function allocBlock(tokens, tick) {
  const pid = pool.allocate(tick);
  assert.notStrictEqual(pid, null, "expected free page");
  const page = pool.getPage(pid);
  for (const t of tokens) page.tokens.push(t);
  return pid;
}

// Build 3-level Branch 1: A(1,2,3,4) -> B(5,6,7,8) -> C(9,10,11,12) at ticks 1, 2, 3
const pA = allocBlock([1, 2, 3, 4], 1);
const nA = cache.insertFullPage(cache.root, pA, 1).node;
const pB = allocBlock([5, 6, 7, 8], 2);
const nB = cache.insertFullPage(nA, pB, 2).node;
const pC = allocBlock([9, 10, 11, 12], 3);
const nC = cache.insertFullPage(nB, pC, 3).node;
cache.unpinPath(nC); // all 3 unpinned

// Build 2-level Branch 2 under A: A -> D(13,14,15,16) at tick 10
const matchA = cache.matchPrefix([1, 2, 3, 4], 10);
assert.strictEqual(matchA.deepestNode, nA);
const pD = allocBlock([13, 14, 15, 16], 10);
const nD = cache.insertFullPage(nA, pD, 10).node;
// Keep Branch 2 (A -> D) pinned! Verify ancestor A is pinned!
assert.strictEqual(nD.pinCount, 1);
assert.strictEqual(nA.pinCount, 1, "ancestor A must be pinned when matching prefix for D");
assert.strictEqual(pool.getPage(pA).pinned, 1);

// Build Branch 3 with two sibling leaves at the SAME tick 5 to test deterministic pageId tie-break
const pE = allocBlock([21, 22, 23, 24], 4);
const nE = cache.insertFullPage(cache.root, pE, 4).node;
const pF = allocBlock([25, 26, 27, 28], 5);
const nF = cache.insertFullPage(nE, pF, 5).node;
cache.unpinPath(nF);

const matchE = cache.matchPrefix([21, 22, 23, 24], 5);
const pG = allocBlock([29, 30, 31, 32], 5);
const nG = cache.insertFullPage(matchE.deepestNode, pG, 5).node;
cache.unpinPath(nG);

// At this point:
// Leaves: C(tick=3, unpinned), D(tick=10, pinned!), F(tick=5, unpinned, smaller pageId), G(tick=5, unpinned, larger pageId)
// Non-leaves: A(pin=1), B(pin=0, has child C), E(pin=0, has children F, G)
assert.strictEqual(cache.cachedPageCount(), 7);
assert.strictEqual(pool.stats().freePages, 1);

// Eviction #1 must pick C (smallest lastAccessTick = 3)
assert.strictEqual(cache.evictOne(20), true);
assert.strictEqual(cache.hasPage(pC), false, "oldest leaf C (tick=3) must be evicted first");
assert.strictEqual(cache.hasPage(pB), true, "B was not a leaf until C was evicted");

// Eviction #2: B is now an unpinned leaf with lastAccessTick = 3! (C touched B at tick 3)
// So cascading parent eviction must pick B (tick=3) BEFORE F (tick=5) and G (tick=5)!
assert.strictEqual(cache.evictOne(20), true);
assert.strictEqual(cache.hasPage(pB), false, "cascading parent eviction must evict newly-leaf B (tick=3) before tick=5 leaves");

// Eviction #3: F and G both have lastAccessTick = 5; tie-break by smallest pageId
const smallerFG = Math.min(pF, pG);
const largerFG = Math.max(pF, pG);
assert.notStrictEqual(pF, pG);
assert.strictEqual(cache.evictOne(20), true);
assert.strictEqual(cache.hasPage(smallerFG), false, "LRU tie-break must evict smaller pageId first");
assert.strictEqual(cache.hasPage(largerFG), true);

// Now call evictUntilFree(totalPages = 8) while A -> D is STILL pinned!
// Must evict the remaining tick=5 leaf, then cascade to E, and MUST STOP without evicting pinned D or active ancestor A!
const evicted = cache.evictUntilFree(8, 25);
assert.strictEqual(evicted, 2, "must evict remaining tick=5 leaf and cascade to E, stopping before pinned A -> D");
assert.strictEqual(cache.hasPage(largerFG), false);
assert.strictEqual(cache.hasPage(pE), false, "E must be evicted via cascading parent eviction after F and G are gone");
assert.strictEqual(cache.hasPage(pD), true, "pinned leaf D must never be evicted");
assert.strictEqual(cache.hasPage(pA), true, "pinned ancestor A must never be evicted");
assert.strictEqual(cache.evictOne(25), false, "no unpinned leaves remain");

// Re-match A -> D and verify ancestor pinning via matchPrefix pins BOTH A and D
const m2 = cache.matchPrefix([1, 2, 3, 4, 13, 14, 15, 16], 30);
assert.deepStrictEqual(m2.matchedPages, [pA, pD]);
assert.strictEqual(nA.pinCount, 2, "matchPrefix must pin ancestor A");
assert.strictEqual(nD.pinCount, 2, "matchPrefix must pin deepest node D");

// Unpin both holders, then evictUntilFree(8) must cascade D -> A and free all 8 pages!
cache.unpinPath(nD);
cache.unpinPath(m2.deepestNode);
assert.strictEqual(nA.pinCount, 0);
assert.strictEqual(nD.pinCount, 0);
const finalEvicted = cache.evictUntilFree(8, 35);
assert.strictEqual(finalEvicted, 2);
assert.strictEqual(cache.cachedPageCount(), 0);
assert.strictEqual(pool.stats().freePages, 8);
assert.strictEqual(pool.stats().pinnedPages, 0);
