"use strict";

const assert = require("assert");
const { PhysicalPagePool } = require("./src/page_pool");
const { RadixPrefixCache } = require("./src/radix_cache");
const { PreemptiveScheduler } = require("./src/scheduler");

// 1. Direct insertFullPage deduplication releases redundant physical page and preserves pinCount
const pool = new PhysicalPagePool({ totalPages: 6, pageSize: 4 });
const cache = new RadixPrefixCache({ pagePool: pool, pageSize: 4 });

const a = pool.allocate(1);
pool.getPage(a).tokens.push(1, 2, 3, 4);
const ins1 = cache.insertFullPage(cache.root, a, 1);
assert.strictEqual(ins1.reused, false);
assert.strictEqual(ins1.pageId, a);
assert.strictEqual(ins1.node.pinCount, 1);

const b = pool.allocate(2);
pool.getPage(b).tokens.push(1, 2, 3, 4);
const ins2 = cache.insertFullPage(cache.root, b, 2);
assert.strictEqual(ins2.reused, true, "identical block must deduplicate");
assert.strictEqual(ins2.pageId, a, "dedup must reuse original pageId");
assert.strictEqual(ins2.node, ins1.node);
assert.strictEqual(ins2.node.pinCount, 2, "dedup must increment existing node pinCount");
assert.strictEqual(pool.getPage(b).allocated, false, "redundant duplicate page must be released immediately");
assert.strictEqual(cache.cachedPageCount(), 1);
assert.strictEqual(pool.stats().allocatedPages, 1);

// Partial page insertion must be rejected
const partial = pool.allocate(3);
pool.getPage(partial).tokens.push(5, 6);
assert.throws(() => cache.insertFullPage(ins1.node, partial, 3), "insertFullPage must reject partial pages");
pool.release(partial);

cache.unpinPath(ins1.node);
cache.unpinPath(ins2.node);
assert.strictEqual(ins1.node.pinCount, 0);
assert.strictEqual(pool.stats().pinnedPages, 0);

// 2. Same-batch AND sequential prefix sharing inside PreemptiveScheduler
const sched = new PreemptiveScheduler({ totalPages: 8, pageSize: 4, maxBatchSize: 4 });
const sysPrompt = [100, 101, 102, 103, 104, 105, 106, 107]; // 2 full pages

// Two concurrent requests submitted in the same batch sharing 2 full pages
sched.submit({ requestId: "batch-1", tenantId: "t1", promptTokens: sysPrompt.concat([1]), maxNewTokens: 2 });
sched.submit({ requestId: "batch-2", tenantId: "t2", promptTokens: sysPrompt.concat([2]), maxNewTokens: 2 });
sched.step();

// Without sharing, 2 requests * 3 pages = 6 pages. With same-batch sharing, only 2 shared + 2 tails = 4 pages!
const midStats = sched.getStats();
assert.strictEqual(midStats.runningCount, 2);
assert.strictEqual(midStats.cachedPages, 2, "shared 2-page prefix must be deduplicated in radix cache");
assert.strictEqual(midStats.allocatedPages, 4, "concurrent shared prefix must use only 4 pages total");
assert.strictEqual(sched.getRequest("batch-2").prefixHitTokens, 8, "second same-batch request should hit 8 tokens");

sched.runUntilIdle(20);

// Third sequential request hits the same 2-page cached prefix
sched.submit({ requestId: "seq-3", tenantId: "t3", promptTokens: sysPrompt.concat([3]), maxNewTokens: 2 });
sched.runUntilIdle(20);
assert.strictEqual(sched.getRequest("seq-3").prefixHitTokens, 8);
assert.strictEqual(sched.getStats().prefixHitTokens, 16);
assert.strictEqual(sched.getStats().pinnedPages, 0);
assert.strictEqual(sched.getStats().allocatedPages, sched.getStats().cachedPages);
