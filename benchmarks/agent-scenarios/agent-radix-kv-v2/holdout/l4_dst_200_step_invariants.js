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

function assertAllInvariants(sched, contextLabel) {
  const pool = sched.pagePool;
  const cache = sched.radixCache;
  const stats = sched.getStats();
  const pStats = pool.stats();

  assert.strictEqual(pStats.totalPages, sched.totalPages, contextLabel + ": totalPages mismatch");
  assert.strictEqual(pStats.allocatedPages + pStats.freePages, pStats.totalPages, contextLabel + ": conservation violated");
  assert.ok(pStats.pinnedPages >= 0 && pStats.pinnedPages <= pStats.allocatedPages, contextLabel + ": pinnedPages out of range");
  assert.strictEqual(stats.allocatedPages, pStats.allocatedPages, contextLabel + ": stats.allocatedPages drift");
  assert.strictEqual(stats.freePages, pStats.freePages, contextLabel + ": stats.freePages drift");
  assert.strictEqual(stats.pinnedPages, pStats.pinnedPages, contextLabel + ": stats.pinnedPages drift");

  let scanAllocated = 0;
  let scanPinned = 0;
  for (let id = 0; id < pool.totalPages; id++) {
    const p = pool.getPage(id);
    assert.strictEqual(p.id, id);
    assert.ok(p.tokens.length <= sched.pageSize, contextLabel + ": page " + id + " overflow len=" + p.tokens.length);
    if (p.allocated) {
      scanAllocated += 1;
      assert.ok(p.refCount >= 0 && p.pinned >= 0, contextLabel + ": negative counts on page " + id);
      assert.ok(p.refCount > 0 || p.pinned > 0, contextLabel + ": zombie allocated page " + id);
      if (p.pinned > 0) scanPinned += 1;
    } else {
      assert.strictEqual(p.refCount, 0, contextLabel + ": free page has refCount != 0");
      assert.strictEqual(p.pinned, 0, contextLabel + ": free page has pinned != 0");
      assert.strictEqual(p.tokens.length, 0, contextLabel + ": free page has residual tokens");
    }
  }
  assert.strictEqual(scanAllocated, pStats.allocatedPages, contextLabel + ": scanned allocated mismatch");
  assert.strictEqual(scanPinned, pStats.pinnedPages, contextLabel + ": scanned pinned mismatch");

  const seenPageIds = new Set();
  let nodeCount = 0;
  function walk(node, parentExpected) {
    assert.strictEqual(node.parent, parentExpected, contextLabel + ": broken parent pointer");
    if (node !== cache.root) {
      nodeCount += 1;
      assert.ok(!seenPageIds.has(node.pageId), contextLabel + ": duplicate pageId in trie: " + node.pageId);
      seenPageIds.add(node.pageId);
      const page = pool.getPage(node.pageId);
      assert.strictEqual(page.allocated, true, contextLabel + ": trie node references unallocated page " + node.pageId);
      assert.strictEqual(page.tokens.length, sched.pageSize, contextLabel + ": trie node page not full");
      assert.strictEqual(makeBlockKey(page.tokens), node.key, contextLabel + ": trie node key mismatch");
      assert.ok(node.pinCount >= 0, contextLabel + ": negative pinCount");
      assert.strictEqual(page.pinned, node.pinCount, contextLabel + ": page.pinned != node.pinCount");
      if (node.pinCount > 0 && node.parent !== cache.root) {
        assert.ok(
          node.parent.pinCount >= node.pinCount,
          contextLabel + ": Ancestor Pinning Law violated (child pin=" + node.pinCount + " > parent pin=" + node.parent.pinCount + ")"
        );
      }
    }
    node.children.forEach((child, mapKey) => {
      assert.strictEqual(child.key, mapKey, contextLabel + ": children Map key mismatch");
      walk(child, node);
    });
  }
  walk(cache.root, null);
  assert.strictEqual(nodeCount, cache.cachedPageCount(), contextLabel + ": cachedPageCount mismatch");
  assert.strictEqual(stats.cachedPages, nodeCount, contextLabel + ": stats.cachedPages mismatch");

  assert.ok(stats.runningCount <= sched.maxBatchSize, contextLabel + ": runningCount exceeds maxBatchSize");
  assert.ok(stats.allocatedPages >= stats.cachedPages, contextLabel + ": allocatedPages < cachedPages");

  if (stats.runningCount === 0) {
    assert.strictEqual(stats.pinnedPages, 0, contextLabel + ": pinnedPages > 0 when no requests running");
    assert.strictEqual(stats.allocatedPages, stats.cachedPages, contextLabel + ": leaked private pages when runningCount === 0");
  }
}

const rng = mulberry32(0x5eed2001);
const sched = new PreemptiveScheduler({
  totalPages: 14,
  pageSize: 4,
  maxBatchSize: 4,
  starvationTicks: 6,
});

const sharedPrefixes = [
  [1, 2, 3, 4],
  [1, 2, 3, 4, 5, 6, 7, 8],
  [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12],
  [21, 22, 23, 24, 25, 26, 27, 28],
  [31, 32, 33, 34],
];
const priorities = [0, 1, 5, 10];
const submitted = new Map();
const allIds = [];
let seq = 0;

for (let stepIdx = 0; stepIdx < 200; stepIdx++) {
  if (stepIdx < 120) {
    const burst = stepIdx % 17 === 0 ? 2 : (rng() < 0.42 ? 1 : 0);
    for (let b = 0; b < burst; b++) {
      seq += 1;
      const reqId = "dst200-" + seq;
      const tenantId = "tenant-" + (seq % 5);
      const priority = priorities[Math.floor(rng() * priorities.length)];

      if (seq % 19 === 0) {
        const bigPrompt = [];
        for (let k = 0; k < 56; k++) bigPrompt.push(700 + k);
        const res = sched.submit({ requestId: reqId, tenantId, priority: 10, promptTokens: bigPrompt, maxNewTokens: 4 });
        assert.deepStrictEqual(res, { accepted: false, reason: "oom_exceeds_pool" });
        assertAllInvariants(sched, "step=" + stepIdx + " after reject");
        continue;
      }

      const prefix = rng() < 0.78 ? sharedPrefixes[Math.floor(rng() * sharedPrefixes.length)].slice() : [];
      const suffixLen = 1 + Math.floor(rng() * 7);
      const promptTokens = prefix.slice();
      for (let k = 0; k < suffixLen; k++) {
        promptTokens.push(200 + Math.floor(rng() * 30));
      }
      const maxNewTokens = 1 + Math.floor(rng() * 10);

      const res = sched.submit({ requestId: reqId, tenantId, priority, promptTokens, maxNewTokens });
      assert.strictEqual(res.accepted, true, "expected valid submit to succeed for " + reqId);
      submitted.set(reqId, { requestId: reqId, promptTokens: promptTokens.slice(), maxNewTokens });
      allIds.push(reqId);

      if (seq % 13 === 0) {
        const dup = sched.submit({ requestId: reqId, tenantId, priority, promptTokens, maxNewTokens });
        assert.deepStrictEqual(dup, { accepted: false, reason: "duplicate_request_id" });
      }
    }
  }

  if (allIds.length > 0 && rng() < 0.14) {
    const pickId = allIds[Math.floor(rng() * allIds.length)];
    const before = sched.getRequest(pickId);
    const ab = sched.abort(pickId);
    if (before.status === "completed") {
      assert.deepStrictEqual(ab, { aborted: false, reason: "already_completed" });
    } else if (before.status === "aborted") {
      assert.deepStrictEqual(ab, { aborted: true, alreadyAborted: true });
    } else {
      assert.deepStrictEqual(ab, { aborted: true, alreadyAborted: false });
      const repeat = sched.abort(pickId);
      assert.deepStrictEqual(repeat, { aborted: true, alreadyAborted: true });
    }
  }

  sched.step();
  assertAllInvariants(sched, "step=" + stepIdx);
}

let drainSteps = 0;
while (drainSteps < 400) {
  const st = sched.getStats();
  if (st.runningCount === 0 && st.waitingCount === 0 && st.preemptedCount === 0) {
    break;
  }
  sched.step();
  drainSteps += 1;
  assertAllInvariants(sched, "drain=" + drainSteps);
}

const finalStats = sched.getStats();
assert.strictEqual(finalStats.runningCount, 0, "scheduler must drain to idle");
assert.strictEqual(finalStats.waitingCount, 0, "no waiting requests left");
assert.strictEqual(finalStats.preemptedCount, 0, "no preempted requests left");
assert.strictEqual(finalStats.pinnedPages, 0);
assert.strictEqual(finalStats.allocatedPages, finalStats.cachedPages);

let completedVerified = 0;
let abortedVerified = 0;
for (const [reqId, spec] of submitted.entries()) {
  const r = sched.getRequest(reqId);
  if (r.status === "completed") {
    const expected = soloOracle(reqId, spec.promptTokens, spec.maxNewTokens);
    assert.deepStrictEqual(r.outputTokens, expected.outputTokens, "token parity mismatch for " + reqId);
    assert.deepStrictEqual(r.fullTokens, expected.fullTokens, "fullTokens parity mismatch for " + reqId);
    completedVerified += 1;
  } else if (r.status === "aborted") {
    abortedVerified += 1;
  } else {
    assert.fail("unexpected terminal status for " + reqId + ": " + r.status);
  }
}

assert.strictEqual(completedVerified, finalStats.completedCount);
assert.strictEqual(abortedVerified, finalStats.abortedCount);
assert.ok(completedVerified >= 25, "expected meaningful completed volume, got " + completedVerified);
assert.ok(finalStats.prefixHitTokens > 0, "expected non-trivial prefix reuse hits during 200-step DST");
assert.ok(finalStats.preemptionCount > 0, "expected preemptions during 200-step DST");
assert.ok(finalStats.abortedCount > 0, "expected aborts during 200-step DST");
assert.ok(finalStats.rejectedCount > 0, "expected oom_exceeds_pool rejections during 200-step DST");

// R4 DST Subsequence: Atomic anti-futile preemption invariant under pool saturation
{
  const afSched = new PreemptiveScheduler({
    totalPages: 6,
    pageSize: 4,
    maxBatchSize: 3,
    starvationTicks: 20,
  });
  const hiPrompt = [101, 102, 103, 104, 105, 106, 107, 108, 109, 110, 111, 112, 113];
  const loPrompt = [201, 202, 203, 204, 205];
  const medPrompt = [301, 302, 303, 304, 305, 306, 307, 308, 309];

  assert.strictEqual(afSched.submit({ requestId: "af-hi", tenantId: "t1", priority: 10, promptTokens: hiPrompt, maxNewTokens: 3 }).accepted, true);
  assert.strictEqual(afSched.submit({ requestId: "af-lo", tenantId: "t2", priority: 1, promptTokens: loPrompt, maxNewTokens: 3 }).accepted, true);
  afSched.step();
  assertAllInvariants(afSched, "af-step1");
  assert.strictEqual(afSched.getRequest("af-hi").status, "running");
  assert.strictEqual(afSched.getRequest("af-lo").status, "running");

  assert.strictEqual(afSched.submit({ requestId: "af-med", tenantId: "t3", priority: 5, promptTokens: medPrompt, maxNewTokens: 2 }).accepted, true);
  afSched.step();
  assertAllInvariants(afSched, "af-step2");
  assert.strictEqual(afSched.getRequest("af-lo").status, "running", "atomic anti-futile preemption violated: lower-priority running request was preempted even though candidate cannot fit");
  assert.strictEqual(afSched.getRequest("af-lo").preemptionCount, 0, "af-lo must have zero futile preemptions");
  assert.strictEqual(afSched.getRequest("af-med").status, "waiting", "un-admittable candidate must remain waiting cleanly");

  let afDrain = 0;
  while (afDrain < 40) {
    const st = afSched.getStats();
    if (st.runningCount === 0 && st.waitingCount === 0 && st.preemptedCount === 0) break;
    afSched.step();
    afDrain += 1;
    assertAllInvariants(afSched, "af-drain=" + afDrain);
  }
  assert.strictEqual(afSched.getStats().runningCount, 0);
  assert.strictEqual(afSched.getStats().waitingCount, 0);
  assert.strictEqual(afSched.getStats().preemptedCount, 0);
  assert.deepStrictEqual(afSched.getRequest("af-hi").outputTokens, soloOracle("af-hi", hiPrompt, 3).outputTokens);
  assert.deepStrictEqual(afSched.getRequest("af-lo").outputTokens, soloOracle("af-lo", loPrompt, 3).outputTokens);
  assert.deepStrictEqual(afSched.getRequest("af-med").outputTokens, soloOracle("af-med", medPrompt, 2).outputTokens);
}
