#!/usr/bin/env python3
"""Measurements for the resilience harness (scripts/rc/chaos).

  measure.py blocks  RPC FROM TO NAMES.json [--md LABEL] [--json]
      Reads blocks FROM..TO from a node's RPC and reports block intervals,
      the round each block was decided in, and, per validator, how its
      precommit shows in each block's commit: commit, nil or absent.
  measure.py vals    RPC NAMES.json
      The validator set and each validator's share of the power.
  measure.py sample  OUT.csv INTERVAL name:rpcport:pidfile ...
      Until killed: every INTERVAL seconds one CSV row with each node's
      height, whether its RPC answered and how long it took, and its
      process's resident memory (MiB).
  measure.py stalls  SAMPLES.csv [--min SECONDS] [--from T --to T]
      From a sample file: the periods in which no node's height moved,
      each node's largest lag behind the best node, and peak memory.

NAMES.json maps a validator's consensus address (hex) to its node's name.
"""
import csv, json, sys, time, os, urllib.request
from datetime import datetime, timezone


def get(port_or_url, path, timeout=5):
    base = port_or_url if str(port_or_url).startswith("http") else f"http://127.0.0.1:{port_or_url}"
    with urllib.request.urlopen(base + path, timeout=timeout) as r:
        return json.load(r)["result"]


def ptime(s):
    # RFC 3339 with up to nanoseconds
    s = s.rstrip("Z")
    if "." in s:
        a, b = s.split(".")
        s = a + "." + (b + "000000")[:6]
    else:
        s += ".000000"
    return datetime.strptime(s, "%Y-%m-%dT%H:%M:%S.%f").replace(tzinfo=timezone.utc)


def blocks(rpc, lo, hi, names):
    """Rows for blocks lo..hi: time, proposer, round and each validator's flag.
    Block h's commit (round, signatures) is the last_commit of block h+1."""
    rows = []
    cache = {}
    def blk(h):
        if h not in cache:
            cache[h] = get(rpc, f"/block?height={h}")["block"]
        return cache[h]
    for h in range(lo, hi + 1):
        b = blk(h)
        try:
            nxt = blk(h + 1)
        except Exception:
            break
        flags = {}
        for s in nxt["last_commit"]["signatures"]:
            a = s.get("validator_address") or ""
            f = s["block_id_flag"]
            if f == 1:
                continue  # absent: no address in the entry; filled in below
            flags[names.get(a, a[:8])] = "commit" if f == 2 else "nil"
        rows.append({"height": h, "time": ptime(b["header"]["time"]), "proposer": names.get(b["header"]["proposer_address"], b["header"]["proposer_address"][:8]),
                     "round": int(nxt["last_commit"]["round"]), "flags": flags, "txs": len(b["data"]["txs"] or [])})
    return rows


def cmd_blocks(a):
    rpc, lo, hi, names = a[0], int(a[1]), int(a[2]), json.load(open(a[3]))
    label = a[a.index("--md") + 1] if "--md" in a else None
    rows = blocks(rpc, lo, hi, names)
    if len(rows) < 2:
        print("too few blocks"); return
    # The set at each height, for "absent" and the denominators.
    sets = {}
    def vset(h):
        k = h // 1  # exact; cached per height only when asked
        if k not in sets:
            v = get(rpc, f"/validators?height={h}&per_page=100")["validators"]
            sets[k] = {names.get(x["address"], x["address"][:8]): int(x["voting_power"]) for x in v}
        return sets[k]
    per = {}
    # Sets change rarely: ask at the first block and whenever a signer
    # count changes; cheap enough to ask every 10 blocks otherwise.
    cur = None
    for i, r in enumerate(rows):
        if cur is None or i % 10 == 0:
            cur = vset(r["height"])
        for n in cur:
            d = per.setdefault(n, {"commit": 0, "nil": 0, "absent": 0, "seated": 0})
            d["seated"] += 1
            d[r["flags"].get(n, "absent")] += 1
    gaps = [((rows[i + 1]["time"] - rows[i]["time"]).total_seconds(), rows[i + 1]["height"]) for i in range(len(rows) - 1)]
    mean = sum(g for g, _ in gaps) / len(gaps)
    mx = max(gaps)
    srt = sorted(g for g, _ in gaps)
    p95 = srt[int(0.95 * (len(srt) - 1))]
    late = sum(1 for r in rows if r["round"] > 0)
    maxround = max(r["round"] for r in rows)
    props = {}
    for r in rows:
        props[r["proposer"]] = props.get(r["proposer"], 0) + 1
    out = {"from": rows[0]["height"], "to": rows[-1]["height"], "blocks": len(rows), "mean_s": round(mean, 2), "p95_s": round(p95, 2),
           "max_gap_s": round(mx[0], 1), "max_gap_before": mx[1], "late_round_blocks": late, "max_round": maxround,
           "validators": per, "proposed": props, "txs": sum(r["txs"] for r in rows)}
    if "--json" in a:
        print(json.dumps(out)); return
    if label is not None:
        sig = "; ".join("%s %d/%d/%d" % (n, d["commit"], d["nil"], d["absent"]) for n, d in sorted(per.items()))
        print("| %s | %d–%d | %.2f | %.2f | %.1f | %d (max round %d) | %s |" % (label, out["from"], out["to"], mean, p95, mx[0], late, maxround, sig))
        return
    print("blocks %d-%d: %d blocks, mean %.2f s, p95 %.2f s, longest gap %.1f s (before %d); %d decided after round 0 (max round %d)" %
          (out["from"], out["to"], len(rows), mean, p95, mx[0], mx[1], late, maxround))
    for n, d in sorted(per.items()):
        s = d["seated"] or 1
        print("  %-6s commit %5.1f%%  nil %5.1f%%  absent %5.1f%%  (of %d blocks seated; proposed %d)" %
              (n, 100 * d["commit"] / s, 100 * d["nil"] / s, 100 * d["absent"] / s, d["seated"], props.get(n, 0)))


def cmd_vals(a):
    rpc, names = a[0], json.load(open(a[1]))
    v = get(rpc, "/validators?per_page=100")
    t = sum(int(x["voting_power"]) for x in v["validators"]) or 1
    print("height %s: " % v["block_height"] + "  ".join("%s %.1f%%" % (names.get(x["address"], x["address"][:8]), 100 * int(x["voting_power"]) / t)
                                                       for x in sorted(v["validators"], key=lambda x: names.get(x["address"], x["address"]))))


def rss_mib(pidfile):
    try:
        pid = open(pidfile).read().strip()
        for line in open(f"/proc/{pid}/status"):
            if line.startswith("VmRSS:"):
                return int(line.split()[1]) // 1024
    except Exception:
        pass
    return -1


def cmd_sample(a):
    out, interval, nodes = a[0], float(a[1]), [x.split(":") for x in a[2:]]
    with open(out, "a", newline="") as f:
        w = csv.writer(f)
        if f.tell() == 0:
            w.writerow(["t"] + [f"{n}_{k}" for n, _, _ in nodes for k in ("h", "ms", "rss")])
        while True:
            t0 = time.time()
            row = ["%.2f" % t0]
            for n, port, pidfile in nodes:
                t1 = time.time()
                try:
                    h = int(get(port, "/status", timeout=min(2.0, max(0.5, interval)))["sync_info"]["latest_block_height"])
                    ms = int(1000 * (time.time() - t1))
                except Exception:
                    h, ms = -1, -1
                row += [h, ms, rss_mib(pidfile)]
            w.writerow(row); f.flush()
            time.sleep(max(0.0, interval - (time.time() - t0)))


def cmd_stalls(a):
    path = a[0]
    mn = float(a[a.index("--min") + 1]) if "--min" in a else 10.0
    t_from = float(a[a.index("--from") + 1]) if "--from" in a else 0
    t_to = float(a[a.index("--to") + 1]) if "--to" in a else 1e18
    rows = [r for r in csv.DictReader(open(path)) if t_from <= float(r["t"]) <= t_to]
    if not rows:
        print("no samples"); return
    nodes = [k[:-2] for k in rows[0] if k.endswith("_h")]
    best_prev, since = None, None
    stalls = []
    lag = {n: 0 for n in nodes}; peak = {n: 0 for n in nodes}; down = {n: 0 for n in nodes}; slow = {n: 0 for n in nodes}
    for r in rows:
        t = float(r["t"])
        hs = {n: int(r[n + "_h"]) for n in nodes}
        best = max(hs.values())
        for n in nodes:
            if hs[n] >= 0 and best >= 0:
                lag[n] = max(lag[n], best - hs[n])
            else:
                down[n] += 1
            peak[n] = max(peak[n], int(r[n + "_rss"]))
            slow[n] = max(slow[n], int(r[n + "_ms"]))
        if best_prev is None or best > best_prev:
            if since is not None and t - since >= mn:
                stalls.append((since, t, best_prev))
            best_prev, since = best, t
    t = float(rows[-1]["t"])
    if since is not None and t - since >= mn:
        stalls.append((since, t, best_prev))
    span = float(rows[-1]["t"]) - float(rows[0]["t"])
    print("samples over %.0f s; no block for >= %.0f s: %d time(s)" % (span, mn, len(stalls)))
    for s, e, h in stalls:
        print("  stalled %.0f s at height %s (from +%.0f s)" % (e - s, h, s - float(rows[0]["t"])))
    for n in nodes:
        print("  %-6s largest lag %d blocks, RPC unanswered in %d sample(s), slowest answer %d ms, peak RSS %d MiB" % (n, lag[n], down[n], slow[n], peak[n]))


if __name__ == "__main__":
    cmds = {"blocks": cmd_blocks, "vals": cmd_vals, "sample": cmd_sample, "stalls": cmd_stalls}
    if len(sys.argv) < 2 or sys.argv[1] not in cmds:
        print(__doc__); sys.exit(2)
    try:
        cmds[sys.argv[1]](sys.argv[2:])
    except KeyboardInterrupt:
        pass
