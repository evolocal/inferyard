package agentbench

const goldV2PagePoolJS = `"use strict";

class PhysicalPagePool {
  constructor({ totalPages, pageSize = 4 } = {}) {
    if (!Number.isInteger(totalPages) || totalPages <= 0) throw new RangeError("totalPages must be a positive integer");
    if (!Number.isInteger(pageSize) || pageSize <= 0) throw new RangeError("pageSize must be a positive integer");
    this.totalPages = totalPages;
    this.pageSize = pageSize;
    this.pages = [];
    this.freeList = [];
    for (let id = 0; id < totalPages; id++) {
      this.pages.push({ id, tokens: [], refCount: 0, pinned: 0, lastAccessTick: 0, allocated: false });
      this.freeList.push(id);
    }
  }

  _assertValidId(pageId) {
    if (!Number.isInteger(pageId) || pageId < 0 || pageId >= this.totalPages) {
      throw new RangeError("invalid pageId: " + pageId);
    }
  }

  _freePage(page) {
    page.allocated = false;
    page.refCount = 0;
    page.pinned = 0;
    page.tokens = [];
    this.freeList.push(page.id);
  }

  allocate(tick = 0) {
    if (this.freeList.length === 0) return null;
    const pageId = this.freeList.shift();
    const page = this.pages.at(pageId);
    page.allocated = true;
    page.refCount = 1;
    page.pinned = 0;
    page.tokens = [];
    page.lastAccessTick = tick;
    return pageId;
  }

  retain(pageId) {
    this._assertValidId(pageId);
    const page = this.pages.at(pageId);
    if (!page.allocated || page.refCount <= 0) throw new Error("cannot retain unallocated page " + pageId);
    page.refCount += 1;
    return page.refCount;
  }

  release(pageId) {
    this._assertValidId(pageId);
    const page = this.pages.at(pageId);
    if (!page.allocated || page.refCount <= 0) throw new Error("cannot release unallocated page " + pageId);
    page.refCount -= 1;
    if (page.refCount === 0 && page.pinned === 0) {
      this._freePage(page);
    }
    return page.refCount;
  }

  pin(pageId, tick = 0) {
    this._assertValidId(pageId);
    const page = this.pages.at(pageId);
    if (!page.allocated) throw new Error("cannot pin unallocated page " + pageId);
    page.pinned += 1;
    page.lastAccessTick = tick;
    return page.pinned;
  }

  unpin(pageId) {
    this._assertValidId(pageId);
    const page = this.pages.at(pageId);
    if (!page.allocated || page.pinned <= 0) throw new Error("cannot unpin page " + pageId);
    page.pinned -= 1;
    if (page.refCount === 0 && page.pinned === 0) {
      this._freePage(page);
    }
    return page.pinned;
  }

  getPage(pageId) {
    this._assertValidId(pageId);
    return this.pages.at(pageId);
  }

  copyPage(srcPageId, tick = 0) {
    this._assertValidId(srcPageId);
    const src = this.pages.at(srcPageId);
    if (!src.allocated) throw new Error("cannot copy unallocated page " + srcPageId);
    const dstId = this.allocate(tick);
    if (dstId === null) return null;
    this.pages.at(dstId).tokens = structuredClone(src.tokens);
    return dstId;
  }

  stats() {
    let allocatedPages = 0;
    let pinnedPages = 0;
    for (let i = 0; i < this.pages.length; i++) {
      const p = this.pages.at(i);
      if (p.allocated) {
        allocatedPages += 1;
        if (p.pinned > 0) pinnedPages += 1;
      }
    }
    return { totalPages: this.totalPages, allocatedPages, freePages: this.totalPages - allocatedPages, pinnedPages };
  }
}

module.exports = { PhysicalPagePool };
`

const goldV2RadixCacheJS = `"use strict";

function makeBlockKey(tokens) {
  if (!Array.isArray(tokens)) throw new TypeError("tokens must be an array");
  return tokens.join(",");
}

class RadixPrefixCache {
  constructor({ pagePool, pageSize = 4 } = {}) {
    if (!pagePool) throw new Error("pagePool is required");
    this.pagePool = pagePool;
    this.pageSize = pageSize;
    this.root = {
      key: null,
      pageId: null,
      parent: null,
      children: new Map(),
      pinCount: 0,
      lastAccessTick: 0,
    };
  }

  _touchAncestors(node, tick) {
    let cur = node;
    while (cur && cur !== this.root) {
      cur.lastAccessTick = tick;
      this.pagePool.getPage(cur.pageId).lastAccessTick = tick;
      cur = cur.parent;
    }
  }

  matchPrefix(promptTokens, tick = 0) {
    const matchedPages = [];
    let current = this.root;
    const fullBlocks = Math.trunc(promptTokens.length / this.pageSize);
    for (let b = 0; b < fullBlocks; b++) {
      const start = b * this.pageSize;
      const key = makeBlockKey(promptTokens.slice(start, start + this.pageSize));
      const child = current.children.get(key);
      if (!child) break;
      child.pinCount += 1;
      child.lastAccessTick = tick;
      this.pagePool.pin(child.pageId, tick);
      matchedPages.push(child.pageId);
      current = child;
    }
    return {
      matchedPages,
      matchedTokens: matchedPages.length * this.pageSize,
      deepestNode: current,
    };
  }

  insertFullPage(parentNode, pageId, tick = 0) {
    const parent = parentNode || this.root;
    const page = this.pagePool.getPage(pageId);
    if (!page.allocated || page.tokens.length !== this.pageSize) {
      throw new Error("insertFullPage requires an allocated full page of length " + this.pageSize);
    }
    this._touchAncestors(parent, tick);
    const key = makeBlockKey(page.tokens);
    const existing = parent.children.get(key);
    if (existing) {
      existing.pinCount += 1;
      existing.lastAccessTick = tick;
      this.pagePool.pin(existing.pageId, tick);
      if (existing.pageId !== pageId) {
        this.pagePool.release(pageId);
      }
      return { node: existing, reused: true, pageId: existing.pageId };
    }
    const node = {
      key,
      pageId,
      parent,
      children: new Map(),
      pinCount: 1,
      lastAccessTick: tick,
    };
    parent.children.set(key, node);
    this.pagePool.pin(pageId, tick);
    return { node, reused: false, pageId };
  }

  unpinPath(deepestNode) {
    let cur = deepestNode;
    while (cur && cur !== this.root) {
      if (cur.pinCount <= 0) {
        throw new Error("unpinPath encountered unpinned node for page " + cur.pageId);
      }
      cur.pinCount -= 1;
      this.pagePool.unpin(cur.pageId);
      cur = cur.parent;
    }
  }

  _collectEvictableLeaves(node, out) {
    if (node !== this.root && node.children.size === 0) {
      if (node.pinCount === 0) out.push(node);
      return;
    }
    node.children.forEach((child) => this._collectEvictableLeaves(child, out));
  }

  _evictNode(victim) {
    if (!victim || !victim.parent || victim.children.size > 0 || victim.pinCount > 0) return false;
    victim.parent.children.delete(victim.key);
    victim.parent = null;
    this.pagePool.release(victim.pageId);
    return true;
  }

  evictOne(tick = 0) {
    void tick;
    const leaves = [];
    this._collectEvictableLeaves(this.root, leaves);
    if (leaves.length === 0) return false;
    const sorted = leaves.toSorted((a, b) => a.lastAccessTick - b.lastAccessTick || a.pageId - b.pageId);
    return this._evictNode(sorted.at(0));
  }

  evictUntilFree(neededPages, tick = 0) {
    let evicted = 0;
    while (this.pagePool.stats().freePages < neededPages) {
      if (!this.evictOne(tick)) break;
      evicted += 1;
    }
    return evicted;
  }

  cachedPageCount() {
    let count = 0;
    const stack = [this.root];
    while (stack.length > 0) {
      const node = stack.pop();
      node.children.forEach((child) => {
        count += 1;
        stack.push(child);
      });
    }
    return count;
  }

  hasPage(pageId) {
    const stack = [this.root];
    while (stack.length > 0) {
      const node = stack.pop();
      for (const child of node.children.values()) {
        if (child.pageId === pageId) return true;
        stack.push(child);
      }
    }
    return false;
  }
}

module.exports = { RadixPrefixCache, makeBlockKey };
`
