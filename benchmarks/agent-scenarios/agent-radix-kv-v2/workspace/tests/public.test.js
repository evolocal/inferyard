"use strict";

const assert = require("assert");
const { PreemptiveScheduler, defaultNextTokenFn } = require("../src/scheduler");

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

test("single request completion conserves physical pages with zero pinned pages when idle", () => {
  const sched = new PreemptiveScheduler({ totalPages: 8, pageSize: 4 });
  sched.submit({
    requestId: "r-conserve",
    tenantId: "t1",
    promptTokens: [1, 2],
    maxNewTokens: 1,
  });
  const run = sched.runUntilIdle(10);
  assert.strictEqual(run.idle, true);

  const stats = sched.getStats();
  assert.strictEqual(stats.allocatedPages + stats.freePages, stats.totalPages);
  assert.strictEqual(stats.pinnedPages, 0);
  assert.strictEqual(stats.cachedPages, 0);
  assert.strictEqual(stats.allocatedPages, 0);
  assert.strictEqual(stats.freePages, 8);
});

test("sequential requests with shared full-page prefix reuse cached KV pages", () => {
  const sched = new PreemptiveScheduler({ totalPages: 8, pageSize: 4 });
  const shared = [10, 11, 12, 13, 14, 15, 16, 17];

  sched.submit({ requestId: "p1", tenantId: "t1", promptTokens: shared.concat([1]), maxNewTokens: 2 });
  sched.runUntilIdle(20);

  const afterFirst = sched.getStats();
  assert.strictEqual(afterFirst.pinnedPages, 0);
  assert.strictEqual(afterFirst.cachedPages, 2);

  sched.submit({ requestId: "p2", tenantId: "t2", promptTokens: shared.concat([2]), maxNewTokens: 2 });
  sched.runUntilIdle(20);

  const r2 = sched.getRequest("p2");
  assert.strictEqual(r2.status, "completed");
  assert.strictEqual(r2.prefixHitTokens, 8);
  assert.strictEqual(sched.getStats().prefixHitTokens, 8);
  assert.strictEqual(sched.getStats().pinnedPages, 0);
});

test("branching requests on a shared exact-multiple prefix preserve CoW isolation", () => {
  const sched = new PreemptiveScheduler({ totalPages: 10, pageSize: 4 });
  const shared = [20, 21, 22, 23, 24, 25, 26, 27];

  sched.submit({ requestId: "branch-a", tenantId: "ta", promptTokens: shared, maxNewTokens: 5 });
  sched.submit({ requestId: "branch-b", tenantId: "tb", promptTokens: shared, maxNewTokens: 5 });
  const run = sched.runUntilIdle(30);
  assert.strictEqual(run.idle, true);

  const ra = sched.getRequest("branch-a");
  const rb = sched.getRequest("branch-b");
  assert.deepStrictEqual(ra.outputTokens, soloOracle("branch-a", shared, 5).outputTokens);
  assert.deepStrictEqual(rb.outputTokens, soloOracle("branch-b", shared, 5).outputTokens);
  assert.strictEqual(sched.getStats().pinnedPages, 0);
});

test("high-priority request preempts lower-priority request and victim resumes losslessly", () => {
  const sched = new PreemptiveScheduler({ totalPages: 4, pageSize: 4, maxBatchSize: 1 });
  const lowPrompt = [30, 31, 32, 33, 34];
  const hiPrompt = [40, 41, 42, 43, 44];

  sched.submit({ requestId: "low", tenantId: "t1", priority: 1, promptTokens: lowPrompt, maxNewTokens: 6 });
  sched.step();
  sched.step();
  assert.strictEqual(sched.getRequest("low").generatedCount, 2);

  sched.submit({ requestId: "high", tenantId: "t2", priority: 10, promptTokens: hiPrompt, maxNewTokens: 2 });
  sched.step();
  assert.strictEqual(sched.getRequest("low").status, "preempted");
  assert.strictEqual(sched.getRequest("high").status, "running");

  const run = sched.runUntilIdle(30);
  assert.strictEqual(run.idle, true);
  assert.deepStrictEqual(sched.getRequest("high").outputTokens, soloOracle("high", hiPrompt, 2).outputTokens);
  assert.deepStrictEqual(sched.getRequest("low").outputTokens, soloOracle("low", lowPrompt, 6).outputTokens);
  assert.ok(sched.getRequest("low").preemptionCount >= 1);
});

test("aborting a running request frees its private pages and is idempotent", () => {
  const sched = new PreemptiveScheduler({ totalPages: 8, pageSize: 4 });
  sched.submit({ requestId: "abort-me", tenantId: "t1", promptTokens: [50, 51, 52, 53, 54], maxNewTokens: 6 });
  sched.step();
  assert.strictEqual(sched.getRequest("abort-me").status, "running");

  const first = sched.abort("abort-me");
  assert.strictEqual(first.aborted, true);
  assert.strictEqual(first.alreadyAborted, false);

  const second = sched.abort("abort-me");
  assert.strictEqual(second.aborted, true);
  assert.strictEqual(second.alreadyAborted, true);

  const stats = sched.getStats();
  assert.strictEqual(stats.abortedCount, 1);
  assert.strictEqual(stats.pinnedPages, 0);
  assert.strictEqual(stats.allocatedPages, stats.cachedPages);
});
