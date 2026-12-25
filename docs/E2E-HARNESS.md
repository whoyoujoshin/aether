# Local E2E harness

A self-contained local stack that boots a one-validator `aetherd`
localnet and the off-chain services around it, then runs real
end-to-end scenarios. It is for operators and CI before a release.

The harness never talks to a live network. It uses throwaway keys,
ephemeral ports and a temp directory, and it kills every child process
on success, failure, `SIGINT` or `SIGTERM`.

Nothing here changes chain code or consensus.

## What it starts

| Process | Role |
|---|---|
| `aetherd` | one-validator `aether-rc-e2e` localnet, 1 s blocks |
| `facilitator` | x402 v2 `exact` verify/settle, durable `--claims-dir` |
| `paywall` | direct `exact` settlement, receipts on, durable `--settlement-claims` |
| `x402gateway` | seller onboarding, `/discovery/resources`, paid proxy. Started on loopback with `--allow-private` so the local upstream is reachable; `--gateway-host` and `--console-host` stay distinct |
| `jobboard` | job specs and deliveries |
| `jobcheckd` | checked-job runner in `--backend mock` |
| `arbiter` | `--job-checks runner --no-judge` |

Accounts are funded in the local genesis so the suite does not wait on
mining. That genesis is only for this harness.

## Run

From the repo root, with Go 1.26.10:

```bash
# full suite
make e2e

# same thing
go test -tags=e2e ./e2e/ -count=1 -timeout 20m -v

# CLI
go run ./e2e/cmd/e2e
go run ./e2e/cmd/e2e --scenario 1,2
```

Keep the work directory (logs, claims, genesis) with `E2E_KEEP=1` or
`--keep`.

Default `go test ./...` and `go vet ./...` skip the heavy scenarios:
those files are behind `-tags=e2e`. Untagged tests in `e2e/` only check
genesis funding and port allocation.

## Scenarios

| # | What it checks |
|---|---|
| 1 | x402 v2 `exact`: unpaid 402, paid 200 through the paywall, receipt verified offline with `receiptcheck`; facilitator `/verify` and `/settle` |
| 2 | `SIGKILL` and restart of `facilitator` and `paywall`; a redeemed payment is refused (`invoice_already_redeemed` or a claim replay); a fresh payment succeeds |
| 3 | Gateway seller onboarding, `/discovery/resources`, a paid proxied call, and a 5xx upstream |
| 4 | Checked job: post, offer, hire, deliver; mock runner verdict; arbiter release on pass and refund plus bond slash on fail |
| 5 | Start a stack, stop it, and confirm no child process or listen port is left |

Run one scenario:

```bash
E2E_SCENARIO=2 go test -tags=e2e ./e2e/ -count=1 -timeout 15m -v -run TestScenario2
go run ./e2e/cmd/e2e --scenario 4
```

## CI

Required PR checks stay on the existing unit and package tests.
The full E2E suite is a separate workflow job (`.github/workflows/e2e.yml`)
so a slow localnet run does not hold up the rest of CI. It is still
run on every pull request.

## Failure

Each child writes a log under the work directory (`logs/aetherd.log`,
`logs/paywall.log`, …). `go test -v` prints the tail of those logs on
failure. If a start fails, the harness still tears the children down.
