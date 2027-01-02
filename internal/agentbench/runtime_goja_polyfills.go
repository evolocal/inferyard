package agentbench

const esPolyfillJS = `
(function(root) {
  if (typeof root.globalThis === "undefined") {
    root.globalThis = root;
  }

  if (typeof Math.trunc !== "function") {
    Math.trunc = function(v) {
      v = Number(v);
      if (isNaN(v) || v === 0 || !isFinite(v)) return v;
      return v < 0 ? Math.ceil(v) : Math.floor(v);
    };
  }

  if (typeof Object.fromEntries !== "function") {
    Object.defineProperty(Object, "fromEntries", {
      value: function(iterable) {
        if (iterable === null || iterable === undefined) {
          throw new TypeError("Object.fromEntries requires an iterable");
        }
        var out = {};
        var arr = Array.from(iterable);
        for (var i = 0; i < arr.length; i++) {
          var pair = arr[i];
          if (pair === null || (typeof pair !== "object" && typeof pair !== "function")) {
            throw new TypeError("Iterator value is not an entry object");
          }
          out[pair[0]] = pair[1];
        }
        return out;
      },
      writable: true,
      enumerable: false,
      configurable: true
    });
  }

  if (typeof Array.prototype.flat !== "function") {
    Object.defineProperty(Array.prototype, "flat", {
      value: function(depth) {
        var d = depth === undefined ? 1 : Number(depth);
        if (isNaN(d)) d = 0;
        var out = [];
        function flatten(arr, curDepth) {
          for (var i = 0; i < arr.length; i++) {
            if (!(i in arr)) continue;
            var item = arr[i];
            if (Array.isArray(item) && curDepth > 0) {
              flatten(item, curDepth - 1);
            } else {
              out.push(item);
            }
          }
        }
        flatten(this, d);
        return out;
      },
      writable: true,
      enumerable: false,
      configurable: true
    });
  }

  if (typeof Array.prototype.flatMap !== "function") {
    Object.defineProperty(Array.prototype, "flatMap", {
      value: function(callback, thisArg) {
        if (typeof callback !== "function") {
          throw new TypeError("callback must be a function");
        }
        var out = [];
        for (var i = 0; i < this.length; i++) {
          if (!(i in this)) continue;
          var mapped = callback.call(thisArg, this[i], i, this);
          if (Array.isArray(mapped)) {
            for (var j = 0; j < mapped.length; j++) {
              if (j in mapped) out.push(mapped[j]);
            }
          } else {
            out.push(mapped);
          }
        }
        return out;
      },
      writable: true,
      enumerable: false,
      configurable: true
    });
  }

  if (typeof Object.hasOwn !== "function") {
    Object.defineProperty(Object, "hasOwn", {
      value: function(obj, prop) {
        if (obj === null || obj === undefined) {
          throw new TypeError("Cannot convert undefined or null to object");
        }
        return Object.prototype.hasOwnProperty.call(Object(obj), prop);
      },
      writable: true,
      enumerable: false,
      configurable: true
    });
  }

  if (typeof Array.prototype.at !== "function") {
    Object.defineProperty(Array.prototype, "at", {
      value: function(n) {
        var len = this.length >>> 0;
        var k = Math.trunc(n) || 0;
        if (k < 0) k += len;
        if (k < 0 || k >= len) return undefined;
        return this[k];
      },
      writable: true,
      enumerable: false,
      configurable: true
    });
  }

  if (typeof Array.prototype.toSorted !== "function") {
    Object.defineProperty(Array.prototype, "toSorted", {
      value: function(compareFn) {
        if (compareFn !== undefined && typeof compareFn !== "function") {
          throw new TypeError("compareFn must be a function");
        }
        var copy = Array.prototype.slice.call(this);
        return compareFn ? copy.sort(compareFn) : copy.sort();
      },
      writable: true,
      enumerable: false,
      configurable: true
    });
  }

  if (typeof Array.prototype.toReversed !== "function") {
    Object.defineProperty(Array.prototype, "toReversed", {
      value: function() {
        return Array.prototype.slice.call(this).reverse();
      },
      writable: true,
      enumerable: false,
      configurable: true
    });
  }

  if (typeof Array.prototype.findLast !== "function") {
    Object.defineProperty(Array.prototype, "findLast", {
      value: function(predicate, thisArg) {
        if (typeof predicate !== "function") {
          throw new TypeError("predicate must be a function");
        }
        for (var i = this.length - 1; i >= 0; i--) {
          var val = this[i];
          if (predicate.call(thisArg, val, i, this)) {
            return val;
          }
        }
        return undefined;
      },
      writable: true,
      enumerable: false,
      configurable: true
    });
  }

  if (typeof Array.prototype.findLastIndex !== "function") {
    Object.defineProperty(Array.prototype, "findLastIndex", {
      value: function(predicate, thisArg) {
        if (typeof predicate !== "function") {
          throw new TypeError("predicate must be a function");
        }
        for (var i = this.length - 1; i >= 0; i--) {
          if (predicate.call(thisArg, this[i], i, this)) {
            return i;
          }
        }
        return -1;
      },
      writable: true,
      enumerable: false,
      configurable: true
    });
  }

  if (typeof String.prototype.replaceAll !== "function") {
    Object.defineProperty(String.prototype, "replaceAll", {
      value: function(searchValue, replaceValue) {
        if (this === null || this === undefined) {
          throw new TypeError("String.prototype.replaceAll called on null or undefined");
        }
        var str = String(this);
        if (searchValue instanceof RegExp) {
          if (!searchValue.global) {
            throw new TypeError("String.prototype.replaceAll called with a non-global RegExp argument");
          }
          return str.replace(searchValue, replaceValue);
        }
        var search = String(searchValue);
        if (search === "") {
          var parts = str.split("");
          if (typeof replaceValue === "function") {
            var out = replaceValue("", 0, str);
            for (var i = 0; i < parts.length; i++) {
              out += parts[i] + replaceValue("", i + 1, str);
            }
            return out;
          }
          var repStr = String(replaceValue);
          return repStr + parts.join(repStr) + repStr;
        }
        if (typeof replaceValue === "function") {
          var result = "";
          var pos = 0;
          var idx;
          while ((idx = str.indexOf(search, pos)) !== -1) {
            result += str.slice(pos, idx) + String(replaceValue(search, idx, str));
            pos = idx + search.length;
          }
          return result + str.slice(pos);
        }
        return str.split(search).join(String(replaceValue));
      },
      writable: true,
      enumerable: false,
      configurable: true
    });
  }

  if (typeof root.structuredClone !== "function") {
    root.structuredClone = function structuredClone(value) {
      var seen = new WeakMap();
      function clone(v) {
        if (v === null || typeof v !== "object") {
          return v;
        }
        if (seen.has(v)) {
          return seen.get(v);
        }
        if (v instanceof Date) {
          return new Date(v.getTime());
        }
        if (v instanceof RegExp) {
          return new RegExp(v.source, v.flags);
        }
        if (Array.isArray(v)) {
          var arr = new Array(v.length);
          seen.set(v, arr);
          for (var i = 0; i < v.length; i++) {
            if (i in v) {
              arr[i] = clone(v[i]);
            }
          }
          return arr;
        }
        if (v instanceof Map) {
          var m = new Map();
          seen.set(v, m);
          v.forEach(function(val, key) {
            m.set(clone(key), clone(val));
          });
          return m;
        }
        if (v instanceof Set) {
          var s = new Set();
          seen.set(v, s);
          v.forEach(function(val) {
            s.add(clone(val));
          });
          return s;
        }
        if (ArrayBuffer.isView(v)) {
          var copyBuf = v.buffer.slice(v.byteOffset, v.byteOffset + v.byteLength);
          return new v.constructor(copyBuf);
        }
        if (v instanceof ArrayBuffer) {
          return v.slice(0);
        }
        var proto = Object.getPrototypeOf(v);
        var out = proto === null ? Object.create(null) : {};
        seen.set(v, out);
        var keys = Object.keys(v);
        for (var j = 0; j < keys.length; j++) {
          var k = keys[j];
          out[k] = clone(v[k]);
        }
        return out;
      }
      return clone(value);
    };
  }
})(this);
`
