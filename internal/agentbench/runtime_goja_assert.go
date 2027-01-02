package agentbench

const esBuiltinAssertJS = `
(function(root) {
  function formatVal(v) {
    try {
      if (typeof v === "string") return JSON.stringify(v);
      if (typeof v === "function") return "[Function]";
      if (v instanceof RegExp) return v.toString();
      if (v instanceof Date) return "Date(" + v.toISOString() + ")";
      return JSON.stringify(v);
    } catch (_) {
      return String(v);
    }
  }

  function AssertionError(message) {
    this.name = "AssertionError";
    this.message = message || "Assertion failed";
    if (Error.captureStackTrace) {
      Error.captureStackTrace(this, AssertionError);
    } else {
      this.stack = (new Error(this.message)).stack;
    }
  }
  AssertionError.prototype = Object.create(Error.prototype);
  AssertionError.prototype.constructor = AssertionError;

  function deepStrictEqualImpl(a, b, seen) {
    if (Object.is(a, b)) return true;
    if (a === null || b === null || typeof a !== "object" || typeof b !== "object") {
      return false;
    }
    if (Object.getPrototypeOf(a) !== Object.getPrototypeOf(b)) {
      return false;
    }
    if (a instanceof Date && b instanceof Date) {
      return Object.is(a.getTime(), b.getTime());
    }
    if (a instanceof RegExp && b instanceof RegExp) {
      return a.source === b.source && a.flags === b.flags;
    }
    if (Array.isArray(a) !== Array.isArray(b)) {
      return false;
    }
    seen = seen || new Map();
    if (seen.get(a) === b) return true;
    seen.set(a, b);

    if (Array.isArray(a)) {
      if (a.length !== b.length) return false;
      for (var i = 0; i < a.length; i++) {
        if ((i in a) !== (i in b)) return false;
        if (!deepStrictEqualImpl(a[i], b[i], seen)) return false;
      }
      return true;
    }
    if (a instanceof Set && b instanceof Set) {
      if (a.size !== b.size) return false;
      var aArr = Array.from(a);
      var bArr = Array.from(b);
      for (var si = 0; si < aArr.length; si++) {
        var found = false;
        for (var sj = 0; sj < bArr.length; sj++) {
          if (deepStrictEqualImpl(aArr[si], bArr[sj], new Map(seen))) {
            found = true;
            break;
          }
        }
        if (!found) return false;
      }
      return true;
    }
    if (a instanceof Map && b instanceof Map) {
      if (a.size !== b.size) return false;
      var ok = true;
      a.forEach(function(val, key) {
        if (!ok) return;
        if (!b.has(key) || !deepStrictEqualImpl(val, b.get(key), seen)) {
          ok = false;
        }
      });
      return ok;
    }
    var keysA = Object.keys(a);
    var keysB = Object.keys(b);
    if (keysA.length !== keysB.length) return false;
    for (var k = 0; k < keysA.length; k++) {
      var key = keysA[k];
      if (!Object.prototype.hasOwnProperty.call(b, key)) return false;
      if (!deepStrictEqualImpl(a[key], b[key], seen)) return false;
    }
    return true;
  }

  function assertFn(value, message) {
    if (!value) {
      throw new AssertionError(message || ("Expected truthy value, got " + formatVal(value)));
    }
  }
  assertFn.AssertionError = AssertionError;
  assertFn.ok = assertFn;
  assertFn.strictEqual = function(actual, expected, message) {
    if (!Object.is(actual, expected)) {
      throw new AssertionError(
        (message ? message + ": " : "") +
          "Expected " + formatVal(actual) + " === " + formatVal(expected)
      );
    }
  };
  assertFn.notStrictEqual = function(actual, expected, message) {
    if (Object.is(actual, expected)) {
      throw new AssertionError(
        (message ? message + ": " : "") +
          "Expected " + formatVal(actual) + " !== " + formatVal(expected)
      );
    }
  };
  assertFn.equal = function(actual, expected, message) {
    if (actual != expected) {
      throw new AssertionError(
        (message ? message + ": " : "") +
          "Expected " + formatVal(actual) + " == " + formatVal(expected)
      );
    }
  };
  assertFn.notEqual = function(actual, expected, message) {
    if (actual == expected) {
      throw new AssertionError(
        (message ? message + ": " : "") +
          "Expected " + formatVal(actual) + " != " + formatVal(expected)
      );
    }
  };
  assertFn.deepStrictEqual = function(actual, expected, message) {
    if (!deepStrictEqualImpl(actual, expected)) {
      throw new AssertionError(
        (message ? message + ": " : "") +
          "Expected deepStrictEqual:\n  actual:   " + formatVal(actual) +
          "\n  expected: " + formatVal(expected)
      );
    }
  };
  assertFn.notDeepStrictEqual = function(actual, expected, message) {
    if (deepStrictEqualImpl(actual, expected)) {
      throw new AssertionError(
        (message ? message + ": " : "") +
          "Expected values not to be deepStrictEqual: " + formatVal(actual)
      );
    }
  };
  assertFn.match = function(string, regexp, message) {
    if (typeof string !== "string" || !(regexp instanceof RegExp) || !regexp.test(string)) {
      throw new AssertionError(
        (message ? message + ": " : "") +
          "Expected " + formatVal(string) + " to match " + String(regexp)
      );
    }
  };
  assertFn.throws = function(fn, expected, message) {
    if (typeof fn !== "function") {
      throw new TypeError("assert.throws requires a function");
    }
    var threw = false;
    var caught;
    try {
      fn();
    } catch (err) {
      threw = true;
      caught = err;
    }
    if (!threw) {
      var msg = typeof expected === "string" ? expected : message;
      throw new AssertionError(msg || "Missing expected exception");
    }
    if (expected === undefined || expected === null || typeof expected === "string") {
      return;
    }
    if (expected instanceof RegExp) {
      var text = caught && caught.message ? String(caught.message) : String(caught);
      if (!expected.test(text)) {
        throw new AssertionError(
          (message ? message + ": " : "") +
            "Thrown error " + formatVal(text) + " did not match " + String(expected)
        );
      }
      return;
    }
    if (typeof expected === "function") {
      if (caught instanceof expected) return;
      if (expected.prototype === undefined || !(expected.prototype instanceof Error)) {
        if (expected(caught) === true) return;
      }
      throw new AssertionError(
        (message ? message + ": " : "") +
          "Thrown error (" + (caught && caught.name ? caught.name : typeof caught) +
          ") did not satisfy expected constructor/validator"
      );
    }
  };
  assertFn.doesNotThrow = function(fn, message) {
    try {
      fn();
    } catch (err) {
      throw new AssertionError((message ? message + ": " : "") + "Unexpected exception: " + String(err));
    }
  };
  assertFn.fail = function(message) {
    throw new AssertionError(message || "Failed");
  };

  root.__builtinAssert = assertFn;
})(this);
`
