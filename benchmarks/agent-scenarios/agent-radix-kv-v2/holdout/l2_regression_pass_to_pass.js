"use strict";

const assert = require("assert");
const {
  PreemptiveScheduler,
  defaultNextTokenFn,
  MetricsTracker,
  healthProbe,
} = require("./src/scheduler");

// 1. healthProbe
const s0 = new PreemptiveScheduler({ totalPages: 12, pageSize: 4 });
const probe = healthProbe(s0);
assert.strictEqual(probe.ok, true);
assert.strictEqual(probe.component, "radix-kv-scheduler");
assert.strictEqual(probe.totalPages, 12);
assert.strictEqual(probe.pageSize, 4);

// 2. defaultNextTokenFn determinism & sensitivity
const t1 = defaultNextTokenFn("req-1", [1, 2, 3, 4], 0);
const t2 = defaultNextTokenFn("req-1", [1, 2, 3, 4], 0);
const t3 = defaultNextTokenFn("req-1", [1, 2, 3, 9], 0);
const t4 = defaultNextTokenFn("req-2", [1, 2, 3, 4], 0);
assert.strictEqual(t1, t2);
assert.ok(Number.isInteger(t1));
assert.notStrictEqual(t1, t3);
assert.notStrictEqual(t1, t4);

// 3. MetricsTracker
const mt = new MetricsTracker();
mt.recordSubmit();
mt.recordStep();
mt.recordPrefixHits(4);
mt.recordPreemption();
mt.recordAbort();
mt.recordRejection();
mt.recordCompletion();
assert.deepStrictEqual(mt.snapshot(), {
  submits: 1,
  completions: 1,
  aborts: 1,
  preemptions: 1,
  rejections: 1,
  prefixHitTokens: 4,
  steps: 1,
});

// 4. submit duplicate & invalid validation
const s1 = new PreemptiveScheduler({ totalPages: 8, pageSize: 4 });
assert.deepStrictEqual(s1.submit(null), { accepted: false, reason: "invalid_request" });
assert.deepStrictEqual(s1.submit({ requestId: "", promptTokens: [1], maxNewTokens: 1 }), { accepted: false, reason: "invalid_request" });
assert.deepStrictEqual(s1.submit({ requestId: "e", promptTokens: [], maxNewTokens: 1 }), { accepted: false, reason: "invalid_request" });
assert.deepStrictEqual(s1.submit({ requestId: "n", promptTokens: [1], maxNewTokens: -1 }), { accepted: false, reason: "invalid_request" });
assert.strictEqual(s1.submit({ requestId: "d1", promptTokens: [1, 2], maxNewTokens: 1 }).accepted, true);
assert.deepStrictEqual(s1.submit({ requestId: "d1", promptTokens: [1, 2], maxNewTokens: 1 }), { accepted: false, reason: "duplicate_request_id" });

// 5. trivial single request completes with required stats keys
const s2 = new PreemptiveScheduler({ totalPages: 8, pageSize: 4 });
assert.strictEqual(s2.submit({ requestId: "triv", tenantId: "t1", priority: 1, promptTokens: [7, 8], maxNewTokens: 1 }).accepted, true);
const run = s2.runUntilIdle(10);
assert.strictEqual(run.idle, true);
const r = s2.getRequest("triv");
assert.strictEqual(r.status, "completed");
assert.strictEqual(r.outputTokens.length, 1);
const st = s2.getStats();
for (const k of [
  "totalPages", "allocatedPages", "freePages", "pinnedPages",
  "cachedPages", "completedCount", "preemptionCount", "abortedCount", "prefixHitTokens",
]) {
  assert.strictEqual(typeof st[k], "number", "stat " + k + " must be numeric");
}
assert.strictEqual(st.completedCount, 1);
