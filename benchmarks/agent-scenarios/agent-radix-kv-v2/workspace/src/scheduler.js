"use strict";

const { PhysicalPagePool } = require("./page_pool");
const { RadixPrefixCache } = require("./radix_cache");

function defaultNextTokenFn(reqId, allTokensSoFar, stepIndex) {
  let h = 2166136261 >>> 0;
  const idStr = String(reqId);
  for (let i = 0; i < idStr.length; i++) {
    h ^= idStr.charCodeAt(i);
    h = Math.imul(h, 16777619) >>> 0;
  }
  h ^= (stepIndex + 1) & 0xffffffff;
  h = Math.imul(h, 16777619) >>> 0;
  for (let i = 0; i < allTokensSoFar.length; i++) {
    h ^= ((allTokensSoFar[i] | 0) + i * 31) & 0xffffffff;
    h = Math.imul(h, 16777619) >>> 0;
  }
  return 1000 + (h % 50000);
}

class MetricsTracker {
  constructor() {
    this.submits = 0;
    this.completions = 0;
    this.aborts = 0;
    this.preemptions = 0;
    this.rejections = 0;
    this.prefixHitTokens = 0;
    this.steps = 0;
  }
  recordSubmit() { this.submits += 1; }
  recordCompletion() { this.completions += 1; }
  recordAbort() { this.aborts += 1; }
  recordPreemption() { this.preemptions += 1; }
  recordRejection() { this.rejections += 1; }
  recordPrefixHits(n) { this.prefixHitTokens += n; }
  recordStep() { this.steps += 1; }
  snapshot() {
    return {
      submits: this.submits, completions: this.completions, aborts: this.aborts,
      preemptions: this.preemptions, rejections: this.rejections,
      prefixHitTokens: this.prefixHitTokens, steps: this.steps,
    };
  }
}

function healthProbe(target) {
  const totalPages = target && Number.isInteger(target.totalPages) ? target.totalPages : 0;
  const pageSize = target && Number.isInteger(target.pageSize) ? target.pageSize : 4;
  return { ok: totalPages > 0 && pageSize > 0, component: "radix-kv-scheduler", totalPages, pageSize };
}

class PreemptiveScheduler {
  constructor({ totalPages, pageSize = 4, maxBatchSize = 4, starvationTicks = 6, nextTokenFn = defaultNextTokenFn } = {}) {
    if (!Number.isInteger(maxBatchSize) || maxBatchSize <= 0) throw new RangeError("maxBatchSize must be positive");
    if (!Number.isInteger(starvationTicks) || starvationTicks <= 0) throw new RangeError("starvationTicks must be positive");
    this.totalPages = totalPages;
    this.pageSize = pageSize;
    this.maxBatchSize = maxBatchSize;
    this.starvationTicks = starvationTicks;
    this.nextTokenFn = typeof nextTokenFn === "function" ? nextTokenFn : defaultNextTokenFn;
    this.pagePool = new PhysicalPagePool({ totalPages, pageSize });
    this.radixCache = new RadixPrefixCache({ pagePool: this.pagePool, pageSize });
    this.metrics = new MetricsTracker();
    this.tick = 0;
    this.nextSubmitOrder = 0;
    this.requests = new Map();
    this.waitingQueue = [];
    this.running = [];
  }

  submit(spec) {
    if (!spec || typeof spec !== "object") return { accepted: false, reason: "invalid_request" };
    const { requestId, tenantId = "default", priority = 0, promptTokens, maxNewTokens } = spec;
    if (typeof requestId !== "string" || requestId.trim() === "") return { accepted: false, reason: "invalid_request" };
    if (this.requests.has(requestId)) return { accepted: false, reason: "duplicate_request_id" };
    if (!Array.isArray(promptTokens) || promptTokens.length === 0) return { accepted: false, reason: "invalid_request" };
    for (let i = 0; i < promptTokens.length; i++) {
      if (!Number.isInteger(promptTokens[i])) return { accepted: false, reason: "invalid_request" };
    }
    if (!Number.isInteger(maxNewTokens) || maxNewTokens < 0) return { accepted: false, reason: "invalid_request" };

    const req = {
      requestId, tenantId: String(tenantId), priority: Number.isFinite(priority) ? priority : 0,
      promptTokens: promptTokens.slice(), maxNewTokens, status: "waiting",
      submitOrder: this.nextSubmitOrder++, submitTick: this.tick, enqueuedTick: this.tick,
      admittedTick: null, completedTick: null, lastPreemptedTick: -1, starvationPromoted: false,
      rejectReason: null, generatedCount: 0, preemptionCount: 0, prefixHitTokens: 0, savedTokens: null,
      radixNode: this.radixCache.root, cachedPageIds: [], privatePageIds: [], tailPageId: null,
      outputTokens: [], fullTokens: null,
    };
    this.requests.set(requestId, req);
    this.waitingQueue.push(req);
    this.metrics.recordSubmit();
    return { accepted: true, requestId };
  }

  abort(requestId) {
    const req = this.requests.get(requestId);
    if (!req) return { aborted: false, reason: "not_found" };
    if (req.status === "completed") return { aborted: false, reason: "already_completed" };
    if (req.status === "rejected") return { aborted: false, reason: "already_rejected" };
    req.status = "aborted";
    this.waitingQueue = this.waitingQueue.filter((r) => r.requestId !== requestId);
    this.running = this.running.filter((r) => r.requestId !== requestId);
    this.metrics.recordAbort();
    return { aborted: true, alreadyAborted: false };
  }

  _readRequestTokens(req) {
    const tokens = [];
    for (const pid of req.cachedPageIds) tokens.push(...this.pagePool.getPage(pid).tokens);
    for (const pid of req.privatePageIds) tokens.push(...this.pagePool.getPage(pid).tokens);
    if (req.tailPageId !== null) tokens.push(...this.pagePool.getPage(req.tailPageId).tokens);
    return tokens;
  }

  _tryAdmit(req) {
    const tokens = req.savedTokens || req.promptTokens;
    const match = this.radixCache.matchPrefix(tokens, this.tick);
    const remaining = tokens.slice(match.matchedTokens);
    const neededPages = Math.ceil(remaining.length / this.pageSize);
    if (this.pagePool.stats().freePages < neededPages) {
      this.radixCache.evictUntilFree(neededPages, this.tick);
    }
    if (this.pagePool.stats().freePages < neededPages) return false;

    req.radixNode = match.deepestNode;
    req.cachedPageIds = match.matchedPages.slice();
    req.privatePageIds = [];
    req.tailPageId = null;
    for (let off = 0; off < remaining.length; off += this.pageSize) {
      const chunk = remaining.slice(off, off + this.pageSize);
      const pid = this.pagePool.allocate(this.tick);
      const page = this.pagePool.getPage(pid);
      for (let k = 0; k < chunk.length; k++) page.tokens.push(chunk[k]);
      if (chunk.length === this.pageSize) {
        const ins = this.radixCache.insertFullPage(req.radixNode, pid, this.tick);
        req.radixNode = ins.node;
        req.cachedPageIds.push(ins.pageId);
      } else {
        req.tailPageId = pid;
      }
    }
    if (req.tailPageId === null && req.cachedPageIds.length > 0) {
      req.tailPageId = req.cachedPageIds.pop();
    }
    req.savedTokens = null;
    req.status = "running";
    req.admittedTick = this.tick;
    this.running.push(req);
    return true;
  }

  step() {
    this.tick += 1;
    this.metrics.recordStep();
    const admitted = [], decoded = [], completed = [], preempted = [];

    this.waitingQueue.sort((a, b) => b.priority - a.priority || a.submitOrder - b.submitOrder);
    const stillWaiting = [];
    for (const req of this.waitingQueue) {
      if (this.running.length < this.maxBatchSize && this._tryAdmit(req)) admitted.push(req.requestId);
      else stillWaiting.push(req);
    }
    this.waitingQueue = stillWaiting;

    for (const req of this.running.slice()) {
      if (req.status !== "running") continue;
      if (req.generatedCount < req.maxNewTokens) {
        const allTokens = this._readRequestTokens(req);
        const nextTok = this.nextTokenFn(req.requestId, allTokens, req.generatedCount);
        let tail = req.tailPageId !== null ? this.pagePool.getPage(req.tailPageId) : null;
        if (!tail || tail.tokens.length > this.pageSize) {
          if (req.tailPageId !== null) {
            req.privatePageIds.push(req.tailPageId);
            req.tailPageId = null;
          }
          const pid = this.pagePool.allocate(this.tick);
          if (pid === null) throw new Error("OOM: no physical pages available for " + req.requestId);
          req.tailPageId = pid;
          tail = this.pagePool.getPage(pid);
        }
        tail.tokens.push(nextTok);
        req.generatedCount += 1;
        decoded.push(req.requestId);
      }
      if (req.generatedCount >= req.maxNewTokens) {
        const finalTokens = this._readRequestTokens(req);
        req.fullTokens = finalTokens;
        req.outputTokens = finalTokens.slice(req.promptTokens.length);
        req.status = "completed";
        req.completedTick = this.tick;
        this.running = this.running.filter((r) => r.requestId !== req.requestId);
        this.metrics.recordCompletion();
        completed.push(req.requestId);
      }
    }

    return {
      tick: this.tick, admitted, decoded, completed, preempted,
      runningCount: this.running.length,
      waitingCount: this.waitingQueue.filter((r) => r.status === "waiting").length,
      preemptedCount: this.waitingQueue.filter((r) => r.status === "preempted").length,
    };
  }

  runUntilIdle(maxSteps = 500) {
    let steps = 0;
    while (steps < maxSteps && (this.running.length > 0 || this.waitingQueue.length > 0)) {
      this.step();
      steps += 1;
    }
    return { steps, idle: this.running.length === 0 && this.waitingQueue.length === 0, stats: this.getStats() };
  }

  getRequest(requestId) {
    const r = this.requests.get(requestId);
    if (!r) return null;
    return {
      requestId: r.requestId, tenantId: r.tenantId, priority: r.priority, status: r.status,
      promptTokens: r.promptTokens.slice(), maxNewTokens: r.maxNewTokens, generatedCount: r.generatedCount,
      outputTokens: r.outputTokens.slice(), fullTokens: r.fullTokens ? r.fullTokens.slice() : null,
      preemptionCount: r.preemptionCount, prefixHitTokens: r.prefixHitTokens,
      starvationPromoted: r.starvationPromoted, rejectReason: r.rejectReason,
      enqueuedTick: r.enqueuedTick, admittedTick: r.admittedTick, completedTick: r.completedTick,
    };
  }

  getStats() {
    const ps = this.pagePool.stats();
    return {
      tick: this.tick, totalPages: ps.totalPages, allocatedPages: ps.allocatedPages,
      freePages: ps.freePages, pinnedPages: ps.pinnedPages, cachedPages: this.radixCache.cachedPageCount(),
      runningCount: this.running.length,
      waitingCount: this.waitingQueue.filter((r) => r.status === "waiting").length,
      preemptedCount: this.waitingQueue.filter((r) => r.status === "preempted").length,
      completedCount: this.metrics.completions, abortedCount: this.metrics.aborts,
      rejectedCount: this.metrics.rejections, preemptionCount: this.metrics.preemptions,
      prefixHitTokens: this.metrics.prefixHitTokens,
    };
  }
}

module.exports = { PreemptiveScheduler, defaultNextTokenFn, MetricsTracker, healthProbe };
