# Off-chain observability

Ready-to-import metrics, alerts, a Grafana dashboard, and hardened
systemd templates for Aether's off-chain services. Nothing here is
deployed by merging the pull request. Do not scrape or restart a live
host from this tree.

## What changed in the binaries

Each service can expose Prometheus text on a **separate loopback
listener**. Metrics stay **off** unless you pass `--metrics-addr`.
Existing `--listen` ports and flags are unchanged.

| Service | Flag | Suggested address |
|---|---|---|
| `facilitator` | `--metrics-addr` | `127.0.0.1:9103` |
| `paywall` | `--metrics-addr` | `127.0.0.1:9102` |
| `x402gateway` | `--metrics-addr` (overrides `--metrics-listen`) | `127.0.0.1:9108` |
| `jobcheckd` | `--metrics-addr` | `127.0.0.1:9104` |
| `arbiter` | `--metrics-addr` | `127.0.0.1:9105` |

A bare port binds `127.0.0.1`. A non-loopback host is refused. Do not
reverse-proxy `/metrics` onto a public hostname.

`x402gateway` already served `/metrics` on `--metrics-listen`
(default `127.0.0.1:9108`). That default is unchanged. `--metrics-addr`
is an alias that wins when set.

The registry is `internal/metrics`: standard library only, Prometheus
exposition format 0.0.4.

## Enable metrics

```bash
facilitator --metrics-addr 127.0.0.1:9103 ...
paywall --metrics-addr 127.0.0.1:9102 ...
x402gateway --metrics-addr 127.0.0.1:9108 ...
jobcheckd --metrics-addr 127.0.0.1:9104 ...
arbiter --metrics-addr 127.0.0.1:9105 ...
curl -fsS http://127.0.0.1:9103/metrics
```

## Series

**Facilitator**

- `aether_facilitator_verify_total{scheme,result}`
- `aether_facilitator_settle_total{scheme,result}`
- `aether_facilitator_settle_duration_seconds`
- `aether_facilitator_claim_store_errors_total`
- `aether_facilitator_sponsored_fee_rejections_total`
- `aether_facilitator_rate_limit_hits_total`

**Paywall**

- `aether_paywall_challenges_total`
- `aether_paywall_payments_total{scheme}`
- `aether_paywall_replay_rejections_total`
- `aether_paywall_receipts_total{alg}` (`mldsa44`, `mldsa65`)
- `aether_paywall_upstream_5xx_total`

**Gateway** (existing names kept)

- `x402gateway_requests_total` / `x402gateway_proxied_requests_total`
- `x402gateway_route_payments_total{route}`
- `x402gateway_upstream_errors_total`

**jobcheckd / Arbiter**

- `aether_jobcheckd_runs_total{result}` (`pass`, `fail`, `timeout`, `error`)
- `aether_jobcheckd_duration_seconds`
- `aether_arbiter_check_runs_total{result}`
- `aether_arbiter_check_duration_seconds`
- `aether_arbiter_check_quorum_total{result}` (`agreed`, `dissent`, `failed`; only with three check runners)
- `aether_arbiter_rulings_total{verdict,method}`

## Prometheus

1. Start each service with `--metrics-addr` on loopback.
2. Add the jobs in `prometheus-scrape.example.yml` to Prometheus.
3. Load `prometheus-alerts.yml` as a `rule_files` entry.
4. Confirm targets: `up{job=~"aether-.*"}`.

Alerts cover facilitator settle errors, claim-store failures, paywall
5xx spikes, jobcheckd timeouts, and service down (`up == 0`).

## Grafana

Import `grafana-dashboard.json`. Panels cover facilitator, paywall,
gateway, jobcheckd, and the Arbiter.

## systemd

Templates in `systemd/` run as a dedicated non-root user with
`ProtectSystem=strict`, `NoNewPrivileges=true`, and metrics bound to
`127.0.0.1`. Copy a unit, edit paths and flags, then
`systemctl daemon-reload`. These templates do not replace the existing
units under `scripts/`.

`jobcheckd` still belongs on its dedicated runner, never on Tokyo,
London, or sync4.

## What this pack does not do

- No chain-code or consensus change (`x/`, `app/` untouched).
- No deploy, tag, or live-host change.
- Metrics do not include payment payloads, keys, or invoice secrets.
