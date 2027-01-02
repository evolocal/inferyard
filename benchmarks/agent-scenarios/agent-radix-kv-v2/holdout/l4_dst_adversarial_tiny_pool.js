"use strict";

const assert = require("assert");
const { makeBlockKey } = require("./src/radix_cache");
const { PreemptiveScheduler, defaultNextTokenFn } = require("./src/scheduler");

function mulberry32(seed) {
  let a = seed >>> 0;
  return function () {
    a |= 0;
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function soloOracle(reqId, promptTokens, maxNewTokens) {
  const all = promptTokens.slice();
  const out = [];
  for (let i = 0; i < maxNewTokens; i++) {
    const tok = defaultNextTokenFn(reqId, all, i);
    all.push(tok);
    out.push(tok);
  }
  return { outputTokens: out, fullTokens: all };
}

function assertAllInvariants(sched, label) {
  const pool = sched.pagePool;
  const cache = sched.radixCache;
  const stats = sched.getStats();
  const pStats = pool.stats();

  assert.strictEqual(pStats.allocatedPages + pStats.freePages, sched.totalPages, label + ": page conservation");
  assert.ok(pStats.pinnedPages >= 0 && pStats.pinnedPages <= pStats.allocatedPages, label + ": pinned range");
  assert.strictEqual(stats.allocatedPages, pStats.allocatedPages, label + ": stats.allocatedPages");
  assert.strictEqual(stats.freePages, pStats.freePages, label + ": stats.freePages");
  assert.strictEqual(stats.pinnedPages, pStats.pinnedPages, label + ": stats.pinnedPages");

  let scanAlloc = 0;
  let scanPin = 0;
  for (let id = 0; id < pool.totalPages; id++) {
    const p = pool.getPage(id);
    assert.ok(p.tokens.length <= sched.pageSize, label + ": page overflow");
    if (p.allocated) {
      scanAlloc += 1;
      assert.ok(p.refCount > 0 || p.pinned > 0, label + ": orphan allocated page " + id);
      if (p.pinned > 0) scanPin += 1;
    } else {
      assert.strictEqual(p.refCount, 0, label + ": free refCount != 0");
      assert.strictEqual(p.pinned, 0, label + ": free pinned != 0");
      assert.strictEqual(p.tokens.length, 0, label + ": free page tokens not cleared");
    }
  }
  assert.strictEqual(scanAlloc, pStats.allocatedPages, label + ": scan alloc mismatch");
  assert.strictEqual(scanPin, pStats.pinnedPages, label + ": scan pin mismatch");

  const seenPages = new Set();
  let nodes = 0;
  function walk(node, parentExpected) {
    assert.strictEqual(node.parent, parentExpected, label + ": parent pointer");
    if (node !== cache.root) {
      nodes += 1;
      assert.ok(!seenPages.has(node.pageId), label + ": duplicate trie pageId " + node.pageId);
      seenPages.add(node.pageId);
      const page = pool.getPage(node.pageId);
      assert.strictEqual(page.allocated, true, label + ": unallocated trie page");
      assert.strictEqual(page.tokens.length, sched.pageSize, label + ": partial trie page");
      assert.strictEqual(makeBlockKey(page.tokens), node.key, label + ": key drift");
      assert.strictEqual(page.pinned, node.pinCount, label + ": pinCount drift");
      if (node.pinCount > 0 && node.parent !== cache.root) {
        assert.ok(node.parent.pinCount >= node.pinCount, label + ": ancestor pin law violated");
      }
    }
    node.children.forEach((child, k) => {
      assert.strictEqual(child.key, k, label + ": map key drift");
      walk(child, node);
    });
  }
  walk(cache.root, null);
  assert.strictEqual(nodes, cache.cachedPageCount(), label + ": cachedPageCount drift");
  assert.strictEqual(stats.cachedPages, nodes, label + ": stats.cachedPages drift");
  assert.ok(stats.runningCount <= sched.maxBatchSize, label + ": batch overflow");
  assert.ok(stats.allocatedPages >= stats.cachedPages, label + ": allocated < cached");

  if (stats.runningCount === 0) {
    assert.strictEqual(stats.pinnedPages, 0, label + ": quiescent pinnedPages != 0");
    assert.strictEqual(stats.allocatedPages, stats.cachedPages, label + ": quiescent page leak");
  }
}

const rng = mulberry32(0xad733009);
const sched = new PreemptiveScheduler({
  totalPages: 6,
  pageSize: 3,
  maxBatchSize: 3,
  starvationTicks: 5,
});

const nestedPrefixes = [
  [1, 2, 3],
  [1, 2, 3, 4, 5, 6],
  [1, 2, 3, 4, 5, 6, 7, 8, 9],
  [10, 11, 12, 13, 14, 15],
  [20, 21, 22],
];

const submitted = new Map();
const ids = [];
let seq = 0;

{
  const seedPrompt = [1, 2, 3, 4, 5, 6];
  const r = sched.submit({
    requestId: "tiny-long-low",
    tenantId: "batch",
    priority: 0,
    promptTokens: seedPrompt,
    maxNewTokens: 12,
  });
  assert.strictEqual(r.accepted, true);
  submitted.set("tiny-long-low", { requestId: "tiny-long-low", promptTokens: seedPrompt.slice(), maxNewTokens: 12 });
  ids.push("tiny-long-low");
}

for (let stepIdx = 0; stepIdx < 300; stepIdx++) {
  if (stepIdx < 160) {
    const shouldSubmit = stepIdx % 5 === 0 || (stepIdx < 80 && rng() < 0.38);
    if (shouldSubmit) {
      seq += 1;
      const reqId = "tiny-" + seq;
      const tenantId = "t-" + (seq % 4);
      const priority = stepIdx % 5 === 0 ? 10 : [0, 1, 5, 10][Math.floor(rng() * 4)];
      const base = rng() < 0.75 ? nestedPrefixes[Math.floor(rng() * nestedPrefixes.length)].slice() : [30 + (seq % 5), 31, 32];
      const extraLen = Math.floor(rng() * 4);
      const promptTokens = base.slice();
      for (let k = 0; k < extraLen; k++) {
        promptTokens.push(50 + Math.floor(rng() * 12));
      }
      const maxRemaining = 6 * 3 - promptTokens.length;
      const maxNewTokens = Math.min(maxRemaining, 2 + Math.floor(rng() * 8));
      const res = sched.submit({ requestId: reqId, tenantId, priority, promptTokens, maxNewTokens });
      assert.strictEqual(res.accepted, true, "expected valid tiny-pool submit: " + reqId);
      submitted.set(reqId, { requestId: reqId, promptTokens: promptTokens.slice(), maxNewTokens });
      ids.push(reqId);
    }
  }

  if (ids.length > 2 && rng() < 0.1) {
    const idx = 1 + Math.floor(rng() * (ids.length - 1));
    const pick = ids[idx];
    const st = sched.getRequest(pick).status;
    if (st === "preempted" || st === "running" || st === "waiting") {
      assert.strictEqual(sched.abort(pick).aborted, true);
    }
  }

  sched.step();
  assertAllInvariants(sched, "tiny-step=" + stepIdx);
}

let drain = 0;
while (drain < 600) {
  const st = sched.getStats();
  if (st.runningCount === 0 && st.waitingCount === 0 && st.preemptedCount === 0) {
    break;
  }
  sched.step();
  drain += 1;
  assertAllInvariants(sched, "tiny-drain=" + drain);
}

const finalStats = sched.getStats();
assert.strictEqual(finalStats.runningCount, 0, "tiny-pool DST must drain without deadlock/livelock");
assert.strictEqual(finalStats.waitingCount, 0);
assert.strictEqual(finalStats.preemptedCount, 0);
assert.strictEqual(finalStats.pinnedPages, 0);
assert.strictEqual(finalStats.allocatedPages, finalStats.cachedPages);

let maxPreemptionsOnOne = 0;
let completedCount = 0;
let anyPromoted = false;
for (const [reqId, spec] of submitted.entries()) {
  const r = sched.getRequest(reqId);
  if (r.status === "completed") {
    const expected = soloOracle(reqId, spec.promptTokens, spec.maxNewTokens);
    assert.deepStrictEqual(r.outputTokens, expected.outputTokens, "tiny-pool token parity failed for " + reqId);
    assert.deepStrictEqual(r.fullTokens, expected.fullTokens, "tiny-pool fullTokens parity failed for " + reqId);
    if (r.preemptionCount > maxPreemptionsOnOne) maxPreemptionsOnOne = r.preemptionCount;
    if (r.starvationPromoted) anyPromoted = true;
    completedCount += 1;
  } else if (r.status !== "aborted") {
    assert.fail("non-terminal status after drain for " + reqId + ": " + r.status);
  }
}

assert.strictEqual(sched.getRequest("tiny-long-low").status, "completed", "tiny-long-low must complete without starvation");
assert.ok(completedCount >= 30, "expected >= 30 completions in 300-step tiny-pool DST, got " + completedCount);
assert.ok(maxPreemptionsOnOne >= 2, "expected at least one request surviving >= 2 preempt/resume cycles, got " + maxPreemptionsOnOne);
assert.ok(anyPromoted, "expected starvation promotion to activate under tiny-pool pressure");
assert.ok(finalStats.prefixHitTokens > 0, "expected radix prefix hits under tiny-pool pressure");

const evictedAll = sched.radixCache.evictUntilFree(sched.totalPages, 99999);
assert.strictEqual(evictedAll, finalStats.cachedPages, "cascading eviction must evict every remaining unpinned node");
assert.strictEqual(sched.radixCache.cachedPageCount(), 0);
assert.strictEqual(sched.pagePool.stats().freePages, sched.totalPages);
assert.strictEqual(sched.pagePool.stats().allocatedPages, 0);
assert.strictEqual(sched.pagePool.stats().pinnedPages, 0);
assertAllInvariants(sched, "post-full-evict");

// R4 DST Subsequence: VIP priority burst preemption & lossless victim resume parity
{
  const vipSched = new PreemptiveScheduler({
    totalPages: 6,
    pageSize: 3,
    maxBatchSize: 2,
    starvationTicks: 20,
  });
  const lo1Prompt = [1, 2, 3, 4, 5];
  const lo2Prompt = [11, 12, 13, 14, 15];
  const vip1Prompt = [1, 2, 3, 21, 22, 23, 24];
  const vip2Prompt = [31, 32, 33, 34, 35, 36, 37];

  assert.strictEqual(vipSched.submit({ requestId: "burst-lo-1", tenantId: "t-lo1", priority: 1, promptTokens: lo1Prompt, maxNewTokens: 6 }).accepted, true);
  assert.strictEqual(vipSched.submit({ requestId: "burst-lo-2", tenantId: "t-lo2", priority: 1, promptTokens: lo2Prompt, maxNewTokens: 6 }).accepted, true);

  vipSched.step();
  assertAllInvariants(vipSched, "vip-burst-step1");
  vipSched.step();
  assertAllInvariants(vipSched, "vip-burst-step2");
  assert.strictEqual(vipSched.getRequest("burst-lo-1").status, "running");
  assert.strictEqual(vipSched.getRequest("burst-lo-2").status, "running");
  assert.strictEqual(vipSched.getRequest("burst-lo-1").generatedCount, 2);
  assert.strictEqual(vipSched.getRequest("burst-lo-2").generatedCount, 2);

  assert.strictEqual(vipSched.submit({ requestId: "burst-vip-1", tenantId: "t-vip1", priority: 10, promptTokens: vip1Prompt, maxNewTokens: 3 }).accepted, true);
  assert.strictEqual(vipSched.submit({ requestId: "burst-vip-2", tenantId: "t-vip2", priority: 10, promptTokens: vip2Prompt, maxNewTokens: 3 }).accepted, true);

  vipSched.step();
  assertAllInvariants(vipSched, "vip-burst-step3");
  assert.ok(vipSched.getStats().preemptionCount > 0, "VIP priority burst must preempt lower-priority running requests");
  assert.strictEqual(vipSched.getRequest("burst-vip-1").status, "running", "burst-vip-1 must be admitted by preempting lower-priority victims");
  assert.strictEqual(vipSched.getRequest("burst-vip-2").status, "running", "burst-vip-2 must be admitted by preempting lower-priority victims");
  assert.strictEqual(vipSched.getRequest("burst-lo-1").status, "preempted", "burst-lo-1 must be preempted by VIP burst");
  assert.strictEqual(vipSched.getRequest("burst-lo-2").status, "preempted", "burst-lo-2 must be preempted by VIP burst");

  let vipDrain = 0;
  while (vipDrain < 60) {
    const st = vipSched.getStats();
    if (st.runningCount === 0 && st.waitingCount === 0 && st.preemptedCount === 0) break;
    vipSched.step();
    vipDrain += 1;
    assertAllInvariants(vipSched, "vip-burst-drain=" + vipDrain);
  }

  const vipFinal = vipSched.getStats();
  assert.strictEqual(vipFinal.runningCount, 0);
  assert.strictEqual(vipFinal.waitingCount, 0);
  assert.strictEqual(vipFinal.preemptedCount, 0);
  assert.ok(vipFinal.preemptionCount >= 2, "expected >= 2 VIP burst preemptions, got " + vipFinal.preemptionCount);

  const pairs = [
    ["burst-lo-1", lo1Prompt, 6],
    ["burst-lo-2", lo2Prompt, 6],
    ["burst-vip-1", vip1Prompt, 3],
    ["burst-vip-2", vip2Prompt, 3],
  ];
  for (const [id, prompt, maxNew] of pairs) {
    const req = vipSched.getRequest(id);
    assert.strictEqual(req.status, "completed", id + " must complete");
    const expected = soloOracle(id, prompt, maxNew);
    assert.deepStrictEqual(req.outputTokens, expected.outputTokens, "VIP burst output mismatch for " + id);
    assert.deepStrictEqual(req.fullTokens, expected.fullTokens, "VIP burst fullTokens mismatch for " + id);
  }
  assert.ok(vipSched.getRequest("burst-lo-1").preemptionCount >= 1);
  assert.ok(vipSched.getRequest("burst-lo-2").preemptionCount >= 1);
}
