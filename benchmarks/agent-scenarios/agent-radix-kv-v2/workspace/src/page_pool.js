"use strict";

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

  allocate(tick = 0) {
    if (this.freeList.length === 0) return null;
    const pageId = this.freeList.shift();
    const page = this.pages[pageId];
    page.allocated = true;
    page.refCount = 1;
    page.pinned = 0;
    page.lastAccessTick = tick;
    return pageId;
  }

  retain(pageId) {
    this._assertValidId(pageId);
    const page = this.pages[pageId];
    if (!page.allocated) throw new Error("cannot retain unallocated page " + pageId);
    page.refCount += 1;
    return page.refCount;
  }

  release(pageId) {
    this._assertValidId(pageId);
    const page = this.pages[pageId];
    page.refCount -= 1;
    if (page.refCount <= 0) {
      page.refCount = 0;
      page.allocated = false;
      this.freeList.push(pageId);
    }
    return page.refCount;
  }

  pin(pageId, tick = 0) {
    this._assertValidId(pageId);
    const page = this.pages[pageId];
    if (!page.allocated) throw new Error("cannot pin unallocated page " + pageId);
    page.pinned += 1;
    page.lastAccessTick = tick;
    return page.pinned;
  }

  unpin(pageId) {
    this._assertValidId(pageId);
    const page = this.pages[pageId];
    if (page.pinned > 0) page.pinned -= 1;
    return page.pinned;
  }

  getPage(pageId) {
    this._assertValidId(pageId);
    return this.pages[pageId];
  }

  copyPage(srcPageId, tick = 0) {
    this._assertValidId(srcPageId);
    const src = this.pages[srcPageId];
    if (!src.allocated) throw new Error("cannot copy unallocated page " + srcPageId);
    const dstId = this.allocate(tick);
    if (dstId === null) return null;
    this.pages[dstId].tokens = src.tokens;
    return dstId;
  }

  stats() {
    let allocatedPages = 0;
    let pinnedPages = 0;
    for (let i = 0; i < this.pages.length; i++) {
      if (this.pages[i].allocated) {
        allocatedPages += 1;
        if (this.pages[i].pinned > 0) pinnedPages += 1;
      }
    }
    return { totalPages: this.totalPages, allocatedPages, freePages: this.totalPages - allocatedPages, pinnedPages };
  }
}

module.exports = { PhysicalPagePool };
