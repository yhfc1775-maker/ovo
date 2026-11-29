import test from "node:test";
import assert from "node:assert/strict";

import { collectListPages } from "./collect-list-pages.ts";
import type { ApiResponse } from "./network.ts";

type Row = { id: number; name: string };

const ok = (data: Row[]): ApiResponse<Row[]> => ({
  code: 0,
  msg: "",
  data,
});

test("collectListPages returns a single short page as-is", async () => {
  const calls: Array<[number, number]> = [];
  const result = await collectListPages<Row>(async (current, size) => {
    calls.push([current, size]);
    return ok([{ id: 1, name: "a" }]);
  });

  assert.equal(result.code, 0);
  assert.deepEqual(result.data, [{ id: 1, name: "a" }]);
  assert.deepEqual(calls, [[1, 200]]);
});

test("collectListPages concatenates full pages until a short one", async () => {
  const page = (start: number, n: number): Row[] =>
    Array.from({ length: n }, (_, i) => ({ id: start + i, name: `r${start + i}` }));
  const result = await collectListPages<Row>(async (current) => {
    if (current === 1) return ok(page(1, 200));
    if (current === 2) return ok(page(201, 200));
    return ok(page(401, 3));
  });

  assert.equal(result.code, 0);
  assert.equal(result.data.length, 403);
  assert.equal(result.data[0].id, 1);
  assert.equal(result.data[402].id, 403);
});

test("collectListPages returns the first non-zero page response untouched", async () => {
  const result = await collectListPages<Row>(async (current) => {
    if (current === 1) return ok([{ id: 1, name: "a" }]);
    return { code: -2, msg: "Internal error", data: [] };
  });

  // Page 1 is short (1 < 200), so the loop stops before page 2.
  assert.equal(result.code, 0);
  assert.equal(result.data.length, 1);

  const failing = await collectListPages<Row>(async () => ({
    code: -2,
    msg: "Internal error",
    data: [],
  }));
  assert.equal(failing.code, -2);
  assert.deepEqual(failing.data, []);
});

test("collectListPages rejects a page larger than the page size", async () => {
  const result = await collectListPages<Row>(async () =>
    ok(Array.from({ length: 201 }, (_, i) => ({ id: i + 1, name: "x" }))),
  );
  assert.equal(result.code, -1);
  assert.match(result.msg, /分页响应无效/);
  assert.deepEqual(result.data, []);
});

test("collectListPages rejects a duplicate id across pages", async () => {
  const result = await collectListPages<Row>(async (current) => {
    if (current === 1) {
      return ok(Array.from({ length: 200 }, (_, i) => ({ id: i + 1, name: "x" })));
    }
    return ok([{ id: 200, name: "dup" }]);
  });
  assert.equal(result.code, -1);
  assert.match(result.msg, /发生变化/);
  assert.deepEqual(result.data, []);
});
