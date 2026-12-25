import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { ExtensionError, runVector } from "../src/x402Extensions.js";

const file = JSON.parse(readFileSync(new URL("../../../../x402/extensions/testdata/vectors.json", import.meta.url), "utf8")) as {
  vectors: { id: string; extension: string; op: string; input: unknown; ok: boolean; reason?: string; mapped?: unknown }[];
};

function canon(v: unknown): string {
  return JSON.stringify(sortKeys(v));
}

function sortKeys(v: unknown): unknown {
  if (Array.isArray(v)) return v.map(sortKeys);
  if (v && typeof v === "object") {
    const o = v as Record<string, unknown>;
    const out: Record<string, unknown> = {};
    for (const k of Object.keys(o).sort()) out[k] = sortKeys(o[k]);
    return out;
  }
  return v;
}

test("x402 extension vectors match the Go adapters", () => {
  assert.ok(file.vectors.length > 0);
  for (const v of file.vectors) {
    if (v.ok) {
      const got = runVector(v);
      if (v.mapped !== undefined) assert.equal(canon(got), canon(v.mapped), v.id);
    } else {
      assert.throws(() => runVector(v), (err: unknown) => {
        assert.ok(err instanceof ExtensionError, v.id);
        if (v.reason) assert.equal((err as ExtensionError).reason, v.reason, v.id);
        return true;
      }, v.id);
    }
  }
});
