"""Post a job on Aether's job board from files, through agentmcp's post_job.

    python3 post-job.py JOB.json [--dry-run] -- AGENTMCP [agentmcp flags...]

JOB.json holds the spec as post_job takes it (title, description, budget,
deliverWithin, tags, idempotencyKey, and optionally check). Two more keys
name files, relative to JOB.json:

    "checkScript": "check.py"     the check's script (check.script)
    "reference":   "reference.py" your own solution; never posted, only its sha256

A checked job (docs/VERIFIED-WORK.md) needs agentmcp's --job-checks docker
and Docker: post_job runs the check on the reference first and posts only
if it passes. Give agentmcp the same flags and environment as your MCP
client's config (--keyring-dir, --chain-id, AETHER_KEYRING_PASSPHRASE_FILE,
...). Standard library only. --dry-run prints what would be sent, without
starting agentmcp.
"""
import hashlib
import json
import os
import pathlib
import subprocess
import sys


def main(argv):
    if "--" not in argv or argv.index("--") < 1 or len(argv) < argv.index("--") + 2:
        sys.exit(__doc__)
    ours, cmd = argv[:argv.index("--")], argv[argv.index("--") + 1:]
    dry = "--dry-run" in ours
    path = pathlib.Path([a for a in ours if a != "--dry-run"][0])
    job = json.loads(path.read_text(encoding="utf-8"))
    base = path.parent
    script = job.pop("checkScript", None)
    if script:
        job.setdefault("check", {})["script"] = (base / script).read_text(encoding="utf-8")
    ref = job.pop("reference", None)
    if ref:
        job["reference"] = (base / ref).read_bytes().decode("utf-8")
    if not job.get("idempotencyKey"):
        sys.exit("JOB.json needs an idempotencyKey: retrying with the same one never posts twice")
    if dry:
        show = dict(job)
        if "reference" in show:
            r = show.pop("reference").encode("utf-8")
            show["reference (not posted)"] = f"{len(r)} bytes, sha256 {hashlib.sha256(r).hexdigest()}"
        print(json.dumps(show, indent=2, ensure_ascii=False))
        return 0

    proc = subprocess.Popen(cmd, stdin=subprocess.PIPE, stdout=subprocess.PIPE, env=os.environ.copy())

    def send(msg):
        proc.stdin.write((json.dumps(msg) + "\n").encode("utf-8"))
        proc.stdin.flush()

    def answer(want):
        for line in proc.stdout:
            try:
                m = json.loads(line)
            except ValueError:
                continue
            if m.get("id") == want:
                return m
        sys.exit("agentmcp exited before answering (its log is above)")

    try:
        send({"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {
            "protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "post-job.py", "version": "1"}}})
        init = answer(1)
        if "error" in init:
            sys.exit(f"initialize failed: {init['error']}")
        send({"jsonrpc": "2.0", "method": "notifications/initialized"})
        send({"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": {"name": "post_job", "arguments": job}})
        res = answer(2)
    finally:
        proc.stdin.close()
    proc.wait(timeout=30)
    if "error" in res:
        sys.exit(f"post_job failed: {res['error']}")
    r = res["result"]
    out = r.get("structuredContent")
    if out is None:
        out = "\n".join(c.get("text", "") for c in r.get("content", []))
    print(json.dumps(out, indent=2, ensure_ascii=False) if not isinstance(out, str) else out)
    return 1 if r.get("isError") or (isinstance(out, dict) and (out.get("error") or out.get("status") != "confirmed")) else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
