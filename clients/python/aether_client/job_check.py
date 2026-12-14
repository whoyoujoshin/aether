"""Running a job's check (docs/VERIFIED-WORK.md), as Go's jobs.DockerRunner does: the poster's program in a
locked-down container (no network, read-only, every capability dropped, an unprivileged user, limited memory,
processes and CPU), the delivery and script mounted read-only. It runs someone else's code on this computer, so
the toolkit runs checks only when its owner says so (job_checks="docker")."""

import hashlib
import os
import secrets
import shutil
import subprocess
import tempfile
import threading
import time
from typing import List

from .jobs import CHECK_DELIVERY_PATH, CHECK_SCRIPT_PATH, check_error, job_hash

_OUTPUT_TAIL = 4 << 10


def docker_args(check: dict, delivery_file: str, script_file: str) -> List[str]:
    """The docker run arguments for check, with the delivery and script at these host paths."""
    args = ["run", "--rm", "--pull", "never",
            "--network", "none", "--read-only", "--tmpfs", "/tmp:rw,exec,nosuid,nodev,size=256m",
            "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
            "--pids-limit", "128", "--memory", "512m", "--memory-swap", "512m", "--cpus", "1",
            "--user", "65534:65534", "--env", f"AETHER_DELIVERY={CHECK_DELIVERY_PATH}",
            "--mount", f"type=bind,src={delivery_file},dst={CHECK_DELIVERY_PATH},readonly"]
    if script_file:
        args += ["--mount", f"type=bind,src={script_file},dst={CHECK_SCRIPT_PATH},readonly"]
    return args + ["--entrypoint", check["command"][0], check["image"]] + list(check["command"][1:])


def run_docker_check(check: dict, delivery: bytes, docker: str = "docker", pull_timeout: float = 300) -> dict:
    """Pulls check's image by digest and runs it against delivery. Returns {passed, exitCode, timedOut?,
    outputHash, output, deliveryHash, seconds}; raises when docker can't run it."""
    err = check_error(check)
    if err:
        raise ValueError(err)
    try:
        p = subprocess.run([docker, "pull", "--quiet", check["image"]], capture_output=True, timeout=pull_timeout)
    except subprocess.TimeoutExpired:
        raise RuntimeError(f"pulling {check['image']} timed out") from None
    if p.returncode != 0:
        raise RuntimeError(f"pulling {check['image']}: {(p.stdout + p.stderr)[-512:].decode('utf-8', 'replace').strip()}")

    d = tempfile.mkdtemp(prefix="aether-check-")
    try:
        os.chmod(d, 0o755)
        delivery_file = os.path.join(d, "delivery")
        with open(delivery_file, "wb") as f:
            f.write(delivery)
        os.chmod(delivery_file, 0o644)
        script_file = ""
        if check.get("script"):
            script_file = os.path.join(d, "check")
            with open(script_file, "w", encoding="utf-8") as f:
                f.write(check["script"])
            os.chmod(script_file, 0o755)
        name = "aether-check-" + secrets.token_hex(6)
        args = docker_args(check, delivery_file, script_file)
        args[2:2] = ["--name", name]
        hasher, tail, lock = hashlib.sha256(), bytearray(), threading.Lock()

        def pump(stream, hash_it):
            for chunk in iter(lambda: stream.read(4096), b""):
                with lock:
                    if hash_it:
                        hasher.update(chunk)
                    tail.extend(chunk)
                    if len(tail) > _OUTPUT_TAIL:
                        del tail[:len(tail) - _OUTPUT_TAIL]

        start = time.monotonic()
        proc = subprocess.Popen([docker] + args, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        threads = [threading.Thread(target=pump, args=(proc.stdout, True)), threading.Thread(target=pump, args=(proc.stderr, False))]
        for t in threads:
            t.start()
        timed_out = False
        try:
            code = proc.wait(timeout=check.get("timeoutSeconds") or 60)
        except subprocess.TimeoutExpired:
            timed_out = True
            proc.kill()
            proc.wait()
            subprocess.run([docker, "rm", "--force", name], capture_output=True, timeout=30)  # it may still run
            code = -1
        for t in threads:
            t.join()
        res = {"passed": False, "exitCode": code, "outputHash": hasher.hexdigest(),
               "output": bytes(tail).decode("utf-8", "replace"), "deliveryHash": job_hash(delivery),
               "seconds": round(time.monotonic() - start, 3)}
        if timed_out:
            res["timedOut"] = True
            return res
        if code == 125:
            raise RuntimeError(f"docker couldn't run the check: {res['output']}")
        res["passed"] = code == 0
        return res
    finally:
        shutil.rmtree(d, ignore_errors=True)
