import { createContext, useContext, useEffect, useState, type ReactNode } from "react";
import { api, type Liveness } from "../api";
import { int } from "../format";

// Whether the chain is making blocks. During the halt at 134,248
// (2026-12-11) every page kept showing the last blocks before it, the
// Validators page every validator "active", and nothing said no block had
// come for an hour. One poll serves the banner and any page that asks.

const Ctx = createContext<Liveness | null>(null);

const POLL_MS = 20_000;

export function LivenessProvider({ children }: { children: ReactNode }) {
  const [live, setLive] = useState<Liveness | null>(null);
  useEffect(() => {
    let stop = false;
    const read = () =>
      api
        .liveness()
        .then((l) => !stop && setLive(l))
        .catch(() => {}); // an explorer that can't reach its node shows no banner, not a false one
    read();
    const id = setInterval(read, POLL_MS);
    return () => {
      stop = true;
      clearInterval(id);
    };
  }, []);
  return <Ctx.Provider value={live}>{children}</Ctx.Provider>;
}

/** The latest liveness report, or null before the first. */
export function useLiveness(): Liveness | null {
  return useContext(Ctx);
}

function ago(secs: number): string {
  if (secs < 120) return `${secs} seconds`;
  const m = Math.floor(secs / 60);
  if (m < 120) return `${m} minutes`;
  const h = Math.floor(m / 60);
  return `${h} h ${m % 60} min`;
}

function localTime(iso: string): string {
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? iso : d.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "medium" });
}

export function HaltBanner() {
  const live = useLiveness();
  if (!live || (!live.stalled && !live.nodeBehind)) return null;
  if (live.nodeBehind) {
    return (
      <div className="halt-banner halt-banner-soft" role="status">
        This explorer's node is still syncing (at block {int(live.height)}), so what it shows may be behind the chain.
      </div>
    );
  }
  return (
    <div className="halt-banner" role="alert">
      <strong>No new block for {ago(live.secondsSinceBlock)}.</strong> The chain has stopped at block{" "}
      {int(live.height)} ({localTime(live.latestBlockTime)}). Blocks resume when validators holding over two-thirds of the
      voting power are online again; nothing sent now is final until then. Pages show the chain as of that block.
    </div>
  );
}
