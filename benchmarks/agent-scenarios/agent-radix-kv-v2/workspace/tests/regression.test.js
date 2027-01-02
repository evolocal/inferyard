"use strict";

const assert = require("assert");
const {
  PreemptiveScheduler,
  defaultNextTokenFn,
  MetricsTracker,
  healthProbe,
} = require("../src/scheduler");

test("healthProbe reports component metadata and pool geometry", () => {
  const sched = new PreemptiveScheduler({ totalPages: 12, pageSize: 4 });
  const probe = healthProbe(sched);
  assert.strictEqual(probe.ok, true);
  assert.strictEqual(probe.component, "radix-kv-scheduler");
  assert.strictEqual(probe.totalPages, 12);
  assert.strictEqual(probe.pageSize, 4);
});

test("defaultNextTokenFn is deterministic and sensitive to token history", () => {
  const a1 = defaultNextTokenFn("req-1", [1, 2, 3, 4], 0);
  const a2 = defaultNextTokenFn("req-1", [1, 2, 3, 4], 0);
  const diffTok = defaultNextTokenFn("req-1", [1, 2, 3, 9], 0);
  const diffReq = defaultNextTokenFn("req-2", [1, 2, 3, 4], 0);
  assert.strictEqual(a1, a2);
  assert.ok(Number.isInteger(a1));
  assert.notStrictEqual(a1, diffTok);
  assert.notStrictEqual(a1, diffReq);
});

test("MetricsTracker records and snapshots basic lifecycle counters", () => {
  const tracker = new MetricsTracker();
  tracker.recordSubmit();
  tracker.recordSubmit();
  tracker.recordStep();
  tracker.recordPrefixHits(8);
  tracker.recordPreemption();
  tracker.recordAbort();
  tracker.recordRejection();
  tracker.recordCompletion();

  assert.deepStrictEqual(tracker.snapshot(), {
    submits: 2,
    completions: 1,
    aborts: 1,
    preemptions: 1,
    rejections: 1,
    prefixHitTokens: 8,
    steps: 1,
  });
});

test("submit rejects duplicate requestId and malformed payloads", () => {
  const sched = new PreemptiveScheduler({ totalPages: 8, pageSize: 4 });
  assert.deepStrictEqual(sched.submit(null), { accepted: false, reason: "invalid_request" });
  assert.deepStrictEqual(
    sched.submit({ requestId: "", promptTokens: [1], maxNewTokens: 1 }),
    { accepted: false, reason: "invalid_request" }
  );
  assert.deepStrictEqual(
    sched.submit({ requestId: "bad-prompt", promptTokens: [], maxNewTokens: 1 }),
    { accepted: false, reason: "invalid_request" }
  );
  assert.deepStrictEqual(
    sched.submit({ requestId: "bad-neg", promptTokens: [1, 2], maxNewTokens: -1 }),
    { accepted: false, reason: "invalid_request" }
  );

  const ok = sched.submit({ requestId: "dup-1", promptTokens: [1, 2], maxNewTokens: 1 });
  assert.strictEqual(ok.accepted, true);
  assert.deepStrictEqual(
    sched.submit({ requestId: "dup-1", promptTokens: [1, 2], maxNewTokens: 1 }),
    { accepted: false, reason: "duplicate_request_id" }
  );
});

test("single trivial short request completes with expected output length and stats shape", () => {
  const sched = new PreemptiveScheduler({ totalPages: 8, pageSize: 4 });
  const sub = sched.submit({
    requestId: "trivial-1",
    tenantId: "t1",
    priority: 1,
    promptTokens: [7, 8],
    maxNewTokens: 1,
  });
  assert.strictEqual(sub.accepted, true);

  const run = sched.runUntilIdle(10);
  assert.strictEqual(run.idle, true);

  const req = sched.getRequest("trivial-1");
  assert.strictEqual(req.status, "completed");
  assert.strictEqual(req.outputTokens.length, 1);

  const stats = sched.getStats();
  const requiredNumericKeys = [
    "totalPages",
    "allocatedPages",
    "freePages",
    "pinnedPages",
    "cachedPages",
    "completedCount",
    "preemptionCount",
    "abortedCount",
    "prefixHitTokens",
  ];
  for (const key of requiredNumericKeys) {
    assert.strictEqual(typeof stats[key], "number", "missing numeric stat " + key);
  }
  assert.strictEqual(stats.completedCount, 1);
});
