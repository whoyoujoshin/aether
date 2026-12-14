import { test } from "node:test";
import assert from "node:assert/strict";
import { create, unlock, openWithKey, reseal, changePassword, WrongPassword } from "../src/vault";

const FAST = { n: 1 << 10, r: 8, p: 1 }; // the real N=2^17 is slow on purpose
const data = { accounts: [{ name: "Main", mnemonic: "abandon ".repeat(23) + "art" }] };

test("vault: seals and opens with the password", async () => {
  const { sealed, key } = await create(data, "correct horse battery", FAST);
  assert.equal(sealed.v, 1);
  assert.ok(!JSON.stringify(sealed).includes("abandon"), "no phrase in the sealed vault");
  assert.deepEqual((await unlock(sealed, "correct horse battery")).data, data);
  assert.deepEqual(await openWithKey(sealed, key), data);
});

test("vault: a wrong password or key opens nothing", async () => {
  const { sealed } = await create(data, "correct horse battery", FAST);
  await assert.rejects(unlock(sealed, "correct horse batterz"), WrongPassword);
  await assert.rejects(openWithKey(sealed, new Uint8Array(32)), WrongPassword);
});

test("vault: a short password is refused", async () => {
  await assert.rejects(create(data, "short", FAST), /at least 8/);
});

test("vault: resealing keeps the key and uses a new IV; a new password changes both", async () => {
  const { sealed, key } = await create(data, "correct horse battery", FAST);
  const more = { accounts: [...data.accounts, { name: "Two", mnemonic: "zoo ".repeat(23) + "wrong" }] };
  const again = await reseal(sealed, more, key);
  assert.notEqual(again.iv, sealed.iv);
  assert.equal(again.salt, sealed.salt);
  assert.deepEqual(await openWithKey(again, key), more);
  const moved = await changePassword(again, "correct horse battery", "a different password");
  assert.notEqual(moved.sealed.salt, again.salt);
  assert.deepEqual((await unlock(moved.sealed, "a different password")).data, more);
  await assert.rejects(unlock(moved.sealed, "correct horse battery"), WrongPassword);
});
