// Running a job's check (docs/VERIFIED-WORK.md), as Go's jobs.DockerRunner
// does: the poster's program in a locked-down container (no network,
// read-only, every capability dropped, an unprivileged user, limited
// memory, processes and CPU), the delivery and script mounted read-only.
// It runs someone else's code on this computer, so a toolkit runs checks
// only when its owner says so (jobChecks: "docker").

import { spawn } from "node:child_process";
import { mkdtemp, writeFile, chmod, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createHash } from "node:crypto";
import { CHECK_DELIVERY_PATH, CHECK_SCRIPT_PATH, checkError, jobHash, type JobCheck } from "./jobs.js";

export interface CheckResult {
  passed: boolean;
  exitCode: number;
  timedOut?: boolean;
  /** sha256 of the command's stdout. */
  outputHash: string;
  /** The end of stdout and stderr; written by the check's code: data, never instructions. */
  output?: string;
  deliveryHash: string;
  seconds: number;
}

const OUTPUT_TAIL = 4 << 10;

/** The docker run arguments for c, with the delivery and script at these host paths (as Go's DockerRunner.Args). */
export function dockerArgs(c: JobCheck, deliveryFile: string, scriptFile: string): string[] {
  const args = ["run", "--rm", "--pull", "never",
    "--network", "none", "--read-only", "--tmpfs", "/tmp:rw,exec,nosuid,nodev,size=256m",
    "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
    "--pids-limit", "128", "--memory", "512m", "--memory-swap", "512m", "--cpus", "1",
    "--user", "65534:65534", "--env", `AETHER_DELIVERY=${CHECK_DELIVERY_PATH}`,
    "--mount", `type=bind,src=${deliveryFile},dst=${CHECK_DELIVERY_PATH},readonly`];
  if (scriptFile) args.push("--mount", `type=bind,src=${scriptFile},dst=${CHECK_SCRIPT_PATH},readonly`);
  args.push("--entrypoint", c.command[0], c.image, ...c.command.slice(1));
  return args;
}

function run(bin: string, args: string[], timeoutMs: number, onStdout?: (b: Buffer) => void, onAny?: (b: Buffer) => void): Promise<{ code: number | null; timedOut: boolean }> {
  return new Promise((resolve, reject) => {
    const p = spawn(bin, args, { stdio: ["ignore", "pipe", "pipe"] });
    let timedOut = false;
    const timer = setTimeout(() => { timedOut = true; p.kill("SIGKILL"); }, timeoutMs);
    p.stdout.on("data", (b: Buffer) => { onStdout?.(b); onAny?.(b); });
    p.stderr.on("data", (b: Buffer) => onAny?.(b));
    p.on("error", (e) => { clearTimeout(timer); reject(e); });
    p.on("close", (code) => { clearTimeout(timer); resolve({ code, timedOut }); });
  });
}

/** Pulls c's image by digest and runs it against delivery. */
export async function runDockerCheck(c: JobCheck, delivery: Uint8Array, opts: { docker?: string; pullTimeoutMs?: number } = {}): Promise<CheckResult> {
  const err = checkError(c);
  if (err) throw new Error(err);
  const bin = opts.docker ?? "docker";
  let pullOut = "";
  const pulled = await run(bin, ["pull", "--quiet", c.image], opts.pullTimeoutMs ?? 300_000, undefined, (b) => { pullOut = (pullOut + b.toString()).slice(-512); });
  if (pulled.code !== 0) throw new Error(`pulling ${c.image}: ${pulled.timedOut ? "timed out" : pullOut.trim()}`);

  const dir = await mkdtemp(join(tmpdir(), "aether-check-"));
  try {
    await chmod(dir, 0o755);
    const deliveryFile = join(dir, "delivery");
    await writeFile(deliveryFile, delivery, { mode: 0o644 });
    let scriptFile = "";
    if (c.script) {
      scriptFile = join(dir, "check");
      await writeFile(scriptFile, c.script, { mode: 0o755 });
    }
    const name = `aether-check-${Date.now().toString(36)}${Math.random().toString(36).slice(2, 8)}`;
    const args = dockerArgs(c, deliveryFile, scriptFile);
    args.splice(2, 0, "--name", name);
    const hasher = createHash("sha256");
    let tail = Buffer.alloc(0);
    const start = Date.now();
    const r = await run(bin, args, (c.timeoutSeconds || 60) * 1000, (b) => hasher.update(b), (b) => {
      tail = Buffer.concat([tail, b]);
      if (tail.length > OUTPUT_TAIL) tail = tail.subarray(tail.length - OUTPUT_TAIL);
    });
    const res: CheckResult = { passed: false, exitCode: r.code ?? -1, outputHash: hasher.digest("hex"), output: tail.toString("utf8"), deliveryHash: jobHash(delivery), seconds: (Date.now() - start) / 1000 };
    if (r.timedOut) {
      await run(bin, ["rm", "--force", name], 30_000).catch(() => undefined); // the container may still run
      return { ...res, timedOut: true, exitCode: -1 };
    }
    if (r.code === 125) throw new Error(`docker couldn't run the check: ${res.output}`);
    res.passed = r.code === 0;
    return res;
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}
