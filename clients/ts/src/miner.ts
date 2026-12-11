import { hexToBytes } from "@noble/hashes/utils.js";
import { first, readFields, text } from "./proto.js";
import { addressBytes, type Key } from "./keys.js";
import { belowTarget, headerBytes, headerFor, msgSubmitPoW, nonceOffset, powHash, setNonce, targetHex, type MiningHeader, type Work } from "./pow.js";
import type { AetherClient } from "./client.js";

// A miner for an agent's own account (the Go agentmcp's start_mining, in
// TypeScript): it reads work from the node over RPC (its latest block and
// x/pow's difficulty), hashes headers with scrypt on this thread in short
// slices so the event loop stays free, and sends each find as a fee-free
// MsgSubmitPoW from the account, through the client so its payments and
// its finds never collide on the account's sequence. One find is on its
// way at a time; a newer one replaces any waiting.
//
// It hashes about 2,000 headers a second (@noble/hashes' scrypt). On
// aether-1 the difficulty is about 100 million (December 2026), so a find
// takes about 14 hours on average; on a devnet it takes seconds.

export type SubmissionStatus = "waiting" | "sending" | "pending" | "accepted" | "refused" | "dropped";

export interface Submission {
  height: number;
  nonce: string;
  at: number;
  status: SubmissionStatus;
  hash?: string;
  reason?: string;
}

export interface MiningStatus {
  running: boolean;
  address: string;
  /** hashes since start */
  hashes: number;
  /** hashes a second, over the last ~10 s */
  rate: number;
  height: number;
  difficulty: string;
  finds: number;
  accepted: number;
  /** expected seconds to a find at this rate */
  expectedSecondsPerFind?: number;
  submissions: Submission[];
  error?: string;
}

const DIFFICULTY_PATH = "/aether.pow.v1.Query/Difficulty";
const WORK_EVERY_MS = 5_000;
const SLICE = 32; // hashes between yields to the event loop
const RECENCY_WINDOW = 60;

/** Reads work from the node: its latest block and x/pow's difficulty now. */
export async function readWork(client: AetherClient): Promise<Work> {
  const b = await client.rpc.call<{ block_id: { hash: string }; block: { header: { height: string; chain_id: string } } }>("block");
  const d = text(first(readFields(await client.rpc.abciQuery(DIFFICULTY_PATH, new Uint8Array())), 1)?.bytes);
  if (!/^\d+$/.test(d) || !b.block_id?.hash) throw new Error("the node gave no usable mining work");
  return {
    chainId: b.block.header.chain_id,
    height: Number(b.block.header.height),
    hash: b.block_id.hash.toLowerCase(),
    difficulty: d,
    recencyWindow: RECENCY_WINDOW,
    target: targetHex(BigInt(d)),
  };
}

/** Why the chain refused a submission, in a few words. */
export function refusalReason(log: string): string {
  if (/already been accepted at height/.test(log)) return "another miner's find took this block";
  if (/blocks behind current height/.test(log)) return "too late: the block it was mined on is too old";
  if (/exact mining header has already been accepted/.test(log)) return "already submitted";
  if (/below required difficulty/.test(log)) return "difficulty went up before it landed";
  return log.length > 160 ? log.slice(0, 160) + "…" : log;
}

export class Miner {
  private running = false;
  private work?: Work;
  private targetBytes: Uint8Array = new Uint8Array(32);
  private header?: MiningHeader;
  private bytes: Uint8Array = new Uint8Array();
  private offset = 0;
  private nonce = 0n;
  private hashes = 0;
  private samples: { t: number; n: number }[] = [];
  private finds = 0;
  private accepted = 0;
  private subs: Submission[] = [];
  private queued?: { h: MiningHeader; sub: Submission };
  private sending = false;
  private error?: string;
  private workTimer?: ReturnType<typeof setInterval>;

  constructor(
    private readonly client: AetherClient,
    private readonly key: Key,
  ) {}

  get isRunning(): boolean {
    return this.running;
  }

  /** Starts mining; resolves once the first work is read (and throws if it can't be). */
  async start(): Promise<void> {
    if (this.running) return;
    await this.refresh();
    this.running = true;
    this.workTimer = setInterval(() => void this.refresh().catch((e) => (this.error = (e as Error).message)), WORK_EVERY_MS);
    void this.loop();
  }

  stop(): void {
    this.running = false;
    if (this.workTimer) clearInterval(this.workTimer);
    this.workTimer = undefined;
  }

  status(): MiningStatus {
    const rate = this.rate();
    const s: MiningStatus = {
      running: this.running, address: this.key.address, hashes: this.hashes, rate, height: this.work?.height ?? 0,
      difficulty: this.work?.difficulty ?? "", finds: this.finds, accepted: this.accepted, submissions: this.subs.map((x) => ({ ...x })),
    };
    if (this.running && rate > 0 && this.work) s.expectedSecondsPerFind = Math.round(Number(this.work.difficulty) / rate);
    if (this.error) s.error = this.error;
    return s;
  }

  private rate(): number {
    const a = this.samples[0];
    const b = this.samples[this.samples.length - 1];
    if (!a || !b || b.t - a.t < 500) return 0;
    return ((b.n - a.n) * 1000) / (b.t - a.t);
  }

  private async refresh(): Promise<void> {
    const w = await readWork(this.client);
    this.error = undefined;
    if (this.work && w.height === this.work.height && w.difficulty === this.work.difficulty) return;
    this.work = w;
    this.targetBytes = hexToBytes(w.target);
    this.header = headerFor(w, addressBytes(this.key.address), Math.floor(Date.now() / 1000));
    this.bytes = headerBytes(this.header);
    this.offset = nonceOffset(this.header);
    // A random start, so two miners for one account don't hash the same nonces.
    const r = crypto.getRandomValues(new Uint32Array(2));
    this.nonce = (BigInt(r[0]) << 32n) | BigInt(r[1]);
  }

  private async loop(): Promise<void> {
    while (this.running) {
      if (this.header) {
        for (let i = 0; i < SLICE; i++) {
          setNonce(this.bytes, this.offset, this.nonce);
          const h = powHash(this.bytes);
          this.hashes++;
          if (belowTarget(h, this.targetBytes)) this.found({ ...this.header, nonce: this.nonce });
          this.nonce = BigInt.asUintN(64, this.nonce + 1n);
        }
        const now = Date.now();
        this.samples.push({ t: now, n: this.hashes });
        while (this.samples.length > 2 && now - this.samples[0].t > 10_000) this.samples.shift();
      }
      await new Promise((r) => setTimeout(r, 0));
    }
  }

  private found(h: MiningHeader): void {
    this.finds++;
    const sub: Submission = { height: Number(h.height), nonce: h.nonce.toString(), at: Date.now(), status: "waiting" };
    if (this.queued) {
      this.queued.sub.status = "dropped";
      this.queued.sub.reason = "a newer find replaced it while another was on its way";
    }
    this.queued = { h, sub };
    this.subs.unshift(sub);
    if (this.subs.length > 20) this.subs.length = 20;
    if (!this.sending) void this.pump();
  }

  private async pump(): Promise<void> {
    this.sending = true;
    while (this.queued) {
      const { h, sub } = this.queued;
      this.queued = undefined;
      await this.submit(h, sub);
    }
    this.sending = false;
  }

  private async submit(h: MiningHeader, sub: Submission): Promise<void> {
    sub.status = "sending";
    try {
      const r = await this.client.signAndBroadcast(this.key, [msgSubmitPoW(this.key.address, h)], { noFee: true });
      sub.hash = r.hash;
      if (r.status === "failed") {
        sub.status = "refused";
        sub.reason = refusalReason(r.log);
        return;
      }
      sub.status = "pending";
      const tx = await this.client.waitForTransaction(r.hash, 90_000, 3_000);
      if (tx.status === "confirmed") {
        sub.status = "accepted";
        this.accepted++;
      } else if (tx.status === "failed") {
        sub.status = "refused";
        sub.reason = refusalReason(tx.log ?? "");
      } else {
        sub.status = "refused";
        sub.reason = "not in a block after a minute and a half";
      }
    } catch (e) {
      sub.status = "refused";
      sub.reason = (e as Error).message;
    }
  }
}

