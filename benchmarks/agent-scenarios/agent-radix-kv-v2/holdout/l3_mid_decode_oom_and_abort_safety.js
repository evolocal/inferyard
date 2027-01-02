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

// Part A1: Mid-decode OOM — higher-priority running request preempts lower-priority running request at page boundary
{
  const sched = new PreemptiveScheduler({ totalPages: 4, pageSize: 4, maxBatchSize: 2, starvationTicks: 20 });
  const hiP = [1, 2, 3, 4, 5, 6, 7, 8];         // 2 full pages
  const loP = [11, 12, 13, 14, 15, 16, 17, 18]; // 2 full pages

  sched.submit({ requestId: "oom-hi", tenantId: "t1", priority: 10, promptTokens: hiP, maxNewTokens: 4 });
  sched.submit({ requestId: "oom-lo", tenantId: "t2", priority: 1, promptTokens: loP, maxNewTokens: 4 });

  // Step 1: Both admit (4/4 pages used), then oom-hi needs a 3rd page during decode -> preempts oom-lo cleanly!
  sched.step();
  assert.strictEqual(sched.getRequest("oom-hi").status, "running");
  assert.strictEqual(sched.getRequest("oom-hi").generatedCount, 1);
  assert.strictEqual(sched.getRequest("oom-lo").status, "preempted");
  assert.strictEqual(sched.getRequest("oom-lo").preemptionCount, 1);

  const run = sched.runUntilIdle(30);
  assert.strictEqual(run.idle, true);
  assert.strictEqual(sched.getRequest("oom-hi").preemptionCount, 0);
  assert.deepStrictEqual(sched.getRequest("oom-hi").outputTokens, soloOracle("oom-hi", hiP, 4).outputTokens);
  assert.deepStrictEqual(sched.getRequest("oom-lo").outputTokens, soloOracle("oom-lo", loP, 4).outputTokens);
  assert.strictEqual(sched.getStats().pinnedPages, 0);
}

// Part A2: Mid-decode OOM — lower-priority running request hits OOM while only higher-priority runs -> self-preempts cleanly
{
  const sched = new PreemptiveScheduler({ totalPages: 4, pageSize: 4, maxBatchSize: 2, starvationTicks: 20 });
  const hiP = [1, 2, 3, 4, 5];                  // 2 pages, has room in tail for 3 tokens!
  const loP = [21, 22, 23, 24, 25, 26, 27, 28]; // 2 full pages, needs 3rd page immediately on decode!

  sched.submit({ requestId: "self-hi", tenantId: "t1", priority: 10, promptTokens: hiP, maxNewTokens: 3 });
  sched.submit({ requestId: "self-lo", tenantId: "t2", priority: 1, promptTokens: loP, maxNewTokens: 4 });

  sched.step();
  assert.strictEqual(sched.getRequest("self-hi").status, "running", "lower-priority request must NEVER preempt strictly higher-priority request");
  assert.strictEqual(sched.getRequest("self-hi").preemptionCount, 0);
  assert.strictEqual(sched.getRequest("self-lo").status, "preempted", "blocked lower-priority request must self-preempt on mid-decode OOM");
  assert.strictEqual(sched.getRequest("self-lo").generatedCount, 0);

  const run = sched.runUntilIdle(30);
  assert.strictEqual(run.idle, true);
  assert.deepStrictEqual(sched.getRequest("self-hi").outputTokens, soloOracle("self-hi", hiP, 3).outputTokens);
  assert.deepStrictEqual(sched.getRequest("self-lo").outputTokens, soloOracle("self-lo", loP, 4).outputTokens);
  assert.strictEqual(sched.getStats().pinnedPages, 0);
}

// Part A3: Mid-decode OOM between equal-priority running requests resolves deterministically with zero deadlock
{
  const sched = new PreemptiveScheduler({ totalPages: 4, pageSize: 4, maxBatchSize: 2, starvationTicks: 20 });
  const p1 = [31, 32, 33, 34, 35, 36, 37, 38];
  const p2 = [41, 42, 43, 44, 45, 46, 47, 48];
  sched.submit({ requestId: "eq-1", tenantId: "t1", priority: 5, promptTokens: p1, maxNewTokens: 4 });
  sched.submit({ requestId: "eq-2", tenantId: "t2", priority: 5, promptTokens: p2, maxNewTokens: 4 });

  const run = sched.runUntilIdle(30);
  assert.strictEqual(run.idle, true);
  assert.deepStrictEqual(sched.getRequest("eq-1").outputTokens, soloOracle("eq-1", p1, 4).outputTokens);
  assert.deepStrictEqual(sched.getRequest("eq-2").outputTokens, soloOracle("eq-2", p2, 4).outputTokens);
  assert.ok(sched.getStats().preemptionCount >= 1);
  assert.strictEqual(sched.getStats().pinnedPages, 0);
}

// Part B: Idempotent abort across waiting, running (with shared ancestors), preempted, completed, and unknown states
{
  const sched = new PreemptiveScheduler({ totalPages: 8, pageSize: 4, maxBatchSize: 2, starvationTicks: 20 });
  const shared = [100, 101, 102, 103, 104, 105, 106, 107]; // 2-level shared prefix

  sched.submit({ requestId: "run-keep", tenantId: "t1", priority: 5, promptTokens: shared.concat([1]), maxNewTokens: 5 });
  sched.submit({ requestId: "run-drop", tenantId: "t2", priority: 5, promptTokens: shared.concat([2]), maxNewTokens: 5 });
  sched.submit({ requestId: "wait-drop", tenantId: "t3", priority: 1, promptTokens: [200, 201, 202], maxNewTokens: 2 });

  sched.step();
  assert.strictEqual(sched.getRequest("run-keep").status, "running");
  assert.strictEqual(sched.getRequest("run-drop").status, "running");
  assert.strictEqual(sched.getRequest("wait-drop").status, "waiting");

  // Abort unknown
  assert.deepStrictEqual(sched.abort("ghost"), { aborted: false, reason: "not_found" });

  // Abort waiting
  assert.deepStrictEqual(sched.abort("wait-drop"), { aborted: true, alreadyAborted: false });
  assert.deepStrictEqual(sched.abort("wait-drop"), { aborted: true, alreadyAborted: true });

  // Abort running sibling sharing 2-level prefix with run-keep
  assert.deepStrictEqual(sched.abort("run-drop"), { aborted: true, alreadyAborted: false });
  assert.deepStrictEqual(sched.abort("run-drop"), { aborted: true, alreadyAborted: true });

  // Shared ancestors MUST remain pinned by run-keep (pinCount === 1) and immune to eviction!
  const n1 = sched.radixCache.root.children.get("100,101,102,103");
  const n2 = n1.children.get("104,105,106,107");
  assert.strictEqual(n1.pinCount, 1, "ancestor 1 must stay pinned for surviving sibling");
  assert.strictEqual(n2.pinCount, 1, "ancestor 2 must stay pinned for surviving sibling");
  assert.strictEqual(sched.radixCache.evictUntilFree(8, 99), 0, "pinned shared ancestors must not be evicted");

  // Also test aborting a preempted request
  sched.submit({ requestId: "pre-victim", tenantId: "t4", priority: 1, promptTokens: [300, 301, 302, 303, 304], maxNewTokens: 6 });
  sched.step(); // pre-victim admitted alongside run-keep
  assert.strictEqual(sched.getRequest("pre-victim").status, "running");
  sched.submit({ requestId: "pre-vip", tenantId: "t5", priority: 10, promptTokens: [400, 401, 402, 403], maxNewTokens: 2 });
  sched.step(); // pre-vip preempts pre-victim
  assert.strictEqual(sched.getRequest("pre-victim").status, "preempted");
  assert.deepStrictEqual(sched.abort("pre-victim"), { aborted: true, alreadyAborted: false });
  assert.deepStrictEqual(sched.abort("pre-victim"), { aborted: true, alreadyAborted: true });

  const run = sched.runUntilIdle(30);
  assert.strictEqual(run.idle, true);
  assert.deepStrictEqual(
    sched.getRequest("run-keep").outputTokens,
    soloOracle("run-keep", shared.concat([1]), 5).outputTokens
  );

  // Abort completed request must return already_completed
  assert.deepStrictEqual(sched.abort("run-keep"), { aborted: false, reason: "already_completed" });

  const st = sched.getStats();
  assert.strictEqual(st.abortedCount, 3, "exact abort count without double-counting repeated aborts");
  assert.strictEqual(st.pinnedPages, 0);
  assert.strictEqual(st.allocatedPages, st.cachedPages);
}
