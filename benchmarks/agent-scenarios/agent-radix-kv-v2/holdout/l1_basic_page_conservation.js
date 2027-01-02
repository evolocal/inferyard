"use strict";

const assert = require("assert");
const { PhysicalPagePool } = require("./src/page_pool");
const { PreemptiveScheduler } = require("./src/scheduler");

// 1. Direct PhysicalPagePool conservation, double-free guard, pin-holds-allocation, token reset, copyPage independence
const pool = new PhysicalPagePool({ totalPages: 3, pageSize: 4 });
assert.deepStrictEqual(pool.stats(), { totalPages: 3, allocatedPages: 0, freePages: 3, pinnedPages: 0 });

const p0 = pool.allocate(1);
assert.strictEqual(typeof p0, "number");
pool.getPage(p0).tokens.push(11, 12, 13);

// copyPage must clone tokens, not alias array
const p1 = pool.copyPage(p0, 2);
assert.notStrictEqual(p1, null);
assert.notStrictEqual(p1, p0);
pool.getPage(p1).tokens.push(99);
assert.deepStrictEqual(pool.getPage(p0).tokens, [11, 12, 13], "copyPage must deep-clone tokens array");
assert.deepStrictEqual(pool.getPage(p1).tokens, [11, 12, 13, 99]);

// retain/release/pin/unpin lifecycle: release does NOT free while pinned > 0
pool.retain(p0);
assert.strictEqual(pool.getPage(p0).refCount, 2);
pool.pin(p0, 3);
assert.strictEqual(pool.getPage(p0).pinned, 1);
pool.release(p0);
assert.strictEqual(pool.getPage(p0).allocated, true);
pool.release(p0);
assert.strictEqual(pool.getPage(p0).refCount, 0);
assert.strictEqual(pool.getPage(p0).allocated, true, "page with pinned > 0 must remain allocated until unpinned");
assert.strictEqual(pool.stats().allocatedPages, 2);

// unpinning when refCount === 0 returns page cleanly to free pool with empty tokens
pool.unpin(p0);
assert.strictEqual(pool.getPage(p0).allocated, false);
assert.strictEqual(pool.getPage(p0).tokens.length, 0, "freed page must clear tokens");
assert.throws(() => pool.release(p0), "double release must throw");
assert.throws(() => pool.unpin(p0), "unpin on unallocated page must throw");

// Re-allocating must yield empty tokens and never hand out duplicate IDs
const p2 = pool.allocate(4);
const p3 = pool.allocate(5);
assert.strictEqual(pool.allocate(6), null, "pool full must return null");
assert.strictEqual(new Set([p1, p2, p3]).size, 3, "allocated page IDs must be distinct");
assert.strictEqual(pool.getPage(p2).tokens.length, 0, "re-allocated page must start with empty tokens");
assert.strictEqual(pool.getPage(p3).tokens.length, 0, "re-allocated page must start with empty tokens");
assert.deepStrictEqual(pool.stats(), { totalPages: 3, allocatedPages: 3, freePages: 0, pinnedPages: 0 });

// 2. End-to-end scheduler single-request page conservation
const sched = new PreemptiveScheduler({ totalPages: 6, pageSize: 4 });
sched.submit({ requestId: "short", tenantId: "t1", promptTokens: [1, 2], maxNewTokens: 1 });
assert.strictEqual(sched.runUntilIdle(10).idle, true);
let st = sched.getStats();
assert.strictEqual(st.allocatedPages + st.freePages, 6);
assert.strictEqual(st.pinnedPages, 0);
assert.strictEqual(st.cachedPages, 0);
assert.strictEqual(st.allocatedPages, 0, "partial tail page must be freed on completion");

sched.submit({ requestId: "full-plus-tail", tenantId: "t1", promptTokens: [10, 11, 12, 13, 14], maxNewTokens: 1 });
assert.strictEqual(sched.runUntilIdle(10).idle, true);
st = sched.getStats();
assert.strictEqual(st.allocatedPages + st.freePages, 6);
assert.strictEqual(st.pinnedPages, 0);
assert.strictEqual(st.cachedPages, 1, "full block should remain cached");
assert.strictEqual(st.allocatedPages, 1, "only the 1 cached full page should remain allocated");
