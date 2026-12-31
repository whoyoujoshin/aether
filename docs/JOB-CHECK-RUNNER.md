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

The hosted Arbiter is meant to ask **three** runners, each on its own
dedicated server, and to rule only when **two of them return matching
signed verdicts** (see [Quorum](#quorum-two-of-three-runners)). One
runner alone still works, with the same flags as before, and is for
development and rehearsals.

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

With three runners the Arbiter sends the same request to each (its own
nonce, its own HMAC secret) and counts verdicts as below.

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
  "check": { "...": "the spec's check" },
  "nonce": "<32 hex>"
}
```

`nonce` is 16 random bytes the caller makes for this one request. The
Arbiter always sends one. A request without it still runs and gets the
older `jobcheck:v1` verdict, which the Arbiter no longer accepts.

Headers: `X-Aether-Jobcheck-Time` (unix seconds) and
`X-Aether-Jobcheck-Mac` (hex HMAC-SHA256 of
`time + "\n" + method + "\n" + path + "\n" + body`). Skew over 60 s is
refused.

The runner answers one check at a time (`busy` otherwise).

## Signed verdict

```json
{
  "verdict": {
    "version": "jobcheck:v2",
    "jobId": "...",
    "deliveryHash": "...",
    "image": "name@sha256:...",
    "passed": true,
    "exitCode": 0,
    "timedOut": false,
    "outputHash": "<sha256 of stdout>",
    "outputBytes": 3,
    "seconds": 0.12,
    "runner": "<hex Ed25519 public key>",
    "checkHash": "<sha256 of the check>",
    "nonce": "<the request's nonce>"
  },
  "verdictJson": "<canonical JSON of verdict>",
  "signature": "<hex Ed25519>",
  "output": "<bounded tail of stdout and stderr>"
}
```

`checkHash` is the sha256 of the check, encoded as below
(`jobcheck.CheckHash`). The runner computes it from the check it ran; the
Arbiter computes it from the check in the job's spec.

`output` is **not under the signature** (only `outputHash`, the sha256 of
the check's stdout, is, and the output sent is the end of stdout and
stderr together, so the two can't be compared). Read it as the runner's
note on why a check failed, not as evidence. The Arbiter keeps at most
its last 4 KiB.

### The check's hash

`checkHash` is the lowercase hex sha256 of these exact bytes, which are
what Go's `encoding/json` writes for the check:

- one JSON object with no white space, its members in the order `image`,
  `command`, `script`, `timeoutSeconds`, `referenceHash`;
- `image` and `command` are always there (a valid check has at least one
  argument). `script` and `referenceHash` are left out when empty, and
  `timeoutSeconds` when 0;
- strings are UTF-8, with only these escapes: `\"`, `\\`, `\n`, `\r`,
  `\t`, `\b`, `\f`; `\u00XX` (lowercase hex) for the other characters
  below U+0020; and `\u003c`, `\u003e`, `\u0026`, `\u2028`, `\u2029`
  for `<`, `>`, `&` and the two line separators. `/`, U+007F and every
  other character are written as they are.

The last rule is the one another language gets wrong: most JSON encoders
write `&&` and `>` as they are, and a check's script usually has one.
`jobcheck/testdata/checkhash.json` has fixed vectors (the check, the
exact text hashed, and the hash), which a test holds the Go code to.

The Arbiter pins the runner's public key (`--job-check-pubkey`). It
checks the signature, the canonical encoding, and that the verdict is
**this request's**: the job id, the delivery hash, the check hash, the
image, and the nonce it sent. So a verdict signed for an earlier
request, for another job, for another delivery or for another check is
refused, even though the runner really signed it. A passing verdict
must have exit code 0 and no timeout. Anything else is `check_error`:
**no ruling is made**.

A finished check that failed or timed out is a signed fail: the Arbiter
refunds. A runner that is down, times out, overflows the output cap, or
returns a bad signature is not a fail of the delivery: the Arbiter
fails closed.

The ruling document stores the signed verdict as `checkAttestation`
(one runner) or the matching verdicts as `checkQuorum` (three), so
anyone reading `GET /ruling` can verify them against the published
public keys.

## Quorum: two of three runners

Given three runners, the Arbiter rules on a checked job only when two of
them agree.

- It sends all three the same job, delivery and check at the same time,
  each request with its own fresh nonce and its own runner's HMAC secret.
- A verdict **counts** only if it is signed by the key pinned for the
  runner that returned it and names this job, this delivery's hash, this
  check's hash, the check's image and the nonce sent to that runner. The
  quorum makes each request's nonce and tests all of this itself, on top
  of the runner client's own test.
- Two verdicts **match** when both count and both say the same of the
  delivery: passed, or not passed. Exit codes, output and timing may
  differ between machines and are not compared.
- **Two matching verdicts decide**: two passes release, two fails (a
  non-zero exit or a timeout) refund. The Arbiter answers as soon as two
  match and lets the third go.
- **Anything less is no ruling**: one pass and one fail with the third
  runner silent, or fewer than two verdicts that count (runners down,
  busy, a bad signature, a replayed verdict, a verdict for something
  else). The request is refused `check_quorum_failed` (HTTP 503),
  nothing is stored, and nothing is settled: the escrow stays as it was
  and the job can be put to the Arbiter again later.
- Two that agree outvote a third that says otherwise. If the third's
  verdict came in before the other two matched, the ruling keeps it as
  `dissent`, the Arbiter logs it, and
  `aether_arbiter_check_quorum_total{result="dissent"}` counts it. A
  dissent is worth an operator's look: one runner is wrong, or the
  check isn't deterministic.
- `GET /check` (free) asks the three runners' `/healthz` and answers
  `check_quorum_failed` when fewer than two are up, so a payment isn't
  spent on a request that can't be ruled.

The ruling's `checkQuorum`:

```json
"checkQuorum": {
  "need": 2,
  "runners": ["<key 1>", "<key 2>", "<key 3>"],
  "verdicts": [ { "verdict": {…}, "verdictJson": "…", "signature": "…" }, … ],
  "dissent":  [ … ]
}
```

`runners` are the three pinned keys in the Arbiter's order. `verdicts`
are the matching signed verdicts the ruling rests on (two, or three if
the third arrived with the second). The ruling's `check` is the first
of them. To check a ruling yourself: for each entry, verify `signature`
(Ed25519) over the bytes of `verdictJson` under the entry's `runner`
key, which must be one of `runners`; the entries must come from
different runners, carry different nonces, and name the ruling's
`jobId` and `deliveryHash` and one `checkHash`, which you can compute
from the job's check ("The check's hash" above). Only the first matching
verdict keeps its `output`, cut to 4 KiB; the others and any dissent
carry none, because output isn't signed.

The Arbiter refuses to start with three runners that aren't three: the
same URL, the same public key or the same HMAC secret given twice. It
also refuses two runners: two of two has no room for one to be down.

What the quorum is for: one runner that is down, slow, broken or taken
over can neither decide a job nor stop one being decided. What it
isn't: three runners under one operator are still one operator, and
whoever controls two of the three controls the answer. Independent
operators and a dispute path are step 3 of
[VERIFIED-WORK.md](VERIFIED-WORK.md).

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
| Forged verdict | Ed25519 signature; Arbiter pins each runner's public key. HMAC on the request so a stranger cannot submit runs. |
| Replay of an old request | Timestamp in the MAC, 60 s skew. |
| Replay of an old verdict, or a verdict for another job, delivery or check | The verdict names the job, the delivery hash, the check hash and the request's nonce, all under the signature; the Arbiter accepts only the one that answers the request it just sent. |
| One runner lies about pass/fail, or is taken over | With three runners, one can't decide: two matching verdicts are needed, and its verdict is kept as dissent. With one runner the Arbiter trusts that runner. |
| One runner answers for another | Each verdict is checked against the key pinned for the runner that returned it, and each runner has its own HMAC secret, so one runner's secret opens no other runner. |
| Two of the three runners lie together | Not answered here: they decide. Keep the three on separate servers with separate keys and logins; independent operators are step 3 of VERIFIED-WORK.md. |
| Arbiter rules while runners are down | Fail closed: `check_error` (one runner) or `check_quorum_failed` (fewer than two of three), no settlement. `/check` pings `/healthz` first so an AETH payment is less likely to be wasted. It can't predict a split: with two runners healthy, one may pass and the other fail, and a requester who paid in AETH gets `check_quorum_failed` and no ruling. With one runner down and a check that isn't deterministic, either party can ask again until two agree, so write checks that give the same answer every time. |
| Output flood | Cap; overflow is an error, not a pass. |

Out of scope: a malicious operator who runs two runners that always
pass; kernel 0-days against the dedicated host (hence isolation from
Tokyo, London and sync4); consensus-level check-gated release.

## Operator setup

Do this on a **new** server. Not Tokyo. Not London. Not sync4. For the
quorum, do steps 1 to 5 **three times, on three new servers**: three
dedicated machines, none of them Tokyo, London or sync4, and none of
them shared with each other or with anything else. Each gets its own
signing key (`init-key` on that server; the key never leaves it) and its
own HMAC secret (a fresh `openssl rand` per server, never copied from
another). Put them with different providers or at least in different
regions and accounts if you can, so one outage or one stolen login
doesn't take two.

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

   For the quorum, give each flag three values separated by commas, in
   the same order:

```
--job-checks runner
--job-check-runner https://<runner-1>:8503,https://<runner-2>:8503,https://<runner-3>:8503
--job-check-pubkey <hex 1>,<hex 2>,<hex 3>
```

   and the three HMAC secrets as systemd credentials `jobcheck-hmac-1`,
   `jobcheck-hmac-2` and `jobcheck-hmac-3` (or
   `--job-check-secret-file <file 1>,<file 2>,<file 3>`). With
   `install-mainnet.sh`, the same three variables each take three
   comma-separated values; `ARBITER_JOB_CHECK_HMAC_CREDENTIAL` names the
   three sealed files. Seal each secret on the Arbiter host with
   `systemd-creds encrypt`; never put one in a unit file, a chat or a
   log.

7. Confirm: `GET /healthz` on the runner, `GET /help` on the Arbiter
   says checked jobs are decided by the isolated runner, a checked job
   rules, and stopping the runner makes `/check` answer `check_error`.
   For the quorum: `/healthz` on all three, `/help` says a checked job
   is put to 3 isolated runners, a checked job rules and its ruling has
   a `checkQuorum`, stopping one runner changes nothing, and stopping
   two makes `/check` answer `check_quorum_failed`.

### Looking after three runners

- **A runner down:** the other two still decide. Fix it when you can;
  until then a second failure stops checked rulings (nothing is settled
  wrongly, jobs wait).
- **A dissent** (the Arbiter's log, the ruling's `dissent`, the
  `dissent` metric): compare that runner's image digest, Docker version
  and clock with the others, and read its log for the job. If it was
  taken over, stop it, and rotate as below.
- **Rotating a runner's key or secret:** make the new key or secret on
  that runner, then change that runner's value in the Arbiter's three
  lists and restart the Arbiter. The other two runners are untouched.
  Between the two restarts that runner's verdicts don't count, and the
  other two still decide.
- **Replacing a runner:** set up the new server (steps 1 to 5), then
  swap its URL, key and secret into the same position in the lists.
- **Never** point two entries at one server, and never reuse a key or
  a secret: the Arbiter refuses to start.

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

The quorum's tests are `arbiter/quorum_test.go`: three runners that
agree, two that outvote a third, one pass against one fail, one and two
runners down, a forged signature, a replayed verdict, and a verdict for
another delivery, job, check or image. `scripts/rc/check-quorum.sh`
rehearses it on a devnet: a real node, the job board, the Arbiter and
three local `jobcheckd`, each with its own key and secret. It runs no
container: each `jobcheckd` uses its docker backend against a stand-in
for the docker CLI that runs the check's script on the machine.
