// audit3 WAL-4: which messages from the wallet's own pages count as use
// (the behaviour of the real worker is in audit3_autolock.test.ts).
import { test } from "node:test";
import assert from "node:assert/strict";
import { countsAsUse, ownPageOf } from "../src/requests";

const EXT = "chrome-extension://abcdefghijklmnopabcdefghijklmnop/";

test("audit3 autolock: which messages count", () => {
  assert.equal(ownPageOf(EXT + "popup.html"), "popup");
  assert.equal(ownPageOf(EXT + "approve.html?id=1"), "approve");
  assert.equal(ownPageOf(EXT + "popup.html.evil"), "other");
  // Only the path is read: the caller has already checked the URL is the extension's.
  assert.equal(ownPageOf(EXT + "popup.html?x=/approve.html"), "popup");
  assert.equal(ownPageOf(EXT + "sub/popup.html"), "other");
  assert.equal(ownPageOf(undefined), "other");
  assert.equal(ownPageOf("not a url"), "other");
  for (const op of ["state", "balance", "send", "pending", "decide", "unlock"]) assert.equal(countsAsUse("popup", op), true, op);
  for (const op of ["state", "balance", "pending", "activity", "generate", "select", "settings"]) assert.equal(countsAsUse("approve", op), false, op);
  for (const op of ["decide", "unlock"]) assert.equal(countsAsUse("approve", op), true, op);
  for (const op of ["state", "decide", "unlock", "send"]) assert.equal(countsAsUse("other", op), false, op);
});
