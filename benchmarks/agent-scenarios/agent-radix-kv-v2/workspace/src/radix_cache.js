"use strict";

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

  matchPrefix(promptTokens, tick = 0) {
    const matchedPages = [];
    let current = this.root;
    const fullBlocks = Math.floor(promptTokens.length / this.pageSize);
    for (let b = 0; b < fullBlocks; b++) {
      const start = b * this.pageSize;
      const key = makeBlockKey(promptTokens.slice(start, start + this.pageSize));
      const child = current.children.get(key);
      if (!child) break;
      matchedPages.push(child.pageId);
      current = child;
    }
    if (current !== this.root) {
      current.pinCount += 1;
      current.lastAccessTick = tick;
      this.pagePool.pin(current.pageId, tick);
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
    const key = makeBlockKey(page.tokens);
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
      if (cur.pinCount > 0) {
        cur.pinCount -= 1;
        this.pagePool.unpin(cur.pageId);
      }
      cur = cur.parent;
    }
  }

  _collectLeaves(node, out) {
    if (node !== this.root && node.children.size === 0) {
      out.push(node);
      return;
    }
    node.children.forEach((child) => this._collectLeaves(child, out));
  }

  _evictNode(victim) {
    if (!victim || !victim.parent) return false;
    victim.parent.children.delete(victim.key);
    victim.parent = null;
    this.pagePool.release(victim.pageId);
    return true;
  }

  evictOne(tick = 0) {
    const leaves = [];
    this._collectLeaves(this.root, leaves);
    for (let i = 0; i < leaves.length; i++) {
      if (leaves[i].pinCount === 0) return this._evictNode(leaves[i]);
    }
    void tick;
    return false;
  }

  evictUntilFree(neededPages, tick = 0) {
    let evicted = 0;
    const snapshotLeaves = [];
    this._collectLeaves(this.root, snapshotLeaves);
    for (let i = 0; i < snapshotLeaves.length; i++) {
      if (this.pagePool.stats().freePages >= neededPages) break;
      const leaf = snapshotLeaves[i];
      if (leaf.pinCount === 0 && leaf.children.size === 0 && this._evictNode(leaf)) {
        evicted += 1;
      }
    }
    void tick;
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
