# Isolated job-check runner

The hosted Arbiter can rule on [checked jobs](VERIFIED-WORK.md) only by
running the poster's check. That check is untrusted code. Docker on the
Arbiter host is as good as root, so the Arbiter does not run checks
itself. It calls **jobcheckd**, a separate process on **its own dedicated
server**.

**Operational boundary (required):** jobcheckd runs on a dedicated
server that is **never Tokyo, never London, and never sync4**. Those
three hosts already hold the public RPC and services (Tokyo), the
aether-1 validator (London), or a public full node (sync4). Putting a
container runtime next to those roles is out of bounds. `jobcheckd` and
`scripts/jobcheck/install.sh` refuse to start on those machines (hostname
`aether-tokyo`, `london`, `aether-1-validator`, `sync4`, and Tokyo's
public address `104.105.139.18`). Do not override that refusal in
production.

This document is the architecture, the threat model, and the operator
setup. Nothing here is deployed by merging the pull request.

## Architecture

```
  buyer / seller
        |
        v
  paywall  -->  Arbiter (Tokyo today)
                    |
                    |  HMAC-authenticated POST /v1/run
                    |  (private network or TLS)
                    v
              jobcheckd  (dedicated server, not Tokyo / London / sync4)
                    |
                    v
              locked-down container
              (pinned image digest, no network, non-root)
                    |
                    v
              signed verdict  -->  Arbiter verifies, then rules
```

The Arbiter host never receives Docker, the runner's signing key, or
the check's stdout beyond a bounded tail. The runner host never
receives the Arbiter's settlement key, the Claude API key, or a node
wallet.

`--job-checks runner` is how the hosted Arbiter turns checks on.
`--job-checks docker` still exists for a developer machine; it is not
the hosted path. Default remains `off` until an operator points the
Arbiter at a runner.

## What a check is

Unchanged from [VERIFIED-WORK.md](VERIFIED-WORK.md):

```json
"check": {
  "image": "docker.io/library/python@sha256:<64 hex>",
  "command": ["python3", "/aether/check"],
  "script": "…",
  "timeoutSeconds": 60,
  "referenceHash": "<sha256>"
}
```

A tag such as `:latest` is refused. The image is pulled by digest and
the digest is checked again after the pull.

## API

| Method | Path | Auth | What |
|---|---|---|---|
| GET | `/healthz` | none | liveness |
| GET | `/v1/info` | none | runner public key |
| POST | `/v1/run` | HMAC | run one check, return a signed verdict |

`POST /v1/run` body:

```json
{
  "version": "jobcheck-run:v1",
  "jobId": "<16 hex>",
  "deliveryHash": "<sha256>",
  "delivery": "<base64>",
  "check": { "...": "the spec's check" }
}
```

Headers: `X-Aether-Jobcheck-Time` (unix seconds) and
`X-Aether-Jobcheck-Mac` (hex HMAC-SHA256 of
`time + "\n" + method + "\n" + path + "\n" + body`). Skew over 60 s is
refused.

The runner answers one check at a time (`busy` otherwise).

## Signed verdict

```json
{
  "verdict": {
    "version": "jobcheck:v1",
    "jobId": "...",
    "deliveryHash": "...",
    "image": "name@sha256:...",
    "passed": true,
    "exitCode": 0,
    "timedOut": false,
    "outputHash": "<sha256 of stdout>",
    "outputBytes": 3,
    "seconds": 0.12,
    "runner": "<hex Ed25519 public key>"
  },
  "verdictJson": "<canonical JSON of verdict>",
  "signature": "<hex Ed25519>",
  "output": "<bounded tail of stdout and stderr>"
}
```

The Arbiter pins the runner's public key (`--job-check-pubkey`). It
checks the signature, the canonical encoding, the job id, the delivery
hash and the image. A passing verdict must have exit code 0 and no
timeout. Anything else is `check_error`: **no ruling is made**.

A finished check that failed or timed out is a signed fail: the Arbiter
refunds. A runner that is down, times out, overflows the output cap, or
returns a bad signature is not a fail of the delivery: the Arbiter
fails closed.

The ruling document stores the signed verdict as `checkAttestation`, so
anyone reading `GET /ruling` can verify it against the published public
key.

## Sandbox (every run)

- image pinned by digest; mutable tags refused
- `--network none`
- `--read-only` rootfs; writable `/tmp` tmpfs, 256 MiB, `nosuid,nodev`
- `--cap-drop ALL`, `--security-opt no-new-privileges`
- user `65534:65534`
- `--pids-limit 128`, `--memory 512m`, `--memory-swap 512m`, `--cpus 1`
- `--ipc none`, ulimits on files, processes and file size
- wall-clock timeout from the check (1–600 s, default 60)
- stdout+stderr capped (default 1 MiB); past the cap the container is
  killed and the run is an error
- delivery and script bind-mounted read-only at `/aether/delivery` and
  `/aether/check`
- container removed on timeout or error (`docker rm --force`)

`--backend mock` exists for CI. Production uses `--backend docker`.
Rootless Docker is enough: set `DOCKER_HOST` to the rootless socket.

## Threat model

| Threat | What answers it |
|---|---|
| Poster's check escapes the container onto the Arbiter | Checks never run on the Arbiter host. The runner is a different machine. |
| Runner shares a host with Tokyo, London, or sync4 | Refused at start and in the install script. Dedicated server only. |
| Docker group on the Arbiter | The Arbiter is not in the docker group and does not talk to a local daemon when `--job-checks runner`. |
| Mutable image tag | `jobs.ValidImage`: `name@sha256:<64 hex>` only. Digest re-checked after pull. |
| Check uses the network | `--network none`. |
| Check writes the host | Read-only rootfs, non-root, no capabilities, bind mounts read-only. |
| Check exhausts the host | CPU, memory, PIDs, tmpfs size, file size, output cap, wall clock, one run at a time. |
| Forged verdict | Ed25519 signature; Arbiter pins the public key. HMAC on the request so a stranger cannot submit runs. |
| Replay of an old request | Timestamp in the MAC, 60 s skew. |
| Runner lies about pass/fail | The Arbiter still trusts this runner (it is the operator's). The signature stops a network attacker or a mixed-up process from substituting a verdict. Independent re-execution is step 3 of VERIFIED-WORK.md, not this runner. |
| Arbiter rules while the runner is down | Fail closed: `check_error`, no settlement. `/check` pings `/healthz` first so an AETH payment is less likely to be wasted. |
| Output flood | Cap; overflow is an error, not a pass. |

Out of scope: a malicious operator who runs a runner that always
passes; kernel 0-days against the dedicated host (hence isolation from
Tokyo, London and sync4); consensus-level check-gated release.

## Operator setup

Do this on a **new** server. Not Tokyo. Not London. Not sync4.

1. Build `jobcheckd` on a workstation (`scripts/prebuild.sh` includes
   it) and copy the binary to the dedicated server. Do not compile on
   that server if you can avoid it; never compile on a validator.
2. Install rootless Docker (or Docker with the runner user in a
   dedicated docker group). Prefer rootless.
3. Create secrets on the dedicated server:

```bash
sudo useradd --system --home-dir /var/lib/aether-jobcheck --create-home --shell /usr/sbin/nologin aether-jobcheck
sudo -u aether-jobcheck jobcheckd init-key --key-file /var/lib/aether-jobcheck/sign.key
# prints: jobcheckd public key: <hex>
openssl rand -hex 32 | sudo tee /etc/aether-jobcheck/hmac.secret
sudo chmod 0600 /etc/aether-jobcheck/hmac.secret /var/lib/aether-jobcheck/sign.key
```

4. Install the unit (refuses Tokyo, London, sync4):

```bash
sudo PREBUILT=/path/to/prebuilt-<commit> bash scripts/jobcheck/install.sh
```

5. Firewall: allow the Arbiter host to reach the runner's listen
   address only. Prefer a private network. TLS (`--tls-cert` /
   `--tls-key`) or a reverse proxy in front.
6. On the Arbiter host (Tokyo), turn checks on **without** installing
   Docker or jobcheckd:

```
--job-checks runner
--job-check-runner https://<dedicated-runner>:8503
--job-check-pubkey <hex from init-key>
```

   and the HMAC secret as systemd credential `jobcheck-hmac`.
   `scripts/agentservices/install-mainnet.sh` accepts
   `ARBITER_JOB_CHECKS=runner` plus `ARBITER_JOB_CHECK_RUNNER`,
   `ARBITER_JOB_CHECK_PUBKEY` and `ARBITER_JOB_CHECK_HMAC_CREDENTIAL`.
   It will not install jobcheckd on Tokyo.

7. Confirm: `GET /healthz` on the runner, `GET /help` on the Arbiter
   says checked jobs are decided by the isolated runner, a checked job
   rules, and stopping the runner makes `/check` answer `check_error`.

### systemd notes

The unit runs as `aether-jobcheck`, `NoNewPrivileges=true`,
`ProtectSystem=strict`, `PrivateTmp=true`, memory and task caps. The
signing key and HMAC secret are `LoadCredential=` files, not
`Environment=` lines. See `scripts/jobcheck/install.sh`.

## Tests

```
go test ./jobcheck/ ./cmd/jobcheckd/ -count=1
(cd arbiter && go test ./... -count=1)
```

Real containers: `AETHER_DOCKER_TESTS=1 go test ./jobcheck/ -count=1`.
CI runs the mock backend, auth, signatures, timeouts, output caps,
unpinned-image rejection, fail-closed Arbiter rulings, and the shared-
host refusal.
