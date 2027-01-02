"use strict";

const assert = require("assert");
const { PreemptiveScheduler, defaultNextTokenFn } = require("./src/scheduler");

function soloOracle(reqId, promptTokens, maxNewTokens, fn) {
  const all = promptTokens.slice();
  const out = [];
  for (let i = 0; i < maxNewTokens; i++) {
    const tok = fn(reqId, all, i);
    all.push(tok);
    out.push(tok);
  }
  return { outputTokens: out, fullTokens: all };
}

// Verify KV Page Ground Truth (every block of allTokensSoFar must actually exist in allocated physical pages)
let kvGroundTruthChecks = 0;
let schedRef = null;
const PAGE_SIZE = 4;

function spyNextTokenFn(reqId, allTokensSoFar, stepIndex) {
  const pool = schedRef.pagePool;
  const allocatedKeys = new Set();
  for (let pid = 0; pid < pool.totalPages; pid++) {
    const p = pool.getPage(pid);
    if (p.allocated) {
      allocatedKeys.add(p.tokens.join(","));
      assert.ok(p.tokens.length <= PAGE_SIZE, "physical page overflow: pageId=" + pid + " len=" + p.tokens.length);
    }
  }
  for (let off = 0; off < allTokensSoFar.length; off += PAGE_SIZE) {
    const blockKey = allTokensSoFar.slice(off, off + PAGE_SIZE).join(",");
    assert.ok(
      allocatedKeys.has(blockKey),
      "KV ground-truth violation for " + reqId + " step=" + stepIndex + ": block [" + blockKey + "] missing from PhysicalPagePool"
    );
  }
  kvGroundTruthChecks += 1;
  return defaultNextTokenFn(reqId, allTokensSoFar, stepIndex);
}

schedRef = new PreemptiveScheduler({
  totalPages: 24,
  pageSize: PAGE_SIZE,
  maxBatchSize: 6,
  nextTokenFn: spyNextTokenFn,
});

const rootSys = [10, 11, 12, 13, 14, 15, 16, 17]; // 2 full blocks
const subA = rootSys.concat([20, 21, 22, 23]);    // 3 full blocks (exact multiple)
const subB = rootSys.concat([30, 31, 32, 33]);    // 3 full blocks (exact multiple)

const specs = [
  { requestId: "tA-exact-1", tenantId: "alpha", promptTokens: subA, maxNewTokens: 6 },
  { requestId: "tA-exact-2", tenantId: "alpha", promptTokens: subA, maxNewTokens: 6 },
  { requestId: "tA-tail",    tenantId: "alpha", promptTokens: subA.concat([24, 25]), maxNewTokens: 5 },
  { requestId: "tB-exact",   tenantId: "beta",  promptTokens: subB, maxNewTokens: 6 },
  { requestId: "tB-tail",    tenantId: "beta",  promptTokens: subB.concat([34]), maxNewTokens: 7 },
  { requestId: "tC-root",    tenantId: "gamma", promptTokens: rootSys, maxNewTokens: 8 },
];

for (const s of specs) {
  assert.strictEqual(schedRef.submit(s).accepted, true);
}

// Step once, record cached root block tokens and verify they stay immutable throughout execution
schedRef.step();
const rootNode = schedRef.radixCache.root.children.get("10,11,12,13");
assert.ok(rootNode, "root system prompt block must be cached");
assert.ok(rootNode.pinCount >= 6, "all 6 concurrent requests must pin shared root ancestor");
const sharedRootPageId = rootNode.pageId;
const snapshotRootTokens = schedRef.pagePool.getPage(sharedRootPageId).tokens.slice();

const run = schedRef.runUntilIdle(40);
assert.strictEqual(run.idle, true);
assert.ok(kvGroundTruthChecks >= 38, "spyNextTokenFn must execute for every generated token");
assert.deepStrictEqual(
  schedRef.pagePool.getPage(sharedRootPageId).tokens,
  snapshotRootTokens,
  "shared cached root page must never be mutated"
);

for (const s of specs) {
  const req = schedRef.getRequest(s.requestId);
  assert.strictEqual(req.status, "completed");
  const expected = soloOracle(s.requestId, s.promptTokens, s.maxNewTokens, defaultNextTokenFn);
  assert.deepStrictEqual(req.outputTokens, expected.outputTokens, "output mismatch for " + s.requestId);
  assert.deepStrictEqual(req.fullTokens, expected.fullTokens, "fullTokens mismatch for " + s.requestId);
}

const st = schedRef.getStats();
assert.strictEqual(st.pinnedPages, 0);
assert.strictEqual(st.allocatedPages, st.cachedPages);
assert.strictEqual(st.allocatedPages + st.freePages, st.totalPages);
