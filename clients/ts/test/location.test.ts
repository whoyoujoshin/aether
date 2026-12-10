import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { locationMessage } from "../src/location.js";

// clients/testdata/location.json: the same bytes locshare.Claim.SigningBytes produces.
const file = JSON.parse(readFileSync(new URL("../../../testdata/location.json", import.meta.url), "utf8"));

test("location message matches the shared vectors", () => {
  for (const v of file.vectors as {
    name: string;
    address: string;
    action: "set" | "clear";
    precision: "country" | "city";
    country: string;
    city: string;
    timestamp: number;
    nonce: string;
    message: string;
  }[]) {
    const got = new TextDecoder().decode(locationMessage(v));
    assert.equal(got, v.message, v.name);
  }
});
