"use strict";

const assert = require("assert");
const poolMod = require("./src/page_pool");
const cacheMod = require("./src/radix_cache");
const schedMod = require("./src/scheduler");

assert.strictEqual(typeof poolMod.PhysicalPagePool, "function", "PhysicalPagePool must be exported");
assert.strictEqual(typeof cacheMod.RadixPrefixCache, "function", "RadixPrefixCache must be exported");
assert.strictEqual(typeof cacheMod.makeBlockKey, "function", "makeBlockKey must be exported");
assert.strictEqual(typeof schedMod.PreemptiveScheduler, "function", "PreemptiveScheduler must be exported");
assert.strictEqual(typeof schedMod.defaultNextTokenFn, "function", "defaultNextTokenFn must be exported");
assert.strictEqual(typeof schedMod.MetricsTracker, "function", "MetricsTracker must be exported");
assert.strictEqual(typeof schedMod.healthProbe, "function", "healthProbe must be exported");

const sched = new schedMod.PreemptiveScheduler({ totalPages: 8, pageSize: 4 });
const probe = schedMod.healthProbe(sched);
assert.strictEqual(probe.ok, true);
assert.strictEqual(probe.component, "radix-kv-scheduler");
assert.strictEqual(probe.totalPages, 8);
assert.strictEqual(probe.pageSize, 4);
