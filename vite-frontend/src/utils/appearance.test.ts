import test from "node:test";
import assert from "node:assert/strict";

import {
  applyAppearance,
  getAppearance,
  setAppearance,
} from "./appearance.ts";

// appearance.ts touches localStorage / document / window, none of which
// exist under plain node. Stub the three globals the module reads at call
// time (nothing is read at import time).
const store = new Map<string, string>();
const fakeLocalStorage = {
  getItem: (key: string) => store.get(key) ?? null,
  setItem: (key: string, value: string) => void store.set(key, value),
  removeItem: (key: string) => void store.delete(key),
};
const dataset: Record<string, string> = {};
const dispatched: string[] = [];
(globalThis as Record<string, unknown>).localStorage = fakeLocalStorage;
(globalThis as Record<string, unknown>).document = {
  documentElement: { dataset },
};
(globalThis as Record<string, unknown>).window = {
  dispatchEvent: (event: { type: string }) => {
    dispatched.push(event.type);
    return true;
  },
};

test("getAppearance defaults to default and reads flyx", () => {
  store.clear();
  assert.equal(getAppearance(), "default");
  store.set("ovo:appearance", "flyx");
  assert.equal(getAppearance(), "flyx");
  store.set("ovo:appearance", "bogus");
  assert.equal(getAppearance(), "default");
});

test("setAppearance persists flyx and removes the key for default", () => {
  store.clear();
  dispatched.length = 0;
  setAppearance("flyx");
  assert.equal(store.get("ovo:appearance"), "flyx");
  assert.equal(dataset.appearance, "flyx");
  assert.deepEqual(dispatched, ["ovo:appearance-changed"]);
  setAppearance("default");
  assert.equal(store.has("ovo:appearance"), false);
  assert.equal("appearance" in dataset, false);
});

test("applyAppearance toggles the document dataset", () => {
  store.set("ovo:appearance", "flyx");
  applyAppearance();
  assert.equal(dataset.appearance, "flyx");
  store.delete("ovo:appearance");
  applyAppearance();
  assert.equal("appearance" in dataset, false);
});
