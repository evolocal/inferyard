package agentbench

const goldV2SchedulerJS = `"use strict";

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

  _isUrgent(req) {
    if (req.starvationPromoted) return true;
    if (req.status === "waiting" || req.status === "preempted") {
      return this.tick - req.enqueuedTick >= this.starvationTicks;
    }
    return false;
  }

  _compareRank(a, b) {
    const ua = this._isUrgent(a);
    const ub = this._isUrgent(b);
    if (ua !== ub) return ua ? -1 : 1;
    if (ua) {
      return a.enqueuedTick - b.enqueuedTick || b.priority - a.priority || a.submitOrder - b.submitOrder;
    }
    return b.priority - a.priority || a.enqueuedTick - b.enqueuedTick || a.submitOrder - b.submitOrder;
  }

  submit(spec) {
    if (!spec || typeof spec !== "object") return { accepted: false, reason: "invalid_request" };
    if (!Object.hasOwn(spec, "requestId") || typeof spec.requestId !== "string" || spec.requestId.trim() === "") {
      return { accepted: false, reason: "invalid_request" };
    }
    const { requestId, tenantId = "default", priority = 0, promptTokens, maxNewTokens } = spec;
    if (this.requests.has(requestId)) return { accepted: false, reason: "duplicate_request_id" };
    if (!Array.isArray(promptTokens) || promptTokens.length === 0) return { accepted: false, reason: "invalid_request" };
    for (let i = 0; i < promptTokens.length; i++) {
      if (!Number.isInteger(promptTokens[i])) return { accepted: false, reason: "invalid_request" };
    }
    if (!Number.isInteger(maxNewTokens) || maxNewTokens < 0) return { accepted: false, reason: "invalid_request" };

    const peakPages = Math.ceil((promptTokens.length + maxNewTokens) / this.pageSize);
    const req = {
      requestId, tenantId: String(tenantId), priority: Number.isFinite(priority) ? priority : 0,
      promptTokens: structuredClone(promptTokens), maxNewTokens, status: "waiting",
      submitOrder: this.nextSubmitOrder++, submitTick: this.tick, enqueuedTick: this.tick,
      admittedTick: null, completedTick: null, lastPreemptedTick: -1, starvationPromoted: false,
      rejectReason: null, generatedCount: 0, preemptionCount: 0, prefixHitTokens: 0, savedTokens: null,
      radixNode: this.radixCache.root, cachedPageIds: [], privatePageIds: [], tailPageId: null,
      outputTokens: [], fullTokens: null,
    };
    if (peakPages > this.totalPages) {
      req.status = "rejected";
      req.rejectReason = "oom_exceeds_pool";
      this.requests.set(requestId, req);
      this.metrics.recordRejection();
      return { accepted: false, reason: "oom_exceeds_pool" };
    }
    this.requests.set(requestId, req);
    this.waitingQueue.push(req);
    this.metrics.recordSubmit();
    return { accepted: true, requestId };
  }

  _releaseRunningPages(req) {
    if (req.tailPageId !== null) {
      this.pagePool.release(req.tailPageId);
      req.tailPageId = null;
    }
    for (const pid of req.privatePageIds) this.pagePool.release(pid);
    req.privatePageIds = [];
    if (req.radixNode && req.radixNode !== this.radixCache.root) {
      this.radixCache.unpinPath(req.radixNode);
    }
    req.radixNode = this.radixCache.root;
    req.cachedPageIds = [];
  }

  abort(requestId) {
    const req = this.requests.get(requestId);
    if (!req) return { aborted: false, reason: "not_found" };
    if (req.status === "completed") return { aborted: false, reason: "already_completed" };
    if (req.status === "rejected") return { aborted: false, reason: "already_rejected" };
    if (req.status === "aborted") return { aborted: true, alreadyAborted: true };
    if (req.status === "running") {
      this._releaseRunningPages(req);
      this.running = this.running.filter((r) => r.requestId !== requestId);
    } else {
      this.waitingQueue = this.waitingQueue.filter((r) => r.requestId !== requestId);
    }
    req.savedTokens = null;
    req.status = "aborted";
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

  _simulateReclaimablePages(victims) {
    let directFree = 0;
    const pinDrop = new Map();
    for (const v of victims) {
      if (v.tailPageId !== null) directFree += 1;
      directFree += v.privatePageIds.length;
      let cur = v.radixNode;
      while (cur && cur !== this.radixCache.root) {
        pinDrop.set(cur, (pinDrop.get(cur) || 0) + 1);
        cur = cur.parent;
      }
    }
    const simChildren = new Map();
    const simPin = new Map();
    const stack = [this.radixCache.root];
    const allNodes = [];
    while (stack.length > 0) {
      const n = stack.pop();
      if (n !== this.radixCache.root) {
        allNodes.push(n);
        simChildren.set(n, n.children.size);
        simPin.set(n, Math.max(0, n.pinCount - (pinDrop.get(n) || 0)));
      }
      n.children.forEach((child) => stack.push(child));
    }
    const evicted = new Set();
    let changed = true;
    while (changed) {
      changed = false;
      for (const n of allNodes) {
        if (evicted.has(n)) continue;
        if (simPin.get(n) === 0 && simChildren.get(n) === 0) {
          evicted.add(n);
          changed = true;
          if (n.parent && n.parent !== this.radixCache.root) {
            simChildren.set(n.parent, simChildren.get(n.parent) - 1);
          }
        }
      }
    }
    return directFree + evicted.size;
  }

  _preemptRunning(victim, preemptedOut) {
    victim.savedTokens = this._readRequestTokens(victim);
    this._releaseRunningPages(victim);
    victim.status = "preempted";
    victim.enqueuedTick = this.tick;
    victim.lastPreemptedTick = this.tick;
    victim.preemptionCount += 1;
    this.metrics.recordPreemption();
    this.running = this.running.filter((r) => r.requestId !== victim.requestId);
    this.waitingQueue.push(victim);
    if (preemptedOut) preemptedOut.push(victim.requestId);
  }

  _tryAdmit(req, preemptedOut) {
    if (req.lastPreemptedTick === this.tick) return false;
    const tokens = req.savedTokens || req.promptTokens;
    const match = this.radixCache.matchPrefix(tokens, this.tick);
    const remaining = tokens.slice(match.matchedTokens);
    const neededPages = Math.ceil(remaining.length / this.pageSize);
    this.radixCache.evictUntilFree(neededPages, this.tick);

    if (this.running.length >= this.maxBatchSize || this.pagePool.stats().freePages < neededPages) {
      const eligibleVictims = this.running
        .filter((v) => this._compareRank(req, v) < 0)
        .toSorted((a, b) => this._compareRank(b, a));
      let chosenCount = -1;
      for (let k = 1; k <= eligibleVictims.length; k++) {
        if (this.running.length - k >= this.maxBatchSize) continue;
        const reclaim = this._simulateReclaimablePages(eligibleVictims.slice(0, k));
        if (this.pagePool.stats().freePages + reclaim >= neededPages) {
          chosenCount = k;
          break;
        }
      }
      if (chosenCount < 0) {
        this.radixCache.unpinPath(match.deepestNode);
        return false;
      }
      for (let i = 0; i < chosenCount; i++) {
        this._preemptRunning(eligibleVictims[i], preemptedOut);
        this.radixCache.evictUntilFree(neededPages, this.tick);
        if (this.running.length < this.maxBatchSize && this.pagePool.stats().freePages >= neededPages) break;
      }
      if (this.running.length >= this.maxBatchSize || this.pagePool.stats().freePages < neededPages) {
        this.radixCache.unpinPath(match.deepestNode);
        return false;
      }
    }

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

    if (this._isUrgent(req)) req.starvationPromoted = true;
    req.prefixHitTokens += match.matchedTokens;
    this.metrics.recordPrefixHits(match.matchedTokens);
    req.savedTokens = null;
    req.status = "running";
    req.admittedTick = this.tick;
    this.running.push(req);
    return true;
  }

  _ensureTailPageForDecode(req, preemptedOut) {
    if (req.tailPageId !== null) {
      const cur = this.pagePool.getPage(req.tailPageId);
      if (cur.tokens.length < this.pageSize && cur.refCount === 1 && cur.pinned === 0 && !this.radixCache.hasPage(req.tailPageId)) {
        return true;
      }
    }
    this.radixCache.evictUntilFree(1, this.tick);
    while (this.pagePool.stats().freePages < 1) {
      const victims = this.running
        .filter((v) => v.requestId !== req.requestId && this._compareRank(req, v) <= 0)
        .toSorted((a, b) => this._compareRank(b, a));
      if (victims.length === 0) {
        this._preemptRunning(req, preemptedOut);
        return false;
      }
      this._preemptRunning(victims.at(0), preemptedOut);
      this.radixCache.evictUntilFree(1, this.tick);
    }
    if (req.tailPageId !== null) {
      const dst = this.pagePool.copyPage(req.tailPageId, this.tick);
      this.pagePool.release(req.tailPageId);
      req.tailPageId = dst;
      return true;
    }
    req.tailPageId = this.pagePool.allocate(this.tick);
    return true;
  }

  step() {
    this.tick += 1;
    this.metrics.recordStep();
    const admitted = [], decoded = [], completed = [], preempted = [];

    const candidates = this.waitingQueue.toSorted((a, b) => this._compareRank(a, b));
    for (const req of candidates) {
      if (req.status !== "waiting" && req.status !== "preempted") continue;
      if (this._tryAdmit(req, preempted)) {
        this.waitingQueue = this.waitingQueue.filter((r) => r.requestId !== req.requestId);
        admitted.push(req.requestId);
      }
    }

    const decodeOrder = this.running.toSorted((a, b) => this._compareRank(a, b));
    for (const req of decodeOrder) {
      if (req.status !== "running") continue;
      if (req.generatedCount < req.maxNewTokens) {
        const allTokens = this._readRequestTokens(req);
        const nextTok = this.nextTokenFn(req.requestId, allTokens, req.generatedCount);
        if (!this._ensureTailPageForDecode(req, preempted)) continue;
        const tail = this.pagePool.getPage(req.tailPageId);
        tail.tokens.push(nextTok);
        req.generatedCount += 1;
        decoded.push(req.requestId);
        if (tail.tokens.length === this.pageSize) {
          const ins = this.radixCache.insertFullPage(req.radixNode, req.tailPageId, this.tick);
          req.radixNode = ins.node;
          req.cachedPageIds.push(ins.pageId);
          req.tailPageId = null;
        }
      }
      if (req.generatedCount >= req.maxNewTokens) {
        const finalTokens = this._readRequestTokens(req);
        req.fullTokens = finalTokens;
        req.outputTokens = finalTokens.slice(req.promptTokens.length);
        if (req.tailPageId !== null) {
          const tail = this.pagePool.getPage(req.tailPageId);
          if (tail.tokens.length === this.pageSize) {
            const ins = this.radixCache.insertFullPage(req.radixNode, req.tailPageId, this.tick);
            req.radixNode = ins.node;
            req.cachedPageIds.push(ins.pageId);
          } else {
            this.pagePool.release(req.tailPageId);
          }
          req.tailPageId = null;
        }
        this.radixCache.unpinPath(req.radixNode);
        req.radixNode = this.radixCache.root;
        req.cachedPageIds = [];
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
`
