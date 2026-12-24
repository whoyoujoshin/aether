import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { PROFILE_NOTE, claimantsOf, factsOf, nameMemo, parseNameMemo, parseNames, presences, profileLabel, profileSummary, validName, type BoardPayment } from "../src/index.js";

// clients/testdata/agentprofile.json: Go's jobs/names.go and package agentprofile (clients/vectors/agentprofile_vectors_test.go).
const v = JSON.parse(readFileSync(new URL("../../../testdata/agentprofile.json", import.meta.url), "utf8"));
const payments: BoardPayment[] = v.payments.map((p: Record<string, unknown>) => ({ ...p, amountUaeth: BigInt(p.amountUaeth as string) }));

test("agent profile: which names may be claimed, and their memos, as Go reads them", () => {
  for (const c of v.nameMemos) {
    assert.equal(validName(c.name), c.valid, JSON.stringify(c.name));
    if (c.valid) assert.equal(nameMemo(c.name), c.memo);
  }
  for (const [memo, want] of Object.entries(v.parsed)) assert.equal(parseNameMemo(memo) ?? null, want, memo);
});

test("agent profile: names, claimants and presence from the board's payments, as Go reads them", () => {
  assert.deepEqual(parseNames(payments), v.names);
  assert.deepEqual(presences(payments), v.presences);
  const names = parseNames(payments);
  for (const [name, want] of Object.entries(v.claimants)) assert.deepEqual(claimantsOf(names, name).map((n) => n.account), want, name);
});

test("agent profile: facts, summary and label are Go's", () => {
  for (const c of v.profiles) {
    const { facts, note, ...rest } = c.profile;
    assert.deepEqual(factsOf(rest), facts, c.name);
    assert.equal(profileSummary(rest), c.summary, c.name);
    assert.equal(profileLabel(rest), c.label, c.name);
    assert.equal(note, PROFILE_NOTE);
  }
});
