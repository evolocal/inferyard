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

// Part A: Anti-starvation promotion under continuous VIP arrival stream
{
  const sched = new PreemptiveScheduler({ totalPages: 5, pageSize: 4, maxBatchSize: 1, starvationTicks: 5 });

  // Initial VIP takes the only batch slot at tick 0; low-prio waits
  sched.submit({ requestId: "vip-0", tenantId: "vip", priority: 10, promptTokens: [1, 2, 3, 4, 5], maxNewTokens: 3 });
  sched.submit({ requestId: "low-bg", tenantId: "batch", priority: 0, promptTokens: [10, 11, 12, 13, 14], maxNewTokens: 3 });

  let nextVip = 1;
  for (let i = 0; i < 16; i++) {
    if (i > 0 && i % 2 === 0 && nextVip <= 7) {
      const id = "vip-" + nextVip++;
      sched.submit({
        requestId: id,
        tenantId: "vip",
        priority: 10,
        promptTokens: [100 + nextVip, 101 + nextVip, 102 + nextVip],
        maxNewTokens: 3,
      });
    }
    sched.step();
  }

  // low-bg MUST have been promoted and completed well before all 8 VIPs finish (total VIP work = 8 * 3 = 24 ticks!)
  const lowReq = sched.getRequest("low-bg");
  assert.strictEqual(lowReq.status, "completed", "starvation-promoted low-bg must complete under continuous VIP stream");
  assert.strictEqual(lowReq.starvationPromoted, true, "low-bg must record starvationPromoted = true");
  assert.ok(lowReq.completedTick <= 14, "low-bg should complete promptly after starvation promotion, got tick " + lowReq.completedTick);
  assert.deepStrictEqual(lowReq.outputTokens, soloOracle("low-bg", [10, 11, 12, 13, 14], 3).outputTokens);

  const run = sched.runUntilIdle(40);
  assert.strictEqual(run.idle, true);
  assert.strictEqual(sched.getStats().completedCount, 9);
  assert.strictEqual(sched.getStats().pinnedPages, 0);
  assert.strictEqual(sched.getStats().allocatedPages, sched.getStats().cachedPages);
}

// Part B: Unsatisfiable request guard (oom_exceeds_pool) with zero collateral preemption
{
  const sched = new PreemptiveScheduler({ totalPages: 4, pageSize: 4, maxBatchSize: 2, starvationTicks: 6 });

  sched.submit({ requestId: "healthy", tenantId: "t1", priority: 1, promptTokens: [1, 2, 3, 4, 5], maxNewTokens: 4 });
  sched.step();
  const beforeStats = sched.getStats();
  assert.strictEqual(sched.getRequest("healthy").status, "running");

  // Peak pages = ceil((13 + 4) / 4) = 5 > totalPages (4) -> must reject immediately!
  const rej = sched.submit({
    requestId: "too-big",
    tenantId: "t2",
    priority: 99,
    promptTokens: [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13],
    maxNewTokens: 4,
  });
  assert.deepStrictEqual(rej, { accepted: false, reason: "oom_exceeds_pool" });
  const rejReq = sched.getRequest("too-big");
  assert.strictEqual(rejReq.status, "rejected");
  assert.strictEqual(rejReq.rejectReason, "oom_exceeds_pool");

  // Boundary check: exact peakPages === totalPages (ceil((12 + 4) / 4) = 4 <= 4) MUST be accepted!
  const okExact = sched.submit({
    requestId: "exact-fit",
    tenantId: "t3",
    priority: 2,
    promptTokens: [21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32],
    maxNewTokens: 4,
  });
  assert.strictEqual(okExact.accepted, true);

  // Verify healthy request was untouched by the rejected high-priority request
  assert.strictEqual(sched.getRequest("healthy").status, "running");
  assert.strictEqual(sched.getRequest("healthy").preemptionCount, 0);
  assert.strictEqual(sched.getStats().rejectedCount, 1);
  assert.strictEqual(sched.getStats().allocatedPages, beforeStats.allocatedPages);

  // Aborting a rejected request returns already_rejected
  assert.deepStrictEqual(sched.abort("too-big"), { aborted: false, reason: "already_rejected" });

  const run = sched.runUntilIdle(30);
  assert.strictEqual(run.idle, true);
  assert.deepStrictEqual(
    sched.getRequest("healthy").outputTokens,
    soloOracle("healthy", [1, 2, 3, 4, 5], 4).outputTokens
  );
  assert.deepStrictEqual(
    sched.getRequest("exact-fit").outputTokens,
    soloOracle("exact-fit", [21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32], 4).outputTokens
  );
  assert.strictEqual(sched.getStats().pinnedPages, 0);
  assert.strictEqual(sched.getStats().allocatedPages, sched.getStats().cachedPages);
}
