# Public x402 facilitator

Examples for running `cmd/facilitator` as a public HTTPS facilitator for
`cosmos:aether-1`. Nothing here is deployed: aether-1 has no public
facilitator today.

- `aether-facilitator.service` — a hardened systemd unit. The process
  holds no key, listens on loopback, and requires a durable `--claims-dir`.
- `Caddyfile` — Caddy terminates HTTPS on its own hostname and proxies
  to that loopback port.

Operator docs: [docs/FACILITATOR.md](../../docs/FACILITATOR.md).
