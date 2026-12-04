import assert from "node:assert/strict";
import test from "node:test";
import { reconcile } from "../static/dom.js";

class Node_ {
  constructor(key) {
    this.dataset = key === undefined ? {} : { key };
    this.parent = null;
    this.removed = false;
  }
  get nextElementSibling() {
    const kids = this.parent.children;
    return kids[kids.indexOf(this) + 1] || null;
  }
  remove() {
    this.parent.children.splice(this.parent.children.indexOf(this), 1);
    this.parent = null;
    this.removed = true;
  }
}

class Parent {
  constructor() {
    this.children = [];
  }
  get firstElementChild() {
    return this.children[0] || null;
  }
  insertBefore(el, ref) {
    if (el.parent) el.parent.children.splice(el.parent.children.indexOf(el), 1);
    el.parent = this;
    const at = ref === null ? this.children.length : this.children.indexOf(ref);
    this.children.splice(at, 0, el);
  }
}

function run(parent, keys, made = [], updated = []) {
  reconcile(
    parent,
    keys,
    (k) => k,
    (k) => {
      made.push(k);
      return new Node_();
    },
    (el, k) => updated.push(k),
  );
  return parent.children.map((c) => c.dataset.key);
}

test("reconcile builds new keys, keeps existing nodes, and removes the ones that left", () => {
  const parent = new Parent();
  const made = [];
  assert.deepEqual(run(parent, ["a", "b", "c"], made), ["a", "b", "c"]);
  const [a, , c] = parent.children;
  const updated = [];
  assert.deepEqual(run(parent, ["a", "c", "d"], made, updated), ["a", "c", "d"]);
  assert.deepEqual(made, ["a", "b", "c", "d"]);
  assert.deepEqual(updated, ["a", "c"]);
  assert.equal(parent.children[0], a);
  assert.equal(parent.children[1], c);
});

test("reconcile reorders without rebuilding", () => {
  const parent = new Parent();
  const made = [];
  run(parent, ["a", "b", "c"], made);
  const before = [...parent.children];
  assert.deepEqual(run(parent, ["c", "a", "b"], made), ["c", "a", "b"]);
  assert.deepEqual(made, ["a", "b", "c"]);
  assert.deepEqual(parent.children, [before[2], before[0], before[1]]);
});

test("reconcile with no items empties the parent and an empty parent fills", () => {
  const parent = new Parent();
  assert.deepEqual(run(parent, []), []);
  run(parent, ["a"]);
  assert.deepEqual(run(parent, []), []);
  assert.deepEqual(run(parent, ["x", "y"]), ["x", "y"]);
});

test("a node that holds focus or an open editor is the same node after a rebuild of its neighbours", () => {
  const parent = new Parent();
  run(parent, ["41", "42", "43"]);
  const editing = parent.children[1];
  run(parent, ["40", "41", "42", "44"]);
  assert.equal(parent.children[2], editing);
  assert.equal(editing.removed, false);
});
