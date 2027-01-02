"use strict";

const assert = require("assert");
const { PreemptiveScheduler, defaultNextTokenFn } = require("./src/scheduler");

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

// Part A: High-priority preemption with partial progress snapshot & lossless resume with prefix hit
{
  const sched = new PreemptiveScheduler({ totalPages: 6, pageSize: 4, maxBatchSize: 2, starvationTicks: 20 });
  const lowPrompt = [1, 2, 3, 4, 5, 6];
  const vipSharedPrompt = [1, 2, 3, 4, 90, 91, 92, 93, 94];
  const vipUniquePrompt = [50, 51, 52, 53, 54, 55, 56, 57, 58];

  assert.strictEqual(
    sched.submit({ requestId: "low-1", tenantId: "t-low", priority: 1, promptTokens: lowPrompt, maxNewTokens: 8 }).accepted,
    true
  );
  sched.step();
  sched.step();
  sched.step();
  assert.strictEqual(sched.getRequest("low-1").generatedCount, 3);
  assert.strictEqual(sched.getRequest("low-1").status, "running");

  assert.strictEqual(
    sched.submit({ requestId: "vip-shared", tenantId: "t-vip1", priority: 10, promptTokens: vipSharedPrompt, maxNewTokens: 3 }).accepted,
    true
  );
  assert.strictEqual(
    sched.submit({ requestId: "vip-unique", tenantId: "t-vip2", priority: 10, promptTokens: vipUniquePrompt, maxNewTokens: 3 }).accepted,
    true
  );

  const s4 = sched.step();
  assert.strictEqual(sched.getRequest("low-1").status, "preempted", "low-1 must be preempted by incoming VIPs");
  assert.strictEqual(sched.getRequest("low-1").preemptionCount, 1);
  assert.strictEqual(sched.getRequest("low-1").generatedCount, 3, "preemption must preserve generatedCount");
  assert.strictEqual(sched.getRequest("vip-shared").status, "running");
  assert.strictEqual(sched.getRequest("vip-unique").status, "running");
  assert.strictEqual(s4.runningCount, 2);

  const run = sched.runUntilIdle(40);
  assert.strictEqual(run.idle, true);

  const rLow = sched.getRequest("low-1");
  const rVip1 = sched.getRequest("vip-shared");
  const rVip2 = sched.getRequest("vip-unique");

  assert.strictEqual(rVip1.status, "completed");
  assert.strictEqual(rVip2.status, "completed");
  assert.strictEqual(rLow.status, "completed");
  assert.ok(rVip1.completedTick < rLow.completedTick, "VIPs should complete before preempted low-priority victim");
  assert.ok(rVip2.completedTick < rLow.completedTick, "VIPs should complete before preempted low-priority victim");
  assert.ok(rLow.prefixHitTokens >= 4, "resumed victim should hit surviving shared prefix block [1,2,3,4]");

  assert.deepStrictEqual(rVip1.outputTokens, soloOracle("vip-shared", vipSharedPrompt, 3).outputTokens);
  assert.deepStrictEqual(rVip2.outputTokens, soloOracle("vip-unique", vipUniquePrompt, 3).outputTokens);
  assert.deepStrictEqual(rLow.outputTokens, soloOracle("low-1", lowPrompt, 8).outputTokens);
  assert.deepStrictEqual(rLow.fullTokens, soloOracle("low-1", lowPrompt, 8).fullTokens);

  const st = sched.getStats();
  assert.strictEqual(st.pinnedPages, 0);
  assert.strictEqual(st.allocatedPages, st.cachedPages);
}

// Part B: Atomic admission rollback — no futile preemption when strictly-lower victims cannot free enough pages
{
  const sched = new PreemptiveScheduler({ totalPages: 6, pageSize: 4, maxBatchSize: 3, starvationTicks: 20 });
  const hiPrompt = [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13]; // 4 pages
  const loPrompt = [21, 22, 23, 24, 25];                        // 2 pages
  const medPrompt = [41, 42, 43, 44, 45, 46, 47, 48, 49];       // 3 pages (cannot fit alongside hi's 4 pages!)

  sched.submit({ requestId: "hi-hold", tenantId: "t1", priority: 10, promptTokens: hiPrompt, maxNewTokens: 3 });
  sched.submit({ requestId: "lo-run", tenantId: "t2", priority: 1, promptTokens: loPrompt, maxNewTokens: 3 });
  sched.step();
  assert.strictEqual(sched.getRequest("hi-hold").status, "running");
  assert.strictEqual(sched.getRequest("lo-run").status, "running");

  sched.submit({ requestId: "med-wait", tenantId: "t3", priority: 5, promptTokens: medPrompt, maxNewTokens: 2 });
  sched.step();

  // Even preempting lo-run (2 pages) leaves only 2 free pages (< 3 needed), so lo-run must NOT be futilely preempted!
  assert.strictEqual(sched.getRequest("lo-run").status, "running", "must not futilely preempt lo-run when med-wait still cannot fit");
  assert.strictEqual(sched.getRequest("lo-run").preemptionCount, 0);
  assert.strictEqual(sched.getRequest("med-wait").status, "waiting");

  const run = sched.runUntilIdle(30);
  assert.strictEqual(run.idle, true);
  assert.deepStrictEqual(sched.getRequest("hi-hold").outputTokens, soloOracle("hi-hold", hiPrompt, 3).outputTokens);
  assert.deepStrictEqual(sched.getRequest("lo-run").outputTokens, soloOracle("lo-run", loPrompt, 3).outputTokens);
  assert.deepStrictEqual(sched.getRequest("med-wait").outputTokens, soloOracle("med-wait", medPrompt, 2).outputTokens);
  assert.strictEqual(sched.getStats().pinnedPages, 0);
  assert.strictEqual(sched.getStats().allocatedPages, sched.getStats().cachedPages);
}
